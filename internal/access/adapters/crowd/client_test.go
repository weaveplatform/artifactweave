package crowd

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/crowd"
	"github.com/weaveplatform/artifactweave/internal/platform/outbound"
	"github.com/weaveplatform/artifactweave/internal/platform/revocation"
)

const (
	appName     = "artifactweave"
	appPassword = "crowd-application-private-fixture"
	alicePW     = "alice-crowd-password"
)

// crowdModel starts the Crowd model with alice (active, in developers and
// Ops) and ivan (inactive), and returns the snapshot of settings pointing
// at it.
func crowdModel(t *testing.T) (*accesstest.Crowd, crowd.Snapshot) {
	t.Helper()
	m := accesstest.StartCrowd(t, accesstest.CrowdOptions{AppName: appName, AppPassword: appPassword})
	m.AddUser("alice", alicePW, "alice@example.test", true, "developers", "Ops")
	m.AddUser("ivan", "ivan-pw", "ivan@example.test", false)
	return m, crowd.Snapshot{
		Settings: accessapi.CrowdConfig{EnableIntegration: true, ServerURL: m.URL(), ApplicationName: appName},
		Password: appPassword, Revision: "r1",
	}
}

func modelClient(m *accesstest.Crowd, logs *bytes.Buffer) *Client {
	return &Client{
		Revocation: revocation.Off(), RootCAs: m.CertPool(), Timeout: 300 * time.Millisecond,
		Log: slog.New(slog.NewJSONHandler(logs, nil)),
	}
}

func unavailableErr(t *testing.T, what string, err error) {
	t.Helper()
	var se *crowd.ServerError
	if !errors.As(err, &se) {
		t.Fatalf("%s: %v, want a *crowd.ServerError", what, err)
	}
}

func refusedErr(t *testing.T, what string, err error) {
	t.Helper()
	if !errors.Is(err, crowd.ErrRefused) {
		t.Fatalf("%s: %v, want crowd.ErrRefused", what, err)
	}
}

// secretFree fails when s holds the application password, a user's
// password or a token.
func secretFree(t *testing.T, what, s string, secrets ...string) {
	t.Helper()
	for _, x := range append(secrets, appPassword, alicePW) {
		if x != "" && strings.Contains(s, x) {
			t.Fatalf("%s holds a secret: %s", what, s)
		}
	}
}

