package authn

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"runtime"
	"slices"
	"sync"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/access/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/settings"
	"github.com/weaveplatform/artifactweave/internal/platform/tx"
)

// Defaults for the zero Options fields.
const (
	// DefaultCacheSize bounds the verified-credentials cache. An entry is a
	// 32-byte key and an expiry, so the bound costs well under a megabyte.
	DefaultCacheSize = 10_000
	// DefaultCacheTTL is how long a verified password skips Argon2. The JFrog
	// CLI sends Basic credentials on every request, so without the cache a
	// large upload would pay 64 MiB and tens of milliseconds per call.
	DefaultCacheTTL = 5 * time.Minute
)

// FailureRecorder owns atomic counter/status and event persistence.
type FailureRecorder interface {
	RecordFailedLogin(ctx context.Context, name string, lockAt int) error
}

// Options configures NewAuthenticator.
type Options struct {
	// Failures records durable lock transitions. The application supplies it;
	// embedders without a composite store retain counter-only behavior.
	Failures FailureRecorder
	// CacheSize bounds how many verified passwords the cache holds; zero or
	// less means DefaultCacheSize.
	CacheSize int
	// CacheTTL is how long a verified password skips the hash; zero or less
	// means DefaultCacheTTL.
	CacheTTL time.Duration
	// Concurrency bounds the password hashes computed at once; zero means
	// GOMAXPROCS. Each costs the hash's memory parameter, so without a bound
	// a flood of wrong passwords could exhaust memory.
	Concurrency int
	// Now supplies the time; nil means time.Now.
	Now func() time.Time
	// Hash is the cost of the dummy hash checked for unknown users; the
	// zero value means the production parameters. Tests set tiny costs.
	Hash HashParams
	// Tokens verifies access and reference tokens; nil refuses every token.
	Tokens TokenVerifier
	// Groups names the groups new users join automatically, which the
	// transient user of a transient token joins (kernel.IdentityTransient);
	// nil means none.
	Groups port.GroupStore
	// APIRestrictions gates newly authenticated calls and Current rechecks.
	// Nil disables this policy for embedders; the application supplies it.
	APIRestrictions port.APIRestrictionStore
	// Directory checks passwords against the LDAP directories (directory.go);
	// nil checks the internal password alone.
	Directory Directory
	// External rechecks and publishes identities that SAML, OAuth, Crowd
	// and HTTP SSO providers asserted (external.go, access/core/federated);
	// nil accepts none.
	External External
	// ExternalPasswords checks passwords against password-checking
	// providers (Crowd) after the directories; nil asks none. It needs
	// External, which publishes what it accepts.
	ExternalPasswords ExternalPasswords
	// Tx and Guard are the transaction and administration guard a directory
	// login or an external sign-in is published in, the guard every LDAP
	// connection and provider settings write holds. Directory, External and
	// ExternalPasswords require both; External also requires Groups.
	Tx    tx.Runner
	Guard func(context.Context) error
	// MFA is mfa.enabled (research 44, XR-18 and XR-22): while it is on, a
	// password that verifies never authenticates a request by itself. Basic
	// with an internal, LDAP or Crowd password, and an encrypted password,
	// answer ErrMFARequired; only the approval page's and the enrolment
	// page's own sign-ins (WithApprovalLogin) go on to their code step.
	MFA bool
	// ProvisionedViaDirectory is scim.sign_in_provider naming ldap: the
	// LDAP directories are then the one provider that signs in a user SCIM
	// created who has never signed in (model.User.SignInPending), and that
	// sign-in clears the mark. False refuses such a user's directory login
	// (pending.go; P22 owner decisions 47 and 53). An external provider is
	// designated through External instead (ExternalLogin.Designated).
	ProvisionedViaDirectory bool
	// SCIMSignInProvider is scim.sign_in_provider as configured, or "". It
	// decides nothing: it is the designated attribute of the warning a
	// refused pending user logs, so an operator sees what the instance
	// expects beside what asked.
	SCIMSignInProvider string
	// Log takes that warning; nil means slog.Default().
	Log *slog.Logger
}

