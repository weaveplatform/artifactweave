package register

import (
	"testing"

	evidenceapi "github.com/weaveplatform/artifactweave/internal/evidence/api"
)

// TestUnitEntityRule: a record of type entity exists only at the path its
// own type and id give, and any other record only outside the entities
// folder; an entity's project and application stay only in the repository
// that is that scope's for the entity's type.
func TestUnitEntityRule(t *testing.T) {
	shard := hexSHA256("checkout")[:2]
	at := ".entities/service/" + shard + "/checkout"
	if got := EntityPath("service", "checkout"); got != at {
		t.Fatalf("EntityPath = %q, want %q", got, at)
	}
	entity := func(path string) evidenceapi.Subject {
		return evidenceapi.Subject{Type: evidenceapi.SubjectEntity, Path: path, EntityType: "service", EntityID: "checkout"}
	}
	for name, tc := range map[string]struct {
		subject evidenceapi.Subject
		want    bool
	}{
		"an entity at its path":               {entity(at), true},
		"an entity under another type":        {entity(".entities/team/" + shard + "/checkout"), false},
		"an entity under another id":          {entity(".entities/service/" + shard + "/billing"), false},
		"an entity under another shard":       {entity(".entities/service/zz/checkout"), false},
		"an entity at an ordinary path":       {entity("org/checkout"), false},
		"an entity without a type":            {evidenceapi.Subject{Type: evidenceapi.SubjectEntity, Path: at, EntityID: "checkout"}, false},
		"an entity without an id":             {evidenceapi.Subject{Type: evidenceapi.SubjectEntity, Path: at, EntityType: "service"}, false},
		"a file at an ordinary path":          {evidenceapi.Subject{Type: evidenceapi.SubjectArtifact, Path: "org/app.jar"}, true},
		"a file below the entities folder":    {evidenceapi.Subject{Type: evidenceapi.SubjectArtifact, Path: at}, false},
		"a file that is the entities folder":  {evidenceapi.Subject{Type: evidenceapi.SubjectArtifact, Path: ".entities"}, false},
		"a file beside the entities folder":   {evidenceapi.Subject{Type: evidenceapi.SubjectArtifact, Path: ".entities-old/app.jar"}, true},
		"a package below the entities folder": {evidenceapi.Subject{Type: evidenceapi.SubjectPackage, Path: at, EntityType: "service", EntityID: "checkout"}, false},
		"a build at an ordinary path":         {evidenceapi.Subject{Type: evidenceapi.SubjectBuild, Path: "app/1-1.json"}, true},
	} {
		if got := Placed(tc.subject); got != tc.want {
			t.Errorf("%s: Placed = %v, want %v", name, got, tc.want)
		}
	}

	for name, tc := range map[string]struct {
		scope, entityType, want string
	}{
		"a project's":    {"proj", "service", "proj-service-entity"},
		"without scope":  {"", "service", "service-entity"},
		"an application": {"shop", "team", "shop-team-entity"},
	} {
		if got := EntityRepository(tc.scope, tc.entityType); got != tc.want {
			t.Errorf("%s: EntityRepository = %q, want %q", name, got, tc.want)
		}
	}

	in := func(repository, project, application string) evidenceapi.Subject {
		s := entity(at)
		s.Repository, s.Project, s.Application = repository, project, application
		return s
	}
	for name, tc := range map[string]struct {
		subject              evidenceapi.Subject
		project, application string
	}{
		"a project's entity in its repository":        {in("proj-service-entity", "proj", ""), "proj", ""},
		"a project's entity copied elsewhere":         {in("other-service-entity", "proj", ""), "", ""},
		"a project's entity in a plain repository":    {in("libs-local", "proj", ""), "", ""},
		"an application's entity in its repository":   {in("shop-service-entity", "", "shop"), "", "shop"},
		"an application's entity copied elsewhere":    {in("proj-service-entity", "", "shop"), "", ""},
		"an entity without scope":                     {in("service-entity", "", ""), "", ""},
		"another type's repository of the same scope": {in("proj-team-entity", "proj", ""), "", ""},
	} {
		got := Scoped(tc.subject)
		if got.Project != tc.project || got.Application != tc.application {
			t.Errorf("%s: scope = %q, %q; want %q, %q", name, got.Project, got.Application, tc.project, tc.application)
		}
		want := tc.subject
		want.Project, want.Application = tc.project, tc.application
		if got != want {
			t.Errorf("%s: Scoped changed more than the scope: %+v", name, got)
		}
	}
}
