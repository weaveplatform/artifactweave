package storetest

import (
	"context"
	"reflect"
	"slices"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/access/core/port"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
)

// runLifecycleReports checks what the user and group stores report to the
// lifecycle stager (access/core/lifecycle): exactly the status change, the
// deletion, the group write or the membership change a write made, with
// the applied origin when the write carries one, and nothing under
// port.QuietLifecycleChanges.
func runLifecycleReports(t *testing.T, factory Factory) {
	t.Run("LifecycleReports", func(t *testing.T) {
		s := factory(t)
		testLifecycleReports(t, s)
		// The same writes twice, on names of their own: reported, and
		// under the seed's quiet marker, where each must report nothing.
		testGroupLifecycleReports(t, s, "lr", false)
		testGroupLifecycleReports(t, s, "lq", true)
	})
}

// testGroupLifecycleReports runs every group and membership write of both
// stores, each in a transaction of its own, and requires what it reported;
// with quiet set the writes run under port.QuietLifecycleChanges and every
// one must report nothing, of a group or of a user.
func testGroupLifecycleReports(t *testing.T, s port.Store, prefix string, quiet bool) {
	n := func(name string) string { return prefix + "-" + name }
	a, b, c, d := n("a"), n("b"), n("c"), n("d")
	g, h := n("g"), n("h")
	for i, name := range []string{a, b, c} {
		storekit.Must(t, s.Users().Create(t.Context(), user(i+1, name)))
	}
	one := func(group, change string, added, removed []string) []port.GroupLifecycle {
		return []port.GroupLifecycle{{Group: group, Change: change, Added: added, Removed: removed}}
	}
	applied := func(want []port.GroupLifecycle, origin string) []port.GroupLifecycle {
		for i := range want {
			want[i].AppliedFrom = origin
		}
		return want
	}
	groups, users := s.Groups(), s.Users()
	edited := group(g, false, a, b)
	edited.Description = "another description"
	for _, tc := range []struct {
		name  string
		write func(context.Context) error
		want  []port.GroupLifecycle
	}{
		{
			"group create with members", func(ctx context.Context) error { return groups.Create(ctx, group(g, false, b, a)) },
			one(g, port.GroupCreated, []string{a, b}, nil),
		},
		{
			"group create without members", func(ctx context.Context) error { return groups.Create(ctx, group(h, false)) },
			one(h, port.GroupCreated, nil, nil),
		},
		{"group update that stores what is stored", func(ctx context.Context) error { return groups.Update(ctx, group(g, false, a, b)) }, nil},
		{
			"group update of a field", func(ctx context.Context) error { return groups.Update(ctx, edited) },
			one(g, port.GroupUpdated, nil, nil),
		},
		{"group update of the members alone", func(ctx context.Context) error {
			next := edited
			next.Members = []string{a, c}
			return groups.Update(ctx, next)
		}, one(g, port.GroupMembers, []string{c}, []string{b})},
		{
			"group update of a field and the members", func(ctx context.Context) error { return groups.Update(ctx, group(g, false, a)) },
			one(g, port.GroupUpdated, nil, []string{c}),
		},
		{
			"add one new member and one old", func(ctx context.Context) error { return groups.AddMembers(ctx, g, b, a) },
			one(g, port.GroupMembers, []string{b}, nil),
		},
		{"add members that are members", func(ctx context.Context) error { return groups.AddMembers(ctx, g, a, b) }, nil},
		{
			"remove one member and one user that is none", func(ctx context.Context) error { return groups.RemoveMembers(ctx, g, b, c) },
			one(g, port.GroupMembers, nil, []string{b}),
		},
		{"remove a user that is no member", func(ctx context.Context) error { return groups.RemoveMembers(ctx, g, c) }, nil},
		{"a member added and removed in one transaction", func(ctx context.Context) error {
			if err := groups.AddMembers(ctx, g, c); err != nil {
				return err //nolint:wrapcheck // test
			}
			return groups.RemoveMembers(ctx, g, c)
		}, nil},
		{
			"user create in two groups", func(ctx context.Context) error { return users.Create(ctx, user(4, d, h, g)) },
			[]port.GroupLifecycle{
				{Group: g, Change: port.GroupMembers, Added: []string{d}},
				{Group: h, Change: port.GroupMembers, Added: []string{d}},
			},
		},
		{"user update that keeps the groups", func(ctx context.Context) error { return users.Update(ctx, user(4, d, g, h)) }, nil},
		{
			"user update that leaves a group", func(ctx context.Context) error { return users.Update(ctx, user(4, d, h)) },
			one(g, port.GroupMembers, nil, []string{d}),
		},
		{
			"user update that joins a group", func(ctx context.Context) error { return users.Update(ctx, user(4, d, g, h)) },
			one(g, port.GroupMembers, []string{d}, nil),
		},
		{
			"applied member change", func(ctx context.Context) error { return groups.AddMembers(port.WithAppliedFrom(ctx, "peer-a"), h, a) },
			applied(one(h, port.GroupMembers, []string{a}, nil), "peer-a"),
		},
		{
			"user delete", func(ctx context.Context) error { return users.Delete(ctx, d) },
			[]port.GroupLifecycle{
				{Group: g, Change: port.GroupMembers, Removed: []string{d}},
				{Group: h, Change: port.GroupMembers, Removed: []string{d}},
			},
		},
		{
			"group delete", func(ctx context.Context) error { return groups.Delete(ctx, g) },
			one(g, port.GroupDeleted, nil, []string{a}),
		},
		{
			"applied group delete", func(ctx context.Context) error { return groups.Delete(port.WithAppliedFrom(ctx, "peer-a"), h) },
			applied(one(h, port.GroupDeleted, nil, []string{a}), "peer-a"),
		},
		{"group created and deleted in one transaction", func(ctx context.Context) error {
			if err := groups.Create(ctx, group(g, false, a)); err != nil {
				return err //nolint:wrapcheck // test
			}
			return groups.Delete(ctx, g)
		}, nil},
	} {
		c := &port.LifecycleChanges{}
		storekit.Must(t, s.Tx(t.Context(), func(ctx context.Context) error {
			ctx = port.WithLifecycleChanges(ctx, c)
			if quiet {
				ctx = port.QuietLifecycleChanges(ctx)
			}
			return tc.write(ctx)
		}))
		want := tc.want
		if quiet {
			want = nil
		}
		if got := c.Groups(); len(got)+len(want) != 0 && !reflect.DeepEqual(got, want) {
			t.Errorf("%s (quiet %v) reported %+v, want %+v", tc.name, quiet, got, want)
		}
		// The user delete is the one write here that changes a user's
		// existence: reported beside the groups, and not when quiet.
		if got := c.Users(); (tc.name == "user delete" && !quiet) != (len(got) == 1) {
			t.Errorf("%s (quiet %v) reported the users %+v", tc.name, quiet, got)
		}
	}
	// Writes that fail report nothing: the row they would change is not
	// there.
	failed := &port.LifecycleChanges{}
	for name, write := range map[string]func(context.Context) error{
		"deleting a missing group":  func(ctx context.Context) error { return groups.Delete(ctx, n("nobody")) },
		"updating a missing group":  func(ctx context.Context) error { return groups.Update(ctx, group(n("nobody"), false)) },
		"adding to a missing group": func(ctx context.Context) error { return groups.AddMembers(ctx, n("nobody"), a) },
	} {
		err := s.Tx(t.Context(), func(ctx context.Context) error { return write(port.WithLifecycleChanges(ctx, failed)) })
		if err == nil || len(failed.Groups()) != 0 {
			t.Errorf("%s: %v, reported %+v", name, err, failed.Groups())
		}
	}
}

