package engine

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/tapirtests/core/internal/testutil"
	"github.com/tapirtests/core/model"
	"github.com/tapirtests/core/protocol"
	"github.com/tapirtests/core/report"
)

// shopDriver answers the requests of testutil.ValidProject as a correct API
// would.
func shopDriver() *testutil.FakeDriver {
	product := testutil.JSON(`{"id": 57, "name": "Phone", "price": 412}`)
	return testutil.NewFakeDriver().
		On("login", testutil.Answer{Func: func(req *protocol.Request) testutil.Answer {
			return testutil.Reply(200, map[string]any{"token": req.Inputs["body.username"].(string) + "-token"})
		}}).
		On("createProduct", testutil.Answer{Func: func(req *protocol.Request) testutil.Answer {
			if req.Inputs["auth.bearer"] == nil {
				return testutil.Reply(401, testutil.JSON(`{"message": "no token"}`))
			}
			return testutil.Reply(201, product)
		}}).
		On("getProduct", testutil.Reply(200, product)).
		On("deleteProduct", testutil.Reply(403, nil), testutil.Reply(204, nil), testutil.Reply(404, nil))
}

func options(d *testutil.FakeDriver) Options {
	return Options{Drivers: protocol.NewRegistry(d), Env: testEnv}
}

func mustRun(t *testing.T, ctx context.Context, p *model.Project, opts Options) *report.Run {
	t.Helper()
	run, err := Run(ctx, p, opts)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	return run
}

func TestRunWholeProject(t *testing.T) {
	d := shopDriver()
	before := time.Now()
	run := mustRun(t, context.Background(), testutil.ValidProject(), options(d))

	if run.Status != report.Passed || !run.OK() || run.Error != "" {
		t.Fatalf("run %s, error %q: %v", run.Status, run.Error, describe(run.Root))
	}
	if run.Target != "/root" || run.Isolated || run.Seed == 0 || run.Scenario != nil {
		t.Errorf("run = %+v", run)
	}
	if run.StartedAt.Before(before) || run.FinishedAt.Before(run.StartedAt) {
		t.Errorf("started %v, finished %v", run.StartedAt, run.FinishedAt)
	}
	want := report.Summary{
		Scenarios: report.Counts{Passed: 5},
		Steps:     report.Counts{Passed: 8},
	}
	if run.Summary != want {
		t.Errorf("summary = %+v, want %+v", run.Summary, want)
	}
	// The base URL is resolved from env and reaches the driver.
	if calls := d.Calls(); calls[0].BaseURL != testBaseURL {
		t.Errorf("base URL = %q", calls[0].BaseURL)
	}
}

// The seed is reported; the same seed gives the same data, no seed gives a
// new one.
func TestRunSeed(t *testing.T) {
	p := treeProject(&model.Group{Name: "root", Main: model.Main{Scenarios: []model.ScenarioCall{use("x", "{{random.string(16)}}")}}})
	value := func(seed uint64) (uint64, any) {
		d := tagDriver()
		opts := options(d)
		opts.Seed = seed
		run := mustRun(t, context.Background(), p, opts)
		v, _ := sent(t, d, "call", 0, "body.value")
		return run.Seed, v
	}

	seed, first := value(42)
	if seed != 42 {
		t.Errorf("seed = %d, want 42", seed)
	}
	if _, again := value(42); again != first {
		t.Errorf("same seed: %v, then %v", first, again)
	}
	seed1, v1 := value(0)
	seed2, v2 := value(0)
	if seed1 == 0 || seed1 == seed2 || v1 == v2 {
		t.Errorf("no seed: seeds %d and %d, values %v and %v", seed1, seed2, v1, v2)
	}
	// A picked seed reproduces its run.
	if _, again := value(seed1); again != v1 {
		t.Errorf("seed %d: %v, then %v", seed1, v1, again)
	}
}

func TestRunTargetGroup(t *testing.T) {
	d := tagDriver()
	opts := options(d)
	opts.Target = "/root/a/b"
	run := mustRun(t, context.Background(), treeProject(cascadeTree()), opts)

	checkTags(t, d, "rs", "as", "bs", "bm", "cm", "bt", "at", "rt")
	if run.Target != "/root/a/b" || run.Isolated || run.Root.Path != "/root" {
		t.Errorf("run = %+v", run)
	}

	// No target and "/root" both run everything.
	for _, target := range []string{"", "/root"} {
		d := tagDriver()
		opts := options(d)
		opts.Target = target
		run := mustRun(t, context.Background(), treeProject(cascadeTree()), opts)
		checkTags(t, d, "rs", "rm", "as", "am", "bs", "bm", "cm", "bt", "at", "om", "rt")
		if run.Target != "/root" {
			t.Errorf("target %q reported as %q", target, run.Target)
		}
	}
}

