package engine

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/tapirtests/core/internal/testutil"
	"github.com/tapirtests/core/model"
	"github.com/tapirtests/core/protocol"
	"github.com/tapirtests/core/report"
	"github.com/tapirtests/core/vars"
)

// treeProject is a project for testing the order of execution. Its only
// request, "call", sends a tag; its scenarios:
//
//   - "run" sends its input tag and returns it as output "tag";
//   - "use" sends its input tag together with its input value — to see which
//     variables a scenario can reach.
//
// The tree is set by each test.
func treeProject(root *model.Group) *model.Project {
	tagStep := func(inputs map[string]model.Value) []model.Step {
		return []model.Step{&model.RequestCall{
			ID:        "call",
			RequestID: "call",
			Inputs:    inputs,
			Expect:    []model.Assertion{{Path: "$.status", Op: model.OpEquals, Value: num("200")}},
		}}
	}
	return &model.Project{
		Requests: map[model.RequestID]*model.RequestDef{
			"call": {
				ID:        "call",
				Operation: model.HTTPOperation{Method: "POST", Path: "/call"},
				Inputs:    []model.InputField{{Name: "body.tag", Required: true}, {Name: "body.value"}},
			},
		},
		Scenarios: map[model.ScenarioID]*model.ScenarioDef{
			"run": {
				ID:      "run",
				Inputs:  []model.Param{{Name: "tag"}},
				Outputs: []model.Output{{Name: "tag", Value: "{{tag}}"}},
				Steps:   tagStep(map[string]model.Value{"body.tag": "{{tag}}"}),
			},
			"use": {
				ID:     "use",
				Inputs: []model.Param{{Name: "tag"}, {Name: "value"}},
				Steps:  tagStep(map[string]model.Value{"body.tag": "{{tag}}", "body.value": "{{value}}"}),
			},
		},
		Root: root,
	}
}

// run returns a call of the "run" scenario; the tag is also the alias.
func run(tag string) model.ScenarioCall {
	return model.ScenarioCall{Alias: tag, ScenarioID: "run", Inputs: map[string]model.Value{"tag": tag}}
}

// use returns a call of the "use" scenario that passes value.
func use(tag string, value model.Value) model.ScenarioCall {
	return model.ScenarioCall{Alias: tag, ScenarioID: "use", Inputs: map[string]model.Value{"tag": tag, "value": value}}
}

// tagDriver answers 200 to every call, except 500 to the failing tags.
func tagDriver(failing ...string) *testutil.FakeDriver {
	return testutil.NewFakeDriver().On("call", testutil.Answer{Func: func(req *protocol.Request) testutil.Answer {
		for _, tag := range failing {
			if req.Inputs["body.tag"] == tag {
				return testutil.Reply(500, nil)
			}
		}
		return testutil.Reply(200, nil)
	}})
}

// tags returns the tags the driver received, in the order of the calls.
func tags(d *testutil.FakeDriver) []string {
	var out []string
	for _, c := range d.Calls() {
		tag, _ := c.Inputs["body.tag"].(string)
		out = append(out, tag)
	}
	return out
}

func checkTags(t *testing.T, d *testutil.FakeDriver, want ...string) {
	t.Helper()
	if got := tags(d); !reflect.DeepEqual(got, want) && (len(got) > 0 || len(want) > 0) {
		t.Errorf("ran %v, want %v", got, want)
	}
}

// runTree runs the root group of the project in full.
func runTree(p *model.Project, d *testutil.FakeDriver) *report.Group {
	return newRunner(p, d).runGroup(context.Background(), vars.NewScope(), p.Root, "/root", nil)
}

// describe flattens a group result into "path section alias:status" lines,
// in the order of the report, plus "path:status" for every group.
func describe(g *report.Group) []string {
	out := []string{g.Path + ":" + string(g.Status)}
	add := func(section string, scenarios []*report.Scenario) {
		for _, sc := range scenarios {
			out = append(out, g.Path+" "+section+" "+sc.Alias+":"+string(sc.Status))
		}
	}
	add("setup", g.Setup)
	add("main", g.Main)
	for _, child := range g.Groups {
		out = append(out, describe(child)...)
	}
	add("teardown", g.TearDown)
	return out
}

