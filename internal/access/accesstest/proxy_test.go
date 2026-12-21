package accesstest

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"runtime"
	"testing"
)

// seen is what the server behind the proxy received.
type seen struct {
	Users  []string
	Under  []string // the underscore spelling
	XFF    string
	Fwd    string
	Remote string
}

func backend(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, _ := net.SplitHostPort(r.RemoteAddr)
		_ = json.NewEncoder(w).Encode(seen{
			Users: r.Header.Values("X-Remote-User"), Under: r.Header.Values("X_remote_user"),
			XFF: r.Header.Get("X-Forwarded-For"), Fwd: r.Header.Get("Forwarded"), Remote: host,
		})
	}))
	t.Cleanup(srv.Close)
	return srv
}

func through(t *testing.T, p *Proxy, header map[string]string) seen {
	t.Helper()
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, p.URL()+"/api/system/ping", nil)
	for k, v := range header {
		req.Header[k] = []string{v} // as sent, without canonicalising the name
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var s seen
	if err := json.NewDecoder(resp.Body).Decode(&s); err != nil {
		t.Fatal(err)
	}
	return s
}

// TestUnitTrustedProxy: the proxy overwrites the client's header by
// default, passes it through on request, passes another spelling through,
// duplicates the header and forges forwarded headers on request, and
// dials from a chosen loopback source on Linux.
func TestUnitTrustedProxy(t *testing.T) {
	be := backend(t)
	asAlice := func(*http.Request) string { return "alice" }
	mallory := map[string]string{"X-Remote-User": "mallory", "X_remote_user": "mallory"}

	p := StartTrustedProxy(t, be.URL, ProxyOptions{Header: "X-Remote-User", Value: asAlice})
	s := through(t, p, mallory)
	if len(s.Users) != 1 || s.Users[0] != "alice" || s.XFF != "" || s.Fwd != "" || s.Remote != "127.0.0.1" {
		t.Fatalf("default: %+v", s)
	}
	if len(s.Under) != 1 || s.Under[0] != "mallory" {
		t.Fatalf("another spelling was not passed through: %+v", s)
	}
	reqs := p.Requests()
	if len(reqs) != 1 || reqs[0].Path != "/api/system/ping" || reqs[0].Header.Get("X-Remote-User") != "alice" {
		t.Fatalf("requests %+v", reqs)
	}

	pass := StartTrustedProxy(t, be.URL, ProxyOptions{Header: "X-Remote-User", Value: asAlice, PassClientHeader: true})
	if s := through(t, pass, mallory); len(s.Users) != 1 || s.Users[0] != "mallory" {
		t.Fatalf("pass-through: %+v", s)
	}

	forge := StartTrustedProxy(t, be.URL, ProxyOptions{
		Header: "X-Remote-User", Value: func(*http.Request) string { return "" }, ForgeForwarded: true, DuplicateHeader: true,
	})
	s = through(t, forge, mallory)
	if s.XFF != ForgedForwardedFor || s.Fwd != "for="+ForgedForwardedFor || len(s.Users) != 1 || s.Users[0] != "mallory" {
		t.Fatalf("forge and duplicate without a user: %+v", s)
	}
	dup := StartTrustedProxy(t, be.URL, ProxyOptions{Header: "X-Remote-User", Value: asAlice, DuplicateHeader: true})
	if s := through(t, dup, nil); len(s.Users) != 2 || s.Users[0] != "alice" || s.Users[1] != "mallory" {
		t.Fatalf("duplicate: %+v", s)
	}

	t.Run("source address", func(t *testing.T) {
		src := StartTrustedProxy(t, be.URL, ProxyOptions{
			Header: "X-Remote-User", Value: asAlice,
			SourceAddr: netip.MustParseAddr("127.0.0.2"),
		})
		if runtime.GOOS != "linux" {
			t.Fatal("StartTrustedProxy did not skip off Linux")
		}
		if s := through(t, src, nil); s.Remote != "127.0.0.2" {
			t.Fatalf("dialed from %s", s.Remote)
		}
	})
}

func TestUnitTrustedProxyBadTarget(t *testing.T) {
	ft := &fakeTB{TB: t}
	func() {
		defer func() { _ = recover() }()
		StartTrustedProxy(ft, "://", ProxyOptions{})
	}()
	if !ft.failed {
		t.Fatal("a bad target did not fail the test")
	}
}

// fakeTB records a Fatal without ending the real test.
type fakeTB struct {
	testing.TB
	failed bool
}

func (f *fakeTB) Fatal(...any) { f.failed = true; panic("fatal") }
func (f *fakeTB) Helper()      {}
