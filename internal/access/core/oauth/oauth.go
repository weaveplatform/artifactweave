package oauth

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/configdoc"
	"github.com/weaveplatform/artifactweave/internal/platform/settings"
	"github.com/weaveplatform/artifactweave/internal/platform/tx"
)

// secretName is the sealed secret's name; the document never holds it.
const secretName = "secret"

// generalKey is the one key of the switches' document.
const generalKey = "general"

// providerDoc is the stored form of a provider: its settings without the
// client secret, and the revision that sign-in caches by.
type providerDoc struct {
	Name     string `json:"name"`
	Enabled  bool   `json:"enabled"`
	Type     string `json:"provider_type"`
	ClientID string `json:"id"`
	APIURL   string `json:"api_url"`
	AuthURL  string `json:"auth_url"`
	TokenURL string `json:"token_url"`
	Domain   string `json:"domain,omitempty"`
	Revision string `json:"revision"`
}

type generalDoc struct {
	EnableIntegration        bool   `json:"enable_integration"`
	PersistUsers             bool   `json:"persist_users"`
	AllowUserToAccessProfile bool   `json:"allow_user_to_access_profile"`
	Revision                 string `json:"revision"`
}

// Defaults is a provider before its fields are applied: enabled, as the
// artifactory_oauth_settings schema defaults it. The switches default to off,
// as that resource's delete body writes them.
func Defaults(name string) accessapi.OAuthProvider {
	return accessapi.OAuthProvider{Name: name, Enabled: true}
}

// Merge applies a change's set fields to p.
func Merge(p accessapi.OAuthProvider, ch accessapi.OAuthProviderChange) accessapi.OAuthProvider {
	set := func(dst *string, src *string) {
		if src != nil {
			*dst = *src
		}
	}
	if ch.Enabled != nil {
		p.Enabled = *ch.Enabled
	}
	set(&p.Type, ch.Type)
	set(&p.ClientID, ch.ClientID)
	set(&p.APIURL, ch.APIURL)
	set(&p.AuthURL, ch.AuthURL)
	set(&p.TokenURL, ch.TokenURL)
	set(&p.Domain, ch.Domain)
	return p
}

// Service manages the OAuth SSO settings, stored as configuration documents
// of kinds configdoc.ConfigOAuth (one per provider, with the client secret
// as its sealed secret) and configdoc.ConfigOAuthGeneral. Every method but
// Snapshot joins the transaction ctx carries; its caller holds the
// administration guard across its authority check and the write, as the HTTP
// adapter and the descriptor do. A write that leaves a provider signing in
// writes a never-written internal password switch off (Apply).
type Service struct {
	// Configs holds the documents.
	Configs configdoc.ConfigStore
	// Tx and Guard give Snapshot its own guarded transaction.
	Tx    tx.ReadRunner
	Guard func(context.Context) error
	// Now stamps writes; nil means time.Now.
	Now func() time.Time
	// Random draws revisions; nil means crypto/rand.
	Random io.Reader
	// InternalPasswords holds the internal password switch, which a write
	// leaving a provider signing in turns off when it was never written;
	// nil writes nothing.
	InternalPasswords settings.SettingsStore
	// SignIn is whether browser sign-in can exist (accessapi.Settings.
	// SignInAvailable): without it no provider signs anyone in, so none
	// turns internal passwords off.
	SignIn bool
}

// SignsIn reports whether p signs anyone in under g when browser sign-in
// can exist (signIn). It is the one predicate both the internal password
// default (Apply) and sign-in's federated provider read, so the switch a
// write turns off is never turned back on by the next login (OAUTH-02).
func SignsIn(g accessapi.OAuthGeneral, p accessapi.OAuthProvider, signIn bool) bool {
	return signIn && g.EnableIntegration && p.Enabled
}

type storedGeneral struct {
	general  accessapi.OAuthGeneral
	revision string
}

type storedProvider struct {
	provider accessapi.OAuthProvider
	secret   string
	revision string
}

