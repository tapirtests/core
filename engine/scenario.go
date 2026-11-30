package engine

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/tapirtests/core/model"
	"github.com/tapirtests/core/report"
	"github.com/tapirtests/core/vars"
)

// streamKey is the key of the random stream of a scenario call: the path of
// the group and the alias of the call. ':' cannot appear in group names and
// aliases, so a call key never equals the path of a group or another call.
func streamKey(groupPath, alias string) string {
	return groupPath + ":" + alias
}

// runScenario runs one scenario call of a group.
//
// group is the scope of the group the call belongs to, groupPath its path
// ("/root/products"). The scenario gets its own scope, a child of group:
// its inputs and the values its steps extract live there and disappear when
// it ends. If the scenario succeeds, its outputs are saved into group.
//
// The order is:
//
//  1. bind the inputs: every input takes its value from the call, else from
//     the group scope by name, else from its default; an input that gets no
//     value is an error, and no step runs;
//  2. run the steps in order; a step that fails without ignoring errors
//     stops the scenario, and the remaining steps are skipped;
//  3. compute the outputs and save them into the group scope. A failed
//     scenario saves nothing.
//
// If ctx is canceled between steps, the scenario stops with an error: it
// did not finish.
func (r *runner) runScenario(ctx context.Context, group *vars.Scope, groupPath string, section Section, call model.ScenarioCall) *report.Scenario {
	start := time.Now()
	alias := call.GetAlias()
	res := &report.Scenario{Alias: alias, ScenarioID: string(call.ScenarioID)}
	at := Event{Path: groupPath, Section: section, Alias: alias}
	r.emit(at.with(ScenarioStarted))
	defer func() { r.emit(at.with(ScenarioFinished, res)) }()

	def := r.project.Scenarios[call.ScenarioID]
	if def == nil {
		res.Error = fmt.Sprintf("scenario %q is not defined", call.ScenarioID)
		return finishScenario(res, start)
	}

	// One stream serves the whole call: its inputs, steps and outputs.
	rnd := r.random.Derive(streamKey(groupPath, alias))
	// Call inputs are written in the group, so they are resolved in the
	// group scope; everything else — in the scope of the scenario.
	caller := vars.Resolver{Scope: group, Env: r.env, Random: rnd}
	local := vars.Resolver{Scope: group.Child(), Env: r.env, Random: rnd}

	err := bindInputs(def, call, caller, local)
	if err != nil {
		res.Error = err.Error()
	}

	stopped := err != nil
	res.Steps = make([]*report.Step, 0, len(def.Steps))
	for _, step := range def.Steps {
		if !stopped && ctx.Err() != nil {
			res.Error = canceled
			stopped = true
		}
		if stopped {
			res.Steps = append(res.Steps, skippedStep(step))
			continue
		}
		stepAt := at
		stepAt.StepID = newStepResult(step).ID
		r.emit(stepAt.with(StepStarted))
		stepRes := r.runStep(ctx, local, step)
		r.emit(stepAt.with(StepFinished, stepRes))
		res.Steps = append(res.Steps, stepRes)
		stopped = stepRes.Failed()
	}

	if !stopped {
		outputs, err := computeOutputs(def, local)
		if err != nil {
			res.Error = err.Error()
		} else {
			vars.StoreOutputs(group, alias, outputs, call.Outputs)
		}
	}
	return finishScenario(res, start)
}

// skipScenario records a scenario call that does not run, with its steps,
// so the report shows everything that was planned.
func (r *runner) skipScenario(call model.ScenarioCall) *report.Scenario {
	res := &report.Scenario{Alias: call.GetAlias(), ScenarioID: string(call.ScenarioID), Status: report.Skipped}
	if def := r.project.Scenarios[call.ScenarioID]; def != nil {
		res.Steps = make([]*report.Step, len(def.Steps))
		for i, step := range def.Steps {
			res.Steps[i] = skippedStep(step)
		}
	}
	return res
}

func finishScenario(res *report.Scenario, start time.Time) *report.Scenario {
	res.Duration = report.Duration(time.Since(start))
	res.Rollup()
	return res
}

// bindInputs puts the inputs of the scenario into its scope. Each input
// takes its value, in this order:
//
//  1. from the inputs of the call, resolved in the group scope;
//  2. from the group scope, a variable with the same name;
//  3. from the default of the input, resolved in the scenario scope, so a
//     default may use the inputs declared before it.
//
// All inputs that got no value are reported together.
func bindInputs(def *model.ScenarioDef, call model.ScenarioCall, caller, local vars.Resolver) error {
	declared := make(map[string]bool, len(def.Inputs))
	for _, in := range def.Inputs {
		declared[in.Name] = true
	}
	for _, name := range slices.Sorted(maps.Keys(call.Inputs)) {
		if !declared[name] {
			return fmt.Errorf("scenario %q has no input %q", def.ID, name)
		}
	}

	var missing []string
	for _, in := range def.Inputs {
		var (
			value any
			err   error
		)
		if v, ok := call.Inputs[in.Name]; ok {
			value, err = caller.Resolve(v)
		} else if v, ok := caller.Scope.Get(in.Name); ok {
			value = v
		} else if in.HasDefault {
			value, err = local.Resolve(in.Default)
		} else {
			missing = append(missing, in.Name)
			continue
		}
		if err != nil {
			return fmt.Errorf("input %q: %w", in.Name, err)
		}
		local.Scope.Set(in.Name, value)
	}

	if len(missing) > 0 {
		quoted := make([]string, len(missing))
		for i, name := range missing {
			quoted[i] = fmt.Sprintf("%q", name)
		}
		subject := "input " + quoted[0] + " is"
		if len(missing) > 1 {
			subject = "inputs " + strings.Join(quoted, ", ") + " are"
		}
		return fmt.Errorf("%s not provided: pass a value in the call, set a group variable with the same name or give the input a default", subject)
	}
	return nil
}

// computeOutputs evaluates the outputs of the scenario in its scope. If one
// of them fails, none is returned: a scenario saves all its outputs or none.
func computeOutputs(def *model.ScenarioDef, local vars.Resolver) ([]vars.Output, error) {
	outputs := make([]vars.Output, 0, len(def.Outputs))
	for _, out := range def.Outputs {
		value, err := local.Resolve(out.Value)
		if err != nil {
			return nil, fmt.Errorf("output %q: %w", out.Name, err)
		}
		outputs = append(outputs, vars.Output{Name: out.Name, Value: value})
	}
	return outputs, nil
}
