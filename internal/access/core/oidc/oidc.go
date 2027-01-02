package oidc

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/weaveplatform/artifactweave/internal/access/core/idtoken"
	"github.com/weaveplatform/artifactweave/internal/access/core/token"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/configdoc"
	"github.com/weaveplatform/artifactweave/internal/platform/tx"
)

var (
	// ErrNotFound reports a provider or mapping that does not exist.
	ErrNotFound = errors.New("oidc: not found")
	// ErrInvalid reports a configuration or exchange request the server
	// refuses as malformed.
	ErrInvalid = errors.New("oidc: invalid")
	// ErrNoMatch reports a verified token that no identity mapping accepts.
	ErrNoMatch = errors.New("oidc: no identity mapping matches the subject token")
	// ErrUnverified reports a subject token that does not verify.
	ErrUnverified = errors.New("oidc: the subject token does not verify")
)

// failureError is an error a client sees: its message alone, without the
// sentinel's name, and it matches its kind and its cause with errors.Is.
type failureError struct {
	kind  error
	msg   string
	cause error
}

func (f failureError) Error() string   { return f.msg }
func (f failureError) Unwrap() []error { return []error{f.kind, f.cause} }

func invalidf(format string, a ...any) error {
	return failureError{kind: ErrInvalid, msg: fmt.Sprintf(format, a...)}
}

func notFoundf(format string, a ...any) error {
	return failureError{kind: ErrNotFound, msg: fmt.Sprintf(format, a...)}
}

// Provider types in the Access vocabulary, which the jfrog/platform
// Terraform provider sends and reads back.
const (
	TypeGeneric          = "Generic OpenID Connect"
	TypeGitHub           = "GitHub"
	TypeGitHubEnterprise = "GitHub Enterprise"
	TypeAzure            = "Azure"
)

// providerTypes maps every accepted spelling, folded to lower case and
// without spaces, to its Access form: the API's own values, the platform
// provider's schema values and the JFrog CLI's --oidc-provider-type values.
var providerTypes = map[string]string{
	"genericopenidconnect": TypeGeneric,
	"generic":              TypeGeneric,
	"genericoidc":          TypeGeneric,
	"github":               TypeGitHub,
	"githubenterprise":     TypeGitHubEnterprise,
	"azure":                TypeAzure,
}

// CanonicalType returns the Access form of a provider type; "" is generic.
func CanonicalType(s string) (string, bool) {
	if s == "" {
		return TypeGeneric, true
	}
	t, ok := providerTypes[strings.ToLower(strings.ReplaceAll(s, " ", ""))]
	return t, ok
}

// namePattern is the jfrog/platform provider's rule for provider and mapping
// names: no spaces or punctuation, so a name is a single path segment.
var namePattern = regexp.MustCompile(`^[^ !@#$%^&*()+={}\[\]:;'"<>,./?~` + "`" + `|\\]{1,255}$`)

func validName(kind, name string) error {
	if !namePattern.MatchString(name) {
		return invalidf(
			"%s name %q must be 1 to 255 characters without spaces or punctuation",
			kind,
			name,
		)
	}
	return nil
}

// Provider is an OIDC provider in its wire form.
type Provider struct {
	Name                          *string `json:"name,omitempty"`
	IssuerURL                     *string `json:"issuer_url,omitempty"`
	Audience                      *string `json:"audience,omitempty"`
	Description                   *string `json:"description,omitempty"`
	ProviderType                  *string `json:"provider_type,omitempty"`
	TokenIssuer                   *string `json:"token_issuer,omitempty"`
	EnablePermissiveConfiguration *bool   `json:"enable_permissive_configuration,omitempty"`
	UseDefaultProxy               *bool   `json:"use_default_proxy,omitempty"`
	AzureAppID                    *string `json:"azure_app_id,omitempty"`
	Organization                  *string `json:"organization,omitempty"`
	ProjectKey                    *string `json:"project_key,omitempty"`
}