// An isolated group runs alone: its parents do not run, the user's values
// stand in for them.
func TestRunIsolatedGroup(t *testing.T) {
	root := cascadeTree()
	b := root.Main.Groups[0].Main.Groups[0]
	b.Main.Scenarios = append(b.Main.Scenarios, use("needsParent", "{{fromParent}}"))

	d := tagDriver()
	opts := options(d)
	opts.Target, opts.Isolated = "/root/a/b", true
	opts.Values = map[string]any{"fromParent": "user"}
	run := mustRun(t, context.Background(), treeProject(root), opts)

	checkTags(t, d, "bs", "bm", "needsParent", "cm", "bt")
	if !run.Isolated || run.Status != report.Passed || run.Root.Path != "/root/a/b" {
		t.Errorf("run %+v, report %v", run, describe(run.Root))
	}
	if v, _ := sent(t, d, "call", 2, "body.value"); v != "user" {
		t.Errorf("value = %#v, want the user's", v)
	}
}

// One scenario call runs alone, always isolated; its inputs that would come
// from the group are given by the user.
func TestRunIsolatedScenario(t *testing.T) {
	d := lifecycleDriver()
	opts := options(d)
	opts.Target = "/root/products:productLifecycle"
	opts.Values = map[string]any{"sellerToken": "s", "userToken": "u"}
	run := mustRun(t, context.Background(), testutil.ValidProject(), opts)

	if run.Status != report.Passed || !run.Isolated || run.Root != nil || run.Scenario == nil {
		t.Fatalf("run = %+v", run)
	}
	if run.Target != "/root/products:productLifecycle" || run.Scenario.Alias != "productLifecycle" {
		t.Errorf("target %q, alias %q", run.Target, run.Scenario.Alias)
	}
	checkCalled(t, d, "createProduct", "getProduct", "deleteProduct", "deleteProduct")
	if v, _ := sent(t, d, "createProduct", 0, "auth.bearer"); v != "s" {
		t.Errorf("auth.bearer = %#v", v)
	}
	if run.Summary.Scenarios.Passed != 1 {
		t.Errorf("summary = %+v", run.Summary)
	}

	// Without the values the inputs are missing.
	opts.Values = nil
	run = mustRun(t, context.Background(), testutil.ValidProject(), opts)
	if run.Status != report.Error {
		t.Errorf("run %s, want error", run.Status)
	}
	checkError(t, "scenario", run.Scenario.Error, `"sellerToken", "userToken"`)
}

// Calls of Setup and TearDown can be targets too.
func TestRunIsolatedScenarioOfTearDown(t *testing.T) {
	d := testutil.NewFakeDriver().On("deleteProduct", testutil.Reply(404, nil))
	opts := options(d)
	opts.Target = "/root/products:cleanupProduct"
	opts.Values = map[string]any{"sellerToken": "s", "productLifecycle": map[string]any{"productId": num("57")}}
	run := mustRun(t, context.Background(), testutil.ValidProject(), opts)

	if run.Status != report.Passed {
		t.Fatalf("run %s: %+v", run.Status, run.Scenario)
	}
	if v, _ := sent(t, d, "deleteProduct", 0, "path.id"); v != num("57") {
		t.Errorf("path.id = %#v", v)
	}
}

// The user's values win over the initial variables of the target group; the
// other variables are computed as usual.
func TestRunValuesOverrideTargetVars(t *testing.T) {
	root := &model.Group{Name: "root", Main: model.Main{Groups: []*model.Group{{
		Name:  "a",
		Vars:  map[string]model.Value{"given": "from-vars", "other": "computed"},
		Setup: []model.ScenarioCall{use("given", "{{given}}"), use("other", "{{other}}")},
		Main:  model.Main{Scenarios: []model.ScenarioCall{use("call", "{{given}}")}},
	}}}}
	for _, target := range []string{"/root/a", "/root/a:call"} {
		t.Run(target, func(t *testing.T) {
			d := tagDriver()
			opts := options(d)
			opts.Target, opts.Isolated = target, true
			opts.Values = map[string]any{"given": "from-user"}
			run := mustRun(t, context.Background(), treeProject(root), opts)
			if run.Status != report.Passed {
				t.Fatalf("run %s", run.Status)
			}
			for _, c := range d.Calls() {
				want := "from-user"
				if c.Inputs["body.tag"] == "other" {
					want = "computed"
				}
				if c.Inputs["body.value"] != want {
					t.Errorf("%v sent %#v, want %q", c.Inputs["body.tag"], c.Inputs["body.value"], want)
				}
			}
		})
	}
}

