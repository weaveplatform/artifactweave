package storetest

import (
	"context"
	"slices"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/access/core/port"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
)

// runLifecycleReports checks what the user stores report to the lifecycle
// stager (access/core/lifecycle): exactly the status change or deletion a
// write made, with the applied origin when the write carries one.
func runLifecycleReports(t *testing.T, factory Factory) {
	t.Run("LifecycleReports", func(t *testing.T) { testLifecycleReports(t, factory(t)) })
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
