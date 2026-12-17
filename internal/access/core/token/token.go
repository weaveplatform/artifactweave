package token

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/authn"
	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/access/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/instance"
	"github.com/weaveplatform/artifactweave/internal/platform/settings"
	"github.com/weaveplatform/artifactweave/internal/platform/tx"
)

var (
	// ErrInvalidRequest reports an issue request the service refuses.
	ErrInvalidRequest = errors.New("token: invalid token request")
	// ErrNeverExpiresAdminOnly refuses a token that never expires to a
	// caller who is not an administrator. It wraps ErrInvalidRequest, which
	// the OIDC exchange answers 400; the token API tests for it first and
	// answers 403, as createtoken documents a refused expires_in.
	ErrNeverExpiresAdminOnly = fmt.Errorf(
		"%w: only an administrator may issue a token that never expires",
		ErrInvalidRequest,
	)
	// ErrRefreshOtherUser refuses a refresh token of another user than the
	// one refreshing: "The authenticated user must match the user of the
	// access token being refreshed" (createtoken.json, which answers 403).
	ErrRefreshOtherUser = errors.New("token: the refresh token belongs to another user")

	errMalformed = fmt.Errorf("%w: malformed", authn.ErrInvalidToken)
	errBadKey    = errors.New("token: bad signing key")
)

const (
	// DefaultAudience is the audience Access gives a token issued without one.
	DefaultAudience = "*@*"
	// touchEvery bounds how often verification writes LastUsed, so a busy
	// CLI does not turn every request into a write.
	touchEvery = time.Minute
	alphanum   = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
)

// Options configures New. Zero values mean the defaults.
type Options struct {
	// Now supplies the time; nil means time.Now.
	Now func() time.Time
	// KeyBits is the RSA key size; zero means DefaultKeyBits. Only tests set
	// it, to keep key generation cheap.
	KeyBits int
}

// Store is what the service needs from persistence: the instance identity
// its issuer names, the settings that hold token.default_expiry and the
// signing key state, the token records and signing keys, the API
// restrictions that issuance and refresh check, and the unit of work a
// refresh runs in. The metadata store satisfies it, so the composition root
// passes its store as it is.
type Store interface {
	tx.Runner
	// Instance holds the instance identity, whose id the issuer names.
	Instance() instance.InstanceStore
	// Settings holds token.default_expiry and the signing key state.
	Settings() settings.SettingsStore
	// Tokens holds the token records, which keep digests of the tokens,
	// never the tokens themselves.
	Tokens() port.TokenStore
	// Keys holds the signing keys.
	Keys() port.KeyStore
	// APIRestrictions holds the API restrictions that issuance and refresh
	// check.
	APIRestrictions() port.APIRestrictionStore
	// Projects binds project-scoped tokens to the lifetime they were issued for.
	Projects() port.ProjectStore
}

// Service issues and verifies tokens over a store.
type Service struct {
	st     Store
	now    func() time.Time
	bits   int
	issuer string
	// previous is the issuer of the instance this one was cloned from
	// (instance.InstanceIdentity.ClonedFrom), "" when it is no clone.
	previous string

	// mu guards keys and the load sequence numbers, and is never held
	// across a store call: Issue takes it inside transactions that hold a
	// pool connection and the project authority guard, so a holder waiting
	// for a connection of a bounded pool would stall every such
	// transaction, and them it (#2061).
	mu   sync.Mutex
	keys keyset
	// loads numbers each load as it starts, and installed is the number
	// of the load whose keys are in keys, so a load that started earlier
	// never replaces the keys of one that started later.
	loads, installed uint64

	// rotateMu keeps two rotations from retiring each other's new key.
	// Only Rotate takes it, never inside a transaction.
	rotateMu sync.Mutex

	// hooksMu guards rotated, the OnRotate callbacks; apart from mu so a
	// callback that verifies or issues a token cannot deadlock a rotation.
	hooksMu sync.Mutex
	rotated []func(context.Context)

	// gate is the token gate SetGate registered (HOOK-08); nil proceeds.
	gate atomic.Pointer[gateBox]
}

