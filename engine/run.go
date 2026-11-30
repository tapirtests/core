package engine

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"strings"
	"time"

	"github.com/tapirtests/core/model"
	"github.com/tapirtests/core/protocol"
	"github.com/tapirtests/core/random"
	"github.com/tapirtests/core/report"
	"github.com/tapirtests/core/vars"
)

// DefaultTearDownTimeout is how long TearDown sections may still run after
// the run was canceled.
const DefaultTearDownTimeout = 60 * time.Second

// rootPath is the path of the root group.
const rootPath = "/root"

// Options configure a run.
type Options struct {
	// Drivers perform the calls of requests, by protocol. Required.
	Drivers *protocol.Registry
	// Env holds the values of env variables: {{env.NAME}}.
	Env map[string]string

	// Target is what to run:
	//
	//	"" or "/root"                       the whole project
	//	"/root/products"                    a group, after the Setup of its parents
	//	                                    and before their TearDown
	//	"/root/products:productLifecycle"   one scenario call of a group, by alias;
	//	                                    always isolated
	Target string
	// Isolated runs the target without its parent groups: their Setup and
	// TearDown do not run, and Values stand in for what they would have
	// provided.
	Isolated bool
	// Values are variables given by the user for an isolated run. They form
	// the top scope and win over the initial variables of the target group
	// with the same names. Only allowed for an isolated run.
	Values map[string]any

	// Seed reproduces the random data of an earlier run; 0 picks a new seed.
	// The seed of the run is in the report.
	Seed uint64
	// StepTimeout limits a call of a step that sets no timeout of its own;
	// 0 means DefaultStepTimeout.
	StepTimeout time.Duration
	// TearDownTimeout is how long TearDown sections may still run after ctx
	// is canceled; 0 means DefaultTearDownTimeout.
	TearDownTimeout time.Duration

	// Observer is told about the run as it goes; may be nil.
	Observer Observer
}

// Run runs a project and returns its report.
//
// The project must be valid: the engine does not run the validator. It
// returns an error only if the run cannot start — no root group, no
// drivers, an unknown target, a base URL that does not resolve. Everything
// that goes wrong once the run has started is in the report.
//
// Canceling ctx stops the run: nothing new starts in Setup and Main, what has
// not run is skipped, and the TearDown sections of the groups that started
// still run, for up to TearDownTimeout. The report of a canceled run has an
// error and the Error status.
func Run(ctx context.Context, project *model.Project, opts Options) (*report.Run, error) {
	if project == nil || project.Root == nil {
		return nil, errors.New("the project has no root group")
	}
	if opts.Drivers == nil {
		return nil, errors.New("no protocol drivers")
	}
	t, err := findTarget(project.Root, opts.Target)
	if err != nil {
		return nil, err
	}
	isolated := opts.Isolated || t.call != nil
	if len(opts.Values) > 0 && !isolated {
		return nil, errors.New("values can only be given for an isolated run")
	}

	seed := opts.Seed
	for seed == 0 {
		seed = rand.Uint64()
	}
	r := &runner{
		project:     project,
		drivers:     opts.Drivers,
		env:         lookup(opts.Env),
		random:      random.New(seed),
		stepTimeout: orDefault(opts.StepTimeout, DefaultStepTimeout),
		observer:    opts.Observer,
	}
	if r.baseURL, err = resolveBaseURL(project.BaseURL, r.env); err != nil {
		return nil, err
	}
	tearDown, stop := newTearDownContext(ctx, orDefault(opts.TearDownTimeout, DefaultTearDownTimeout))
	defer stop()
	r.tearDown = tearDown

	top := vars.NewScope()
	if isolated {
		for name, value := range opts.Values {
			top.Set(name, value)
		}
		r.values = opts.Values
		r.isolatedPath = t.path
	}

	run := &report.Run{Target: t.String(), Isolated: isolated, Seed: seed, StartedAt: time.Now()}
	started := *run
	r.emit(Event{Kind: RunStarted, Run: &started})

	switch {
	case t.call != nil:
		run.Scenario, run.Error = r.runIsolatedScenario(ctx, top, t)
	case isolated:
		run.Root = r.runGroup(ctx, top, t.group, t.path, nil)
	default:
		run.Root = r.runGroup(ctx, top, project.Root, rootPath, t.way)
	}
	if ctx.Err() != nil {
		run.Error = canceled
	}

	run.FinishedAt = time.Now()
	run.Duration = report.Duration(run.FinishedAt.Sub(run.StartedAt))
	run.Rollup()
	r.emit(Event{Kind: RunFinished, Run: run})
	return run, nil
}

