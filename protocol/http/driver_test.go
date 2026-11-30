package http_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tapirtests/core/engine"
	"github.com/tapirtests/core/format"
	"github.com/tapirtests/core/model"
	"github.com/tapirtests/core/protocol"
	httpdriver "github.com/tapirtests/core/protocol/http"
	"github.com/tapirtests/core/report"
)

func TestExecute(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.EscapedPath() != "/v1/items/a%2Fb%20%3F" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.EscapedPath())
		}
		query := r.URL.Query()
		if query.Get("base") != "1" || !reflect.DeepEqual(query["tag"], []string{"a+b", "2"}) || query.Get("key") != "token" {
			t.Errorf("unexpected query: %v", query)
		}
		cookie, err := r.Cookie("session")
		if err != nil || cookie.Value != "demo" || r.Header.Get("Authorization") != "Bearer example" ||
			r.Header.Get("X-Trace") != "true" || r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("unexpected request headers: %v", r.Header)
		}
		body, err := io.ReadAll(r.Body)
		if err != nil || string(body) != `{"name":"Desk lamp","nullable":null}` {
			t.Errorf("unexpected request body: %s, %v", body, err)
		}
		w.Header().Set("Content-Type", "application/problem+json; charset=utf-8")
		w.Header().Add("X-Tag", "one")
		w.Header().Add("X-Tag", "two")
		w.WriteHeader(http.StatusNotFound)
		io.WriteString(w, `{"id":9007199254740993}`)
	}))
	defer server.Close()

	driver := httpdriver.New(server.Client())
	result, err := driver.Execute(t.Context(), &protocol.Request{
		BaseURL: server.URL + "/v1/?base=1", Operation: model.HTTPOperation{Method: "POST", Path: "/items/{id}"},
		Inputs: map[string]any{
			"path.id": "a/b ?", "query.tag": []any{"a+b", json.Number("2")},
			"body.name": "Desk lamp", "body.nullable": nil,
			"auth.bearer": "example", "auth.key": "token",
			"cookie.session": "demo", "header.X-Trace": true,
		},
		Schemes: map[string]*model.SecurityScheme{
			"bearer": {Type: model.SecurityAPIKey, In: model.InHeader, ParamName: "Authorization", Prefix: "Bearer "},
			"key":    {Type: model.SecurityAPIKey, In: model.InQuery, ParamName: "key"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != 404 || result.Headers["x-tag"] != "one, two" ||
		!reflect.DeepEqual(result.Body, map[string]any{"id": json.Number("9007199254740993")}) ||
		string(result.Raw) != `{"id":9007199254740993}` || result.Duration <= 0 {
		t.Fatalf("unexpected result: %+v", result)
	}
	if result.Sent.Line != "POST "+server.URL+"/v1/items/a%2Fb%20%3F?base=1&key=token&tag=a%2Bb&tag=2" ||
		result.Sent.Headers["cookie"] != "session=demo" ||
		!reflect.DeepEqual(result.Sent.Body, map[string]any{"name": "Desk lamp", "nullable": nil}) {
		t.Fatalf("unexpected sent snapshot: %+v", result.Sent)
	}
}

func TestRedirectAndTextBody(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/redirect" {
			t.Errorf("followed redirect to %s", r.URL.Path)
		}
		w.Header().Set("Location", "/other")
		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(http.StatusFound)
		io.WriteString(w, "redirect response")
	}))
	defer server.Close()
	result, err := httpdriver.New(nil).Execute(t.Context(), request(server.URL, "/redirect"))
	if err != nil || result.Status != 302 || result.Headers["location"] != "/other" || result.Body != "redirect response" {
		t.Fatalf("unexpected redirect result: %+v, %v", result, err)
	}
}

