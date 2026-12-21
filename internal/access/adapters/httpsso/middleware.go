package httpsso

import (
	"context"
	"net/http"
	"net/netip"
	"sync"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/httpsso"
	"github.com/weaveplatform/artifactweave/internal/access/core/model"
)

// DefaultSettingsTTL is how long the middleware reuses a settings read [I]:
// a settings write on this instance ends it at once (Trust.Invalidate), so
// the TTL only bounds how long another instance's write takes to apply, and
// how often a request takes the administration guard before it is
// authenticated.
const DefaultSettingsTTL = 5 * time.Second

// DefaultLoginTTL is how long a published sign-in is reused [I, the LDAP
// value, ldap.DefaultLoginTTL]: within it, the same name under the same
// settings revision publishes nothing again.
const DefaultLoginTTL = 5 * time.Minute

// maxLogins bounds the remembered sign-ins [I]; a full cache drops arbitrary
// entries, each costing its user one more publication.
const maxLogins = 4096

// maxValue bounds an asserted user name [I]: far above any real one, far
// below a size that matters to a store or a log line.
const maxValue = 256

// remoteUser is REMOTE_USER in the compared form (httpsso.Compare). It is
// stripped whatever the configured variable is, so a request can never carry
// the default spelling past the middleware even after the variable changed.
var remoteUser = httpsso.Compare(httpsso.DefaultVariable)

// Trust is the trusted-proxy boundary of HTTP SSO (HSSO-02). Its Middleware
// strips the remote-user header from every request and asserts the user it
// names only for a request whose raw TCP peer is in Prefixes while HTTP SSO
// is on; Asserted publishes that assertion for accesshttp.Authenticate.
// Build it once and use it by pointer. A nil *Trust trusts nobody and still
// strips REMOTE_USER.
type Trust struct {
	// Prefixes are http_sso.trusted_proxies, normalised (masked, unmapped).
	// Empty trusts no peer.
	Prefixes []netip.Prefix
	// Settings reads the HTTP SSO settings in its own short transaction
	// (httpsso.Service.Snapshot). Nil, or a failed read, is HTTP SSO off.
	Settings func(context.Context) (httpsso.Snapshot, error)
	// Publisher publishes an assertion (federated.Publisher); nil refuses
	// every assertion.
	Publisher accessapi.ExternalIdentities
	// Groups reads the asserted user's LDAP groups for sync_ldap_groups
	// (ldap.LookupMemberships over the enabled connections); found is false
	// when no directory has the user. Nil reads none.
	Groups func(ctx context.Context, name string) (groups []string, found bool, err error)
	// Now is the clock; nil means time.Now.
	Now func() time.Time
	// SettingsTTL and LoginTTL override DefaultSettingsTTL and
	// DefaultLoginTTL when positive.
	SettingsTTL, LoginTTL time.Duration

	mu sync.Mutex
	// gen counts invalidations: a read or a publication that started
	// before one is not cached, so a disable can never be undone by a
	// request that was already reading the old settings.
	gen    uint64
	snap   httpsso.Snapshot
	readAt time.Time
	cached bool
	// variable is the last successfully read variable, which a failed
	// read still strips: a custom header must not pass while the store is
	// down.
	variable string
	logins   map[loginKey]remembered
}

func (t *Trust) now() time.Time {
	if t.Now == nil {
		return time.Now()
	}
	return t.Now()
}

func ttl(d, def time.Duration) time.Duration {
	if d > 0 {
		return d
	}
	return def
}

// Invalidate drops the settings read and every remembered sign-in, so the
// next request reads the settings again and publishes again. The HTTP
// adapter and the descriptor call it after an HTTP SSO write commits.
func (t *Trust) Invalidate() {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.gen++
	t.cached = false
	t.logins = nil
}

