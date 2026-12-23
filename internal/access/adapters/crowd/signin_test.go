package crowd

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	"github.com/weaveplatform/artifactweave/internal/access/adapters/http/login"
	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/crowd"
)

// faultServer is the real client with one method made to fail, for the
// callback's error branches the model's whole-server faults cannot reach.
type faultServer struct {
	*Client
	fail string
}

var errFault = errors.New("injected fault")

func (f *faultServer) SessionUser(ctx context.Context, snap crowd.Snapshot, token string) (string, error) {
	if f.fail == "session user" {
		return "", errFault
	}
	return f.Client.SessionUser(ctx, snap, token) //nolint:wrapcheck // the client's sentinels
}

func (f *faultServer) User(ctx context.Context, snap crowd.Snapshot, name string) (crowd.User, error) {
	if f.fail == "user" {
		return crowd.User{}, errFault
	}
	return f.Client.User(ctx, snap, name) //nolint:wrapcheck // the client's sentinels
}

func (f *faultServer) Groups(ctx context.Context, snap crowd.Snapshot, name string) ([]string, error) {
	if f.fail == "groups" {
		return nil, errFault
	}
	return f.Client.Groups(ctx, snap, name) //nolint:wrapcheck // the client's sentinels
}

func (f *faultServer) CookieConfig(ctx context.Context, snap crowd.Snapshot) (crowd.CookieConfig, error) {
	if f.fail == "cookie config" {
		return crowd.CookieConfig{}, errFault
	}
	return f.Client.CookieConfig(ctx, snap) //nolint:wrapcheck // the client's sentinels
}

func (f *faultServer) InvalidateSession(ctx context.Context, snap crowd.Snapshot, token string) error {
	if f.fail == "invalidate" {
		return errFault
	}
	return f.Client.InvalidateSession(ctx, snap, token) //nolint:wrapcheck // the client's sentinels
}

// callback runs the Crowd callback once on a router of its own and returns
// what it handed ID-03's Complete.
func callback(t *testing.T, s *SignIn, remote string, cookies ...*http.Cookie) (login.Completion, error, int) {
	t.Helper()
	r := chi.NewRouter()
	var (
		got    login.Completion
		gotErr error
		calls  int
	)
	s.Adapter().Mount(r, func(w http.ResponseWriter, _ *http.Request, c login.Completion, err error) {
		calls++
		got, gotErr = c, err
		w.WriteHeader(http.StatusNoContent)
	})
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, CallbackPath+"?state=s1", nil)
	req.RemoteAddr = remote
	for _, c := range cookies {
		req.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if calls > 1 {
		t.Fatalf("Complete called %d times", calls)
	}
	return got, gotErr, rec.Code
}