// New returns a Service. The instance identity must exist: the issuer is
// jfac@<the instance's id>. The first signing key is created when there is
// none.
func New(ctx context.Context, st Store, o Options) (*Service, error) {
	id, err := st.Instance().Get(ctx)
	if err != nil {
		return nil, fmt.Errorf("token: instance identity: %w", err)
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	s := &Service{
		st: st, now: o.Now, bits: cmp.Or(o.KeyBits, DefaultKeyBits),
		issuer: "jfac@" + strings.TrimPrefix(id.InstanceID, "jfrt@"),
	}
	if id.ClonedFrom != "" {
		s.previous = "jfac@" + strings.TrimPrefix(id.ClonedFrom, "jfrt@")
	}
	if err := s.reload(ctx); err != nil {
		return nil, err
	}
	if s.current().active == "" {
		if err := s.createKey(ctx); err != nil {
			return nil, err
		}
		if err := s.reload(ctx); err != nil {
			return nil, err
		}
	}
	return s, nil
}

// Issuer is this instance's Access service id, the iss of its tokens.
func (s *Service) Issuer() string { return s.issuer }

// Subjects returns the subjects a token of the user name may carry here:
// this issuer's and, on a clone, the issuer's of the instance it was cloned
// from. A clone keeps the tokens issued before its backup, whose stored
// subjects still name the original's issuer, and their owners still list
// and revoke them (CLONE-01).
func (s *Service) Subjects(name string) []string {
	if s.previous == "" {
		return []string{s.issuer + "/users/" + name}
	}
	return []string{s.issuer + "/users/" + name, s.previous + "/users/" + name}
}

// reload reads the keys from the store without holding mu, and installs
// them unless a load that started later already has.
func (s *Service) reload(ctx context.Context) error {
	s.mu.Lock()
	s.loads++
	seq := s.loads
	s.mu.Unlock()
	ks, err := s.load(ctx)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if seq > s.installed {
		s.keys, s.installed = ks, seq
	}
	return nil
}

// current is the installed keyset.
func (s *Service) current() keyset {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.keys
}

// Request asks for a token for a user.
type Request struct {
	// Username names the token's user, the subject's last part; it may not
	// be empty or contain a slash.
	Username string
	// Scope defaults to applied-permissions/user.
	Scope kernel.Scope
	// ExpiresIn defaults to token.default_expiry (model.DefaultTokenExpiry
	// when unset); zero means never and needs ByAdmin.
	ExpiresIn *time.Duration
	// Refreshable also issues a refresh token, and makes the token
	// revocable.
	Refreshable bool
	// ForceRevocable makes the token revocable whatever its lifetime;
	// without it, one that expires within model.DefaultRevocableThreshold
	// and is not refreshable is not revocable (model.Revocable).
	ForceRevocable bool
	// Audience defaults to DefaultAudience.
	Audience string
	// Description is stored with the token and returned with it.
	Description string
	// ProjectKey is stored with the token: the project it was issued for,
	// empty for none.
	ProjectKey string
	// IncludeReference also issues a reference token.
	IncludeReference bool
	// ByAdmin is whether the caller is an administrator.
	ByAdmin bool
	// Purpose marks a token its user holds at most one of
	// (model.TokenPurposeEncryptedPassword). Such a token always has a
	// reference token, and keeps it sealed so it can be shown again.
	Purpose string
	// Identity is how the token's subject resolves to a user. An OIDC token
	// exchange, and an administrator minting for a name that is no stored
	// user, issue a token for a user who need not be stored.
	Identity kernel.TokenIdentity
	// NotAfter, when set, is the latest the token may expire; a longer or
	// unending lifetime is cut to it. A transient user's token for itself
	// sets it to the expiry of the token that minted it: the user exists
	// only through that token, so a token outliving it would outlast the
	// 24 hours an OIDC mapping allows.
	NotAfter time.Time
}

// Issued is a new token and its secrets, which are never stored and so
// cannot be shown again.
type Issued struct {
	// Record is what was stored: the token's id, subject, scope, lifetime
	// and digests.
	Record model.Token
	// AccessToken is the signed JWT.
	AccessToken string
	// RefreshToken is set when the request asked for a refreshable token.
	RefreshToken string
	// ReferenceToken is set when the request asked for one or gave a
	// purpose.
	ReferenceToken string
	// ExpiresIn is the lifetime in seconds; zero means never.
	ExpiresIn int64
}

// Issue creates a token.
func (s *Service) Issue(ctx context.Context, r Request) (Issued, error) {
	if r.Username == "" || strings.Contains(r.Username, "/") {
		return Issued{}, fmt.Errorf("%w: a user name is required", ErrInvalidRequest)
	}
	// OIDC and refresh grants authenticate their own credential, so they do
	// not necessarily arrive through the request's principal middleware.
	if err := authn.CheckAPIRestriction(
		ctx,
		s.st.APIRestrictions(),
		r.Username,
		s.now(),
	); err != nil {
		return Issued{}, fmt.Errorf("token: restricted issuance: %w", err)
	}
	expiresIn, err := s.expiresIn(ctx, r.ExpiresIn)
	if err != nil {
		return Issued{}, err
	}
	if expiresIn == 0 && !r.ByAdmin {
		return Issued{}, ErrNeverExpiresAdminOnly
	}
	scope := r.Scope
	if len(scope.Entries) == 0 {
		scope = kernel.UserScope()
	}
	// Seconds: the claims carry whole seconds, and the record matches them.
	now := s.now().Truncate(time.Second)
	if !r.NotAfter.IsZero() {
		left := r.NotAfter.Sub(now).Truncate(time.Second)
		if left <= 0 {
			return Issued{}, fmt.Errorf("%w: the token would expire at once", ErrInvalidRequest)
		}
		if expiresIn == 0 || expiresIn > left {
			expiresIn = left
		}
	}
	rec := model.Token{
		ID:          newUUID(),
		Subject:     s.issuer + "/users/" + r.Username,
		Scope:       scope,
		Audience:    cmp.Or(r.Audience, DefaultAudience),
		Description: r.Description,
		ProjectKey:  r.ProjectKey,
		IssuedAt:    now,
		Refreshable: r.Refreshable,
		Revocable: model.Revocable(
			expiresIn, model.DefaultRevocableThreshold, r.ForceRevocable, r.Refreshable,
		),
		Purpose:  r.Purpose,
		Identity: r.Identity,
	}
	if expiresIn > 0 {
		rec.ExpiresAt = now.Add(expiresIn)
	}
	// After every check that could refuse the request and before anything
	// is signed or written, so a worker sees the token as it would be
	// stored and a refusal leaves nothing behind.
	if err := s.gateCreate(ctx, r, rec, expiresIn); err != nil {
		return Issued{}, err
	}
	out := Issued{Record: rec, ExpiresIn: int64(expiresIn / time.Second)}
	keys := s.current()
	c := claims{
		Ver: "2", Sub: rec.Subject, Scp: scope.String(), Aud: rec.Audience, Iss: s.issuer,
		Iat: now.Unix(), Jti: rec.ID,
	}
	if !rec.ExpiresAt.IsZero() {
		c.Exp = rec.ExpiresAt.Unix()
	}
	if out.AccessToken, err = sign(keys.priv, keys.active, c); err != nil {
		return Issued{}, err
	}
	rec.AccessDigest = digest(out.AccessToken)
	if r.Refreshable {
		out.RefreshToken = newUUID()
		rec.RefreshDigest = digest(out.RefreshToken)
	}
	if r.IncludeReference || r.Purpose != "" {
		out.ReferenceToken = newReference()
		rec.ReferenceDigest = digest(out.ReferenceToken)
	}
	if r.Purpose != "" {
		rec.Secret = out.ReferenceToken
	}
	if err := s.storeIssued(ctx, &rec); err != nil {
		return Issued{}, fmt.Errorf("token: store: %w", err)
	}
	out.Record = rec
	return out, nil
}

// RegistryRequest asks for a registry token (decision 0005).
type RegistryRequest struct {
	// Username names the token's user, as Request's does.
	Username string
	// ExpiresIn is the lifetime; it must be positive, and at most
	// accessapi.RegistryTokenExpiry.
	ExpiresIn time.Duration
	// Access is what the token grants, which its registry claim carries.
	Access kernel.RegistryAccess
	// Scope is the scope of the credential that obtained the token, which
	// the token keeps so it never acts more broadly; it defaults to
	// applied-permissions/user, a password's.
	Scope kernel.Scope
	// Identity is that credential's identity when it came from an OIDC
	// exchange, so the token resolves to the same transient or synthetic
	// user it does.
	Identity kernel.TokenIdentity
	// Parent is the id of the stored token that obtained it, empty for a
	// password or anonymous caller. The token is refused once the parent is
	// revoked.
	Parent string
}

// IssueRegistry signs a registry token: an access token with the user's
// applied permissions whose registry claim carries what it grants. Nothing
// stores it, as Artifactory stores no token below its persistence
// threshold, so it cannot be listed or revoked; its short life, the
// grants and the user's current permissions bound it instead (Verify).
func (s *Service) IssueRegistry(_ context.Context, r RegistryRequest) (Issued, error) {
	if r.Username == "" || strings.Contains(r.Username, "/") {
		return Issued{}, fmt.Errorf("%w: a user name is required", ErrInvalidRequest)
	}
	if r.ExpiresIn <= 0 || r.ExpiresIn > accessapi.RegistryTokenExpiry {
		return Issued{}, fmt.Errorf("%w: a registry token lives at most %s",
			ErrInvalidRequest, accessapi.RegistryTokenExpiry)
	}
	if !knownIdentity(r.Identity) {
		return Issued{}, fmt.Errorf("%w: unknown identity %q", ErrInvalidRequest, r.Identity)
	}
	now := s.now().Truncate(time.Second)
	access := r.Access
	if access.Grants == nil {
		// An empty list, not null, in the claim, as the Docker token
		// specification writes it.
		access.Grants = []kernel.RegistryGrant{}
	}
	scope := r.Scope
	if len(scope.Entries) == 0 {
		scope = kernel.UserScope()
	}
	rec := model.Token{
		ID:        newUUID(),
		Subject:   s.issuer + "/users/" + r.Username,
		Scope:     scope,
		Audience:  DefaultAudience,
		IssuedAt:  now,
		ExpiresAt: now.Add(r.ExpiresIn),
		Identity:  r.Identity,
		Registry:  &access,
		Parent:    r.Parent,
	}
	keys := s.current()
	raw, err := sign(keys.priv, keys.active, claims{
		Ver: "2", Sub: rec.Subject, Scp: rec.Scope.String(), Aud: rec.Audience, Iss: s.issuer,
		Iat: now.Unix(), Exp: rec.ExpiresAt.Unix(), Jti: rec.ID, Registry: &access,
		Idn: r.Identity, Ptk: r.Parent,
	})
	if err != nil {
		return Issued{}, err
	}
	return Issued{Record: rec, AccessToken: raw, ExpiresIn: int64(r.ExpiresIn / time.Second)}, nil
}

// expiresIn resolves a requested lifetime.
func (s *Service) expiresIn(ctx context.Context, req *time.Duration) (time.Duration, error) {
	if req != nil {
		if *req < 0 {
			return 0, fmt.Errorf("%w: expires_in must not be negative", ErrInvalidRequest)
		}
		return *req, nil
	}
	// token.default_expiry is whole seconds, as the Access configuration
	// API carries it.
	var secs int64
	err := s.st.Settings().Get(ctx, settings.SettingDefaultTokenExpiry, &secs)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		return model.DefaultTokenExpiry, nil
	case err != nil:
		return 0, fmt.Errorf("token: default expiry: %w", err)
	case secs < 0:
		return model.DefaultTokenExpiry, nil
	}
	return time.Duration(secs) * time.Second, nil
}

