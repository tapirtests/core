package engine

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/tapirtests/core/internal/testutil"
	"github.com/tapirtests/core/model"
	"github.com/tapirtests/core/protocol"
	"github.com/tapirtests/core/random"
	"github.com/tapirtests/core/report"
	"github.com/tapirtests/core/vars"
)

const testBaseURL = "http://api.test"

var testEnv = map[string]string{
	"BASE_URL":    testBaseURL,
	"SELLER_USER": "seller",
	"SELLER_PASS": "seller-pass",
	"USER_USER":   "buyer",
	"USER_PASS":   "buyer-pass",
}

func num(s string) json.Number { return json.Number(s) }

// newRunner returns a runner of the project that calls the fake driver.
func newRunner(p *model.Project, d *testutil.FakeDriver) *runner {
	return &runner{
		project: p,
		drivers: protocol.NewRegistry(d),
		env: func(name string) (string, bool) {
			v, ok := testEnv[name]
			return v, ok
		},
		random:      random.New(1),
		baseURL:     testBaseURL,
		stepTimeout: DefaultStepTimeout,
	}
}

// groupScope returns the scope of /root/products whose parent, /root, holds
// the tokens the login scenarios would have saved.
func groupScope() *vars.Scope {
	root := vars.NewScope()
	root.Set("sellerToken", "seller-token")
	root.Set("userToken", "user-token")
	return root.Child()
}

func runCall(r *runner, group *vars.Scope, call model.ScenarioCall) *report.Scenario {
	return r.runScenario(context.Background(), group, "/root/products", SectionMain, call)
}

// lifecycleDriver answers the steps of productLifecycle as a correct API
// would.
func lifecycleDriver() *testutil.FakeDriver {
	product := `{"id": 57, "name": "Phone", "price": 412}`
	return testutil.NewFakeDriver().
		On("createProduct", testutil.Reply(201, testutil.JSON(product))).
		On("getProduct", testutil.Reply(200, testutil.JSON(product))).
		// The buyer may not delete the product, the seller may.
		On("deleteProduct", testutil.Reply(403, nil), testutil.Reply(204, nil))
}

// stepStatuses describes the steps of a scenario result as "id:status",
// with "(ignored)" for ignored failures.
func stepStatuses(sc *report.Scenario) []string {
	out := make([]string, len(sc.Steps))
	for i, step := range sc.Steps {
		out[i] = step.ID + ":" + string(step.Status)
		if step.Ignored {
			out[i] += "(ignored)"
		}
	}
	return out
}

func checkStatuses(t *testing.T, sc *report.Scenario, want ...string) {
	t.Helper()
	if got := stepStatuses(sc); !reflect.DeepEqual(got, want) {
		t.Errorf("steps = %v, want %v", got, want)
	}
}

func checkError(t *testing.T, what, got string, parts ...string) {
	t.Helper()
	if got == "" {
		t.Errorf("%s has no error, want one with %q", what, parts)
		return
	}
	for _, part := range parts {
		if !strings.Contains(got, part) {
			t.Errorf("%s error %q does not mention %q", what, got, part)
		}
	}
}

func checkCalled(t *testing.T, d *testutil.FakeDriver, want ...model.RequestID) {
	t.Helper()
	got := d.Called()
	if len(got) == 0 && len(want) == 0 {
		return
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("called %v, want %v", got, want)
	}
}

// echoProject is a project with one request, "echo", that takes body.value,
// and one scenario, "echo", that passes its input "value" to it. Tests change
// the scenario to probe how inputs get their values; the driver records what
// arrived.
func echoProject(inputs ...model.Param) *model.Project {
	p := testutil.ValidProject()
	p.Requests["echo"] = &model.RequestDef{
		ID:        "echo",
		Operation: model.HTTPOperation{Method: "POST", Path: "/echo"},
		Inputs:    []model.InputField{{Name: "body.value"}},
	}
	p.Scenarios["echo"] = &model.ScenarioDef{
		ID:     "echo",
		Inputs: inputs,
		Steps: []model.Step{
			&model.RequestCall{ID: "echo", RequestID: "echo", Inputs: map[string]model.Value{"body.value": "{{value}}"}},
		},
	}
	return p
}

func echoDriver() *testutil.FakeDriver {
	return testutil.NewFakeDriver().On("echo", testutil.Reply(200, nil))
}

// sent returns the value of an input of the n-th call of a request.
func sent(t *testing.T, d *testutil.FakeDriver, id model.RequestID, n int, input string) (any, bool) {
	t.Helper()
	calls := d.CallsOf(id)
	if len(calls) <= n {
		t.Fatalf("%s was called %d times, want at least %d", id, len(calls), n+1)
	}
	v, ok := calls[n].Inputs[input]
	return v, ok
}
