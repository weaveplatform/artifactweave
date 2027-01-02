package access_test

import (
	"errors"
	"reflect"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access"
	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/access/core/scim"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// TestUnitModuleSCIMBinding: the module binds the SCIM contract whenever it
// has an authenticator, and the binding hands through what access/core/scim
// decides: its admission and each discovery document, attribute for
// attribute.
func TestUnitModuleSCIMBinding(t *testing.T) {
	w := newWorld(t)
	s := w.api.SCIM
	if s == nil {
		t.Fatal("the SCIM contract is unbound in a module with an authenticator")
	}
	ctx := t.Context()
	if err := s.Authorize(ctx, kernel.ScopeRead); !errors.Is(err, kernel.ErrUnauthenticated) {
		t.Errorf("no caller: %v, want ErrUnauthenticated", err)
	}
	admin := kernel.WithPrincipal(ctx, kernel.Principal{Name: "root", Admin: true})
	if err := s.Authorize(admin, kernel.ScopeDelete); err != nil {
		t.Errorf("an administrator: %v", err)
	}
	ann := kernel.WithPrincipal(ctx, kernel.Principal{Name: "ann", Groups: []string{"readers"}})
	if err := s.Authorize(ann, kernel.ScopeRead); !errors.Is(err, kernel.ErrForbidden) {
		t.Errorf("a user without the scope: %v, want ErrForbidden", err)
	}
	// SCIMOf without its bindings refuses instead of admitting.
	if err := access.SCIMOf(w.st, nil, nil, nil).Authorize(admin, kernel.ScopeRead); !errors.Is(err, kernel.ErrStore) {
		t.Errorf("an unbound authority: %v, want ErrStore", err)
	}

	c, want := s.ServiceProviderConfig(), scim.ServiceProviderConfig()
	if c.Patch != want.Patch || c.Bulk != want.Bulk || c.Filter != want.Filter || c.ChangePassword != want.ChangePassword ||
		c.Sort != want.Sort || c.ETag != want.ETag || c.MaxResults != want.MaxResults ||
		c.BulkMaxOperations != want.BulkMaxOperations || c.BulkMaxPayloadSize != want.BulkMaxPayloadSize ||
		len(c.Schemes) != len(want.Schemes) || c.Schemes[0] != accessapi.SCIMAuthenticationScheme(want.Schemes[0]) {
		t.Errorf("service provider configuration %+v, want the core's %+v", c, want)
	}
	types := s.ResourceTypes()
	for i, rt := range scim.ResourceTypes() {
		if types[i] != accessapi.SCIMResourceType(rt) {
			t.Errorf("resource type %d: %+v, want %+v", i, types[i], rt)
		}
	}
	// The contract's attribute has the core's fields in the core's order, so
	// a field one side gains and the binding forgets fails here.
	var same func(got []accessapi.SCIMAttribute, want []scim.Attribute) bool
	same = func(got []accessapi.SCIMAttribute, want []scim.Attribute) bool {
		if len(got) != len(want) {
			return false
		}
		for i := range want {
			g, w := reflect.ValueOf(got[i]), reflect.ValueOf(want[i])
			if g.NumField() != w.NumField() {
				return false
			}
			for f := range w.NumField() {
				if w.Type().Field(f).Name == "Sub" {
					continue
				}
				if !reflect.DeepEqual(g.Field(f).Interface(), w.Field(f).Interface()) {
					return false
				}
			}
			if !same(got[i].Sub, want[i].Sub) {
				return false
			}
		}
		return true
	}
	schemas := s.Schemas()
	for i, sc := range scim.Schemas() {
		got := schemas[i]
		if got.ID != sc.ID || got.Name != sc.Name || got.Description != sc.Description || !same(got.Attributes, sc.Attributes) {
			t.Errorf("schema %s: %+v, want the core's %+v", sc.ID, got, sc)
		}
		one, ok := s.Schema(sc.ID)
		if !ok || !reflect.DeepEqual(one, got) {
			t.Errorf("Schema(%s) = %+v, %v; want the listed definition", sc.ID, one, ok)
		}
	}
	if len(types) != 2 || len(schemas) != 2 {
		t.Errorf("%d resource types and %d schemas, want two of each", len(types), len(schemas))
	}
	if _, ok := s.Schema("urn:example:none"); ok {
		t.Error("an unknown schema id is served")
	}
}

// TestUnitModuleSCIMUsersBinding: the binding hands the six user operations
// to access/core/scim and back, member for member: what a contract user
// carries reaches the rules under its SCIM name, and what they return comes
// back as the contract's user and list.
func TestUnitModuleSCIMUsersBinding(t *testing.T) {
	w := newWorld(t)
	s := w.api.SCIM
	// A real credential: every write rechecks it against the store.
	must(t, w.st.Users().Create(t.Context(), model.User{
		Name: "root", Admin: true, Status: model.UserEnabled, PasswordHash: w.ann.PasswordHash,
	}))
	root, err := w.api.Authenticator.Basic(t.Context(), "root", "secret")
	must(t, err)
	ctx := kernel.WithPrincipal(t.Context(), root)
	str := func(v string) *string { return &v }
	flag := func(v bool) *bool { return &v }

	created, err := s.CreateUser(ctx, accessapi.SCIMUser{
		ID: str("ignored"), UserName: str("Eve"), Active: flag(true), ExternalID: str("ext-1"),
		Emails: &[]accessapi.SCIMEmail{{Value: "home@example.com", Primary: true}, {Value: "eve@example.com", Type: "work"}},
		Groups: []string{"readers"},
	})
	must(t, err)
	want := accessapi.SCIMUser{
		ID: str("eve"), UserName: str("eve"), Active: flag(true), ExternalID: str("ext-1"),
		Emails: &[]accessapi.SCIMEmail{{Value: "eve@example.com", Primary: true}},
	}
	if !reflect.DeepEqual(created, want) {
		t.Fatalf("created %+v, want %+v", created, want)
	}
	stored, err := w.st.Users().Get(ctx, "eve")
	must(t, err)
	if stored.Email != "eve@example.com" || len(stored.Groups) != 0 || len(stored.PasswordHash) != 0 || !stored.InternalPasswordDisabled {
		t.Errorf("stored %+v", stored)
	}

	// A user with a group: the contract carries its names, unless excluded.
	got, err := s.User(ctx, "ANN", nil)
	must(t, err)
	if *got.ID != "ann" || !reflect.DeepEqual(got.Groups, []string{"readers"}) {
		t.Errorf("User(ANN) = %+v", got)
	}
	got, err = s.User(ctx, "ann", []string{"groups"})
	must(t, err)
	if got.Groups != nil {
		t.Errorf("excluded groups came back: %+v", got)
	}
	if _, err := s.User(ctx, "nobody", nil); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("an unknown user: %v", err)
	}

	two, one := 2, 1
	list, err := s.Users(ctx, accessapi.SCIMListRequest{Filter: `userName sw "e" or userName sw "a"`, StartIndex: &two, Count: &one})
	must(t, err)
	if list.TotalResults != 2 || list.StartIndex != 2 || list.ItemsPerPage != 1 || len(list.Users) != 1 || *list.Users[0].ID != "eve" {
		t.Errorf("list %+v", list)
	}
	if _, err := s.Users(ctx, accessapi.SCIMListRequest{Filter: "("}); err == nil {
		t.Error("a malformed filter was accepted")
	}

	replaced, err := s.ReplaceUser(ctx, "eve", accessapi.SCIMUser{Active: flag(false)})
	must(t, err)
	if *replaced.Active || *replaced.ID != "eve" {
		t.Errorf("replaced %+v", replaced)
	}
	patched, err := s.PatchUser(ctx, "eve", []accessapi.SCIMPatchOp{
		{Op: "Replace", Path: "active", Value: "True"},
		{Op: "replace", Path: `emails[type eq "work"].value`, Value: "new@example.com"},
	})
	must(t, err)
	if !*patched.Active || (*patched.Emails)[0] != (accessapi.SCIMEmail{Value: "new@example.com", Primary: true}) {
		t.Errorf("patched %+v", patched)
	}
	must(t, s.DeleteUser(ctx, "eve"))
	if err := s.DeleteUser(ctx, "eve"); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("a repeated delete: %v", err)
	}
	// A write admits its caller again: ann holds no scope.
	plain, err := w.api.Authenticator.Basic(t.Context(), "ann", "secret")
	must(t, err)
	ann := kernel.WithPrincipal(t.Context(), plain)
	if _, err := s.CreateUser(ann, accessapi.SCIMUser{UserName: str("late"), Emails: &[]accessapi.SCIMEmail{{Value: "l@example.com"}}}); !errors.Is(err, kernel.ErrForbidden) {
		t.Errorf("a create without the scope: %v", err)
	}
}

