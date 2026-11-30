package engine

// The M1 matrix: the execution rules of groups (tapir-core-design.md, 4.3
// and 4.4) checked through Run, with a failure at every place of a deep
// tree. Each case lists the scenarios that ran, in order, and the status of
// every group.

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/tapirtests/core/model"
	"github.com/tapirtests/core/report"
)

// m1Tree is the tree of the matrix:
//
//	/root     setup rs        main rm, groups A, X     teardown rt
//	/root/A   setup as        main am, groups B, Y     teardown at
//	/root/A/B setup bs1, bs2  main bm1, bm2, groups C, D  teardown bt1, bt2
//	/root/A/B/C               main cm                  teardown ct
//	/root/A/B/D               main dm
//	/root/A/Y                 main ym
//	/root/X                   main xm
func m1Tree() *model.Group {
	calls := func(tags ...string) []model.ScenarioCall {
		out := make([]model.ScenarioCall, len(tags))
		for i, tag := range tags {
			out[i] = run(tag)
		}
		return out
	}
	leaf := func(name string, main []string, tearDown ...string) *model.Group {
		return &model.Group{Name: name, Main: model.Main{Scenarios: calls(main...)}, TearDown: calls(tearDown...)}
	}
	b := &model.Group{
		Name:     "B",
		Setup:    calls("bs1", "bs2"),
		Main:     model.Main{Scenarios: calls("bm1", "bm2"), Groups: []*model.Group{leaf("C", []string{"cm"}, "ct"), leaf("D", []string{"dm"})}},
		TearDown: calls("bt1", "bt2"),
	}
	a := &model.Group{
		Name:     "A",
		Setup:    calls("as"),
		Main:     model.Main{Scenarios: calls("am"), Groups: []*model.Group{b, leaf("Y", []string{"ym"})}},
		TearDown: calls("at"),
	}
	return &model.Group{
		Name:     "root",
		Setup:    calls("rs"),
		Main:     model.Main{Scenarios: calls("rm"), Groups: []*model.Group{a, leaf("X", []string{"xm"})}},
		TearDown: calls("rt"),
	}
}

// groupStatuses maps the path of every group in the report to its status,
// with "+warning" for a failed TearDown.
func groupStatuses(g *report.Group, out map[string]string) map[string]string {
	if out == nil {
		out = make(map[string]string)
	}
	status := string(g.Status)
	if g.TearDownFailed {
		status += "+warning"
	}
	out[g.Path] = status
	for _, child := range g.Groups {
		groupStatuses(child, out)
	}
	return out
}

type m1Case struct {
	failing string // the scenario that fails; "" — none
	ran     string // the scenarios that ran, in order, separated by spaces
	groups  map[string]string
	run     report.Status
}

func checkM1(t *testing.T, target string, tt m1Case) {
	t.Helper()
	var failing []string
	if tt.failing != "" {
		failing = []string{tt.failing}
	}
	d := tagDriver(failing...)
	opts := options(d)
	opts.Target = target
	run := mustRun(t, context.Background(), treeProject(m1Tree()), opts)

	if got, want := tags(d), strings.Fields(tt.ran); !slices.Equal(got, want) {
		t.Errorf("ran:\n  %v\nwant:\n  %v", got, want)
	}
	if got := groupStatuses(run.Root, nil); !reflect.DeepEqual(got, tt.groups) {
		t.Errorf("groups:\n  %v\nwant:\n  %v", got, tt.groups)
	}
	if run.Status != tt.run {
		t.Errorf("run %s, want %s", run.Status, tt.run)
	}
}

// Running /root/A/B: Setup of /root and A, B in full, TearDown of A and
// /root. A failure stops what comes after it on its level and below; the
// TearDown of every level whose Setup has started still runs, bottom up.
func TestM1Cascade(t *testing.T) {
	const all = "rs as bs1 bs2 bm1 bm2 cm ct dm bt1 bt2 at rt"
	// Groups on the way to the target and the groups of the target.
	statuses := func(root, a, b, c, d string) map[string]string {
		return map[string]string{"/root": root, "/root/A": a, "/root/A/B": b, "/root/A/B/C": c, "/root/A/B/D": d}
	}
	tests := []m1Case{
		{"", all, statuses("passed", "passed", "passed", "passed", "passed"), report.Passed},

		// Setup on the way: the levels below are not reached at all.
		{"rs", "rs rt", statuses("failed", "skipped", "skipped", "skipped", "skipped"), report.Failed},
		{"as", "rs as at rt", statuses("failed", "failed", "skipped", "skipped", "skipped"), report.Failed},

		// Setup of the target, failing at its first and at its second
		// scenario: either way its TearDown runs.
		{"bs1", "rs as bs1 bt1 bt2 at rt", statuses("failed", "failed", "failed", "skipped", "skipped"), report.Failed},
		{"bs2", "rs as bs1 bs2 bt1 bt2 at rt", statuses("failed", "failed", "failed", "skipped", "skipped"), report.Failed},

		// Main of the target: the scenarios after the failed one and all
		// the nested groups are skipped.
		{"bm1", "rs as bs1 bs2 bm1 bt1 bt2 at rt", statuses("failed", "failed", "failed", "skipped", "skipped"), report.Failed},
		{"bm2", "rs as bs1 bs2 bm1 bm2 bt1 bt2 at rt", statuses("failed", "failed", "failed", "skipped", "skipped"), report.Failed},

		// A nested group of the target: its sibling still runs.
		{"cm", all, statuses("failed", "failed", "failed", "failed", "passed"), report.Failed},

		// TearDown at every level: everything runs, nothing fails, the
		// failed TearDown is a warning.
		{"ct", all, statuses("passed", "passed", "passed", "passed+warning", "passed"), report.Passed},
		{"bt1", all, statuses("passed", "passed", "passed+warning", "passed", "passed"), report.Passed},
		{"bt2", all, statuses("passed", "passed", "passed+warning", "passed", "passed"), report.Passed},
		{"at", all, statuses("passed", "passed+warning", "passed", "passed", "passed"), report.Passed},
		{"rt", all, statuses("passed+warning", "passed", "passed", "passed", "passed"), report.Passed},
	}
	for _, tt := range tests {
		name := tt.failing
		if name == "" {
			name = "nothing fails"
		}
		t.Run(name, func(t *testing.T) { checkM1(t, "/root/A/B", tt) })
	}
}