// Verify resolves an access token (a JWT) or a reference token to its
// record. A token that is malformed, badly signed, signed by an unknown or
// retired key, expired, or revoked (no record) fails with an error wrapping
// authn.ErrInvalidToken.
func (s *Service) Verify(ctx context.Context, raw string) (model.Token, error) {
	var rec model.Token
	var err error
	if accessapi.IsReferenceToken(raw) {
		rec, err = s.byDigest(ctx, port.DigestReference, raw)
	} else {
		rec, err = s.verifyJWT(ctx, raw, false)
	}
	if err != nil {
		return model.Token{}, err
	}
	if err := s.currentProjects(ctx, rec); err != nil {
		return model.Token{}, err
	}
	now := s.now()
	if rec.Expired(now) {
		return model.Token{}, fmt.Errorf("%w: expired", authn.ErrInvalidToken)
	}
	if rec.Registry == nil && now.Sub(rec.LastUsed) >= touchEvery {
		// Best effort: a failed write must not fail the request.
		_ = s.st.Tokens().Touch(ctx, rec.ID, now)
	}
	return rec, nil
}

// VerifyExpired resolves an access token (a JWT) as Verify does, but
// accepts one whose only fault is its expiry. Signature, key, revocation and
// subject are all still checked; a reference token always fails. It serves
// only the refresh grant, which the JFrog CLI sends with the access token it
// is replacing, by then often expired. The record outlives its expiry for
// accessapi.DefaultRefreshGrace (the gc keeps it), which bounds how long after
// expiry this succeeds.
func (s *Service) VerifyExpired(ctx context.Context, raw string) (model.Token, error) {
	if accessapi.IsReferenceToken(raw) {
		return model.Token{}, fmt.Errorf("%w: not an access token", authn.ErrInvalidToken)
	}
	rec, err := s.verifyJWT(ctx, raw, true)
	if err != nil {
		return model.Token{}, err
	}
	if err := s.currentProjects(ctx, rec); err != nil {
		return model.Token{}, err
	}
	return rec, nil
}

