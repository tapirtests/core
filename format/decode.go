package format

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"slices"
	"time"
	"unicode/utf8"

	"github.com/tapirtests/core/diag"
	"github.com/tapirtests/core/model"
	"github.com/tapirtests/core/model/validate"
)

// Load reads and validates a tapir.json file. An I/O failure is returned
// separately from diagnostics about the document itself.
func Load(path string) (*model.Project, diag.List, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	project, diagnostics := Decode(data, path)
	return project, diagnostics, nil
}

// Decode reads a version 1 tapir.json document and validates the resulting
// project. Errors yield a nil project. Warnings allow the project to be used.
func Decode(data []byte, file string) (*model.Project, diag.List) {
	fail := func(code diag.Code, ptr diag.Pointer, err error) (*model.Project, diag.List) {
		return nil, diag.List{diag.Errorf(code, diag.At(file, ptr), "%v", err)}
	}
	if !utf8.Valid(data) || !json.Valid(data) {
		return fail("F0100", diag.Root, fmt.Errorf("expected one valid UTF-8 JSON document"))
	}
	scanner := json.NewDecoder(bytes.NewReader(data))
	scanner.UseNumber()
	if ptr, err := checkKeys(scanner, diag.Root); err != nil {
		return fail("F0101", ptr, err)
	}
	var wire document
	if err := decode(data, &wire); err != nil {
		return fail("F0200", diag.Root, err)
	}
	project, ptr, err := wire.project()
	if err != nil {
		return fail("F0201", ptr, err)
	}
	diagnostics := validate.Project(project, file)
	if diagnostics.HasErrors() {
		return nil, diagnostics
	}
	return project, diagnostics
}

// checkKeys walks an already syntax-checked document so duplicate keys are
// detected before decoding maps or structs can overwrite them.
func checkKeys(decoder *json.Decoder, ptr diag.Pointer) (diag.Pointer, error) {
	token, err := decoder.Token()
	if err != nil {
		return ptr, err
	}
	switch token {
	case json.Delim('{'):
		seen := make(map[string]bool)
		for decoder.More() {
			key, err := decoder.Token()
			if err != nil {
				return ptr, err
			}
			name := key.(string)
			child := ptr.Key(name)
			if seen[name] {
				return child, fmt.Errorf("duplicate field %q", name)
			}
			seen[name] = true
			if child, err := checkKeys(decoder, child); err != nil {
				return child, err
			}
		}
	case json.Delim('['):
		for i := 0; decoder.More(); i++ {
			if child, err := checkKeys(decoder, ptr.Index(i)); err != nil {
				return child, err
			}
		}
	default:
		return ptr, nil
	}
	_, err = decoder.Token()
	return ptr, err
}

func decode(data []byte, target any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	decoder.UseNumber()
	return decoder.Decode(target)
}

type document struct {
	Schema          string                         `json:"$schema"`
	FormatVersion   string                         `json:"formatVersion"`
	Name            string                         `json:"name"`
	BaseURL         string                         `json:"baseUrl"`
	Spec            *model.SpecRef                 `json:"spec"`
	Env             []model.EnvVarDecl             `json:"env"`
	SecuritySchemes map[string]*securityScheme     `json:"securitySchemes"`
	Requests        map[model.RequestID]*request   `json:"requests"`
	Scenarios       map[model.ScenarioID]*scenario `json:"scenarios"`
	Root            *model.Group                   `json:"root"`
}

type securityScheme struct {
	Type      model.SecurityType `json:"type"`
	In        model.ParamIn      `json:"in"`
	ParamName string             `json:"paramName"`
	Prefix    string             `json:"prefix"`
}

type request struct {
	Operation   *httpOperation               `json:"operation"`
	Inputs      []model.InputField           `json:"inputs"`
	Responses   map[string]model.ResponseDef `json:"responses"`
	Custom      bool                         `json:"custom"`
	Description string                       `json:"description"`
}

type httpOperation struct {
	Protocol model.Protocol `json:"protocol"`
	model.HTTPOperation
}

type scenario struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	GeneratedBy string         `json:"generatedBy"`
	Inputs      []parameter    `json:"inputs"`
	Outputs     []output       `json:"outputs"`
	Steps       []*requestStep `json:"steps"`
}

type parameter struct {
	Name        string          `json:"name"`
	Default     json.RawMessage `json:"default"`
	Description string          `json:"description"`
}

type output struct {
	Name  string          `json:"name"`
	Value json.RawMessage `json:"value"`
}

type requestStep struct {
	ID          string                 `json:"id"`
	Type        string                 `json:"type"`
	RequestID   model.RequestID        `json:"requestId"`
	Inputs      map[string]model.Value `json:"inputs"`
	Extract     map[string]string      `json:"extract"`
	Expect      []expectation          `json:"expect"`
	IgnoreError bool                   `json:"ignoreError"`
	Timeout     *int64                 `json:"timeout"`
	Description string                 `json:"description"`
}

type expectation struct {
	Path  string          `json:"path"`
	Op    model.AssertOp  `json:"op"`
	Value json.RawMessage `json:"value"`
}

