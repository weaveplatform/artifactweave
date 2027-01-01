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

// TestAccAccessFederationTargetsOverStores serves the Access Federation
// target operations (#2007) over a runtime on SQLite and on PostgreSQL
// holding synthetic peers: register, list, get, update, full broadcast and
// delete; an unpaired URL, a taken name or peer, a fixed name or url and an
// unknown target in the access envelope; force_override never answered;
// and the administrator boundary. The peers cannot be reached, so a
// broadcast stays queued; test/peers sends one to a real target.
func TestAccAccessFederationTargetsOverStores(t *testing.T) {
	for _, backend := range []string{"sqlite", "postgres"} {
		t.Run(backend, func(t *testing.T) {
			testAccessFederationTargets(t, backend)
		})
	}
}

func testAccessFederationTargets(t *testing.T, backend string) {
	const (
		password = "access-federation-password"
		feds     = "/access/api/v1/system/federation"
		berlin   = "https://berlin.example/access"
	)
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
	for _, p := range []model.Peer{
		{
			InstanceID: "jfrt@00000000-0000-4000-8000-0000000000b1", BaseURL: "https://berlin.example",
			UseCases: []model.UseCase{model.UseAccessFederation},
		},
		// Paired, but not for access-federation.
		{
			InstanceID: "jfrt@00000000-0000-4000-8000-0000000000c1", BaseURL: "https://cardiff.example",
			UseCases: []model.UseCase{model.UsePlatformFederation},
		},
	} {
		p.ProtocolVersion, p.Status, p.LastSeen = instance.ProtocolVersion, model.PeerOnline, time.Now()
		p.PublicKey = make([]byte, 32)
		if err := rt.Store.Peers().Put(t.Context(), p); err != nil {
			t.Fatal(err)
		}
	}
	call := func(method, path, user, pass, contentType, body string) (int, string) {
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
			req.Header.Set("Content-Type", contentType)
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
		status, out := call(method, path, "admin", password, "application/json", body)
		if status != want {
			t.Fatalf("%s %s %s: %d %s, want %d", method, path, body, status, out, want)
		}
		return out
	}
	// refused requires the access envelope with message.
	refused := func(method, path, body string, want int, message string) {
		t.Helper()
		out := admin(method, path, body, want)
		var envelope struct {
			Errors []struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"errors"`
		}
		if json.Unmarshal([]byte(out), &envelope) != nil || len(envelope.Errors) != 1 || envelope.Errors[0].Message != message {
			t.Errorf("%s %s %s: %s, want the access envelope with %q", method, path, body, out, message)
		}
	}

	if got := admin(http.MethodGet, feds, "", 200); got != `{"targets":[]}` {
		t.Fatalf("no targets: %s", got)
	}
	refused(http.MethodPost, feds+"/validate_server", `{"url":"https://cardiff.example/access"}`, 400,
		"No peer paired with this instance for access-federation has the URL https://cardiff.example/access")
	refused(http.MethodPost, feds+"/validate_server", `{"url":"`+berlin+`"}`, 400,
		"The peer at "+berlin+" did not answer a signed status read")
	refused(http.MethodPost, feds+"/validate_server", `{}`, 400, "url is required")

	const stored = `{"active":true,"entities":["users","projects"],` +
		`"group_filters":{"exclude_patterns":[],"include_patterns":["dev*"]},"name":"berlin",` +
		`"permission_filters":{"exclude_patterns":[],"include_patterns":[]},"url":"` + berlin + `"}`
	if got := admin(http.MethodPost, feds, `{"name":"berlin","url":"`+berlin+`","force_override":true,`+
		`"entities":["users","projects"],"group_filters":{"include_patterns":["dev*"]}}`, 201); got != stored {
		t.Fatalf("registered: %s", got)
	}
	if got := admin(http.MethodGet, feds+"/berlin", "", 200); got != stored {
		t.Errorf("read back: %s", got)
	}
	if got := admin(http.MethodGet, feds, "", 200); got != `{"targets":[`+stored+`]}` {
		t.Errorf("listed: %s", got)
	}
	target, err := rt.Store.Platform().AccessTarget(t.Context(), "berlin")
	if err != nil || !target.ForceOverride || target.PeerInstanceID != "jfrt@00000000-0000-4000-8000-0000000000b1" {
		t.Errorf("stored target %+v, %v", target, err)
	}
	for _, c := range []struct {
		body    string
		status  int
		message string
	}{
		{`{"name":"berlin","url":"` + berlin + `"}`, 409, "A federation target named berlin, or for the same peer, already exists"},
		{`{"name":"b2","url":"https://berlin.example"}`, 409, "A federation target named b2, or for the same peer, already exists"},
		{
			`{"name":"c","url":"https://cardiff.example/access"}`, 400,
			"No peer paired with this instance for access-federation has the URL https://cardiff.example/access",
		},
		{`{"name":"c"}`, 400, "url is required"},
		{`{"url":"` + berlin + `"}`, 400, "name is required"},
		{
			`{"name":"c","url":"` + berlin + `","entities":["robots"]}`, 400,
			`entities: "robots" is not one of users, groups, permissions, tokens, projects, environments`,
		},
	} {
		refused(http.MethodPost, feds, c.body, c.status, c.message)
	}

	// The registration queued its broadcast, which waits for a reachable
	// peer.
	admin(http.MethodPut, feds+"/berlin/full_broadcast", "", 202)

	refused(http.MethodPatch, feds+"/berlin", `{"name":"munich"}`, 400, "The name of federation target berlin cannot be changed")
	refused(http.MethodPatch, feds+"/berlin", `{"url":"https://munich.example/access"}`, 400,
		"The url of federation target berlin cannot be changed")
	refused(http.MethodPatch, feds+"/absent", `{"active":false}`, 404, "Federation target absent not found")
	updated := admin(http.MethodPatch, feds+"/berlin", `{"name":"berlin","url":"`+berlin+`","active":false}`, 200)
	if want := strings.Replace(stored, `"active":true`, `"active":false`, 1); updated != want {
		t.Errorf("deactivated: %s", updated)
	}
	if status, out := call(http.MethodPatch, feds+"/berlin", "admin", password, "application/merge-patch+json",
		`{"entities":["groups"],"permission_filters":{"exclude_patterns":["secret*"]}}`); status != 200 ||
		!strings.Contains(out, `"entities":["groups"]`) || !strings.Contains(out, `"exclude_patterns":["secret*"]`) {
		t.Errorf("merge patch: %d %s", status, out)
	}
	if target, err := rt.Store.Platform().AccessTarget(t.Context(), "berlin"); err != nil || !target.ForceOverride {
		t.Errorf("force_override after updates: %+v, %v", target, err)
	}
	// An inactive target is not eligible.
	if status, out := call(http.MethodPut, feds+"/berlin/full_broadcast", "admin", password, "", ""); status != 304 || out != "" {
		t.Errorf("inactive broadcast: %d %q", status, out)
	}

	if status, out := call(http.MethodPost, "/access/api/v2/users", "admin", password, "application/json",
		`{"username":"afed-user","email":"afed@example.com","password":"Afed-pass-1"}`); status != http.StatusCreated {
		t.Fatalf("create user: %d %s", status, out)
	}
	for _, c := range []struct {
		user, pass, method, path, body string
		status                         int
	}{
		{"", "", http.MethodGet, feds, "", 401},
		{"afed-user", "Afed-pass-1", http.MethodGet, feds, "", 403},
		{"afed-user", "Afed-pass-1", http.MethodPost, feds, `{}`, 403},
		{"afed-user", "Afed-pass-1", http.MethodPost, feds + "/validate_server", `{}`, 403},
		{"afed-user", "Afed-pass-1", http.MethodGet, feds + "/berlin", "", 403},
		{"afed-user", "Afed-pass-1", http.MethodPatch, feds + "/berlin", `{}`, 403},
		{"afed-user", "Afed-pass-1", http.MethodPut, feds + "/berlin/full_broadcast", "", 403},
		{"", "", http.MethodDelete, feds + "/berlin", "", 401},
	} {
		status, out := call(c.method, c.path, c.user, c.pass, "application/json", c.body)
		if status != c.status || !strings.Contains(out, `"errors"`) {
			t.Errorf("%q %s %s: %d %s, want %d in the access envelope", c.user, c.method, c.path, status, out, c.status)
		}
	}

	admin(http.MethodDelete, feds+"/berlin", "", 204)
	refused(http.MethodDelete, feds+"/berlin", "", 404, "Federation target berlin not found")
	refused(http.MethodGet, feds+"/berlin", "", 404, "Federation target berlin not found")
	refused(http.MethodPut, feds+"/berlin/full_broadcast", "", 404, "Federation target berlin not found")
	if got := admin(http.MethodGet, feds, "", 200); got != `{"targets":[]}` {
		t.Errorf("after the delete: %s", got)
	}
}
