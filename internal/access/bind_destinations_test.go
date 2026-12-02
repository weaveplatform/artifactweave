package access_test

import (
	"errors"
	"reflect"
	"testing"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// TestUnitDestinationPermissionsBinding: Put creates and returns the view,
// List shows only permissions with a destination section, Get and Delete
// answer kernel.ErrNotFound for a missing permission or section with the
// reason alone, a refused document is kernel.ErrInvalid, and Delete keeps
// the other sections.
func TestUnitDestinationPermissionsBinding(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	d := w.api.DestinationPermissions

	stored, err := d.Put(ctx, accessapi.DestinationPermission{
		Name:         "eu",
		Destinations: []accessapi.Destination{{SiteName: "eu-*", CountryCodes: []string{"FR"}}},
		Users:        map[string]accessapi.Actions{"Ann": accessapi.ActionExecute},
		Groups:       map[string]accessapi.Actions{"readers": accessapi.ActionDelete},
	})
	want := accessapi.DestinationPermission{
		Name:         "eu",
		Destinations: []accessapi.Destination{{SiteName: "eu-*", CountryCodes: []string{"FR"}}},
		Users:        map[string]accessapi.Actions{"ann": accessapi.ActionExecute},
		Groups:       map[string]accessapi.Actions{"readers": accessapi.ActionDelete},
	}
	if err != nil || !reflect.DeepEqual(stored, want) {
		t.Fatalf("Put = %+v, %v", stored, err)
	}
	must(t, w.st.Permissions().Create(ctx, model.Permission{
		Name: "art",
		Resources: map[accessapi.ResourceType]model.Resource{
			accessapi.ResourceBuild: {Targets: map[string]model.Target{accessapi.BuildInfoRepository: {}}},
		},
	}))
	all, err := d.List(ctx)
	if err != nil || len(all) != 1 || all[0].Name != "eu" {
		t.Fatalf("List = %+v, %v", all, err)
	}
	for name, err := range map[string]error{
		"missing":    second(d.Get(ctx, "missing")),
		"no section": second(d.Get(ctx, "art")),
		"delete":     d.Delete(ctx, "art"),
	} {
		if !errors.Is(err, kernel.ErrNotFound) || errors.Is(err, errBoom) {
			t.Errorf("%s: %v, want ErrNotFound", name, err)
		}
	}
	if err := second(d.Get(ctx, "missing")); err.Error() != "Permission 'missing' does not exist" {
		t.Errorf("missing reads %q", err)
	}
	_, err = d.Put(ctx, accessapi.DestinationPermission{
		Name: "bad", Users: map[string]accessapi.Actions{"nobody": accessapi.ActionExecute},
	})
	if !errors.Is(err, kernel.ErrInvalid) || err.Error() != "User 'nobody' does not exist" {
		t.Errorf("Put naming an unknown user = %v", err)
	}
	must(t, d.Delete(ctx, "eu"))
	if _, err := d.Get(ctx, "eu"); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("after Delete: %v", err)
	}
	canceled := canceledContext(ctx)
	if _, err := d.List(canceled); err == nil {
		t.Error("List with a canceled context succeeded")
	}
	if _, err := d.Covers(canceled, kernel.Principal{Name: "ann"}, "eu-west", "", "", accessapi.ActionExecute); err == nil {
		t.Error("Covers with a canceled context succeeded")
	}
}

// TestUnitDestinationCovers: an administrator is always covered and
// anonymous never; a user and a group grant cover matching edges; a token
// narrowed to groups acts through its groups alone, and one narrowed to a
// project or to resources covers nothing.
func TestUnitDestinationCovers(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	d := w.api.DestinationPermissions
	for _, p := range []accessapi.DestinationPermission{
		{
			Name: "user", Destinations: []accessapi.Destination{{SiteName: "eu-*"}},
			Users: map[string]accessapi.Actions{"ann": accessapi.ActionExecute},
		},
		{
			Name: "group", Destinations: []accessapi.Destination{{SiteName: "asia-*"}},
			Groups: map[string]accessapi.Actions{"readers": accessapi.ActionExecute},
		},
	} {
		if _, err := d.Put(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	ann := kernel.Principal{Name: "ann", Groups: []string{"readers"}}
	token := func(project string, entries ...kernel.ScopeEntry) kernel.Principal {
		p := ann
		p.IsTokenAuthenticated, p.TokenID, p.TokenProject = true, "t", project
		p.Scope = kernel.Scope{Entries: entries}
		return p
	}
	groups := kernel.ScopeEntry{Kind: kernel.ScopeGroups, Names: []string{"readers"}}
	for _, c := range []struct {
		name   string
		p      kernel.Principal
		site   string
		action accessapi.Actions
		want   bool
	}{
		{"admin", kernel.Principal{Name: "root", Admin: true}, "anywhere", accessapi.ActionDelete, true},
		{"anonymous", kernel.Principal{Name: "anonymous", Anonymous: true}, "eu-west", accessapi.ActionExecute, false},
		{"no action", ann, "eu-west", 0, false},
		{"user grant", ann, "eu-west", accessapi.ActionExecute, true},
		{"elsewhere", ann, "us-east", accessapi.ActionExecute, false},
		{"group grant", ann, "asia-1", accessapi.ActionExecute, true},
		{"action not granted", ann, "eu-west", accessapi.ActionDelete, false},
		{"user token", token("", kernel.UserScope().Entries...), "eu-west", accessapi.ActionExecute, true},
		{"groups token, user grant", token("", groups), "eu-west", accessapi.ActionExecute, false},
		{"groups token, group grant", token("", groups), "asia-1", accessapi.ActionExecute, true},
		{"project token", token("proj", kernel.UserScope().Entries...), "eu-west", accessapi.ActionExecute, false},
		{
			"resource token",
			token("", kernel.ScopeEntry{Kind: kernel.ScopeArtifact, Target: "libs-local"}),
			"eu-west", accessapi.ActionExecute, false,
		},
	} {
		got, err := d.Covers(ctx, c.p, c.site, "", "", c.action)
		if err != nil || got != c.want {
			t.Errorf("%s: Covers = %v, %v; want %v", c.name, got, err, c.want)
		}
	}
}
