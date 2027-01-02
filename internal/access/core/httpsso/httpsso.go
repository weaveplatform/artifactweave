package httpsso

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/configdoc"
	"github.com/weaveplatform/artifactweave/internal/platform/settings"
	"github.com/weaveplatform/artifactweave/internal/platform/tx"
)

// Key is the one document's key: the settings are a singleton [I].
const Key = "default"

// FieldVariable is the Access API's name of the header field, which a
// refusal starts with.
const FieldVariable = "remote_user_request_variable"

// FieldProxied is the Access API's name of the switch, which the refusal to
// enable HTTP SSO without a trust list starts with.
const FieldProxied = "http_sso_proxied"

// maxVariable bounds the header name [I]: far above any real name, far below
// a size that matters to a store or a log line.
const maxVariable = 128

// DefaultVariable is 7.x's default: "The default is REMOTE_USER" (JFrog's
// security configuration YAML page).
const DefaultVariable = "REMOTE_USER"

// refusedHeaders are the headers remote_user_request_variable may not name
// [I]: credentials, routing and hop-by-hop headers, in the comparison form
// (lower case, "-" for "_"). X-Forwarded-* is refused by prefix
// (refusedPrefix). This guards against misconfiguration; it is not the trust
// boundary, which is the peer check of HSSO-02. Adding a name is a one-line
// change here.
var refusedHeaders = map[string]bool{
	"authorization":       true,
	"proxy-authorization": true,
	"cookie":              true,
	"host":                true,
	"x-jfrog-art-api":     true,
	"x-api-key":           true,
	"x-nuget-apikey":      true,
	"forwarded":           true,
	"connection":          true,
	"upgrade":             true,
	"te":                  true,
	"trailer":             true,
	"transfer-encoding":   true,
	"keep-alive":          true,
	"content-length":      true,
}

const refusedPrefix = "x-forwarded-"

// document is the stored form: the Access wire form plus the revision.
type document struct {
	Proxied                   bool   `json:"http_sso_proxied"`
	AutoCreateUser            bool   `json:"auto_create_user"`
	AllowUserToAccessProfile  bool   `json:"allow_user_to_access_profile"`
	RemoteUserRequestVariable string `json:"remote_user_request_variable"`
	SyncLDAPGroups            bool   `json:"sync_ldap_groups"`
	Revision                  string `json:"revision"`
}

// Defaults is the settings before any write, from the YAML template of
// JFrog's security configuration page: noAutoUserCreation false (so
// auto_create_user true), httpSsoProxied, allowUserToAccessProfile and
// syncLdapGroups false, and REMOTE_USER.
func Defaults() accessapi.HTTPSSOConfig {
	return accessapi.HTTPSSOConfig{AutoCreateUser: true, RemoteUserRequestVariable: DefaultVariable}
}

// Merge applies a change's set fields to c.
func Merge(c accessapi.HTTPSSOConfig, ch accessapi.HTTPSSOChange) accessapi.HTTPSSOConfig {
	if ch.Proxied != nil {
		c.Proxied = *ch.Proxied
	}
	if ch.AutoCreateUser != nil {
		c.AutoCreateUser = *ch.AutoCreateUser
	}
	if ch.AllowUserToAccessProfile != nil {
		c.AllowUserToAccessProfile = *ch.AllowUserToAccessProfile
	}
	if ch.RemoteUserRequestVariable != nil {
		c.RemoteUserRequestVariable = *ch.RemoteUserRequestVariable
	}
	if ch.SyncLDAPGroups != nil {
		c.SyncLDAPGroups = *ch.SyncLDAPGroups
	}
	return c
}

func refuse(reason string) error {
	return &accessapi.HTTPSSOInvalid{Field: FieldVariable, Reason: reason}
}

// errNoTrustedProxies refuses enabling HTTP SSO while http_sso.trusted_proxies
// is empty [I]: no peer could then assert a user, so the switch would read on
// while signing nobody in, and an operator would take the 401s for a proxy
// fault.
var errNoTrustedProxies = &accessapi.HTTPSSOInvalid{
	Field: FieldProxied, Reason: "HTTP SSO needs http_sso.trusted_proxies",
}

// Compare puts a header name in the form the variable is matched in: lower
// case, with "_" for "-". Go keeps REMOTE_USER as Remote_user and Remote-User
// as Remote-User, two different keys, so a proxy that sets one spelling while
// the client sends the other would otherwise smuggle the client's past it.
func Compare(name string) string { return compare(name) }

// compare puts a header name in the form refusedHeaders uses.
func compare(name string) string {
	return strings.ReplaceAll(strings.ToLower(name), "_", "-")
}

// isTokenChar reports whether c is an RFC 9110 section 5.6.2 token character.
func isTokenChar(c byte) bool {
	switch {
	case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		return true
	}
	return strings.IndexByte("!#$%&'*+-.^_`|~", c) >= 0
}

