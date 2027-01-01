package app

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/internal/platform/instance"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
	"github.com/weaveplatform/artifactweave/test/server/support"
)

// TestAccPfedFollowersOverStores serves pfed's follower JPDs over a runtime
// on SQLite and on PostgreSQL holding synthetic peer records: the
// followers and only they, ordered by id, read as Grid reads them; a taken
// id refused before any follower is called; a removal that ends the
// platform-federation trust only; and pfed's envelope for every refusal.
// test/peers adds and moves a real follower.
func TestAccPfedFollowersOverStores(t *testing.T) {
	for _, backend := range []string{"sqlite", "postgres"} {
		t.Run(backend, func(t *testing.T) {
			testPfedFollowers(t, backend)
		})
	}
}

func testPfedFollowers(t *testing.T, backend string) {
	const password = "pfed-followers-password"
	cfg := testConfig(t)
	cfg.Bootstrap.AdminPassword = password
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
	const (
		berlin  = "jfrt@00000000-0000-4000-8000-0000000000b1"
		cardiff = "jfrt@00000000-0000-4000-8000-0000000000c1"
		dublin  = "jfrt@00000000-0000-4000-8000-0000000000d1"
	)
	for _, p := range []model.Peer{
		{
			InstanceID: berlin, BaseURL: "https://berlin.example", FollowerID: "berlin",
			UseCases: []model.UseCase{model.UsePlatformFederation, model.UseFederatedRepo},
		},
		{
			InstanceID: cardiff, BaseURL: "https://cardiff.example", FollowerID: "a-cardiff",
			UseCases: []model.UseCase{model.UsePlatformFederation},
		},
		// Paired for platform-federation by its own token, so this instance
		// is its follower, not the other way round.
		{
			InstanceID: dublin, BaseURL: "https://dublin.example",
			UseCases: []model.UseCase{model.UsePlatformFederation},
		},
	} {
		p.ProtocolVersion, p.Status, p.LastSeen = instance.ProtocolVersion, model.PeerOnline, time.Now()
		p.PublicKey = make([]byte, 32)
		if err := rt.Store.Peers().Put(t.Context(), p); err != nil {
			t.Fatal(err)
		}
	}
	call := func(method, path, user, pass, body string) (int, string) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), method, server.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if user != "" {
			req.SetBasicAuth(user, pass)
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
		return resp.StatusCode, strings.TrimSpace(string(out))
	}
	admin := func(method, path, body string, want int) string {
		t.Helper()
		status, out := call(method, path, "admin", password, body)
		if status != want {
			t.Fatalf("%s %s: %d %s, want %d", method, path, status, out, want)
		}
		return out
	}
	gridNames := func() []string {
		t.Helper()
		var list []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		}
		if err := json.Unmarshal([]byte(admin(http.MethodGet, "/grid/api/v1/jpds", "", 200)), &list); err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, j := range list {
			out = append(out, j.Name)
		}
		return out
	}

	if got := admin(http.MethodGet, "/pfed/api/v1/jpd", "", 200); got !=
		`[{"id":"a-cardiff","url":"https://cardiff.example"},{"id":"berlin","url":"https://berlin.example"}]` {
		t.Fatalf("followers: %s", got)
	}
	if got := admin(http.MethodGet, "/pfed/api/v1/jpd/berlin", "", 200); got != `{"url":"https://berlin.example"}` {
		t.Fatalf("berlin: %s", got)
	}
	// Grid names a follower without a display name by its follower id.
	if names := gridNames(); !slices.Contains(names, "berlin") || !slices.Contains(names, "a-cardiff") ||
		!slices.Contains(names, dublin) {
		t.Fatalf("Grid's names: %v", names)
	}

	for _, c := range []struct {
		method, path, body string
		status             int
		message            string
	}{
		{
			http.MethodPost, "/pfed/api/v1/jpd", `{"id":"berlin","url":"https://elsewhere.example","pairing_token":"t"}`,
			409, "A follower JPD with id berlin already exists",
		},
		{
			http.MethodPut, "/pfed/api/v1/jpd/berlin", `{"url":"https://berlin.example","pairing_token":"t"}`,
			400, "The pairing token is malformed",
		},
		{http.MethodGet, "/pfed/api/v1/jpd/" + dublin, "", 404, "No follower JPD has id " + dublin},
	} {
		got := admin(c.method, c.path, c.body, c.status)
		var envelope struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		}
		if json.Unmarshal([]byte(got), &envelope) != nil || envelope.Code != pfedCode(c.status) ||
			envelope.Message != c.message {
			t.Errorf("%s %s: %s, want pfed's envelope with %d %q", c.method, c.path, got, c.status, c.message)
		}
	}

	// Removing berlin ends its platform-federation trust and nothing else:
	// it stays a JPD, paired for federated-repo/*, named by its instance id.
	admin(http.MethodDelete, "/pfed/api/v1/jpd/berlin", "", 204)
	p, err := rt.Store.Peers().Get(t.Context(), berlin)
	if err != nil || p.FollowerID != "" || !slices.Equal(p.UseCases, []model.UseCase{model.UseFederatedRepo}) {
		t.Fatalf("berlin after its removal: %+v, %v", p, err)
	}
	admin(http.MethodDelete, "/pfed/api/v1/jpd/a-cardiff", "", 204)
	if _, err := rt.Store.Peers().Get(t.Context(), cardiff); err == nil {
		t.Fatal("a follower paired for nothing else is still recorded")
	}
	if got := admin(http.MethodGet, "/pfed/api/v1/jpd", "", 200); got != "[]" {
		t.Fatalf("followers after the removals: %s", got)
	}
	if names := gridNames(); !slices.Contains(names, berlin) || slices.Contains(names, "a-cardiff") {
		t.Fatalf("Grid's names after the removals: %v", names)
	}
	admin(http.MethodDelete, "/pfed/api/v1/jpd/berlin", "", 404)

	// A non-administrator, needed for the 403.
	if status, out := call(http.MethodPost, "/access/api/v2/users", "admin", password,
		`{"username":"pfed-user","email":"pfed@example.com","password":"Pfed-pass-1"}`); status != http.StatusCreated {
		t.Fatalf("create user: %d %s", status, out)
	}
	for _, c := range []struct {
		user, pass, method, path, body string
		status                         int
	}{
		{"", "", http.MethodGet, "/pfed/api/v1/jpd", "", 401},
		{"pfed-user", "Pfed-pass-1", http.MethodGet, "/pfed/api/v1/jpd", "", 403},
		{"pfed-user", "Pfed-pass-1", http.MethodPost, "/pfed/api/v1/jpd", `{"id":""}`, 403},
		{"pfed-user", "Pfed-pass-1", http.MethodDelete, "/pfed/api/v1/jpd/berlin", "", 403},
	} {
		status, out := call(c.method, c.path, c.user, c.pass, c.body)
		var envelope map[string]any
		if status != c.status || json.Unmarshal([]byte(out), &envelope) != nil ||
			envelope["code"] != pfedCode(c.status) || envelope["message"] == "" {
			t.Errorf("%q %s %s: %d %s, want %d in pfed's envelope", c.user, c.method, c.path, status, out, c.status)
		}
	}
}

// pfedCode is the symbolic code /pfed's envelope gives a status: its
// JAX-RS name, as apierror.New derives it.
func pfedCode(status int) string {
	return strings.ToUpper(strings.ReplaceAll(http.StatusText(status), " ", "_"))
}
