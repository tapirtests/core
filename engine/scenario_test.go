package engine

import (
	"context"
	"reflect"
	"testing"

	"github.com/tapirtests/core/internal/testutil"
	"github.com/tapirtests/core/model"
	"github.com/tapirtests/core/protocol"
	"github.com/tapirtests/core/random"
	"github.com/tapirtests/core/report"
	"github.com/tapirtests/core/vars"
)

// The happy path of productLifecycle: the tokens come from the group scope,
// the product ID goes from step to step, the output lands under the alias.
func TestScenarioRunsStepsInOrder(t *testing.T) {
	d := lifecycleDriver()
	group := groupScope()
	sc := runCall(newRunner(testutil.ValidProject(), d), group, model.ScenarioCall{ScenarioID: "productLifecycle"})

	if sc.Status != report.Passed || sc.Error != "" {
		t.Fatalf("scenario %s, error %q; steps %v", sc.Status, sc.Error, stepStatuses(sc))
	}
	if sc.Alias != "productLifecycle" || sc.ScenarioID != "productLifecycle" {
		t.Errorf("alias %q, scenario %q", sc.Alias, sc.ScenarioID)
	}
	checkStatuses(t, sc, "create:passed", "get-as-user:passed", "delete-as-user:passed", "delete-as-seller:passed")
	checkCalled(t, d, "createProduct", "getProduct", "deleteProduct", "deleteProduct")

	// The extracted product ID and the right tokens reach the next steps.
	if v, _ := sent(t, d, "getProduct", 0, "path.id"); v != num("57") {
		t.Errorf("getProduct path.id = %#v, want 57", v)
	}
	if v, _ := sent(t, d, "getProduct", 0, "auth.bearer"); v != "user-token" {
		t.Errorf("getProduct auth.bearer = %#v", v)
	}
	if v, _ := sent(t, d, "deleteProduct", 1, "auth.bearer"); v != "seller-token" {
		t.Errorf("second deleteProduct auth.bearer = %#v", v)
	}

	got, ok := group.Get("productLifecycle")
	if want := map[string]any{"productId": num("57")}; !ok || !reflect.DeepEqual(got, want) {
		t.Errorf("group productLifecycle = %#v, want %#v", got, want)
	}
	// Inputs and extracted values stay in the scope of the scenario: only the
	// output reaches the group.
	if got := group.Local(); len(got) != 1 {
		t.Errorf("group variables = %v, want only productLifecycle", got)
	}
}

func loginDriver() *testutil.FakeDriver {
	return testutil.NewFakeDriver().On("login", testutil.Reply(200, testutil.JSON(`{"token": "abc"}`)))
}

// A renamed output becomes a plain variable; no alias object is created.
func TestScenarioRenamedOutput(t *testing.T) {
	p := testutil.ValidProject()
	d := loginDriver()
	group := vars.NewScope()
	sc := runCall(newRunner(p, d), group, p.Root.Setup[0]) // sellerLogin → sellerToken

	if sc.Status != report.Passed {
		t.Fatalf("scenario %s, error %q", sc.Status, sc.Error)
	}
	if v, _ := sent(t, d, "login", 0, "body.username"); v != "seller" {
		t.Errorf("body.username = %#v, want the env value", v)
	}
	if v, ok := group.Get("sellerToken"); !ok || v != "abc" {
		t.Errorf("sellerToken = %#v, %v", v, ok)
	}
	if _, ok := group.Get("sellerLogin"); ok {
		t.Error("an alias object was stored although every output is renamed")
	}
}

func TestScenarioOutputsUnderAlias(t *testing.T) {
	d := loginDriver()
	group := vars.NewScope()
	call := model.ScenarioCall{
		Alias:      "adminLogin",
		ScenarioID: "login",
		Inputs:     map[string]model.Value{"username": "admin", "password": "secret"},
	}
	runCall(newRunner(testutil.ValidProject(), d), group, call)

	got, ok := group.Get("adminLogin")
	if want := map[string]any{"token": "abc"}; !ok || !reflect.DeepEqual(got, want) {
		t.Errorf("adminLogin = %#v, want %#v", got, want)
	}
}