func (s *Service) verifyJWT(
	ctx context.Context,
	raw string,
	allowExpired bool,
) (model.Token, error) {
	p, err := parse(raw)
	if err != nil {
		return model.Token{}, err
	}
	if p.header.Alg != algRS256 {
		return model.Token{}, fmt.Errorf("%w: algorithm %q", authn.ErrInvalidToken, p.header.Alg)
	}
	var c claims
	if err := json.Unmarshal(p.payload, &c); err != nil {
		return model.Token{}, errMalformed
	}
	// The claims are not trusted yet: iss only chooses which peer's key
	// must have signed them, which the signature check then holds.
	key, origin, err := s.verifyingKey(ctx, p.header.Kid, c.Iss)
	if err != nil {
		return model.Token{}, err
	}
	if !p.verify(key) {
		return model.Token{}, fmt.Errorf("%w: signature", authn.ErrInvalidToken)
	}
	if !allowExpired && c.Exp != 0 && !s.now().Before(time.Unix(c.Exp, 0)) {
		return model.Token{}, fmt.Errorf("%w: expired", authn.ErrInvalidToken)
	}
	if c.Registry != nil {
		if origin != "" {
			// A registry token has no record, and a peer key verifies only
			// tokens whose record came from that peer.
			return model.Token{}, fmt.Errorf("%w: a peer's registry token", authn.ErrInvalidToken)
		}
		return s.registryRecord(ctx, c, allowExpired)
	}
	rec, err := s.st.Tokens().Get(ctx, c.Jti)
	if errors.Is(err, kernel.ErrNotFound) {
		return model.Token{}, fmt.Errorf("%w: revoked", authn.ErrInvalidToken)
	}
	if err != nil {
		return model.Token{}, fmt.Errorf("token: %w", err)
	}
	if rec.Subject != c.Sub {
		return model.Token{}, fmt.Errorf("%w: subject", authn.ErrInvalidToken)
	}
	// Both ways: a peer key never vouches for a record issued here or by
	// another peer, and this instance's keys never vouch for a peer's.
	if rec.Origin != origin {
		return model.Token{}, fmt.Errorf("%w: origin", authn.ErrInvalidToken)
	}
	return rec, nil
}

