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
}
