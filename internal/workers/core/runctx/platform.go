package runctx

import (
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"

	"github.com/weaveplatform/artifactweave/internal/platform/outbound"
	workersapi "github.com/weaveplatform/artifactweave/internal/workers/api"
)

// platform answers clients.platformHttp: args are (method, endpoint,
// headers, data), the order of JFrog's request method [J]; the helper maps
// get, post, put, patch and delete onto it. The request runs in-process
// through the router as the worker's creator, with the platformToken as its
// bearer credential, so every authentication, authorization, limit and
// idempotency middleware applies, and no TCP connection is made.
func (s *Services) platform(ctx context.Context, args []json.RawMessage) (json.RawMessage, error) {
	var method, endpoint string
	if len(args) > 1 {
		_ = json.Unmarshal(args[0], &method)
		_ = json.Unmarshal(args[1], &endpoint)
	}
	method = strings.ToUpper(cmp.Or(method, http.MethodGet))
	if s.exec.Test && method != http.MethodGet && method != http.MethodHead && method != http.MethodOptions {
		return nil, ErrWriteRefused
	}
	target, err := s.r.platformURL(endpoint)
	if err != nil {
		return nil, err
	}
	hp := s.r.handler.Load()
	if hp == nil {
		return nil, ErrNotReady
	}
	tok, err := s.token(ctx)
	if err != nil {
		return nil, err
	}
	var h map[string]string
	var data json.RawMessage
	if len(args) > 2 {
		h = headers(args[2])
	}
	if len(args) > 3 {
		data = args[3]
	}
	reader, contentType := body(data)
	//nolint:contextcheck // detached inherits ctx's deadline and cancellation; only its values are dropped.
	req, err := http.NewRequestWithContext(workersapi.WithChain(detached{ctx}, s.chain), method, target.String(), reader)
	if err != nil {
		return nil, ErrForeignURL
	}
	// A server request always has a body and its request URI; handlers
	// rely on both.
	if req.Body == nil {
		req.Body = http.NoBody
	}
	req.RequestURI = target.RequestURI()
	setHeaders(req, h, contentType)
	req.Header.Set("Authorization", "Bearer "+tok)
	rec := newRecorder()
	(*hp).ServeHTTP(rec, req)
	if rec.over {
		return nil, ErrResponseTooLarge
	}
	return marshal(toResponse(cmp.Or(rec.status, http.StatusOK), rec.header, rec.body.Bytes()))
}

// platformURL resolves a platformHttp endpoint against the base URL: a
// path, with or without its leading slash, or an absolute URL on the base
// URL's origin. Any other URL is refused, so platformHttp never leaves the
// instance.
func (r *Runtime) platformURL(endpoint string) (*url.URL, error) {
	u, err := url.Parse(endpoint)
	if err != nil || u.User != nil || u.Opaque != "" {
		return nil, ErrForeignURL
	}
	base := r.base
	if base == nil {
		// Without base_url the request still runs in-process; its Host is
		// only what the handler sees.
		base = &url.URL{Scheme: "http", Host: "localhost"}
	}
	if u.Scheme != "" || u.Host != "" {
		if u.Scheme != "http" && u.Scheme != "https" || r.base == nil ||
			outbound.Origin(u) != outbound.Origin(base) {
			return nil, ErrForeignURL
		}
	} else if !strings.HasPrefix(u.Path, "/") {
		u.Path = "/" + u.Path
	}
	return &url.URL{Scheme: base.Scheme, Host: base.Host, Path: u.Path, RawPath: u.RawPath, RawQuery: u.RawQuery}, nil
}

// detached is a context with its parent's deadline and cancellation and
// none of its values. An execution started by an HTTP request (execute, a
// test, a before-action gate) runs under that request's context, which
// carries the router's own state: chi's route context, whose path the
// outer request has already consumed, would make the in-process request
// route as a sub-router's and answer 405 or 404; the outer principal and
// Decider must not stand in for the platformToken's either. Only the call
// chain is carried over, explicitly.
type detached struct{ context.Context } //nolint:containedctx // the parent is the point: its deadline and Done

// Value answers nothing: no value of the parent reaches the request.
func (detached) Value(any) any { return nil }
