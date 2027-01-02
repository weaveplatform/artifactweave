package crowd

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strings"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/configdoc"
	"github.com/weaveplatform/artifactweave/internal/platform/settings"
	"github.com/weaveplatform/artifactweave/internal/platform/tx"
)

// key is the one document's key: the Crowd settings are a singleton [I].
const key = "default"

// secretPassword is the sealed secret's name; the document never holds it.
const secretPassword = "password"

// The Access API's names for the fields a refusal can name. The descriptor
// maps them to its own spelling, so both surfaces name the same rule.
const (
	FieldServerURL                 = "server_url"
	FieldSessionValidationInterval = "session_validation_interval"
	FieldCustomCookieTokenKey      = "custom_cookie_token_key"
	FieldPassword                  = "password"
)

func refuse(field, reason string) error {
	return &accessapi.CrowdInvalid{Field: field, Reason: reason}
}

// document is the stored form: the wire fields without the password, plus
// the revision that Crowd logins are bound to.
type document struct {
	EnableIntegration          bool   `json:"enable_integration"`
	ServerURL                  string `json:"server_url"`
	ApplicationName            string `json:"application_name"`
	SessionValidationInterval  int64  `json:"session_validation_interval"`
	UseDefaultProxy            bool   `json:"use_default_proxy"`
	AutoUserCreation           bool   `json:"auto_user_creation"`
	AllowUserToAccessProfile   bool   `json:"allow_user_to_access_profile"`
	CustomCookieTokenKey       string `json:"custom_cookie_token_key"`
	DirectAuthentication       bool   `json:"direct_authentication"`
	OverrideAllGroupsUponLogin bool   `json:"override_all_groups_upon_login"`
	Revision                   string `json:"revision"`
}

func toDocument(c accessapi.CrowdConfig, revision string) document {
	return document{
		EnableIntegration: c.EnableIntegration, ServerURL: c.ServerURL, ApplicationName: c.ApplicationName,
		SessionValidationInterval: c.SessionValidationInterval, UseDefaultProxy: c.UseDefaultProxy,
		AutoUserCreation: c.AutoUserCreation, AllowUserToAccessProfile: c.AllowUserToAccessProfile,
		CustomCookieTokenKey: c.CustomCookieTokenKey, DirectAuthentication: c.DirectAuthentication,
		OverrideAllGroupsUponLogin: c.OverrideAllGroupsUponLogin, Revision: revision,
	}
}

func (d document) config() accessapi.CrowdConfig {
	return accessapi.CrowdConfig{
		EnableIntegration: d.EnableIntegration, ServerURL: d.ServerURL, ApplicationName: d.ApplicationName,
		SessionValidationInterval: d.SessionValidationInterval, UseDefaultProxy: d.UseDefaultProxy,
		AutoUserCreation: d.AutoUserCreation, AllowUserToAccessProfile: d.AllowUserToAccessProfile,
		CustomCookieTokenKey: d.CustomCookieTokenKey, DirectAuthentication: d.DirectAuthentication,
		OverrideAllGroupsUponLogin: d.OverrideAllGroupsUponLogin,
	}
}

// Defaults is the configuration before any write: JFrog's descriptor
// template and Crowd page defaults (research 05, "Crowd settings"). A user is
// created on first login (the descriptor's noAutoUserCreation is false), the
// profile is closed, and the session validation interval is 0. The stored
// default for allow_user_to_access_profile follows the descriptor, not the
// Terraform provider's code default, which the provider always sends.
func Defaults() accessapi.CrowdConfig {
	return accessapi.CrowdConfig{AutoUserCreation: true}
}

// Merge applies a change's set fields to c; the password is not part of it.
func Merge(c accessapi.CrowdConfig, ch accessapi.CrowdChange) accessapi.CrowdConfig {
	if ch.EnableIntegration != nil {
		c.EnableIntegration = *ch.EnableIntegration
	}
	if ch.ServerURL != nil {
		c.ServerURL = *ch.ServerURL
	}
	if ch.ApplicationName != nil {
		c.ApplicationName = *ch.ApplicationName
	}
	if ch.SessionValidationInterval != nil {
		c.SessionValidationInterval = *ch.SessionValidationInterval
	}
	if ch.UseDefaultProxy != nil {
		c.UseDefaultProxy = *ch.UseDefaultProxy
	}
	if ch.AutoUserCreation != nil {
		c.AutoUserCreation = *ch.AutoUserCreation
	}
	if ch.AllowUserToAccessProfile != nil {
		c.AllowUserToAccessProfile = *ch.AllowUserToAccessProfile
	}
	if ch.CustomCookieTokenKey != nil {
		c.CustomCookieTokenKey = *ch.CustomCookieTokenKey
	}
	if ch.DirectAuthentication != nil {
		c.DirectAuthentication = *ch.DirectAuthentication
	}
	if ch.OverrideAllGroupsUponLogin != nil {
		c.OverrideAllGroupsUponLogin = *ch.OverrideAllGroupsUponLogin
	}
	return c
}

