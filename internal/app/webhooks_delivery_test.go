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

	"github.com/weaveplatform/artifactweave/internal/notifications/core/delivery/deliverytest"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
)

// TestAccWebhookDeliveryOverStores qualifies webhook delivery (OBS-04
// #1769) through the real server, event bus and work queue over SQLite and
// PostgreSQL, with a chi receiver: real deploy, property, move, delete and
// build mutations reach their subscriptions in order, every body has the
// documented shape of its fixture, signed and unsigned secrets verify, a
// custom handler renders its URL, header and YAML payload, a 500 is
// retried, a 404 is given up and recorded once, a redirect is not
// followed, the test endpoint answers by the receiver's status, and the
// troubleshooting stream returns only the failures.
func TestAccWebhookDeliveryOverStores(t *testing.T) {
	for _, backend := range []string{"sqlite", "postgres"} {
		t.Run(backend, func(t *testing.T) { testWebhookDeliveryOverStores(t, backend) })
	}
}

type received struct {
	path   string
	method string
	header http.Header
	body   string
}

type webhookReceiver struct {
	mu    sync.Mutex
	got   []received
	flaky int
}

func (r *webhookReceiver) of(prefix string) []received {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []received
	for _, g := range r.got {
		if strings.HasPrefix(g.path, prefix) {
			out = append(out, g)
		}
	}
	return out
}

func (r *webhookReceiver) router() http.Handler {
	mux := chi.NewRouter()
	mux.HandleFunc("/*", func(w http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(req.Body)
		r.mu.Lock()
		r.got = append(r.got, received{path: req.URL.RequestURI(), method: req.Method, header: req.Header.Clone(), body: string(body)})
		status := http.StatusOK
		switch {
		case strings.HasPrefix(req.URL.Path, "/flaky"):
			r.flaky++
			if r.flaky == 1 {
				status = http.StatusInternalServerError
			}
		case strings.HasPrefix(req.URL.Path, "/dead"):
			status = http.StatusNotFound
		case strings.HasPrefix(req.URL.Path, "/moved"):
			w.Header().Set("Location", "/art")
			status = http.StatusFound
		}
		r.mu.Unlock()
		w.WriteHeader(status)
	})
	return mux
}

