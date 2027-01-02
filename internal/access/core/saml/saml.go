package saml

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/configdoc"
	"github.com/weaveplatform/artifactweave/internal/platform/settings"
	"github.com/weaveplatform/artifactweave/internal/platform/tx"
)

var (
	// ErrNotFound reports a setting that does not exist.
	ErrNotFound = errors.New("saml: no SAML setting has that name")
	// ErrExists reports a create whose name is taken. It matches
	// kernel.ErrInvalid: Access answers it 400, as it does for LDAP.
	ErrExists = fmt.Errorf("saml: a SAML setting with that name already exists: %w", kernel.ErrInvalid)
)

// generalKey is the one key of the general document.
const generalKey = "general"

// document is the stored form of a setting: the Access wire form plus the
// revision that sign-in caches by. The certificate is public, so nothing
// here is sealed (research 05, "SAML settings").
type document struct {
	Name                      string   `json:"name"`
	EnableIntegration         bool     `json:"enable_integration"`
	LoginURL                  string   `json:"login_url"`
	LogoutURL                 string   `json:"logout_url"`
	Certificate               string   `json:"certificate"`
	ServiceProviderName       string   `json:"service_provider_name"`
	AutoUserCreation          bool     `json:"auto_user_creation"`
	AllowUserToAccessProfile  bool     `json:"allow_user_to_access_profile"`
	AutoRedirect              bool     `json:"auto_redirect"`
	SyncGroups                bool     `json:"sync_groups"`
	UseEncryptedAssertion     bool     `json:"use_encrypted_assertion"`
	VerifyAudienceRestriction bool     `json:"verify_audience_restriction"`
	GroupAttribute            string   `json:"group_attribute"`
	EmailAttribute            string   `json:"email_attribute"`
	NameIDAttribute           string   `json:"name_id_attribute"`
	LDAPGroupSettings         []string `json:"ldap_group_settings,omitempty"`
	Revision                  string   `json:"revision"`
}

type generalDocument struct {
	Enable   bool   `json:"enable"`
	Revision string `json:"revision"`
	// SPKeyCreated is when the sealed SP key was generated, the derived
	// certificate's NotBefore (RFC 3339, whole seconds); "" until then.
	SPKeyCreated string `json:"sp_key_created,omitempty"`
}

func toDocument(s accessapi.SAMLSetting, revision string) document {
	return document{
		Name: s.Name, EnableIntegration: s.EnableIntegration, LoginURL: s.LoginURL, LogoutURL: s.LogoutURL,
		Certificate: s.Certificate, ServiceProviderName: s.ServiceProviderName,
		AutoUserCreation: s.AutoUserCreation, AllowUserToAccessProfile: s.AllowUserToAccessProfile,
		AutoRedirect: s.AutoRedirect, SyncGroups: s.SyncGroups, UseEncryptedAssertion: s.UseEncryptedAssertion,
		VerifyAudienceRestriction: s.VerifyAudienceRestriction, GroupAttribute: s.GroupAttribute,
		EmailAttribute: s.EmailAttribute, NameIDAttribute: s.NameIDAttribute,
		LDAPGroupSettings: s.LDAPGroupSettings, Revision: revision,
	}
}

func (d document) setting() accessapi.SAMLSetting {
	return accessapi.SAMLSetting{
		Name: d.Name, EnableIntegration: d.EnableIntegration, LoginURL: d.LoginURL, LogoutURL: d.LogoutURL,
		Certificate: d.Certificate, ServiceProviderName: d.ServiceProviderName,
		AutoUserCreation: d.AutoUserCreation, AllowUserToAccessProfile: d.AllowUserToAccessProfile,
		AutoRedirect: d.AutoRedirect, SyncGroups: d.SyncGroups, UseEncryptedAssertion: d.UseEncryptedAssertion,
		VerifyAudienceRestriction: d.VerifyAudienceRestriction, GroupAttribute: d.GroupAttribute,
		EmailAttribute: d.EmailAttribute, NameIDAttribute: d.NameIDAttribute,
		LDAPGroupSettings: d.LDAPGroupSettings,
	}
}

// Defaults is a new setting before its fields are applied: enabled, users
// created on first sign-in, profile access and audience verification on, the
// rest off or empty. These are platform_saml_settings v2.2.11's schema
// defaults, so a setting created with few fields reads back as the provider
// plans it.
func Defaults(name string) accessapi.SAMLSetting {
	return accessapi.SAMLSetting{
		Name: name, EnableIntegration: true, AutoUserCreation: true,
		AllowUserToAccessProfile: true, VerifyAudienceRestriction: true,
	}
}

