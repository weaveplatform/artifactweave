package app

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/workers"
)

// The workers module's six operations (API-02, #2247): the probes answer
// anyone, v1/actions platform administrators, and v2/actions, the scaffold
// tsconfig and the options document platform administrators and, with a
// projectKey, that project's administrators (internal/workers/adapters/http
// tests the project case).
const (
	stWrkLive    = "GET /worker/api/v1/system/liveness"
	stWrkReady   = "GET /worker/api/v1/system/readiness"
	stWrkActions = "GET /worker/api/v1/actions"
	stWrkMeta    = "GET /worker/api/v2/actions"
	stWrkTsc     = "GET /worker/api/v1/scaffold/tsconfig"
	stWrkOptions = "GET /worker/api/v1/options"
)

// withWorkers builds the workers module over the fixture's store.
func withWorkers(cfg *RouterConfig) {
	m, err := workers.New(workers.Deps{Store: cfg.Store.(workers.Store)})
	if err != nil {
		panic(err)
	}
	cfg.Workers = m
}

var workersStatusPart = statusPart{
	generated: map[string]bool{
		stWrkLive: true, stWrkReady: true, stWrkActions: true, stWrkMeta: true, stWrkTsc: true, stWrkOptions: true,
	},
	tune: withWorkers,
	rows: func() []statusCase {
		var rows []statusCase
		for _, route := range []string{stWrkLive, stWrkReady} {
			_, path, _ := strings.Cut(route, " ")
			rows = append(rows,
				statusCase{route, path, "", "", 200},
				statusCase{route, path, "user", "", 200},
				// Authentication is skipped, so a bad credential is
				// never read.
				statusCase{route, path, "forged", "", 200},
			)
		}
		for _, route := range []string{stWrkActions, stWrkMeta, stWrkTsc, stWrkOptions} {
			_, path, _ := strings.Cut(route, " ")
			rows = append(rows,
				statusCase{route, path, "admin", "", 200},
				statusCase{route, path, "admin-token", "", 200},
				statusCase{route, path, "", "", 401},
				statusCase{route, path, "anonymous", "", 401},
				statusCase{route, path, "user", "", 403},
				// A projectKey admits only that project's administrators.
				statusCase{route, path + "?projectKey=p1", "user", "", 403},
			)
		}
		return rows
	},
}

// open is r answered whatever credential comes with it.
func open(r matrixRow) matrixRow { r.open = true; return r }

var workersMatrixPart = matrixPart{
	tune: withWorkers,
	rows: func() []matrixRow {
		return []matrixRow{
			open(at(stWrkLive, "", noCredentials, 200)),
			open(at(stWrkReady, "", noCredentials, 200)),
			at(stWrkActions, "", administrators, 200),
			at(stWrkMeta, "", administrators, 200),
			at(stWrkTsc, "", administrators, 200),
			at(stWrkOptions, "", administrators, 200),
		}
	},
}

// TestAccWorkersOverRuntime: the runtime builds the workers module with the
// configured limits. Its probes answer OK without credentials, the
// catalogue lists 43 actions, options' maxCodeChars is
// workers.source_limit, refusals use the Access envelope, and readiness
// answers 503 once the store is closed.
func TestAccWorkersOverRuntime(t *testing.T) {
	const password = "workers-password"
	cfg := testConfig(t)
	cfg.Bootstrap.AdminPassword = password
	cfg.Workers.SourceLimit = 4321
	rt, err := OpenRuntime(t.Context(), cfg, slog.New(slog.DiscardHandler), RuntimeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(NewRouter(RouterConfig{
		Store: rt.Store, Blobs: rt.Blobs, Auth: rt.Auth, Tokens: rt.Tokens,
		Access: rt.modules.access.API(), Configuration: rt.modules.configuration.API(),
		Workers: rt.modules.workers, Logging: rt.Logging, BaseURL: cfg.BaseURL,
	}))
	closed := false
	t.Cleanup(func() {
		server.Close()
		if !closed {
			_ = rt.Close(context.Background())
		}
	})
	call := func(path, user string) (int, string) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		if user != "" {
			req.SetBasicAuth(user, password)
		}
		resp, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		out, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, string(out)
	}
	for _, path := range []string{"/worker/api/v1/system/liveness", "/worker/api/v1/system/readiness"} {
		if status, body := call(path, ""); status != 200 || body != "OK" {
			t.Fatalf("%s: %d %q", path, status, body)
		}
	}
	_, body := call("/worker/api/v1/actions", "admin")
	var names []string
	if err := json.Unmarshal([]byte(body), &names); err != nil || len(names) != 43 {
		t.Fatalf("actions: %d names, %v: %s", len(names), err, body)
	}
	_, body = call("/worker/api/v1/options", "admin")
	if !strings.Contains(body, `"maxCodeChars":4321`) {
		t.Fatalf("options: %s", body)
	}
	status, body := call("/worker/api/v2/actions", "")
	var envelope struct {
		Errors []struct {
			Code    any    `json:"code"`
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := json.Unmarshal([]byte(body), &envelope); status != 401 || err != nil || len(envelope.Errors) != 1 {
		t.Fatalf("anonymous v2/actions: %d %s", status, body)
	}

	if err := rt.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	closed = true
	if status, body := call("/worker/api/v1/system/readiness", ""); status != http.StatusServiceUnavailable {
		t.Fatalf("readiness over a closed store: %d %s", status, body)
	}
	if status, body := call("/worker/api/v1/system/liveness", ""); status != 200 || body != "OK" {
		t.Fatalf("liveness over a closed store: %d %q", status, body)
	}
}
