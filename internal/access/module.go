package access

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/authn"
	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/access/core/oauth"
	"github.com/weaveplatform/artifactweave/internal/access/core/port"
	"github.com/weaveplatform/artifactweave/internal/access/core/saml"
	"github.com/weaveplatform/artifactweave/internal/access/core/session"
	"github.com/weaveplatform/artifactweave/internal/access/core/token"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/configdoc"
	"github.com/weaveplatform/artifactweave/internal/platform/schedule"
	"github.com/weaveplatform/artifactweave/internal/platform/settings"
)

// Store is the access data the bindings read and write: the access ports,
// the settings that hold the anonymous access switch and the configuration
// documents that hold the LDAP connections. The application passes its
// composite store. Every call joins the transaction ctx carries.
type Store interface {
	port.Store
	// Settings holds the anonymous access switch, which AnonymousAccess
	// reads and writes and the authorizer reads.
	Settings() settings.SettingsStore
	// Configs holds the LDAP connections, which LDAP reads and writes.
	Configs() configdoc.ConfigStore
}

// errNoStore refuses Deps without a store, which every binding reads.
var errNoStore = errors.New("access: Deps.Store is required")

// Deps is what app passes New. The authenticator and the token service of
// access core are built by app, over the same store, until the module builds
// them itself.
type Deps struct {
	// NativeRepository binds npm approvals to current repository identity and access.
	NativeRepository session.Repository
	// Store holds the users, groups, permissions, tokens, keys, projects,
	// settings and API restrictions that the bindings read and write. It is
	// required.
	Store Store
	// ProjectRepositories supplies canonical ownership and environments without
	// opening repository secrets. App binds it before constructing either module.
	// Nil leaves project content grants inactive for an access-only embedding.
	ProjectRepositories artifactsapi.ProjectRepositoryReader
	// Authenticator verifies credentials; nil leaves API().Authenticator nil,
	// as a server without authentication has none.
	Authenticator *authn.Authenticator
	// External publishes identities that SAML, OAuth, Crowd and HTTP SSO
	// assert (access/core/federated.Publisher, built by app over the same
	// authenticator); nil leaves API().External nil. The LDAP bindings count
	// its providers when a write leaves no connection enabled.
	External accessapi.ExternalIdentities
	// SSOProviders revalidates and signs out browser SSO sessions with their
	// providers (the login HTTP adapter's Registered, which app wires over
	// the same provider source the approval page lists); nil keeps sessions
	// unchanged and logs nothing out.
	SSOProviders accessapi.SSOProviders
	// Tokens issues and revokes access tokens; nil leaves API().Tokens nil,
	// which the token endpoints answer 501.
	Tokens *token.Service
	// Settings are the access options that API() publishes to the other
	// modules.
	Settings accessapi.Settings
	// Now supplies the native approval clock; nil means time.Now. Injected
	// Authenticator and Tokens retain their own clocks. New performs no clock I/O.
	Now func() time.Time
	// HTTPSSOTrustedProxies counts http_sso.trusted_proxies, without which
	// enabling HTTP SSO is refused; nil counts none.
	HTTPSSOTrustedProxies func() int
	// HTTPSSOChanged is called after an HTTP SSO settings change commits,
	// so login reads the settings again on the very next request
	// (accesshttp's httpsso.Trust.Invalidate); nil calls nothing.
	HTTPSSOChanged func()
	// Log receives the logs of the services the module builds itself; nil
	// means slog.Default(). New builds none, and the bindings log nothing:
	// each returns its errors to its caller.
	Log *slog.Logger
}

// Module is the access module as app holds it. It is safe for concurrent
// use: native approvals own bounded mutex-protected state; the other bindings
// retain only their dependencies.
type Module struct {
	api accessapi.API
	// tokens is Deps.Tokens, which the token gate and the expiry sweep
	// work through; nil without a token service.
	tokens *token.Service
	log    *slog.Logger
}