// Service manages the Crowd settings, stored as one configuration document of
// kind configdoc.ConfigCrowd with the application password as its sealed
// secret. Every method but Snapshot joins the transaction ctx carries; its
// caller holds the administration guard across its authority check and the
// write, as the HTTP adapter and the descriptor do.
type Service struct {
	// Configs holds the document.
	Configs configdoc.ConfigStore
	// Settings holds the internal password switch, which a write that
	// enables Crowd turns off while it was never written (CRWD-02, as
	// ldap.Service does for an enabled connection). Nil leaves the switch
	// alone, which only tests that are not about it should do.
	Settings settings.SettingsStore
	// Tx and Guard give Snapshot its own guarded transaction when both are
	// set, as ldap.Service.Snapshot has: a login calls it outside any
	// transaction. Unset, Snapshot joins ctx's.
	Tx    tx.ReadRunner
	Guard func(context.Context) error
	// Now stamps writes; nil means time.Now.
	Now func() time.Time
	// Random draws revisions; nil means crypto/rand.
	Random io.Reader
}

// Snapshot is the stored settings with what only the Crowd login may see.
type Snapshot struct {
	Settings accessapi.CrowdConfig
	Password string
	Revision string
}

func (s Service) now() time.Time {
	if s.Now == nil {
		return time.Now()
	}
	return s.Now()
}

func decode(d configdoc.ConfigDocument) (Snapshot, error) {
	var doc document
	if err := json.Unmarshal(d.Document, &doc); err != nil {
		return Snapshot{}, fmt.Errorf("crowd: settings: %w", kernel.ErrStore)
	}
	if d.Key != key {
		return Snapshot{}, fmt.Errorf("crowd: settings are stored under %s: %w", d.Key, kernel.ErrStore)
	}
	return Snapshot{Settings: doc.config(), Password: d.Secrets[secretPassword], Revision: doc.Revision}, nil
}

// load returns the stored snapshot; found is false before any write, when the
// snapshot holds the defaults.
func (s Service) load(ctx context.Context) (Snapshot, bool, error) {
	d, err := s.Configs.Get(ctx, configdoc.ConfigCrowd, key)
	if errors.Is(err, kernel.ErrNotFound) {
		return Snapshot{Settings: Defaults()}, false, nil
	}
	if err != nil {
		return Snapshot{}, false, fmt.Errorf("crowd: read settings: %w", err)
	}
	snap, err := decode(d)
	return snap, err == nil, err
}

// Get returns the settings, the defaults before any write.
func (s Service) Get(ctx context.Context) (accessapi.CrowdConfig, error) {
	snap, _, err := s.load(ctx)
	return snap.Settings, err
}

// Snapshot returns the settings, the application password and the revision
// that a Crowd login binds to. Before any write it holds the defaults, no
// password and an empty revision. With Tx and Guard it reads in its own
// transaction under the administration guard, which every settings write
// holds, and that transaction ends before the caller asks Crowd anything.
func (s Service) Snapshot(ctx context.Context) (Snapshot, error) {
	if s.Tx == nil || s.Guard == nil {
		snap, _, err := s.load(ctx)
		return snap, err
	}
	var snap Snapshot
	err := s.Tx.ReadTx(ctx, func(ctx context.Context) error {
		if err := s.Guard(ctx); err != nil {
			return fmt.Errorf("crowd: guard snapshot: %w", err)
		}
		var err error
		snap, _, err = s.load(ctx)
		return err
	})
	if err != nil {
		return Snapshot{}, err //nolint:wrapcheck // the guard and store errors name themselves
	}
	return snap, nil
}

// Put replaces the settings with Defaults and the change's fields, as the
// Access PUT does: a field the change omits takes its default, except the
// password, which is kept so that a client that never reads it back (it is
// never returned) can update the rest. Every write draws a new revision.
func (s Service) Put(ctx context.Context, ch accessapi.CrowdChange) (accessapi.CrowdConfig, error) {
	cur, _, err := s.load(ctx)
	if err != nil {
		return accessapi.CrowdConfig{}, err
	}
	cfg, password, err := prepare(Defaults(), ch, cur.Password)
	if err != nil {
		return accessapi.CrowdConfig{}, err
	}
	return cfg, s.write(ctx, cfg, password)
}

// prepare merges a change into base and its password into the stored one,
// then validates the result.
func prepare(
	base accessapi.CrowdConfig,
	ch accessapi.CrowdChange,
	password string,
) (accessapi.CrowdConfig, string, error) {
	if ch.Password != nil {
		if *ch.Password == "" {
			return base, "", refuse(FieldPassword, "must not be empty; omit it to keep the stored password")
		}
		password = *ch.Password
	}
	cfg := Merge(base, ch)
	if err := validate(cfg); err != nil {
		return cfg, "", err
	}
	return cfg, password, nil
}

// Plan works out a descriptor change against the stored settings, field by
// field, and writes nothing.
func (s Service) Plan(ctx context.Context, ch accessapi.CrowdChange) (accessapi.CrowdOutcome, error) {
	out, _, _, err := s.plan(ctx, ch)
	return out, err
}