// verifyingKey returns the key that must have signed a JWT with kid and
// issuer iss, and the instance that key came from: "" for this instance's
// own keys, otherwise the peer whose imported key it is.
func (s *Service) verifyingKey(ctx context.Context, kid, iss string) (*rsa.PublicKey, string, error) {
	key, err := s.publicKey(ctx, kid)
	if err == nil || !errors.Is(err, authn.ErrInvalidToken) {
		return key, "", err
	}
	peer := peerOfIssuer(iss)
	if peer == "" || iss == s.issuer {
		return nil, "", err
	}
	key, err = s.peerKey(ctx, peer, kid)
	if err != nil {
		return nil, "", err
	}
	return key, peer, nil
}

// registryRecord is the record a verified registry token stands for: no
// store holds one, but the token it descends from must still be stored,
// so revoking that token revokes this one.
func (s *Service) registryRecord(
	ctx context.Context,
	c claims,
	allowExpired bool,
) (model.Token, error) {
	rec, err := registryClaims(c, allowExpired)
	if err != nil || rec.Parent == "" {
		return rec, err
	}
	parent, err := s.st.Tokens().Get(ctx, rec.Parent)
	if errors.Is(err, kernel.ErrNotFound) {
		return model.Token{}, fmt.Errorf("%w: its parent token was revoked", authn.ErrInvalidToken)
	}
	if err != nil {
		return model.Token{}, fmt.Errorf("token: parent of a registry token: %w", err)
	}
	if parent.Expired(s.now()) || parent.Subject != rec.Subject ||
		parent.Scope.String() != rec.Scope.String() || parent.Identity != rec.Identity {
		return model.Token{}, fmt.Errorf("%w: its parent token changed", authn.ErrInvalidToken)
	}
	rec.ProjectKey, rec.ProjectIncarnations = parent.ProjectKey, maps.Clone(parent.ProjectIncarnations)
	return rec, nil
}