func checkReport(t *testing.T, g *report.Group, want ...string) {
	t.Helper()
	got := describe(g)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("report:\n  %s\nwant:\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
}

// A tree with something in every section of two levels.
func fullTree() *model.Group {
	return &model.Group{
		Name:  "root",
		Setup: []model.ScenarioCall{run("rs1"), run("rs2")},
		Main: model.Main{
			Scenarios: []model.ScenarioCall{run("rm1"), run("rm2")},
			Groups: []*model.Group{
				{
					Name:     "a",
					Setup:    []model.ScenarioCall{run("as")},
					Main:     model.Main{Scenarios: []model.ScenarioCall{run("am")}},
					TearDown: []model.ScenarioCall{run("at")},
				},
				{
					Name:     "b",
					Main:     model.Main{Scenarios: []model.ScenarioCall{run("bm")}},
					TearDown: []model.ScenarioCall{run("bt")},
				},
			},
		},
		TearDown: []model.ScenarioCall{run("rt1"), run("rt2")},
	}
}

// Setup, then the scenarios of Main, then the nested groups, then TearDown.
func TestGroupOrder(t *testing.T) {
	d := tagDriver()
	g := runTree(treeProject(fullTree()), d)

	checkTags(t, d, "rs1", "rs2", "rm1", "rm2", "as", "am", "at", "bm", "bt", "rt1", "rt2")
	checkReport(t, g,
		"/root:passed",
		"/root setup rs1:passed", "/root setup rs2:passed",
		"/root main rm1:passed", "/root main rm2:passed",
		"/root/a:passed", "/root/a setup as:passed", "/root/a main am:passed", "/root/a teardown at:passed",
		"/root/b:passed", "/root/b main bm:passed", "/root/b teardown bt:passed",
		"/root teardown rt1:passed", "/root teardown rt2:passed",
	)
	if g.Name != "root" || g.Groups[0].Name != "a" {
		t.Errorf("group = %+v", g)
	}
}

// A failed Setup stops Setup and skips Main, nested groups included; the
// TearDown still runs.
func TestGroupSetupFails(t *testing.T) {
	d := tagDriver("rs1")
	g := runTree(treeProject(fullTree()), d)

	checkTags(t, d, "rs1", "rt1", "rt2")
	checkReport(t, g,
		"/root:failed",
		"/root setup rs1:failed", "/root setup rs2:skipped",
		"/root main rm1:skipped", "/root main rm2:skipped",
		"/root/a:skipped", "/root/a setup as:skipped", "/root/a main am:skipped", "/root/a teardown at:skipped",
		"/root/b:skipped", "/root/b main bm:skipped", "/root/b teardown bt:skipped",
		"/root teardown rt1:passed", "/root teardown rt2:passed",
	)
	// Skipped scenarios keep their steps, skipped too.
	if steps := g.Setup[1].Steps; len(steps) != 1 || steps[0].Status != report.Skipped || steps[0].ID != "call" {
		t.Errorf("steps of a skipped scenario = %+v", steps)
	}
}

// A failed scenario of Main stops Main: the next scenarios and the nested
// groups are skipped, the TearDown runs.
func TestGroupMainScenarioFails(t *testing.T) {
	d := tagDriver("rm1")
	g := runTree(treeProject(fullTree()), d)

	checkTags(t, d, "rs1", "rs2", "rm1", "rt1", "rt2")
	checkReport(t, g,
		"/root:failed",
		"/root setup rs1:passed", "/root setup rs2:passed",
		"/root main rm1:failed", "/root main rm2:skipped",
		"/root/a:skipped", "/root/a setup as:skipped", "/root/a main am:skipped", "/root/a teardown at:skipped",
		"/root/b:skipped", "/root/b main bm:skipped", "/root/b teardown bt:skipped",
		"/root teardown rt1:passed", "/root teardown rt2:passed",
	)
}

// A failed nested group does not stop its siblings; the TearDown of the
// parent runs after them, and the parent counts as failed.
func TestGroupNestedGroupFails(t *testing.T) {
	d := tagDriver("as")
	g := runTree(treeProject(fullTree()), d)

	checkTags(t, d, "rs1", "rs2", "rm1", "rm2", "as", "at", "bm", "bt", "rt1", "rt2")
	checkReport(t, g,
		"/root:failed",
		"/root setup rs1:passed", "/root setup rs2:passed",
		"/root main rm1:passed", "/root main rm2:passed",
		"/root/a:failed", "/root/a setup as:failed", "/root/a main am:skipped", "/root/a teardown at:passed",
		"/root/b:passed", "/root/b main bm:passed", "/root/b teardown bt:passed",
		"/root teardown rt1:passed", "/root teardown rt2:passed",
	)
}

// Every TearDown scenario runs, even after one has failed. A failed
// TearDown is a warning: the group keeps its status.
func TestGroupTearDownFails(t *testing.T) {
	d := tagDriver("rt1", "at")
	g := runTree(treeProject(fullTree()), d)

	checkTags(t, d, "rs1", "rs2", "rm1", "rm2", "as", "am", "at", "bm", "bt", "rt1", "rt2")
	if g.Status != report.Passed || !g.TearDownFailed {
		t.Errorf("root: status %s, tear-down failed %v; want passed with a warning", g.Status, g.TearDownFailed)
	}
	if a := g.Groups[0]; a.Status != report.Passed || !a.TearDownFailed {
		t.Errorf("/root/a: status %s, tear-down failed %v", a.Status, a.TearDownFailed)
	}
	if g.TearDown[1].Status != report.Passed {
		t.Error("the TearDown stopped after a failure")
	}
}

// Scenarios of a group read and write its scope; nested groups read the
// scope of the parent, and what they write stays with them.
func TestGroupVariableVisibility(t *testing.T) {
	root := &model.Group{
		Name:  "root",
		Setup: []model.ScenarioCall{run("token")}, // saves token.tag = "token"
		Main: model.Main{
			// A later scenario of the same group sees the output.
			Scenarios: []model.ScenarioCall{use("rootUse", "{{token.tag}}")},
			Groups: []*model.Group{
				{
					Name: "a",
					Main: model.Main{Scenarios: []model.ScenarioCall{
						use("aReadsParent", "{{token.tag}}"),
						run("fromA"), // saves fromA.tag in /root/a only
						use("aReadsOwn", "{{fromA.tag}}"),
					}},
				},
				{
					Name: "b",
					Main: model.Main{Scenarios: []model.ScenarioCall{use("bReadsSibling", "{{fromA.tag}}")}},
				},
			},
		},
		TearDown: []model.ScenarioCall{use("parentReadsChild", "{{fromA.tag}}")},
	}
	d := tagDriver()
	g := runTree(treeProject(root), d)

	checkReport(t, g,
		"/root:error",
		"/root setup token:passed",
		"/root main rootUse:passed",
		"/root/a:passed", "/root/a main aReadsParent:passed", "/root/a main fromA:passed", "/root/a main aReadsOwn:passed",
		"/root/b:error", "/root/b main bReadsSibling:error",
		"/root teardown parentReadsChild:error",
	)
	checkError(t, "sibling", g.Groups[1].Main[0].Error, "fromA")
	checkError(t, "parent", g.TearDown[0].Error, "fromA")
}

// The initial variables of a group are computed on entry, before Setup.
// They see the parent groups, env and random, not each other.
func TestGroupVars(t *testing.T) {
	root := &model.Group{
		Name: "root",
		Vars: map[string]model.Value{"base": "b", "shadowed": "root"},
		Main: model.Main{Groups: []*model.Group{{
			Name: "a",
			Vars: map[string]model.Value{
				"fromParent": "{{base}}-a",
				"fromEnv":    "{{env.SELLER_USER}}",
				"rnd":        "{{random.string(8)}}",
				"shadowed":   "{{shadowed}}-a", // the parent value: not a loop
				"number":     num("7"),
			},
			Setup: []model.ScenarioCall{
				use("parent", "{{fromParent}}"),
				use("env", "{{fromEnv}}"),
				use("rnd", "{{rnd}}"),
				use("shadowed", "{{shadowed}}"),
				use("number", "{{number}}"),
			},
		}}},
		TearDown: []model.ScenarioCall{use("rootShadowed", "{{shadowed}}")},
	}
	d := tagDriver()
	g := runTree(treeProject(root), d)
	if g.Status != report.Passed {
		t.Fatalf("report: %v", describe(g))
	}

	want := map[string]any{
		"parent":       "b-a",
		"env":          "seller",
		"shadowed":     "root-a",
		"number":       num("7"),
		"rootShadowed": "root", // the nested group shadows, the parent keeps its value
	}
	values := make(map[string]any)
	for _, c := range d.Calls() {
		values[c.Inputs["body.tag"].(string)] = c.Inputs["body.value"]
	}
	for tag, v := range want {
		if values[tag] != v {
			t.Errorf("%s = %#v, want %#v", tag, values[tag], v)
		}
	}
	if s, ok := values["rnd"].(string); !ok || len(s) != 8 {
		t.Errorf("rnd = %#v", values["rnd"])
	}
}

// Variables of one group do not see each other: a variable that refers to
// another one of the same group fails the group. Nothing of the group runs,
// not even its TearDown: its Setup has not started.
func TestGroupVarsError(t *testing.T) {
	root := &model.Group{
		Name: "root",
		Main: model.Main{Groups: []*model.Group{
			{
				Name:     "a",
				Vars:     map[string]model.Value{"first": "x", "second": "{{first}}"},
				Setup:    []model.ScenarioCall{run("as")},
				Main:     model.Main{Scenarios: []model.ScenarioCall{run("am")}, Groups: []*model.Group{{Name: "deep", Main: model.Main{Scenarios: []model.ScenarioCall{run("dm")}}}}},
				TearDown: []model.ScenarioCall{run("at")},
			},
			{Name: "b", Main: model.Main{Scenarios: []model.ScenarioCall{run("bm")}}},
		}},
	}
	d := tagDriver()
	g := runTree(treeProject(root), d)

	checkTags(t, d, "bm")
	checkReport(t, g,
		"/root:error",
		"/root/a:error", "/root/a setup as:skipped", "/root/a main am:skipped",
		"/root/a/deep:skipped", "/root/a/deep main dm:skipped",
		"/root/a teardown at:skipped",
		"/root/b:passed", "/root/b main bm:passed",
	)
	checkError(t, "group", g.Groups[0].Error, `variable "second"`, "first")
}

// The random data of group variables comes from a stream of the group: the
// same seed gives the same values, another group gets other values.
func TestGroupVarsRandomStream(t *testing.T) {
	tree := func() *model.Group {
		g := func(name string) *model.Group {
			return &model.Group{
				Name:  name,
				Vars:  map[string]model.Value{"v": "{{random.string(12)}}"},
				Setup: []model.ScenarioCall{use(name, "{{v}}")},
			}
		}
		return &model.Group{Name: "root", Main: model.Main{Groups: []*model.Group{g("a"), g("b")}}}
	}
	values := func() map[string]any {
		d := tagDriver()
		runTree(treeProject(tree()), d)
		out := make(map[string]any)
		for _, c := range d.Calls() {
			out[c.Inputs["body.tag"].(string)] = c.Inputs["body.value"]
		}
		return out
	}
	first, second := values(), values()
	if !reflect.DeepEqual(first, second) {
		t.Errorf("same seed, different data: %v and %v", first, second)
	}
	if first["a"] == first["b"] {
		t.Errorf("two groups got the same value %v", first["a"])
	}
}

// pathTo returns the groups below the root on the way to the nested group
// named by names.
func pathTo(root *model.Group, names ...string) []*model.Group {
	var rest []*model.Group
	g := root
	for _, name := range names {
		for _, child := range g.Main.Groups {
			if child.Name == name {
				g = child
				break
			}
		}
		rest = append(rest, g)
	}
	return rest
}

// A deep tree for the cascade: /root → a → b, each level with Setup, Main
// and TearDown, and a sibling of a that is not on the way.
func cascadeTree() *model.Group {
	b := &model.Group{
		Name:     "b",
		Setup:    []model.ScenarioCall{run("bs")},
		Main:     model.Main{Scenarios: []model.ScenarioCall{run("bm")}, Groups: []*model.Group{{Name: "c", Main: model.Main{Scenarios: []model.ScenarioCall{run("cm")}}}}},
		TearDown: []model.ScenarioCall{run("bt")},
	}
	a := &model.Group{
		Name:     "a",
		Setup:    []model.ScenarioCall{run("as")},
		Main:     model.Main{Scenarios: []model.ScenarioCall{run("am")}, Groups: []*model.Group{b}},
		TearDown: []model.ScenarioCall{run("at")},
	}
	return &model.Group{
		Name:     "root",
		Setup:    []model.ScenarioCall{run("rs")},
		Main:     model.Main{Scenarios: []model.ScenarioCall{run("rm")}, Groups: []*model.Group{a, {Name: "other", Main: model.Main{Scenarios: []model.ScenarioCall{run("om")}}}}},
		TearDown: []model.ScenarioCall{run("rt")},
	}
}

func runCascade(d *testutil.FakeDriver, names ...string) *report.Group {
	p := treeProject(cascadeTree())
	return newRunner(p, d).runGroup(context.Background(), vars.NewScope(), p.Root, "/root", pathTo(p.Root, names...))
}

// Running a nested group: Setup from the root down, the target in full,
// TearDown back up. Main of the groups on the way does not run and is not in
// the report.
func TestGroupCascade(t *testing.T) {
	d := tagDriver()
	g := runCascade(d, "a", "b")

	checkTags(t, d, "rs", "as", "bs", "bm", "cm", "bt", "at", "rt")
	checkReport(t, g,
		"/root:passed", "/root setup rs:passed",
		"/root/a:passed", "/root/a setup as:passed",
		"/root/a/b:passed", "/root/a/b setup bs:passed", "/root/a/b main bm:passed",
		"/root/a/b/c:passed", "/root/a/b/c main cm:passed",
		"/root/a/b teardown bt:passed",
		"/root/a teardown at:passed",
		"/root teardown rt:passed",
	)
}

// A failed Setup on the way: the TearDown of every level whose Setup has
// started runs, bottom up; the levels below are skipped entirely.
func TestGroupCascadeSetupFails(t *testing.T) {
	tests := []struct {
		failing string
		ran     []string
		report  []string
	}{
		{
			failing: "rs",
			ran:     []string{"rs", "rt"},
			report: []string{
				"/root:failed", "/root setup rs:failed",
				"/root/a:skipped", "/root/a setup as:skipped",
				"/root/a/b:skipped", "/root/a/b setup bs:skipped", "/root/a/b main bm:skipped",
				"/root/a/b/c:skipped", "/root/a/b/c main cm:skipped",
				"/root/a/b teardown bt:skipped",
				"/root/a teardown at:skipped",
				"/root teardown rt:passed",
			},
		},
		{
			failing: "as",
			ran:     []string{"rs", "as", "at", "rt"},
			report: []string{
				"/root:failed", "/root setup rs:passed",
				"/root/a:failed", "/root/a setup as:failed",
				"/root/a/b:skipped", "/root/a/b setup bs:skipped", "/root/a/b main bm:skipped",
				"/root/a/b/c:skipped", "/root/a/b/c main cm:skipped",
				"/root/a/b teardown bt:skipped",
				"/root/a teardown at:passed",
				"/root teardown rt:passed",
			},
		},
		{
			failing: "bs",
			ran:     []string{"rs", "as", "bs", "bt", "at", "rt"},
			report: []string{
				"/root:failed", "/root setup rs:passed",
				"/root/a:failed", "/root/a setup as:passed",
				"/root/a/b:failed", "/root/a/b setup bs:failed", "/root/a/b main bm:skipped",
				"/root/a/b/c:skipped", "/root/a/b/c main cm:skipped",
				"/root/a/b teardown bt:passed",
				"/root/a teardown at:passed",
				"/root teardown rt:passed",
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.failing, func(t *testing.T) {
			d := tagDriver(tt.failing)
			g := runCascade(d, "a", "b")
			checkTags(t, d, tt.ran...)
			checkReport(t, g, tt.report...)
		})
	}
}

// A broken tree gives errors in the report, not a panic or a hang.
func TestGroupBrokenTree(t *testing.T) {
	t.Run("nil nested group", func(t *testing.T) {
		root := &model.Group{Name: "root", Main: model.Main{Groups: []*model.Group{nil, {Name: "b", Main: model.Main{Scenarios: []model.ScenarioCall{run("bm")}}}}}}
		d := tagDriver()
		g := runTree(treeProject(root), d)

		checkTags(t, d, "bm")
		if g.Status != report.Error || g.Groups[0].Status != report.Error || g.Groups[1].Status != report.Passed {
			t.Errorf("report: %v", describe(g))
		}
		checkError(t, "nil group", g.Groups[0].Error, "nested group 0 of /root is empty")
	})

	t.Run("group inside itself", func(t *testing.T) {
		loop := &model.Group{Name: "loop", Main: model.Main{Scenarios: []model.ScenarioCall{run("lm")}}}
		loop.Main.Groups = []*model.Group{loop}
		root := &model.Group{Name: "root", Main: model.Main{Groups: []*model.Group{loop}}}
		d := tagDriver()
		g := runTree(treeProject(root), d)

		checkTags(t, d, "lm")
		inner := g.Groups[0].Groups[0]
		if inner.Status != report.Error {
			t.Errorf("report: %v", describe(g))
		}
		checkError(t, "cycle", inner.Error, "group /root/loop/loop contains itself")
	})

	t.Run("group inside itself, skipped", func(t *testing.T) {
		loop := &model.Group{Name: "loop"}
		loop.Main.Groups = []*model.Group{loop}
		root := &model.Group{Name: "root", Setup: []model.ScenarioCall{run("rs")}, Main: model.Main{Groups: []*model.Group{loop}}}
		g := runTree(treeProject(root), tagDriver("rs"))
		if g.Groups[0].Status != report.Skipped || g.Groups[0].Groups[0].Error == "" {
			t.Errorf("report: %v", describe(g))
		}
	})
}

// The real example project runs from the root: the tokens of the root Setup
// reach the scenarios of /root/products, the product ID reaches its TearDown.
func TestGroupValidProject(t *testing.T) {
	product := testutil.JSON(`{"id": 57, "name": "Phone", "price": 412}`)
	d := testutil.NewFakeDriver().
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

	g := runTree(testutil.ValidProject(), d)

	checkReport(t, g,
		"/root:passed",
		"/root setup sellerLogin:passed", "/root setup userLogin:passed",
		"/root/products:passed",
		"/root/products main productLifecycle:passed",
		"/root/products main createProductUnauthorized:passed",
		"/root/products teardown cleanupProduct:passed",
	)
	checkCalled(t, d, "login", "login", "createProduct", "getProduct", "deleteProduct", "deleteProduct", "createProduct", "deleteProduct")

	cleanup := d.CallsOf("deleteProduct")[2]
	if cleanup.Inputs["path.id"] != num("57") || cleanup.Inputs["auth.bearer"] != "seller-token" {
		t.Errorf("cleanup inputs = %#v", cleanup.Inputs)
	}
	if v, _ := sent(t, d, "getProduct", 0, "auth.bearer"); v != "buyer-token" {
		t.Errorf("getProduct auth.bearer = %#v", v)
	}
}
