package engine

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/tapirtests/core/model"
	"github.com/tapirtests/core/report"
	"github.com/tapirtests/core/vars"
)

// runGroup runs a group and returns its result.
//
// parent is the scope of the parent group (for the root group — the top
// scope of the run). The group gets its own scope, a child of parent: its
// scenarios read and write it, nested groups only read it, so whatever a
// nested group saves stays in that group.
//
// path is the path of the group ("/root/products"). rest is the way down to
// the target of the run, the groups below this one, each a nested group of
// the previous; it is empty when this group is the target. A group on the
// way runs only its Setup, the next group of rest and its TearDown — this is
// the cascade from the root to the target. The target runs in full.
//
// The order is:
//
//  1. compute the initial variables of the group (Vars); if that fails,
//     nothing of the group runs, its TearDown included;
//  2. Setup, in order; a failed scenario stops it, and Main is skipped;
//  3. Main: its scenarios in order, a failed scenario stops them and the
//     nested groups are skipped; then the nested groups in order, each one
//     whatever happened to its siblings;
//  4. TearDown, always once Setup has started: every scenario runs, even
//     after one has failed.
//
// When ctx is canceled, nothing new starts: what has not run yet is
// skipped, and the TearDown sections still run, with their own context.
func (r *runner) runGroup(ctx context.Context, parent *vars.Scope, g *model.Group, path string, rest []*model.Group) *report.Group {
	start := time.Now()
	res := &report.Group{Name: g.Name, Path: path}
	r.emit(Event{Kind: GroupStarted, Path: path})

	// A group inside itself would recurse forever; the validator rejects
	// such a tree, the engine must not hang on it either.
	if !r.enter(g) {
		res.Error = cycleError(path)
		return r.finishGroup(res, start)
	}
	defer r.leave(g)

	scope := parent.Child()
	if err := r.initVars(scope, parent, g, path); err != nil {
		res.Error = err.Error()
		r.skipContent(res, g, path, rest)
		return r.finishGroup(res, start)
	}

	var ok bool
	res.Setup, ok = r.runSection(ctx, scope, path, SectionSetup, g.Setup, true)

	if len(rest) > 0 {
		next := rest[0]
		if ok {
			res.Groups = []*report.Group{r.runGroup(ctx, scope, next, childPath(path, next), rest[1:])}
		} else {
			res.Groups = []*report.Group{r.skipGroup(next, childPath(path, next), rest[1:])}
		}
	} else {
		if ok {
			res.Main, ok = r.runSection(ctx, scope, path, SectionMain, g.Main.Scenarios, true)
		} else {
			res.Main = r.skipSection(g.Main.Scenarios)
		}
		for i, child := range g.Main.Groups {
			switch {
			case child == nil:
				res.Groups = append(res.Groups, emptyGroup(path, i))
			case ok && ctx.Err() == nil:
				// A failed nested group does not stop its siblings.
				res.Groups = append(res.Groups, r.runGroup(ctx, scope, child, childPath(path, child), nil))
			default:
				res.Groups = append(res.Groups, r.skipGroup(child, childPath(path, child), nil))
			}
		}
	}

	if ctx.Err() != nil {
		// What is left skipped is not a success.
		res.Error = canceled
	}
	res.TearDown, _ = r.runSection(r.tearDownContext(ctx), scope, path, SectionTearDown, g.TearDown, false)
	return r.finishGroup(res, start)
}

func (r *runner) finishGroup(res *report.Group, start time.Time) *report.Group {
	res.Duration = report.Duration(time.Since(start))
	res.Rollup()
	r.emit(Event{Kind: GroupFinished, Path: res.Path, Group: res})
	return res
}

func childPath(path string, child *model.Group) string {
	return path + "/" + child.Name
}

// emptyGroup records a nil nested group of a broken model.
func emptyGroup(path string, i int) *report.Group {
	return &report.Group{
		Path:   path + "/",
		Status: report.Error,
		Error:  fmt.Sprintf("nested group %d of %s is empty", i, path),
	}
}

// initVars puts the initial variables of the group into its scope. They are
// resolved in the scope of the parent: a variable sees the variables of the
// parent groups, env and random, but not the other variables of its own
// group, so the order in which they are written does not matter. The random
// stream of the group is keyed by its path.
//
// In an isolated run, the variables of the target group that the user gave
// values for are not computed: the user's values, in the top scope, win.
func (r *runner) initVars(scope, parent *vars.Scope, g *model.Group, path string) error {
	if len(g.Vars) == 0 {
		return nil
	}
	resolver := vars.Resolver{Scope: parent, Env: r.env, Random: r.random.Derive(path)}
	values := make(map[string]any, len(g.Vars))
	// Names in a fixed order: random.* calls consume one stream.
	for _, name := range slices.Sorted(maps.Keys(g.Vars)) {
		if _, given := r.values[name]; given && path == r.isolatedPath {
			continue
		}
		value, err := resolver.Resolve(g.Vars[name])
		if err != nil {
			return fmt.Errorf("variable %q: %w", name, err)
		}
		values[name] = value
	}
	for name, value := range values {
		scope.Set(name, value)
	}
	return nil
}

// runSection runs the scenario calls of a section in order and reports
// whether all of them succeeded. With stopOnFailure, a failed scenario
// stops the section and the rest is skipped (Setup, Main); without it,
// every scenario runs (TearDown). Once ctx is canceled, the rest of the
// section is skipped and the section does not count as succeeded.
func (r *runner) runSection(ctx context.Context, scope *vars.Scope, path string, section Section, calls []model.ScenarioCall, stopOnFailure bool) ([]*report.Scenario, bool) {
	results := make([]*report.Scenario, 0, len(calls))
	ok := true
	for _, call := range calls {
		if ctx.Err() != nil || !ok && stopOnFailure {
			results = append(results, r.skipScenario(call))
			continue
		}
		res := r.runScenario(ctx, scope, path, section, call)
		results = append(results, res)
		if res.Status.IsFailure() {
			ok = false
		}
	}
	return results, ok && ctx.Err() == nil
}

func (r *runner) skipSection(calls []model.ScenarioCall) []*report.Scenario {
	results := make([]*report.Scenario, len(calls))
	for i, call := range calls {
		results[i] = r.skipScenario(call)
	}
	return results
}

// skipGroup records a group that does not run, with everything it would
// have run. rest has the same meaning as for runGroup.
func (r *runner) skipGroup(g *model.Group, path string, rest []*model.Group) *report.Group {
	res := &report.Group{Name: g.Name, Path: path, Status: report.Skipped}
	if !r.enter(g) {
		res.Error = cycleError(path)
		return res
	}
	defer r.leave(g)

	r.skipContent(res, g, path, rest)
	return res
}

func cycleError(path string) string {
	return fmt.Sprintf("group %s contains itself", path)
}

// skipContent fills a group result with the skipped content of the group.
func (r *runner) skipContent(res *report.Group, g *model.Group, path string, rest []*model.Group) {
	res.Setup = r.skipSection(g.Setup)
	if len(rest) > 0 {
		res.Groups = []*report.Group{r.skipGroup(rest[0], childPath(path, rest[0]), rest[1:])}
	} else {
		res.Main = r.skipSection(g.Main.Scenarios)
		for i, child := range g.Main.Groups {
			if child == nil {
				res.Groups = append(res.Groups, emptyGroup(path, i))
				continue
			}
			res.Groups = append(res.Groups, r.skipGroup(child, childPath(path, child), nil))
		}
	}
	res.TearDown = r.skipSection(g.TearDown)
}