// TestUnitCrowdLoginCookieSignIn runs the cookie sign-in's callback,
// revalidation and sign-out against the Crowd model, with single methods
// failed by faultServer: each refusal reaches Complete once with an error,
// a failed group read still completes with GroupsRead false, and the
// cookie name and remote_address follow their fallbacks.
func TestUnitCrowdLoginCookieSignIn(t *testing.T) {
	world := func(t *testing.T, change accessapi.CrowdChange) (*SignIn, *faultServer, *accesstest.Crowd, *bytes.Buffer) {
		t.Helper()
		w := newLoginWorld(t, change)
		server := &faultServer{Client: w.server.Client}
		logs := &bytes.Buffer{}
		s := &SignIn{
			Settings: w.svc, Server: server, NativeLoginEnabled: true, Origin: "https://login.example",
			Log: slog.New(slog.NewJSONHandler(logs, nil)),
		}
		return s, server, w.model, logs
	}
	cookie := func(name, value string) *http.Cookie { return &http.Cookie{Name: name, Value: value} }

	t.Run("cookie fallbacks", func(t *testing.T) {
		custom := "corp.token"
		s, server, m, _ := world(t, accessapi.CrowdChange{CustomCookieTokenKey: &custom})
		tok := m.IssueToken("alice")
		// custom_cookie_token_key wins; the raw peer without a port is used
		// as it is.
		c, err, _ := callback(t, s, "127.0.0.1", cookie(custom, tok))
		if err != nil || c.State != "s1" || c.Assertion.Username != "alice" || !c.Assertion.GroupsRead ||
			c.ProviderState != tok+"\x00127.0.0.1" {
			t.Fatalf("custom cookie: %+v %v", c, err)
		}
		// Without a custom name and with Crowd's cookie configuration
		// unreadable, the default name is read.
		empty := ""
		s, server, m, _ = world(t, accessapi.CrowdChange{CustomCookieTokenKey: &empty})
		server.fail = "cookie config"
		tok = m.IssueToken("alice")
		if c, err, _ := callback(t, s, "127.0.0.1:5000", cookie(crowd.DefaultCookieName, tok)); err != nil ||
			c.ProviderState != tok+"\x00127.0.0.1" {
			t.Fatalf("default cookie: %+v %v", c, err)
		}
		if _, err, _ := callback(t, s, "127.0.0.1:5000"); !errors.Is(err, errNoSession) {
			t.Fatalf("no cookie: %v", err)
		}
	})
	t.Run("refusals", func(t *testing.T) {
		for _, fail := range []string{"session user", "user"} {
			s, server, m, _ := world(t, accessapi.CrowdChange{})
			server.fail = fail
			if _, err, _ := callback(t, s, "127.0.0.1:5000", cookie(crowd.DefaultCookieName, m.IssueToken("alice"))); !errors.Is(err, errFault) {
				t.Fatalf("%s failing: %v", fail, err)
			}
		}
		s, _, m, _ := world(t, accessapi.CrowdChange{})
		if _, err, _ := callback(t, s, "127.0.0.1:5000", cookie(crowd.DefaultCookieName, m.IssueToken("ivan"))); !errors.Is(err, crowd.ErrRefused) {
			t.Fatalf("an inactive Crowd user: %v", err)
		}
	})
	t.Run("groups unreadable", func(t *testing.T) {
		s, server, m, _ := world(t, accessapi.CrowdChange{})
		server.fail = "groups"
		c, err, _ := callback(t, s, "127.0.0.1:5000", cookie(crowd.DefaultCookieName, m.IssueToken("alice")))
		if err != nil || c.Assertion.GroupsRead || c.Assertion.Groups != nil {
			t.Fatalf("groups unreadable: %+v %v", c, err)
		}
	})
	t.Run("revalidate and sign out", func(t *testing.T) {
		interval := int64(5)
		s, server, m, logs := world(t, accessapi.CrowdChange{SessionValidationInterval: &interval})
		p := s.Provider()
		reval, ok := p.(login.Revalidator)
		if !ok {
			t.Fatal("not a Revalidator")
		}
		out, ok := p.(login.SignOuter)
		if !ok {
			t.Fatal("not a SignOuter")
		}
		// Now is nil: the wall clock, against which an hour-old check is due.
		old := accessapi.SSOSession{ProviderState: "no-separator", LastValidated: time.Now().Add(-time.Hour)}
		if _, err := reval.Revalidate(t.Context(), old); !errors.Is(err, errNoSession) {
			t.Fatalf("a malformed provider state: %v", err)
		}
		if err := out.SignOut(t.Context(), accessapi.SSOSession{}); err != nil {
			t.Fatal("an empty provider state:", err)
		}
		server.fail = "invalidate"
		tok := m.IssueToken("alice")
		if err := out.SignOut(t.Context(), accessapi.SSOSession{ProviderState: tok + "\x00127.0.0.1"}); err != nil {
			t.Fatal("a failed sign-out returned", err)
		}
		if !strings.Contains(logs.String(), "could not end the Crowd session") || strings.Contains(logs.String(), tok) {
			t.Fatalf("sign-out log: %s", logs)
		}
		// With no logger the default one takes the warning.
		s.Log = nil
		if err := out.SignOut(t.Context(), accessapi.SSOSession{ProviderState: tok + "\x00127.0.0.1"}); err != nil {
			t.Fatal(err)
		}
	})
}