func TestExecuteErrors(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	driver := httpdriver.New(server.Client())
	defer server.Close()

	t.Run("timeout during response body", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
		defer cancel()
		_, err := driver.Execute(ctx, request(server.URL, "/"))
		assertErrorKind(t, err, protocol.ErrTimeout)
	})
	t.Run("canceled", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		_, err := driver.Execute(ctx, request(server.URL, "/"))
		assertErrorKind(t, err, protocol.ErrCanceled)
	})
	t.Run("invalid path input", func(t *testing.T) {
		_, err := driver.Execute(t.Context(), request(server.URL, "/items/{id}"))
		assertErrorKind(t, err, protocol.ErrInvalidRequest)
	})
	t.Run("invalid base URL", func(t *testing.T) {
		_, err := driver.Execute(t.Context(), request("ftp://localhost", "/"))
		assertErrorKind(t, err, protocol.ErrInvalidRequest)
	})
	t.Run("unsupported body type", func(t *testing.T) {
		call := request(server.URL, "/")
		call.Inputs = map[string]any{"body": "example", "header.Content-Type": "text/plain"}
		_, err := driver.Execute(t.Context(), call)
		assertErrorKind(t, err, protocol.ErrInvalidRequest)
	})
	server.Close()
	_, err := driver.Execute(t.Context(), request(server.URL, "/"))
	assertErrorKind(t, err, protocol.ErrNetwork)
}

func request(baseURL, path string) *protocol.Request {
	return &protocol.Request{BaseURL: baseURL, Operation: model.HTTPOperation{Method: "GET", Path: path}}
}

func assertErrorKind(t *testing.T, err error, want protocol.ErrorKind) {
	t.Helper()
	var protocolErr *protocol.Error
	if !errors.As(err, &protocolErr) || protocolErr.Kind != want {
		t.Fatalf("error: %v, want %s", err, want)
	}
}

func TestRunItemsFile(t *testing.T) {
	for _, failMain := range []bool{false, true} {
		name, status := "passed", report.Passed
		if failMain {
			name, status = "failed assertion", report.Failed
		}
		t.Run(name, func(t *testing.T) {
			var mu sync.Mutex
			var calls []string
			created := 0
			exists := false
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				calls = append(calls, r.Method+" "+r.URL.Path)
				w.Header().Set("Content-Type", "application/json")
				switch {
				case r.Method == "POST" && r.URL.Path == "/items":
					created++
					exists = true
					w.WriteHeader(201)
					fmt.Fprintf(w, `{"id":"%d","name":"Desk lamp"}`, created)
				case r.URL.Path != "/items/"+strconv.Itoa(created) || !exists:
					w.WriteHeader(404)
				case r.Method == "GET":
					if failMain && created == 2 {
						io.WriteString(w, `{"name":"Unexpected"}`)
						return
					}
					io.WriteString(w, `{"name":"Desk lamp"}`)
				case r.Method == "DELETE":
					exists = false
					w.WriteHeader(204)
				default:
					w.WriteHeader(405)
				}
			}))
			defer server.Close()
			path := filepath.Join("..", "..", "..", "test-apis", "test-api", "tapir.json")
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			data = []byte(strings.Replace(string(data), "http://127.0.0.1:8080", server.URL, 1))
			project, diagnostics := format.Decode(data, path)
			if diagnostics.HasErrors() {
				t.Fatal(diagnostics)
			}
			result, err := engine.Run(t.Context(), project, engine.Options{Drivers: protocol.NewRegistry(httpdriver.New(server.Client()))})
			if err != nil || result.Status != status {
				t.Fatalf("run: %+v, error: %v", result, err)
			}
			want := []string{"POST /items", "GET /items/1", "DELETE /items/1",
				"POST /items", "GET /items/2", "DELETE /items/2"}
			wantCleanupStatus := 204
			if !failMain {
				want = append(want, "GET /items/2", "DELETE /items/2")
				wantCleanupStatus = 404
			}
			cleanup := result.Root.Groups[1].TearDown[0].Steps[0]
			mu.Lock()
			defer mu.Unlock()
			if !reflect.DeepEqual(calls, want) || exists || cleanup.Status != report.Passed ||
				cleanup.Response == nil || cleanup.Response.Status != wantCleanupStatus {
				t.Fatalf("calls: %v; item exists: %t; cleanup: %+v", calls, exists, cleanup)
			}
		})
	}
}
