package app

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/weaveplatform/artifactweave/internal/app/config"
	"github.com/weaveplatform/artifactweave/internal/notifications/core/delivery/deliverytest"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
	"github.com/weaveplatform/artifactweave/test/server/support"
)

// webhookEventsConfig is a server whose receivers are on loopback, over
// backend's own store.
func webhookEventsConfig(t *testing.T, backend string) config.Config {
	t.Helper()
	cfg := testConfig(t)
	cfg.Listen = "127.0.0.1:0"
	cfg.Bootstrap.AdminPassword = "webhook-events-admin"
	cfg.Webhooks.AllowPrivateTargets = true
	cfg.Webhooks.TroubleshootingEnabled = true
	cfg.Webhooks.RetryWait = 100 * time.Millisecond
	if backend == "postgres" {
		cfg.Database.Driver = backend
		cfg.Database.DSN = sqltest.ScratchDSN(t, sqltest.PostgresDSN(t))
	}
	return cfg
}

// requestsTo returns the requests recv got on path, once it holds at
// least n of them.
func requestsTo(t *testing.T, recv *scriptedReceiver, path string, n int) []received {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		var out []received
		for _, r := range recv.requests() {
			if r.path == path {
				out = append(out, r)
			}
		}
		if len(out) >= n {
			return out
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: %d requests, want %d", path, len(out), n)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestAccWebhookRemainingEventsOverServer drives the single-instance
// events the other webhook scenarios leave out (OBS-04 #1769, qualified by
// #1771) through the real server over SQLite and PostgreSQL: a copy, a
// remote's cache fill, a property's removal, a Docker tag's deletion and a
// build's deletion each reach a receiver with their documented shape.
func TestAccWebhookRemainingEventsOverServer(t *testing.T) {
	for _, backend := range []string{"sqlite", "postgres"} {
		t.Run(backend, func(t *testing.T) { testWebhookRemainingEvents(t, backend) })
	}
}

func testWebhookRemainingEvents(t *testing.T, backend string) {
	recv := &scriptedReceiver{}
	srv := httptest.NewServer(recv.router())
	t.Cleanup(srv.Close)
	cfg := webhookEventsConfig(t, backend)
	s := startWebhookServer(t, cfg)

	for key, body := range map[string]string{
		"ev-local":  `{"rclass":"local","packageType":"generic"}`,
		"ev-target": `{"rclass":"local","packageType":"generic"}`,
		"ev-docker": `{"rclass":"local","packageType":"docker"}`,
		"ev-remote": `{"rclass":"remote","packageType":"generic","url":"` + metricsUpstream(t).URL + `"}`,
	} {
		s.must(http.StatusOK, http.MethodPut, "/artifactory/api/repositories/"+key, body)
	}
	hook := func(key, domain, types, criteria string) {
		t.Helper()
		s.must(http.StatusCreated, http.MethodPost, "/event/api/v1/subscriptions", `{"key":"`+key+`","enabled":true,`+
			`"event_filter":{"domain":"`+domain+`","event_types":[`+types+`],"criteria":`+criteria+`},`+
			`"handlers":[{"handler_type":"webhook","url":"`+srv.URL+`/`+key+`"}]}`)
	}
	hook("copied", "artifact", `"copied"`, `{"repoKeys":["ev-local"]}`)
	hook("cached", "artifact", `"cached"`, `{"anyRemote":true}`)
	hook("property", "artifact_property", `"deleted"`, `{"repoKeys":["ev-local"]}`)
	hook("docker", "docker", `"deleted"`, `{"repoKeys":["ev-docker"]}`)
	hook("build", "build", `"deleted"`, `{"anyBuild":true}`)

	s.must(http.StatusCreated, http.MethodPut, "/artifactory/ev-local/org/a.txt", "hello")
	s.must(http.StatusNoContent, http.MethodPut, "/artifactory/api/storage/ev-local/org/a.txt?properties=qa=passed", "")
	s.must(http.StatusNoContent, http.MethodDelete, "/artifactory/api/storage/ev-local/org/a.txt?properties=qa", "")
	s.must(http.StatusOK, http.MethodPost, "/artifactory/api/copy/ev-local/org/a.txt?to=/ev-target/org/b.txt", "")
	// The second read is served from the cache, so it fills nothing.
	for range 2 {
		if got := s.must(http.StatusOK, http.MethodGet, "/artifactory/ev-remote/fixture.bin", ""); got != "cached bytes" {
			t.Fatalf("remote read %q", got)
		}
	}
	for _, blob := range []string{producerImageConfig, producerImageLayer} {
		if got := sendAs(t, s, "admin", s.password, http.MethodPost, "/v2/ev-docker/app/blobs/uploads/?digest="+producerDigest(blob), blob,
			"Content-Type", "application/octet-stream"); got.status != http.StatusCreated {
			t.Fatalf("blob upload: %d %s", got.status, got.body)
		}
	}
	if got := sendAs(t, s, "admin", s.password, http.MethodPut, "/v2/ev-docker/app/manifests/v1", producerManifest(),
		"Content-Type", ociManifestType); got.status != http.StatusCreated {
		t.Fatalf("manifest push: %d %s", got.status, got.body)
	}
	s.must(http.StatusAccepted, http.MethodDelete, "/v2/ev-docker/app/manifests/v1", "")
	s.must(http.StatusNoContent, http.MethodPut, "/artifactory/api/build", buildDoc("ev-app", "7", testStarted))
	s.must(http.StatusOK, http.MethodDelete, "/artifactory/api/build/ev-app?buildNumbers=7", "")

	for _, tc := range []struct {
		path, domain, eventType string
		want                    map[string]any
	}{
		{"/copied", "artifact", "copied", map[string]any{
			"repo_key": "ev-local", "path": "org/a.txt", "name": "a.txt",
			"source_repo_path": "ev-local", "target_repo_path": "ev-target",
		}},
		{"/cached", "artifact", "cached", map[string]any{
			"repo_key": "ev-remote", "path": "fixture.bin", "name": "fixture.bin", "size": float64(len("cached bytes")),
		}},
		{"/property", "artifact_property", "deleted", map[string]any{
			"repo_key": "ev-local", "path": "org/a.txt", "property_key": "qa",
		}},
		{"/docker", "docker", "deleted", map[string]any{
			"repo_key": "ev-docker", "image_name": "app", "tag": "v1",
			"sha256": strings.TrimPrefix(producerDigest(producerManifest()), "sha256:"),
		}},
		{"/build", "build", "deleted", map[string]any{
			"build_name": "ev-app", "build_number": "7", "build_repo": "artifactory-build-info",
		}},
	} {
		got := requestsTo(t, recv, tc.path, 1)
		fx, err := deliverytest.For(tc.domain, tc.eventType)
		if err != nil {
			t.Fatal(err)
		}
		if err := deliverytest.Shape(fx.Payload, []byte(got[0].body)); err != nil {
			t.Fatalf("%s %s: %v\n%s", tc.domain, tc.eventType, err, got[0].body)
		}
		var v struct {
			Domain      string         `json:"domain"`
			EventType   string         `json:"event_type"`
			Data        map[string]any `json:"data"`
			UserContext struct {
				ID string `json:"id"`
			} `json:"userContext"` //nolint:tagliatelle // the documented field name
		}
		if err := json.Unmarshal([]byte(got[0].body), &v); err != nil {
			t.Fatal(err)
		}
		if v.Domain != tc.domain || v.EventType != tc.eventType || v.UserContext.ID != "admin" {
			t.Errorf("%s: envelope %+v", tc.path, v)
		}
		for key, want := range tc.want {
			if v.Data[key] != want {
				t.Errorf("%s: %s is %v, want %v", tc.path, key, v.Data[key], want)
			}
		}
	}
	time.Sleep(300 * time.Millisecond)
	for _, path := range []string{"/copied", "/cached", "/property", "/docker", "/build"} {
		if got := requestsTo(t, recv, path, 1); len(got) != 1 {
			t.Errorf("%s got %d requests, want one event once", path, len(got))
		}
	}
}

type webhookAnswer struct {
	status int
	body   string
}

// sendAs sends one request as user with the given header pairs.
func sendAs(t *testing.T, s *webhookServer, user, password, method, path, body string, headers ...string) webhookAnswer {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, s.addr+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.SetBasicAuth(user, password)
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	support.SignInOver(http.DefaultClient, req)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	out, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return webhookAnswer{status: resp.StatusCode, body: string(out)}
}

// TestAccWebhookIsolationOverServer qualifies what a receiver must not get
// (OBS-04 #1769, OBS-06 #1771) through the real server over SQLite and
// PostgreSQL. A refused write sends nothing. A project's subscription gets
// its own project's events alone. A receiver that does not answer holds
// back no other subscription. A secret replaced between two tries is the
// one the second try sends, and neither value is in a troubleshooting
// record. A project administrator reads their project's records alone, and
// a test they may not send contacts no receiver.
func TestAccWebhookIsolationOverServer(t *testing.T) {
	for _, backend := range []string{"sqlite", "postgres"} {
		t.Run(backend, func(t *testing.T) { testWebhookIsolation(t, backend) })
	}
}

func testWebhookIsolation(t *testing.T, backend string) {
	const (
		oldSecret, newSecret = "rotated-away-secret", "current-secret"
		owner, ownerPassword = "alpha-owner", "Alpha-owner-123"
		userURL              = "/artifactory/api/security/users/"
	)
	recv := &scriptedReceiver{}
	release := make(chan struct{})
	mux := chi.NewRouter()
	// Keeps its request open until the test has seen the other
	// subscriptions served.
	mux.Post("/stuck", func(w http.ResponseWriter, req *http.Request) {
		select {
		case <-release:
		case <-req.Context().Done():
		}
		w.WriteHeader(http.StatusOK)
	})
	rotated := &scriptedReceiver{script: []int{http.StatusInternalServerError}}
	mux.Mount("/rotated", rotated.router())
	mux.Mount("/", recv.router())
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	cfg := webhookEventsConfig(t, backend)
	// Long enough to replace the secret before the second try.
	cfg.Webhooks.RetryWait = 5 * time.Second
	s := startWebhookServer(t, cfg)

	for _, project := range []string{"alpha", "beta"} {
		s.must(http.StatusCreated, http.MethodPost, "/access/api/v1/projects", `{"project_key":"`+project+`","display_name":"`+project+`"}`)
		s.must(http.StatusOK, http.MethodPut, "/artifactory/api/repositories/"+project+"-files",
			`{"rclass":"local","packageType":"generic","projectKey":"`+project+`"}`)
	}
	s.must(http.StatusCreated, http.MethodPut, userURL+owner,
		`{"name":"`+owner+`","email":"alpha-owner@example.com","password":"`+ownerPassword+`"}`)
	s.must(http.StatusOK, http.MethodPut, "/access/api/v1/projects/alpha/users/"+owner, `{"roles":["Project Admin"]}`)

	hook := func(key, project, handler string) {
		t.Helper()
		if project != "" {
			project = `"project_key":"` + project + `",`
		}
		s.must(http.StatusCreated, http.MethodPost, "/event/api/v1/subscriptions", `{"key":"`+key+`",`+project+`"enabled":true,"debug":true,`+
			`"event_filter":{"domain":"artifact","event_types":["deployed"],"criteria":{"anyLocal":true}},"handlers":[`+handler+`]}`)
	}
	predefined := func(path string) string { return `{"handler_type":"webhook","url":"` + srv.URL + path + `"}` }
	hook("stuck", "", predefined("/stuck"))
	hook("everything", "", predefined("/everything"))
	hook("alpha-only", "alpha", predefined("/alpha-only"))
	hook("beta-only", "beta", predefined("/beta-only"))
	hook("rotated", "beta", `{"handler_type":"custom-webhook","url":"`+srv.URL+`/rotated","secrets":[{"name":"token","value":"`+oldSecret+`"}],`+
		`"http_headers":[{"name":"X-Token","value":"{{.secrets.token}}"}]}`)

	// Refused writes come first: an event of theirs would be delivered
	// before the accepted ones, in commit order.
	if got := sendAs(t, s, owner, ownerPassword, http.MethodPut, "/artifactory/beta-files/denied.txt", "denied"); got.status != http.StatusForbidden {
		t.Fatalf("a deploy without permission: %d %s", got.status, got.body)
	}
	if got := sendAs(t, s, "admin", s.password, http.MethodPut, "/artifactory/beta-files/corrupt.txt", "corrupt",
		"X-Checksum-Sha256", strings.Repeat("0", 64)); got.status != http.StatusConflict {
		t.Fatalf("a deploy whose checksum differs: %d %s", got.status, got.body)
	}
	s.must(http.StatusCreated, http.MethodPut, "/artifactory/alpha-files/a.txt", "alpha")
	s.must(http.StatusCreated, http.MethodPut, "/artifactory/beta-files/b.txt", "beta")

	rotated.wait(t, 1, 30*time.Second)
	if got := sendAs(t, s, "admin", s.password, http.MethodPut, "/event/api/v1/subscriptions/rotated/secrets/token", newSecret,
		"Content-Type", "text/plain"); got.status != http.StatusNoContent {
		t.Fatalf("replace the secret: %d %s", got.status, got.body)
	}

	// The stuck receiver still holds its request open here.
	names := func(path string, n int) string {
		t.Helper()
		var out []string
		for _, r := range requestsTo(t, recv, path, n) {
			var v struct {
				Data struct {
					Name string `json:"name"`
				} `json:"data"`
			}
			if err := json.Unmarshal([]byte(r.body), &v); err != nil {
				t.Fatal(err)
			}
			out = append(out, v.Data.Name)
		}
		return strings.Join(out, ",")
	}
	for path, want := range map[string]string{"/everything": "a.txt,b.txt", "/alpha-only": "a.txt", "/beta-only": "b.txt"} {
		if got := names(path, strings.Count(want, ",")+1); got != want {
			t.Errorf("%s got %q, want %q", path, got, want)
		}
	}
	close(release)

	tries := rotated.wait(t, 2, 60*time.Second)
	if tries[0].header.Get("X-Token") != oldSecret || tries[1].header.Get("X-Token") != newSecret {
		t.Errorf("the tries sent the secrets %q and %q", tries[0].header.Get("X-Token"), tries[1].header.Get("X-Token"))
	}

	const troubleshooting = "/event/api/v1/troubleshooting?start=0&count=50"
	var records string
	deadline := time.Now().Add(30 * time.Second)
	for !strings.Contains(records, `"subscription_key":"rotated"`) {
		if time.Now().After(deadline) {
			t.Fatalf("no record of the rotated subscription: %s", records)
		}
		time.Sleep(50 * time.Millisecond)
		records = s.must(http.StatusOK, http.MethodGet, troubleshooting, "")
	}
	if strings.Contains(records, oldSecret) || strings.Contains(records, newSecret) {
		t.Errorf("a record holds a secret: %s", records)
	}
	if strings.Contains(records, "denied.txt") || strings.Contains(records, "corrupt.txt") {
		t.Errorf("a refused write has a record: %s", records)
	}
	for _, key := range []string{"everything", "alpha-only", "beta-only"} {
		if !strings.Contains(records, `"subscription_key":"`+key+`"`) {
			t.Errorf("an administrator does not read %s's record: %s", key, records)
		}
	}
	own := sendAs(t, s, owner, ownerPassword, http.MethodGet, troubleshooting, "")
	if own.status != http.StatusOK || !strings.Contains(own.body, `"subscription_key":"alpha-only"`) ||
		strings.Count(own.body, `"subscription_key":`) != 1 {
		t.Errorf("a project administrator's records: %d %s", own.status, own.body)
	}

	probe := func(project string) string {
		return `{"key":"probe","project_key":"` + project + `","enabled":true,"event_filter":{"domain":"artifact","event_types":["deployed"],` +
			`"criteria":{"anyLocal":true}},"handlers":[` + predefined("/probe-"+project) + `]}`
	}
	const test = "/event/api/v1/subscriptions/test"
	if got := sendAs(t, s, owner, ownerPassword, http.MethodPost, test, probe("beta"), "Content-Type", "application/json"); got.status != http.StatusForbidden {
		t.Errorf("another project's test: %d %s", got.status, got.body)
	}
	if got := sendAs(t, s, owner, ownerPassword, http.MethodPost, test, probe("alpha"), "Content-Type", "application/json"); got.status != http.StatusOK {
		t.Errorf("their own project's test: %d %s", got.status, got.body)
	}
	requestsTo(t, recv, "/probe-alpha", 1)
	for _, r := range recv.requests() {
		if r.path == "/probe-beta" {
			t.Error("a refused test contacted its receiver")
		}
	}
}