// Where an input takes its value from: the call, then the group scope, then
// the default.
func TestScenarioInputSources(t *testing.T) {
	param := func(def ...model.Value) model.Param {
		if len(def) == 0 {
			return model.Param{Name: "value"}
		}
		return model.Param{Name: "value", HasDefault: true, Default: def[0]}
	}
	tests := []struct {
		name   string
		inputs []model.Param
		call   map[string]model.Value
		group  map[string]any // set in the parent of the group scope
		want   any
	}{
		{
			name:   "call beats group and default",
			inputs: []model.Param{param("from-default")},
			call:   map[string]model.Value{"value": "from-call"},
			group:  map[string]any{"value": "from-group"},
			want:   "from-call",
		},
		{
			name:   "call input is resolved in the group scope",
			inputs: []model.Param{param()},
			call:   map[string]model.Value{"value": "{{prefix}}-x"},
			group:  map[string]any{"prefix": "p"},
			want:   "p-x",
		},
		{
			name:   "call input keeps its type",
			inputs: []model.Param{param()},
			call:   map[string]model.Value{"value": "{{id}}"},
			group:  map[string]any{"id": num("57")},
			want:   num("57"),
		},
		{
			name:   "group beats default, through the scope chain",
			inputs: []model.Param{param("from-default")},
			group:  map[string]any{"value": "from-group"},
			want:   "from-group",
		},
		{
			name:   "default",
			inputs: []model.Param{param("from-default")},
			want:   "from-default",
		},
		{
			name:   "default may use an earlier input",
			inputs: []model.Param{{Name: "first", HasDefault: true, Default: "a"}, param("{{first}}-b")},
			want:   "a-b",
		},
		{
			name:   "default may use the group scope and env",
			inputs: []model.Param{param("{{sellerToken}}@{{env.SELLER_USER}}")},
			want:   "seller-token@seller",
		},
		{
			name:   "null default",
			inputs: []model.Param{param(nil)},
			want:   nil,
		},
		{
			name:   "explicit null in the call beats the group",
			inputs: []model.Param{param()},
			call:   map[string]model.Value{"value": nil},
			group:  map[string]any{"value": "from-group"},
			want:   nil,
		},
		{
			name:   "null in the group beats the default",
			inputs: []model.Param{param("from-default")},
			group:  map[string]any{"value": nil},
			want:   nil,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			parent := vars.NewScope()
			parent.Set("sellerToken", "seller-token")
			for name, v := range tt.group {
				parent.Set(name, v)
			}
			d := echoDriver()
			sc := runCall(newRunner(echoProject(tt.inputs...), d), parent.Child(),
				model.ScenarioCall{ScenarioID: "echo", Inputs: tt.call})

			if sc.Status != report.Passed {
				t.Fatalf("scenario %s, error %q", sc.Status, sc.Error)
			}
			got, ok := sent(t, d, "echo", 0, "body.value")
			if !ok || !reflect.DeepEqual(got, tt.want) {
				t.Errorf("value = %#v (sent %v), want %#v", got, ok, tt.want)
			}
		})
	}
}

// An input that gets no value fails the scenario before its first step.
func TestScenarioMissingInputs(t *testing.T) {
	p := echoProject(model.Param{Name: "value"}, model.Param{Name: "other"}, model.Param{Name: "third", HasDefault: true})
	d := echoDriver()
	group := vars.NewScope()
	sc := runCall(newRunner(p, d), group, model.ScenarioCall{ScenarioID: "echo"})

	if sc.Status != report.Error {
		t.Errorf("scenario %s, want error", sc.Status)
	}
	checkError(t, "scenario", sc.Error, `inputs "value", "other" are not provided`)
	checkStatuses(t, sc, "echo:skipped")
	checkCalled(t, d)
	if len(group.Local()) != 0 {
		t.Errorf("a failed scenario stored %v", group.Local())
	}

	// One missing input reads naturally too.
	sc = runCall(newRunner(echoProject(model.Param{Name: "value"}), d), vars.NewScope(), model.ScenarioCall{ScenarioID: "echo"})
	checkError(t, "scenario", sc.Error, `input "value" is not provided`)
}

