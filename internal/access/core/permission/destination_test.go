package permission_test

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/access/core/permission"
)

const (
	distribute = api.ActionExecute
	del        = api.ActionDelete
)

// TestUnitDestinationEncoding: destinations round-trip through a section's
// targets, one target per destination keyed by its patterns; equal ones
// collapse, a key collision keeps both, and an empty destination is "*".
// Patterns without a prefix, as the platform provider may send, decode to
// a destination that matches every edge.
func TestUnitDestinationEncoding(t *testing.T) {
	in := []api.Destination{
		{SiteName: "eu-*", CityName: "Paris", CountryCodes: []string{"FR", "DE"}},
		{SiteName: "us-east"},
		{SiteName: "us-east"},
		{},
		// "a;city/b" joins to the same key as site a and city b.
		{SiteName: "a;city/b"},
		{SiteName: "a", CityName: "b"},
	}
	targets := permission.EncodeDestinations(in)
	want := map[string]model.Target{
		"site/eu-*;city/Paris;country/FR;country/DE": {
			Include: []string{"site/eu-*", "city/Paris", "country/FR", "country/DE"}, Exclude: []string{},
		},
		"site/us-east":    {Include: []string{"site/us-east"}, Exclude: []string{}},
		"*":               {Include: []string{}, Exclude: []string{}},
		"site/a;city/b":   {Include: []string{"site/a;city/b"}, Exclude: []string{}},
		"site/a;city/b#2": {Include: []string{"site/a", "city/b"}, Exclude: []string{}},
	}
	if !reflect.DeepEqual(targets, want) {
		t.Fatalf("targets = %#v\nwant %#v", targets, want)
	}
	got := permission.DecodeDestinations(targets)
	wantBack := []api.Destination{
		{},
		{SiteName: "a;city/b"},
		{SiteName: "a", CityName: "b"},
		{SiteName: "eu-*", CityName: "Paris", CountryCodes: []string{"FR", "DE"}},
		{SiteName: "us-east"},
	}
	if !reflect.DeepEqual(got, wantBack) {
		t.Fatalf("decoded = %#v\nwant %#v", got, wantBack)
	}
	foreign := permission.DecodeDestinations(map[string]model.Target{
		"edges": {Include: []string{"**", "site/x", "site/y", "city/c", "city/d"}},
	})
	if !reflect.DeepEqual(foreign, []api.Destination{{SiteName: "x", CityName: "c"}}) {
		t.Fatalf("foreign patterns decode to %#v", foreign)
	}
}

