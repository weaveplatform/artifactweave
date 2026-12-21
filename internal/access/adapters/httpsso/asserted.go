package httpsso

import (
	"context"
	"errors"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/httpsso"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// loginKey is a remembered sign-in: the folded name under one settings
// revision, so the cache never answers for other settings (XR-13).
type loginKey struct{ name, revision string }

type remembered struct {
	p       kernel.Principal
	expires time.Time
}

// Asserted is accesshttp.AuthnOptions.Asserted: the principal the request's
// assertion publishes. It reports asserted false when Middleware put none
// in ctx. It runs outside any transaction, as publication must, and does
// its I/O (the LDAP group read) before publishing.
//
// An invalid assertion and every publication refusal (a locked, disabled or
// deleted user, an administrator of another realm, a stale revision) answer
// kernel.ErrBadCredentials: none counts toward the lock policy, so anyone
// who can reach the proxy cannot lock a user out (XR-10). A failed or empty
// group read publishes with GroupsRead false, which leaves memberships as
// they are. A refusal is never remembered.
func (t *Trust) Asserted(ctx context.Context) (kernel.Principal, bool, error) {
	a, ok := assertionFrom(ctx)
	if !ok || t == nil {
		return kernel.Principal{}, false, nil
	}
	if a.Invalid {
		return kernel.Principal{}, true, kernel.ErrBadCredentials
	}
	key := loginKey{name: a.User, revision: a.Revision}
	now := t.now()
	t.mu.Lock()
	gen := t.gen
	hit, cached := t.logins[key]
	if cached && !now.Before(hit.expires) {
		delete(t.logins, key)
		cached = false
	}
	t.mu.Unlock()
	if cached {
		// authorize, after this, reads the stored user again, so a user
		// disabled since is refused on a hit too.
		return hit.p, true, nil
	}
	if t.Publisher == nil {
		return kernel.Principal{}, true, kernel.ErrBadCredentials
	}
	assertion := accessapi.ExternalAssertion{Provider: httpsso.Ref, Username: a.User, Revision: a.Revision}
	if a.SyncGroups && t.Groups != nil {
		groups, found, err := t.Groups(ctx, a.User)
		assertion.Groups, assertion.GroupsRead = groups, err == nil && found
	}
	p, err := t.Publisher.Publish(ctx, assertion)
	switch {
	case errors.Is(err, kernel.ErrBadCredentials), errors.Is(err, kernel.ErrAccountLocked):
		return kernel.Principal{}, true, kernel.ErrBadCredentials
	case err != nil:
		return kernel.Principal{}, true, err //nolint:wrapcheck // the store's error, rendered by status
	}
	t.remember(gen, key, remembered{p: p, expires: now.Add(ttl(t.LoginTTL, DefaultLoginTTL))})
	return p, true, nil
}

// remember keeps a published sign-in unless an invalidation came since gen.
func (t *Trust) remember(gen uint64, key loginKey, v remembered) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.gen != gen {
		return
	}
	if t.logins == nil {
		t.logins = map[loginKey]remembered{}
	}
	for k := range t.logins {
		if len(t.logins) < maxLogins {
			break
		}
		delete(t.logins, k)
	}
	t.logins[key] = v
}
