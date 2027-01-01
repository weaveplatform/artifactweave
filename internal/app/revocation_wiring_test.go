package app

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	nativeloginhttp "github.com/weaveplatform/artifactweave/internal/access/adapters/http/login"
	"github.com/weaveplatform/artifactweave/internal/access/adapters/oidcidp"
	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/idtoken/idtokentest"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/maven"
	"github.com/weaveplatform/artifactweave/internal/configuration/core/quota"
	peeradapter "github.com/weaveplatform/artifactweave/internal/federation/adapters/peer"
	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/internal/federation/core/pairing"
	"github.com/weaveplatform/artifactweave/internal/federation/core/port"
	"github.com/weaveplatform/artifactweave/internal/platform/configdoc"
	"github.com/weaveplatform/artifactweave/internal/platform/revocation/revocationtest"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
	"github.com/weaveplatform/artifactweave/internal/workers/core/runctx"
	"github.com/weaveplatform/artifactweave/test/server/support"
)

func TestAccRevocationConfigured(t *testing.T) {
	if os.Getenv(crlFixtureEnv) != "1" {
		runPrivateCRLFixture(t)
		return
	}
	ip := privateFixtureIP(t)
	f := revocationtest.New(t, ip)
	ca := filepath.Join(t.TempDir(), "test-ca.pem")
	storekit.Must(t, os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: f.Root.Cert.Raw}), 0o600))
	t.Setenv("SSL_CERT_FILE", ca)
	t.Setenv("SSL_CERT_DIR", t.TempDir())
	routes := chi.NewRouter()
	server := httptest.NewUnstartedServer(routes)
	storekit.Must(t, server.Listener.Close())
	server.Listener = storekit.Get[net.Listener](t)(net.Listen("tcp", net.JoinHostPort(ip.String(), "0")))
	server.TLS = &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{f.TLS}}
	server.StartTLS()
	t.Cleanup(server.Close)
	addr := server.Listener.Addr().String()
	cfg := testConfig(t)
	cfg.Listen = "127.0.0.1:0"
	cfg.MasterKey = keyOne
	cfg.Bootstrap.AdminPassword = "fixture-only"
	cfg.Work.MaxAttempts = 1
	cfg.Workers.HTTPAllowList = []string{server.URL}
	cfg.Remote.AllowedPrivateOrigins = []string{server.URL}
	cfg.Webhooks.AllowPrivateTargets = true
	cfg.OutboundTLS.CRLFiles = []string{f.CRLFile}
	cfg.OutboundTLS.CRLIssuerFiles = []string{f.IssuerFile}
	cfg.NativeLogin.Enabled, cfg.NativeLogin.Origin = true, "https://login.example"
	var logs syncBuffer
	log := slog.New(slog.NewJSONHandler(&logs, nil))
	rt := storekit.Get[*Runtime](t)(OpenRuntime(t.Context(), cfg, log, RuntimeOptions{crlReloadInterval: 10 * time.Millisecond}))
	// Exercise the router fallback through the configuration serve actually
	// built. Clearing LDAP selects its documented default constructor.
	ready := make(chan string, 1)
	ctx, cancel := context.WithCancel(t.Context())
	before := newHandler
	var fallback *httptest.Server
	newHandler = func(c RouterConfig) http.Handler {
		h := before(c)
		c.LDAP = nil
		fallback = httptest.NewServer(NewRouter(c))
		t.Cleanup(fallback.Close)
		return h
	}
	done := make(chan struct{})
	var serveErr error
	go func() { defer close(done); serveErr = runRuntime(ctx, cfg, rt, ready) }()
	t.Cleanup(func() { cancel(); <-done; newHandler = before; storekit.Must(t, serveErr) })
	var api string
	select {
	case addr := <-ready:
		api = "http://" + addr
	case <-done:
		t.Fatalf("runtime stopped before listening: %v", serveErr)
	case <-time.After(15 * time.Second):
		t.Fatal("runtime did not start")
	}
	if rt.LDAP == nil {
		t.Fatal("runtime LDAP client missing")
	}
	ldapBody := fmt.Sprintf(`{"key":"corp","ldap_url":%q,"user_dn_pattern":"uid={0}"}`, "ldaps://"+addr+"/dc=fixture")
	ldapTest := func(t *testing.T, endpoint string) error {
		t.Helper()
		code, body := callAt(t, http.DefaultClient, endpoint, http.MethodPost, "/access/api/v1/ldap/settings/test", "admin", cfg.Bootstrap.AdminPassword, ldapBody)
		switch code {
		case http.StatusNoContent:
			return nil
		case http.StatusBadRequest:
			return errors.New(body)
		default:
			t.Fatalf("LDAP test returned %d: %s", code, body)
			return nil
		}
	}
	counter := func(t *testing.T, family string) (int, string) {
		t.Helper()
		var buf bytes.Buffer
		storekit.Must(t, rt.Telemetry.WriteText(t.Context(), &buf, nil))
		prefix := `artifactweave_outbound_tls_refusals_total{family="` + family + `",reason="revoked"} `
		n := 0
		for line := range strings.SplitSeq(buf.String(), "\n") {
			if s, ok := strings.CutPrefix(line, prefix); ok {
				n = storekit.Get[int](t)(strconv.Atoi(s))
			}
		}
		return n, buf.String()
	}
	assert := func(t *testing.T, family string, act func() error) {
		t.Helper()
		n, _ := counter(t, family)
		start := len(logs.String())
		if err := act(); err == nil {
			t.Fatal("expected a refusal")
		}
		after, metrics := counter(t, family)
		output := logs.String()[start:]
		if after <= n || !strings.Contains(metrics, `artifactweave_outbound_tls_crl_next_update_timestamp_seconds{index="0"}`) {
			t.Fatalf("refusal counter %d -> %d; %s", n, after, metrics)
		}
		want := map[string]string{
			"level":    "WARN",
			"msg":      "outbound TLS connection refused",
			"family":   family,
			"reason":   "revoked",
			"position": "leaf",
			"serial":   f.Leaf.Cert.SerialNumber.String(),
			"issuer":   f.Leaf.Cert.Issuer.String(),
		}
		refusals := 0
		for line := range strings.SplitSeq(output, "\n") {
			if !strings.Contains(line, `"msg":"outbound TLS connection refused"`) {
				continue
			}
			var fields map[string]string
			storekit.Must(t, json.Unmarshal([]byte(line), &fields))
			delete(fields, "time")
			if fields["logger"] == "artifactweave" {
				delete(fields, "logger")
			}
			if !maps.Equal(fields, want) {
				t.Fatalf("unexpected refusal: %s", line)
			}
			refusals++
		}
		if refusals != after-n {
			t.Fatalf("%d warnings for %d refusals", refusals, after-n)
		}
		for _, location := range []string{addr, f.CRLFile, f.IssuerFile, "/crl-proof", "/dc=fixture", "/.well-known/", "/access/api/"} {
			if strings.Contains(metrics, location) {
				t.Fatalf("location in telemetry: %s", location)
			}
		}
	}
	t.Run("reload loop", func(t *testing.T) {
		storekit.Must(t, ldapTest(t, api))
		assert(t, "ldap", func() error {
			f.Lists(t, 2, nil, []*big.Int{f.Leaf.Cert.SerialNumber}, f.Now.Add(time.Hour))
			deadline := time.Now().Add(5 * time.Second)
			for time.Now().Before(deadline) {
				if err := ldapTest(t, api); err != nil {
					return err
				}
				time.Sleep(5 * time.Millisecond)
			}
			return nil
		})
	})
	t.Run("ldap", func(t *testing.T) { assert(t, "ldap", func() error { return ldapTest(t, api) }) })
	call := func(t *testing.T, path, body string, admin bool) (int, string) {
		t.Helper()
		req := storekit.Get[*http.Request](t)(http.NewRequestWithContext(t.Context(), http.MethodPost, api+path, strings.NewReader(body)))
		req.Header.Set("Content-Type", "application/json")
		if admin {
			req.SetBasicAuth("admin", cfg.Bootstrap.AdminPassword)
			support.SignInOver(http.DefaultClient, req)
		}
		res := storekit.Get[*http.Response](t)(http.DefaultClient.Do(req))
		defer res.Body.Close()
		return res.StatusCode, string(storekit.Get[[]byte](t)(io.ReadAll(res.Body)))
	}
	t.Run("ldap router default", func(t *testing.T) {
		assert(t, "ldap", func() error { return ldapTest(t, fallback.URL) })
	})
	t.Run("crowd", func(t *testing.T) {
		assert(t, "crowd", func() error {
			// Stored disabled, so the internal password switch is left
			// alone for the later rows; the client dials whatever the
			// snapshot names.
			off, url, app, pw := false, server.URL+"/crowd", "artifactweave", "fixture-only"
			storekit.Must(t, rt.Store.Tx(t.Context(), func(ctx context.Context) error {
				_, err := rt.crowd.Settings.Put(ctx, accessapi.CrowdChange{
					EnableIntegration: &off, ServerURL: &url, ApplicationName: &app, Password: &pw,
				})
				return err
			}))
			snap, err := rt.crowd.Settings.Snapshot(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			_, err = rt.crowd.Server.Authenticate(t.Context(), snap, "alice", "fixture-only")
			return err
		})
	})
	t.Run("upstream", func(t *testing.T) {
		assert(t, "upstream", func() error {
			policy := rt.Artifacts.RemoteSources().HTTP.(*maven.MavenBackend).Policy
			c := *repo.Defaults(&repo.Config{Key: "crl", Class: repo.Remote, PackageType: repo.Generic, URL: server.URL})
			storekit.Must(t, rt.Store.Repos().Create(t.Context(), c))
			opts := storekit.Get[remote.Options](t)(policy.Options(t.Context(), c))
			client := storekit.Get[remote.Connection](t)(policy.Pool.Connection(c, opts))
			res, err := client.Do(t.Context(), remote.Request{Path: "crl-proof", Method: http.MethodGet})
			if res != nil {
				res.Body.Close()
			}
			return err
		})
	})
	t.Run("peer", func(t *testing.T) {
		assert(t, "peer", func() error {
			factory := rt.PeerRemote.(peeradapter.PairRemote).Factory
			c := storekit.Get[*peeradapter.Client](t)(factory.Client(t.Context(), model.Peer{BaseURL: server.URL}))
			defer c.Close()
			req := storekit.Get[*http.Request](t)(http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+peeradapter.Prefix+"/status", nil))
			res, err := c.Do(req)
			if res != nil {
				res.Body.Close()
			}
			return err
		})
	})
	t.Run("pairing", func(t *testing.T) {
		assert(t, "peer", func() error { _, err := rt.PeerRemote.Pair(t.Context(), server.URL, pairing.Request{}); return err })
	})
	t.Run("push", func(t *testing.T) {
		assert(t, "push", func() error {
			p, err := rt.Federation.Pusher()
			storekit.Must(t, err)
			var conn port.PushConnection
			storekit.Must(t, rt.Store.Tx(t.Context(), func(ctx context.Context) error {
				var err error
				conn, err = p.Connections.Connection(ctx, model.Replication{Key: "fixture", RepoKey: "source", URL: server.URL + "/repo", SocketTimeout: time.Second})
				return err
			}))
			_, err = conn.Inspect(t.Context(), "crl-proof")
			return err
		})
	})
	t.Run("worker", func(t *testing.T) {
		assert(t, "worker", func() error {
			s := rt.modules.workers.Contexts().Services(runctx.Execution{})
			defer s.Close(t.Context())
			_, err := s.Call(t.Context(), runctx.ServiceAxios, "request", []byte(fmt.Sprintf(`[{"method":"get","url":%q}]`, server.URL+"/crl-proof")))
			return err
		})
	})
	t.Run("webhook", func(t *testing.T) {
		assert(t, "webhook", func() error {
			code, body := call(t, "/event/api/v1/subscriptions/test", fmt.Sprintf(
				`{"key":"crl","enabled":true,"event_filter":{"domain":"user","event_types":["locked"],"criteria":{}},`+
					`"handlers":[{"handler_type":"webhook","url":%q}]}`, server.URL+"/crl-proof"), true)
			if code != http.StatusBadRequest {
				t.Fatalf("webhook test %d: %s", code, body)
			}
			return errors.New(body)
		})
	})
	t.Run("oidc", func(t *testing.T) {
		code, body := call(t, "/access/api/v1/oidc", fmt.Sprintf(`{"name":"ci","issuer_url":%q,"provider_type":"generic","audience":"jfrog"}`, server.URL), true)
		if code != http.StatusOK {
			t.Fatalf("%d %s", code, body)
		}
		issuer, err := idtokentest.New()
		storekit.Must(t, err)
		defer issuer.Close()
		token := storekit.Get[string](t)(issuer.Mint("jfrog", time.Hour, map[string]any{"iss": server.URL}))
		assert(t, "oidc", func() error {
			code, body := call(
				t,
				"/access/api/v1/oidc/token",
				fmt.Sprintf(
					`{"grant_type":"urn:ietf:params:oauth:grant-type:token-exchange","subject_token_type":"urn:ietf:params:oauth:token-type:id_token","subject_token":%q,"provider_name":"ci","provider_type":"GenericOidc"}`,
					token,
				),
				false,
			)
			if code < 400 {
				t.Fatalf("exchange status %d", code)
			}
			return fmt.Errorf("exchange response %d: %s", code, body)
		})
	})
	u := storekit.Get[*url.URL](t)(url.Parse(server.URL))
	descriptor := writeFile(t, fmt.Sprintf("mailServer:\n  enabled: true\n  host: %s\n  port: %s\n  ssl: true\n", u.Hostname(), u.Port()))
	storekit.Must(t, ApplyDescriptor(t.Context(), cfg, descriptor, false, io.Discard))
	t.Run("mail test command", func(t *testing.T) {
		assert(t, "mail", func() error {
			return testMail(t.Context(), cfg, "recipient@example.test", nil, io.Discard, rt.Telemetry.Meters(), log)
		})
	})
	admin, err := rt.Store.Users().Get(t.Context(), "admin")
	storekit.Must(t, err)
	admin.Email = "owner@example.test"
	storekit.Must(t, rt.Store.Users().Update(t.Context(), admin))
	delivery := func(t *testing.T, kind, key string) error {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		err := rt.Work.EnsureFresh(ctx, kind, key)
		if err == nil || !strings.Contains(err.Error(), "mail TLS: mail delivery failed") {
			t.Fatalf("expected the runtime mail sender's TLS refusal, got %v", err)
		}
		return err
	}
	t.Run("mail warnings", func(t *testing.T) {
		assert(t, "mail", func() error {
			must := func(method, path, body string, want int) {
				t.Helper()
				code, ans := callAt(t, http.DefaultClient, api, method, path, "admin", cfg.Bootstrap.AdminPassword, body)
				if code != want {
					t.Fatalf("%s %s: %d %s", method, path, code, ans)
				}
			}
			must(
				http.MethodPost,
				"/access/api/v1/projects",
				`{"project_key":"alpha","display_name":"Alpha","storage_quota_bytes":100,"storage_quota_email_notification":true}`,
				http.StatusCreated,
			)
			must(http.MethodPut, "/access/api/v1/projects/alpha/users/admin", `{"roles":["Project Admin"]}`, http.StatusOK)
			must(http.MethodPut, "/artifactory/api/repositories/alpha-generic", `{"rclass":"local","packageType":"generic","projectKey":"alpha"}`, http.StatusOK)
			must(http.MethodPut, "/artifactory/alpha-generic/sample", strings.Repeat("a", 75), http.StatusCreated)
			ps := rt.Store.Projects()
			state, _, err := ps.Storage(t.Context(), "alpha")
			storekit.Must(t, err)
			authority, err := ps.Authority(t.Context(), "alpha")
			storekit.Must(t, err)
			return delivery(t, "project.storage-warning", "alpha/"+string(authority.Incarnation)+"/"+state.WarningKey)
		})
	})
	t.Run("mail identity", func(t *testing.T) {
		assert(t, "mail", func() error {
			q := &crlFixtureQueue{WorkQueue: rt.Store.WorkQueue()}
			storekit.Must(
				t,
				rt.Store.Configs().
					Put(t.Context(), configdoc.ConfigDocument{Kind: quota.ConfigKind, Key: quota.ConfigKey, Enabled: true, Document: []byte(`{"enabled":true,"diskSpaceLimitPercentage":99,"diskSpaceWarningPercentage":75}`)}),
			)
			a := rt.Store.StorageQuota()
			a.Capacity = crlFixtureVolume{}
			a.Queue = q
			storekit.Must(t, (quota.Monitor{Admission: a, Tx: rt.Store, Guard: rt.Store.Projects().Guard}).Check(t.Context()))
			return delivery(t, q.kind, q.key)
		})
	})
	t.Run("oauth", func(t *testing.T) {
		// Last: a provider that signs in turns internal passwords off, which
		// the earlier subtests' administrator calls need.
		// A GitHub-type provider's token endpoint at the revoked server:
		// the callback's code exchange runs on the runtime's OAuth client.
		doc := fmt.Sprintf("security:\n  oauthSettings:\n    enableIntegration: true\n    persistUsers: true\n"+
			"    oauthProvidersSettings:\n      corp:\n        enabled: true\n        providerType: github\n"+
			"        id: client\n        secret: client-secret\n        authUrl: %[1]s/login/oauth/authorize\n"+
			"        tokenUrl: %[1]s/login/oauth/access_token\n        apiUrl: %[1]s/user\n", server.URL)
		req := storekit.Get[*http.Request](t)(http.NewRequestWithContext(t.Context(), http.MethodPatch, api+"/artifactory/api/system/configuration", strings.NewReader(doc)))
		req.Header.Set("Content-Type", "application/yaml")
		req.SetBasicAuth("admin", cfg.Bootstrap.AdminPassword)
		res := storekit.Get[*http.Response](t)(http.DefaultClient.Do(req))
		storekit.Must(t, res.Body.Close())
		if res.StatusCode != http.StatusOK {
			t.Fatalf("oauth settings: %d", res.StatusCode)
		}
		var corp nativeloginhttp.Provider
		for _, p := range rt.SignIn(t.Context()) {
			if p.Ref().Name == "corp" {
				corp = p
			}
		}
		if corp == nil {
			t.Fatal("the runtime lists no corp provider")
		}
		storekit.Get[string](t)(corp.Redirect(t.Context(), "revocation-state"))
		assert(t, "oauth", func() error {
			res := storekit.Get[*http.Response](t)(http.Get(api + oidcidp.CallbackPath + "?state=revocation-state&code=c")) //nolint:noctx // test request
			defer res.Body.Close()
			return fmt.Errorf("callback answered %d", res.StatusCode)
		})
	})
}

// Capture the real queued key so EnsureFresh can return its delivery result.
type crlFixtureQueue struct {
	work.WorkQueue
	kind, key string
}

func (q *crlFixtureQueue) Enqueue(ctx context.Context, kind, key string, payload []byte, now time.Time) error {
	q.kind, q.key = kind, key
	return q.WorkQueue.Enqueue(ctx, kind, key, payload, now)
}

type crlFixtureVolume struct{}

func (crlFixtureVolume) Measure(context.Context) (int64, int64, error) { return 100, 80, nil }