// runIsolatedScenario runs one scenario call of the target group alone. The
// group is entered only to compute its initial variables; its sections do
// not run. The second result is an error of the run.
func (r *runner) runIsolatedScenario(ctx context.Context, top *vars.Scope, t target) (*report.Scenario, string) {
	scope := top.Child()
	if err := r.initVars(scope, top, t.group, t.path); err != nil {
		return r.skipScenario(*t.call), fmt.Sprintf("group %s: %v", t.path, err)
	}
	return r.runScenario(ctx, scope, t.path, t.section, *t.call), ""
}

// target is a resolved Options.Target.
type target struct {
	path  string       // path of the target group, or of the group of the call
	group *model.Group // that group
	// way are the groups below the root down to group, each a nested group
	// of the previous; empty for the root.
	way []*model.Group
	// call is the target scenario call, nil if the target is a group.
	call    *model.ScenarioCall
	section Section // section of call
}

func (t target) String() string {
	if t.call != nil {
		return streamKey(t.path, t.call.GetAlias())
	}
	return t.path
}

// findTarget finds the target named by s in the tree of root.
func findTarget(root *model.Group, s string) (target, error) {
	groupPath, alias, isCall := strings.Cut(s, ":")
	if groupPath == "" {
		groupPath = rootPath
	}
	if groupPath != rootPath && !strings.HasPrefix(groupPath, rootPath+"/") {
		return target{}, fmt.Errorf("target %q: a group path starts with %s", s, rootPath)
	}

	t := target{path: rootPath, group: root}
	if groupPath != rootPath {
		for _, name := range strings.Split(strings.TrimPrefix(groupPath, rootPath+"/"), "/") {
			next := nestedGroup(t.group, name)
			if next == nil {
				return target{}, fmt.Errorf("target %q: group %s has no nested group %q", s, t.path, name)
			}
			t.group, t.path = next, t.path+"/"+name
			t.way = append(t.way, next)
		}
	}

	if isCall {
		sections := []struct {
			section Section
			calls   []model.ScenarioCall
		}{
			{SectionSetup, t.group.Setup},
			{SectionMain, t.group.Main.Scenarios},
			{SectionTearDown, t.group.TearDown},
		}
		for _, sec := range sections {
			for i := range sec.calls {
				if sec.calls[i].GetAlias() == alias {
					t.call, t.section = &sec.calls[i], sec.section
					return t, nil
				}
			}
		}
		return target{}, fmt.Errorf("target %q: group %s has no scenario call %q", s, t.path, alias)
	}
	return t, nil
}

func nestedGroup(g *model.Group, name string) *model.Group {
	for _, child := range g.Main.Groups {
		if child != nil && child.Name == name {
			return child
		}
	}
	return nil
}

// resolveBaseURL resolves the base URL of the project once for the run. It
// may use env, nothing else: there is no scope and no random data yet.
func resolveBaseURL(template string, env func(string) (string, bool)) (string, error) {
	value, err := vars.Resolver{Scope: vars.NewScope(), Env: env}.Resolve(template)
	if err != nil {
		return "", fmt.Errorf("base URL: %w", err)
	}
	s, ok := value.(string)
	if !ok {
		return "", fmt.Errorf("base URL: %q gives a %T, not a string", template, value)
	}
	return s, nil
}

// newTearDownContext returns the context for the TearDown sections of a
// run. It is not canceled with ctx, but once ctx is done it ends after
// timeout. stop releases it when the run is over.
func newTearDownContext(ctx context.Context, timeout time.Duration) (tearDown context.Context, stop func()) {
	tearDown, cancel := context.WithCancel(context.WithoutCancel(ctx))
	done := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			timer := time.NewTimer(timeout)
			defer timer.Stop()
			select {
			case <-timer.C:
				cancel()
			case <-done:
			}
		case <-done:
		}
	}()
	return tearDown, func() {
		close(done)
		cancel()
	}
}

func lookup(env map[string]string) func(string) (string, bool) {
	return func(name string) (string, bool) {
		value, ok := env[name]
		return value, ok
	}
}

func orDefault(d, def time.Duration) time.Duration {
	if d <= 0 {
		return def
	}
	return d
}
