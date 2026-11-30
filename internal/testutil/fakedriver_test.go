package testutil

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/tapirtests/core/model"
	"github.com/tapirtests/core/protocol"
)

func exec(t *testing.T, d *FakeDriver, id model.RequestID, inputs map[string]any) *protocol.Result {
	t.Helper()
	res, err := d.Execute(context.Background(), &protocol.Request{RequestID: id, Inputs: inputs})
	if err != nil {
		t.Fatalf("Execute(%q): %v", id, err)
	}
	return res
}

func TestFakeDriverReplies(t *testing.T) {
	d := NewFakeDriver().
		On("login", Reply(200, JSON(`{"token": "abc"}`)).WithHeaders(map[string]string{"content-type": "application/json"})).
		On("deleteProduct", Reply(204, nil))

	res := exec(t, d, "login", nil)
	if res.Status != 200 {
		t.Errorf("status = %d", res.Status)
	}
	if want := map[string]any{"token": "abc"}; !reflect.DeepEqual(res.Body, want) {
		t.Errorf("body = %#v, want %#v", res.Body, want)
	}
	if res.Headers["content-type"] != "application/json" {
		t.Errorf("headers = %v", res.Headers)
	}
	if res.Sent.Line != "FAKE login" {
		t.Errorf("sent line = %q", res.Sent.Line)
	}

	if res := exec(t, d, "deleteProduct", nil); res.Status != 204 || res.Body != nil {
		t.Errorf("deleteProduct: status %d, body %#v", res.Status, res.Body)
	}
}

// A single answer serves every call; a list is a sequence whose last answer
// repeats.
func TestFakeDriverSequence(t *testing.T) {
	d := NewFakeDriver().
		On("always", Reply(200, nil)).
		On("flaky", Reply(500, nil), Reply(503, nil), Reply(200, nil))

	for i := 0; i < 3; i++ {
		if res := exec(t, d, "always", nil); res.Status != 200 {
			t.Errorf("always, call %d: status %d", i, res.Status)
		}
	}
	for i, want := range []int{500, 503, 200, 200, 200} {
		if res := exec(t, d, "flaky", nil); res.Status != want {
			t.Errorf("flaky, call %d: status %d, want %d", i, res.Status, want)
		}
	}

	// A new script starts from its beginning.
	d.On("flaky", Reply(404, nil))
	if res := exec(t, d, "flaky", nil); res.Status != 404 {
		t.Errorf("after rescripting: status %d", res.Status)
	}
}

// A call nobody scripted must not pass by accident.
func TestFakeDriverUnscriptedRequest(t *testing.T) {
	d := NewFakeDriver()
	_, err := d.Execute(context.Background(), &protocol.Request{RequestID: "unexpected"})

	var perr *protocol.Error
	if !errors.As(err, &perr) || perr.Kind != protocol.ErrInvalidRequest {
		t.Fatalf("error = %v, want an invalid_request error", err)
	}
	// The call is recorded anyway: the test can see what was attempted.
	if got := d.Called(); len(got) != 1 || got[0] != "unexpected" {
		t.Errorf("Called() = %v", got)
	}

	d.Otherwise(Reply(418, nil))
	if res := exec(t, d, "unexpected", nil); res.Status != 418 {
		t.Errorf("with a fallback: status %d", res.Status)
	}
}

func TestFakeDriverError(t *testing.T) {
	d := NewFakeDriver().On("login", Fail(protocol.ErrNetwork, "connection refused"))

	res, err := d.Execute(context.Background(), &protocol.Request{RequestID: "login"})
	if res != nil {
		t.Errorf("result = %+v, want none", res)
	}
	var perr *protocol.Error
	if !errors.As(err, &perr) || perr.Kind != protocol.ErrNetwork {
		t.Fatalf("error = %v, want a network error", err)
	}
	if err.Error() != "network: connection refused" {
		t.Errorf("error text = %q", err)
	}
}

func TestFakeDriverFunc(t *testing.T) {
	d := NewFakeDriver().On("echo", Answer{Func: func(req *protocol.Request) Answer {
		return Reply(200, map[string]any{"name": req.Inputs["body.name"]})
	}})

	res := exec(t, d, "echo", map[string]any{"body.name": "Phone"})
	if want := map[string]any{"name": "Phone"}; !reflect.DeepEqual(res.Body, want) {
		t.Errorf("body = %#v, want %#v", res.Body, want)
	}
}

