package http

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"mime"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/tapirtests/core/model"
	"github.com/tapirtests/core/protocol"
)

func buildRequest(ctx context.Context, call *protocol.Request) (*http.Request, any, error) {
	if call == nil {
		return nil, nil, fmt.Errorf("request is required")
	}
	var operation model.HTTPOperation
	switch op := call.Operation.(type) {
	case model.HTTPOperation:
		operation = op
	case *model.HTTPOperation:
		if op == nil {
			return nil, nil, fmt.Errorf("HTTP operation is required")
		}
		operation = *op
	default:
		return nil, nil, fmt.Errorf("expected HTTP operation, got %T", call.Operation)
	}
	if operation.Method == "" {
		return nil, nil, fmt.Errorf("HTTP method is required")
	}
	target, err := requestURL(call.BaseURL, operation.Path, call.Inputs)
	if err != nil {
		return nil, nil, err
	}
	query, err := url.ParseQuery(target.RawQuery)
	if err != nil {
		return nil, nil, fmt.Errorf("invalid base URL query: %w", err)
	}
	headers := make(http.Header)
	var cookies []*http.Cookie
	bodyFields := make(map[string]any)
	body, hasBody := call.Inputs["body"]
	var authInputs []string
	for _, name := range slices.Sorted(maps.Keys(call.Inputs)) {
		value := call.Inputs[name]
		location, field, dotted := strings.Cut(name, ".")
		switch {
		case name == "body":
			// The entire body was read above.
		case !dotted || field == "":
			return nil, nil, fmt.Errorf("invalid HTTP input name %q", name)
		case location == "body":
			bodyFields[field] = value
		case location == "auth":
			authInputs = append(authInputs, field)
		case location == "path":
			if !strings.Contains(operation.Path, "{"+field+"}") {
				return nil, nil, fmt.Errorf("unused path input %q", name)
			}
		case location == "query" || location == "header" || location == "cookie":
			if value == nil {
				continue
			}
			switch location {
			case "query":
				if err := addQuery(query, field, value); err != nil {
					return nil, nil, fmt.Errorf("input %q: %w", name, err)
				}
			case "header", "cookie":
				text, err := scalar(value)
				if err != nil {
					return nil, nil, fmt.Errorf("input %q: %w", name, err)
				}
				if location == "header" {
					headers.Set(field, text)
				} else {
					cookie := &http.Cookie{Name: field, Value: text}
					if err := cookie.Valid(); err != nil {
						return nil, nil, fmt.Errorf("input %q: %w", name, err)
					}
					cookies = append(cookies, cookie)
				}
			}
		default:
			return nil, nil, fmt.Errorf("unsupported HTTP input %q", name)
		}
	}
	for _, field := range authInputs {
		if err := applyAuth(field, call, headers, query); err != nil {
			return nil, nil, err
		}
	}
	if len(bodyFields) != 0 {
		if hasBody {
			return nil, nil, fmt.Errorf("whole body cannot be combined with body fields")
		}
		body, hasBody = bodyFields, true
	}

	var raw []byte
	if hasBody {
		contentType := headers.Get("Content-Type")
		if contentType == "" {
			contentType = operation.Consumes
		}
		if contentType == "" {
			contentType = "application/json"
		}
		mediaType, _, err := mime.ParseMediaType(contentType)
		if err != nil || (mediaType != "application/json" && !strings.HasSuffix(mediaType, "+json")) {
			return nil, nil, fmt.Errorf("unsupported request body content type %q", contentType)
		}
		raw, err = json.Marshal(body)
		if err != nil {
			return nil, nil, fmt.Errorf("encode JSON body: %w", err)
		}
		headers.Set("Content-Type", contentType)
	}

	target.RawQuery = query.Encode()
	req, err := http.NewRequestWithContext(ctx, operation.Method, target.String(), bytes.NewReader(raw))
	if err != nil {
		return nil, nil, err
	}
	req.Header = headers
	if host := headers.Get("Host"); host != "" {
		req.Host = host
	}
	for _, cookie := range cookies {
		req.AddCookie(cookie)
	}
	return req, body, nil
}

func requestURL(baseURL, path string, inputs map[string]any) (*url.URL, error) {
	target, err := url.Parse(baseURL)
	if err != nil || target.Hostname() == "" || (target.Scheme != "http" && target.Scheme != "https") ||
		target.Fragment != "" || target.User != nil {
		return nil, fmt.Errorf("base URL must be an absolute HTTP or HTTPS URL without credentials or a fragment")
	}
	if !strings.HasPrefix(path, "/") || strings.ContainsAny(path, "?#") {
		return nil, fmt.Errorf("operation path must start with / and contain no query or fragment")
	}
	var expanded strings.Builder
	for {
		literal, rest, found := strings.Cut(path, "{")
		if strings.Contains(literal, "}") {
			return nil, fmt.Errorf("unexpected } in operation path")
		}
		decoded, err := url.PathUnescape(literal)
		if err != nil {
			return nil, fmt.Errorf("invalid operation path: %w", err)
		}
		expanded.WriteString((&url.URL{Path: decoded, RawPath: literal}).EscapedPath())
		if !found {
			break
		}
		field, next, closed := strings.Cut(rest, "}")
		if !closed || field == "" || strings.Contains(field, "{") {
			return nil, fmt.Errorf("invalid parameter in operation path")
		}
		value, err := scalar(inputs["path."+field])
		if err != nil || value == "" {
			return nil, fmt.Errorf("path parameter %q requires a nonempty scalar", field)
		}
		escaped := url.PathEscape(value)
		if value == "." || value == ".." {
			escaped = strings.ReplaceAll(value, ".", "%2E")
		}
		expanded.WriteString(escaped)
		path = next
	}
	target.RawPath = strings.TrimSuffix(target.EscapedPath(), "/") + expanded.String()
	target.Path, err = url.PathUnescape(target.RawPath)
	if err != nil {
		return nil, fmt.Errorf("invalid operation path: %w", err)
	}
	return target, nil
}

func applyAuth(name string, call *protocol.Request, headers http.Header, query url.Values) error {
	value := call.Inputs["auth."+name]
	if value == nil {
		return nil
	}
	scheme := call.Schemes[name]
	if scheme == nil || scheme.Type != model.SecurityAPIKey || scheme.ParamName == "" {
		return fmt.Errorf("invalid API key scheme %q", name)
	}
	text, err := scalar(value)
	if err != nil {
		return fmt.Errorf("auth input %q: %w", name, err)
	}
	switch scheme.In {
	case model.InHeader:
		headers.Set(scheme.ParamName, scheme.Prefix+text)
	case model.InQuery:
		query.Set(scheme.ParamName, scheme.Prefix+text)
	default:
		return fmt.Errorf("unsupported location %q for auth scheme %q", scheme.In, name)
	}
	return nil
}

func addQuery(query url.Values, name string, value any) error {
	list := reflect.ValueOf(value)
	if list.Kind() == reflect.Slice || list.Kind() == reflect.Array {
		for i := range list.Len() {
			text, err := scalar(list.Index(i).Interface())
			if err != nil {
				return err
			}
			query.Add(name, text)
		}
		return nil
	}
	text, err := scalar(value)
	if err != nil {
		return err
	}
	query.Add(name, text)
	return nil
}

func scalar(value any) (string, error) {
	switch value := value.(type) {
	case string:
		return value, nil
	case bool:
		return strconv.FormatBool(value), nil
	case json.Number:
		return value.String(), nil
	case int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, float32, float64:
		return fmt.Sprint(value), nil
	default:
		return "", fmt.Errorf("expected a string, number or boolean, got %T", value)
	}
}
