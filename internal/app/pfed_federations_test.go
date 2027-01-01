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

// TestAccPfedFederationsOverStores serves pfed's platform federations over
// a runtime on SQLite and on PostgreSQL holding synthetic followers:
// create, list by name, get and delete; a taken name (409), an unknown or
// malformed body (400) and an unknown id (404) in pfed's envelope; a
// removed follower leaving every federation that named it; and the
// administrator boundary.
func TestAccPfedFederationsOverStores(t *testing.T) {
	for _, backend := range []string{"sqlite", "postgres"} {
		t.Run(backend, func(t *testing.T) {
			testPfedFederations(t, backend)
		})
	}
}

// pfedEntities is the entity list 7.x's createFederation requires.
const pfedEntities = `[{"type":"catalog.customLabels"},{"type":"xray.curationCondition"},` +
	`{"type":"xray.curationPkgType"},{"type":"xray.curationPolicy"}]`

func pfedFederationBody(name string, targets ...string) string {
	ids, _ := json.Marshal(append([]string{}, targets...))
	return `{"name":"` + name + `","description":"` + name + ` sites","connection_groups":{"source-jpd":{"target_jpd_ids":` +
		string(ids) + `}},"entities":` + pfedEntities + `}`
}

func testPfedFederations(t *testing.T, backend string) {
	const password = "pfed-federations-password"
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
	const dublin = "jfrt@00000000-0000-4000-8000-0000000000d1"
	for _, p := range []model.Peer{
		{
			InstanceID: "jfrt@00000000-0000-4000-8000-0000000000b1", BaseURL: "https://berlin.example",
			FollowerID: "berlin", UseCases: []model.UseCase{model.UsePlatformFederation},
		},
		{
			InstanceID: "jfrt@00000000-0000-4000-8000-0000000000c1", BaseURL: "https://cardiff.example",
			FollowerID: "cardiff", UseCases: []model.UseCase{model.UsePlatformFederation},
		},
		// This instance's controller: a platform-federation peer without a
		// follower id, which no connection group may name.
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
	type details struct {
		ID               string `json:"id"`
		Name             string `json:"name"`
		Description      string `json:"description"`
		ConnectionGroups map[string]struct {
			TargetJpdIDs []string `json:"target_jpd_ids"`
		} `json:"connection_groups"`
		Entities []struct {
			Type string `json:"type"`
		} `json:"entities"`
	}
	read := func(out string) details {
		t.Helper()
		var d details
		if err := json.Unmarshal([]byte(out), &d); err != nil {
			t.Fatalf("%s: %v", out, err)
		}
		return d
	}
	targets := func(d details) string {
		return strings.Join(d.ConnectionGroups["source-jpd"].TargetJpdIDs, ",")
	}

	if got := admin(http.MethodGet, "/pfed/api/v1/federations", "", 200); got != "[]" {
		t.Fatalf("no federations: %s", got)
	}
	zulu := read(admin(http.MethodPost, "/pfed/api/v1/federations",
		pfedFederationBody("zulu", "berlin", "cardiff"), 201))
	if !strings.HasPrefix(zulu.ID, "fed-") || zulu.Name != "zulu" || zulu.Description != "zulu sites" ||
		len(zulu.ConnectionGroups) != 1 || targets(zulu) != "berlin,cardiff" || len(zulu.Entities) != 4 ||
		zulu.Entities[0].Type != "catalog.customLabels" {
		t.Fatalf("created: %+v", zulu)
	}
	alpha := read(admin(http.MethodPost, "/pfed/api/v1/federations", pfedFederationBody("alpha", "cardiff"), 201))
	if got := read(admin(http.MethodGet, "/pfed/api/v1/federations/"+zulu.ID, "", 200)); targets(got) != "berlin,cardiff" ||
		got.Name != "zulu" {
		t.Fatalf("read back: %+v", got)
	}
	if got := admin(http.MethodGet, "/pfed/api/v1/federations", "", 200); got !=
		`[{"id":"`+alpha.ID+`","name":"alpha"},{"id":"`+zulu.ID+`","name":"zulu"}]` {
		t.Fatalf("federations by name: %s", got)
	}

	for _, c := range []struct {
		body    string
		status  int
		message string
	}{
		{pfedFederationBody("zulu", "berlin"), 409, "A federation named zulu already exists"},
		{pfedFederationBody("x", "nowhere"), 400, "No follower JPD has id nowhere"},
		{pfedFederationBody("x", dublin), 400, "No follower JPD has id " + dublin},
		{pfedFederationBody("x", ""), 400, "No follower JPD has id "},
		{pfedFederationBody("x", "berlin", "berlin"), 400, "target_jpd_ids lists follower JPD berlin more than once"},
		{pfedFederationBody("", "berlin"), 400, "name is required"},
		{
			`{"name":"x","connection_groups":{"eu":{"target_jpd_ids":["berlin"]}},"entities":` + pfedEntities + `}`,
			400, "connection_groups must contain exactly one key, source-jpd",
		},
		{
			`{"name":"x","connection_groups":{"source-jpd":{"target_jpd_ids":["berlin"]}},"entities":[{"type":"xray.curationPolicy"}]}`,
			400, "entities must list catalog.customLabels, xray.curationCondition, xray.curationPkgType, xray.curationPolicy, each once",
		},
	} {
		got := admin(http.MethodPost, "/pfed/api/v1/federations", c.body, c.status)
		var envelope struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		}
		if json.Unmarshal([]byte(got), &envelope) != nil || envelope.Code != pfedCode(c.status) ||
			envelope.Message != c.message {
			t.Errorf("POST %s: %s, want pfed's envelope with %d %q", c.body, got, c.status, c.message)
		}
	}
	if got := admin(http.MethodGet, "/pfed/api/v1/federations/fed-absent", "", 404); got !=
		`{"code":"NOT_FOUND","message":"No federation has id fed-absent"}` {
		t.Errorf("absent: %s", got)
	}

	// Removing a follower takes it out of every federation that named it;
	// a federation left with none stays.
	admin(http.MethodDelete, "/pfed/api/v1/jpd/cardiff", "", 204)
	if got := read(admin(http.MethodGet, "/pfed/api/v1/federations/"+zulu.ID, "", 200)); targets(got) != "berlin" {
		t.Errorf("zulu after cardiff's removal: %+v", got)
	}
	if got := admin(http.MethodGet, "/pfed/api/v1/federations/"+alpha.ID, "", 200); !strings.Contains(got,
		`"connection_groups":{"source-jpd":{"target_jpd_ids":[]}}`) {
		t.Errorf("alpha after cardiff's removal: %s", got)
	}

	// Deleting a federation leaves its followers added, and its name free.
	admin(http.MethodDelete, "/pfed/api/v1/federations/"+zulu.ID, "", 204)
	admin(http.MethodDelete, "/pfed/api/v1/federations/"+zulu.ID, "", 404)
	if got := admin(http.MethodGet, "/pfed/api/v1/jpd", "", 200); got != `[{"id":"berlin","url":"https://berlin.example"}]` {
		t.Errorf("followers after the delete: %s", got)
	}
	admin(http.MethodPost, "/pfed/api/v1/federations", pfedFederationBody("zulu", "berlin"), 201)

	if status, out := call(http.MethodPost, "/access/api/v2/users", "admin", password,
		`{"username":"pfed-fed-user","email":"pfed-fed@example.com","password":"Pfed-pass-1"}`); status != http.StatusCreated {
		t.Fatalf("create user: %d %s", status, out)
	}
	for _, c := range []struct {
		user, pass, method, path, body string
		status                         int
	}{
		{"", "", http.MethodGet, "/pfed/api/v1/federations", "", 401},
		{"pfed-fed-user", "Pfed-pass-1", http.MethodGet, "/pfed/api/v1/federations", "", 403},
		{"pfed-fed-user", "Pfed-pass-1", http.MethodPost, "/pfed/api/v1/federations", `{}`, 403},
		{"pfed-fed-user", "Pfed-pass-1", http.MethodGet, "/pfed/api/v1/federations/" + alpha.ID, "", 403},
		{"pfed-fed-user", "Pfed-pass-1", http.MethodDelete, "/pfed/api/v1/federations/" + alpha.ID, "", 403},
	} {
		status, out := call(c.method, c.path, c.user, c.pass, c.body)
		var envelope map[string]any
		if status != c.status || json.Unmarshal([]byte(out), &envelope) != nil ||
			envelope["code"] != pfedCode(c.status) || envelope["message"] == "" {
			t.Errorf("%q %s %s: %d %s, want %d in pfed's envelope", c.user, c.method, c.path, status, out, c.status)
		}
	}
}
