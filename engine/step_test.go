package engine

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/tapirtests/core/internal/testutil"
	"github.com/tapirtests/core/model"
	"github.com/tapirtests/core/protocol"
	"github.com/tapirtests/core/report"
	"github.com/tapirtests/core/vars"
)

// runOne runs a single step in the given scenario scope.
func runOne(r *runner, local *vars.Scope, step model.Step) *report.Step {
	return r.runStep(context.Background(), vars.Resolver{Scope: local, Env: r.env, Random: r.random}, step)
}

// createStep is the first step of productLifecycle: it checks the status and
// the name and extracts the product ID.
func createStep() *model.RequestCall {
	return testutil.ValidProject().Scenarios["productLifecycle"].Steps[0].(*model.RequestCall)
}

func sellerScope() *vars.Scope {
	local := vars.NewScope()
	local.Set("sellerToken", "seller-token")
	return local
}

// What the driver gets and what the report keeps.
func TestStepCallsDriver(t *testing.T) {
	d := testutil.NewFakeDriver().On("createProduct",
		testutil.Reply(201, testutil.JSON(`{"id": 57, "name": "Phone"}`)).
			WithHeaders(map[string]string{"content-type": "application/json"}).
			After(5*time.Millisecond))
	p := testutil.ValidProject()
	step := runOne(newRunner(p, d), sellerScope(), createStep())

	if step.Status != report.Passed || step.ID != "create" || step.RequestID != "createProduct" {
		t.Fatalf("step = %+v", step)
	}
	calls := d.Calls()
	if len(calls) != 1 || calls[0].BaseURL != testBaseURL {
		t.Fatalf("calls = %+v", calls)
	}
	wantInputs := map[string]any{"auth.bearer": "seller-token", "body.name": "Phone", "body.price": num("412")}
	if !reflect.DeepEqual(calls[0].Inputs, wantInputs) {
		t.Errorf("inputs = %#v, want %#v", calls[0].Inputs, wantInputs)
	}

	if step.Request == nil || step.Request.Line != "FAKE createProduct" {
		t.Errorf("request = %+v", step.Request)
	}
	resp := step.Response
	if resp == nil || resp.Status != 201 || resp.Headers["content-type"] != "application/json" ||
		resp.Duration != report.Duration(5*time.Millisecond) {
		t.Fatalf("response = %+v", resp)
	}
	if step.Duration < report.Duration(5*time.Millisecond) {
		t.Errorf("step duration %v is shorter than the call", time.Duration(step.Duration))
	}
	if len(step.Assertions) != 2 || !step.Assertions[0].Passed || !step.Assertions[1].Passed {
		t.Errorf("assertions = %+v", step.Assertions)
	}
	if want := map[string]any{"productId": num("57")}; !reflect.DeepEqual(step.Extracted, want) {
		t.Errorf("extracted = %#v", step.Extracted)
	}
}

// The driver gets the operation, the schemes and an explicit null as is.
func TestStepPassesRequestAsIs(t *testing.T) {
	var got *protocol.Request
	d := testutil.NewFakeDriver().On("createProduct", testutil.Answer{Func: func(req *protocol.Request) testutil.Answer {
		got = req
		return testutil.Reply(401, testutil.JSON(`{"message": "no token"}`))
	}})
	p := testutil.ValidProject()
	step := runOne(newRunner(p, d), vars.NewScope(), p.Scenarios["createProductUnauthorized"].Steps[0])

	if step.Status != report.Passed {
		t.Fatalf("step %s: %s", step.Status, step.Error)
	}
	if v, ok := got.Inputs["auth.bearer"]; !ok || v != nil {
		t.Errorf("auth.bearer = %#v (present %v), want an explicit null", v, ok)
	}
	if got.Operation != p.Requests["createProduct"].Operation || got.Schemes["bearer"] == nil || got.RequestID != "createProduct" {
		t.Errorf("request = %+v", got)
	}
}

// Every assertion is evaluated, even after the first one has failed.
func TestStepEvaluatesAllAssertions(t *testing.T) {
	d := testutil.NewFakeDriver().On("createProduct", testutil.Reply(400, testutil.JSON(`{"name": "Other"}`)))
	local := sellerScope()
	step := runOne(newRunner(testutil.ValidProject(), d), local, createStep())

	if step.Status != report.Failed || step.Error != "" {
		t.Errorf("step %s, error %q; want failed without an error", step.Status, step.Error)
	}
	if len(step.Assertions) != 2 {
		t.Fatalf("assertions = %+v", step.Assertions)
	}
	for i, a := range step.Assertions {
		if a.Passed || a.Message == "" || !a.Found {
			t.Errorf("assertion %d = %+v", i, a)
		}
	}
	if a := step.Assertions[1]; a.Expected != "Phone" || a.Actual != "Other" {
		t.Errorf("name assertion: expected %#v, actual %#v", a.Expected, a.Actual)
	}
}