func str(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func flag(p *bool) bool { return p != nil && *p }

// Type is the provider's type in the Access vocabulary.
func (p Provider) Type() string {
	t, _ := CanonicalType(str(p.ProviderType))
	return t
}

// validate checks p and stores its type in the Access form.
func (p *Provider) validate() error {
	if err := validName("provider", str(p.Name)); err != nil {
		return err
	}
	u, err := url.Parse(str(p.IssuerURL))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return invalidf("issuer_url must be an http or https URL")
	}
	t, ok := CanonicalType(str(p.ProviderType))
	if !ok {
		return invalidf("provider_type %q is not one of %q, %q, %q or %q",
			str(p.ProviderType), TypeGeneric, TypeGitHub, TypeGitHubEnterprise, TypeAzure)
	}
	p.ProviderType = &t
	org := str(p.Organization)
	switch t {
	case TypeGitHub:
		if org == "" && !flag(p.EnablePermissiveConfiguration) {
			return invalidf("organization is required for a GitHub provider " +
				"unless enable_permissive_configuration is true")
		}
	case TypeGeneric, TypeAzure:
		if org != "" {
			return invalidf("organization applies to GitHub providers only")
		}
	}
	return nil
}

// TokenSpec shapes the access token a mapping issues.
type TokenSpec struct {
	Username             *string  `json:"username,omitempty"`
	UsernamePattern      *string  `json:"username_pattern,omitempty"`
	GroupsPattern        *string  `json:"groups_pattern,omitempty"`
	GroupsPatterns       []string `json:"groups_patterns,omitempty"`
	ResourceScopePattern *string  `json:"resource_scope_pattern,omitempty"`
	Scope                *string  `json:"scope,omitempty"`
	Audience             *string  `json:"audience,omitempty"`
	ExpiresIn            *int64   `json:"expires_in,omitempty"`
	SelfRevocable        *bool    `json:"self_revocable,omitempty"`
	// OldResourcePattern is the name ResourceScopePattern had here before it took
	// JFrog's. A request that sends it is refused, because dropping the field in
	// silence would issue tokens without the limit it names. A stored document
	// holds both names (putMapping), so a node of an earlier release keeps the
	// limit during a rolling upgrade; no mapping read from the store has it.
	OldResourcePattern *string `json:"resource_pattern,omitempty"`
}

// Mapping is an identity mapping in its wire form. ProjectKey is set by the
// server, from a project role in the scope.
type Mapping struct {
	Name        *string        `json:"name,omitempty"`
	Description *string        `json:"description,omitempty"`
	Priority    *int           `json:"priority,omitempty"`
	Claims      map[string]any `json:"claims,omitempty"`
	TokenSpec   *TokenSpec     `json:"token_spec,omitempty"`
	ProjectKey  *string        `json:"project_key,omitempty"`
}

// stored is a mapping as kept: the mapping and when it was created, which
// breaks ties between equal priorities.
type stored struct {
	Mapping Mapping `json:"mapping"`
	Created int64   `json:"created"`
}

// MaxExpiry is the longest token a mapping issues: Access limits a mapping's
// expiration time to 24 hours. A longer expires_in is refused when a mapping
// is saved (validateExpiry), and the exchange still cuts it for the mappings that an
// earlier release stored with one.
const MaxExpiry = 24 * time.Hour

// DefaultExpiry is the lifetime of a mapping's token when its spec sets none.
const DefaultExpiry = time.Hour

