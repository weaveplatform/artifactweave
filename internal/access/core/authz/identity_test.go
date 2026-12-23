package authz

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/access/core/port"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

var errIdentityStore = errors.New("identity store failed")

// failingIdentityStore fails the guard or the user read with err.
type failingIdentityStore struct {
	IdentityStore
	guard, users error
}

func (s failingIdentityStore) Projects() port.ProjectStore {
	return failingProjectGuard{ProjectStore: s.IdentityStore.Projects(), err: s.guard}
}

func (s failingIdentityStore) Users() port.UserStore {
	return failingUserRead{UserStore: s.IdentityStore.Users(), err: s.users}
}

type failingProjectGuard struct {
	port.ProjectStore
	err error
}

func (g failingProjectGuard) Guard(ctx context.Context) error {
	if g.err != nil {
		return g.err
	}
	return g.ProjectStore.Guard(ctx) //nolint:wrapcheck // a pass-through test double
}

type failingUserRead struct {
	port.UserStore
	err error
}

func (u failingUserRead) Get(ctx context.Context, name string) (model.User, error) {
	if u.err != nil {
		return model.User{}, u.err
	}
	return u.UserStore.Get(ctx, name) //nolint:wrapcheck // a pass-through test double
}

// TestUnitIdentityRefresh holds the refresh every request's evaluation
// starts with: only a verified principal is read again, a disabled or
// deleted user is refused as bad credentials, and a transient principal
// takes the authenticator's groups and nothing from the store.
func TestUnitIdentityRefresh(t *testing.T) {
	ctx := t.Context()
	db := inmem.New()
	for _, g := range []string{"devs", "old"} {
		if err := db.Groups().Create(ctx, model.Group{Name: g}); err != nil {
			t.Fatal(err)
		}
	}
	for _, u := range []model.User{
		{Name: "ann", Admin: true, Groups: []string{"devs"}, Status: model.UserEnabled},
		{Name: "legacy", Groups: []string{"old"}},
		{Name: "dora", Admin: true, Groups: []string{"devs"}, Status: model.UserDisabled},
	} {
		if err := db.Users().Create(ctx, u); err != nil {
			t.Fatal(err)
		}
	}
	errGroups := errors.New("groups unreadable")
	joined := func(context.Context) ([]string, error) { return []string{"readers"}, nil }
	stale := []string{"stale"}
	for _, c := range []struct {
		name   string
		store  IdentityStore
		groups func(context.Context) ([]string, error)
		in     kernel.Principal
		want   kernel.Principal
		err    error
	}{
		{
			name: "anonymous is not read", in: kernel.Principal{Name: "dora", Anonymous: true, Password: true},
			want: kernel.Principal{Name: "dora", Anonymous: true, Password: true},
		},
		{
			name: "unverified is not read", in: kernel.Principal{Name: "dora", Admin: true, Groups: stale},
			want: kernel.Principal{Name: "dora", Admin: true, Groups: stale},
		},
		{
			name: "synthetic loses admin and groups",
			in:   kernel.Principal{Name: "svc", IsTokenAuthenticated: true, Identity: kernel.IdentitySynthetic, Admin: true, Groups: stale},
			want: kernel.Principal{Name: "svc", IsTokenAuthenticated: true, Identity: kernel.IdentitySynthetic},
		},
		{
			name: "password user takes the stored flags", in: kernel.Principal{Name: "Ann", Password: true, Groups: stale},
			want: kernel.Principal{Name: "Ann", Password: true, Admin: true, Groups: []string{"devs"}},
		},
		{
			name: "token user takes the stored flags", in: kernel.Principal{Name: "ann", IsTokenAuthenticated: true},
			want: kernel.Principal{Name: "ann", IsTokenAuthenticated: true, Admin: true, Groups: []string{"devs"}},
		},
		{
			name: "a user stored before statuses is enabled", in: kernel.Principal{Name: "legacy", Password: true, Admin: true},
			want: kernel.Principal{Name: "legacy", Password: true, Groups: []string{"old"}},
		},
		{name: "disabled password user", in: kernel.Principal{Name: "dora", Password: true}, err: kernel.ErrBadCredentials},
		{name: "disabled token user", in: kernel.Principal{Name: "dora", IsTokenAuthenticated: true}, err: kernel.ErrBadCredentials},
		{name: "deleted user", in: kernel.Principal{Name: "gone", IsTokenAuthenticated: true}, err: kernel.ErrBadCredentials},
		{
			name: "transient without an authenticator keeps what it has",
			in:   kernel.Principal{Name: "gone", IsTokenAuthenticated: true, Identity: kernel.IdentityTransient, Groups: stale},
			want: kernel.Principal{Name: "gone", IsTokenAuthenticated: true, Identity: kernel.IdentityTransient, Groups: stale},
		},
		{
			name: "transient takes the authenticator's groups", groups: joined,
			in:   kernel.Principal{Name: "gone", IsTokenAuthenticated: true, Identity: kernel.IdentityTransient, Admin: true, Groups: stale},
			want: kernel.Principal{Name: "gone", IsTokenAuthenticated: true, Identity: kernel.IdentityTransient, Groups: []string{"readers"}},
		},
		{
			name:   "transient whose groups cannot be read",
			groups: func(context.Context) ([]string, error) { return nil, errGroups },
			in:     kernel.Principal{Name: "gone", IsTokenAuthenticated: true, Identity: kernel.IdentityTransient}, err: errGroups,
		},
		{
			name: "a stored transient name is the stored user", groups: joined,
			in:   kernel.Principal{Name: "ann", IsTokenAuthenticated: true, Identity: kernel.IdentityTransient},
			want: kernel.Principal{Name: "ann", IsTokenAuthenticated: true, Identity: kernel.IdentityTransient, Admin: true, Groups: []string{"devs"}},
		},
		{
			name: "a disabled stored transient name", groups: joined,
			in: kernel.Principal{Name: "dora", IsTokenAuthenticated: true, Identity: kernel.IdentityTransient}, err: kernel.ErrBadCredentials,
		},
		{
			name: "a failing user read", store: failingIdentityStore{IdentityStore: db, users: errIdentityStore},
			in: kernel.Principal{Name: "ann", Password: true}, err: errIdentityStore,
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			st := c.store
			if st == nil {
				st = db
			}
			got, err := Identities{Store: st, TransientGroups: c.groups}.Identity(ctx, c.in)
			if !errors.Is(err, c.err) || (c.err == nil) != (err == nil) {
				t.Fatalf("Identity = %v, want %v", err, c.err)
			}
			if c.err != nil {
				c.want = kernel.Principal{}
			}
			if got.Name != c.want.Name || got.Admin != c.want.Admin || !slices.Equal(got.Groups, c.want.Groups) ||
				got.Anonymous != c.want.Anonymous || got.Password != c.want.Password ||
				got.IsTokenAuthenticated != c.want.IsTokenAuthenticated || got.Identity != c.want.Identity {
				t.Errorf("Identity = %+v, want %+v", got, c.want)
			}
		})
	}

	// The envelopes are the request path's: callers match these texts.
	_, err := Identities{Store: failingIdentityStore{IdentityStore: db, users: errIdentityStore}}.
		Identity(ctx, kernel.Principal{Name: "ann", Password: true})
	if err == nil || err.Error() != "current permission identity: "+errIdentityStore.Error() {
		t.Errorf("a failing user read = %v", err)
	}
	_, err = Identities{Store: db, TransientGroups: func(context.Context) ([]string, error) { return nil, errGroups }}.
		Identity(ctx, kernel.Principal{Name: "gone", Password: true, Identity: kernel.IdentityTransient})
	if err == nil || err.Error() != "current transient identity: "+errGroups.Error() {
		t.Errorf("failing transient groups = %v", err)
	}

	// The refreshed groups are a copy: a caller appending to them must not
	// write into the stored user.
	got, err := Identities{Store: db}.Identity(ctx, kernel.Principal{Name: "ann", Password: true})
	if err != nil {
		t.Fatal(err)
	}
	got.Groups[0] = "changed"
	if u, err := db.Users().Get(ctx, "ann"); err != nil || u.Groups[0] != "devs" {
		t.Errorf("the stored groups after a caller's write = %v, %v", u.Groups, err)
	}
}

// TestUnitIdentitySnapshot: the evaluation runs under the project guard, a
// guard failure refuses before anything is read, and the evaluation's own
// error comes back as it is.
func TestUnitIdentitySnapshot(t *testing.T) {
	ctx := t.Context()
	db := inmem.New()
	ran := false
	if err := (Identities{Store: db}).Snapshot(ctx, func(context.Context) error { ran = true; return nil }); err != nil || !ran {
		t.Fatalf("Snapshot = %v, ran %v", err, ran)
	}
	errEval := errors.New("evaluation failed")
	//nolint:errorlint // the evaluation's error, returned as it is
	if err := (Identities{Store: db}).Snapshot(ctx, func(context.Context) error { return errEval }); err != errEval {
		t.Errorf("Snapshot with a failing evaluation = %v, want it unwrapped", err)
	}
	ran = false
	err := Identities{Store: failingIdentityStore{IdentityStore: db, guard: errIdentityStore}}.
		Snapshot(ctx, func(context.Context) error { ran = true; return nil })
	if ran || !errors.Is(err, errIdentityStore) || err.Error() != "guard permission snapshot: "+errIdentityStore.Error() {
		t.Errorf("Snapshot with a failing guard = %v, ran %v", err, ran)
	}
}
