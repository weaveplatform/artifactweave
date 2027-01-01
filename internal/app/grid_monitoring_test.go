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
	"time"

	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/internal/platform/instance"
	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
	"github.com/weaveplatform/artifactweave/test/server/support"
)

// TestAccGridMonitoringOverStores serves Grid monitoring over a runtime on
// SQLite and on PostgreSQL: users created through the access API join the
// access stream, and synthetic cursors of an inactive target, which is
// never sent to, drive each status through the list, the summary and the
// detail, with the cursor's sent sequence read back through migration
// 0004's column.
func TestAccGridMonitoringOverStores(t *testing.T) {
	for _, backend := range []string{"sqlite", "postgres"} {
		t.Run(backend, func(t *testing.T) {
			testGridMonitoring(t, backend)
		})
	}
}

// monitoredUser is the part of an EntityListItem the test reads.
type monitoredUser struct {
	ID      string `json:"entity_id"`
	Targets []struct {
		Status      string `json:"status"`
		Description string `json:"status_description"`
	} `json:"targets"`
}

func testGridMonitoring(t *testing.T, backend string) {
	const password = "grid-monitoring-password"
	cfg := testConfig(t)
	cfg.Bootstrap.AdminPassword = password
	cfg.BaseURL = "https://local.example/"
	if backend == "postgres" {
		cfg.Database.Driver = "postgres"
		cfg.Database.DSN = sqltest.ScratchDSN(t, sqltest.PostgresDSN(t))
	}
	rt, err := OpenRuntime(t.Context(), cfg, slog.New(slog.DiscardHandler), RuntimeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(NewRouter(RouterConfig{
		Store: rt.Store, Blobs: rt.Blobs, Auth: rt.Auth, Tokens: rt.Tokens,
		Access: rt.modules.access.API(), Configuration: rt.modules.configuration.API(),
		Federation: rt.modules.federation, Logging: rt.Logging, BaseURL: cfg.BaseURL,
	}))
	t.Cleanup(func() {
		server.Close()
		if err := rt.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	ctx := t.Context()
	local, err := rt.Store.Instance().ID(ctx)
	if err != nil {
		t.Fatal(err)
	}
	const berlin = "jfrt@00000000-0000-4000-8000-0000000000b1"
	if err := rt.Store.Peers().Put(ctx, model.Peer{
		InstanceID: berlin, BaseURL: "https://berlin.example", DisplayName: "Berlin",
		Status: model.PeerOnline, LastSeen: time.Now(), ProtocolVersion: instance.ProtocolVersion,
		UseCases: []model.UseCase{model.UseAccessFederation}, PublicKey: make([]byte, 32),
	}); err != nil {
		t.Fatal(err)
	}
	call := func(method, path, body string, auth bool) (int, string) {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, method, server.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if auth {
			req.SetBasicAuth("admin", password)
			support.SignInOver(server.Client(), req)
		}
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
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
	must := func(method, path, body string, want int) string {
		t.Helper()
		status, out := call(method, path, body, true)
		if status != want {
			t.Fatalf("%s %s: %d %s, want %d", method, path, status, out, want)
		}
		return out
	}
	must(http.MethodPost, "/grid/api/v1/topology",
		`{"name":"Sites","sites":[{"site_name":"Berlin"},{"site_name":"`+local+`"}]}`, http.StatusCreated)
	// Inactive: the stream keeps Berlin's entries and sends it none, so
	// only the cursors below move its statuses.
	if err := rt.Store.Platform().PutAccessTarget(ctx, model.AccessFederationTarget{
		Name: "berlin", PeerInstanceID: berlin,
		Entities: []model.FederatedEntity{model.EntityUsers},
	}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"u1", "u2", "u3"} {
		must(http.MethodPost, "/access/api/v2/users",
			`{"username":"`+name+`","email":"`+name+`@example.com","password":"Pass-word-1"}`, http.StatusCreated)
	}
	statuses := func(query string) map[string]string {
		t.Helper()
		var page struct {
			Entities []monitoredUser `json:"entities"`
			Total    int             `json:"total_count"`
		}
		out := must(http.MethodGet, "/grid/api/v1/topology/sites/monitoring/entities?entity_type=users"+query, "", http.StatusOK)
		if err := json.Unmarshal([]byte(out), &page); err != nil || page.Total != len(page.Entities) {
			t.Fatalf("list %s: %v", out, err)
		}
		got := map[string]string{}
		for _, e := range page.Entities {
			if len(e.Targets) != 1 {
				t.Fatalf("%s's targets: %+v", e.ID, e.Targets)
			}
			got[e.ID] = e.Targets[0].Status
		}
		return got
	}
	same := func(what string, got, want map[string]string) {
		t.Helper()
		if len(got) != len(want) {
			t.Errorf("%s: %v, want %v", what, got, want)
		}
		for k, v := range want {
			if got[k] != v {
				t.Errorf("%s: %v, want %v", what, got, want)
			}
		}
	}
	same("before any delivery", statuses(""), map[string]string{"u1": "pending", "u2": "pending", "u3": "pending"})

	cursor := outbox.PeerCursor{PeerInstanceID: berlin, Stream: model.AccessStream, AckedSeq: 1, SentSeq: 2, LastSent: time.Now()}
	if err := rt.Store.Outbox().RaiseCursor(ctx, cursor.PeerInstanceID, cursor.Stream, cursor.AckedSeq, cursor.SentSeq, cursor.LastSent); err != nil {
		t.Fatal(err)
	}
	same("acknowledged, sent, queued", statuses(""), map[string]string{"u1": "success", "u2": "in_progress", "u3": "pending"})
	same("in_progress counts pending", statuses("&status=IN_PROGRESS"), map[string]string{"u2": "in_progress", "u3": "pending"})
	summary := must(http.MethodGet, "/grid/api/v1/topology/sites/monitoring/entities/summary", "", http.StatusOK)
	if !strings.Contains(summary, `{"counts":{"failure":0,"in_progress":2,"success":1},"entity_type":"users"}`) {
		t.Errorf("summary %s", summary)
	}

	cursor.LastError = "connection refused"
	if err := rt.Store.Outbox().FailCursor(ctx, cursor.PeerInstanceID, cursor.Stream, cursor.AckedSeq, cursor.LastError); err != nil {
		t.Fatal(err)
	}
	same("a delivery error", statuses(""), map[string]string{"u1": "success", "u2": "failure", "u3": "failure"})
	var detail monitoredUser
	out := must(http.MethodGet, "/grid/api/v1/topology/sites/monitoring/entities/users/u3", "", http.StatusOK)
	if json.Unmarshal([]byte(out), &detail) != nil || detail.ID != "u3" || len(detail.Targets) != 1 ||
		detail.Targets[0].Description != "connection refused" {
		t.Errorf("detail %s", out)
	}

	for _, c := range []struct {
		path string
		auth bool
		want int
	}{
		{"/grid/api/v1/topology/sites/monitoring/entities/summary", false, http.StatusUnauthorized},
		{"/grid/api/v1/topology/nowhere/monitoring/entities/summary", true, http.StatusNotFound},
		{"/grid/api/v1/topology/sites/monitoring/entities/users/nobody", true, http.StatusNotFound},
		{"/grid/api/v1/topology/sites/monitoring/entities?entity_type=builds", true, http.StatusBadRequest},
		{"/grid/api/v1/topology/sites/monitoring/entities?entity_type=users&page_token=bad", true, http.StatusBadRequest},
		{"/grid/api/v1/topology/sites/monitoring/entities?entity_type=users&modified_after=2026-01-01T00:00:00Z", true, http.StatusBadRequest},
	} {
		if status, body := call(http.MethodGet, c.path, "", c.auth); status != c.want {
			t.Errorf("GET %s: %d %s, want %d", c.path, status, body, c.want)
		}
	}
}