// New binds every access/api contract over d's store and services. It does
// no I/O, so it cannot fail on a store that is unreachable; it refuses only
// Deps without a store. The bindings keep every error text of the code they
// replace, and each call uses its caller's context, so a call inside a store
// transaction takes part in it.
func New(d Deps) (*Module, error) {
	if d.Store == nil {
		return nil, errNoStore
	}
	if d.Log == nil {
		d.Log = slog.Default()
	}
	m := &Module{
		tokens: d.Tokens, log: d.Log,
		api: accessapi.API{
			Authorizer:             authorizer{st: d.Store, repositories: d.ProjectRepositories, authenticator: d.Authenticator},
			Tokens:                 TokensOf(d.Store, d.Tokens),
			Keys:                   KeysOf(d.Store),
			TrustedKeys:            TrustedKeysOf(d.Store),
			BundleSigningKeys:      BundleSigningKeysOf(d.Store),
			Identity:               identity{st: d.Store},
			Restrictions:           RestrictionsOf(d.Store),
			Projects:               ProjectsOf(d.Store),
			Grants:                 grants{st: d.Store},
			DestinationPermissions: destinationPermissions{st: d.Store},
			AnonymousAccess:        AnonymousAccessOf(d.Store),
			LDAP:                   LDAPSettingsOf(d.Store, d.External),
			LDAPGroups:             LDAPGroupSettingsOf(d.Store, d.External),
			Crowd:                  CrowdSettingsOf(d.Store),
			SAML:                   SAMLSettingsOf(d.Store),
			OAuth:                  OAuthSettingsOf(d.Store, d.Settings.SignInAvailable()),
			HTTPSSO:                HTTPSSOSettingsOf(d.Store, d.HTTPSSOTrustedProxies, d.HTTPSSOChanged),
			Security:               securityPolicies{st: d.Store, a: d.Authenticator},
			IdentityApplier:        IdentityApplierOf(d.Store),
			Settings:               d.Settings,
		},
	}
	// Assigned only when present: a nil pointer stored in the interface
	// would be a typed nil, which the callers' nil checks would let through.
	if d.Authenticator != nil {
		m.api.Authenticator = authenticator{a: d.Authenticator, st: d.Store}
	}
	if d.Tokens != nil {
		m.api.TokenKeys = tokenKeys{svc: d.Tokens}
	}
	if d.External != nil {
		m.api.External = d.External
	}
	if m.api.Authenticator != nil && m.api.Tokens != nil {
		m.api.NativeLogin = nativeLogin(d, m.api)
		// Published normalised, so the HTTP adapter's session cookie lasts as
		// long as the session it carries.
		m.api.Settings.NativeLoginSessionIdle, m.api.Settings.NativeLoginSessionLifetime = sessionLifetimes(d.Settings)
	}
	return m, nil
}

// sessionLifetimes are the browser SSO session's idle and absolute
// lifetimes, with 30m and 8h for a zero value, which only a module built
// without config.Load sees. The numbers must match
// config.DefaultNativeLoginSessionIdle and DefaultNativeLoginSessionLifetime.
func sessionLifetimes(s accessapi.Settings) (idle, lifetime time.Duration) {
	idle, lifetime = s.NativeLoginSessionIdle, s.NativeLoginSessionLifetime
	if idle <= 0 {
		idle = 30 * time.Minute
	}
	if lifetime <= 0 {
		lifetime = 8 * time.Hour
	}
	return idle, lifetime
}

// approvalRealms are the realms whose stored users may approve a native
// client login (research 44, XR-16): internal, LDAP and Crowd users through
// the password form, SAML and OAuth users through an SSO session. HTTP SSO
// has no session to approve from. "" is a user stored before realms were.
var approvalRealms = map[string]bool{
	"": true, model.RealmInternal: true, model.RealmLDAP: true, model.RealmCrowd: true,
	model.RealmSAML: true, model.RealmOAuth: true,
}

// passwordRealms are the realms whose sign-in MFA covers (XR-23, decision
// 21); a SAML or OAuth user relies on the IdP's MFA.
var passwordRealms = map[string]bool{"": true, model.RealmInternal: true, model.RealmLDAP: true, model.RealmCrowd: true}

// nativeLogin builds the browser approval service over api's bindings.
func nativeLogin(d Deps, api accessapi.API) *session.Service {
	expiry := d.Settings.NativeLoginTokenExpiry
	if expiry <= 0 {
		expiry = 30 * 24 * time.Hour
	}
	idle, lifetime := sessionLifetimes(d.Settings)
	deps := session.Deps{
		Authenticate: func(ctx context.Context, name, password string) (kernel.Principal, error) {
			return d.Authenticator.Basic(authn.WithUIRequest(ctx), name, password)
		},
		Store: d.Store, Auth: api.Authenticator, Authorizer: api.Authorizer, Tokens: api.Tokens,
		Guard: api.Projects.Guard, Repository: d.NativeRepository, Now: d.Now,
		Eligible: func(ctx context.Context, p kernel.Principal) error {
			u, err := d.Store.Users().Get(ctx, model.FoldUsername(p.Name))
			if err != nil {
				return fmt.Errorf("browser account: %w", err)
			}
			// ID-04 replaces the MFA refusal with a challenge on the password
			// form. Until then recorded MFA is never turned into a bypass.
			if u.DisableUIAccess || !approvalRealms[u.Realm] || u.MFA == model.MFAEnabled && passwordRealms[u.Realm] {
				return accessapi.ErrNativeLogin
			}
			return nil
		},
		TokenExpiry: expiry, SSO: d.SSOProviders, SessionIdle: idle, SessionLifetime: lifetime,
	}
	if api.External != nil {
		deps.PublishExternal = api.External.Publish
	}
	return session.New(deps)
}

