package middleware

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
)

// BodyTimeoutError identifies an expired body read throughout the HTTP stack.
type BodyTimeoutError = httpkit.BodyTimeoutError

type bodyDeadlineKey struct{}

type deadlineBody struct {
	io.ReadCloser
	controller *http.ResponseController
	after      time.Duration

	// Close can run concurrently with Read. Never hold the lock over a read.
	mu       sync.Mutex
	started  bool
	finished bool
}

// BodyDeadline gives a bounded body one time budget, starting at its first
// read. A context deadline alone cannot interrupt an outstanding socket read.
func BodyDeadline(d time.Duration) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if d <= 0 || r.ContentLength == 0 || r.Body == nil || r.Body == http.NoBody {
				next.ServeHTTP(w, r)
				return
			}
			body := &deadlineBody{ReadCloser: r.Body, controller: http.NewResponseController(w), after: d}
			defer body.finish()
			r = r.WithContext(context.WithValue(r.Context(), bodyDeadlineKey{}, body))
			r.Body = body
			next.ServeHTTP(w, r)
		})
	}
}

// ContentBody leaves streamed artifact bytes untimed. The state stays in
// context because a protocol may already have wrapped Body with a size limit.
func ContentBody(r *http.Request) {
	if body, ok := r.Context().Value(bodyDeadlineKey{}).(*deadlineBody); ok {
		body.finish()
	}
}

var unsupportedDeadline sync.Once

func (b *deadlineBody) set(when time.Time) {
	if err := b.controller.SetReadDeadline(when); err != nil {
		if errors.Is(err, http.ErrNotSupported) {
			// In-process requests (for example, from Workers) have no socket.
			unsupportedDeadline.Do(func() { slog.Debug("response writer does not support request body deadlines", "error", err) })
			return
		}
		slog.Debug("set request body deadline", "error", err)
	}
}

func (b *deadlineBody) Read(p []byte) (int, error) {
	b.mu.Lock()
	if !b.started && !b.finished {
		b.started = true
		b.set(time.Now().Add(b.after))
	}
	b.mu.Unlock()
	n, err := b.ReadCloser.Read(p)
	if errors.Is(err, io.EOF) {
		// Go starts a background connection read at EOF. A stale deadline
		// could cancel work even after the caller sent a complete body.
		b.finish()
	} else if errors.Is(err, os.ErrDeadlineExceeded) {
		b.mu.Lock()
		active := b.started && !b.finished
		// Once the client stalls, leave the socket deadline expired. Clearing
		// it lets net/http block again while draining the unread request.
		b.finished = true
		b.mu.Unlock()
		if active {
			return n, &BodyTimeoutError{After: b.after}
		}
	}
	return n, err //nolint:wrapcheck // preserve the request body reader contract
}

func (b *deadlineBody) finish() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.started && !b.finished {
		b.set(time.Time{})
	}
	b.finished = true
}

func (b *deadlineBody) Close() error {
	b.finish()
	return b.ReadCloser.Close() //nolint:wrapcheck // preserve the request body closer contract
}