func TestScenarioInputErrors(t *testing.T) {
	tests := []struct {
		name string
		call map[string]model.Value
		def  model.Param
		want []string
	}{
		{
			name: "input the scenario does not declare",
			call: map[string]model.Value{"value": "v", "extra": 1},
			def:  model.Param{Name: "value"},
			want: []string{`scenario "echo" has no input "extra"`},
		},
		{
			name: "call input does not resolve",
			call: map[string]model.Value{"value": "{{nope}}"},
			def:  model.Param{Name: "value"},
			want: []string{`input "value"`, "nope"},
		},
		{
			name: "default does not resolve",
			def:  model.Param{Name: "value", HasDefault: true, Default: "{{nope}}"},
			want: []string{`input "value"`, "nope"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := echoDriver()
			sc := runCall(newRunner(echoProject(tt.def), d), vars.NewScope(),
				model.ScenarioCall{ScenarioID: "echo", Inputs: tt.call})
			if sc.Status != report.Error {
				t.Errorf("scenario %s, want error", sc.Status)
			}
			checkError(t, "scenario", sc.Error, tt.want...)
			checkStatuses(t, sc, "echo:skipped")
			checkCalled(t, d)
		})
	}
}

func TestScenarioNotDefined(t *testing.T) {
	sc := runCall(newRunner(testutil.ValidProject(), testutil.NewFakeDriver()), vars.NewScope(),
		model.ScenarioCall{Alias: "x", ScenarioID: "missing"})
	if sc.Status != report.Error || sc.Alias != "x" || sc.ScenarioID != "missing" {
		t.Errorf("result = %+v", sc)
	}
	checkError(t, "scenario", sc.Error, `scenario "missing" is not defined`)
}

// A failed step stops the scenario: the rest is skipped, nothing is saved.
func TestScenarioStopsOnFailedStep(t *testing.T) {
	d := lifecycleDriver().On("getProduct", testutil.Reply(404, testutil.JSON(`{"message": "not found"}`)))
	group := groupScope()
	sc := runCall(newRunner(testutil.ValidProject(), d), group, model.ScenarioCall{ScenarioID: "productLifecycle"})

	if sc.Status != report.Failed {
		t.Errorf("scenario %s, want failed", sc.Status)
	}
	checkStatuses(t, sc, "create:passed", "get-as-user:failed", "delete-as-user:skipped", "delete-as-seller:skipped")
	checkCalled(t, d, "createProduct", "getProduct")
	if _, ok := group.Get("productLifecycle"); ok {
		t.Error("a failed scenario saved its outputs")
	}
}

// A step that errors (no response) stops the scenario the same way.
func TestScenarioStopsOnStepError(t *testing.T) {
	d := lifecycleDriver().On("createProduct", testutil.Fail(protocol.ErrNetwork, "connection refused"))
	sc := runCall(newRunner(testutil.ValidProject(), d), groupScope(), model.ScenarioCall{ScenarioID: "productLifecycle"})

	if sc.Status != report.Error {
		t.Errorf("scenario %s, want error", sc.Status)
	}
	checkStatuses(t, sc, "create:error", "get-as-user:skipped", "delete-as-user:skipped", "delete-as-seller:skipped")
}

// ignoreError covers both a failed and an errored step: the scenario goes on
// and passes.
func TestScenarioIgnoreError(t *testing.T) {
	tests := []struct {
		name   string
		answer testutil.Answer
		status string
	}{
		{"failed step", testutil.Reply(500, nil), "failed"},
		{"errored step", testutil.Fail(protocol.ErrTimeout, "slow"), "error"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := testutil.ValidProject()
			p.Scenarios["productLifecycle"].Steps[1].(*model.RequestCall).IgnoreError = true
			d := lifecycleDriver().On("getProduct", tt.answer)
			group := groupScope()
			sc := runCall(newRunner(p, d), group, model.ScenarioCall{ScenarioID: "productLifecycle"})

			if sc.Status != report.Passed {
				t.Errorf("scenario %s, want passed", sc.Status)
			}
			checkStatuses(t, sc, "create:passed", "get-as-user:"+tt.status+"(ignored)", "delete-as-user:passed", "delete-as-seller:passed")
			if _, ok := group.Get("productLifecycle"); !ok {
				t.Error("outputs were not saved")
			}
		})
	}
}