// TestUnitCrowdClientFaults runs every call against the Crowd model: each
// answer Crowd gives, each refusal, each way the model is unavailable, the
// 1 MiB bound and the MaxGroups limit. No error or log line holds the
// application password, a user password or a token.
func TestUnitCrowdClientFaults(t *testing.T) {
	m, snap := crowdModel(t)
	var logs bytes.Buffer
	c := modelClient(m, &logs)
	ctx := t.Context()
	tok := m.IssueToken("alice")
	var errs []error

	t.Run("answers", func(t *testing.T) {
		u, err := c.Authenticate(ctx, snap, "alice", alicePW)
		if err != nil || u != (crowd.User{Name: "alice", Email: "alice@example.test", DisplayName: "alice", Active: true}) {
			t.Fatal(u, err)
		}
		if err := c.ValidateSession(ctx, snap, tok, "127.0.0.1"); err != nil {
			t.Fatal(err)
		}
		if name, err := c.SessionUser(ctx, snap, tok); err != nil || name != "alice" {
			t.Fatal(name, err)
		}
		if u, err := c.User(ctx, snap, "ivan"); err != nil || u.Active || u.Email != "ivan@example.test" {
			t.Fatal(u, err)
		}
		if g, err := c.Groups(ctx, snap, "alice"); err != nil || strings.Join(g, ",") != "Ops,developers" {
			t.Fatal(g, err)
		}
		if cc, err := c.CookieConfig(ctx, snap); err != nil || cc.Name != crowd.DefaultCookieName || !cc.Secure {
			t.Fatal(cc, err)
		}
		gone := m.IssueToken("alice")
		if err := c.InvalidateSession(ctx, snap, gone); err != nil {
			t.Fatal(err)
		}
		if err := c.InvalidateSession(ctx, snap, gone); err != nil {
			t.Fatal("an ended session must end again quietly:", err)
		}
		refusedErr(t, "the ended session", c.ValidateSession(ctx, snap, gone, "127.0.0.1"))
	})

	t.Run("refusals", func(t *testing.T) {
		_, err := c.Authenticate(ctx, snap, "alice", "wrong")
		refusedErr(t, "a wrong password", err)
		_, err = c.Authenticate(ctx, snap, "ivan", "ivan-pw")
		refusedErr(t, "an inactive user", err)
		_, err = c.Authenticate(ctx, snap, "nobody", "x")
		refusedErr(t, "an unknown user", err)
		refusedErr(t, "an unknown token", c.ValidateSession(ctx, snap, "unknown", "127.0.0.1"))
		refusedErr(t, "a validation-factor mismatch", c.ValidateSession(ctx, snap, tok, "10.9.9.9"))
		expired := m.IssueToken("alice")
		m.ExpireToken(expired)
		refusedErr(t, "an expired token", c.ValidateSession(ctx, snap, expired, "127.0.0.1"))
		_, err = c.SessionUser(ctx, snap, expired)
		refusedErr(t, "an expired token's user", err)
		_, err = c.User(ctx, snap, "nobody")
		refusedErr(t, "an unknown user's entity", err)
		_, err = c.Groups(ctx, snap, "nobody")
		unavailableErr(t, "the groups of a user Crowd does not know", err)
		errs = append(errs, err)
	})

	t.Run("unavailable", func(t *testing.T) {
		// The later subtests share this model: a failure under a fault must
		// not leave it faulty for them and bury the first failure under
		// their timeouts (#2729).
		defer m.Fault(accesstest.CrowdHealthy)
		wrongApp := snap
		wrongApp.Password, wrongApp.Revision = "not-the-application-password", "r-wrong"
		calls := map[string]func(crowd.Snapshot) error{
			"authenticate": func(s crowd.Snapshot) error { _, err := c.Authenticate(ctx, s, "alice", alicePW); return err },
			"validate":     func(s crowd.Snapshot) error { return c.ValidateSession(ctx, s, tok, "127.0.0.1") },
			"session user": func(s crowd.Snapshot) error { _, err := c.SessionUser(ctx, s, tok); return err },
			"user":         func(s crowd.Snapshot) error { _, err := c.User(ctx, s, "alice"); return err },
			"groups":       func(s crowd.Snapshot) error { _, err := c.Groups(ctx, s, "alice"); return err },
			"invalidate":   func(s crowd.Snapshot) error { return c.InvalidateSession(ctx, s, tok) },
			"cookie":       func(s crowd.Snapshot) error { _, err := c.CookieConfig(ctx, s); return err },
		}
		for name, call := range calls {
			err := call(wrongApp)
			unavailableErr(t, name+" with a wrong application password", err)
			errs = append(errs, err)
		}
		if !strings.Contains(logs.String(), `"host":"127.0.0.1"`) || !strings.Contains(logs.String(), "application name or password") {
			t.Fatalf("a refused application raised no warning naming the host: %s", logs.String())
		}
		for _, f := range []accesstest.CrowdFault{
			accesstest.CrowdDown, accesstest.CrowdServerError, accesstest.CrowdSlow, accesstest.CrowdRedirect,
		} {
			m.Fault(f)
			for name, call := range calls {
				err := call(snap)
				unavailableErr(t, string(f)+" "+name, err)
				errs = append(errs, err)
			}
		}
		m.Fault(accesstest.CrowdMalformed)
		for name, call := range calls {
			err := call(snap)
			if name == "invalidate" || name == "validate" {
				// Neither reads the body: a 200 is the answer.
				if err != nil {
					t.Fatal(name+" answered 200:", err)
				}
				continue
			}
			unavailableErr(t, "malformed "+name, err)
			errs = append(errs, err)
		}
	})

	t.Run("bounds", func(t *testing.T) {
		m.AddUser("big", "pw", strings.Repeat("e", 1<<20), true)
		_, err := c.User(ctx, snap, "big")
		unavailableErr(t, "an answer over 1 MiB", err)
		errs = append(errs, err)
		many := make([]string, crowd.MaxGroups+1)
		for i := range many {
			many[i] = "g" + strconv.Itoa(i)
		}
		m.AddUser("many", "pw", "", true, many...)
		_, err = c.Groups(ctx, snap, "many")
		unavailableErr(t, "more than MaxGroups groups", err)
		errs = append(errs, err)
		before := m.Calls("user/group/nested")
		_, err = c.Groups(ctx, snap, "paged")
		unavailableErr(t, "an unknown user's pages", err)
		m.AddUser("paged", "pw", "", true, many[:pageSize+1]...)
		g, err := c.Groups(ctx, snap, "paged")
		if err != nil || len(g) != pageSize+1 || m.Calls("user/group/nested")-before != 3 {
			t.Fatal("two pages:", len(g), err, m.Calls("user/group/nested")-before)
		}
	})

	t.Run("configuration", func(t *testing.T) {
		for _, raw := range []string{"", "ftp://crowd.example.test", "https://"} {
			bad := snap
			bad.Settings.ServerURL, bad.Revision = raw, "r-"+raw
			_, err := c.Authenticate(ctx, bad, "alice", alicePW)
			unavailableErr(t, "server_url "+raw, err)
		}
		proxied := snap
		proxied.Settings.UseDefaultProxy, proxied.Revision = true, "r-proxy-error"
		broken := &Client{
			Revocation: revocation.Off(), RootCAs: m.CertPool(),
			EnvProxy: func(*http.Request) (*url.URL, error) { return nil, errors.New("bad proxy") },
		}
		_, err := broken.Authenticate(ctx, proxied, "alice", alicePW)
		unavailableErr(t, "an unreadable environment proxy", err)
		noProxy := &Client{
			Revocation: revocation.Off(), RootCAs: m.CertPool(),
			EnvProxy: func(*http.Request) (*url.URL, error) { return nil, nil }, //nolint:nilnil // no proxy, as ProxyFromEnvironment answers
		}
		if _, err := noProxy.Authenticate(ctx, proxied, "alice", alicePW); err != nil {
			t.Fatal("no environment proxy dials directly:", err)
		}
		if _, err := (&Client{}).Authenticate(ctx, snap, "alice", alicePW); err == nil {
			t.Fatal("a client without a revocation set was built")
		}
		if d := (&Client{}).timeout(); d != DefaultTimeout {
			t.Fatal(d)
		}
		(&Client{}).log().Debug("the default logger")
	})

	for _, err := range errs {
		secretFree(t, "an error", err.Error(), tok)
	}
	secretFree(t, "the log", logs.String(), tok)
}