func (s Service) plan(
	ctx context.Context,
	ch accessapi.CrowdChange,
) (accessapi.CrowdOutcome, accessapi.CrowdConfig, string, error) {
	cur, found, err := s.load(ctx)
	if err != nil {
		return accessapi.CrowdUnchanged, cur.Settings, "", err
	}
	cfg, password, err := prepare(cur.Settings, ch, cur.Password)
	if err != nil {
		return accessapi.CrowdUnchanged, cfg, "", err
	}
	switch {
	case !found:
		return accessapi.CrowdCreated, cfg, password, nil
	case cfg != cur.Settings || password != cur.Password:
		return accessapi.CrowdUpdated, cfg, password, nil
	}
	return accessapi.CrowdUnchanged, cfg, password, nil
}

// Apply plans the change as Plan does and writes it when it changes the
// settings, so applying the same descriptor again keeps the revision.
func (s Service) Apply(ctx context.Context, ch accessapi.CrowdChange) (accessapi.CrowdOutcome, error) {
	out, cfg, password, err := s.plan(ctx, ch)
	if err != nil || out == accessapi.CrowdUnchanged {
		return out, err
	}
	return out, s.write(ctx, cfg, password)
}

func (s Service) write(ctx context.Context, cfg accessapi.CrowdConfig, password string) error {
	revision, err := s.revision()
	if err != nil {
		return err
	}
	body, err := json.Marshal(toDocument(cfg, revision))
	if err != nil {
		return fmt.Errorf("crowd: encode settings: %w", err)
	}
	var secrets map[string]string
	if password != "" {
		secrets = map[string]string{secretPassword: password}
	}
	if err := s.Configs.Put(ctx, configdoc.ConfigDocument{
		Kind: configdoc.ConfigCrowd, Key: key, Enabled: cfg.EnableIntegration,
		Document: body, Secrets: secrets, Updated: s.now(),
	}); err != nil {
		return fmt.Errorf("crowd: write settings: %w", err)
	}
	if cfg.EnableIntegration {
		return s.defaultInternalPasswordsOff(ctx)
	}
	return nil
}

// defaultInternalPasswordsOff writes the internal password switch off when
// an enabling write finds it never written: "Enabling Crowd disables
// internal password authentication by default" (JFrog's Crowd page;
// research 44, XR-08). It copies ldap.Service's rule, which core/crowd may
// not import. An administrator's own choice, on or off, is never
// overwritten, and a disabling write writes nothing: the authenticator
// turns the switch back on at the next internal login once no LDAP
// connection and no registered provider is enabled
// (authn.forceInternalPasswords). It joins the settings write's
// transaction, so the two commit or roll back together.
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
		return fmt.Errorf("crowd: read the internal password switch: %w", err)
	}
	if err := s.Settings.Put(ctx, settings.SettingBasicAuthEnabled, false); err != nil {
		return fmt.Errorf("crowd: turn internal password login off: %w", err)
	}
	return nil
}

// revision draws a fresh random revision, random rather than a digest so it
// reveals nothing of the password.
func (s Service) revision() (string, error) {
	r := s.Random
	if r == nil {
		r = rand.Reader
	}
	b := make([]byte, 16)
	if _, err := io.ReadFull(r, b); err != nil {
		return "", fmt.Errorf("crowd: draw revision: %w", err)
	}
	return hex.EncodeToString(b), nil
}

// validate checks the settings as they will be stored. JFrog documents the
// fields but not their validation, so each rule refuses a value the Crowd
// login could never use rather than storing it to fail at login [I].
func validate(c accessapi.CrowdConfig) error {
	if c.ServerURL != "" {
		if err := validURL(c.ServerURL); err != nil {
			return err
		}
	}
	if c.SessionValidationInterval < 0 {
		return refuse(FieldSessionValidationInterval, "must not be negative")
	}
	if c.CustomCookieTokenKey != "" && !cookieName(c.CustomCookieTokenKey) {
		return refuse(FieldCustomCookieTokenKey, "must be a cookie name: letters, digits and !#$%&'*+-.^_`|~ only")
	}
	return nil
}

// validURL requires an absolute http or https URL with a host and nothing
// else: userinfo would store a credential outside the sealed password, and a
// query or fragment cannot be part of a base URL.
func validURL(raw string) error {
	u, err := url.Parse(raw)
	switch {
	case err != nil, u.Scheme != "http" && u.Scheme != "https", u.Host == "":
		return refuse(FieldServerURL, "must be an absolute http or https URL")
	case u.User != nil:
		return refuse(FieldServerURL, "must not contain credentials")
	case u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.Contains(raw, "#"):
		return refuse(FieldServerURL, "must not contain a query or fragment")
	}
	return nil
}

// cookieName reports whether s is an RFC 6265 cookie-name, an RFC 2616 token.
func cookieName(s string) bool {
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case strings.ContainsRune("!#$%&'*+-.^_`|~", r):
		default:
			return false
		}
	}
	return true
}