// Values are extracted only if all assertions passed: a failed step sets no
// variables.
func TestStepExtractsOnlyAfterAssertionsPass(t *testing.T) {
	d := testutil.NewFakeDriver().On("createProduct", testutil.Reply(400, testutil.JSON(`{"id": 57, "name": "Phone"}`)))
	local := sellerScope()
	step := runOne(newRunner(testutil.ValidProject(), d), local, createStep())

	if step.Status != report.Failed {
		t.Errorf("step %s, want failed", step.Status)
	}
	if step.Extracted != nil {
		t.Errorf("extracted = %#v", step.Extracted)
	}
	if _, ok := local.Get("productId"); ok {
		t.Error("productId was set by a failed step")
	}
}

func TestStepExtract(t *testing.T) {
	d := testutil.NewFakeDriver().On("createProduct",
		testutil.Reply(201, testutil.JSON(`{"id": 57, "tags": ["new"], "owner": null}`)).
			WithHeaders(map[string]string{"x-request-id": "r-1"}))
	call := createStep()
	call.Expect = nil
	call.Extract = map[string]string{
		"product":   "$.body",
		"firstTag":  "$.body.tags[0]",
		"owner":     "$.body.owner",
		"status":    "$.status",
		"requestId": "$.headers['x-request-id']",
	}
	local := sellerScope()
	step := runOne(newRunner(testutil.ValidProject(), d), local, call)

	if step.Status != report.Passed {
		t.Fatalf("step %s: %s", step.Status, step.Error)
	}
	want := map[string]any{
		"product":   map[string]any{"id": num("57"), "tags": []any{"new"}, "owner": nil},
		"firstTag":  "new",
		"owner":     nil, // a null found in the response is a value
		"status":    num("201"),
		"requestId": "r-1",
	}
	if !reflect.DeepEqual(step.Extracted, want) {
		t.Errorf("extracted = %#v, want %#v", step.Extracted, want)
	}
	for name, v := range want {
		if got, ok := local.Get(name); !ok || !reflect.DeepEqual(got, v) {
			t.Errorf("scope %s = %#v (%v), want %#v", name, got, ok, v)
		}
	}
}

// A value that is not in the response is an error of the step, and then no
// value of the step is set.
func TestStepExtractMissingValue(t *testing.T) {
	d := testutil.NewFakeDriver().On("createProduct", testutil.Reply(201, testutil.JSON(`{"id": 57, "name": "Phone"}`)))
	call := createStep()
	call.Extract = map[string]string{"productId": "$.body.id", "slug": "$.body.slug"}
	local := sellerScope()
	step := runOne(newRunner(testutil.ValidProject(), d), local, call)

	if step.Status != report.Error {
		t.Errorf("step %s, want error", step.Status)
	}
	checkError(t, "step", step.Error, `extract "slug"`, "$.body.slug")
	if _, ok := local.Get("productId"); ok || step.Extracted != nil {
		t.Error("values were set although an extraction failed")
	}
	// The assertions did pass and stay in the report.
	if len(step.Assertions) != 2 || !step.Assertions[0].Passed {
		t.Errorf("assertions = %+v", step.Assertions)
	}
}

// An assertion that cannot be evaluated makes the step Error, not Failed;
// the other assertions are still evaluated.
func TestStepAssertionErrors(t *testing.T) {
	tests := []struct {
		name     string
		bad      model.Assertion
		want     []string
		expected any
	}{
		{
			name:     "expected value does not resolve",
			bad:      model.Assertion{Path: "$.body.name", Op: model.OpEquals, Value: "{{nope}}"},
			want:     []string{"assertion $.body.name equals", "nope"},
			expected: "{{nope}}",
		},
		{
			name: "malformed regular expression",
			bad:  model.Assertion{Path: "$.body.name", Op: model.OpMatches, Value: "("},
			want: []string{"assertion $.body.name matches"},
		},
		{
			name: "path that is not exact",
			bad:  model.Assertion{Path: "$.body[*]", Op: model.OpExists},
			want: []string{"$.body[*]"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := testutil.NewFakeDriver().On("createProduct", testutil.Reply(400, testutil.JSON(`{"id": 57, "name": "Phone"}`)))
			call := createStep()
			call.Expect = []model.Assertion{call.Expect[0], tt.bad} // the status check fails: 400
			step := runOne(newRunner(testutil.ValidProject(), d), sellerScope(), call)

			if step.Status != report.Error {
				t.Errorf("step %s, want error (worse than the failed status check)", step.Status)
			}
			checkError(t, "step", step.Error, tt.want...)
			if len(step.Assertions) != 2 {
				t.Fatalf("assertions = %+v", step.Assertions)
			}
			if a := step.Assertions[0]; a.Passed || a.Message == "" {
				t.Errorf("status assertion = %+v, want a failure", a)
			}
			bad := step.Assertions[1]
			if bad.Passed || bad.Message != step.Error {
				t.Errorf("bad assertion = %+v", bad)
			}
			if tt.expected != nil && bad.Expected != tt.expected {
				t.Errorf("expected = %#v, want the template as written", bad.Expected)
			}
		})
	}
}