// connectProxy is a capturing HTTP CONNECT proxy on loopback: it records
// each tunnel's target and relays its bytes.
type connectProxy struct {
	*httptest.Server
	mu      sync.Mutex
	targets []string
}

func startConnectProxy(t *testing.T) *connectProxy {
	t.Helper()
	p := &connectProxy{}
	p.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			http.Error(w, "CONNECT only", http.StatusMethodNotAllowed)
			return
		}
		p.mu.Lock()
		p.targets = append(p.targets, r.Host)
		p.mu.Unlock()
		upstream, err := (&net.Dialer{}).DialContext(r.Context(), "tcp", r.Host)
		if err != nil {
			http.Error(w, "dial", http.StatusBadGateway)
			return
		}
		conn, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			_ = upstream.Close()
			return
		}
		_, _ = conn.Write([]byte("HTTP/1.1 200 Connection established\r\n\r\n"))
		go func() { _, _ = io.Copy(upstream, conn); _ = upstream.Close() }()
		go func() { _, _ = io.Copy(conn, upstream); _ = conn.Close() }()
	}))
	t.Cleanup(p.Close)
	return p
}

func (p *connectProxy) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.targets)
}

// TestUnitCrowdClientProxy runs against the Crowd model at a host name
// (localhost, resolved by an injected lookup) rather than the process
// environment, which http.ProxyFromEnvironment reads once and which skips
// loopback hosts. use_default_proxy on tunnels through the capturing proxy
// the injected EnvProxy names, off dials directly, and a new revision
// switches between them.
func TestUnitCrowdClientProxy(t *testing.T) {
	m, snap := crowdModel(t)
	proxy := startConnectProxy(t)
	u, err := url.Parse(m.URL())
	if err != nil {
		t.Fatal(err)
	}
	var asked []string
	var mu sync.Mutex
	c := &Client{
		Revocation: revocation.Off(), RootCAs: m.CertPool(),
		Lookup: func(_ context.Context, host string) ([]net.IPAddr, error) {
			if host != "localhost" {
				return nil, errors.New("unknown host")
			}
			return []net.IPAddr{{IP: net.IPv4(127, 0, 0, 1)}}, nil
		},
		EnvProxy: func(r *http.Request) (*url.URL, error) {
			mu.Lock()
			asked = append(asked, r.URL.Host)
			mu.Unlock()
			return url.Parse(proxy.URL)
		},
	}
	snap.Settings.ServerURL = "https://localhost:" + u.Port() + "/crowd"
	login := func(proxied bool, revision string, want int) {
		t.Helper()
		snap.Settings.UseDefaultProxy, snap.Revision = proxied, revision
		if _, err := c.Authenticate(t.Context(), snap, "alice", alicePW); err != nil {
			t.Fatalf("revision %s: %v", revision, err)
		}
		if got := proxy.count(); got != want {
			t.Fatalf("revision %s: %d tunnels, want %d", revision, got, want)
		}
	}
	login(true, "on", 1)
	login(false, "off", 1)
	login(true, "on-again", 2)
	if strings.Join(asked, ",") != "localhost:"+u.Port()+",localhost:"+u.Port() {
		t.Fatalf("EnvProxy was asked for %v", asked)
	}
	// The tunnel's target is the checked address, never a name the proxy
	// would resolve again.
	if proxy.targets[0] != "127.0.0.1:"+u.Port() {
		t.Fatalf("tunnel target %s", proxy.targets[0])
	}
}

