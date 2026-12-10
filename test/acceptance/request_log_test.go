package acceptance

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/go-chi/chi/v5"
)

func TestUnitCombinedTerraformAuditWaitsForDiscovery(t *testing.T) {
	const discovery = "/.well-known/terraform.json"
	const requestID = "setup-discovery"
	r := chi.NewRouter()
	r.Get(discovery, func(rw http.ResponseWriter, _ *http.Request) {
		rw.Header().Set("X-Request-ID", requestID)
		rw.Header().Set("Connection", "close")
		_, _ = io.WriteString(rw, `{"modules.v1":"/modules/","providers.v1":"/providers/"}`)
	})
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)

	synctest.Test(t, func(t *testing.T) {
		w := &world{url: srv.URL}
		logDiscovery := func(id string) {
			_, _ = fmt.Fprintf(&w.stderr, `{"msg":"request","method":"GET","path":%q,"status":200,"request_id":%q}`+"\n", discovery, id)
		}
		logDiscovery("earlier-discovery")
		_, _ = fmt.Fprintf(&w.stderr, `{"msg":"diagnostic","request_id":%q}`+"\n", requestID)
		done := make(chan error, 1)
		go func() {
			_, err := w.combinedTerraformRegistryServices()
			if err == nil {
				w.markCommand()
			}
			done <- err
		}()
		// The HTTP response has reached setup, which can either wait for its
		// access record or mark the command before the log copy delivers it.
		synctest.Wait()
		logDiscovery(requestID)
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if log := w.stderr.String()[w.commandLog:]; log != "" {
			t.Fatalf("setup discovery leaked into the native command audit: %v", combinedTerraformRoutes(log))
		}

		// The same route is still forbidden when the command makes the request.
		logDiscovery("command-discovery")
		err := w.auditLog(combinedTerraformRoutes)
		const unexpected = "combined init used an unexpected route: GET /.well-known/terraform.json (200)"
		if err == nil || err.Error() != unexpected {
			t.Fatalf("command discovery audit = %v, want %q", err, unexpected)
		}
	})
}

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

	// The download's client and the ping are separate processes in a
	// scenario. Without this the ping would reuse the download's connection
	// and wait behind its held handler instead of overtaking it.
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
	get := func(path string) string {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := client.Do(req)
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
	w.markCommand()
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
	if len(w.answers(http.MethodGet, "/provider.zip")) != 0 {
		t.Fatal("the download was logged before its handler returned; the test no longer models #2035")
	}

	go func() {
		time.Sleep(200 * time.Millisecond)
		close(release)
	}()
	if err := w.serverAnsweredSinceCommand(http.StatusOK, http.MethodGet, "/provider.zip"); err != nil {
		t.Fatalf("command audit missed a download whose handler was still running: %v", err)
	}
}

// TestAccServerAnsweredWaitsForRunningHandler: "the server answered" finds
// a download whose line is logged only after the check has begun, as a
// helm .prov or go .zip download's is when its handler records the
// download after the client has exited (#2284).
func TestAccServerAnsweredWaitsForRunningHandler(t *testing.T) {
	w := &world{}
	go func() {
		time.Sleep(200 * time.Millisecond)
		_, _ = io.WriteString(&w.stderr, `{"msg":"request","method":"GET","path":"/acme-0.1.0.tgz.prov","status":200}`+"\n")
	}()
	if err := w.serverAnswered(http.StatusOK, http.MethodGet, "/acme-0.1.0.tgz.prov"); err != nil {
		t.Fatalf("missed a line logged after the check began: %v", err)
	}
}

func TestAccCommandAnswerRejectsMissingGET(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := &world{}
		_, _ = io.WriteString(&w.stderr, `{"msg":"request","method":"GET","path":"/web-0.1.0.tgz","status":200}`+"\n")
		w.markCommand()
		_, _ = io.WriteString(&w.stderr, `{"msg":"request","method":"HEAD","path":"/web-0.1.0.tgz","status":200}`+"\n")
		_, _ = io.WriteString(&w.stderr, `{"msg":"request","method":"GET","path":"/acme-0.1.0.tgz","status":200}`+"\n")
		start := time.Now()
		err := w.serverAnsweredSinceCommand(http.StatusOK, http.MethodGet, "/web-0.1.0.tgz")
		if err == nil || !strings.Contains(err.Error(), "was answered [] since the last command, expected 200") {
			t.Fatalf("wanted the current command's GET failure, got %v", err)
		}
		if elapsed := time.Since(start); elapsed < auditLogWait || elapsed >= auditLogWait+time.Second {
			t.Fatalf("audit waited %s, expected a bounded timeout of about %s", elapsed, auditLogWait)
		}
	})
}
