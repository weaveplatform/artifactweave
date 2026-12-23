package crowd

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/authn"
	"github.com/weaveplatform/artifactweave/internal/access/core/federated"
	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// Defaults of LoginOptions.
const (
	// DefaultLoginTTL is how long an accepted password is remembered while
	// session_validation_interval is 0: the LDAP value
	// (ldap.DefaultLoginTTL), JFrog's non-UI authentication cache [I]. The
	// JFrog CLI sends its password on every request, so without it every
	// request would ask Crowd.
	DefaultLoginTTL = 5 * time.Minute
	// DefaultLoginCacheSize bounds the remembered logins, as
	// ldap.DefaultLoginCacheSize does.
	DefaultLoginCacheSize = 10_000
)

// LoginOptions configures NewLogins.
type LoginOptions struct {
	// CacheSize bounds the remembered logins; zero or less means
	// DefaultLoginCacheSize.
	CacheSize int
	// Now supplies the time; nil means time.Now.
	Now func() time.Time
	// Log receives Crowd failures by operation, never a password; nil means
	// slog.Default().
	Log *slog.Logger
}

// Logins checks passwords against Crowd for the authenticator
// (authn.ExternalPasswords, ruling R11): the internal password and every
// enabled LDAP connection come first (authn's viaDirectory order), and an
// accepted password is published through ID-02's one path.
//
// MFA (owner decision 21): a Crowd password sign-in is a password principal
// of the crowd realm, published by Authenticator.Basic exactly as an LDAP
// one is, so the second factor ID-04 asks after the password step covers it
// there. Nothing here checks or skips a second factor; the cookie sign-in
// (adapters/crowd) is an SSO sign-in and relies on Crowd's own.
type Logins struct {
	settings  Service
	server    Server
	federated *federated.Logins
	now       func() time.Time
	log       *slog.Logger
	cache     *loginCache
}

var _ authn.ExternalPasswords = (*Logins)(nil)

// NewLogins returns Logins over settings, whose Tx and Guard Snapshot needs,
// the Crowd client, and the federated core that builds the login.
func NewLogins(settings Service, server Server, fed *federated.Logins, o LoginOptions) *Logins {
	if o.CacheSize <= 0 {
		o.CacheSize = DefaultLoginCacheSize
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	var salt [32]byte
	_, _ = rand.Read(salt[:])
	return &Logins{
		settings: settings, server: server, federated: fed, now: o.Now, log: o.Log,
		cache: &loginCache{max: o.CacheSize, salt: salt, m: map[[32]byte]cachedLogin{}},
	}
}

// LoginTTL is how long an accepted password is remembered under settings
// c: session_validation_interval minutes when it is above 0, and
// DefaultLoginTTL otherwise [I].
func LoginTTL(c accessapi.CrowdConfig) time.Duration {
	if c.SessionValidationInterval > 0 {
		return time.Duration(c.SessionValidationInterval) * time.Minute
	}
	return DefaultLoginTTL
}

// Login implements authn.ExternalPasswords, outside any transaction: the
// settings snapshot's own transaction ends before Crowd is asked, and
// publication rechecks the revision under the guard afterwards. It answers
// authn.ErrNoDirectory while Crowd is disabled, kernel.ErrBadCredentials
// when Crowd refuses the password (counted toward the lock policy), and a
// *ServerError when Crowd cannot answer (counted nowhere, XR-10).
func (l *Logins) Login(ctx context.Context, name, password string) (authn.ExternalLogin, error) {
	snap, err := l.settings.Snapshot(ctx)
	if err != nil {
		return authn.ExternalLogin{}, err
	}
	if !snap.Settings.EnableIntegration {
		return authn.ExternalLogin{}, authn.ErrNoDirectory
	}
	name = model.FoldUsername(name)
	if password == "" {
		return authn.ExternalLogin{}, kernel.ErrBadCredentials
	}
	now := l.now()
	key := l.cache.key(name, password)
	if hit, ok := l.cache.get(key, now); ok {
		if hit.revision == snap.Revision {
			// Remembered: no Crowd call, and no groups, which leaves the
			// memberships as the fresh login published them.
			return l.publishable(ctx, snap, name, hit.email, nil, false)
		}
		// The settings changed since: the password is asked again.
		l.cache.drop(key)
	}
	u, err := l.server.Authenticate(ctx, snap, name, password)
	switch {
	case errors.Is(err, ErrRefused):
		return authn.ExternalLogin{}, kernel.ErrBadCredentials
	case err != nil:
		l.log.WarnContext(ctx, "Crowd login could not reach Crowd", "error", err.Error())
		return authn.ExternalLogin{}, fmt.Errorf("crowd: login: %w", err)
	case !u.Active:
		return authn.ExternalLogin{}, kernel.ErrBadCredentials
	}
	l.cache.put(key, cachedLogin{revision: snap.Revision, email: u.Email, expires: now.Add(LoginTTL(snap.Settings))})
	groups, err := l.server.Groups(ctx, snap, name)
	if err != nil {
		// The password was accepted: refusing it over its groups would turn
		// a Crowd hiccup into a lockout. The memberships stay as they are
		// until the next fresh login reads them.
		l.log.WarnContext(ctx, "Crowd login could not read the user's groups; memberships unchanged",
			"error", err.Error())
		return l.publishable(ctx, snap, name, u.Email, nil, false)
	}
	return l.publishable(ctx, snap, name, u.Email, groups, true)
}

// publishable builds the login ID-02's publication takes, checked against
// the provider's current settings; the name it answers is name.
func (l *Logins) publishable(
	ctx context.Context,
	snap Snapshot,
	name, email string,
	groups []string,
	groupsRead bool,
) (authn.ExternalLogin, error) {
	_, login, err := l.federated.Login(ctx, accessapi.ExternalAssertion{
		Provider: Ref, Username: name, Email: email, Groups: groups, GroupsRead: groupsRead,
		Revision: snap.Revision,
	})
	return login, err //nolint:wrapcheck // the federated core's sentinels
}

// cachedLogin is a remembered login: the settings revision that accepted
// it, and the email Crowd held then.
type cachedLogin struct {
	revision string
	email    string
	expires  time.Time
}

// loginCache copies ldap's: a bounded map whose keys are salted digests of
// the name and password, so the process holds no password and no digest
// another process could match.
type loginCache struct {
	mu   sync.Mutex
	max  int
	salt [32]byte
	m    map[[32]byte]cachedLogin
}

func (c *loginCache) key(name, password string) [32]byte {
	h := sha256.New()
	h.Write(c.salt[:])
	h.Write([]byte(name))
	h.Write([]byte{0})
	h.Write([]byte(password))
	var k [32]byte
	h.Sum(k[:0])
	return k
}

func (c *loginCache) get(k [32]byte, now time.Time) (cachedLogin, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	v, ok := c.m[k]
	if ok && !now.Before(v.expires) {
		delete(c.m, k)
		return cachedLogin{}, false
	}
	return v, ok
}

func (c *loginCache) drop(k [32]byte) {
	c.mu.Lock()
	delete(c.m, k)
	c.mu.Unlock()
}

func (c *loginCache) put(k [32]byte, v cachedLogin) {
	c.mu.Lock()
	defer c.mu.Unlock()
	// Full: drop arbitrary entries (map order is random); each costs its
	// owner one more Crowd call.
	for key := range c.m {
		if len(c.m) < c.max {
			break
		}
		delete(c.m, key)
	}
	c.m[k] = v
}