// validate checks m and derives its project.
func (m *Mapping) validate() error {
	if err := validName("identity mapping", str(m.Name)); err != nil {
		return err
	}
	if m.Priority != nil && *m.Priority < 1 {
		return invalidf("priority must be at least 1")
	}
	ts := m.TokenSpec
	if ts == nil {
		return invalidf("token_spec is required")
	}
	if ts.OldResourcePattern != nil {
		return invalidf("token_spec.resource_pattern is not a field; send resource_scope_pattern")
	}
	if err := ts.validateGroupPatterns(); err != nil {
		return err
	}
	if len(ts.GroupsPatterns) > 0 && ts.GroupsPattern != nil {
		canonical := *ts
		canonical.GroupsPattern = nil
		ts = &canonical
		m.TokenSpec = ts
	}
	for _, p := range []*string{ts.UsernamePattern, ts.GroupsPattern, ts.ResourceScopePattern} {
		if str(p) != "" {
			if _, err := parsePattern(*p); err != nil {
				return err
			}
		}
	}
	if err := ts.validateExpiry(); err != nil {
		return err
	}
	var sc kernel.Scope
	if str(ts.Scope) != "" {
		var err error
		if sc, err = kernel.ParseScope(*ts.Scope); err != nil {
			return invalidf("token_spec.scope: %v", err)
		}
	}
	if err := combinable(ts, sc); err != nil {
		return err
	}
	named := str(ts.Username) != "" || str(ts.UsernamePattern) != ""
	// A resource_scope_pattern only narrows (mappedScope), so it too needs a user,
	// groups or project roles whose permissions it narrows.
	if !named && !hasKind(sc, kernel.ScopeGroups) && !hasKind(sc, kernel.ScopeRoles) &&
		str(ts.GroupsPattern) == "" && len(ts.GroupsPatterns) == 0 {
		return invalidf("token_spec needs username, username_pattern, a groups or project " +
			"roles scope, groups_pattern or groups_patterns")
	}
	m.ProjectKey = nil
	for _, e := range sc.Entries {
		if e.Kind == kernel.ScopeRoles {
			// "Only one project key is allowed per mapping" (Manage
			// Project-Scoped Identity Mappings). Keeping the last project
			// instead would file the mapping, and the tokens it issues,
			// under one project while its scope still names roles in
			// another.
			if m.ProjectKey != nil && *m.ProjectKey != e.Project {
				return invalidf("token_spec.scope names project roles in '%s' and '%s'; "+
					"only one project key is allowed per mapping", *m.ProjectKey, e.Project)
			}
			project := e.Project
			m.ProjectKey = &project
		}
		// Without a user name the token's subject is synthetic, which only
		// the groups or project roles its scope names give permissions to.
		// A project roles mapping commonly has no user: the jfrog/platform
		// provider's documented example sends none.
		if !named && e.Kind != kernel.ScopeGroups && e.Kind != kernel.ScopeRoles {
			return invalidf("token_spec.username is required unless the scope names only " +
				"groups or project roles")
		}
	}
	return nil
}

// validateExpiry checks the lifetime of the tokens, unset for DefaultExpiry.
func (ts *TokenSpec) validateExpiry() error {
	const limit = int64(MaxExpiry / time.Second)
	switch {
	case ts.ExpiresIn == nil:
		return nil
	case *ts.ExpiresIn < 1:
		return invalidf("token_spec.expires_in must be at least 1 second")
	case *ts.ExpiresIn > limit:
		// Refused, as captured on JFrog 7.184.0. Cutting it in silence would
		// leave an administrator believing in a lifetime no token has.
		return invalidf("token_spec.expires_in must be at most %d seconds", limit)
	}
	return nil
}

func (ts *TokenSpec) validateGroupPatterns() error {
	const maxPatterns, maxChars = 10, 2048
	if len(ts.GroupsPatterns) == 0 {
		return nil
	}
	if len(ts.GroupsPatterns) > maxPatterns {
		return invalidf("groups_patterns allows at most %d patterns, got %d", maxPatterns, len(ts.GroupsPatterns))
	}
	if strings.TrimSpace(str(ts.GroupsPattern)) != "" {
		return invalidf("groups_pattern and groups_patterns cannot be combined")
	}
	seen := make(map[string]bool, len(ts.GroupsPatterns))
	for i, pattern := range ts.GroupsPatterns {
		key := strings.TrimSpace(pattern)
		switch {
		case key == "":
			return invalidf("groups_patterns[%d] must be a non-blank string", i)
		case utf8.RuneCountInString(pattern) > maxChars:
			return invalidf("groups_patterns[%d] exceeds %d characters", i, maxChars)
		case seen[key]:
			return invalidf("groups_patterns[%d] duplicates an earlier pattern", i)
		}
		seen[key] = true
	}
	return nil
}