// Running everything from /root: in every group the scenarios of Main run
// before the nested groups; a failed group does not stop its siblings; a
// failed scenario of Main skips all the nested groups of its group.
func TestM1FullRun(t *testing.T) {
	statuses := func(root, a, b, c, d, y, x string) map[string]string {
		return map[string]string{
			"/root": root, "/root/A": a, "/root/A/B": b, "/root/A/B/C": c,
			"/root/A/B/D": d, "/root/A/Y": y, "/root/X": x,
		}
	}
	const all = "rs rm as am bs1 bs2 bm1 bm2 cm ct dm bt1 bt2 ym at xm rt"
	tests := []m1Case{
		{"", all, statuses("passed", "passed", "passed", "passed", "passed", "passed", "passed"), report.Passed},
		{"rs", "rs rt", statuses("failed", "skipped", "skipped", "skipped", "skipped", "skipped", "skipped"), report.Failed},
		{"rm", "rs rm rt", statuses("failed", "skipped", "skipped", "skipped", "skipped", "skipped", "skipped"), report.Failed},
		{"as", "rs rm as at xm rt", statuses("failed", "failed", "skipped", "skipped", "skipped", "skipped", "passed"), report.Failed},
		{"am", "rs rm as am at xm rt", statuses("failed", "failed", "skipped", "skipped", "skipped", "skipped", "passed"), report.Failed},
		{"bm1", "rs rm as am bs1 bs2 bm1 bt1 bt2 ym at xm rt", statuses("failed", "failed", "failed", "skipped", "skipped", "passed", "passed"), report.Failed},
		{"dm", all, statuses("failed", "failed", "failed", "passed", "failed", "passed", "passed"), report.Failed},
		{"ym", all, statuses("failed", "failed", "passed", "passed", "passed", "failed", "passed"), report.Failed},
		{"xm", all, statuses("failed", "passed", "passed", "passed", "passed", "passed", "failed"), report.Failed},
	}
	for _, tt := range tests {
		name := tt.failing
		if name == "" {
			name = "nothing fails"
		}
		t.Run(name, func(t *testing.T) { checkM1(t, "", tt) })
	}
}

// A call of TearDown that needs a variable a failed Setup did not create
// simply fails (8.6); the rest of the TearDown still runs.
func TestM1TearDownAfterPartialSetup(t *testing.T) {
	root := &model.Group{
		Name:  "root",
		Setup: []model.ScenarioCall{run("created"), run("register")}, // register fails: no register.tag
		Main:  model.Main{Scenarios: []model.ScenarioCall{run("m")}},
		TearDown: []model.ScenarioCall{
			use("deleteUser", "{{register.tag}}"),
			use("deleteCreated", "{{created.tag}}"),
		},
	}
	d := tagDriver("register")
	run := mustRun(t, context.Background(), treeProject(root), options(d))

	checkTags(t, d, "created", "register", "deleteCreated")
	checkReport(t, run.Root,
		"/root:failed",
		"/root setup created:passed", "/root setup register:failed",
		"/root main m:skipped",
		"/root teardown deleteUser:error", "/root teardown deleteCreated:passed",
	)
	checkError(t, "deleteUser", run.Root.TearDown[0].Error, "register")
	if run.Status != report.Failed || !run.Root.TearDownFailed {
		t.Errorf("run %s, tear-down failed %v", run.Status, run.Root.TearDownFailed)
	}
}

// A renamed output is a plain variable: the last call that writes it wins
// (4.5). By default outputs live under the alias and never collide.
func TestM1RenamedOutputLastWriteWins(t *testing.T) {
	renamed := func(tag string) model.ScenarioCall {
		c := run(tag)
		c.Outputs = map[string]string{"tag": "latest"}
		return c
	}
	root := &model.Group{
		Name: "root",
		Main: model.Main{Scenarios: []model.ScenarioCall{
			renamed("first"),
			use("readFirst", "{{latest}}"),
			renamed("second"),
			use("readSecond", "{{latest}}"),
			use("byAlias", "{{first.tag}}"), // not stored: every output was renamed
		}},
	}
	d := tagDriver()
	run := mustRun(t, context.Background(), treeProject(root), options(d))

	values := make(map[string]any)
	for _, c := range d.Calls() {
		values[c.Inputs["body.tag"].(string)] = c.Inputs["body.value"]
	}
	if values["readFirst"] != "first" || values["readSecond"] != "second" {
		t.Errorf("readFirst %v, readSecond %v", values["readFirst"], values["readSecond"])
	}
	if sc := run.Root.Main[4]; sc.Status != report.Error {
		t.Errorf("byAlias %s, want error: a renamed output is not under the alias", sc.Status)
	}
}