// Validate checks a setting as it will be stored.
func Validate(c accessapi.HTTPSSOConfig) error {
	v := c.RemoteUserRequestVariable
	switch {
	case v == "":
		return refuse("must not be empty")
	case len(v) > maxVariable:
		return refuse(fmt.Sprintf("must be at most %d characters", maxVariable))
	}
	for i := range len(v) {
		if !isTokenChar(v[i]) {
			return refuse("must be an HTTP header field name (letters, digits and !#$%&'*+-.^_`|~)")
		}
	}
	if n := compare(v); refusedHeaders[n] || strings.HasPrefix(n, refusedPrefix) {
		return refuse("names a credential, routing or hop-by-hop header")
	}
	return nil
}

// Snapshot is the settings as HTTP SSO login reads them. Stored is false,
// and Revision empty, while nothing was written; the other fields are then
// the defaults.
type Snapshot struct {
	Stored           bool
	Enabled          bool
	AutoCreate       bool
	ProfileUpdatable bool
	SyncGroups       bool
	Variable         string
	Revision         string
}

// Service manages the HTTP SSO settings. Every method but Snapshot joins the
// transaction ctx carries; its caller holds the administration guard across
// its authority check and the write, as the HTTP adapter and the descriptor
// do.
type Service struct {
	// Configs holds the document.
	Configs configdoc.ConfigStore
	// Settings holds the internal password switch, which a write that
	// enables HTTP SSO turns off when it was never written; nil writes no
	// switch, as a read-only binding needs.
	Settings settings.SettingsStore
	// TrustedProxies counts http_sso.trusted_proxies, an application
	// setting no API writes; nil counts none. A write that enables HTTP SSO
	// is refused while it is zero, and the provider is disabled.
	TrustedProxies func() int
	// Tx and Guard give Snapshot its own guarded transaction.
	Tx    tx.ReadRunner
	Guard func(context.Context) error
	// Now stamps writes; nil means time.Now.
	Now func() time.Time
	// Random draws revisions; nil means crypto/rand.
	Random io.Reader
}

func (s Service) now() time.Time {
	if s.Now == nil {
		return time.Now()
	}
	return s.Now()
}

type stored struct {
	conf     accessapi.HTTPSSOConfig
	revision string
}

func decode(d configdoc.ConfigDocument) (stored, error) {
	if d.Key != Key {
		return stored{}, fmt.Errorf("httpsso: document %q is not %q: %w", d.Key, Key, kernel.ErrStore)
	}
	var doc document
	if err := json.Unmarshal(d.Document, &doc); err != nil {
		return stored{}, fmt.Errorf("httpsso: settings: %w", kernel.ErrStore)
	}
	return stored{conf: accessapi.HTTPSSOConfig{
		Proxied: doc.Proxied, AutoCreateUser: doc.AutoCreateUser,
		AllowUserToAccessProfile:  doc.AllowUserToAccessProfile,
		RemoteUserRequestVariable: doc.RemoteUserRequestVariable, SyncLDAPGroups: doc.SyncLDAPGroups,
	}, revision: doc.Revision}, nil
}

func (s Service) load(ctx context.Context) (stored, bool, error) {
	d, err := s.Configs.Get(ctx, configdoc.ConfigHTTPSSO, Key)
	if errors.Is(err, kernel.ErrNotFound) {
		return stored{conf: Defaults()}, false, nil
	}
	if err != nil {
		return stored{}, false, fmt.Errorf("httpsso: read settings: %w", err)
	}
	st, err := decode(d)
	return st, err == nil, err
}

// Get returns the stored settings, or Defaults when none were written.
func (s Service) Get(ctx context.Context) (accessapi.HTTPSSOConfig, error) {
	st, _, err := s.load(ctx)
	return st.conf, err
}

// trusted is the number of trusted proxies, zero without a counter.
func (s Service) trusted() int {
	if s.TrustedProxies == nil {
		return 0
	}
	return s.TrustedProxies()
}

// validate is Validate plus the trust-list rule: a change that sets
// http_sso_proxied true is refused while no proxy is trusted. A document
// already stored as enabled stays readable and writable in its other
// fields; with an empty list it trusts no peer, so it signs nobody in.
func (s Service) validate(c accessapi.HTTPSSOConfig, ch accessapi.HTTPSSOChange) error {
	if err := Validate(c); err != nil {
		return err
	}
	if ch.Proxied != nil && *ch.Proxied && s.trusted() == 0 {
		return errNoTrustedProxies
	}
	return nil
}

// Put replaces the settings with Defaults and the change's fields, as the
// Access PUT does, always under a new revision.
func (s Service) Put(ctx context.Context, ch accessapi.HTTPSSOChange) (accessapi.HTTPSSOConfig, error) {
	c := Merge(Defaults(), ch)
	if err := s.validate(c, ch); err != nil {
		return accessapi.HTTPSSOConfig{}, err
	}
	return c, s.write(ctx, c)
}

