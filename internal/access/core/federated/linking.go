package federated

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/authn"
	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/access/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

var _ authn.External = (*Logins)(nil)

// Logins implements authn.External over the registry's providers: every
// call resolves them through Registry now, never from a copy taken
// earlier, so a provider added, changed or removed at run time counts at
// once (ruling R17).
type Logins struct {
	Registry *Registry
	// Store holds the users, groups and the external membership and subject
	// records, read and written inside ctx's transaction.
	Store port.Store
	// Now supplies the time; nil means time.Now. Nothing reads it yet: the
	// field fixes the clock the sign-in tickets' expiry checks will use.
	Now func() time.Time
	// Designated is the provider scim.sign_in_provider names, the one that
	// may sign in a user SCIM created who has never signed in (P22 owner
	// decision 47). The zero value equals no provider's Ref, since a kind
	// is never empty, so an unset setting, or one naming ldap, designates
	// no external provider. It is fixed at start-up: the setting changes
	// only by restart (owner decision 52).
	Designated accessapi.ExternalProvider
}

// Proof binds a sign-in to the provider, its settings revision and the
// folded username, as authn.ExternalLogin.Proof. It is a revision, not a
// secret: only access sets a principal's PasswordRevision, and a changed
// revision no longer matches.
func Proof(provider accessapi.ExternalProvider, revision, name string) [32]byte {
	return sha256.Sum256([]byte("external\x00" + provider.Kind + "\x00" + provider.Name + "\x00" + revision +
		"\x00" + model.FoldUsername(name)))
}

// groupsRevision binds asserted group names to the settings revision they
// were asserted under, as LDAP's groupsRevision does.
func groupsRevision(revision string, names []string) [32]byte {
	sorted := slices.Clone(names)
	slices.Sort(sorted)
	h := sha256.New()
	_, _ = h.Write([]byte(revision))
	for _, n := range sorted {
		_, _ = h.Write([]byte{0})
		_, _ = h.Write([]byte(n))
	}
	var out [32]byte
	h.Sum(out[:0])
	return out
}

// validName refuses a username no local user could have: empty, with a
// path separator or a control character, or padded with spaces.
func validName(name string) bool {
	return name != "" && !strings.ContainsAny(name, "/\\") && strings.TrimSpace(name) == name &&
		!strings.ContainsFunc(name, func(r rune) bool { return r < 0x20 || r == 0x7f })
}

// Login checks a verified assertion against its provider's current settings
// and builds the login authn.Authenticator.PublishExternal publishes. It
// runs outside any transaction, reading local state only: the adapter has
// finished its I/O. It folds the username (research 44, XR-03), refuses an
// empty, invalid or unstable one, an unknown or disabled provider and a
// revision that is not current, each with kernel.ErrBadCredentials. A
// password-checking provider's authn.ExternalPasswords builds its login
// here too.
func (l *Logins) Login(ctx context.Context, a accessapi.ExternalAssertion) (string, authn.ExternalLogin, error) {
	name := model.FoldUsername(a.Username)
	if a.UnstableName || !validName(name) {
		return "", authn.ExternalLogin{}, kernel.ErrBadCredentials
	}
	p, ok, err := l.Registry.Provider(ctx, a.Provider)
	if errors.Is(err, ErrDuplicateProvider) {
		return "", authn.ExternalLogin{}, kernel.ErrBadCredentials
	}
	if err != nil {
		return "", authn.ExternalLogin{}, err
	}
	if !ok {
		return "", authn.ExternalLogin{}, kernel.ErrBadCredentials
	}
	s, err := p.Settings(ctx)
	if err != nil {
		return "", authn.ExternalLogin{}, fmt.Errorf("federated: %s settings: %w", a.Provider, err)
	}
	if !s.Enabled || s.Revision != a.Revision {
		return "", authn.ExternalLogin{}, kernel.ErrBadCredentials
	}
	_, err = l.Store.Users().Get(ctx, name)
	known := err == nil
	if err != nil && !errors.Is(err, kernel.ErrNotFound) {
		return "", authn.ExternalLogin{}, fmt.Errorf("federated: user %s: %w", name, err)
	}
	login := authn.ExternalLogin{
		Proof: Proof(a.Provider, s.Revision, name), Provider: a.Provider, Subject: a.Subject,
		Email: a.Email, Known: known,
	}
	if a.GroupsRead && s.SyncGroups {
		names := slices.Clone(a.Groups)
		login.Groups = &authn.ExternalGroups{Names: names, Revision: groupsRevision(s.Revision, names)}
	}
	return name, login, nil
}

// Current implements authn.External: proof must be the one an enabled
// provider's current settings give name, or the provider has been
// disabled, changed or deleted since (XR-13).
func (l *Logins) Current(ctx context.Context, name string, proof [32]byte) (authn.ExternalLogin, error) {
	ps, err := l.Registry.Providers(ctx)
	if errors.Is(err, ErrDuplicateProvider) {
		return authn.ExternalLogin{}, kernel.ErrBadCredentials
	}
	if err != nil {
		return authn.ExternalLogin{}, err
	}
	for _, p := range ps {
		ref := p.Ref()
		s, err := p.Settings(ctx)
		if err != nil {
			return authn.ExternalLogin{}, fmt.Errorf("federated: %s settings: %w", ref, err)
		}
		if !s.Enabled || Proof(ref, s.Revision, name) != proof {
			continue
		}
		return authn.ExternalLogin{
			Proof: proof, Provider: ref, AutoCreate: s.AutoCreate, ProfileUpdatable: s.ProfileUpdatable,
			Realm: realmOf(ref.Kind, s), InternalEmail: s.InternalEmail, Designated: ref == l.Designated,
		}, nil
	}
	return authn.ExternalLogin{}, kernel.ErrBadCredentials
}

// BindSubject implements authn.External (XR-03). A sign-in with no subject
// (Crowd, HTTP SSO) records nothing, but is refused for a user the
// provider has recorded a subject for: a missing subject never passes for
// a recorded one.
func (l *Logins) BindSubject(ctx context.Context, provider accessapi.ExternalProvider, name, subject string) error {
	if subject == "" {
		_, err := l.Store.ExternalSubjects().Subject(ctx, provider.String(), name)
		switch {
		case errors.Is(err, kernel.ErrNotFound):
			return nil
		case err != nil:
			return fmt.Errorf("federated: %s subject of %s: %w", provider, name, err)
		}
		return kernel.ErrBadCredentials
	}
	got, err := l.Store.ExternalSubjects().Bind(ctx, provider.String(), name, subject)
	if err != nil {
		return fmt.Errorf("federated: bind %s subject of %s: %w", provider, name, err)
	}
	if got != subject {
		return kernel.ErrBadCredentials
	}
	return nil
}
