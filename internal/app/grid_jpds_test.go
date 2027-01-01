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
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
	"github.com/weaveplatform/artifactweave/test/server/support"
)

// gridJPD is the part of a JPDResponse the scenario reads.
type gridJPD struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	URL      string `json:"url"`
	Local    bool   `json:"local"`
	Location struct {
		City    string `json:"city_name"`
		Country string `json:"country_code"`
	} `json:"location"`
	Status struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"status"`
}

// TestAccGridJPDsOverStores serves GET /grid/api/v1/jpds over a runtime on
// SQLite and on PostgreSQL holding synthetic peer records: the local
// instance and each peer with its derived status and location, the
// filters, and the administrator-only refusals in Grid's flat envelope.
func TestAccGridJPDsOverStores(t *testing.T) {
	for _, backend := range []string{"sqlite", "postgres"} {
		t.Run(backend, func(t *testing.T) {
			testGridJPDs(t, backend)
		})
	}
}

func testGridJPDs(t *testing.T, backend string) {
	const password = "grid-jpds-password"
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
	local, err := rt.Store.Instance().ID(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	for _, p := range []model.Peer{
		{
			InstanceID: "jfrt@00000000-0000-4000-8000-0000000000b1", BaseURL: "https://berlin.example",
			DisplayName: "Berlin", CityName: "Berlin", CountryCode: "DE", Status: model.PeerOnline, LastSeen: now,
		},
		{
			InstanceID: "jfrt@00000000-0000-4000-8000-0000000000c1", BaseURL: "https://cardiff.example",
			DisplayName: "Cardiff", Status: model.PeerOnline, LastSeen: now.Add(-time.Hour),
		},
		{
			InstanceID: "jfrt@00000000-0000-4000-8000-0000000000e1", BaseURL: "https://edinburgh.example",
			DisplayName: "Edinburgh", Status: model.PeerUnauthorized, LastSeen: now,
		},
	} {
		p.ProtocolVersion = instance.ProtocolVersion
		p.UseCases = []model.UseCase{model.UseFederatedRepo}
		p.PublicKey = make([]byte, 32)
		if err := rt.Store.Peers().Put(t.Context(), p); err != nil {
			t.Fatal(err)
		}
	}
	call := func(user, pass, query string) (int, string) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+"/grid/api/v1/jpds"+query, nil)
		if err != nil {
			t.Fatal(err)
		}
		if user != "" {
			req.SetBasicAuth(user, pass)
		}
		resp, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, string(body)
	}
	list := func(query string) []gridJPD {
		t.Helper()
		status, body := call("admin", password, query)
		var out []gridJPD
		if status != http.StatusOK || json.Unmarshal([]byte(body), &out) != nil {
			t.Fatalf("GET jpds%s: %d %s", query, status, body)
		}
		return out
	}

	all := list("")
	want := []struct{ name, code string }{
		{"Berlin", "ONLINE"}, {"Cardiff", "OFFLINE"}, {"Edinburgh", "UNAUTHORIZED"}, {local, "ONLINE"},
	}
	if len(all) != len(want) {
		t.Fatalf("JPDs %+v, want %d", all, len(want))
	}
	for i, w := range want {
		if all[i].Name != w.name || all[i].Status.Code != w.code || all[i].Local != (w.name == local) {
			t.Errorf("JPD %d: %+v, want %s %s", i, all[i], w.name, w.code)
		}
	}
	if b := all[0]; b.Location.City != "Berlin" || b.Location.Country != "DE" || b.URL != "https://berlin.example" {
		t.Errorf("Berlin: %+v", b)
	}
	if l := all[3]; l.ID != local || l.URL != "https://local.example" {
		t.Errorf("local JPD: %+v", l)
	}
	if c := all[1]; !strings.Contains(c.Status.Message, "has not answered since") {
		t.Errorf("Cardiff's OFFLINE is unexplained: %+v", c)
	}
	if got := list("?status=OFFLINE"); len(got) != 1 || got[0].Name != "Cardiff" {
		t.Errorf("status filter: %+v", got)
	}
	if got := list("?name=*in*&url=https://*.example"); len(got) != 2 || got[0].Name != "Berlin" || got[1].Name != "Edinburgh" {
		t.Errorf("name and URL filters: %+v", got)
	}
	if got := list("?tag=prod"); len(got) != 0 {
		t.Errorf("tag filter: %+v", got)
	}

	// A non-administrator, needed for the 403.
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, server.URL+"/access/api/v2/users",
		strings.NewReader(`{"username":"grid-user","email":"grid@example.com","password":"Grid-pass-1"}`))
	if err != nil {
		t.Fatal(err)
	}
	req.SetBasicAuth("admin", password)
	support.SignInOver(server.Client(), req)
	req.Header.Set("Content-Type", "application/json")
	resp, err := server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create user: %d", resp.StatusCode)
	}
	for _, c := range []struct {
		user, pass, query string
		status            int
		code              string
	}{
		{"", "", "", http.StatusUnauthorized, "UNAUTHORIZED"},
		{"grid-user", "Grid-pass-1", "", http.StatusForbidden, "FORBIDDEN"},
		{"grid-user", "Grid-pass-1", "?status=BOGUS", http.StatusForbidden, "FORBIDDEN"},
		{"admin", password, "?status=BOGUS", http.StatusBadRequest, "BAD_REQUEST"},
	} {
		status, body := call(c.user, c.pass, c.query)
		var envelope map[string]any
		if status != c.status || json.Unmarshal([]byte(body), &envelope) != nil ||
			envelope["code"] != c.code || envelope["message"] == "" {
			t.Errorf("%q%s: %d %s, want %d in Grid's envelope with %s", c.user, c.query, status, body, c.status, c.code)
		}
		if c.status == http.StatusBadRequest {
			if details, _ := envelope["details"].([]any); len(details) != 1 {
				t.Errorf("400 names no field: %s", body)
			}
		}
	}
}
