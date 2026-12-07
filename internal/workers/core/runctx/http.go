package runctx

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// response is what a platformHttp or axios call resolves with. platformHttp
// scripts read status, headers and data (IPlatformHttpResponse); axios
// scripts statusText too. The helper rejects by status, so it carries
// every status alike.
type response struct {
	Status     int               `json:"status"`
	StatusText string            `json:"statusText"` //nolint:tagliatelle // axios's member name
	Headers    map[string]string `json:"headers"`
	Data       any               `json:"data"`
}

// body returns the request body a script's data argument describes, and
// the Content-Type axios would give it: a string as it is, form-encoded;
// any other JSON value as JSON. Absent or null data sends no body.
func body(data json.RawMessage) (io.Reader, string) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return nil, ""
	}
	var s string
	if trimmed[0] == '"' && json.Unmarshal(trimmed, &s) == nil {
		return strings.NewReader(s), "application/x-www-form-urlencoded"
	}
	return bytes.NewReader(trimmed), "application/json"
}

// headers reads a script's headers object: string values as they are, any
// other scalar in its JSON text; an absent or malformed object is none.
func headers(raw json.RawMessage) map[string]string {
	var in map[string]any
	if len(raw) == 0 || json.Unmarshal(raw, &in) != nil {
		return nil
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		switch v := v.(type) {
		case nil:
		case string:
			out[k] = v
		default:
			b, _ := json.Marshal(v)
			out[k] = string(b)
		}
	}
	return out
}

// setHeaders applies a script's headers and the body's default type.
func setHeaders(req *http.Request, h map[string]string, contentType string) {
	for k, v := range h {
		req.Header.Set(k, v)
	}
	if contentType != "" && req.Header.Get("Content-Type") == "" {
		req.Header.Set("Content-Type", contentType)
	}
}

// toResponse builds a script's response from a status, headers and a body
// of at most MaxResponse bytes. Header names are lower case and repeated
// values joined with ", ", as axios gives them. data is the body parsed as
// JSON when it is JSON, as axios's default transform does, else the body
// as a string.
func toResponse(status int, h http.Header, raw []byte) response {
	out := response{Status: status, StatusText: http.StatusText(status), Headers: make(map[string]string, len(h))}
	for k, v := range h {
		out.Headers[strings.ToLower(k)] = strings.Join(v, ", ")
	}
	var parsed any
	if len(bytes.TrimSpace(raw)) > 0 && json.Unmarshal(raw, &parsed) == nil {
		out.Data = parsed
	} else {
		out.Data = string(raw)
	}
	return out
}

// readCapped reads r up to MaxResponse bytes; more is ErrResponseTooLarge.
func readCapped(r io.Reader) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, MaxResponse+1))
	if err != nil {
		return nil, fmt.Errorf("read the response: %w", err)
	}
	if len(b) > MaxResponse {
		return nil, ErrResponseTooLarge
	}
	return b, nil
}

// recorder is the ResponseWriter of an in-process platformHttp request: it
// keeps at most MaxResponse bytes of body and refuses the rest, so a
// handler streaming a large file stops instead of filling the server's
// memory.
type recorder struct {
	header http.Header
	status int
	body   bytes.Buffer
	over   bool
}

func newRecorder() *recorder { return &recorder{header: http.Header{}} }

func (w *recorder) Header() http.Header { return w.header }

func (w *recorder) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
}

func (w *recorder) Write(p []byte) (int, error) {
	w.WriteHeader(http.StatusOK)
	if w.body.Len()+len(p) > MaxResponse {
		w.over = true
		return 0, ErrResponseTooLarge
	}
	return w.body.Write(p) //nolint:wrapcheck // bytes.Buffer never fails
}

// Flush lets a streaming handler flush; the body is kept until it returns.
func (w *recorder) Flush() {}