// lifecycleReports runs write in a transaction and returns what the store
// reported. The collector is bound inside the callback, not on the context
// given to Tx: a composite store's root middleware binds the stager's own
// collector on the root context, and one bound outside would be shadowed by
// it. Bound inside, this is the collector the store reads on the adapter
// alone and on the composite, where the stager then finds its own empty.
func lifecycleReports(t *testing.T, s port.Store, write func(context.Context) error) []port.UserLifecycle {
	t.Helper()
	c := &port.LifecycleChanges{}
	storekit.Must(t, s.Tx(t.Context(), func(ctx context.Context) error {
		return write(port.WithLifecycleChanges(ctx, c))
	}))
	return c.Users()
}

func testLifecycleReports(t *testing.T, s port.Store) {
	storekit.Must(t, s.Users().Create(t.Context(), user(1, "alice")))
	with := func(status model.UserStatus) model.User {
		u := user(1, "alice")
		u.Status = status
		return u
	}
	set := func(status model.UserStatus) func(context.Context) error {
		return func(ctx context.Context) error { return s.Users().Update(ctx, with(status)) }
	}
	changed := func(from, to model.UserStatus, applied string) []port.UserLifecycle {
		return []port.UserLifecycle{{User: "alice", From: from, To: to, AppliedFrom: applied}}
	}
	from := func(origin string, write func(context.Context) error) func(context.Context) error {
		return func(ctx context.Context) error { return write(port.WithAppliedFrom(ctx, origin)) }
	}
	for _, tc := range []struct {
		name  string
		write func(context.Context) error
		want  []port.UserLifecycle
	}{
		{"create", func(ctx context.Context) error {
			u := user(3, "carol")
			u.Status = model.UserDisabled
			return s.Users().Create(ctx, u)
		}, nil},
		{"update that keeps the status", func(ctx context.Context) error {
			u := with(model.UserEnabled)
			u.Email = "other@example.com"
			return s.Users().Update(ctx, u)
		}, nil},
		{"disable", set(model.UserDisabled), changed(model.UserEnabled, model.UserDisabled, "")},
		{"disable again", set(model.UserDisabled), nil},
		{"enable", set(model.UserEnabled), changed(model.UserDisabled, model.UserEnabled, "")},
		{"applied disable", from("peer-a", set(model.UserDisabled)), changed(model.UserEnabled, model.UserDisabled, "peer-a")},
		{"applied update that keeps the status", from("peer-a", set(model.UserDisabled)), nil},
		{"applied enable", from("peer-a", set(model.UserEnabled)), changed(model.UserDisabled, model.UserEnabled, "peer-a")},
		// A lock and an unlock change the status by statements of their own
		// and have user.locked: they are not this collector's.
		{"lock and unlock", func(ctx context.Context) error {
			if res, err := s.Users().RecordFailedLoginResult(ctx, "alice", 1); err != nil || !res.NewlyLocked {
				t.Errorf("lock: %+v, %v", res, err)
			}
			return s.Users().Unlock(ctx, "alice")
		}, nil},
		{"disabled and enabled in one transaction", func(ctx context.Context) error {
			if err := s.Users().Update(ctx, with(model.UserDisabled)); err != nil {
				return err //nolint:wrapcheck // test
			}
			return s.Users().Update(ctx, with(model.UserEnabled))
		}, nil},
		{"local then applied in one transaction", func(ctx context.Context) error {
			if err := s.Users().Update(ctx, with(model.UserInvited)); err != nil {
				return err //nolint:wrapcheck // test
			}
			return s.Users().Update(port.WithAppliedFrom(ctx, "peer-a"), with(model.UserDisabled))
		}, changed(model.UserEnabled, model.UserDisabled, "peer-a")},
		{"disabled then deleted in one transaction", func(ctx context.Context) error {
			if err := s.Users().Update(ctx, with(model.UserDisabled)); err != nil {
				return err //nolint:wrapcheck // test
			}
			return s.Users().Delete(ctx, "alice")
		}, []port.UserLifecycle{{User: "alice", Deleted: true}}},
		{
			"applied delete", from("peer-a", func(ctx context.Context) error { return s.Users().Delete(ctx, "carol") }),
			[]port.UserLifecycle{{User: "carol", Deleted: true, AppliedFrom: "peer-a"}},
		},
	} {
		if got := lifecycleReports(t, s, tc.write); !slices.Equal(got, tc.want) {
			t.Errorf("%s reported %+v, want %+v", tc.name, got, tc.want)
		}
	}
	// A delete that removes no row reports nothing: the write failed.
	c := &port.LifecycleChanges{}
	err := s.Tx(t.Context(), func(ctx context.Context) error {
		return s.Users().Delete(port.WithLifecycleChanges(ctx, c), "nobody")
	})
	if err == nil || len(c.Users()) != 0 {
		t.Errorf("deleting a missing user: %v, reported %+v", err, c.Users())
	}
}