// registryClaims is the record a registry token's claims describe. A
// registry token never refreshes, and one without an expiry was not issued
// here.
func registryClaims(c claims, allowExpired bool) (model.Token, error) {
	if allowExpired || c.Exp == 0 {
		return model.Token{}, fmt.Errorf("%w: registry token", authn.ErrInvalidToken)
	}
	scope, err := kernel.ParseScope(c.Scp)
	if err != nil || !knownIdentity(c.Idn) {
		return model.Token{}, errMalformed
	}
	return model.Token{
		ID: c.Jti, Subject: c.Sub, Scope: scope, Audience: c.Aud,
		IssuedAt: time.Unix(c.Iat, 0), ExpiresAt: time.Unix(c.Exp, 0), Registry: c.Registry,
		Identity: c.Idn, Parent: c.Ptk,
	}, nil
}

// knownIdentity reports whether id is a stored user's or one an OIDC
// exchange issues.
func knownIdentity(id kernel.TokenIdentity) bool {
	return id == kernel.IdentityStored || id == kernel.IdentityTransient ||
		id == kernel.IdentitySynthetic
}

// publicKey returns the key with kid, reloading once when it is unknown,
// because another instance may have rotated.
func (s *Service) publicKey(ctx context.Context, kid string) (*rsa.PublicKey, error) {
	if k, ok := s.current().public[kid]; ok {
		return k, nil
	}
	if err := s.reload(ctx); err != nil {
		return nil, err
	}
	if k, ok := s.current().public[kid]; ok {
		return k, nil
	}
	return nil, fmt.Errorf("%w: unknown key", authn.ErrInvalidToken)
}

func (s *Service) byDigest(
	ctx context.Context,
	kind port.DigestKind,
	raw string,
) (model.Token, error) {
	rec, err := s.st.Tokens().ByDigest(ctx, kind, digest(raw))
	if errors.Is(err, kernel.ErrNotFound) {
		return model.Token{}, fmt.Errorf("%w: unknown token", authn.ErrInvalidToken)
	}
	if err != nil {
		return model.Token{}, fmt.Errorf("token: %w", err)
	}
	return rec, nil
}

// Refresh exchanges a refresh token for a new token with the same subject,
// scope, lifetime and options, and revokes the old one. A refresh token
// stays usable for accessapi.DefaultRefreshGrace after its token expires.
func (s *Service) Refresh(ctx context.Context, refreshToken string) (Issued, error) {
	return s.RefreshAs(ctx, refreshToken, RefreshCheck{})
}