func (d document) project() (*model.Project, diag.Pointer, error) {
	p := &model.Project{
		FormatVersion: d.FormatVersion, Name: d.Name, BaseURL: d.BaseURL,
		Env: d.Env, Root: d.Root,
		SecuritySchemes: make(map[string]*model.SecurityScheme, len(d.SecuritySchemes)),
		Requests:        make(map[model.RequestID]*model.RequestDef, len(d.Requests)),
		Scenarios:       make(map[model.ScenarioID]*model.ScenarioDef, len(d.Scenarios)),
	}
	if d.Spec != nil {
		p.Spec = *d.Spec
		if p.Spec == (model.SpecRef{}) {
			return nil, diag.Root.Key("spec"), fmt.Errorf("spec requires type, source and hash")
		}
	}
	for name, scheme := range d.SecuritySchemes {
		if scheme != nil {
			p.SecuritySchemes[name] = &model.SecurityScheme{
				Name: name, Type: scheme.Type, In: scheme.In, ParamName: scheme.ParamName, Prefix: scheme.Prefix,
			}
		} else {
			p.SecuritySchemes[name] = nil
		}
	}
	for _, id := range sortedKeys(d.Requests) {
		req := d.Requests[id]
		ptr := diag.Root.Key("requests").Key(string(id))
		if req == nil || req.Operation == nil {
			return nil, ptr.Key("operation"), fmt.Errorf("operation is required")
		}
		if req.Operation.Protocol != model.ProtocolHTTP {
			return nil, ptr.Key("operation").Key("protocol"), fmt.Errorf("expected protocol %q, got %q", model.ProtocolHTTP, req.Operation.Protocol)
		}
		p.Requests[id] = &model.RequestDef{
			ID: id, Operation: req.Operation.HTTPOperation, Inputs: req.Inputs,
			Responses: req.Responses, Custom: req.Custom, Description: req.Description,
		}
	}
	for _, id := range sortedKeys(d.Scenarios) {
		ptr := diag.Root.Key("scenarios").Key(string(id))
		def, where, err := d.Scenarios[id].definition(id, ptr)
		if err != nil {
			return nil, where, err
		}
		p.Scenarios[id] = def
	}
	return p, diag.Root, nil
}

func sortedKeys[K ~string, V any](items map[K]V) []K {
	keys := make([]K, 0, len(items))
	for key := range items {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}

func (s *scenario) definition(id model.ScenarioID, ptr diag.Pointer) (*model.ScenarioDef, diag.Pointer, error) {
	if s == nil || s.Steps == nil {
		return nil, ptr.Key("steps"), fmt.Errorf("steps array is required")
	}
	def := &model.ScenarioDef{
		ID: id, Name: s.Name, Description: s.Description, GeneratedBy: s.GeneratedBy,
	}
	for i, input := range s.Inputs {
		value, err := readValue(input.Default)
		if err != nil {
			return nil, ptr.Key("inputs").Index(i).Key("default"), err
		}
		def.Inputs = append(def.Inputs, model.Param{
			Name: input.Name, Description: input.Description, Default: value, HasDefault: input.Default != nil,
		})
	}
	for i, out := range s.Outputs {
		value, err := readValue(out.Value)
		if err != nil {
			return nil, ptr.Key("outputs").Index(i).Key("value"), err
		}
		if out.Value == nil {
			return nil, ptr.Key("outputs").Index(i).Key("value"), fmt.Errorf("output value is required")
		}
		def.Outputs = append(def.Outputs, model.Output{Name: out.Name, Value: value})
	}
	for i, step := range s.Steps {
		call, where, err := step.call(ptr.Key("steps").Index(i))
		if err != nil {
			return nil, where, err
		}
		def.Steps = append(def.Steps, call)
	}
	return def, ptr, nil
}

func (s *requestStep) call(ptr diag.Pointer) (*model.RequestCall, diag.Pointer, error) {
	if s == nil || s.Type != "request" {
		return nil, ptr.Key("type"), fmt.Errorf("expected step type %q", "request")
	}
	call := &model.RequestCall{
		ID: s.ID, RequestID: s.RequestID, Inputs: s.Inputs, Extract: s.Extract,
		IgnoreError: s.IgnoreError, Description: s.Description,
	}
	if s.Timeout != nil {
		ms := *s.Timeout
		if ms <= 0 || ms > math.MaxInt64/int64(time.Millisecond) {
			return nil, ptr.Key("timeout"), fmt.Errorf("timeout must be a positive duration in milliseconds")
		}
		call.Timeout = time.Duration(ms) * time.Millisecond
	}
	for i, check := range s.Expect {
		valuePtr := ptr.Key("expect").Index(i).Key("value")
		needsValue := check.Op != model.OpExists && check.Op != model.OpNotExists
		if needsValue && check.Value == nil {
			return nil, valuePtr, fmt.Errorf("operator %q requires a value", check.Op)
		}
		if !needsValue && check.Value != nil {
			return nil, valuePtr, fmt.Errorf("operator %q takes no value", check.Op)
		}
		value, err := readValue(check.Value)
		if err != nil {
			return nil, valuePtr, err
		}
		call.Expect = append(call.Expect, model.Assertion{Path: check.Path, Op: check.Op, Value: value})
	}
	return call, ptr, nil
}

func readValue(raw json.RawMessage) (model.Value, error) {
	var value model.Value
	err := decode(raw, &value)
	if err == io.EOF {
		err = nil
	}
	return value, err
}
