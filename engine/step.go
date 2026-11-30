package engine

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/tapirtests/core/assert"
	"github.com/tapirtests/core/extract"
	"github.com/tapirtests/core/model"
	"github.com/tapirtests/core/protocol"
	"github.com/tapirtests/core/report"
	"github.com/tapirtests/core/vars"
)

// newStepResult starts the result of a step with what identifies it. It
// copes with a nil step of a broken model.
func newStepResult(step model.Step) *report.Step {
	res := &report.Step{}
	switch s := step.(type) {
	case nil:
	case *model.RequestCall:
		if s != nil {
			res.ID = s.ID
			res.RequestID = string(s.RequestID)
		}
	default:
		res.ID = step.StepID()
	}
	return res
}

// skippedStep records a step that does not run.
func skippedStep(step model.Step) *report.Step {
	res := newStepResult(step)
	res.Status = report.Skipped
	return res
}

// runStep runs one step in the scope of its scenario.
func (r *runner) runStep(ctx context.Context, local vars.Resolver, step model.Step) *report.Step {
	start := time.Now()
	res := newStepResult(step)

	switch s := step.(type) {
	case *model.RequestCall:
		if s == nil {
			res.Status, res.Error = report.Error, "the step is empty"
			break
		}
		r.runRequest(ctx, local, s, res)
		res.Ignored = s.IgnoreError && res.Status.IsFailure()
	default:
		res.Status, res.Error = report.Error, fmt.Sprintf("unsupported kind of step %T", step)
	}

	res.Duration = report.Duration(time.Since(start))
	return res
}

// runRequest performs a request step and fills res:
//
//  1. resolve the inputs of the step in the scenario scope;
//  2. call the driver of the request protocol, within the step timeout;
//  3. evaluate all the assertions, even after one has failed;
//  4. if all of them passed, extract values into the scenario scope.
//
// The step is Error if it could not get to the assertions or an assertion
// could not be evaluated, Failed if an assertion did not hold.
func (r *runner) runRequest(ctx context.Context, local vars.Resolver, call *model.RequestCall, res *report.Step) {
	fail := func(format string, args ...any) {
		res.Status = report.Error
		res.Error = fmt.Sprintf(format, args...)
	}

	def := r.project.Requests[call.RequestID]
	if def == nil {
		fail("request %q is not defined", call.RequestID)
		return
	}
	if def.Operation == nil {
		fail("request %q has no operation", call.RequestID)
		return
	}
	driver, ok := r.drivers.Driver(def.Operation.Protocol())
	if !ok {
		fail("no driver for protocol %q of request %q", def.Operation.Protocol(), call.RequestID)
		return
	}

	// Inputs in a fixed order: random.* calls consume one stream.
	inputs := make(map[string]any, len(call.Inputs))
	for _, name := range slices.Sorted(maps.Keys(call.Inputs)) {
		value, err := local.Resolve(call.Inputs[name])
		if err != nil {
			fail("input %q: %v", name, err)
			return
		}
		inputs[name] = value
	}

	timeout := call.Timeout
	if timeout <= 0 {
		timeout = r.stepTimeout
	}
	callCtx, cancel := context.WithTimeout(ctx, timeout)
	result, err := driver.Execute(callCtx, &protocol.Request{
		RequestID: call.RequestID,
		Operation: def.Operation,
		BaseURL:   r.baseURL,
		Inputs:    inputs,
		Schemes:   r.project.SecuritySchemes,
	})
	cancel()
	if err != nil {
		var perr *protocol.Error
		switch {
		case errors.As(err, &perr) && perr.Kind == protocol.ErrTimeout:
			fail("timeout: no response within %v", timeout)
		case errors.As(err, &perr) && perr.Kind == protocol.ErrCanceled:
			fail("%s while waiting for the response", canceled)
		default:
			fail("%v", err)
		}
		return
	}
	if result == nil {
		fail("the %s driver returned neither a result nor an error", def.Operation.Protocol())
		return
	}

	res.Request = &report.Request{Line: result.Sent.Line, Headers: result.Sent.Headers, Body: result.Sent.Body}
	res.Response = &report.Response{
		Status:   result.Status,
		Headers:  result.Headers,
		Body:     result.Body,
		Duration: report.Duration(result.Duration),
	}
	doc := extract.Document(result)

	var assertErr error
	res.Assertions, res.Status, assertErr = checkAssertions(local, call.Expect, doc)
	if assertErr != nil {
		res.Error = assertErr.Error()
	}
	if res.Status != report.Passed {
		// The variables of a failed step stay unset.
		return
	}

	extracted, err := extractValues(call.Extract, doc)
	if err != nil {
		fail("%v", err)
		return
	}
	for name, value := range extracted {
		local.Scope.Set(name, value)
	}
	res.Extracted = extracted
}

// checkAssertions evaluates every assertion against the response document
// and returns their results and the status they give the step: Passed if all
// of them hold, Failed if one does not, Error if one could not be evaluated —
// its expected value did not resolve or the assertion is malformed. The
// error is the first assertion that could not be evaluated.
func checkAssertions(local vars.Resolver, expect []model.Assertion, doc map[string]any) ([]report.Assertion, report.Status, error) {
	status := report.Passed
	var firstErr error
	results := make([]report.Assertion, 0, len(expect))

	for _, a := range expect {
		out := report.Assertion{Path: a.Path, Op: string(a.Op)}

		value, err := local.Resolve(a.Value)
		if err == nil {
			a.Value = value
			var checked assert.Result
			checked, err = assert.Check(a, doc)
			out.Passed = checked.Passed
			out.Expected = checked.Expected
			out.Actual = checked.Actual
			out.Found = checked.Found
			out.Message = checked.Message
		} else {
			out.Expected = a.Value // the template as written: it did not resolve
			err = fmt.Errorf("assertion %s %s: %w", a.Path, a.Op, err)
		}

		switch {
		case err != nil:
			out.Passed = false
			out.Message = err.Error()
			status = report.Error
			if firstErr == nil {
				firstErr = err
			}
		case !out.Passed && status == report.Passed:
			status = report.Failed
		}
		results = append(results, out)
	}
	return results, status, firstErr
}

// extractValues takes the values the step saves from the response document.
// If one of them cannot be taken, none is returned: a step sets all its
// variables or none.
func extractValues(paths map[string]string, doc map[string]any) (map[string]any, error) {
	if len(paths) == 0 {
		return nil, nil
	}
	values := make(map[string]any, len(paths))
	for _, name := range slices.Sorted(maps.Keys(paths)) {
		path, err := extract.Parse(paths[name])
		if err != nil {
			return nil, fmt.Errorf("extract %q: path %q: %v", name, paths[name], err)
		}
		value, ok := path.Get(doc)
		if !ok {
			return nil, fmt.Errorf("extract %q: nothing at %s in the response", name, paths[name])
		}
		values[name] = value
	}
	return values, nil
}
