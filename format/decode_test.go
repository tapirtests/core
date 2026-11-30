package format_test

import (
	"encoding/json"
	"errors"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tapirtests/core/diag"
	"github.com/tapirtests/core/engine"
	"github.com/tapirtests/core/format"
	"github.com/tapirtests/core/internal/testutil"
	"github.com/tapirtests/core/model"
	"github.com/tapirtests/core/protocol"
	"github.com/tapirtests/core/report"
)

func TestLoadAndRunItems(t *testing.T) {
	project, diagnostics, err := format.Load("../../test-apis/test-api/tapir.json")
	if err != nil || diagnostics.HasErrors() {
		t.Fatalf("load: %v, diagnostics: %v", err, diagnostics)
	}
	create := project.Scenarios["create"]
	step := create.Steps[0].(*model.RequestCall)
	if create.ID != "create" || project.Requests["createItem"].ID != "createItem" ||
		step.Timeout != 5*time.Second || step.Expect[0].Value != json.Number("201") {
		t.Fatalf("unexpected scenario or step: %+v, %+v", create, step)
	}
	if !create.Inputs[1].HasDefault || create.Inputs[1].Default != nil || project.Scenarios["read"].Inputs[0].HasDefault {
		t.Fatal("explicit null and absent defaults were not distinguished")
	}
	driver := testutil.NewFakeDriver().
		On("createItem", testutil.Reply(201, testutil.JSON(`{"id":"42","name":"Desk lamp"}`))).
		On("getItem", testutil.Reply(200, testutil.JSON(`{"id":"42","name":"Desk lamp"}`))).
		On("deleteItem", testutil.Reply(204, nil))
	run, err := engine.Run(t.Context(), project, engine.Options{Drivers: protocol.NewRegistry(driver), Target: "/root/with-setup"})
	if err != nil || run.Status != report.Passed {
		t.Fatalf("run: %+v, error: %v", run, err)
	}
	calls := driver.Calls()
	if len(calls) != 3 || calls[0].Inputs["body.name"] != "Desk lamp" ||
		calls[1].RequestID != "getItem" || calls[1].Inputs["path.id"] != "42" ||
		calls[2].RequestID != "deleteItem" || calls[2].Inputs["path.id"] != "42" {
		t.Fatalf("unexpected calls: %+v", calls)
	}
}

func TestDecodeErrors(t *testing.T) {
	const prefix = `{"formatVersion":"1","name":"Demo","baseUrl":"http://localhost","root":{"name":"root"}`
	const request = `,"requests":{"get":{"operation":{"protocol":"http","method":"GET","path":"/items"}}}`
	const steps = `,"scenarios":{"read":{"steps":[{"id":"read","type":"request","requestId":"get"`
	tests := []struct {
		name, input string
		pointer     diag.Pointer
		message     string
	}{
		{"malformed", prefix, "", "valid UTF-8 JSON"},
		{"trailing document", prefix + `}{}`, "", "valid UTF-8 JSON"},
		{"unknown field", prefix + `,"scenarios":{"read":{"steps":[],"typo":true}}}`, "", "unknown field"},
		{"duplicate field", prefix + `,"name":"Other"}`, "/name", "duplicate"},
		{"duplicate nested key", prefix + `,"requests":{"a/b":{"custom":true,"custom":false}}}`, "/requests/a~1b/custom", "duplicate"},
		{"unsupported version", strings.Replace(prefix, `"1"`, `"2"`, 1) + `}`, "/formatVersion", "unsupported format version"},
		{"base URL template", strings.Replace(prefix, "http://localhost", "{{random.uuid}}", 1) + `}`, "/baseUrl", "only supports env templates"},
		{"unknown protocol", prefix + strings.Replace(request, `"http"`, `"grpc"`, 1) + `}`, "/requests/get/operation/protocol", "expected protocol"},
		{"unknown step type", prefix + request + strings.Replace(steps, `"request"`, `"stream"`, 1) + `}]}}}`, "/scenarios/read/steps/0/type", "expected step type"},
		{"broken reference", prefix + steps + `}]}}}`, "/scenarios/read/steps/0/requestId", "get"},
		{"timeout overflow", prefix + request + steps + `,"timeout":9223372036854775807}]}}}`, "/scenarios/read/steps/0/timeout", "positive duration"},
		{"missing expected value", prefix + request + steps + `,"expect":[{"path":"$.body","op":"equals"}]}]}}}`, "/scenarios/read/steps/0/expect/0/value", "requires a value"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			project, diagnostics := format.Decode([]byte(tt.input), "tapir.json")
			if project != nil || !diagnostics.HasErrors() {
				t.Fatalf("expected invalid project, got %+v and %v", project, diagnostics)
			}
			for _, diagnostic := range diagnostics {
				if diagnostic.Severity == diag.Error && diagnostic.Location.File == "tapir.json" &&
					diagnostic.Location.Pointer == tt.pointer && strings.Contains(diagnostic.Message, tt.message) {
					return
				}
			}
			t.Fatalf("missing diagnostic at %q containing %q: %v", tt.pointer, tt.message, diagnostics)
		})
	}
}

func TestLoadMissingFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing.json")
	project, diagnostics, err := format.Load(path)
	if project != nil || len(diagnostics) != 0 || !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("load missing file: %+v, %v, %v", project, diagnostics, err)
	}
}