// The variables of the group of an isolated scenario are computed: if they
// fail, the scenario does not run.
func TestRunIsolatedScenarioVarsError(t *testing.T) {
	root := &model.Group{Name: "root", Main: model.Main{Groups: []*model.Group{{
		Name: "a",
		Vars: map[string]model.Value{"v": "{{nope}}"},
		Main: model.Main{Scenarios: []model.ScenarioCall{run("x")}},
	}}}}
	d := tagDriver()
	opts := options(d)
	opts.Target = "/root/a:x"
	run := mustRun(t, context.Background(), treeProject(root), opts)

	checkTags(t, d)
	if run.Status != report.Error || run.Scenario.Status != report.Skipped {
		t.Errorf("run %s, scenario %s", run.Status, run.Scenario.Status)
	}
	checkError(t, "run", run.Error, "group /root/a", `variable "v"`)
}

// An isolated run gets the same random data as the full run: the streams
// depend on the place of a call, not on what ran before.
func TestRunIsolatedSameData(t *testing.T) {
	root := &model.Group{
		Name:  "root",
		Setup: []model.ScenarioCall{use("first", "{{random.string(16)}}")},
		Main: model.Main{Groups: []*model.Group{{
			Name: "a",
			Vars: map[string]model.Value{"v": "{{random.string(16)}}"},
			Main: model.Main{Scenarios: []model.ScenarioCall{use("x", "{{random.string(16)}}"), use("y", "{{v}}")}},
		}}},
	}
	values := func(target string, isolated bool) map[string]any {
		d := tagDriver()
		opts := options(d)
		opts.Seed, opts.Target, opts.Isolated = 7, target, isolated
		mustRun(t, context.Background(), treeProject(root), opts)
		out := make(map[string]any)
		for _, c := range d.Calls() {
			out[c.Inputs["body.tag"].(string)] = c.Inputs["body.value"]
		}
		return out
	}

	full := values("", false)
	group := values("/root/a", true)
	scenario := values("/root/a:x", true)
	if group["x"] != full["x"] || group["y"] != full["y"] {
		t.Errorf("isolated group got %v, full run %v", group, full)
	}
	if scenario["x"] != full["x"] {
		t.Errorf("isolated scenario got %v, full run %v", scenario["x"], full["x"])
	}
}

func TestRunErrors(t *testing.T) {
	d := tagDriver()
	tests := []struct {
		name    string
		project *model.Project
		opts    func(o *Options)
		want    string
	}{
		{"no project", nil, nil, "no root group"},
		{"no root", &model.Project{}, nil, "no root group"},
		{"no drivers", treeProject(cascadeTree()), func(o *Options) { o.Drivers = nil }, "no protocol drivers"},
		{"not under the root", treeProject(cascadeTree()), func(o *Options) { o.Target = "/a" }, "a group path starts with /root"},
		{"unknown group", treeProject(cascadeTree()), func(o *Options) { o.Target = "/root/a/x" }, `group /root/a has no nested group "x"`},
		{"trailing slash", treeProject(cascadeTree()), func(o *Options) { o.Target = "/root/" }, `group /root has no nested group ""`},
		{"unknown call", treeProject(cascadeTree()), func(o *Options) { o.Target = "/root/a:nope" }, `group /root/a has no scenario call "nope"`},
		{"values without isolation", treeProject(cascadeTree()), func(o *Options) { o.Values = map[string]any{"x": 1} }, "only be given for an isolated run"},
		{"base URL does not resolve", testutil.ValidProject(), func(o *Options) { o.Env = nil }, "base URL"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts := options(d)
			if tt.opts != nil {
				tt.opts(&opts)
			}
			run, err := Run(context.Background(), tt.project, opts)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error = %v, want one with %q", err, tt.want)
			}
			if run != nil {
				t.Errorf("run = %+v, want none", run)
			}
		})
	}
	checkTags(t, d)
}