// combinable applies the page's table of the token scopes one mapping may
// combine (research 21): admin combines with nothing, a username with a user
// pattern and groups with a groups pattern do not combine, and every other
// pair does.
//
// An applied-permissions/user scope beside a user pattern is accepted, as
// captured on JFrog 7.184.0: the token acts as the user that the pattern
// yields either way, since mappedScope adds that scope to the pattern alone.
// It adds none to project roles, so there the pair would give a token the
// user's own permissions that the pattern alone does not. That was not
// captured, and stays refused [I].
func combinable(ts *TokenSpec, sc kernel.Scope) error {
	userDynamic := str(ts.UsernamePattern) != ""
	groupsDynamic := str(ts.GroupsPattern) != "" || len(ts.GroupsPatterns) != 0
	resourceDynamic := str(ts.ResourceScopePattern) != ""
	switch {
	case hasKind(sc, kernel.ScopeAdmin) &&
		(len(sc.Entries) > 1 || userDynamic || groupsDynamic || resourceDynamic):
		return invalidf("token_spec: an admin scope combines with no other scope or pattern")
	case userDynamic && str(ts.Username) != "":
		return invalidf("token_spec: username_pattern does not combine with username")
	case userDynamic && hasKind(sc, kernel.ScopeUser) && hasKind(sc, kernel.ScopeRoles):
		return invalidf(
			"token_spec: username_pattern does not combine with a user scope beside project roles",
		)
	case len(ts.GroupsPatterns) > 0 && hasKind(sc, kernel.ScopeGroups):
		return invalidf("token_spec: groups_patterns does not combine with a groups scope")
	case str(ts.GroupsPattern) != "" && hasKind(sc, kernel.ScopeGroups):
		return invalidf("token_spec: groups_pattern does not combine with a groups scope")
	case resourceDynamic && hasKind(sc, kernel.ScopeArtifact):
		// A token's artifact entries allow the union of what they name, so a
		// claim's entry beside the mapping's own would widen them.
		return invalidf(
			"token_spec: resource_scope_pattern does not combine with artifact entries in the scope",
		)
	}
	return nil
}

func hasKind(sc kernel.Scope, kind kernel.ScopeKind) bool {
	return slices.ContainsFunc(sc.Entries, func(e kernel.ScopeEntry) bool { return e.Kind == kind })
}

// Service manages providers and mappings and exchanges tokens.
type Service struct {
	// Store holds the providers and mappings as configuration documents.
	// Each call joins the transaction ctx carries.
	Store interface {
		tx.Runner
		Configs() configdoc.ConfigStore
	}
	Tokens *token.Service
	Keys   *idtoken.Verifier
	// Now supplies the time; nil means time.Now.
	Now func() time.Time
}

func (s Service) now() time.Time {
	if s.Now == nil {
		return time.Now()
	}
	return s.Now()
}

func (s Service) configs() configdoc.ConfigStore { return s.Store.Configs() }

// Providers returns every provider, by name.
func (s Service) Providers(ctx context.Context) ([]Provider, error) {
	docs, err := s.configs().List(ctx, configdoc.ConfigOIDC)
	if err != nil {
		return nil, fmt.Errorf("oidc: providers: %w", err)
	}
	out := make([]Provider, 0, len(docs))
	for _, d := range docs {
		var p Provider
		if err := json.Unmarshal(d.Document, &p); err != nil {
			return nil, fmt.Errorf("oidc: provider %s: %w", d.Key, err)
		}
		out = append(out, p)
	}
	return out, nil
}

// Provider returns one provider.
func (s Service) Provider(ctx context.Context, name string) (Provider, error) {
	d, err := s.configs().Get(ctx, configdoc.ConfigOIDC, name)
	if errors.Is(err, kernel.ErrNotFound) {
		return Provider{}, notFoundf("OIDC provider '%s' does not exist", name)
	}
	if err != nil {
		return Provider{}, fmt.Errorf("oidc: provider %s: %w", name, err)
	}
	var p Provider
	if err := json.Unmarshal(d.Document, &p); err != nil {
		return Provider{}, fmt.Errorf("oidc: provider %s: %w", name, err)
	}
	return p, nil
}

func (s Service) putProvider(ctx context.Context, p Provider) error {
	doc, err := json.Marshal(p)
	if err != nil {
		return fmt.Errorf("oidc: provider: %w", err)
	}
	err = s.configs().Put(ctx, configdoc.ConfigDocument{
		Kind:     configdoc.ConfigOIDC,
		Key:      str(p.Name),
		Enabled:  true,
		Document: doc,
		Updated:  s.now(),
	})
	if err != nil {
		return fmt.Errorf("oidc: provider %s: %w", str(p.Name), err)
	}
	return nil
}

