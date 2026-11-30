package testutil

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"sync"
	"time"

	"github.com/tapirtests/core/model"
	"github.com/tapirtests/core/protocol"
)

// FakeDriver is a protocol.Driver that answers from a script instead of the
// network. Tests tell it what to reply to each request and then check what
// was called, in which order and with which inputs.
//
//	driver := testutil.NewFakeDriver().
//		On("login", testutil.Reply(200, testutil.JSON(`{"token": "abc"}`))).
//		On("createProduct", testutil.Reply(201, testutil.JSON(`{"id": 57}`)))
//
// A request without a script fails with an error, so a test never passes by
// accident on a call it did not expect.
type FakeDriver struct {
	mu       sync.Mutex
	scripts  map[model.RequestID][]Answer
	next     map[model.RequestID]int // index of the next answer per request
	fallback *Answer
	calls    []Call
}

// Answer is one scripted reaction to a call.
type Answer struct {
	Status  int
	Headers map[string]string
	Body    any
	// Err makes the call fail without a response.
	Err error
	// Delay is how long the call takes before it answers. A call that is
	// still waiting when its context ends fails like a real one: with a
	// timeout or a cancellation error.
	Delay time.Duration
	// Func computes the answer from the request; it overrides the fields
	// above. Use it to echo inputs back.
	Func func(req *protocol.Request) Answer
}

// Call is a recorded call of the driver.
type Call struct {
	RequestID model.RequestID
	// Inputs are the inputs the driver received, copied at the time of the call.
	Inputs  map[string]any
	BaseURL string
}

// Reply returns an answer with a status and a body.
func Reply(status int, body any) Answer {
	return Answer{Status: status, Body: body}
}

// Fail returns an answer that makes the call fail without a response.
func Fail(kind protocol.ErrorKind, message string) Answer {
	return Answer{Err: &protocol.Error{Kind: kind, Err: errors.New(message)}}
}

// After returns a copy of the answer that takes the given time.
func (a Answer) After(delay time.Duration) Answer {
	a.Delay = delay
	return a
}

// WithHeaders returns a copy of the answer with response headers.
func (a Answer) WithHeaders(headers map[string]string) Answer {
	a.Headers = headers
	return a
}

// JSON decodes a JSON text into a value the way a real driver decodes a
// response body: objects as map[string]any, arrays as []any, numbers as
// json.Number. It panics on invalid JSON: the text is a constant of a test.
func JSON(text string) any {
	dec := json.NewDecoder(bytes.NewReader([]byte(text)))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		panic(fmt.Sprintf("testutil.JSON(%q): %v", text, err))
	}
	return v
}

// NewFakeDriver returns a driver with an empty script.
func NewFakeDriver() *FakeDriver {
	return &FakeDriver{
		scripts: make(map[model.RequestID][]Answer),
		next:    make(map[model.RequestID]int),
	}
}

// On scripts the answers of a request, replacing an earlier script. Calls get
// the answers in order; when they run out, the last one repeats. So a single
// answer serves every call, and a list scripts a sequence: "the first call
// fails, the second succeeds".
func (d *FakeDriver) On(id model.RequestID, answers ...Answer) *FakeDriver {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.scripts[id] = answers
	d.next[id] = 0
	return d
}

// Otherwise sets the answer for requests that have no script.
func (d *FakeDriver) Otherwise(answer Answer) *FakeDriver {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.fallback = &answer
	return d
}

// Protocol implements protocol.Driver: the fake stands in for the HTTP
// driver, since the requests of test projects are HTTP operations.
func (d *FakeDriver) Protocol() model.Protocol { return model.ProtocolHTTP }

// Execute implements protocol.Driver.
func (d *FakeDriver) Execute(ctx context.Context, req *protocol.Request) (*protocol.Result, error) {
	answer, ok := d.record(req)
	if !ok {
		return nil, protocol.Errorf(protocol.ErrInvalidRequest,
			"fake driver has no answer scripted for request %q", req.RequestID)
	}
	if answer.Func != nil {
		answer = answer.Func(req)
	}

	if answer.Delay > 0 {
		timer := time.NewTimer(answer.Delay)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-ctx.Done():
			return nil, contextError(ctx)
		}
	} else if ctx.Err() != nil {
		return nil, contextError(ctx)
	}

	if answer.Err != nil {
		return nil, answer.Err
	}
	return &protocol.Result{
		Status:   answer.Status,
		Headers:  answer.Headers,
		Body:     answer.Body,
		Duration: answer.Delay,
		Sent:     protocol.Sent{Line: "FAKE " + string(req.RequestID), Body: maps.Clone(req.Inputs)},
	}, nil
}

// record stores the call and picks its answer.
func (d *FakeDriver) record(req *protocol.Request) (Answer, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()

	d.calls = append(d.calls, Call{
		RequestID: req.RequestID,
		Inputs:    maps.Clone(req.Inputs),
		BaseURL:   req.BaseURL,
	})

	script := d.scripts[req.RequestID]
	if len(script) == 0 {
		if d.fallback == nil {
			return Answer{}, false
		}
		return *d.fallback, true
	}
	i := d.next[req.RequestID]
	if i >= len(script) {
		i = len(script) - 1
	} else {
		d.next[req.RequestID] = i + 1
	}
	return script[i], true
}

// contextError turns the end of a context into the error a real driver
// returns: a timeout if the deadline passed, a cancellation otherwise.
func contextError(ctx context.Context) error {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return &protocol.Error{Kind: protocol.ErrTimeout, Err: ctx.Err()}
	}
	return &protocol.Error{Kind: protocol.ErrCanceled, Err: ctx.Err()}
}

// Calls returns the recorded calls in order.
func (d *FakeDriver) Calls() []Call {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]Call(nil), d.calls...)
}

// Called returns the IDs of the called requests in order: the shortest way
// to check what ran and what was skipped.
func (d *FakeDriver) Called() []model.RequestID {
	d.mu.Lock()
	defer d.mu.Unlock()
	ids := make([]model.RequestID, len(d.calls))
	for i, c := range d.calls {
		ids[i] = c.RequestID
	}
	return ids
}

// CallsOf returns the recorded calls of one request in order.
func (d *FakeDriver) CallsOf(id model.RequestID) []Call {
	var calls []Call
	for _, c := range d.Calls() {
		if c.RequestID == id {
			calls = append(calls, c)
		}
	}
	return calls
}

// Compile-time check that FakeDriver is a driver.
var _ protocol.Driver = (*FakeDriver)(nil)