// Merge applies a change's set fields to s.
func Merge(s accessapi.SAMLSetting, ch accessapi.SAMLChange) accessapi.SAMLSetting {
	set := func(dst *string, src *string) {
		if src != nil {
			*dst = *src
		}
	}
	flag := func(dst *bool, src *bool) {
		if src != nil {
			*dst = *src
		}
	}
	flag(&s.EnableIntegration, ch.EnableIntegration)
	set(&s.LoginURL, ch.LoginURL)
	set(&s.LogoutURL, ch.LogoutURL)
	set(&s.Certificate, ch.Certificate)
	set(&s.ServiceProviderName, ch.ServiceProviderName)
	flag(&s.AutoUserCreation, ch.AutoUserCreation)
	flag(&s.AllowUserToAccessProfile, ch.AllowUserToAccessProfile)
	flag(&s.AutoRedirect, ch.AutoRedirect)
	flag(&s.SyncGroups, ch.SyncGroups)
	flag(&s.UseEncryptedAssertion, ch.UseEncryptedAssertion)
	flag(&s.VerifyAudienceRestriction, ch.VerifyAudienceRestriction)
	set(&s.GroupAttribute, ch.GroupAttribute)
	set(&s.EmailAttribute, ch.EmailAttribute)
	set(&s.NameIDAttribute, ch.NameIDAttribute)
	if ch.LDAPGroupSettings != nil {
		// An empty list is stored as none, so what a client sends and reads
		// back agree whether it sent [] or left the field out.
		s.LDAPGroupSettings = append([]string(nil), *ch.LDAPGroupSettings...)
		if len(s.LDAPGroupSettings) == 0 {
			s.LDAPGroupSettings = nil
		}
	}
	return s
}

// Service manages the SAML settings, stored as configuration documents of
// kind configdoc.ConfigSAML, and the general switch and sealed SP key, one
// document of kind configdoc.ConfigSAMLGeneral. Every method but Snapshot
// and SPKey joins the transaction ctx carries; its caller holds the
// administration guard across its authority check and the write, as the
// HTTP adapter and the descriptor do.
type Service struct {
	// Configs holds the settings and the general document.
	Configs configdoc.ConfigStore
	// Settings holds the internal password switch, which a write that leaves
	// an enabled setting under the enabled general switch turns off while it
	// was never written (defaultInternalPasswordsOff), as ldap.Service does.
	// Nil leaves the switch alone.
	Settings settings.SettingsStore
	// LDAPGroups reports whether an LDAP group setting of that name exists,
	// in ctx's transaction. Nil means none does.
	LDAPGroups func(ctx context.Context, name string) (bool, error)
	// Tx and Guard give Snapshot its own guarded transaction, and SPKey one
	// that may write the key.
	Tx interface {
		tx.Runner
		tx.ReadRunner
	}
	Guard func(context.Context) error
	// Now stamps writes; nil means time.Now.
	Now func() time.Time
	// Random draws revisions; nil means crypto/rand.
	Random io.Reader
}

// stored is a setting as read.
type stored struct {
	setting  accessapi.SAMLSetting
	revision string
}

func (s Service) now() time.Time {
	if s.Now == nil {
		return time.Now()
	}
	return s.Now()
}

func (s Service) random() io.Reader {
	if s.Random == nil {
		return rand.Reader
	}
	return s.Random
}

func decode(d configdoc.ConfigDocument) (stored, error) {
	var doc document
	if err := json.Unmarshal(d.Document, &doc); err != nil {
		return stored{}, fmt.Errorf("saml: setting %s: %w", d.Key, kernel.ErrStore)
	}
	if doc.Name != d.Key {
		return stored{}, fmt.Errorf("saml: setting %s names %s: %w", d.Key, doc.Name, kernel.ErrStore)
	}
	return stored{setting: doc.setting(), revision: doc.Revision}, nil
}

func (s Service) load(ctx context.Context, name string) (stored, bool, error) {
	d, err := s.Configs.Get(ctx, configdoc.ConfigSAML, name)
	if errors.Is(err, kernel.ErrNotFound) {
		return stored{}, false, nil
	}
	if err != nil {
		return stored{}, false, fmt.Errorf("saml: read setting %s: %w", name, err)
	}
	st, err := decode(d)
	return st, err == nil, err
}

func (s Service) all(ctx context.Context) ([]stored, error) {
	docs, err := s.Configs.List(ctx, configdoc.ConfigSAML)
	if err != nil {
		return nil, fmt.Errorf("saml: list settings: %w", err)
	}
	out := make([]stored, 0, len(docs))
	for _, d := range docs {
		st, err := decode(d)
		if err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	return out, nil
}

// List returns every setting by name.
func (s Service) List(ctx context.Context) ([]accessapi.SAMLSetting, error) {
	all, err := s.all(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]accessapi.SAMLSetting, 0, len(all))
	for _, st := range all {
		out = append(out, st.setting)
	}
	return out, nil
}

// Get returns one setting; ErrNotFound when there is none.
func (s Service) Get(ctx context.Context, name string) (accessapi.SAMLSetting, error) {
	st, found, err := s.load(ctx, name)
	switch {
	case err != nil:
		return accessapi.SAMLSetting{}, err
	case !found:
		return accessapi.SAMLSetting{}, ErrNotFound
	}
	return st.setting, nil
}

// Create stores a new setting: Defaults with the change's fields. A name in
// use is ErrExists.
func (s Service) Create(ctx context.Context, ch accessapi.SAMLChange) (accessapi.SAMLSetting, error) {
	if _, found, err := s.load(ctx, ch.Name); err != nil {
		return accessapi.SAMLSetting{}, err
	} else if found {
		return accessapi.SAMLSetting{}, ErrExists
	}
	return s.write(ctx, Defaults(ch.Name), ch, nil)
}

