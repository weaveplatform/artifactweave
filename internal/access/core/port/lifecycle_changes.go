package port

import (
	"context"
	"errors"
	"slices"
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

// The values of GroupLifecycle.Change, which are also the event's
// (api.GroupChangedEvent).
const (
	GroupCreated = "created"
	GroupUpdated = "updated"
	GroupDeleted = "deleted"
	// GroupMembers is a change of members alone.
	GroupMembers = "members"
)

// GroupLifecycle is what one root transaction did, net, to one group and
// its members.
type GroupLifecycle struct {
	Group string
	// Change is GroupCreated, GroupUpdated, GroupDeleted or GroupMembers.
	Change string
	// Added and Removed are the folded user names whose membership the
	// transaction changed, sorted. A created group has no Removed and a
	// deleted one no Added: neither had those members outside the
	// transaction.
	Added, Removed []string
	// AppliedFrom is as UserLifecycle's.
	AppliedFrom string
}

// groupEntry is one group's reports so far. existed is whether the group
// was stored before the transaction, which the first report tells: only a
// create starts from nothing.
type groupEntry struct {
	existed, exists, written bool
	// members is each reported user's net change: +1 added, -1 removed, 0
	// for one added and removed again.
	members map[string]int
	applied string
}

// LifecycleChanges collects what one root transaction did to users' status
// and existence and to groups and their members, one net entry per user
// and per group, in the order first reported. The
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

	groups     map[string]*groupEntry
	groupOrder []string
}

// Groups returns the net entries in the order first reported. The rules
// (research 45, SR-52): a group created and deleted in the transaction has
// none; one created is GroupCreated whatever else was written; one deleted
// is GroupDeleted, with the members it had before the transaction as
// Removed; one deleted and created again is GroupUpdated; a member added
// and removed, or removed and added, is in neither list; a group whose
// fields and members ended as they began has none.
func (c *LifecycleChanges) Groups() []GroupLifecycle {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]GroupLifecycle, 0, len(c.groupOrder))
	for _, name := range c.groupOrder {
		e := c.groups[name]
		g := GroupLifecycle{Group: name, AppliedFrom: e.applied}
		for user, net := range e.members {
			switch {
			case net > 0:
				g.Added = append(g.Added, user)
			case net < 0:
				g.Removed = append(g.Removed, user)
			}
		}
		slices.Sort(g.Added)
		slices.Sort(g.Removed)
		switch {
		case !e.existed && !e.exists:
			continue
		case !e.existed:
			g.Change = GroupCreated
		case !e.exists:
			g.Change = GroupDeleted
		case e.written:
			g.Change = GroupUpdated
		case len(g.Added)+len(g.Removed) > 0:
			g.Change = GroupMembers
		default:
			continue
		}
		out = append(out, g)
	}
	return out
}

// group returns name's entry, making it on the first report; created is
// whether that report is the group's creation.
func (c *LifecycleChanges) group(name, applied string, created bool) *groupEntry {
	e, ok := c.groups[name]
	if !ok {
		if c.groups == nil {
			c.groups = make(map[string]*groupEntry)
		}
		e = &groupEntry{existed: !created, exists: !created, members: map[string]int{}}
		c.groups[name] = e
		c.groupOrder = append(c.groupOrder, name)
	}
	if applied != "" {
		e.applied = applied
	}
	return e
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
	quietLifecycleKey   struct{}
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

// QuietLifecycleChanges returns ctx whose store writes report no lifecycle
// change, of a user or of a group, so the stager stages no event for them.
// Only the seed of a new installation uses it (P22 ruling R25): the group
// readers and the built-in users are the installation's starting state, not
// a change to it. Every other writer reports, an applied write included
// (P22 owner decision 51); do not quieten one with this.
func QuietLifecycleChanges(ctx context.Context) context.Context {
	return context.WithValue(ctx, quietLifecycleKey{}, true)
}

func lifecycleOf(ctx context.Context) (*LifecycleChanges, string) {
	if quiet, _ := ctx.Value(quietLifecycleKey{}).(bool); quiet {
		return nil, ""
	}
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

// GroupWritten reports that a write created the group, changed one of its
// stored fields or deleted it; change is GroupCreated, GroupUpdated or
// GroupDeleted. The group stores call it inside the write's transaction,
// and an Update that stored the fields it found reports nothing. Member
// changes are reported apart, by MembersChanged.
func GroupWritten(ctx context.Context, group, change string) {
	c, applied := lifecycleOf(ctx)
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	e := c.group(group, applied, change == GroupCreated)
	switch change {
	case GroupCreated:
		// A group that existed, was deleted and is created again ends
		// stored with whatever fields the create gave it: an update.
		e.exists, e.written = true, e.existed
	case GroupDeleted:
		e.exists = false
	default:
		e.written = true
	}
}

// MembersChanged reports the users a write actually added to the group and
// removed from it: a row inserted or deleted, never a member a request
// named that was one already or was none. Both stores call it, from the
// group writes and from the user writes, which change memberships too.
// Names are folded, as the stores keep them.
func MembersChanged(ctx context.Context, group string, added, removed []string) {
	c, applied := lifecycleOf(ctx)
	if c == nil || len(added)+len(removed) == 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	e := c.group(group, applied, false)
	for _, u := range added {
		if u = model.FoldUsername(u); e.members[u] < 0 {
			e.members[u] = 0
		} else {
			e.members[u] = 1
		}
	}
	for _, u := range removed {
		if u = model.FoldUsername(u); e.members[u] > 0 {
			e.members[u] = 0
		} else {
			e.members[u] = -1
		}
	}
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
