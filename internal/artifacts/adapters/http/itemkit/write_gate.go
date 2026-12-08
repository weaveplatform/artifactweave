package itemkit

import (
	"net/http"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/baseurl"
)

// GateWrites is the router's middleware for the write gates (HOOK-03).
// The item services gate a write deep below the handler that received it,
// where no request is in sight, so for every request that can write (any
// method but GET, HEAD and OPTIONS) it hands them the request's headers
// and base URL (artapi.WithGateClient) and a warning carrier, and writes
// the carrier's warnings as X-JFrog-Worker-Warning when the handler
// starts its answer. Every API that creates items, the item route, the
// native protocols, the registry and the trash can, answers a WARN so
// without a change of its own. Without a gate it returns next itself.
func (s *Kit) GateWrites(next http.Handler) http.Handler {
	if s.Gate == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
			next.ServeHTTP(w, r)
			return
		}
		ctx := artapi.WithGateClient(artapi.WithGateWarnings(r.Context()), r, baseurl.From(r.Context())+"/artifactory")
		r = r.WithContext(ctx)
		next.ServeHTTP(&warningWriter{ResponseWriter: w, r: r}, r)
	})
}

// warningWriter sets the request's gate warnings on the answer's headers
// as its status line goes out: the gates run before a handler answers, so
// by then they have added every warning.
type warningWriter struct {
	http.ResponseWriter
	r       *http.Request
	started bool
}

func (w *warningWriter) start() {
	if !w.started {
		w.started = true
		artapi.SetGateWarningHeader(w.r.Context(), w.Header())
	}
}

func (w *warningWriter) WriteHeader(status int) {
	w.start()
	w.ResponseWriter.WriteHeader(status)
}

func (w *warningWriter) Write(b []byte) (int, error) {
	w.start()
	return w.ResponseWriter.Write(b) //nolint:wrapcheck // the writer's own error
}

// Flush passes a flush on, for handlers that stream their answer.
func (w *warningWriter) Flush() {
	w.start()
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Unwrap lets http.ResponseController reach the server's writer.
func (w *warningWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