// TestUnitModuleSCIMGroupsBinding: the binding hands the six group
// operations to access/core/scim and back, member for member: a contract
// group's members reach the rules under their SCIM names, and what the
// rules return comes back as the contract's group and list.
func TestUnitModuleSCIMGroupsBinding(t *testing.T) {
	w := newWorld(t)
	s := w.api.SCIM
	must(t, w.st.Users().Create(t.Context(), model.User{
		Name: "root", Admin: true, Status: model.UserEnabled, PasswordHash: w.ann.PasswordHash,
	}))
	must(t, w.st.Users().Create(t.Context(), model.User{Name: "bob", Status: model.UserEnabled}))
	root, err := w.api.Authenticator.Basic(t.Context(), "root", "secret")
	must(t, err)
	ctx := kernel.WithPrincipal(t.Context(), root)
	str := func(v string) *string { return &v }
	members := func(names ...string) *[]accessapi.SCIMMember {
		out := make([]accessapi.SCIMMember, 0, len(names))
		for _, n := range names {
			out = append(out, accessapi.SCIMMember{Value: n, Display: n})
		}
		return &out
	}

	created, err := s.CreateGroup(ctx, accessapi.SCIMGroup{
		ID: str("ignored"), DisplayName: str("Team A"), Description: str("first"), ExternalID: str("ext-1"),
		Members: &[]accessapi.SCIMMember{{Value: "ANN", Display: "whoever"}},
	})
	must(t, err)
	want := accessapi.SCIMGroup{
		ID: str("Team A"), DisplayName: str("Team A"), Description: str("first"), ExternalID: str("ext-1"), Members: members("ann"),
	}
	if !reflect.DeepEqual(created, want) {
		t.Fatalf("created %+v, want %+v", created, want)
	}
	stored, err := w.st.Groups().Get(ctx, "Team A")
	must(t, err)
	if !reflect.DeepEqual(stored.Members, []string{"ann"}) || stored.Realm != model.RealmInternal || stored.AdminPrivileges || stored.AutoJoin {
		t.Errorf("stored %+v", stored)
	}

	got, err := s.Group(ctx, "Team A", nil)
	must(t, err)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Group(Team A) = %+v", got)
	}
	got, err = s.Group(ctx, "Team A", []string{"members"})
	must(t, err)
	if got.Members != nil || *got.ID != "Team A" {
		t.Errorf("excluded members came back: %+v", got)
	}
	if _, err := s.Group(ctx, "nobody", nil); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("an unknown group: %v", err)
	}

	one := 1
	list, err := s.Groups(ctx, accessapi.SCIMListRequest{Filter: `displayName sw "T" or displayName eq "readers"`, Count: &one})
	must(t, err)
	if list.TotalResults != 2 || list.StartIndex != 1 || list.ItemsPerPage != 1 || len(list.Groups) != 1 || *list.Groups[0].ID != "Team A" {
		t.Errorf("list %+v", list)
	}
	if _, err := s.Groups(ctx, accessapi.SCIMListRequest{Filter: "("}); err == nil {
		t.Error("a malformed filter was accepted")
	}

	replaced, err := s.ReplaceGroup(ctx, "Team A", accessapi.SCIMGroup{Members: members("bob")})
	must(t, err)
	if !reflect.DeepEqual(replaced.Members, members("bob")) || *replaced.Description != "first" {
		t.Errorf("replaced %+v", replaced)
	}
	must(t, s.PatchGroup(ctx, "Team A", []accessapi.SCIMPatchOp{
		{Op: "Add", Path: "members", Value: []any{map[string]any{"value": "ann"}}},
		{Op: "remove", Path: "description"},
	}))
	stored, err = w.st.Groups().Get(ctx, "Team A")
	must(t, err)
	if !reflect.DeepEqual(stored.Members, []string{"ann", "bob"}) || stored.Description != "" {
		t.Errorf("patched to %+v", stored)
	}
	must(t, s.DeleteGroup(ctx, "Team A"))
	if err := s.DeleteGroup(ctx, "Team A"); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("a repeated delete: %v", err)
	}
	// A write admits its caller again: ann holds no scope.
	plain, err := w.api.Authenticator.Basic(t.Context(), "ann", "secret")
	must(t, err)
	if _, err := s.CreateGroup(kernel.WithPrincipal(t.Context(), plain), accessapi.SCIMGroup{DisplayName: str("x")}); !errors.Is(err, kernel.ErrForbidden) {
		t.Errorf("a caller without the scope: %v", err)
	}
}