func TestRunStepTimeout(t *testing.T) {
	d := testutil.NewFakeDriver().On("call", testutil.Reply(200, nil).After(time.Minute))
	opts := options(d)
	opts.StepTimeout = 20 * time.Millisecond
	run := mustRun(t, context.Background(), treeProject(&model.Group{Name: "root", Main: model.Main{Scenarios: []model.ScenarioCall{run("x")}}}), opts)

	if step := run.Root.Main[0].Steps[0]; step.Error != "timeout: no response within 20ms" {
		t.Errorf("step error = %q", step.Error)
	}
}

// eventLog records the events of a run as short lines.
type eventLog struct{ lines []string }

func (l *eventLog) observe(e Event) {
	parts := []string{string(e.Kind)}
	for _, part := range []string{e.Path, string(e.Section), e.Alias, e.StepID} {
		if part != "" {
			parts = append(parts, part)
		}
	}
	var status report.Status
	switch {
	case e.Step != nil:
		status = e.Step.Status
	case e.Scenario != nil:
		status = e.Scenario.Status
	case e.Group != nil:
		status = e.Group.Status
	case e.Run != nil && e.Kind == RunFinished:
		status = e.Run.Status
	}
	if status != "" {
		parts = append(parts, "→", string(status))
	}
	l.lines = append(l.lines, strings.Join(parts, " "))
}

func TestRunEvents(t *testing.T) {
	root := &model.Group{
		Name:  "root",
		Setup: []model.ScenarioCall{run("rs")},
		Main: model.Main{
			Scenarios: []model.ScenarioCall{run("rm"), run("skippedByFailure")},
			Groups:    []*model.Group{{Name: "a", Main: model.Main{Scenarios: []model.ScenarioCall{run("am")}}}},
		},
		TearDown: []model.ScenarioCall{run("rt")},
	}
	var log eventLog
	var started *report.Run
	opts := options(tagDriver("rm"))
	opts.Seed = 5
	opts.Observer = func(e Event) {
		if e.Kind == RunStarted {
			started = e.Run
		}
		log.observe(e)
	}
	run := mustRun(t, context.Background(), treeProject(root), opts)

	want := []string{
		"runStarted",
		"groupStarted /root",
		"scenarioStarted /root setup rs",
		"stepStarted /root setup rs call",
		"stepFinished /root setup rs call → passed",
		"scenarioFinished /root setup rs → passed",
		"scenarioStarted /root main rm",
		"stepStarted /root main rm call",
		"stepFinished /root main rm call → failed",
		"scenarioFinished /root main rm → failed",
		// skippedByFailure and /root/a are skipped: no events.
		"scenarioStarted /root tearDown rt",
		"stepStarted /root tearDown rt call",
		"stepFinished /root tearDown rt call → passed",
		"scenarioFinished /root tearDown rt → passed",
		"groupFinished /root → failed",
		"runFinished → failed",
	}
	if !reflect.DeepEqual(log.lines, want) {
		t.Errorf("events:\n  %s\nwant:\n  %s", strings.Join(log.lines, "\n  "), strings.Join(want, "\n  "))
	}
	// The start event has what is known at the start, and is not the final
	// report changing under the observer.
	if started == nil || started.Seed != 5 || started.Target != "/root" || started.StartedAt.IsZero() ||
		started == run || started.Status != "" {
		t.Errorf("start event run = %+v", started)
	}
}

