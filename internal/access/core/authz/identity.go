package authz

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/access/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/tx"
)

// IdentityStore is what Identities reads: the read transaction, the project
// guard and the stored users. The application's composite store satisfies it.
type IdentityStore interface {
	tx.ReadRunner
	Projects() port.ProjectStore
	Users() port.UserStore
}

// Identities refreshes a verified principal from the stored user before a
// Decider is built for it, inside the snapshot the evaluation reads.
type Identities struct {
	Store IdentityStore
	// TransientGroups is the configured authenticator's auto-join selection
	// ((*authn.Authenticator).TransientGroups). It is a function because
	// core/authn imports this package. Nil leaves a transient principal as
	// it came.
	TransientGroups func(context.Context) ([]string, error)
}

// Snapshot runs an evaluation over one state of the store, so that it never
// mixes a new role definition with an old group or ownership read. fn only
// reads, and a write in it is refused (tx.ReadRunner). That lets a store whose
// readers see one state without a lock, SQLite, evaluate beside a writer
// rather than wait for it: this runs on every authorized request.
//
// Publication owners enter the project guard before their own locks and call
// this inside their transaction, which it joins, so the decision and the
// publication still share the writer. A caller outside a transaction holds
// nothing once Snapshot returns.
func (i Identities) Snapshot(ctx context.Context, fn func(context.Context) error) error {
	return i.Store.ReadTx(ctx, func(ctx context.Context) error { //nolint:wrapcheck // preserve each public method's error envelope
		if err := i.Store.Projects().Guard(ctx); err != nil {
			return fmt.Errorf("guard permission snapshot: %w", err)
		}
		return fn(ctx)
	})
}

// Identity refreshes only verified principals. Decide's unsigned subjects and
// hand-built embedding principals remain their owner's responsibility. This
// refresh deliberately does not recheck password expiry: middleware admits an
// expired password only to its change-password route, which must remain usable.
func (i Identities) Identity(ctx context.Context, p kernel.Principal) (kernel.Principal, error) {
	if p.Anonymous || !p.Password && !p.IsTokenAuthenticated {
		return p, nil
	}
	if p.Identity == kernel.IdentitySynthetic {
		p.Admin, p.Groups = false, nil
		return p, nil
	}
	u, err := i.Store.Users().Get(ctx, model.FoldUsername(p.Name))
	if errors.Is(err, kernel.ErrNotFound) && p.Identity == kernel.IdentityTransient {
		// Auto-join selection belongs to the configured authenticator. A
		// standalone authenticator without Groups must not acquire the
		// store's default groups merely by evaluating permissions here.
		if i.TransientGroups == nil {
			return p, nil
		}
		groups, err := i.TransientGroups(ctx)
		if err != nil {
			return kernel.Principal{}, fmt.Errorf("current transient identity: %w", err)
		}
		p.Admin, p.Groups = false, groups
		return p, nil
	}
	if errors.Is(err, kernel.ErrNotFound) {
		return kernel.Principal{}, kernel.ErrBadCredentials
	}
	if err != nil {
		return kernel.Principal{}, fmt.Errorf("current permission identity: %w", err)
	}
	if u.Status != "" && u.Status != model.UserEnabled {
		return kernel.Principal{}, kernel.ErrBadCredentials
	}
	p.Admin, p.Groups = u.Admin, slices.Clone(u.Groups)
	return p, nil
}
