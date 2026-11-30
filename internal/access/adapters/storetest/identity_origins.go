package storetest

import (
	"context"
	"slices"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/access/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
)

// runIdentityFederation checks the origin records and the change reports the
// identity publisher relies on (access/core/identitysync).
func runIdentityFederation(t *testing.T, factory Factory) {
	t.Run("IdentityOrigins", func(t *testing.T) { testIdentityOrigins(t, factory(t)) })
	t.Run("IdentityChangeReports", func(t *testing.T) { testIdentityChangeReports(t, factory(t)) })
}

func testIdentityOrigins(t *testing.T, s port.Store) {
	ctx := t.Context()
	o := s.Origins()
	alice := port.IdentityRef{Entity: api.IdentityUsers, Key: "alice"}
	_, err := o.Get(ctx, alice)
	storekit.WantErr(t, err, kernel.ErrNotFound)
	storekit.Must(t, s.Users().Create(ctx, user(1, "alice")))
	storekit.Must(t, s.Users().Create(ctx, user(2, "bob")))
	storekit.Must(t, o.Put(ctx, alice, "peer-a"))
	storekit.Must(t, o.Put(ctx, port.IdentityRef{Entity: api.IdentityUsers, Key: "bob"}, "peer-a"))
	storekit.Must(t, o.Put(ctx, port.IdentityRef{Entity: api.IdentityGroups, Key: "devs"}, "peer-a"))
	// Put replaces: an override moves an entity to another origin.
	storekit.Must(t, o.Put(ctx, alice, "peer-b"))
	if got, err := o.Get(ctx, alice); err != nil || got != "peer-b" {
		t.Fatalf("Get = %q, %v", got, err)
	}
	keys, err := o.Keys(ctx, api.IdentityUsers, "peer-a")
	if err != nil || !slices.Equal(keys, []string{"bob"}) {
		t.Fatalf("Keys = %q, %v", keys, err)
	}
	// Deleting an entity drops its record, so a later entity of the same
	// key is this instance's own.
	storekit.Must(t, s.Users().Delete(ctx, "bob"))
	_, err = o.Get(ctx, port.IdentityRef{Entity: api.IdentityUsers, Key: "bob"})
	storekit.WantErr(t, err, kernel.ErrNotFound)
	storekit.Must(t, o.Delete(ctx, alice))
	storekit.Must(t, o.Delete(ctx, alice))
	_, err = o.Get(ctx, alice)
	storekit.WantErr(t, err, kernel.ErrNotFound)
	if keys, err := o.Keys(ctx, api.IdentityGroups, "peer-a"); err != nil || !slices.Equal(keys, []string{"devs"}) {
		t.Fatalf("group Keys = %q, %v", keys, err)
	}
}

// reports runs write in a transaction with a collector, returning what the
// store reported.
func reports(t *testing.T, s port.Store, write func(context.Context) error) []port.IdentityRef {
	t.Helper()
	c := &port.IdentityChanges{}
	storekit.Must(t, s.Tx(port.WithIdentityChanges(t.Context(), c), write))
	return c.Refs()
}

func testIdentityChangeReports(t *testing.T, s port.Store) {
	ref := func(e api.IdentityEntity, k string) port.IdentityRef { return port.IdentityRef{Entity: e, Key: k} }
	storekit.Must(t, s.Users().Create(t.Context(), user(1, "alice")))
	for _, tc := range []struct {
		name  string
		write func(context.Context) error
		want  []port.IdentityRef
	}{
		{"group with a member", func(ctx context.Context) error {
			return s.Groups().Create(ctx, model.Group{Name: "devs", Members: []string{"alice"}})
		}, []port.IdentityRef{ref(api.IdentityGroups, "devs"), ref(api.IdentityUsers, "alice")}},
		{"login bookkeeping", func(ctx context.Context) error {
			return s.Users().RecordLogin(ctx, "alice", storekit.At(3))
		}, nil},
		{"permission", func(ctx context.Context) error {
			return s.Permissions().Create(ctx, model.Permission{Name: "read", Resources: map[api.ResourceType]model.Resource{}})
		}, []port.IdentityRef{ref(api.IdentityPermissions, "read")}},
		{"project member", func(ctx context.Context) error {
			if err := s.Projects().Create(ctx, model.Project{Key: "web"}); err != nil {
				return err //nolint:wrapcheck // test
			}
			return s.Projects().PutMember(ctx, model.ProjectMember{ProjectKey: "web", Type: model.PrincipalUser, Name: "alice"})
		}, []port.IdentityRef{ref(api.IdentityProjects, "web")}},
		{"global environment", func(ctx context.Context) error {
			return s.Projects().CreateEnvironment(ctx, model.Environment{Name: "STAGE"})
		}, []port.IdentityRef{ref(api.IdentityEnvironments, api.EnvironmentKey("STAGE"))}},
		{"token and its use", func(ctx context.Context) error {
			if err := s.Tokens().Create(ctx, model.Token{ID: "t1", Subject: "jfrt@x/users/alice", Scope: kernel.UserScope()}); err != nil {
				return err //nolint:wrapcheck // test
			}
			return s.Tokens().Touch(ctx, "t1", storekit.At(4))
		}, []port.IdentityRef{ref(api.IdentityTokens, "t1")}},
		{"user deleted", func(ctx context.Context) error {
			return s.Users().Delete(ctx, "alice")
		}, []port.IdentityRef{ref(api.IdentityUsers, "alice")}},
	} {
		if got := reports(t, s, tc.write); !slices.Equal(got, tc.want) {
			t.Errorf("%s reported %v, want %v", tc.name, got, tc.want)
		}
	}
	// A quiet context reports nothing.
	c := &port.IdentityChanges{}
	ctx := port.QuietIdentityChanges(port.WithIdentityChanges(t.Context(), c))
	storekit.Must(t, s.Tx(ctx, func(ctx context.Context) error { return s.Users().Create(ctx, user(5, "quiet")) }))
	if got := c.Refs(); len(got) != 0 {
		t.Fatalf("quiet write reported %v", got)
	}
}