// Canceling stops what is running and skips the rest; TearDown still runs.
func TestRunCancel(t *testing.T) {
	tests := []struct {
		name   string
		at     string // the call that cancels the run
		ran    []string
		report []string
	}{
		{
			name: "in the root Main",
			at:   "rm1",
			ran:  []string{"rs1", "rs2", "rm1", "rt1", "rt2"},
			report: []string{
				"/root:error",
				"/root setup rs1:passed", "/root setup rs2:passed",
				"/root main rm1:error", "/root main rm2:skipped",
				"/root/a:skipped", "/root/a setup as:skipped", "/root/a main am:skipped", "/root/a teardown at:skipped",
				"/root/b:skipped", "/root/b main bm:skipped", "/root/b teardown bt:skipped",
				"/root teardown rt1:passed", "/root teardown rt2:passed",
			},
		},
		{
			name: "in the Setup",
			at:   "rs1",
			ran:  []string{"rs1", "rt1", "rt2"},
			report: []string{
				"/root:error",
				"/root setup rs1:error", "/root setup rs2:skipped",
				"/root main rm1:skipped", "/root main rm2:skipped",
				"/root/a:skipped", "/root/a setup as:skipped", "/root/a main am:skipped", "/root/a teardown at:skipped",
				"/root/b:skipped", "/root/b main bm:skipped", "/root/b teardown bt:skipped",
				"/root teardown rt1:passed", "/root teardown rt2:passed",
			},
		},
		{
			name: "in a nested group",
			at:   "as",
			ran:  []string{"rs1", "rs2", "rm1", "rm2", "as", "at", "rt1", "rt2"},
			report: []string{
				"/root:error",
				"/root setup rs1:passed", "/root setup rs2:passed",
				"/root main rm1:passed", "/root main rm2:passed",
				"/root/a:error", "/root/a setup as:error", "/root/a main am:skipped", "/root/a teardown at:passed",
				"/root/b:skipped", "/root/b main bm:skipped", "/root/b teardown bt:skipped",
				"/root teardown rt1:passed", "/root teardown rt2:passed",
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			d := testutil.NewFakeDriver().On("call", testutil.Answer{Func: func(req *protocol.Request) testutil.Answer {
				if req.Inputs["body.tag"] == tt.at {
					cancel() // the call sees its context canceled
				}
				return testutil.Reply(200, nil)
			}})
			run := mustRun(t, ctx, treeProject(fullTree()), options(d))

			checkTags(t, d, tt.ran...)
			checkReport(t, run.Root, tt.report...)
			if run.Status != report.Error || run.Error != "the run was canceled" {
				t.Errorf("run %s, error %q", run.Status, run.Error)
			}
		})
	}
}

// Canceled between two steps, a scenario stops with an error; the steps it
// did not get to are skipped.
func TestRunCancelBetweenSteps(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	opts := options(lifecycleDriver())
	opts.Target = "/root/products:productLifecycle"
	opts.Values = map[string]any{"sellerToken": "s", "userToken": "u"}
	opts.Observer = func(e Event) {
		if e.Kind == StepFinished && e.StepID == "create" {
			cancel()
		}
	}
	run := mustRun(t, ctx, testutil.ValidProject(), opts)

	sc := run.Scenario
	checkStatuses(t, sc, "create:passed", "get-as-user:skipped", "delete-as-user:skipped", "delete-as-seller:skipped")
	if sc.Status != report.Error || sc.Error != "the run was canceled" {
		t.Errorf("scenario %s, error %q", sc.Status, sc.Error)
	}
}

// After a cancellation, TearDown gets TearDownTimeout to finish; what is
// still running then is stopped, and the rest of the TearDown is skipped.
func TestRunTearDownTimeout(t *testing.T) {
	root := &model.Group{
		Name:     "root",
		Main:     model.Main{Scenarios: []model.ScenarioCall{run("m")}},
		TearDown: []model.ScenarioCall{run("slow"), run("after")},
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	d := testutil.NewFakeDriver().On("call", testutil.Answer{Func: func(req *protocol.Request) testutil.Answer {
		switch req.Inputs["body.tag"] {
		case "m":
			cancel()
		case "slow":
			return testutil.Reply(200, nil).After(time.Minute)
		}
		return testutil.Reply(200, nil)
	}})
	opts := options(d)
	opts.TearDownTimeout = 30 * time.Millisecond

	start := time.Now()
	run := mustRun(t, ctx, treeProject(root), opts)
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Fatalf("the TearDown was not stopped: the run took %v", elapsed)
	}
	checkTags(t, d, "m", "slow")
	checkReport(t, run.Root, "/root:error", "/root main m:error", "/root teardown slow:error", "/root teardown after:skipped")
	checkError(t, "slow step", run.Root.TearDown[0].Steps[0].Error, "the run was canceled")
}

// Without a cancellation the TearDown has no time limit of its own.
func TestRunTearDownTimeoutOnlyAfterCancel(t *testing.T) {
	root := &model.Group{Name: "root", TearDown: []model.ScenarioCall{run("slow")}}
	d := testutil.NewFakeDriver().On("call", testutil.Reply(200, nil).After(40*time.Millisecond))
	opts := options(d)
	opts.TearDownTimeout = 5 * time.Millisecond
	run := mustRun(t, context.Background(), treeProject(root), opts)
	if run.Status != report.Passed || run.Root.TearDownFailed {
		t.Errorf("run %s: %v", run.Status, describe(run.Root))
	}
}