// API returns the module's published surface: one binding of each access/api
// contract, with Authenticator and Tokens nil when New had no such service,
// and the Settings from Deps.
func (m *Module) API() accessapi.API { return m.api }

// RegisterTokenGate sets the token gate (HOOK-08) on the token service:
// token creation, revocation and the expiry sweep consult it. internal/app
// registers the workers module's once both modules exist, so access never
// imports workers (decision 0044). Nil, or no call, or a module without a
// token service, leaves every token operation as it is without workers.
func (m *Module) RegisterTokenGate(g accessapi.TokenGate) {
	if m.tokens != nil {
		m.tokens.SetGate(g, m.log)
	}
}

// The expiry sweep's schedule (HOOK-08): an hourly system schedule [I] on
// the platform's shared scheduler, which no descriptor configures.
const (
	// ExpiryScheduleKind names the sweep's schedule; ScheduleHandlers binds
	// it.
	ExpiryScheduleKind = "access:token-expiry"
	// ExpiryCron is the sweep's Quartz expression: at the top of every
	// hour.
	ExpiryCron = "0 0 * * * ?"
)

// ExpirySchedule is the one sweep schedule every node shares.
var ExpirySchedule = schedule.Reference{Kind: ExpiryScheduleKind, Key: "tokenExpiry"}

// EnsureSchedules creates the expiry sweep's schedule when it does not
// exist; an existing one keeps its position and revision, so a restart
// neither adds a schedule nor re-times one. app calls it once at
// start-up, before the platform scheduler dispatches.
func (m *Module) EnsureSchedules(ctx context.Context, b schedule.Backend, now time.Time) error {
	if m.tokens == nil {
		return nil
	}
	err := b.Tx(ctx, func(ctx context.Context) error {
		_, err := b.Schedules().Get(ctx, ExpirySchedule)
		if !errors.Is(err, kernel.ErrNotFound) {
			return err //nolint:wrapcheck // wrapped below
		}
		svc := &schedule.Service{Store: b, Now: func() time.Time { return now }}
		_, err = svc.Configure(ctx, ExpirySchedule, ExpiryCron, "", true)
		return err //nolint:wrapcheck // wrapped below
	})
	if err != nil {
		return fmt.Errorf("access: ensure the token expiry schedule: %w", err)
	}
	return nil
}

// ScheduleHandlers binds the token expiry sweep (token.Service.SweepExpiry)
// to its schedule; none without a token service. A sweep with no
// BEFORE_TOKEN_EXPIRY worker reads nothing.
func (m *Module) ScheduleHandlers() map[string]schedule.Handler {
	if m.tokens == nil {
		return map[string]schedule.Handler{}
	}
	return map[string]schedule.Handler{ExpiryScheduleKind: func(ctx context.Context, t schedule.Trigger) error {
		n, err := m.tokens.SweepExpiry(ctx, t.Fence)
		if n > 0 {
			m.log.InfoContext(ctx, "token expiry announced to workers", "tokens", n)
		}
		if err != nil {
			return fmt.Errorf("access: %w", err)
		}
		return nil
	}}
}

// KeysOf returns the Keys binding over st alone, for code that holds a store
// before any module exists, such as bootstrap and reseal. The errors are the
// store's, unwrapped.
func KeysOf(st port.Store) accessapi.Keys { return keys{st: st} }

// TrustedKeysOf returns the TrustedKeys binding over st alone, for code that
// holds a store before any module exists. The errors are the service's,
// unwrapped.
func TrustedKeysOf(st port.Store) accessapi.TrustedKeys {
	return trustedKeys{st: st}
}

// ProjectsOf returns the Projects binding over st alone, for code that holds
// a store before any module exists. The errors are the store's, unwrapped.
func ProjectsOf(st port.Store) accessapi.Projects { return projects{st: st} }

