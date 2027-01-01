package app

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/weaveplatform/artifactweave/internal/app/config"
	"github.com/weaveplatform/artifactweave/internal/notifications/core/delivery/deliverytest"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
	"github.com/weaveplatform/artifactweave/test/server/support"
)

// webhookServer is one run of the real server over cfg's store.
type webhookServer struct {
	t        *testing.T
	addr     string
	password string
	cancel   context.CancelFunc
	done     chan error
}

// startWebhookServer runs the server until stop or the end of the test.
func startWebhookServer(t *testing.T, cfg config.Config) *webhookServer {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	ready := make(chan string, 1)
	s := &webhookServer{t: t, password: cfg.Bootstrap.AdminPassword, cancel: cancel, done: make(chan error, 1)}
	go func() { s.done <- run(ctx, cfg, slog.New(slog.DiscardHandler), ready) }()
	select {
	case addr := <-ready:
		s.addr = "http://" + addr
	case err := <-s.done:
		cancel()
		t.Fatalf("the server did not start: %v", err)
	}
	t.Cleanup(s.stop)
	return s
}

// stop shuts the server down and waits for it, once.
func (s *webhookServer) stop() {
	if s.cancel == nil {
		return
	}
	s.cancel()
	s.cancel = nil
	if err := <-s.done; err != nil {
		s.t.Error(err)
	}
}

// must sends a request as admin and fails the test unless it answers want.
func (s *webhookServer) must(want int, method, path, body string) string {
	s.t.Helper()
	req, err := http.NewRequestWithContext(s.t.Context(), method, s.addr+path, strings.NewReader(body))
	if err != nil {
		s.t.Fatal(err)
	}
	req.SetBasicAuth("admin", s.password)
	if strings.HasPrefix(body, "{") {
		req.Header.Set("Content-Type", "application/json")
	}
	support.SignInOver(http.DefaultClient, req)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		s.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	out, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != want {
		s.t.Fatalf("%s %s: %d %s, want %d", method, path, resp.StatusCode, out, want)
	}
	return strings.TrimSpace(string(out))
}

// scriptedReceiver answers each request with the next status of its
// script, then 200, and keeps what it got.
type scriptedReceiver struct {
	mu     sync.Mutex
	script []int
	got    []received
}

func (r *scriptedReceiver) router() http.Handler {
	mux := chi.NewRouter()
	mux.HandleFunc("/*", func(w http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(req.Body)
		r.mu.Lock()
		r.got = append(r.got, received{path: req.URL.RequestURI(), method: req.Method, header: req.Header.Clone(), body: string(body)})
		status := http.StatusOK
		if len(r.script) > 0 {
			status, r.script = r.script[0], r.script[1:]
		}
		r.mu.Unlock()
		w.WriteHeader(status)
	})
	return mux
}

func (r *scriptedReceiver) requests() []received {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]received(nil), r.got...)
}

// wait returns once the receiver holds at least n requests.
func (r *scriptedReceiver) wait(t *testing.T, n int, within time.Duration) []received {
	t.Helper()
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		if got := r.requests(); len(got) >= n {
			return got
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("the receiver got %d requests, want %d", len(r.requests()), n)
	return nil
}

// TestAccWebhookDeliverySurvivesRestart stops the server between a
// failed try and its retry (OBS-04 #1769): the receiver answers the first
// event's first try with 500, the server stops while that event and the
// next are still owed, and the server started again on the same store
// tries the first event again, then sends the second, in commit order,
// each body the same document it was before the restart.
func TestAccWebhookDeliverySurvivesRestart(t *testing.T) {
	for _, backend := range []string{"sqlite", "postgres"} {
		t.Run(backend, func(t *testing.T) { testWebhookDeliverySurvivesRestart(t, backend) })
	}
}

func testWebhookDeliverySurvivesRestart(t *testing.T, backend string) {
	recv := &scriptedReceiver{script: []int{http.StatusInternalServerError}}
	srv := httptest.NewServer(recv.router())
	t.Cleanup(srv.Close)

	cfg := testConfig(t)
	cfg.Listen = "127.0.0.1:0"
	cfg.Bootstrap.AdminPassword = "webhook-restart-admin"
	cfg.Webhooks.AllowPrivateTargets = true
	// Long enough that the retry is still waiting when the server stops,
	// short enough that the restarted server sends it soon.
	cfg.Webhooks.RetryWait = 3 * time.Second
	if backend == "postgres" {
		cfg.Database.Driver = backend
		cfg.Database.DSN = sqltest.ScratchDSN(t, sqltest.PostgresDSN(t))
	}

	first := startWebhookServer(t, cfg)
	first.must(http.StatusOK, http.MethodPut, "/artifactory/api/repositories/rs-local", `{"rclass":"local","packageType":"generic"}`)
	hook, _ := json.Marshal(map[string]any{
		"key": "rs", "enabled": true,
		"event_filter": map[string]any{"domain": "artifact", "event_types": []string{"deployed"}, "criteria": map[string]any{"anyLocal": true}},
		"handlers":     []map[string]any{{"handler_type": "webhook", "url": srv.URL + "/restart"}},
	})
	first.must(http.StatusCreated, http.MethodPost, "/event/api/v1/subscriptions", string(hook))
	first.must(http.StatusCreated, http.MethodPut, "/artifactory/rs-local/one.txt", "one")
	first.must(http.StatusCreated, http.MethodPut, "/artifactory/rs-local/two.txt", "two")

	// The first try of one.txt fails; two.txt waits behind it.
	recv.wait(t, 1, 30*time.Second)
	first.stop()
	if got := recv.requests(); len(got) != 1 {
		t.Fatalf("%d requests before the restart, want the failed first try alone", len(got))
	}

	startWebhookServer(t, cfg)
	got := recv.wait(t, 3, 60*time.Second)
	names := make([]string, 0, len(got))
	for _, r := range got {
		fx, err := deliverytest.For("artifact", "deployed")
		if err != nil {
			t.Fatal(err)
		}
		if err := deliverytest.Shape(fx.Payload, []byte(r.body)); err != nil {
			t.Fatalf("%v\n%s", err, r.body)
		}
		var v struct {
			Data struct {
				Name string `json:"name"`
			} `json:"data"`
		}
		if err := json.Unmarshal([]byte(r.body), &v); err != nil {
			t.Fatal(err)
		}
		names = append(names, v.Data.Name)
	}
	if strings.Join(names, ",") != "one.txt,one.txt,two.txt" {
		t.Fatalf("delivered %v, want one.txt's retry before two.txt", names)
	}
	if got[0].body != got[1].body {
		t.Errorf("the retry after the restart sent another document:\n%s\n%s", got[0].body, got[1].body)
	}
	time.Sleep(500 * time.Millisecond)
	if n := len(recv.requests()); n != 3 {
		t.Errorf("%d requests, want each event delivered once after its retry", n)
	}
}