func TestFakeDriverRecordsCalls(t *testing.T) {
	d := NewFakeDriver().Otherwise(Reply(200, nil))

	inputs := map[string]any{"path.id": json.Number("57"), "auth.bearer": nil}
	_, err := d.Execute(context.Background(), &protocol.Request{RequestID: "getProduct", BaseURL: "http://api", Inputs: inputs})
	if err != nil {
		t.Fatal(err)
	}
	exec(t, d, "login", nil)
	exec(t, d, "getProduct", map[string]any{"path.id": json.Number("58")})

	if got, want := d.Called(), []model.RequestID{"getProduct", "login", "getProduct"}; !reflect.DeepEqual(got, want) {
		t.Errorf("Called() = %v, want %v", got, want)
	}

	// Inputs are copied at call time: changing the map afterwards does not
	// rewrite history.
	inputs["path.id"] = json.Number("999")
	delete(inputs, "auth.bearer")

	calls := d.CallsOf("getProduct")
	if len(calls) != 2 {
		t.Fatalf("CallsOf(getProduct) has %d calls", len(calls))
	}
	first := calls[0]
	if first.BaseURL != "http://api" || first.Inputs["path.id"] != json.Number("57") {
		t.Errorf("first call = %+v", first)
	}
	// An explicit null input is recorded as a key with a nil value.
	if v, ok := first.Inputs["auth.bearer"]; !ok || v != nil {
		t.Errorf("auth.bearer = %#v (present %v), want an explicit null", v, ok)
	}
	if calls[1].Inputs["path.id"] != json.Number("58") {
		t.Errorf("second call = %+v", calls[1])
	}
}

func TestFakeDriverDelay(t *testing.T) {
	d := NewFakeDriver().On("slow", Reply(200, nil).After(30*time.Millisecond))

	start := time.Now()
	res := exec(t, d, "slow", nil)
	if elapsed := time.Since(start); elapsed < 30*time.Millisecond {
		t.Errorf("answered after %v, want at least 30ms", elapsed)
	}
	if res.Duration != 30*time.Millisecond {
		t.Errorf("duration = %v", res.Duration)
	}
}

func TestFakeDriverTimeout(t *testing.T) {
	d := NewFakeDriver().On("slow", Reply(200, nil).After(time.Minute))

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()

	start := time.Now()
	_, err := d.Execute(ctx, &protocol.Request{RequestID: "slow"})
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("the call did not stop on timeout: took %v", elapsed)
	}
	var perr *protocol.Error
	if !errors.As(err, &perr) || perr.Kind != protocol.ErrTimeout {
		t.Fatalf("error = %v, want a timeout error", err)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Error("the timeout error does not wrap context.DeadlineExceeded")
	}
}

func TestFakeDriverCancel(t *testing.T) {
	d := NewFakeDriver().On("slow", Reply(200, nil).After(time.Minute))

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(20 * time.Millisecond)
		cancel()
	}()

	_, err := d.Execute(ctx, &protocol.Request{RequestID: "slow"})
	var perr *protocol.Error
	if !errors.As(err, &perr) || perr.Kind != protocol.ErrCanceled {
		t.Fatalf("error = %v, want a cancellation error", err)
	}
}

// A call made with a context that is already over does not answer.
func TestFakeDriverDeadContext(t *testing.T) {
	d := NewFakeDriver().On("login", Reply(200, nil))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := d.Execute(ctx, &protocol.Request{RequestID: "login"})
	var perr *protocol.Error
	if !errors.As(err, &perr) || perr.Kind != protocol.ErrCanceled {
		t.Fatalf("error = %v, want a cancellation error", err)
	}
}

func TestFakeDriverIsSafeForConcurrentUse(t *testing.T) {
	d := NewFakeDriver().On("ping", Reply(200, nil))

	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := d.Execute(context.Background(), &protocol.Request{RequestID: "ping"}); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()

	if got := len(d.Calls()); got != 50 {
		t.Errorf("recorded %d calls, want 50", got)
	}
}

func TestJSON(t *testing.T) {
	got := JSON(`{"id": 57, "price": 19.99, "tags": ["new"], "owner": null}`)
	want := map[string]any{
		"id":    json.Number("57"),
		"price": json.Number("19.99"),
		"tags":  []any{"new"},
		"owner": nil,
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("JSON = %#v, want %#v", got, want)
	}

	defer func() {
		if recover() == nil {
			t.Error("JSON does not panic on invalid input")
		}
	}()
	JSON(`{"id": `)
}

func TestFakeDriverProtocol(t *testing.T) {
	registry := protocol.NewRegistry(NewFakeDriver())
	if _, ok := registry.Driver(model.ProtocolHTTP); !ok {
		t.Error("the fake driver does not register as the HTTP driver")
	}
}
