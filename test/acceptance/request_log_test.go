package acceptance

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
)

// TestAccAuditLogWaitsForRunningHandler holds a download's handler open after
// its client has the whole body, as a remote download does while it records
// the delivery (#2035), and logs each request only when its handler returns,
// as AccessLog does. A ping's line then lands before the download's, which
// is the miss awaitLoggedSoFar could not see; auditLog must still find it.
func TestAccAuditLogWaitsForRunningHandler(t *testing.T) {
	w := &world{}
	release := make(chan struct{})
	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
			next.ServeHTTP(rw, req)
			_, _ = fmt.Fprintf(&w.stderr, `{"msg":"request","method":%q,"path":%q,"status":200}`+"\n", req.Method, req.URL.Path)
		})
	})
	r.Get("/provider.zip", func(rw http.ResponseWriter, _ *http.Request) {
		rw.Header().Set("Content-Length", "3")
		_, _ = io.WriteString(rw, "zip")
		rw.(http.Flusher).Flush()
		<-release
	})
	r.Get("/ping", func(http.ResponseWriter, *http.Request) {})
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})

	get := func(path string) string {
		t.Helper()
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, srv.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return string(body)
	}
	if got := get("/provider.zip"); got != "zip" {
		t.Fatalf("download body = %q, want %q", got, "zip")
	}
	get("/ping")
	for deadline := time.Now().Add(2 * time.Second); !strings.Contains(w.stderr.String(), `"/ping"`); {
		if time.Now().After(deadline) {
			t.Fatal("the ping was never logged")
		}
		time.Sleep(10 * time.Millisecond)
	}
	downloaded := func(log string) error {
		if !strings.Contains(log, `"path":"/provider.zip"`) {
			return fmt.Errorf("did not fetch /provider.zip")
		}
		return nil
	}
	if downloaded(w.stderr.String()) == nil {
		t.Fatal("the download was logged before its handler returned; the test no longer models #2035")
	}

	go func() {
		time.Sleep(200 * time.Millisecond)
		close(release)
	}()
	if err := w.auditLog(downloaded); err != nil {
		t.Fatalf("auditLog missed a download whose handler was still running: %v", err)
	}
}