// Authenticator verifies credentials against the user store.
type Authenticator struct {
	failures FailureRecorder
	users    port.UserStore
	settings settings.SettingsStore
	now      func() time.Time
	cache    *verified
	slots    chan struct{}
	// dummy is checked for unknown users, so the time a wrong answer takes
	// does not tell which user names exist.
	dummy        []byte
	tokens       TokenVerifier
	groups       port.GroupStore
	restrictions port.APIRestrictionStore
	directory    Directory
	// externalIDs and externalPasswords are Options.External and
	// Options.ExternalPasswords; the method external is the directory
	// fallback Basic calls.
	externalIDs       External
	externalPasswords ExternalPasswords
	tx                tx.Runner
	guard             func(context.Context) error
	policy            policyCache
	// suspended holds the temporary login suspensions (suspension.go).
	suspended suspensions
	// mfa is Options.MFA.
	mfa bool
	// provisionedViaDirectory, signInProvider and log are
	// Options.ProvisionedViaDirectory, SCIMSignInProvider and Log.
	provisionedViaDirectory bool
	signInProvider          string
	log                     *slog.Logger
}

// NewAuthenticator returns an Authenticator over users and settings.
func NewAuthenticator(
	users port.UserStore,
	settings settings.SettingsStore,
	o Options,
) (*Authenticator, error) {
	if o.Directory != nil && (o.Tx == nil || o.Guard == nil) {
		return nil, errNoPublication
	}
	if (o.External != nil || o.ExternalPasswords != nil) &&
		(o.Tx == nil || o.Guard == nil || o.Groups == nil || o.External == nil) {
		return nil, errNoExternalPublication
	}
	var pw [16]byte
	_, _ = rand.Read(pw[:])
	dummy, err := HashPasswordWith(o.Hash, string(pw[:]))
	if err != nil {
		return nil, err
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.CacheSize <= 0 {
		o.CacheSize = DefaultCacheSize
	}
	if o.CacheTTL <= 0 {
		o.CacheTTL = DefaultCacheTTL
	}
	if o.Concurrency <= 0 {
		o.Concurrency = runtime.GOMAXPROCS(0)
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	return &Authenticator{
		users: users, settings: settings, failures: o.Failures, now: o.Now, dummy: dummy, tokens: o.Tokens,
		groups: o.Groups, restrictions: o.APIRestrictions, directory: o.Directory, tx: o.Tx, guard: o.Guard,
		externalIDs: o.External, externalPasswords: o.ExternalPasswords, mfa: o.MFA,
		provisionedViaDirectory: o.ProvisionedViaDirectory, signInProvider: o.SCIMSignInProvider, log: o.Log,
		cache: &verified{max: o.CacheSize, ttl: o.CacheTTL, m: map[[32]byte]time.Time{}},
		slots: make(chan struct{}, o.Concurrency),
	}, nil
}

// Basic verifies a user name and password. Wrong credentials, an unknown or
// disabled user, and a user without an internal password all answer
// kernel.ErrBadCredentials alike. While internal password login is switched
// off (BasicAuthEnabled), internal passwords verify nothing and only an
// enabled directory can accept the password; with none enabled, the login
// writes the switch back on and goes on (forceInternalPasswords), and only
// when it stays off does every password answer ErrBasicAuthDisabled.
// While the password encryption policy is required, a clear-text password
// outside a UI request (WithUIRequest) answers ErrClearTextPassword. A locked account
// answers kernel.ErrAccountLocked whatever the password. A correct but
// expired password answers kernel.ErrPasswordExpired with the principal,
// marked PasswordExpired.
// While the name is temporarily suspended after failed logins, every
// password answers ErrLoginSuspended (suspension.go).
//
// With Options.Directory, a password the internal one does not verify, or
// that a user without an internal password or an unknown name presents, is
// checked against the enabled LDAP connections and a login they accept is
// published (directory.go). A disabled or locked local user is refused
// before any directory is asked.
//
// The name is folded (model.FoldUsername) before anything else, so BOB logs
// in as bob, and a failed login as BOB counts toward bob's lock and
// suspension. RTFACT-29660 reports 7.55.13 counting TEST_user and test_user
// apart, against its own rule that user names are case-insensitive; that
// is not followed.
//
// While MFA is on (Options.MFA), a password that verifies answers
// ErrMFARequired unless ctx carries WithApprovalLogin. This is the one
// policy point every password source passes: the internal password, the
// LDAP directories and the password-checking providers (Crowd) alike, so a
// provider added later is covered without code of its own (decision 21).
// The refusal comes after the password verified, so a wrong password
// still answers 401 and discloses nothing, and it counts nothing (XR-22).
func (a *Authenticator) Basic(
	ctx context.Context,
	name, password string,
) (kernel.Principal, error) {
	p, err := a.basic(ctx, name, password)
	if a.mfa && !approvalLogin(ctx) && (err == nil || errors.Is(err, kernel.ErrPasswordExpired)) {
		// An expired password is refused too: its principal may change the
		// password, which is still a password alone acting.
		return kernel.Principal{}, ErrMFARequired
	}
	return p, err
}

// MFAEnabled reports Options.MFA, the switch the access module's MFA
// policy reads too, so the two never disagree.
func (a *Authenticator) MFAEnabled() bool { return a.mfa }

// basic is Basic before the MFA refusal.
func (a *Authenticator) basic(
	ctx context.Context,
	name, password string,
) (kernel.Principal, error) {
	name = model.FoldUsername(name)
	// A switch that cannot be read does not stop the check here: a correct
	// password then fails in accept, which needs the same settings, and a
	// wrong one still answers as a wrong password.
	internal := true
	if enabled, err := a.basicEnabled(ctx); err == nil && !enabled {
		// The switch turns internal passwords off, not a directory's or a
		// provider's: 7.x turns it off by default when LDAP or an SSO
		// provider is enabled, and their users go on signing in.
		if a.externalEnabled(ctx) {
			internal = false
		} else if on, _ := a.forceInternalPasswords(ctx); !on {
			// The switch is still off: either a directory was enabled
			// meanwhile, which the next login asks, or none can be known
			// absent, and no password can verify.
			return kernel.Principal{}, ErrBasicAuthDisabled
		}
	}
	if p, err := a.encryption(ctx); err == nil && p == accessapi.EncryptionRequired && !uiRequest(ctx) {
		// Refused before the user is read: nothing about the name or the
		// password is learned, and nothing is counted.
		return kernel.Principal{}, ErrClearTextPassword
	}
	now := a.now()
	u, err := a.users.Get(ctx, name)
	switch {
	case err == nil && u.Status == model.UserLocked:
		// Before the suspension and the password, the order Artifactory
		// checks them in (decision 0005): the answer is the same whatever
		// password came, so it tells nothing about the password, and it
		// costs no hash. It is no failed login, so nothing is counted.
		return kernel.Principal{}, kernel.ErrAccountLocked
	case err != nil && !errors.Is(err, kernel.ErrNotFound):
		return kernel.Principal{}, fmt.Errorf("auth: user %s: %w", name, err)
	}
	// Before any password is hashed, and whether or not the name exists: a
	// suspended name answers at once and alike, so neither the answer nor
	// the time it takes tells the right password from a wrong one.
	if set, ok := a.suspension(ctx); ok && suspensionOn(set) {
		if wait := a.suspended.remaining(name, now); wait > 0 {
			return kernel.Principal{}, suspendedFor(wait)
		}
	}
	if err != nil {
		return a.external(ctx, name, password, now, nil)
	}
	if u.Status != "" && u.Status != model.UserEnabled {
		return a.refuse(ctx, name, now)
	}
	if !internal || len(u.PasswordHash) == 0 || u.InternalPasswordDisabled {
		return a.external(ctx, name, password, now, &u)
	}
	key := cacheKey(u.PasswordHash, password)
	if a.cache.has(key, now) {
		a.suspended.forget(name)
		return a.accept(ctx, u, now, false)
	}
	ok, err := a.check(ctx, u.PasswordHash, password)
	switch {
	case errors.Is(err, ErrHashFormat), err == nil && !ok:
		// The internal password is checked first: JFrog asks the directory
		// first and falls back to it, and either order accepts the same
		// passwords as the same user, but this one keeps a local
		// administrator's login off the directory's network path, so an
		// unreachable directory never delays it.
		p, outcome, err := a.viaDirectory(ctx, name, password, now, true)
		switch outcome {
		case directoryAccepted:
			return p, err
		case directoryUnavailable:
			// The password may be the directory's, so nothing is counted.
			return kernel.Principal{}, kernel.ErrBadCredentials
		}
		a.recordFailure(ctx, u.Name)
		return a.refuse(ctx, name, now)
	case err != nil:
		return kernel.Principal{}, err
	}
	a.cache.add(key, now)
	a.suspended.forget(name)
	return a.accept(ctx, u, now, true)
}

// external checks a password that no internal password can verify, for an
// unknown name (u nil) or a user without a usable internal password, against
// the directories. With none enabled, an unknown name costs the dummy hash,
// so the time a refusal takes does not tell which names exist.
func (a *Authenticator) external(
	ctx context.Context,
	name, password string,
	now time.Time,
	u *model.User,
) (kernel.Principal, error) {
	p, outcome, err := a.viaDirectory(ctx, name, password, now, u != nil)
	switch outcome {
	case directoryAccepted:
		return p, err
	case noDirectory:
		if u == nil {
			_, _ = a.check(ctx, a.dummy, password)
		}
	case directoryRefused:
		if u != nil {
			a.recordFailure(ctx, u.Name)
		}
	case directoryUnavailable:
		// Neither the lock policy nor the suspension counts a login no
		// directory could answer, so an outage locks nobody out.
		return kernel.Principal{}, kernel.ErrBadCredentials
	}
	return a.refuse(ctx, name, now)
}

// refuse answers credentials that did not verify, counting them toward the
// name's temporary suspension whether or not the user exists, so that a
// suspension tells nothing about which names do.
func (a *Authenticator) refuse(
	ctx context.Context,
	name string,
	now time.Time,
) (kernel.Principal, error) {
	if set, ok := a.suspension(ctx); ok {
		a.suspended.fail(name, now, set)
	}
	return kernel.Principal{}, kernel.ErrBadCredentials
}

// AnonymousAllowed reports whether requests without credentials act as the
// anonymous user. The setting is a JSON boolean; unset means off, as in
// Artifactory.
func (a *Authenticator) AnonymousAllowed(ctx context.Context) (bool, error) {
	var on bool
	err := a.settings.Get(ctx, settings.SettingAnonymousAccess, &on)
	if errors.Is(err, kernel.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("auth: anonymous access setting: %w", err)
	}
	return on, nil
}

func (a *Authenticator) check(ctx context.Context, stored []byte, password string) (bool, error) {
	select {
	case a.slots <- struct{}{}:
	case <-ctx.Done():
		return false, fmt.Errorf("auth: waiting to verify a password: %w", ctx.Err())
	}
	defer func() { <-a.slots }()
	return CheckPassword(stored, password)
}

// principalOf is the principal of u's verified password.
func principalOf(u model.User) kernel.Principal {
	return kernel.Principal{
		Name: u.Name, Admin: u.Admin, Groups: slices.Clone(u.Groups), Password: true,
		PasswordRevision: sha256.Sum256(u.PasswordHash), Realm: u.Realm,
	}
}

// cacheKey binds a verified password to the stored hash it matched, so a
// password change (a new hash and salt) misses the cache by construction.
func cacheKey(stored []byte, password string) [32]byte {
	h := sha256.New()
	h.Write(stored)
	h.Write([]byte{0})
	h.Write([]byte(password))
	var k [32]byte
	h.Sum(k[:0])
	return k
}

// verified is a bounded set of recently verified credentials with expiry.
type verified struct {
	mu  sync.Mutex
	max int
	ttl time.Duration
	m   map[[32]byte]time.Time
}

func (c *verified) has(k [32]byte, now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	exp, ok := c.m[k]
	if ok && !now.Before(exp) {
		delete(c.m, k)
		ok = false
	}
	return ok
}

func (c *verified) add(k [32]byte, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.m) >= c.max {
		for key, exp := range c.m {
			if !now.Before(exp) {
				delete(c.m, key)
			}
		}
		// Still full: drop arbitrary entries (map order is random). They
		// only cost their owners one more hash.
		for key := range c.m {
			if len(c.m) < c.max {
				break
			}
			delete(c.m, key)
		}
	}
	c.m[k] = now.Add(c.ttl)
}