func (s Service) write(ctx context.Context, c accessapi.HTTPSSOConfig) error {
	revision, err := s.revision()
	if err != nil {
		return err
	}
	body, err := json.Marshal(document{
		Proxied: c.Proxied, AutoCreateUser: c.AutoCreateUser,
		AllowUserToAccessProfile:  c.AllowUserToAccessProfile,
		RemoteUserRequestVariable: c.RemoteUserRequestVariable, SyncLDAPGroups: c.SyncLDAPGroups,
		Revision: revision,
	})
	if err != nil {
		return fmt.Errorf("httpsso: encode settings: %w", err)
	}
	if err := s.Configs.Put(ctx, configdoc.ConfigDocument{
		Kind: configdoc.ConfigHTTPSSO, Key: Key, Enabled: c.Proxied, Document: body, Updated: s.now(),
	}); err != nil {
		return fmt.Errorf("httpsso: write settings: %w", err)
	}
	if c.Proxied {
		return s.defaultInternalPasswordsOff(ctx)
	}
	return nil
}

// defaultInternalPasswordsOff writes the internal password switch off when a
// write enables HTTP SSO and the switch was never written: "Enabling single
// sign-on authentication now disables internal password authentication by
// default" (7.104.5 release notes), as ldap.Service does for a connection.
// An administrator's own choice is never overwritten here; disabling writes
// nothing, and authn's forceInternalPasswords turns the switch back on at
// the next internal login once no provider is enabled. It joins the
// settings' transaction, so the two commit or roll back together.
func (s Service) defaultInternalPasswordsOff(ctx context.Context) error {
	if s.Settings == nil {
		return nil
	}
	var on bool
	err := s.Settings.Get(ctx, settings.SettingBasicAuthEnabled, &on)
	switch {
	case err == nil:
		return nil
	case !errors.Is(err, kernel.ErrNotFound):
		return fmt.Errorf("httpsso: read the internal password switch: %w", err)
	}
	if err := s.Settings.Put(ctx, settings.SettingBasicAuthEnabled, false); err != nil {
		return fmt.Errorf("httpsso: turn internal password login off: %w", err)
	}
	return nil
}

// revision draws a fresh random revision, so a settings document written
// again never repeats one a reader has cached.
func (s Service) revision() (string, error) {
	r := s.Random
	if r == nil {
		r = rand.Reader
	}
	b := make([]byte, 16)
	if _, err := io.ReadFull(r, b); err != nil {
		return "", fmt.Errorf("httpsso: draw revision: %w", err)
	}
	return hex.EncodeToString(b), nil
}

// plan merges the change onto the stored settings (Defaults when none),
// validates, and says what writing would do.
func (s Service) plan(
	ctx context.Context,
	ch accessapi.HTTPSSOChange,
) (accessapi.HTTPSSOConfig, accessapi.HTTPSSOOutcome, error) {
	cur, found, err := s.load(ctx)
	if err != nil {
		return cur.conf, 0, err
	}
	c := Merge(cur.conf, ch)
	if err := s.validate(c, ch); err != nil {
		return c, 0, err
	}
	switch {
	case !found:
		return c, accessapi.HTTPSSOCreated, nil
	case c != cur.conf:
		return c, accessapi.HTTPSSOUpdated, nil
	}
	return c, accessapi.HTTPSSOUnchanged, nil
}

// Plan works out a descriptor change against the stored settings, field by
// field. Nothing is written.
func (s Service) Plan(ctx context.Context, ch accessapi.HTTPSSOChange) (accessapi.HTTPSSOOutcome, error) {
	_, out, err := s.plan(ctx, ch)
	return out, err
}

// Apply plans the change as Plan does and writes it unless it changes
// nothing, so applying the same descriptor again keeps the revision.
func (s Service) Apply(ctx context.Context, ch accessapi.HTTPSSOChange) (accessapi.HTTPSSOOutcome, error) {
	c, out, err := s.plan(ctx, ch)
	if err != nil || out == accessapi.HTTPSSOUnchanged {
		return out, err
	}
	return out, s.write(ctx, c)
}

var errNoSnapshot = errors.New("httpsso: Snapshot needs Tx and Guard")

// Snapshot reads the settings in its own transaction under the
// administration guard, which every write also holds, as HTTP SSO login
// needs; HSSO-02 calls it outside any caller transaction.
func (s Service) Snapshot(ctx context.Context) (Snapshot, error) {
	if s.Tx == nil || s.Guard == nil {
		return Snapshot{}, fmt.Errorf("%w: %w", errNoSnapshot, kernel.ErrStore)
	}
	var (
		st    stored
		found bool
	)
	err := s.Tx.ReadTx(ctx, func(ctx context.Context) error {
		if err := s.Guard(ctx); err != nil {
			return fmt.Errorf("httpsso: guard snapshot: %w", err)
		}
		var err error
		st, found, err = s.load(ctx)
		return err
	})
	if err != nil {
		return Snapshot{}, err //nolint:wrapcheck // the guard and store errors name themselves
	}
	return Snapshot{
		Stored: found, Enabled: st.conf.Proxied, AutoCreate: st.conf.AutoCreateUser,
		ProfileUpdatable: st.conf.AllowUserToAccessProfile, SyncGroups: st.conf.SyncLDAPGroups,
		Variable: st.conf.RemoteUserRequestVariable, Revision: st.revision,
	}, nil
}
