package federated

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/model"
)

// Settings are what publication needs of one provider's current settings.
type Settings struct {
	// Enabled is whether the provider signs anyone in now.
	Enabled bool
	// Revision is an opaque digest of the provider's stored settings, the
	// same string its adapter puts in accessapi.ExternalAssertion.Revision:
	// any change to the settings changes it, which ends the provider's
	// principals and sessions at once (research 44, XR-13).
	Revision string
	// AutoCreate stores a user on first sign-in; otherwise the user is
	// transient, in the auto-join groups only (XR-02).
	AutoCreate bool
	// ProfileUpdatable is a created user's profile_updatable (XR-05).
	ProfileUpdatable bool
	// SyncGroups lets sign-ins add the asserted groups. Off, publication
	// treats every assertion as reading no groups (XR-06).
	SyncGroups bool
	// ReplaceGroups mirrors 7.x's explicit replace controls (decision 19):
	// Crowd's override_all_groups_upon_login, and HTTP SSO's LDAP group
	// lookup. A sign-in then also leaves the groups this provider added
	// that it no longer asserts, and with GroupRealm every group of that
	// realm it does not assert. Off, a sign-in only adds: a group the IdP
	// stops sending stays, and removing it is SCIM's (P22).
	ReplaceGroups bool
	// GroupRealm, when set, limits the provider's groups to that realm's:
	// HTTP SSO's sync_ldap_groups sets model.RealmLDAP, so its lookup's
	// answer becomes the user's ldap-realm memberships, LDAP-03's rule.
	GroupRealm string
	// Realm is the realm a created user is stored in, and that linking
	// compares a stored user's with (XR-04); "" means the kind's realm.
	Realm string
	// InternalEmail lets the asserted email also refresh an internal user
	// the provider signs in: SAML's email_attribute does (XR-05).
	InternalEmail bool
}

// Provider is the port each sign-in ticket implements over its settings.
type Provider interface {
	// Ref names the provider.
	Ref() accessapi.ExternalProvider
	// Settings reads the provider's current settings from local state
	// only. It joins the transaction ctx carries when there is one, and
	// otherwise reads in its own short read.
	Settings(ctx context.Context) (Settings, error)
}

// Source reads the providers of one kind from current settings. Providers
// are created and deleted through the API at run time (ruling R17), so a
// source is asked on every call and none is listed once at start. It joins
// the transaction ctx carries.
type Source func(ctx context.Context) ([]Provider, error)

// Errors of the registry.
var (
	// ErrUnknownKind refuses a source for a kind accessapi.ExternalKinds
	// does not list.
	ErrUnknownKind = errors.New("federated: unknown provider kind")
	// ErrKindTaken refuses a second source for one kind.
	ErrKindTaken = errors.New("federated: provider kind already has a source")
	// ErrDuplicateProvider reports two providers with the same Ref: neither
	// can be told from the other, so neither publishes and Enabled fails.
	ErrDuplicateProvider = errors.New("federated: two providers share a name")
)

// Registry holds one Source per kind, added at composition. Its zero value
// is not usable; call NewRegistry.
type Registry struct {
	mu      sync.RWMutex
	sources map[string]Source
}

// NewRegistry returns a registry with no sources, under which no provider
// exists: Enabled is false and nothing publishes.
func NewRegistry() *Registry { return &Registry{sources: map[string]Source{}} }

// AddSource registers src as the source of kind's providers. It refuses a
// kind other than saml, oauth, crowd or httpsso, and a kind added twice.
func (r *Registry) AddSource(kind string, src Source) error {
	if !slices.Contains(accessapi.ExternalKinds(), kind) {
		return fmt.Errorf("%w: %q", ErrUnknownKind, kind)
	}
	if src == nil {
		return fmt.Errorf("%w: %q has a nil source", ErrUnknownKind, kind)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.sources[kind]; ok {
		return fmt.Errorf("%w: %q", ErrKindTaken, kind)
	}
	r.sources[kind] = src
	return nil
}

// Providers calls every source now, in kind order, and caches nothing
// across calls. It joins the transaction ctx carries. A source's error is
// returned, wrapped with its kind; two providers with the same Ref answer
// ErrDuplicateProvider.
func (r *Registry) Providers(ctx context.Context) ([]Provider, error) {
	r.mu.RLock()
	sources := make(map[string]Source, len(r.sources))
	for k, v := range r.sources {
		sources[k] = v
	}
	r.mu.RUnlock()
	var out []Provider
	seen := map[accessapi.ExternalProvider]bool{}
	for _, kind := range accessapi.ExternalKinds() {
		src, ok := sources[kind]
		if !ok {
			continue
		}
		ps, err := src(ctx)
		if err != nil {
			return nil, fmt.Errorf("federated: %s providers: %w", kind, err)
		}
		for _, p := range ps {
			ref := p.Ref()
			if ref.Kind != kind {
				return nil, fmt.Errorf("federated: %s source returned %s: %w", kind, ref, ErrUnknownKind)
			}
			if seen[ref] {
				return nil, fmt.Errorf("%w: %s", ErrDuplicateProvider, ref)
			}
			seen[ref] = true
			out = append(out, p)
		}
	}
	return out, nil
}

// Provider finds the provider ref names among Providers; ok is false when
// none is.
func (r *Registry) Provider(ctx context.Context, ref accessapi.ExternalProvider) (Provider, bool, error) {
	ps, err := r.Providers(ctx)
	if err != nil {
		return nil, false, err
	}
	for _, p := range ps {
		if p.Ref() == ref {
			return p, true, nil
		}
	}
	return nil, false, nil
}

// realmOf is the realm s stores and links users in for kind.
func realmOf(kind string, s Settings) string {
	if s.Realm != "" {
		return s.Realm
	}
	switch kind {
	case accessapi.ExternalSAML:
		return model.RealmSAML
	case accessapi.ExternalOAuth:
		return model.RealmOAuth
	case accessapi.ExternalCrowd:
		return model.RealmCrowd
	default:
		return model.RealmHTTPSSO
	}
}