// TestUnitPutDestination: a Distribution write creates a permission with
// only a destination section, then replaces that section alone, keeping
// the description and the artifact section an Access write stored, byte for
// byte; a section written through Access with its own targets reads back
// unchanged. The view shows only the destination actions.
func TestUnitPutDestination(t *testing.T) {
	db := seeded(t)
	s := service(db)
	ctx := context.Background()
	created, err := s.PutDestination(ctx, api.DestinationPermission{
		Name:         "edges",
		Destinations: []api.Destination{{SiteName: "eu-*"}},
		Users:        map[string]api.Actions{"BOB": distribute},
	})
	if err != nil || !created {
		t.Fatalf("create = %v, %v", created, err)
	}
	p, err := s.Get(ctx, "edges")
	if err != nil || len(p.Resources) != 1 || p.Resources[api.ResourceDestination].Actions.Users["bob"] != distribute {
		t.Fatalf("stored %+v, %v", p, err)
	}

	accessWritten := model.Permission{
		Name: "mixed", Description: "kept",
		Resources: map[api.ResourceType]model.Resource{
			api.ResourceArtifact: artifact(everywhere("libs-local"), map[string]api.Actions{"carol": r}, nil),
			api.ResourceDestination: {
				Actions: model.Grants{Users: map[string]api.Actions{"carol": r | distribute}},
				Targets: map[string]model.Target{"provider": {Include: []string{"**"}, Exclude: []string{}}},
			},
		},
	}
	if _, err := s.Put(ctx, accessWritten); err != nil {
		t.Fatal(err)
	}
	before, err := s.Get(ctx, "mixed")
	if err != nil {
		t.Fatal(err)
	}
	view, ok := permission.DestinationOf(before)
	if !ok || !reflect.DeepEqual(view, api.DestinationPermission{
		Name: "mixed", Destinations: []api.Destination{{}},
		Users: map[string]api.Actions{"carol": distribute}, Groups: map[string]api.Actions{},
	}) {
		t.Fatalf("view of an Access-written section = %+v, %v", view, ok)
	}
	if !reflect.DeepEqual(before.Resources[api.ResourceDestination], accessWritten.Resources[api.ResourceDestination]) {
		t.Fatalf("Access echo changed: %+v", before.Resources[api.ResourceDestination])
	}

	if created, err := s.PutDestination(ctx, api.DestinationPermission{
		Name:         "mixed",
		Destinations: []api.Destination{{SiteName: "us-east"}},
		Groups:       map[string]api.Actions{"devs": distribute | del},
	}); err != nil || created {
		t.Fatalf("replace = %v, %v", created, err)
	}
	after, err := s.Get(ctx, "mixed")
	if err != nil {
		t.Fatal(err)
	}
	if after.Description != "kept" || !reflect.DeepEqual(after.Resources[api.ResourceArtifact], before.Resources[api.ResourceArtifact]) {
		t.Fatalf("other sections changed: %+v", after)
	}
	view, _ = permission.DestinationOf(after)
	if !reflect.DeepEqual(view.Destinations, []api.Destination{{SiteName: "us-east"}}) ||
		len(view.Users) != 0 || view.Groups["devs"] != distribute|del {
		t.Fatalf("replaced view = %+v", view)
	}
	if _, ok := permission.DestinationOf(model.Permission{Name: "none"}); ok {
		t.Fatal("a permission without a destination section has a view")
	}

	for name, d := range map[string]api.DestinationPermission{
		"unknown user":     {Name: "bad", Users: map[string]api.Actions{"nobody": distribute}},
		"unknown group":    {Name: "bad", Groups: map[string]api.Actions{"nobody": distribute}},
		"bad site":         {Name: "bad", Destinations: []api.Destination{{SiteName: "["}}},
		"bad name":         {Name: "a/b"},
		"pattern too long": {Name: "bad", Destinations: []api.Destination{{SiteName: string(make([]byte, permission.MaxPatternLength))}}},
	} {
		if _, err := s.PutDestination(ctx, d); !errors.Is(err, permission.ErrInvalid) {
			t.Errorf("%s: %v, want ErrInvalid", name, err)
		}
	}
}

// TestUnitDropResource: dropping the destination section keeps a
// permission's other sections, removes a permission left with none, and is
// ErrNotFound for a missing permission or section.
func TestUnitDropResource(t *testing.T) {
	db := seeded(t)
	s := service(db)
	ctx := context.Background()
	both := model.Permission{
		Name: "both",
		Resources: map[api.ResourceType]model.Resource{
			api.ResourceArtifact: artifact(everywhere("libs-local"), map[string]api.Actions{"carol": r}, nil),
			api.ResourceDestination: {
				Actions: model.Grants{Users: map[string]api.Actions{"carol": distribute}},
				Targets: permission.EncodeDestinations([]api.Destination{{SiteName: "*"}}),
			},
		},
	}
	if _, err := s.Put(ctx, both); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PutDestination(ctx, api.DestinationPermission{Name: "only"}); err != nil {
		t.Fatal(err)
	}
	if err := s.DropResource(ctx, "both", api.ResourceDestination); err != nil {
		t.Fatal(err)
	}
	p, err := s.Get(ctx, "both")
	if err != nil || len(p.Resources) != 1 || !p.Updated.Equal(clock) {
		t.Fatalf("after drop: %+v, %v", p, err)
	}
	if err := s.DropResource(ctx, "both", api.ResourceDestination); !errors.Is(err, permission.ErrNotFound) {
		t.Fatalf("drop a missing section: %v", err)
	}
	if err := s.DropResource(ctx, "only", api.ResourceDestination); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(ctx, "only"); !errors.Is(err, permission.ErrNotFound) {
		t.Fatalf("emptied permission kept: %v", err)
	}
	if err := s.DropResource(ctx, "missing", api.ResourceDestination); !errors.Is(err, permission.ErrNotFound) {
		t.Fatalf("drop from a missing permission: %v", err)
	}
}

