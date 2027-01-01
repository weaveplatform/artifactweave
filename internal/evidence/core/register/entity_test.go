package register

import (
	"strings"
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
		"a release bundle's statement":        {evidenceapi.Subject{Type: evidenceapi.SubjectReleaseBundle, Repository: "release-bundles-v2", Path: "app/1/release-bundle.json.evd"}, true},
		"another file as a release bundle's":  {evidenceapi.Subject{Type: evidenceapi.SubjectReleaseBundle, Repository: "release-bundles-v2", Path: "app/1/a.txt"}, false},
		"a statement elsewhere":               {evidenceapi.Subject{Type: evidenceapi.SubjectReleaseBundle, Repository: "libs-local", Path: "app/1/release-bundle.json.evd"}, false},
		"a statement as a file":               {evidenceapi.Subject{Type: evidenceapi.SubjectArtifact, Repository: "release-bundles-v2", Path: "app/1/release-bundle.json.evd"}, false},
		"a statement as a build":              {evidenceapi.Subject{Type: evidenceapi.SubjectBuild, Repository: "alpha-release-bundles-v2", Path: "app/1/release-bundle.json.evd"}, false},
		"a file named like one elsewhere":     {evidenceapi.Subject{Type: evidenceapi.SubjectArtifact, Repository: "libs-local", Path: "app/1/release-bundle.json.evd"}, true},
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

// TestUnitEntityNames: which types and ids a free entity may have, and the
// type and id a path is the placeholder of, which only the path EntityPath
// gives is.
func TestUnitEntityNames(t *testing.T) {
	for entityType, want := range map[string]bool{
		"sbom": true, "-_.A-Za-z0-9": true, strings.Repeat("a", 64): true,
		"": false, ".": false, "..": false, "a/b": false, "a b": false, "é": false, strings.Repeat("a", 65): false,
		TypeArtifact: false, TypePackageVersion: false, TypeBuildVersion: false,
		TypeReleaseBundleVersion: false, TypeApplicationVersion: false, "sha256": false,
	} {
		if got := FreeType(entityType); got != want {
			t.Errorf("FreeType(%q) = %v, want %v", entityType, got, want)
		}
	}
	for id, want := range map[string]bool{
		"app-1.0_x": true, "sha256": true, strings.Repeat("a", 65): true,
		"": false, ".": false, "..": false, "a/b": false, "a:b": false, "a\n": false,
	} {
		if got := FreeID(id); got != want {
			t.Errorf("FreeID(%q) = %v, want %v", id, got, want)
		}
	}
	if entityType, id, ok := EntityOf(EntityPath("sbom", "app-1")); entityType != "sbom" || id != "app-1" || !ok {
		t.Errorf("EntityOf the placeholder's path = %q, %q, %v", entityType, id, ok)
	}
	shard := hexSHA256("app-1")[:2]
	for _, p := range []string{
		"", ".entities", ".entities/", ".entities/sbom", ".entities/sbom/" + shard, ".entities/sbom/zz/app-1",
		".entities/sbom/" + shard + "/app-1/more", ".entities/artifact/" + shard + "/app-1", "org/.entities/sbom/" + shard + "/app-1",
		"sbom/" + shard + "/app-1", ".entities/sbom/" + hexSHA256("a:b")[:2] + "/a:b",
	} {
		if entityType, id, ok := EntityOf(p); ok || entityType != "" || id != "" {
			t.Errorf("EntityOf(%q) = %q, %q, %v; want none", p, entityType, id, ok)
		}
	}
}

// TestUnitStatementNames: a statement names an entity only by its type and
// id alone, and a file by its SHA-256 beside whatever else it holds. What
// StatementDigest gives, Names accepts.
func TestUnitStatementNames(t *testing.T) {
	const sha = "abc123"
	entity := evidenceapi.Subject{Type: evidenceapi.SubjectEntity, EntityType: "sbom", EntityID: "app-1", SHA256: sha}
	file := evidenceapi.Subject{Type: evidenceapi.SubjectArtifact, SHA256: sha}
	build := evidenceapi.Subject{Type: evidenceapi.SubjectBuild, SHA256: sha}
	for name, tc := range map[string]struct {
		subject evidenceapi.Subject
		digest  map[string]string
		want    bool
	}{
		"an entity":                        {entity, map[string]string{"sbom": "app-1"}, true},
		"another id":                       {entity, map[string]string{"sbom": "app-2"}, false},
		"another case of the id":           {entity, map[string]string{"sbom": "APP-1"}, false},
		"another type":                     {entity, map[string]string{"scan": "app-1"}, false},
		"an entity and a file":             {entity, map[string]string{"sbom": "app-1", "sha256": sha}, false},
		"the placeholder's own digest":     {entity, map[string]string{"sha256": sha}, false},
		"nothing about an entity":          {entity, nil, false},
		"an entity without a type and id":  {evidenceapi.Subject{Type: evidenceapi.SubjectEntity}, map[string]string{"": ""}, false},
		"a file":                           {file, map[string]string{"sha256": sha}, true},
		"a file in upper case":             {file, map[string]string{"sha256": "ABC123"}, true},
		"a file with more digests":         {file, map[string]string{"sha256": sha, "sha512": "ff"}, true},
		"another file":                     {file, map[string]string{"sha256": "ff"}, false},
		"a file by another algorithm":      {file, map[string]string{"sha512": sha}, false},
		"a file whose digest is not known": {evidenceapi.Subject{Type: evidenceapi.SubjectArtifact}, nil, false},
		"a build":                          {build, map[string]string{"sha256": sha}, true},
	} {
		if got := Names(tc.subject, tc.digest); got != tc.want {
			t.Errorf("%s: Names = %v, want %v", name, got, tc.want)
		}
	}
	for _, s := range []evidenceapi.Subject{entity, file, build} {
		if digest := StatementDigest(s); len(digest) != 1 || !Names(s, digest) {
			t.Errorf("StatementDigest(%+v) = %v, which does not name it", s, digest)
		}
	}
}

// TestUnitReservedIDs: a package version's id is split at its last
// separator, and a build's last segment is its start time only when it has
// the digits of one and a name and number stand before it.
func TestUnitReservedIDs(t *testing.T) {
	for id, want := range map[string][2]string{
		"pkg/versions/1.0":                {"pkg", "1.0"},
		"@scope/pkg/versions/1.0":         {"@scope/pkg", "1.0"},
		"a/versions/b/versions/1":         {"a/versions/b", "1"},
		"library/app/versions/sha256:abc": {"library/app", "sha256:abc"},
		"pkg":                             {},
		"pkg/1.0":                         {},
		"pkg/versions/":                   {},
		"/versions/1.0":                   {},
	} {
		name, version, ok := PackageVersion(id)
		if name != want[0] || version != want[1] || ok != (want[0] != "") {
			t.Errorf("PackageVersion(%q) = %q, %q, %v; want %q", id, name, version, ok, want)
		}
	}
	for id, want := range map[string][3]string{
		"app/7":                    {"app", "7"},
		"app/7/1700000000":         {"app", "7", "1700000000"},
		"app/7/1700000000000":      {"app", "7", "1700000000000"},
		"team/app/7":               {"team/app", "7"},
		"team/app/7/1700000000000": {"team/app", "7", "1700000000000"},
		// A number of ten digits, with no segment that could be a name before it.
		"app/1700000000": {"app", "1700000000"},
		// Fewer digits than a time has: a number.
		"team/app/20260301": {"team/app", "20260301"},
		"app/7/17000000x0":  {"app/7", "17000000x0"},
		"app":               {}, "app/": {}, "/7": {}, "": {}, "//1700000000": {},
	} {
		name, number, started, ok := BuildVersion(id)
		if got := [3]string{name, number, started}; got != want || ok != (want[0] != "") {
			t.Errorf("BuildVersion(%q) = %q, %v; want %q", id, got, ok, want)
		}
	}
	for id, want := range map[string][2]string{
		"app/1.0.0": {"app", "1.0.0"}, "app": {}, "app/": {}, "/1.0.0": {}, "": {}, "app/1.0.0/more": {}, "app/1.0.0/": {},
	} {
		name, version, ok := ReleaseBundleVersion(id)
		if got := [2]string{name, version}; got != want || ok != (want[0] != "") {
			t.Errorf("ReleaseBundleVersion(%q) = %q, %v; want %q", id, got, ok, want)
		}
	}
	if got := EntityDigest("app-1"); got != hexSHA256("app-1") {
		t.Errorf("EntityDigest = %q", got)
	}
}
