package port

import (
	"context"
	"errors"
	"sync"

	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// UserLifecycle is what one root transaction did, net, to one user's status
// or existence.
type UserLifecycle struct {
	User string
	// From is the status the user had before the transaction's first
	// reported change and To the one after its last; both are empty for a
	// deletion.
	From, To model.UserStatus
	Deleted  bool
	// AppliedFrom is the instance whose change the write applied
	// (WithAppliedFrom), empty for a write that started here.
	AppliedFrom string
}

// LifecycleChanges collects what one root transaction did to users' status
// and existence, one net entry per user, in the order first reported. The
// stager of access/core/lifecycle binds one to the root transaction's
// context (WithLifecycleChanges) and stages an event per entry once the
// transaction's work has succeeded.
//
// It is not IdentityChanges with more fields, and QuietIdentityChanges does
// not silence it: that flag keeps an applied write from being published
// back to its source, while an applied write still owes this instance's own
// event (P22 owner decision 51).
type LifecycleChanges struct {
	mu    sync.Mutex
	users map[string]*UserLifecycle
	order []string
}

// Users returns the net entries in the order first reported. A user whose
// status ended where it began has none.
func (c *LifecycleChanges) Users() []UserLifecycle {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]UserLifecycle, 0, len(c.order))
	for _, name := range c.order {
		if e := c.users[name]; e.Deleted || e.From != e.To {
			out = append(out, *e)
		}
	}
	return out
}

// user returns name's entry, making it on the first report. An applied
// origin replaces none: an entry both a local and an applied write touched
// names the applied one, because a consumer that forwards events must hold
// back whatever a peer had a hand in.
func (c *LifecycleChanges) user(name, applied string, first model.UserStatus) *UserLifecycle {
	e, ok := c.users[name]
	if !ok {
		if c.users == nil {
			c.users = make(map[string]*UserLifecycle)
		}
		e = &UserLifecycle{User: name, From: first, To: first}
		c.users[name] = e
		c.order = append(c.order, name)
	}
	if applied != "" {
		e.AppliedFrom = applied
	}
	return e
}

type (
	lifecycleChangesKey struct{}
	appliedFromKey      struct{}
)

// WithLifecycleChanges returns ctx collecting the lifecycle changes the
// stores report into c.
func WithLifecycleChanges(ctx context.Context, c *LifecycleChanges) context.Context {
	return context.WithValue(ctx, lifecycleChangesKey{}, c)
}

// WithAppliedFrom returns ctx whose writes are origin's change being applied
// here. Each report reads it from the context the store was called with and
// keeps it in the entry: the stager runs on the root transaction's context,
// which never sees a value a nested caller added to its own.
func WithAppliedFrom(ctx context.Context, origin string) context.Context {
	return context.WithValue(ctx, appliedFromKey{}, origin)
}

func lifecycleOf(ctx context.Context) (*LifecycleChanges, string) {
	c, _ := ctx.Value(lifecycleChangesKey{}).(*LifecycleChanges)
	applied, _ := ctx.Value(appliedFromKey{}).(string)
	return c, applied
}

// UserStatusChanged reports that a write changed user's stored status from
// from to to. The user stores call it from Update, inside the write's
// transaction, and it records nothing without a collector in ctx. A lock
// and an unlock are not reported: they change the status by their own
// statements and have user.locked, staged where the lock is counted.
//
// Several reports for one user net: the entry keeps the first from and the
// last to, so a user disabled and enabled again in one transaction has no
// entry.
func UserStatusChanged(ctx context.Context, user string, from, to model.UserStatus) {
	c, applied := lifecycleOf(ctx)
	if c == nil || from == to {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	e := c.user(user, applied, from)
	if e.Deleted {
		// A user of the same name created after the deletion, in the same
		// transaction, is a new user: its status has no earlier value to
		// have changed from, and a create reports nothing.
		return
	}
	e.To = to
}

// UserDeleted reports that a write deleted user. The deletion is all the
// entry then says: a user disabled and then deleted was deleted.
func UserDeleted(ctx context.Context, user string) {
	c, applied := lifecycleOf(ctx)
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	e := c.user(user, applied, "")
	e.Deleted, e.From, e.To = true, "", ""
}

// DeleteUserTokens deletes every token whose subject is the user name
// (jfac@<service id>/users/<name>, decision 0005). The name is matched
// without case: a token an administrator minted for a name before the user
// existed, or one from an OIDC mapping, keeps the spelling it was issued
// with and acts as this user all the same. Callers run it in the
// transaction that disables or deletes the user, so no token outlives the
// write.
func DeleteUserTokens(ctx context.Context, tokens TokenStore, name string) error {
	var page kernel.Page
	for {
		list, next, err := tokens.List(ctx, TokenFilter{}, page)
		if err != nil {
			return err //nolint:wrapcheck // a store error
		}
		for _, t := range list {
			sub, err := model.ParseSubject(t.Subject)
			if err != nil || sub.Kind != "users" || !model.SameUsername(sub.Name, name) {
				continue
			}
			if err := tokens.Delete(ctx, t.ID); err != nil && !errors.Is(err, kernel.ErrNotFound) {
				return err //nolint:wrapcheck // a store error
			}
		}
		if next == "" {
			return nil
		}
		page.After = next
	}
}