// TestUnitCoversDestination: a user grant of distribute on eu-* covers
// eu-west and not us-east; a group grant works the same way through the
// groups given; the action must be held, from the same permission as the
// matching destination; and with no user only the groups count.
func TestUnitCoversDestination(t *testing.T) {
	db := seeded(t)
	s := service(db)
	ctx := context.Background()
	for _, d := range []api.DestinationPermission{
		{Name: "eu", Destinations: []api.Destination{{SiteName: "eu-*"}}, Users: map[string]api.Actions{"carol": distribute}},
		{Name: "eu-devs", Destinations: []api.Destination{{SiteName: "eu-*"}}, Groups: map[string]api.Actions{"devs": distribute}},
		// Delete on us-east, but distribute only on asia: the two never join.
		{Name: "us-delete", Destinations: []api.Destination{{SiteName: "us-east"}}, Users: map[string]api.Actions{"carol": del}},
		{Name: "asia", Destinations: []api.Destination{{SiteName: "asia-*"}}, Users: map[string]api.Actions{"carol": distribute}},
	} {
		if _, err := s.PutDestination(ctx, d); err != nil {
			t.Fatal(err)
		}
	}
	// An artifact-only permission naming carol is read and skipped.
	if _, err := s.Put(ctx, model.Permission{Name: "art", Resources: map[api.ResourceType]model.Resource{
		api.ResourceArtifact: artifact(everywhere("libs-local"), map[string]api.Actions{"carol": r}, nil),
	}}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name   string
		user   string
		groups []string
		site   string
		want   api.Actions
		covers bool
	}{
		{"user on eu-west", "Carol", nil, "eu-west", distribute, true},
		{"user on us-east", "carol", nil, "us-east", distribute, false},
		{"user delete on us-east", "carol", nil, "us-east", del, true},
		{"user both on us-east", "carol", nil, "us-east", distribute | del, false},
		{"group on eu-west", "bob", []string{"devs"}, "eu-west", distribute, true},
		{"group on us-east", "bob", []string{"devs"}, "us-east", distribute, false},
		{"user without the group", "bob", nil, "eu-west", distribute, false},
		{"groups alone", "", []string{"devs"}, "eu-west", distribute, true},
	} {
		got, err := s.CoversDestination(ctx, c.user, c.groups, c.site, "", "", c.want)
		if err != nil || got != c.covers {
			t.Errorf("%s: %v, %v; want %v", c.name, got, err, c.covers)
		}
	}
}

// TestUnitDestinationStoreFailures: a failing store read fails the drop
// and the coverage check.
func TestUnitDestinationStoreFailures(t *testing.T) {
	ctx := context.Background()
	f := &faulty{Store: seeded(t)}
	s := permission.Service{Store: f, Now: func() time.Time { return clock }}
	if _, err := s.PutDestination(ctx, api.DestinationPermission{Name: "x"}); err != nil {
		t.Fatal(err)
	}
	for op, call := range map[string]func() error{
		"perms.get": func() error { return s.DropResource(ctx, "x", api.ResourceDestination) },
		"perms.forprincipal": func() error {
			_, err := s.CoversDestination(ctx, "carol", nil, "eu", "", "", distribute)
			return err
		},
		"users.get": func() error {
			_, err := s.PutDestination(ctx, api.DestinationPermission{
				Name: "x", Users: map[string]api.Actions{"carol": distribute},
			})
			return err
		},
	} {
		f.fail = op
		if err := call(); !errors.Is(err, errBoom) {
			t.Errorf("%s: %v", op, err)
		}
	}
}