// CreateProvider adds p; a name in use is invalid, as Access answers 400.
func (s Service) CreateProvider(ctx context.Context, p Provider) (Provider, error) {
	if err := p.validate(); err != nil {
		return Provider{}, err
	}
	if _, err := s.Provider(ctx, str(p.Name)); err == nil {
		return Provider{}, invalidf("an OIDC provider named '%s' already exists", str(p.Name))
	} else if !errors.Is(err, ErrNotFound) {
		return Provider{}, err
	}
	return p, s.putProvider(ctx, p)
}

// UpdateProvider replaces the provider name with p, whose name, when set,
// must be name.
func (s Service) UpdateProvider(ctx context.Context, name string, p Provider) (Provider, error) {
	if p.Name == nil {
		p.Name = &name
	}
	if *p.Name != name {
		return Provider{}, invalidf("the body names '%s', not '%s'", *p.Name, name)
	}
	if err := p.validate(); err != nil {
		return Provider{}, err
	}
	if _, err := s.Provider(ctx, name); err != nil {
		return Provider{}, err
	}
	return p, s.putProvider(ctx, p)
}

// DeleteProvider removes a provider and its mappings.
func (s Service) DeleteProvider(ctx context.Context, name string) error {
	if _, err := s.Provider(ctx, name); err != nil {
		return err
	}
	all, err := s.stored(ctx, name)
	if err != nil {
		return err
	}
	for _, m := range all {
		if err := s.configs().
			Delete(ctx, configdoc.ConfigOIDCMapping, mappingKey(name, str(m.Mapping.Name))); err != nil {
			return fmt.Errorf("oidc: delete mapping: %w", err)
		}
	}
	if err := s.configs().Delete(ctx, configdoc.ConfigOIDC, name); err != nil {
		return fmt.Errorf("oidc: delete provider %s: %w", name, err)
	}
	return nil
}

func mappingKey(provider, name string) string { return provider + "/" + name }

// stored returns a provider's mappings in creation order.
func (s Service) stored(ctx context.Context, provider string) ([]stored, error) {
	docs, err := s.configs().List(ctx, configdoc.ConfigOIDCMapping)
	if err != nil {
		return nil, fmt.Errorf("oidc: mappings: %w", err)
	}
	var out []stored
	for _, d := range docs {
		if !strings.HasPrefix(d.Key, provider+"/") {
			continue
		}
		m, err := decodeStored(d.Document)
		if err != nil {
			return nil, fmt.Errorf("oidc: mapping %s: %w", d.Key, err)
		}
		out = append(out, m)
	}
	slices.SortStableFunc(out, func(a, b stored) int { return cmp.Compare(a.Created, b.Created) })
	return out, nil
}

// Mappings returns a provider's mappings, only project's when it is set.
func (s Service) Mappings(ctx context.Context, provider, project string) ([]Mapping, error) {
	if _, err := s.Provider(ctx, provider); err != nil {
		return nil, err
	}
	all, err := s.stored(ctx, provider)
	if err != nil {
		return nil, err
	}
	out := make([]Mapping, 0, len(all))
	for _, m := range all {
		if project == "" || str(m.Mapping.ProjectKey) == project {
			out = append(out, m.Mapping)
		}
	}
	return out, nil
}

func (s Service) storedMapping(ctx context.Context, provider, name string) (stored, error) {
	if _, err := s.Provider(ctx, provider); err != nil {
		return stored{}, err
	}
	d, err := s.configs().Get(ctx, configdoc.ConfigOIDCMapping, mappingKey(provider, name))
	if errors.Is(err, kernel.ErrNotFound) {
		return stored{}, notFoundf(
			"OIDC provider '%s' has no identity mapping '%s'",
			provider,
			name,
		)
	}
	if err != nil {
		return stored{}, fmt.Errorf("oidc: mapping %s: %w", name, err)
	}
	m, err := decodeStored(d.Document)
	if err != nil {
		return stored{}, fmt.Errorf("oidc: mapping %s: %w", name, err)
	}
	return m, nil
}

// Mapping returns one mapping.
func (s Service) Mapping(ctx context.Context, provider, name string) (Mapping, error) {
	m, err := s.storedMapping(ctx, provider, name)
	return m.Mapping, err
}