// TestUnitCrowdClientPolicy runs against the Crowd model on 127.0.0.1: the
// configured origin is granted, so the loopback model is dialled; a 302 is
// an error and is not followed; and a new revision closes the client of
// the last one.
func TestUnitCrowdClientPolicy(t *testing.T) {
	m, snap := crowdModel(t)
	var logs bytes.Buffer
	c := modelClient(m, &logs)
	if _, err := c.Authenticate(t.Context(), snap, "alice", alicePW); err != nil {
		t.Fatal("the configured loopback origin was not dialled:", err)
	}
	first := c.current

	m.Fault(accesstest.CrowdRedirect)
	before := m.Calls("config/cookie")
	_, err := c.User(t.Context(), snap, "alice")
	unavailableErr(t, "a redirected read", err)
	if m.Calls("config/cookie") != before {
		t.Fatal("the redirect was followed")
	}
	m.Fault(accesstest.CrowdHealthy)

	// Another loopback port is not the configured origin: never granted.
	other := httptest.NewTLSServer(http.NotFoundHandler())
	t.Cleanup(other.Close)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, other.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := first.Do(req); !errors.Is(err, outbound.ErrSecurity) {
		t.Fatal("another origin:", err)
	}

	snap.Revision = "r2"
	if _, err := c.Authenticate(t.Context(), snap, "alice", alicePW); err != nil {
		t.Fatal(err)
	}
	if c.current == first {
		t.Fatal("a new revision kept the old client")
	}
	req, err = http.NewRequestWithContext(t.Context(), http.MethodGet, m.URL()+restBase+"config/cookie", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := first.Do(req); !errors.Is(err, outbound.ErrClosed) {
		t.Fatal("the last revision's client was not closed:", err)
	}
	// The same revision reuses its client.
	same := c.current
	if _, err := c.CookieConfig(t.Context(), snap); err != nil || c.current != same {
		t.Fatal("the same revision built a new client", err)
	}
}
