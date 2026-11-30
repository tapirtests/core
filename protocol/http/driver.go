// Package http implements the HTTP driver for Tapir's protocol registry.
package http

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/tapirtests/core/model"
	"github.com/tapirtests/core/protocol"
)

// Driver executes HTTP requests. It can be shared between concurrent runs.
type Driver struct {
	client http.Client
}

var _ protocol.Driver = (*Driver)(nil)

// New builds a driver with the given client settings, or the standard
// transport if client is nil. Redirects are returned as responses so scenarios
// can assert the status and Location header of the original response.
func New(client *http.Client) *Driver {
	d := &Driver{}
	if client != nil {
		d.client = *client
	}
	d.client.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	return d
}

func (*Driver) Protocol() model.Protocol { return model.ProtocolHTTP }

func (d *Driver) Execute(ctx context.Context, request *protocol.Request) (*protocol.Result, error) {
	req, body, err := buildRequest(ctx, request)
	if err != nil {
		return nil, &protocol.Error{Kind: protocol.ErrInvalidRequest, Err: err}
	}
	sent := protocol.Sent{
		Line: req.Method + " " + req.URL.String(), Headers: normalizeHeaders(req.Header), Body: body,
	}

	start := time.Now()
	response, err := d.client.Do(req)
	if err != nil {
		return nil, transportError(ctx, err)
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(response.Body)
	if err != nil {
		return nil, transportError(ctx, err)
	}
	duration := time.Since(start)
	return &protocol.Result{
		Status: response.StatusCode, Headers: normalizeHeaders(response.Header),
		Body: parseBody(raw, response.Header.Get("Content-Type")), Raw: raw,
		Duration: duration, Sent: sent,
	}, nil
}

func transportError(ctx context.Context, err error) *protocol.Error {
	kind := protocol.ErrNetwork
	var netErr net.Error
	switch {
	case errors.Is(ctx.Err(), context.Canceled), errors.Is(err, context.Canceled):
		kind = protocol.ErrCanceled
	case errors.Is(ctx.Err(), context.DeadlineExceeded), errors.Is(err, context.DeadlineExceeded),
		errors.As(err, &netErr) && netErr.Timeout():
		kind = protocol.ErrTimeout
	}
	return &protocol.Error{Kind: kind, Err: err}
}

func normalizeHeaders(headers http.Header) map[string]string {
	normalized := make(map[string]string, len(headers))
	for name, values := range headers {
		normalized[strings.ToLower(name)] = strings.Join(values, ", ")
	}
	return normalized
}

func parseBody(raw []byte, contentType string) any {
	if len(raw) == 0 {
		return nil
	}
	mediaType, _, _ := mime.ParseMediaType(contentType)
	if mediaType == "application/json" || strings.HasSuffix(mediaType, "+json") {
		if json.Valid(raw) {
			decoder := json.NewDecoder(bytes.NewReader(raw))
			decoder.UseNumber()
			var value any
			if err := decoder.Decode(&value); err == nil {
				return value
			}
		}
		// Retain malformed JSON as text so status and body are still
		// available to assertions and the report.
	}
	return string(raw)
}