func TestStepDriverError(t *testing.T) {
	d := testutil.NewFakeDriver().On("createProduct", testutil.Fail(protocol.ErrNetwork, "connection refused"))
	step := runOne(newRunner(testutil.ValidProject(), d), sellerScope(), createStep())

	if step.Status != report.Error || step.Error != "network: connection refused" {
		t.Errorf("step %s, error %q", step.Status, step.Error)
	}
	if step.Request != nil || step.Response != nil || step.Assertions != nil {
		t.Errorf("step without a response has request %+v, response %+v, assertions %+v",
			step.Request, step.Response, step.Assertions)
	}
}

func TestStepTimeout(t *testing.T) {
	slow := testutil.Reply(201, nil).After(time.Minute)

	t.Run("timeout of the step", func(t *testing.T) {
		call := createStep()
		call.Timeout = 20 * time.Millisecond
		step := runOne(newRunner(testutil.ValidProject(), testutil.NewFakeDriver().On("createProduct", slow)), sellerScope(), call)
		if step.Status != report.Error || step.Error != "timeout: no response within 20ms" {
			t.Errorf("step %s, error %q", step.Status, step.Error)
		}
	})

	t.Run("default timeout", func(t *testing.T) {
		r := newRunner(testutil.ValidProject(), testutil.NewFakeDriver().On("createProduct", slow))
		r.stepTimeout = 30 * time.Millisecond
		step := runOne(r, sellerScope(), createStep())
		if step.Status != report.Error || step.Error != "timeout: no response within 30ms" {
			t.Errorf("step %s, error %q", step.Status, step.Error)
		}
	})
}

// grpcOperation is an operation of a protocol no driver is registered for.
type grpcOperation struct{}

func (grpcOperation) Protocol() model.Protocol { return "grpc" }

// A broken model gives an error of the step, not a panic.
func TestStepBrokenModel(t *testing.T) {
	tests := []struct {
		name   string
		broken func(p *model.Project) model.Step
		want   []string
	}{
		{
			name: "request is not defined",
			broken: func(p *model.Project) model.Step {
				delete(p.Requests, "createProduct")
				return createStep()
			},
			want: []string{`request "createProduct" is not defined`},
		},
		{
			name: "request has no operation",
			broken: func(p *model.Project) model.Step {
				p.Requests["createProduct"].Operation = nil
				return createStep()
			},
			want: []string{`request "createProduct" has no operation`},
		},
		{
			name: "no driver for the protocol",
			broken: func(p *model.Project) model.Step {
				p.Requests["createProduct"].Operation = grpcOperation{}
				return createStep()
			},
			want: []string{`no driver for protocol "grpc"`},
		},
		{
			name: "step input does not resolve",
			broken: func(*model.Project) model.Step {
				call := createStep()
				call.Inputs["body.name"] = "{{nope}}"
				return call
			},
			want: []string{`input "body.name"`, "nope"},
		},
		{
			name:   "nil step",
			broken: func(*model.Project) model.Step { return nil },
			want:   []string{"unsupported kind of step"},
		},
		{
			name:   "nil request call",
			broken: func(*model.Project) model.Step { return (*model.RequestCall)(nil) },
			want:   []string{"the step is empty"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := testutil.ValidProject()
			step := tt.broken(p)
			d := testutil.NewFakeDriver().Otherwise(testutil.Reply(201, nil))
			res := runOne(newRunner(p, d), sellerScope(), step)

			if res.Status != report.Error {
				t.Errorf("step %s, want error", res.Status)
			}
			checkError(t, "step", res.Error, tt.want...)
			checkCalled(t, d)
		})
	}
}