func (s Service) now() time.Time {
	if s.Now == nil {
		return time.Now()
	}
	return s.Now()
}

func (s Service) loadGeneral(ctx context.Context) (storedGeneral, error) {
	d, err := s.Configs.Get(ctx, configdoc.ConfigOAuthGeneral, generalKey)
	if errors.Is(err, kernel.ErrNotFound) {
		return storedGeneral{}, nil
	}
	if err != nil {
		return storedGeneral{}, fmt.Errorf("oauth: read the switches: %w", err)
	}
	var doc generalDoc
	if err := json.Unmarshal(d.Document, &doc); err != nil {
		return storedGeneral{}, fmt.Errorf("oauth: the switches: %w", kernel.ErrStore)
	}
	return storedGeneral{
		general: accessapi.OAuthGeneral{
			EnableIntegration: doc.EnableIntegration, PersistUsers: doc.PersistUsers,
			AllowUserToAccessProfile: doc.AllowUserToAccessProfile,
		},
		revision: doc.Revision,
	}, nil
}

func decode(d configdoc.ConfigDocument) (storedProvider, error) {
	var doc providerDoc
	if err := json.Unmarshal(d.Document, &doc); err != nil {
		return storedProvider{}, fmt.Errorf("oauth: provider %s: %w", d.Key, kernel.ErrStore)
	}
	if doc.Name != d.Key {
		return storedProvider{}, fmt.Errorf("oauth: provider %s names %s: %w", d.Key, doc.Name, kernel.ErrStore)
	}
	return storedProvider{
		provider: accessapi.OAuthProvider{
			Name: doc.Name, Enabled: doc.Enabled, Type: doc.Type, ClientID: doc.ClientID,
			APIURL: doc.APIURL, AuthURL: doc.AuthURL, TokenURL: doc.TokenURL, Domain: doc.Domain,
		},
		secret:   d.Secrets[secretName],
		revision: doc.Revision,
	}, nil
}