// RestrictionsOf returns the Restrictions binding over st alone, for code
// that holds a store before any module exists, such as the multipart upload
// service, which app builds before the work queue and so before the
// modules. It reads the stored restriction on every call, as
// API().Restrictions does.
func RestrictionsOf(st Store) accessapi.Restrictions { return restrictions{st: st} }

// TokensOf returns the Tokens binding over st and svc, for code that holds a
// store before any module exists, such as the garbage collector, which app
// builds before the work queue and so before the modules. It is nil when svc
// is: a nil interface, never a typed nil, as API().Tokens is. The errors are
// the service's and the store's, unwrapped.
func TokensOf(st Store, svc *token.Service) accessapi.Tokens {
	if svc == nil {
		return nil
	}
	return tokens{svc: svc, st: st}
}

// AnonymousAccessOf returns the AnonymousAccess binding over st alone, for
// code that holds a store before any module exists, such as applying the
// bootstrap descriptor. The errors are the store's, unwrapped.
func AnonymousAccessOf(st Store) accessapi.AnonymousAccess {
	return anonymousAccess{st: st}
}

// LDAPSettingsOf returns the LDAP binding over st alone, for code that holds
// a store before any module exists, such as config apply and the bootstrap
// descriptor. external counts the registered external providers when a
// write leaves no connection enabled, so the internal password switch stays
// off while one is (nil counts none). The errors are the core service's.
func LDAPSettingsOf(st Store, external accessapi.ExternalIdentities) accessapi.LDAPSettings {
	return ldapSettings{st: st, external: external}
}

// LDAPGroupSettingsOf returns the LDAP group settings binding over st alone,
// for the same callers as LDAPSettingsOf.
func LDAPGroupSettingsOf(st Store, external accessapi.ExternalIdentities) accessapi.LDAPGroupSettings {
	return ldapSettings{st: st, external: external}
}

// CrowdSettingsOf returns the Crowd settings binding over st alone, for the
// same callers as LDAPSettingsOf.
func CrowdSettingsOf(st Store) accessapi.CrowdSettings { return crowdSettings{st: st} }

// SAMLSettingsOf returns the SAML settings binding over st alone, for the
// same callers as LDAPSettingsOf.
func SAMLSettingsOf(st Store) accessapi.SAMLSettings { return samlSettings{st: st} }

// SAMLServiceOf returns the SAML settings service over st, which sign-in
// (SAML-02) reads: its Snapshot and SPKey open their own guarded
// transactions, and Current joins the caller's.
func SAMLServiceOf(st Store) saml.Service {
	return saml.Service{Configs: st.Configs(), Settings: st.Settings(), Tx: st, Guard: st.Projects().Guard}
}

// HTTPSSOSettingsOf returns the HTTP SSO settings binding over st alone, for
// the same callers as LDAPSettingsOf. trusted counts http_sso.trusted_proxies
// (nil counts none, which refuses enabling), and changed is what Forget calls
// (nil calls nothing). Enabling writes the internal password switch off when
// it was never written.
func HTTPSSOSettingsOf(st Store, trusted func() int, changed func()) accessapi.HTTPSSOSettings {
	// A pointer, since the binding holds functions: an API holding it is then
	// reflect.DeepEqual to itself, which the router's withAccess tests use.
	return &httpSSOSettings{st: st, trusted: trusted, changed: changed}
}

// OAuthSettingsOf returns the OAuth SSO settings binding over st alone, for
// code that holds a store before any module exists, such as config apply and
// the bootstrap descriptor. The errors are the core service's.
//
// signIn is accessapi.Settings.SignInAvailable: with it, a write that leaves
// a provider enabled turns a never-written internal password switch off.
func OAuthSettingsOf(st Store, signIn bool) accessapi.OAuthSettings {
	return oauthSettings{st: st, signIn: signIn}
}

// OAuthSourceOf returns the revisioned OAuth settings source over st, which
// sign-in (OAUTH-02) reads. Its Snapshot runs in a guarded transaction,
// joining one ctx carries.
func OAuthSourceOf(st Store) oauth.Source {
	return oauth.Service{Configs: st.Configs(), Tx: st, Guard: st.Projects().Guard}
}

// SecurityPoliciesOf returns the baseline security policy binding over st
// alone, for code that holds a store before any module exists, such as config
// apply and the bootstrap descriptor. Its Forget drops nothing: no
// authenticator exists yet to cache the policies.
func SecurityPoliciesOf(st Store) accessapi.SecurityPolicies { return securityPolicies{st: st} }