func testWebhookDeliveryOverStores(t *testing.T, backend string) {
	const password = "webhook-delivery-admin"
	recv := &webhookReceiver{}
	srv := httptest.NewServer(recv.router())
	t.Cleanup(srv.Close)

	cfg := testConfig(t)
	cfg.Listen = "127.0.0.1:0"
	cfg.Bootstrap.AdminPassword = password
	cfg.Webhooks.AllowPrivateTargets = true
	cfg.Webhooks.TroubleshootingEnabled = true
	cfg.Webhooks.RetryWait = 100 * time.Millisecond
	cfg.Webhooks.RetryCount = 3
	if backend == "postgres" {
		cfg.Database.Driver = backend
		cfg.Database.DSN = sqltest.ScratchDSN(t, sqltest.PostgresDSN(t))
	}
	ctx, cancel := context.WithCancel(context.Background())
	ready := make(chan string, 1)
	done := make(chan error, 1)
	go func() { done <- run(ctx, cfg, slog.New(slog.DiscardHandler), ready) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	addr := "http://" + <-ready
	send := func(method, path, body, contentType string) (int, string) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), method, addr+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.SetBasicAuth("admin", password)
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, strings.TrimSpace(string(b))
	}
	must := func(want int, method, path, body string) string {
		t.Helper()
		ct := ""
		if strings.HasPrefix(body, "{") {
			ct = "application/json"
		}
		code, out := send(method, path, body, ct)
		if code != want {
			t.Fatalf("%s %s: %d %s, want %d", method, path, code, out, want)
		}
		return out
	}
	must(http.StatusOK, http.MethodPut, "/artifactory/api/repositories/wh-local", `{"rclass":"local","packageType":"generic"}`)
	must(http.StatusOK, http.MethodPut, "/artifactory/api/repositories/wh-release", `{"rclass":"local","packageType":"generic"}`)
	hook := func(key, domain, types, criteria, handler string) {
		t.Helper()
		must(http.StatusCreated, http.MethodPost, "/event/api/v1/subscriptions", `{"key":"`+key+`","enabled":true,`+
			`"event_filter":{"domain":"`+domain+`","event_types":[`+types+`],"criteria":`+criteria+`},"handlers":[`+handler+`]}`)
	}
	predefined := func(path, secret string, signed bool) string {
		b, _ := json.Marshal(map[string]any{
			"handler_type": "webhook", "url": srv.URL + path, "secret": secret, "use_secret_for_signing": signed,
		})
		return string(b)
	}
	hook("art", "artifact", `"deployed","moved","deleted"`, `{"repoKeys":["wh-local","wh-release"]}`, predefined("/art", "signing-secret", true))
	hook("prop", "artifact_property", `"added","deleted"`, `{"repoKeys":["wh-local"]}`, predefined("/prop", "plain-secret", false))
	hook("build", "build", `"uploaded"`, `{"anyBuild":true}`, predefined("/build", "", false))
	hook("flaky", "artifact", `"deployed"`, `{"repoKeys":["wh-local"]}`, predefined("/flaky", "", false))
	hook("dead", "artifact", `"deployed"`, `{"repoKeys":["wh-local"]}`, predefined("/dead", "", false))
	hook("moved", "artifact", `"deployed"`, `{"repoKeys":["wh-local"]}`, predefined("/moved", "", false))
	custom, _ := json.Marshal(map[string]any{
		"handler_type": "custom-webhook", "url": srv.URL + "/custom/{{.data.repo_key}}", "method": "PUT",
		"payload": "{{ yaml .data }}", "secrets": []map[string]string{{"name": "token", "value": "custom-token"}},
		"http_headers": []map[string]string{{"name": "Authorization", "value": "Bearer {{.secrets.token}}"}},
	})
	hook("custom", "artifact", `"deployed"`, `{"repoKeys":["wh-local"]}`, string(custom))

	must(http.StatusCreated, http.MethodPut, "/artifactory/wh-local/org/a.txt", "hello")
	must(http.StatusNoContent, http.MethodPut, "/artifactory/api/storage/wh-local/org/a.txt?properties=qa=passed", "")
	must(http.StatusOK, http.MethodPost, "/artifactory/api/move/wh-local/org/a.txt?to=/wh-release/org/a.txt", "")
	must(http.StatusNoContent, http.MethodDelete, "/artifactory/wh-release/org/a.txt", "")
	must(http.StatusNoContent, http.MethodPut, "/artifactory/api/build", buildDoc("wh-app", "7", testStarted))

	wait := func(prefix string, n int) []received {
		t.Helper()
		deadline := time.Now().Add(30 * time.Second)
		for time.Now().Before(deadline) {
			if got := recv.of(prefix); len(got) >= n {
				return got
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatalf("%s: %d requests, want %d", prefix, len(recv.of(prefix)), n)
		return nil
	}
	check := func(r received, domain, eventType string) map[string]any {
		t.Helper()
		fx, err := deliverytest.For(domain, eventType)
		if err != nil {
			t.Fatal(err)
		}
		if err := deliverytest.Shape(fx.Payload, []byte(r.body)); err != nil {
			t.Fatalf("%s %s: %v\n%s", domain, eventType, err, r.body)
		}
		var v map[string]any
		_ = json.Unmarshal([]byte(r.body), &v)
		if v["domain"] != domain || v["event_type"] != eventType || v["jpd_origin"] != cfg.BaseURL ||
			!strings.HasPrefix(v["source"].(string), "jfrog/jfrt@") {
			t.Fatalf("envelope %v", v)
		}
		if uc := v["userContext"].(map[string]any); uc["id"] != "admin" || uc["isToken"] != false || uc["realm"] != "internal" {
			t.Fatalf("userContext %v", uc)
		}
		return v
	}
	art := wait("/art", 3)
	for i, et := range []string{"deployed", "moved", "deleted"} {
		check(art[i], "artifact", et)
		if err := deliverytest.Verify("signing-secret", []byte(art[i].body), art[i].header.Get("X-JFrog-Event-Auth"), true); err != nil {
			t.Error(err)
		}
	}
	if !strings.Contains(art[1].body, `"source_repo_path":"wh-local","target_repo_path":"wh-release"`) {
		t.Errorf("move %s", art[1].body)
	}
	prop := wait("/prop", 1)
	if v := check(prop[0], "artifact_property", "added"); v["data"].(map[string]any)["property_values"].([]any)[0] != "passed" {
		t.Errorf("property %v", v)
	}
	if prop[0].header.Get("X-JFrog-Event-Auth") != "plain-secret" {
		t.Errorf("unsigned header %q", prop[0].header.Get("X-JFrog-Event-Auth"))
	}
	build := wait("/build", 1)
	check(build[0], "build", "uploaded")
	if _, ok := build[0].header["X-Jfrog-Event-Auth"]; ok {
		t.Error("a handler without a secret sent the auth header")
	}
	cust := wait("/custom", 1)[0]
	if cust.method != http.MethodPut || cust.path != "/custom/wh-local" || cust.header.Get("Authorization") != "Bearer custom-token" ||
		!strings.Contains(cust.body, "repo_key: wh-local\n") {
		t.Errorf("custom request %+v", cust)
	}
	if flaky := wait("/flaky", 2); flaky[0].body != flaky[1].body {
		t.Error("the retry sent another body")
	}
	wait("/dead", 1)
	wait("/moved", 1)

	// The 404 and the 302 are final failures, recorded once each; the
	// retried 500 that then succeeded is not.
	var records []map[string]any
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		out := must(http.StatusOK, http.MethodGet, "/event/api/v1/troubleshooting?start=0&count=50", "")
		records = records[:0]
		for line := range strings.SplitSeq(out, "\n") {
			var v map[string]any
			if json.Unmarshal([]byte(line), &v) == nil {
				records = append(records, v)
			}
		}
		if len(records) >= 2 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	statuses := map[string]float64{}
	for _, r := range records {
		statuses[r["event"].(map[string]any)["subscription_key"].(string)] = r["response"].(map[string]any)["status"].(float64)
	}
	if len(records) != 2 || statuses["dead"] != 404 || statuses["moved"] != 302 {
		t.Fatalf("records %v", records)
	}
	if got := recv.of("/art"); len(got) != 3 {
		t.Errorf("the redirect was followed: %d requests to /art", len(got))
	}

	testBody := func(path string) string {
		return `{"key":"probe","enabled":true,"event_filter":{"domain":"artifact","event_types":["deployed"],"criteria":{}},` +
			`"handlers":[` + predefined(path, "", false) + `]}`
	}
	must(http.StatusOK, http.MethodPost, "/event/api/v1/subscriptions/test", testBody("/probe"))
	if out := must(http.StatusBadRequest, http.MethodPost, "/event/api/v1/subscriptions/test", testBody("/dead")); !strings.Contains(out, "answered 404") {
		t.Errorf("failed test %s", out)
	}

	must(http.StatusNoContent, http.MethodDelete, "/event/api/v1/subscriptions/dead", "")
	out := must(http.StatusOK, http.MethodGet, "/event/api/v1/troubleshooting?start=0&count=50&subscription=dead", "")
	if out != "" {
		t.Errorf("a deleted subscription's records %s", out)
	}
}
