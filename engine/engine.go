// Package engine runs a project: it executes scenarios and groups against an
// API through protocol drivers and records what happened in a report.
//
// The engine does not validate the project — a shell runs the validator
// before a run. On a broken model it does not panic either: whatever cannot
// be executed becomes an error of the step, scenario or group it belongs to.
//
// Execution rules:
//
//   - a scenario binds its inputs, runs its steps in order and computes its
//     outputs; a failed step stops it, unless the step ignores errors;
//   - a step resolves its inputs, calls the driver, evaluates all its
//     assertions and only then, if every assertion passed, extracts values
//     into the scenario scope.
package engine

import (
	"context"
	"time"

	"github.com/tapirtests/core/model"
	"github.com/tapirtests/core/protocol"
	"github.com/tapirtests/core/random"
)

// DefaultStepTimeout limits a call of a step that sets no timeout of its own.
const DefaultStepTimeout = 30 * time.Second

// runner holds what every part of one run needs. It lives for one run only;
// the project is never modified.
type runner struct {
	project *model.Project
	drivers *protocol.Registry
	// env returns the value of an env variable.
	env func(name string) (value string, ok bool)
	// random is the root stream of the run; every scenario call derives its
	// own stream from it.
	random *random.Generator
	// baseURL is the base address of the API, already resolved.
	baseURL     string
	stepTimeout time.Duration
	observer    Observer

	// tearDown is the context of TearDown sections: it is not canceled with
	// the run, so cleanup still happens after a cancellation, but it ends a
	// tear-down timeout after the run was canceled. nil means the context of
	// the run.
	tearDown context.Context

	// values are the values the user gave for an isolated run, and
	// isolatedPath the group whose variables they override. They are stored
	// in the top scope; the initial variables of that group with the same
	// names are not computed, so the user's values win.
	values       map[string]any
	isolatedPath string

	// active holds the groups on the way from the root to the group being
	// run, to catch a group nested in itself.
	active map[*model.Group]bool
}

// enter marks a group as being on the current way down the tree. It reports
// false if the group is already there: the tree has a cycle.
func (r *runner) enter(g *model.Group) bool {
	if r.active[g] {
		return false
	}
	if r.active == nil {
		r.active = make(map[*model.Group]bool)
	}
	r.active[g] = true
	return true
}

// leave undoes enter once the group is done.
func (r *runner) leave(g *model.Group) { delete(r.active, g) }

// tearDownContext returns the context for the TearDown of a group.
func (r *runner) tearDownContext(ctx context.Context) context.Context {
	if r.tearDown != nil {
		return r.tearDown
	}
	return ctx
}

// canceled is the error of a scenario or a run that was stopped by a
// cancellation.
const canceled = "the run was canceled"
