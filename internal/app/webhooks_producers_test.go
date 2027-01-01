package app

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/notifications/core/delivery/deliverytest"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
	"github.com/weaveplatform/artifactweave/test/server/support"
)

// The image a producer test pushes: an OCI manifest of one config and one
// layer, each uploaded first.
const (
	producerImageConfig = `{"architecture":"amd64","os":"linux"}`
	producerImageLayer  = "producer layer"
	ociManifestType     = "application/vnd.oci.image.manifest.v1+json"
)

func producerDigest(s string) string {
	sum := sha256.Sum256([]byte(s))
	return "sha256:" + hex.EncodeToString(sum[:])
}

func producerManifest() string {
	return `{"schemaVersion":2,"mediaType":"` + ociManifestType + `",` +
		`"config":{"mediaType":"application/vnd.oci.image.config.v1+json","digest":"` + producerDigest(producerImageConfig) +
		`","size":` + strconv.Itoa(len(producerImageConfig)) + `},` +
		`"layers":[{"mediaType":"application/vnd.oci.image.layer.v1.tar+gzip","digest":"` + producerDigest(producerImageLayer) +
		`","size":` + strconv.Itoa(len(producerImageLayer)) + `}]}`
}

// TestAccWebhookProducersOverServer qualifies the producers that
// TestAccWebhookDeliveryOverStores does not drive (OBS-04 #1769) through
// the real server over SQLite and PostgreSQL: a Docker push through the
// registry API and its promotion, a build promotion, and a user locked by
// failed logins each reach a chi receiver with the shape of its
// documented fixture and the user who caused it. Release bundle and
// Distribution events, which need a paired edge, are qualified in
// test/peers (TestAccWebhookReleaseEvents).
func TestAccWebhookProducersOverServer(t *testing.T) {
	for _, backend := range []string{"sqlite", "postgres"} {
		t.Run(backend, func(t *testing.T) { testWebhookProducersOverServer(t, backend) })
	}
}