// ignoreError on a step that passed does not mark it ignored.
func TestScenarioIgnoreErrorOnPassedStep(t *testing.T) {
	p := testutil.ValidProject()
	p.Scenarios["productLifecycle"].Steps[1].(*model.RequestCall).IgnoreError = true
	sc := runCall(newRunner(p, lifecycleDriver()), groupScope(), model.ScenarioCall{ScenarioID: "productLifecycle"})
	if sc.Steps[1].Ignored {
		t.Error("a passed step is marked ignored")
	}
}

// An output that cannot be computed fails the scenario; no output is saved.
func TestScenarioOutputError(t *testing.T) {
	p := testutil.ValidProject()
	p.Scenarios["productLifecycle"].Outputs = []model.Output{
		{Name: "productId", Value: "{{productId}}"},
		{Name: "missing", Value: "{{nope}}"},
	}
	group := groupScope()
	sc := runCall(newRunner(p, lifecycleDriver()), group, model.ScenarioCall{ScenarioID: "productLifecycle"})

	if sc.Status != report.Error {
		t.Errorf("scenario %s, want error", sc.Status)
	}
	checkError(t, "scenario", sc.Error, `output "missing"`, "nope")
	checkStatuses(t, sc, "create:passed", "get-as-user:passed", "delete-as-user:passed", "delete-as-seller:passed")
	if _, ok := group.Get("productLifecycle"); ok {
		t.Error("outputs were saved although one of them failed")
	}
}

// A scenario without steps and outputs simply passes.
func TestScenarioEmpty(t *testing.T) {
	p := testutil.ValidProject()
	p.Scenarios["empty"] = &model.ScenarioDef{ID: "empty"}
	group := vars.NewScope()
	sc := runCall(newRunner(p, testutil.NewFakeDriver()), group, model.ScenarioCall{ScenarioID: "empty"})
	if sc.Status != report.Passed || len(sc.Steps) != 0 || len(group.Local()) != 0 {
		t.Errorf("result %+v, group %v", sc, group.Local())
	}
}

// Every scenario call has its own random stream, keyed by the group path and
// the alias: the data depends on the seed and the place of the call, not on
// what ran before.
func TestScenarioRandomStreams(t *testing.T) {
	p := echoProject(model.Param{Name: "value", HasDefault: true, Default: "{{random.string(12)}}"})
	call := func(alias string) model.ScenarioCall { return model.ScenarioCall{Alias: alias, ScenarioID: "echo"} }

	// runAll runs the calls in order with a fresh runner and returns the
	// value each alias generated.
	runAll := func(seed uint64, groupPath string, aliases ...string) map[string]any {
		d := echoDriver()
		r := newRunner(p, d)
		r.random = random.New(seed)
		for _, alias := range aliases {
			r.runScenario(context.Background(), vars.NewScope(), groupPath, SectionMain, call(alias))
		}
		got := make(map[string]any)
		for i, alias := range aliases {
			got[alias], _ = sent(t, d, "echo", i, "body.value")
		}
		return got
	}

	first := runAll(1, "/root/products", "a", "b")
	if first["a"] == first["b"] {
		t.Errorf("two calls got the same value %v", first["a"])
	}
	if again := runAll(1, "/root/products", "b", "a"); !reflect.DeepEqual(again, first) {
		t.Errorf("order changed the data: %v, then %v", first, again)
	}
	if alone := runAll(1, "/root/products", "b"); alone["b"] != first["b"] {
		t.Errorf("a call alone got %v, in a run %v", alone["b"], first["b"])
	}
	if other := runAll(2, "/root/products", "a"); other["a"] == first["a"] {
		t.Error("another seed gave the same value")
	}
	if elsewhere := runAll(1, "/root/orders", "a"); elsewhere["a"] == first["a"] {
		t.Error("the same alias in another group gave the same value")
	}
}