// decodeStored reads a mapping document. One that an earlier release wrote
// names its resource limit resource_pattern alone.
func decodeStored(doc []byte) (stored, error) {
	var m stored
	if err := json.Unmarshal(doc, &m); err != nil {
		return stored{}, err //nolint:wrapcheck // each caller names the mapping
	}
	if ts := m.Mapping.TokenSpec; ts != nil {
		if ts.ResourceScopePattern == nil {
			ts.ResourceScopePattern = ts.OldResourcePattern
		}
		ts.OldResourcePattern = nil
	}
	return m, nil
}

func (s Service) putMapping(ctx context.Context, provider string, m stored) error {
	if ts := m.Mapping.TokenSpec; ts != nil && ts.ResourceScopePattern != nil {
		// A copy: the caller returns its own mapping, without the old name.
		both := *ts
		both.OldResourcePattern = ts.ResourceScopePattern
		m.Mapping.TokenSpec = &both
	}
	doc, err := json.Marshal(m)
	if err != nil {
		return fmt.Errorf("oidc: mapping: %w", err)
	}
	err = s.configs().Put(ctx, configdoc.ConfigDocument{
		Kind: configdoc.ConfigOIDCMapping, Key: mappingKey(provider, str(m.Mapping.Name)),
		Enabled: true, Document: doc, Updated: s.now(),
	})
	if err != nil {
		return fmt.Errorf("oidc: mapping %s: %w", str(m.Mapping.Name), err)
	}
	return nil
}

// CreateMapping adds m to a provider; a name in use is invalid.
func (s Service) CreateMapping(ctx context.Context, provider string, m Mapping) (Mapping, error) {
	if err := m.validate(); err != nil {
		return Mapping{}, err
	}
	if _, err := s.Provider(ctx, provider); err != nil {
		return Mapping{}, err
	}
	_, err := s.configs().Get(ctx, configdoc.ConfigOIDCMapping, mappingKey(provider, str(m.Name)))
	switch {
	case err == nil:
		return Mapping{}, invalidf("an identity mapping named '%s' already exists", str(m.Name))
	case !errors.Is(err, kernel.ErrNotFound):
		return Mapping{}, fmt.Errorf("oidc: mapping %s: %w", str(m.Name), err)
	}
	return m, s.putMapping(ctx, provider, stored{Mapping: m, Created: s.now().UnixNano()})
}

// UpdateMapping replaces the mapping name with m, keeping its place among
// equal priorities. Its project, which its scope's project roles imply,
// cannot change: "Attempting to change the project key returns 400 Bad
// Request" (Manage Project-Scoped Identity Mappings), from a project to
// none or another, or from none to one.
func (s Service) UpdateMapping(
	ctx context.Context,
	provider, name string,
	m Mapping,
) (Mapping, error) {
	if m.Name == nil {
		m.Name = &name
	}
	if *m.Name != name {
		return Mapping{}, invalidf("the body names '%s', not '%s'", *m.Name, name)
	}
	if err := m.validate(); err != nil {
		return Mapping{}, err
	}
	// The application's guarded transaction serializes mapping writes. Read the
	// old list under that guard so a concurrent save cannot be silently lost.
	err := s.Store.Tx(ctx, func(ctx context.Context) error {
		old, err := s.storedMapping(ctx, provider, name)
		if err != nil {
			return err
		}
		if was, now := str(old.Mapping.ProjectKey), str(m.ProjectKey); was != now {
			return invalidf("the project of identity mapping '%s' cannot change "+
				"from '%s' to '%s'; its token_spec.scope must name the same project", name, was, now)
		}
		if prior := old.Mapping.TokenSpec; prior != nil && len(prior.GroupsPatterns) > 0 && m.TokenSpec.GroupsPatterns == nil {
			return invalidf("send groups_patterns to update this mapping, or an empty array to clear it")
		}
		return s.putMapping(ctx, provider, stored{Mapping: m, Created: old.Created})
	})
	if err != nil {
		return Mapping{}, err //nolint:wrapcheck // preserve the mapping validation message returned to clients
	}
	return m, nil
}

// DeleteMapping removes one mapping.
func (s Service) DeleteMapping(ctx context.Context, provider, name string) error {
	if _, err := s.storedMapping(ctx, provider, name); err != nil {
		return err
	}
	if err := s.configs().
		Delete(ctx, configdoc.ConfigOIDCMapping, mappingKey(provider, name)); err != nil {
		return fmt.Errorf("oidc: delete mapping %s: %w", name, err)
	}
	return nil
}