// settings is the current snapshot, whether it was read, and the variable
// to strip.
func (t *Trust) settings(ctx context.Context) (httpsso.Snapshot, bool, string) {
	if t == nil || t.Settings == nil {
		return httpsso.Snapshot{}, false, httpsso.DefaultVariable
	}
	now := t.now()
	t.mu.Lock()
	if t.cached && now.Sub(t.readAt) < ttl(t.SettingsTTL, DefaultSettingsTTL) {
		s := t.snap
		t.mu.Unlock()
		return s, true, s.Variable
	}
	gen, last := t.gen, t.variable
	t.mu.Unlock()
	s, err := t.Settings(ctx)
	if err != nil {
		if last == "" {
			last = httpsso.DefaultVariable
		}
		return httpsso.Snapshot{}, false, last
	}
	t.mu.Lock()
	t.variable = s.Variable
	if t.gen == gen {
		t.snap, t.readAt, t.cached = s, now, true
	}
	t.mu.Unlock()
	return s, true, s.Variable
}

// trusts reports whether remote, a request's RemoteAddr, is a trusted peer.
// It is the raw TCP peer the server accepted, never a forwarded address. An
// IPv4-mapped peer is unmapped first, as a dual-stack listener reports one;
// a zoned address never matches (netip.Prefix.Contains).
func (t *Trust) trusts(remote string) bool {
	if t == nil {
		return false
	}
	ap, err := netip.ParseAddrPort(remote)
	if err != nil {
		return false
	}
	addr := ap.Addr().Unmap()
	for _, p := range t.Prefixes {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

// Middleware strips the remote-user header from every request, and asserts
// the user it names from a trusted peer while HTTP SSO is on. It reads the
// settings, compares spellings (httpsso.Compare), and deletes every header
// the configured variable or REMOTE_USER names, so no handler, log line or
// upstream request after it sees one; it publishes nothing, which
// Authenticate does once its skips have run. It must run before anything
// that logs or forwards headers.
func (t *Trust) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		snap, read, variable := t.settings(r.Context())
		values, present := strip(r.Header, httpsso.Compare(variable))
		if read && snap.Enabled && present && t.trusts(r.RemoteAddr) {
			a := assess(values)
			if !a.Invalid {
				a.Revision, a.SyncGroups = snap.Revision, snap.SyncGroups
			}
			r = r.WithContext(withAssertion(r.Context(), a))
		}
		next.ServeHTTP(w, r)
	})
}

// strip deletes every header whose name compares as variable or as
// REMOTE_USER, and returns the values of those that compare as variable.
func strip(h http.Header, variable string) ([]string, bool) {
	var (
		values  []string
		present bool
	)
	for k, vs := range h {
		switch httpsso.Compare(k) {
		case variable:
			values, present = append(values, vs...), true
			delete(h, k)
		case remoteUser:
			delete(h, k)
		}
	}
	return values, present
}

// assess judges the asserted values: exactly one non-empty value of at most
// maxValue bytes with no control byte (tab and DEL included) names a user;
// anything else is invalid. Values are not trimmed: publication's name
// validation refuses a padded one.
func assess(values []string) assertion {
	if len(values) != 1 {
		return assertion{Invalid: true}
	}
	v := values[0]
	if v == "" || len(v) > maxValue {
		return assertion{Invalid: true}
	}
	for i := range len(v) {
		if v[i] < 0x20 || v[i] == 0x7f {
			return assertion{Invalid: true}
		}
	}
	return assertion{User: model.FoldUsername(v)}
}

// assertion is what Middleware found on a trusted request with HTTP SSO on.
type assertion struct {
	// User is the folded name, when exactly one valid value was sent.
	User string
	// Invalid is true when the values were refused.
	Invalid bool
	// Revision and SyncGroups are the settings the assertion was read
	// under.
	Revision   string
	SyncGroups bool
}

type assertionKey struct{}

func withAssertion(ctx context.Context, a assertion) context.Context {
	return context.WithValue(ctx, assertionKey{}, a)
}

func assertionFrom(ctx context.Context) (assertion, bool) {
	a, ok := ctx.Value(assertionKey{}).(assertion)
	return a, ok
}