// RefreshCheck is what a refresh must match beyond a valid refresh token.
type RefreshCheck struct {
	// Username, when set, must be the refreshed token's user, in any case,
	// or the refresh fails with ErrRefreshOtherUser.
	Username string
	// TokenID, when set, must be the refreshed token's id, or the refresh
	// fails as an invalid refresh token: the caller presented that token as
	// its credential, and it must not vouch for refreshing another.
	TokenID string
}

// RefreshAs is Refresh for a refresh token that must pass c. The user is
// checked before the token, so another user's refresh token is
// ErrRefreshOtherUser whichever token the caller presented.
func (s *Service) RefreshAs(
	ctx context.Context,
	refreshToken string,
	c RefreshCheck,
) (Issued, error) {
	var out Issued
	// A refresh creates a token, so BEFORE_CREATE_TOKEN gates it [I],
	// outside the transaction that swaps the old token for the new.
	err := s.GateCreates(ctx, func(ctx context.Context) error {
		return s.st.Tx(ctx, func(ctx context.Context) error {
			var err error
			out, err = s.refreshTx(ctx, refreshToken, c)
			return err
		})
	})
	if err != nil {
		return Issued{}, fmt.Errorf("token: refresh: %w", err)
	}
	return out, nil
}

// refreshTx is RefreshAs's transaction: it checks the refresh token,
// revokes the token it belongs to and issues the new one. The old token's
// revocation is the refresh's own, so BEFORE_REVOKE_TOKEN does not gate
// it.
func (s *Service) refreshTx(ctx context.Context, refreshToken string, c RefreshCheck) (Issued, error) {
	if err := s.st.Projects().Guard(ctx); err != nil {
		return Issued{}, fmt.Errorf("token: guard refresh: %w", err)
	}
	old, err := s.byDigest(ctx, port.DigestRefresh, refreshToken)
	if err != nil {
		return Issued{}, err
	}
	if err := s.currentProjects(ctx, old); err != nil {
		return Issued{}, err
	}
	if !old.ExpiresAt.IsZero() &&
		!s.now().Before(old.ExpiresAt.Add(accessapi.DefaultRefreshGrace)) {
		return Issued{}, fmt.Errorf("%w: refresh token expired", authn.ErrInvalidToken)
	}
	sub, err := model.ParseSubject(old.Subject)
	if err != nil {
		return Issued{}, fmt.Errorf("%w: %w", authn.ErrInvalidToken, err)
	}
	if c.Username != "" && !model.SameUsername(sub.Name, c.Username) {
		return Issued{}, ErrRefreshOtherUser
	}
	if c.TokenID != "" && old.ID != c.TokenID {
		return Issued{}, fmt.Errorf("%w: refresh token of another token", authn.ErrInvalidToken)
	}
	if err := authn.CheckAPIRestriction(
		ctx,
		s.st.APIRestrictions(),
		sub.Name,
		s.now(),
	); err != nil {
		return Issued{}, fmt.Errorf("token: restricted refresh: %w", err)
	}
	var lifetime time.Duration
	if !old.ExpiresAt.IsZero() {
		lifetime = old.ExpiresAt.Sub(old.IssuedAt)
	}
	if err := s.st.Tokens().Delete(ctx, old.ID); err != nil {
		return Issued{}, fmt.Errorf("token: revoke: %w", err)
	}
	return s.Issue(ctx, Request{
		Username: sub.Name, Scope: old.Scope, ExpiresIn: &lifetime, Refreshable: true,
		ForceRevocable: old.Revocable, Audience: old.Audience, Description: old.Description,
		ProjectKey: old.ProjectKey, IncludeReference: len(old.ReferenceDigest) > 0,
		// The lifetime was allowed when the token was first issued.
		ByAdmin: true,
		// A transient user's token stays one: as a stored user's, the
		// refreshed token would answer 401 for want of a user record.
		Identity: old.Identity,
	})
}