// providers returns every provider, by name.
func (s Service) providers(ctx context.Context) ([]storedProvider, error) {
	docs, err := s.Configs.List(ctx, configdoc.ConfigOAuth)
	if err != nil {
		return nil, fmt.Errorf("oauth: list providers: %w", err)
	}
	out := make([]storedProvider, 0, len(docs))
	for _, d := range docs {
		st, err := decode(d)
		if err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	slices.SortFunc(out, func(a, b storedProvider) int { return strings.Compare(a.provider.Name, b.provider.Name) })
	return out, nil
}

// Settings returns the switches and every provider, by name, never a secret.
func (s Service) Settings(ctx context.Context) (accessapi.OAuthGeneral, []accessapi.OAuthProvider, error) {
	gen, err := s.loadGeneral(ctx)
	if err != nil {
		return accessapi.OAuthGeneral{}, nil, err
	}
	all, err := s.providers(ctx)
	if err != nil {
		return accessapi.OAuthGeneral{}, nil, err
	}
	out := make([]accessapi.OAuthProvider, 0, len(all))
	for _, st := range all {
		out = append(out, st.provider)
	}
	return gen.general, out, nil
}

// revision draws a fresh random revision. It is random rather than a counter
// so a provider deleted and created again never repeats one sign-in has
// cached, and rather than a digest so it reveals nothing of the secret.
func (s Service) revision() (string, error) {
	r := s.Random
	if r == nil {
		r = rand.Reader
	}
	b := make([]byte, 16)
	if _, err := io.ReadFull(r, b); err != nil {
		return "", fmt.Errorf("oauth: draw revision: %w", err)
	}
	return hex.EncodeToString(b), nil
}

// planned is one change worked out against the stored state.
type planned struct {
	result    accessapi.OAuthResult
	general   accessapi.OAuthGeneral
	writeGen  bool
	puts      []plannedProvider
	deletions []string
}

type plannedProvider struct {
	provider accessapi.OAuthProvider
	secret   string
}

// Plan works out the change against the stored settings, field by field: a
// change to a stored provider keeps what it omits, secret included, and one
// that creates a provider starts from Defaults. Nothing is written.
func (s Service) Plan(ctx context.Context, ch accessapi.OAuthChange) (accessapi.OAuthResult, error) {
	p, err := s.plan(ctx, ch)
	return p.result, err
}

func (s Service) plan(ctx context.Context, ch accessapi.OAuthChange) (planned, error) {
	out := planned{result: accessapi.OAuthResult{Providers: map[string]accessapi.OAuthOutcome{}}}
	gen, err := s.loadGeneral(ctx)
	if err != nil {
		return planned{}, err
	}
	out.general = gen.general
	flag := func(dst *bool, src *bool) {
		if src != nil {
			*dst = *src
		}
	}
	flag(&out.general.EnableIntegration, ch.EnableIntegration)
	flag(&out.general.PersistUsers, ch.PersistUsers)
	flag(&out.general.AllowUserToAccessProfile, ch.AllowUserToAccessProfile)
	if out.general != gen.general {
		out.writeGen = true
		out.result.General = accessapi.OAuthUpdated
		if gen.revision == "" {
			// Never written: the stored state was the all-off default.
			out.result.General = accessapi.OAuthCreated
		}
	}
	if ch.Providers == nil {
		return out, nil
	}
	all, err := s.providers(ctx)
	if err != nil {
		return planned{}, err
	}
	have := make(map[string]storedProvider, len(all))
	for _, st := range all {
		have[st.provider.Name] = st
	}
	named := *ch.Providers
	for _, name := range slices.Sorted(maps.Keys(named)) {
		cur, found := have[name]
		if named[name] == nil {
			// A null entry deletes the provider; one that is not stored has
			// nothing to delete.
			if found {
				out.deletions = append(out.deletions, name)
				out.result.Providers[name] = accessapi.OAuthDeleted
			}
			continue
		}
		base := Defaults(name)
		if found {
			base = cur.provider
		}
		pr, secret, err := prepare(base, *named[name], cur.secret)
		if err != nil {
			return planned{}, err
		}
		switch {
		case !found:
			out.result.Providers[name] = accessapi.OAuthCreated
		case pr != cur.provider || secret != cur.secret:
			out.result.Providers[name] = accessapi.OAuthUpdated
		default:
			out.result.Providers[name] = accessapi.OAuthUnchanged
			continue
		}
		out.puts = append(out.puts, plannedProvider{provider: pr, secret: secret})
	}
	// The present set is the complete one: whatever it leaves out goes.
	for _, st := range all {
		if _, kept := named[st.provider.Name]; !kept {
			out.deletions = append(out.deletions, st.provider.Name)
			out.result.Providers[st.provider.Name] = accessapi.OAuthDeleted
		}
	}
	return out, nil
}

// prepare merges a change into base and its secret into the stored one, then
// validates the result.
func prepare(
	base accessapi.OAuthProvider,
	ch accessapi.OAuthProviderChange,
	secret string,
) (accessapi.OAuthProvider, string, error) {
	p := Merge(base, ch)
	if ch.Secret != nil {
		if *ch.Secret == "" {
			// Every documented type has a secret, and the YAML has no
			// PKCE-only field, so clearing it would store a provider that
			// cannot sign in.
			return p, "", refuse(p.Name, FieldSecret, "must not be empty; leave it out to keep the stored secret")
		}
		secret = *ch.Secret
	}
	if err := validate(p, secret != ""); err != nil {
		return p, "", err
	}
	return p, secret, nil
}

// Apply plans the change as Plan does and writes what it changes, so
// applying the same settings again writes nothing and keeps every revision.
func (s Service) Apply(ctx context.Context, ch accessapi.OAuthChange) (accessapi.OAuthResult, error) {
	p, err := s.plan(ctx, ch)
	if err != nil {
		return accessapi.OAuthResult{}, err
	}
	if p.writeGen {
		if err := s.putGeneral(ctx, p.general); err != nil {
			return accessapi.OAuthResult{}, err
		}
	}
	for _, pr := range p.puts {
		if err := s.putProvider(ctx, pr); err != nil {
			return accessapi.OAuthResult{}, err
		}
	}
	for _, name := range p.deletions {
		if err := s.Configs.Delete(ctx, configdoc.ConfigOAuth, name); err != nil &&
			!errors.Is(err, kernel.ErrNotFound) {
			return accessapi.OAuthResult{}, fmt.Errorf("oauth: delete provider %s: %w", name, err)
		}
	}
	if p.writeGen || len(p.puts) > 0 {
		if err := s.defaultInternalPasswordsOff(ctx); err != nil {
			return accessapi.OAuthResult{}, err
		}
	}
	return p.result, nil
}

// defaultInternalPasswordsOff writes the internal password switch off when
// the settings now written leave a provider signing in and the switch was
// never written: "Enabling OAuth disables internal password authentication
// by default" (JFrog's OAuth SSO page), as ldap.Service does for LDAP. An
// administrator's own value, on or off, is kept. Turning it back on once no
// provider signs in is the authenticator's and LDAP's force-on (ID-02),
// which count the same providers through SignsIn. It joins the write's
// transaction, so both commit or roll back together.
func (s Service) defaultInternalPasswordsOff(ctx context.Context) error {
	if s.InternalPasswords == nil {
		return nil
	}
	gen, all, err := s.Settings(ctx)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(all, func(p accessapi.OAuthProvider) bool { return SignsIn(gen, p, s.SignIn) }) {
		return nil
	}
	var on bool
	switch err := s.InternalPasswords.Get(ctx, settings.SettingBasicAuthEnabled, &on); {
	case err == nil:
		return nil
	case !errors.Is(err, kernel.ErrNotFound):
		return fmt.Errorf("oauth: read the internal password switch: %w", err)
	}
	if err := s.InternalPasswords.Put(ctx, settings.SettingBasicAuthEnabled, false); err != nil {
		return fmt.Errorf("oauth: turn internal password login off: %w", err)
	}
	return nil
}

func (s Service) putGeneral(ctx context.Context, g accessapi.OAuthGeneral) error {
	revision, err := s.revision()
	if err != nil {
		return err
	}
	body, err := json.Marshal(generalDoc{
		EnableIntegration: g.EnableIntegration, PersistUsers: g.PersistUsers,
		AllowUserToAccessProfile: g.AllowUserToAccessProfile, Revision: revision,
	})
	if err != nil {
		return fmt.Errorf("oauth: encode the switches: %w", err)
	}
	if err := s.Configs.Put(ctx, configdoc.ConfigDocument{
		Kind: configdoc.ConfigOAuthGeneral, Key: generalKey, Enabled: g.EnableIntegration,
		Document: body, Updated: s.now(),
	}); err != nil {
		return fmt.Errorf("oauth: write the switches: %w", err)
	}
	return nil
}

func (s Service) putProvider(ctx context.Context, pr plannedProvider) error {
	revision, err := s.revision()
	if err != nil {
		return err
	}
	p := pr.provider
	body, err := json.Marshal(providerDoc{
		Name: p.Name, Enabled: p.Enabled, Type: p.Type, ClientID: p.ClientID, APIURL: p.APIURL,
		AuthURL: p.AuthURL, TokenURL: p.TokenURL, Domain: p.Domain, Revision: revision,
	})
	if err != nil {
		return fmt.Errorf("oauth: encode provider %s: %w", p.Name, err)
	}
	if err := s.Configs.Put(ctx, configdoc.ConfigDocument{
		Kind: configdoc.ConfigOAuth, Key: p.Name, Enabled: p.Enabled, Document: body,
		Secrets: map[string]string{secretName: pr.secret}, Updated: s.now(),
	}); err != nil {
		return fmt.Errorf("oauth: write provider %s: %w", p.Name, err)
	}
	return nil
}