func testWebhookProducersOverServer(t *testing.T, backend string) {
	recv := &scriptedReceiver{}
	srv := httptest.NewServer(recv.router())
	t.Cleanup(srv.Close)

	cfg := testConfig(t)
	cfg.Listen = "127.0.0.1:0"
	cfg.Bootstrap.AdminPassword = "webhook-producer-admin"
	cfg.Webhooks.AllowPrivateTargets = true
	cfg.Webhooks.RetryWait = 100 * time.Millisecond
	if backend == "postgres" {
		cfg.Database.Driver = backend
		cfg.Database.DSN = sqltest.ScratchDSN(t, sqltest.PostgresDSN(t))
	}
	s := startWebhookServer(t, cfg)
	send := func(method, path, body, contentType string, auth ...string) int {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), method, s.addr+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		user, password := "admin", s.password
		if len(auth) == 2 {
			user, password = auth[0], auth[1]
		}
		req.SetBasicAuth(user, password)
		support.SignInOver(http.DefaultClient, req)
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	hook := func(key, domain, types, criteria string) {
		t.Helper()
		s.must(http.StatusCreated, http.MethodPost, "/event/api/v1/subscriptions", `{"key":"`+key+`","enabled":true,`+
			`"event_filter":{"domain":"`+domain+`","event_types":[`+types+`],"criteria":`+criteria+`},`+
			`"handlers":[{"handler_type":"webhook","url":"`+srv.URL+`/`+key+`"}]}`)
	}
	for _, key := range []string{"wh-docker", "wh-docker-prod"} {
		s.must(http.StatusOK, http.MethodPut, "/artifactory/api/repositories/"+key, `{"rclass":"local","packageType":"docker"}`)
	}
	hook("docker", "docker", `"pushed","promoted"`, `{"repoKeys":["wh-docker"]}`)
	hook("build", "build", `"promoted"`, `{"anyBuild":true}`)
	hook("user", "user", `"locked"`, `{}`)

	// A Docker push through the registry API, then its promotion.
	for _, blob := range []string{producerImageConfig, producerImageLayer} {
		if got := send(http.MethodPost, "/v2/wh-docker/app/blobs/uploads/?digest="+producerDigest(blob), blob, "application/octet-stream"); got != http.StatusCreated {
			t.Fatalf("blob upload: %d", got)
		}
	}
	if got := send(http.MethodPut, "/v2/wh-docker/app/manifests/v1", producerManifest(), ociManifestType); got != http.StatusCreated {
		t.Fatalf("manifest push: %d", got)
	}
	s.must(http.StatusOK, http.MethodPost, "/artifactory/api/docker/wh-docker/v2/promote",
		`{"targetRepo":"wh-docker-prod","dockerRepository":"app","tag":"v1","targetTag":"v1-prod","copy":true}`)

	// A build published and promoted.
	s.must(http.StatusNoContent, http.MethodPut, "/artifactory/api/build", buildDoc("wh-app", "7", testStarted))
	s.must(http.StatusOK, http.MethodPost, "/artifactory/api/build/promote/wh-app/7", `{"status":"staged","artifacts":false,"dependencies":false}`)

	// A user locked by failed logins.
	s.must(http.StatusOK, http.MethodPut, "/artifactory/api/security/userLockPolicy", `{"enabled":"true","loginAttempts":"2"}`)
	s.must(http.StatusCreated, http.MethodPut, "/artifactory/api/security/users/lockme",
		`{"name":"lockme","email":"lockme@example.com","password":"Lockme-pass-123"}`)
	// As test/server/access/lock_events_test.go: two refused passwords lock
	// the user, so the right one is then refused with 403.
	for _, attempt := range []struct {
		password string
		status   int
	}{{"not-the-password", http.StatusUnauthorized}, {"not-the-password", http.StatusUnauthorized}, {"Lockme-pass-123", http.StatusForbidden}} {
		if got := send(http.MethodGet, "/artifactory/api/security/users", "", "", "lockme", attempt.password); got != attempt.status {
			t.Fatalf("login with %q: %d, want %d", attempt.password, got, attempt.status)
		}
	}

	byPath := func(path string, n int) []received {
		t.Helper()
		deadline := time.Now().Add(30 * time.Second)
		for time.Now().Before(deadline) {
			var out []received
			for _, r := range recv.requests() {
				if r.path == path {
					out = append(out, r)
				}
			}
			if len(out) >= n {
				return out
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatalf("%s: fewer than %d requests", path, n)
		return nil
	}
	check := func(r received, fixtureDomain, eventType, actor string) map[string]any {
		t.Helper()
		fx, err := deliverytest.For(fixtureDomain, eventType)
		if err != nil {
			t.Fatal(err)
		}
		if err := deliverytest.Shape(fx.Payload, []byte(r.body)); err != nil {
			t.Fatalf("%s %s: %v\n%s", fixtureDomain, eventType, err, r.body)
		}
		var v map[string]any
		if err := json.Unmarshal([]byte(r.body), &v); err != nil {
			t.Fatal(err)
		}
		if v["domain"] != fixtureDomain || v["event_type"] != eventType || v["jpd_origin"] != cfg.BaseURL {
			t.Fatalf("envelope %v", v)
		}
		if uc, _ := v["userContext"].(map[string]any); uc["id"] != actor {
			t.Fatalf("%s %s userContext %v, want %s", fixtureDomain, eventType, v["userContext"], actor)
		}
		data, _ := v["data"].(map[string]any)
		return data
	}

	docker := byPath("/docker", 2)
	pushed := check(docker[0], "docker", "pushed", "admin")
	if pushed["repo_key"] != "wh-docker" || pushed["image_name"] != "app" || pushed["tag"] != "v1" ||
		pushed["sha256"] != strings.TrimPrefix(producerDigest(producerManifest()), "sha256:") {
		t.Errorf("pushed %v", pushed)
	}
	promoted := check(docker[1], "docker", "promoted", "admin")
	if promoted["repo_key"] != "wh-docker" || promoted["target_repo"] != "wh-docker-prod" || promoted["target_tag"] != "v1-prod" {
		t.Errorf("promoted %v", promoted)
	}
	build := check(byPath("/build", 1)[0], "build", "promoted", "admin")
	if build["build_name"] != "wh-app" || build["build_number"] != "7" || build["build_repo"] != "artifactory-build-info" {
		t.Errorf("build %v", build)
	}
	users := byPath("/user", 1)
	locked := check(users[0], "user", "locked", "lockme")
	if locked["username"] != "lockme" || locked["status"] != "locked" || locked["email"] != "lockme@example.com" {
		t.Errorf("locked %v", locked)
	}
	time.Sleep(300 * time.Millisecond)
	if got := byPath("/user", 1); len(got) != 1 {
		t.Errorf("the lock was sent %d times; the failures after it lock nothing new", len(got))
	}
}