// EncryptedPassword returns the user's encrypted password: the reference
// token of their model.TokenPurposeEncryptedPassword token, which never
// expires. A user holds at most one, created on first use and shown again
// after, so every client given it keeps working until the password changes
// and the identity service revokes it.
func (s *Service) EncryptedPassword(ctx context.Context, username string) (string, error) {
	if secret, err := s.encryptedPassword(ctx, username); err != nil || secret != "" {
		return secret, err
	}
	never := time.Duration(0)
	// The encrypted password stands in for the user's password, which no
	// worker gates either [I].
	issued, err := s.Issue(accessapi.WithoutTokenGate(ctx), Request{
		Username: username, ExpiresIn: &never, ForceRevocable: true,
		Description: "encrypted password", Purpose: model.TokenPurposeEncryptedPassword,
		// Never expiring is otherwise admin only; this token stands in for
		// the user's own password, which does not expire either.
		ByAdmin: true,
	})
	if errors.Is(err, kernel.ErrConflict) {
		// A concurrent first use created it: answer with that one, so both
		// callers hold the same value.
		secret, rerr := s.encryptedPassword(ctx, username)
		if rerr != nil || secret != "" {
			return secret, rerr
		}
	}
	if err != nil {
		return "", fmt.Errorf("token: encrypted password: %w", err)
	}
	return issued.ReferenceToken, nil
}

// encryptedPassword returns the user's stored encrypted password, or "".
func (s *Service) encryptedPassword(ctx context.Context, username string) (string, error) {
	ts, _, err := s.st.Tokens().List(ctx, port.TokenFilter{
		Subject: s.issuer + "/users/" + username, Purpose: model.TokenPurposeEncryptedPassword,
	}, kernel.Page{})
	if err != nil {
		return "", fmt.Errorf("token: encrypted password: %w", err)
	}
	if len(ts) == 0 {
		return "", nil
	}
	return ts[0].Secret, nil
}

// Revoke revokes the token with id.
func (s *Service) Revoke(ctx context.Context, id string) error {
	rec, err := s.st.Tokens().Get(ctx, id)
	if err != nil {
		return fmt.Errorf("token: %w", err)
	}
	return s.revoke(ctx, rec)
}

// RevokeValue revokes the token whose access or reference token is raw.
func (s *Service) RevokeValue(ctx context.Context, raw string) error {
	kind := port.DigestAccess
	if accessapi.IsReferenceToken(raw) {
		kind = port.DigestReference
	}
	rec, err := s.st.Tokens().ByDigest(ctx, kind, digest(raw))
	if err != nil {
		return fmt.Errorf("token: %w", err)
	}
	return s.revoke(ctx, rec)
}

// RevokeRefresh revokes the token whose refresh token is raw. Only the
// Distribution revocation takes one (RFC 7009 lets a client revoke by either
// token); the Access route's revocation by value keeps to the access and
// reference tokens it documents.
func (s *Service) RevokeRefresh(ctx context.Context, raw string) error {
	rec, err := s.st.Tokens().ByDigest(ctx, port.DigestRefresh, digest(raw))
	if err != nil {
		return fmt.Errorf("token: %w", err)
	}
	return s.revoke(ctx, rec)
}

func (s *Service) revoke(ctx context.Context, rec model.Token) error {
	if !rec.Revocable {
		return accessapi.ErrNotRevocable
	}
	// After the revocable check, so a token that cannot be revoked never
	// runs a worker, and before the delete, so a refusal keeps it valid.
	if err := s.gateRevoke(ctx, rec); err != nil {
		return err
	}
	if err := s.st.Tokens().Delete(ctx, rec.ID); err != nil {
		return fmt.Errorf("token: revoke: %w", err)
	}
	return nil
}

func digest(raw string) []byte {
	sum := sha256.Sum256([]byte(raw))
	return sum[:]
}

// newUUID returns a random (version 4) UUID, the form of Access token ids.
func newUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}

// newReference returns a reference token: "cmVmd" (base64 of "ref") and 59
// random alphanumerics, the 64-character form clients recognise.
func newReference() string {
	out := make([]byte, 0, 64)
	out = append(out, "cmVmd"...)
	var b [1]byte
	for len(out) < 64 {
		_, _ = rand.Read(b[:])
		// 248 = 4*62: rejecting the rest keeps every character equally likely.
		if b[0] < 248 {
			out = append(out, alphanum[b[0]%62])
		}
	}
	return string(out)
}
