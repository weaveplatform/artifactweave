package httpsso

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/access/core/httpsso"
)

var errSettings = errors.New("settings unreadable")

// countingSettings answers snap, or err, and counts the reads.
type countingSettings struct {
	snap  httpsso.Snapshot
	err   error
	reads int
}

func (c *countingSettings) read(context.Context) (httpsso.Snapshot, error) {
	c.reads++
	return c.snap, c.err
}

var on = httpsso.Snapshot{Stored: true, Enabled: true, Variable: "REMOTE_USER", Revision: "r1", SyncGroups: true}

// seen is what the handler after the middleware saw.
type seen struct {
	headers  http.Header
	asserted bool
	a        assertion
}

func serve(t *testing.T, tr *Trust, remote string, headers http.Header) seen {
	t.Helper()
	var got seen
	h := tr.Middleware(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		got.headers = r.Header.Clone()
		got.a, got.asserted = assertionFrom(r.Context())
	}))
	r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
	r.RemoteAddr = remote
	for k, vs := range headers {
		r.Header[k] = vs // raw keys, as a client's spelling reaches the server
	}
	h.ServeHTTP(httptest.NewRecorder(), r)
	return got
}

// remaining names the request's headers after the middleware, sorted.
func remaining(h http.Header) []string {
	var out []string
	for k := range h {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

func TestUnitHTTPSSOMiddleware(t *testing.T) {
	trusted := []netip.Prefix{netip.MustParsePrefix("192.0.2.0/24"), netip.MustParsePrefix("2001:db8::/32")}
	const (
		v4       = "192.0.2.10:4000"
		v4Mapped = "[::ffff:192.0.2.10]:4000"
		v6       = "[2001:db8::1]:4000"
		other    = "198.51.100.7:4000"
		zoned    = "[fe80::1%eth0]:1"
		garbage  = "not-an-address"
	)
	one := func(k, v string) http.Header { return http.Header{k: {v}} }
	for _, c := range []struct {
		name     string
		snap     httpsso.Snapshot
		err      error
		prefixes []netip.Prefix
		remote   string
		headers  http.Header
		want     *assertion // nil: nothing asserted
		left     []string
	}{
		{
			name: "trusted v4", snap: on, remote: v4, headers: one("Remote_user", "Alice"),
			want: &assertion{User: "alice", Revision: "r1", SyncGroups: true},
		},
		{
			name: "trusted v4-mapped", snap: on, remote: v4Mapped, headers: one("Remote_user", "alice"),
			want: &assertion{User: "alice", Revision: "r1", SyncGroups: true},
		},
		{
			name: "trusted v6", snap: on, remote: v6, headers: one("Remote_user", "alice"),
			want: &assertion{User: "alice", Revision: "r1", SyncGroups: true},
		},
		{name: "untrusted", snap: on, remote: other, headers: one("Remote_user", "alice")},
		{
			name: "zoned", snap: on, remote: zoned, headers: one("Remote_user", "alice"),
			prefixes: []netip.Prefix{netip.MustParsePrefix("fe80::/10")},
		},
		{name: "unparsable", snap: on, remote: garbage, headers: one("Remote_user", "alice")},
		{name: "no prefixes", snap: on, remote: v4, headers: one("Remote_user", "alice"), prefixes: []netip.Prefix{}},
		{
			name: "off", snap: httpsso.Snapshot{Stored: true, Variable: "REMOTE_USER"}, remote: v4,
			headers: one("Remote_user", "alice"),
		},
		{name: "failed read", err: errSettings, remote: v4, headers: one("Remote_user", "alice")},
		{
			name: "spelling Remote-User", snap: on, remote: v4, headers: one("Remote-User", "alice"),
			want: &assertion{User: "alice", Revision: "r1", SyncGroups: true},
		},
		{
			name: "spelling remote_user", snap: on, remote: v4, headers: one("remote_user", "alice"),
			want: &assertion{User: "alice", Revision: "r1", SyncGroups: true},
		},
		{
			name: "spellings untrusted", snap: on, remote: other,
			headers: http.Header{"Remote-User": {"a"}, "remote_user": {"b"}, "REMOTE_USER": {"c"}, "Accept": {"*/*"}},
			left:    []string{"Accept"},
		},
		{
			name: "two spellings", snap: on, remote: v4,
			headers: http.Header{"Remote-User": {"alice"}, "Remote_user": {"mallory"}}, want: &assertion{Invalid: true},
		},
		{
			name: "duplicate", snap: on, remote: v4, headers: http.Header{"Remote_user": {"alice", "mallory"}},
			want: &assertion{Invalid: true},
		},
		{name: "empty", snap: on, remote: v4, headers: one("Remote_user", ""), want: &assertion{Invalid: true}},
		{name: "tab", snap: on, remote: v4, headers: one("Remote_user", "al\tice"), want: &assertion{Invalid: true}},
		{name: "nul", snap: on, remote: v4, headers: one("Remote_user", "al\x00ice"), want: &assertion{Invalid: true}},
		{name: "del", snap: on, remote: v4, headers: one("Remote_user", "al\x7fice"), want: &assertion{Invalid: true}},
		{
			name: "longest", snap: on, remote: v4, headers: one("Remote_user", strings.Repeat("a", 256)),
			want: &assertion{User: strings.Repeat("a", 256), Revision: "r1", SyncGroups: true},
		},
		{
			name: "over-long", snap: on, remote: v4, headers: one("Remote_user", strings.Repeat("a", 257)),
			want: &assertion{Invalid: true},
		},
		{
			name: "whitespace passed on", snap: on, remote: v4, headers: one("Remote_user", " "),
			want: &assertion{User: " ", Revision: "r1", SyncGroups: true},
		},
		{name: "no header", snap: on, remote: v4, headers: one("Accept", "*/*"), left: []string{"Accept"}},
		{
			name: "custom variable", snap: httpsso.Snapshot{Stored: true, Enabled: true, Variable: "X-Remote-Ident", Revision: "r2"},
			remote: v4, headers: http.Header{"X_remote_ident": {"bob"}, "Remote_user": {"mallory"}},
			want: &assertion{User: "bob", Revision: "r2"},
		},
		{
			name:   "custom variable, only REMOTE_USER sent",
			snap:   httpsso.Snapshot{Stored: true, Enabled: true, Variable: "X-Remote-Ident", Revision: "r2"},
			remote: v4, headers: one("Remote_user", "mallory"),
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			prefixes := trusted
			if c.prefixes != nil {
				prefixes = c.prefixes
			}
			src := &countingSettings{snap: c.snap, err: c.err}
			tr := &Trust{Prefixes: prefixes, Settings: src.read}
			got := serve(t, tr, c.remote, c.headers)
			if left := remaining(got.headers); !slices.Equal(left, c.left) {
				t.Errorf("headers after the middleware: %v, want %v", left, c.left)
			}
			switch {
			case c.want == nil && got.asserted:
				t.Errorf("asserted %+v, want nothing", got.a)
			case c.want != nil && (!got.asserted || got.a != *c.want):
				t.Errorf("asserted %v %+v, want %+v", got.asserted, got.a, *c.want)
			}
		})
	}
}

// TestUnitHTTPSSOMiddlewareSettings: the settings read is reused within its
// TTL and read again after it or after Invalidate; a failed read after a
// successful one strips the last variable read and REMOTE_USER, and
// asserts nothing; a nil Trust strips REMOTE_USER.
func TestUnitHTTPSSOMiddlewareSettings(t *testing.T) {
	now := time.Unix(100, 0)
	src := &countingSettings{snap: httpsso.Snapshot{Stored: true, Enabled: true, Variable: "X-Remote-Ident", Revision: "r"}}
	tr := &Trust{
		Prefixes: []netip.Prefix{netip.MustParsePrefix("192.0.2.0/24")},
		Settings: src.read, Now: func() time.Time { return now },
	}
	headers := http.Header{"X-Remote-Ident": {"bob"}, "Remote_user": {"mallory"}, "Accept": {"*/*"}}
	if got := serve(t, tr, "192.0.2.1:1", headers); !got.asserted || got.a.User != "bob" {
		t.Fatalf("first request: %+v", got)
	}
	serve(t, tr, "192.0.2.1:1", headers)
	if src.reads != 1 {
		t.Fatalf("reads within the TTL: %d, want 1", src.reads)
	}
	tr.Invalidate()
	serve(t, tr, "192.0.2.1:1", headers)
	if src.reads != 2 {
		t.Fatalf("reads after Invalidate: %d, want 2", src.reads)
	}
	now = now.Add(DefaultSettingsTTL)
	serve(t, tr, "192.0.2.1:1", headers)
	if src.reads != 3 {
		t.Fatalf("reads after the TTL: %d, want 3", src.reads)
	}
	// The store fails: nothing is asserted, and the custom variable the
	// last read named is stripped with REMOTE_USER.
	src.err = errSettings
	tr.Invalidate()
	got := serve(t, tr, "192.0.2.1:1", headers)
	if got.asserted || !slices.Equal(remaining(got.headers), []string{"Accept"}) {
		t.Fatalf("after a failed read: asserted %v, headers %v", got.asserted, remaining(got.headers))
	}
	// A failed first read strips REMOTE_USER alone.
	fresh := &Trust{Settings: (&countingSettings{err: errSettings}).read}
	if got := serve(t, fresh, "192.0.2.1:1", headers); !slices.Equal(remaining(got.headers), []string{"Accept", "X-Remote-Ident"}) {
		t.Fatalf("failed first read: %v", remaining(got.headers))
	}
	// A read that an invalidation overtook is not cached.
	slow := &countingSettings{snap: on}
	var racing *Trust
	racing = &Trust{Settings: func(ctx context.Context) (httpsso.Snapshot, error) {
		racing.Invalidate()
		return slow.read(ctx)
	}}
	serve(t, racing, "192.0.2.1:1", nil)
	serve(t, racing, "192.0.2.1:1", nil)
	if slow.reads != 2 {
		t.Fatalf("a read overtaken by Invalidate was cached: %d reads", slow.reads)
	}
	var none *Trust
	none.Invalidate()
	if got := serve(t, none, "192.0.2.1:1", headers); got.asserted ||
		!slices.Equal(remaining(got.headers), []string{"Accept", "X-Remote-Ident"}) {
		t.Fatalf("nil Trust: asserted %v, headers %v", got.asserted, remaining(got.headers))
	}
	if _, asserted, err := none.Asserted(t.Context()); asserted || err != nil {
		t.Fatal("a nil Trust asserted")
	}
}