// Replace updates a setting with the change's set fields: a field the change
// leaves out keeps its stored value, as the Access PUT of LDAP does.
// ErrNotFound when there is no setting.
func (s Service) Replace(ctx context.Context, ch accessapi.SAMLChange) (accessapi.SAMLSetting, error) {
	cur, found, err := s.load(ctx, ch.Name)
	switch {
	case err != nil:
		return accessapi.SAMLSetting{}, err
	case !found:
		return accessapi.SAMLSetting{}, ErrNotFound
	}
	return s.write(ctx, cur.setting, ch, nil)
}

func (s Service) write(
	ctx context.Context,
	base accessapi.SAMLSetting,
	ch accessapi.SAMLChange,
	groups []string,
) (accessapi.SAMLSetting, error) {
	setting := Merge(base, ch)
	if err := s.validate(ctx, setting, groups); err != nil {
		return accessapi.SAMLSetting{}, err
	}
	return setting, s.put(ctx, setting)
}

func (s Service) put(ctx context.Context, setting accessapi.SAMLSetting) error {
	if err := s.store(ctx, setting); err != nil {
		return err
	}
	// A setting write is one of the SP key's first needs: the administrator
	// who writes one next uploads the SP metadata, which carries it.
	if _, err := s.ensureSPKey(ctx); err != nil {
		return err
	}
	if !setting.EnableIntegration {
		return nil
	}
	g, err := s.readGeneral(ctx)
	if err != nil {
		return err
	}
	if g.doc.Enable {
		return s.defaultInternalPasswordsOff(ctx)
	}
	return nil
}

func (s Service) store(ctx context.Context, setting accessapi.SAMLSetting) error {
	revision, err := s.revision()
	if err != nil {
		return err
	}
	body, err := json.Marshal(toDocument(setting, revision))
	if err != nil {
		return fmt.Errorf("saml: encode setting %s: %w", setting.Name, err)
	}
	if err := s.Configs.Put(ctx, configdoc.ConfigDocument{
		Kind: configdoc.ConfigSAML, Key: setting.Name, Enabled: setting.EnableIntegration,
		Document: body, Updated: s.now(),
	}); err != nil {
		return fmt.Errorf("saml: write setting %s: %w", setting.Name, err)
	}
	return nil
}

// revision draws a fresh random revision, random rather than a counter so a
// setting deleted and created again never repeats one a client has cached.
func (s Service) revision() (string, error) {
	b := make([]byte, 16)
	if _, err := io.ReadFull(s.random(), b); err != nil {
		return "", fmt.Errorf("saml: draw revision: %w", err)
	}
	return hex.EncodeToString(b), nil
}

// Delete removes a setting; ErrNotFound when there is none.
func (s Service) Delete(ctx context.Context, name string) error {
	err := s.Configs.Delete(ctx, configdoc.ConfigSAML, name)
	if errors.Is(err, kernel.ErrNotFound) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("saml: delete setting %s: %w", name, err)
	}
	return nil
}

// General returns the instance-wide switch. CertificatePresent is true once
// the SP key has been generated.
func (s Service) General(ctx context.Context) (accessapi.SAMLGeneral, error) {
	g, err := s.readGeneral(ctx)
	return accessapi.SAMLGeneral{Enable: g.doc.Enable, CertificatePresent: g.key != ""}, err
}

// SetGeneral stores the instance-wide switch with a new revision, keeping
// the SP key. Switching it on while a setting is enabled applies the
// internal password default, as an enabled setting's write does.
func (s Service) SetGeneral(ctx context.Context, enable bool) error {
	revision, err := s.revision()
	if err != nil {
		return err
	}
	g, err := s.readGeneral(ctx)
	if err != nil {
		return err
	}
	g.doc.Enable, g.doc.Revision = enable, revision
	if err := s.writeGeneral(ctx, g); err != nil {
		return err
	}
	if !enable {
		return nil
	}
	all, err := s.all(ctx)
	if err != nil {
		return err
	}
	for _, st := range all {
		if st.setting.EnableIntegration {
			return s.defaultInternalPasswordsOff(ctx)
		}
	}
	return nil
}

// defaultInternalPasswordsOff writes the internal password switch off when
// it was never written: "Enabling single sign-on authentication now
// disables internal password authentication by default" (7.104.5), the rule
// ldap.Service applies to LDAP. An administrator's value is never
// overwritten. With native login off no SAML setting signs anyone in, so the
// next login's force-on (authn) writes the switch back on: the default lasts
// only while SAML can sign someone in, which keeps the local administrator's
// fallback (research 05, "SAML sign-in").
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
		return fmt.Errorf("saml: read the internal password switch: %w", err)
	}
	if err := s.Settings.Put(ctx, settings.SettingBasicAuthEnabled, false); err != nil {
		return fmt.Errorf("saml: turn internal password login off: %w", err)
	}
	return nil
}
