package service_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	evidenceapi "github.com/weaveplatform/artifactweave/internal/evidence/api"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/register"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/service"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

// entityRepos are the repositories entityWorld adds: one for each scope
// that has a key of its own.
var entityRepos = []string{"sbom-entity", "p1-sbom-entity", "shop-sbom-entity"}

// entityWorld is prepareWorld with the repositories of the type sbom.
func entityWorld(t *testing.T) (*world, *leads, *builds) {
	t.Helper()
	w, l, b := prepareWorld(t)
	for _, key := range entityRepos {
		w.repos.configs[key] = repo.Config{Key: key, Class: repo.Local, PackageType: repo.Generic}
	}
	return w, l, b
}

// curator may create, read and revoke in every repository but up's.
func curator() context.Context {
	all := create | revoke
	grants := []grant{
		{accessapi.ResourceArtifact, "libs-local", "", all},
		{accessapi.ResourceArtifact, "fed-local", "", all},
		{accessapi.ResourceArtifact, buildRepo, register.EntitiesFolder, all},
		{accessapi.ResourceBuild, buildRepo, "", all},
	}
	for _, key := range entityRepos {
		grants = append(grants, grant{accessapi.ResourceArtifact, key, "", all})
	}
	return as("cora", grants...)
}

// about is a verifying envelope whose subject digest is the JSON object
// digest.
func (w *world) about(digest string) []byte {
	return w.envelope([]byte(`{"_type":"https://in-toto.io/Statement/v1","subject":[{"digest":`+digest+
		`}],"predicateType":"`+slsa+`","predicate":{"builder":"ci"}}`), "signer", "")
}

func (w *world) createFor(ctx context.Context, e service.Entity, digest string) (evidenceapi.Evidence, error) {
	return w.svc.CreateForEntity(ctx, e, service.CreateRequest{ProviderID: "ci", Body: w.about(digest)})
}

func ofEntity(e service.Entity) service.PrepareRequest {
	return service.PrepareRequest{
		SubjectType: "entity", EntityType: e.Type, EntityID: e.ID, EntityRepo: e.Repository, ProjectKey: e.Project,
		ApplicationKey: e.Application, PredicateType: slsa, Predicate: json.RawMessage(`{"builder":"ci"}`),
	}
}

// TestUnitEntityScopes: a free entity's evidence is about the placeholder
// in the repository its scope names. The create stores the placeholder, a
// read and a prepare do not; the statement prepared, signed and posted is
// accepted; and the evidence is read and revoked by the same address.
func TestUnitEntityScopes(t *testing.T) {
	const digest = `{"sbom":"app-1"}`
	at := register.EntityPath("sbom", "app-1")
	for _, tc := range []struct {
		name       string
		entity     service.Entity
		repository string
		url        string
	}{
		{"no scope", service.Entity{}, "sbom-entity", ""},
		{"a repository", service.Entity{Repository: "libs-local"}, "libs-local", "?repo=libs-local"},
		{"a federated repository", service.Entity{Repository: "fed-local"}, "fed-local", "?repo=fed-local"},
		{"a project", service.Entity{Project: "p1"}, "p1-sbom-entity", "?project=p1"},
		{"an application", service.Entity{Application: "shop"}, "shop-sbom-entity", "?application=shop"},
		// Not a build, though builds are what the repository is for.
		{"the build-info repository", service.Entity{Repository: buildRepo}, buildRepo, "?repo=" + buildRepo},
	} {
		w, _, _ := entityWorld(t)
		e := tc.entity
		e.Type, e.ID = "sbom", "app-1"
		if got, err := w.svc.ByEntity(curator(), e, service.SubjectQuery{}); err != nil || len(got) != 0 {
			t.Errorf("%s: read before a create: %v, %v", tc.name, got, err)
		}
		prepared, err := w.svc.Prepare(curator(), ofEntity(e))
		if err != nil {
			t.Errorf("%s: prepare: %v", tc.name, err)
			continue
		}
		if want := "/evidence/api/v1/entity/sbom/app-1" + tc.url; prepared.PostURL != want {
			t.Errorf("%s: post URL %q, want %q", tc.name, prepared.PostURL, want)
		}
		if !strings.Contains(string(prepared.Payload), `"subject":[{"digest":`+digest+`}]`) {
			t.Errorf("%s: prepared %s", tc.name, prepared.Payload)
		}
		if _, stored := w.files.subjects[tc.repository+"/"+at]; stored {
			t.Errorf("%s: a read or a prepare stored the placeholder", tc.name)
		}

		got, err := w.svc.CreateForEntity(curator(), e, service.CreateRequest{Body: w.envelope(prepared.Payload, "signer", "")})
		want := evidenceapi.Subject{
			Type: evidenceapi.SubjectEntity, Repository: tc.repository, Path: at, SHA256: sha("app-1"),
			EntityType: "sbom", EntityID: "app-1", Project: e.Project, Application: e.Application,
		}
		if err != nil || got.Subject != want || !got.Verdict.Verified() {
			t.Errorf("%s: created %+v, %v; want the subject %+v", tc.name, got, err, want)
			continue
		}
		if !register.Placed(got.Subject) || register.Scoped(got.Subject) != got.Subject {
			t.Errorf("%s: the record would not survive an index run: %+v", tc.name, got.Subject)
		}
		if w.files.subjects[tc.repository+"/"+at].SHA256 != sha("app-1") {
			t.Errorf("%s: the placeholder is not stored", tc.name)
		}
		// A second document finds the placeholder there.
		second, err := w.createFor(curator(), e, digest)
		if err != nil || second.Subject != want {
			t.Errorf("%s: second evidence: %+v, %v", tc.name, second.Subject, err)
		}
		if list, err := w.svc.ByEntity(curator(), e, service.SubjectQuery{}); err != nil || len(list) != 2 {
			t.Errorf("%s: read %v, %v; want both", tc.name, list, err)
		}
		if err := w.svc.RevokeForEntity(curator(), e, got.Name); err != nil {
			t.Errorf("%s: revoke: %v", tc.name, err)
		}
		if list, err := w.svc.ByEntity(curator(), e, service.SubjectQuery{}); err != nil || len(list) != 1 || list[0].ID != second.ID {
			t.Errorf("%s: read after the revocation: %v, %v; want the second alone", tc.name, list, err)
		}
	}
}

// TestUnitEntityAddress: an address that is none is refused with the same
// text by each of the four operations, before anything is looked up or
// stored.
func TestUnitEntityAddress(t *testing.T) {
	const (
		scopeText = "an entity takes only one scope"
		typeText  = "the entity type is not one path segment"
		idText    = "the entity id is not one path segment"
		nulText   = "holds a NUL character"
	)
	w, _, _ := entityWorld(t)
	files, records := len(w.files.subjects), len(w.records())
	for _, tc := range []struct {
		name   string
		entity service.Entity
		text   string
	}{
		{"a repository and a project", service.Entity{Type: "sbom", ID: "a", Repository: "libs-local", Project: "p1"}, scopeText},
		{"a repository and an application", service.Entity{Type: "sbom", ID: "a", Repository: "libs-local", Application: "shop"}, scopeText},
		{"a project and an application", service.Entity{Type: "sbom", ID: "a", Project: "p1", Application: "shop"}, scopeText},
		{"two scopes of a build", service.Entity{Type: "build-version", ID: "a/1", Repository: "libs-local", Project: "p1"}, scopeText},
		{"a release bundle without a version", service.Entity{Type: "release-bundle-version", ID: "a"}, bundleIDText},
		{"a release bundle of three segments", service.Entity{Type: "release-bundle-version", ID: "a/1/2"}, bundleIDText},
		{"a release bundle in a repository", service.Entity{Type: "release-bundle-version", ID: "a/1", Repository: "libs-local"}, bundleScopeText},
		{"a release bundle in an application", service.Entity{Type: "release-bundle-version", ID: "a/1", Application: "shop"}, bundleScopeText},
		{"an application version", service.Entity{Type: "application-version", ID: "a/1"}, "Application version subjects are not supported yet (planned for P25)"},
		{"a type with a space", service.Entity{Type: "s bom", ID: "a"}, typeText},
		{"a type of a dot", service.Entity{Type: "..", ID: "a"}, typeText},
		{"a type past its length", service.Entity{Type: strings.Repeat("a", 65), ID: "a"}, typeText},
		{"a type that reads as a file's digest", service.Entity{Type: "sha256", ID: "a"}, typeText},
		{"no id", service.Entity{Type: "sbom", ID: " "}, idText},
		{"an id of two segments", service.Entity{Type: "sbom", ID: "a/b"}, idText},
		{"an id with a forbidden character", service.Entity{Type: "sbom", ID: "a:b"}, idText},
		{"an id with a NUL", service.Entity{Type: "sbom", ID: "a\x00b"}, nulText},
		{"a scope with a NUL", service.Entity{Type: "sbom", ID: "a", Project: "p\x00"}, nulText},
		{"an artifact without a repository", service.Entity{Type: "artifact", ID: subjectPath}, "the subject of type artifact needs a repository"},
		{"a package without a repository", service.Entity{Type: "package-version", ID: "pkg/versions/1.0", Project: "p1"}, "the subject of type package-version needs a repository"},
		{"an artifact without a path", service.Entity{Type: "artifact", ID: "/", Repository: "libs-local"}, "the id of an artifact is a path"},
		{"a package without a version", service.Entity{Type: "package-version", ID: "pkg/1.0", Repository: "libs-local"}, "the id of a package-version is <name>/versions/<version>"},
		{"a build without a number", service.Entity{Type: "build-version", ID: "app"}, "the id of a build-version is <name>/<number>"},
		{"a build in a repository", service.Entity{Type: "build-version", ID: "app/1", Repository: buildRepo}, "a build-version takes no scope but a project"},
		{"a build of an application", service.Entity{Type: "build-version", ID: "app/1", Application: "shop"}, "a build-version takes no scope but a project"},
		{"a remote repository", service.Entity{Type: "sbom", ID: "a", Repository: "up"}, "repository up is remote, and entities are kept in a local or federated one"},
		{"a virtual repository", service.Entity{Type: "sbom", ID: "a", Repository: "virt"}, "repository virt is virtual, and entities are kept in a local or federated one"},
	} {
		_, err := w.createFor(curator(), tc.entity, `{"sbom":"a"}`)
		wantRefusal(t, tc.name+": create", err, 400, tc.text)
		_, err = w.svc.ByEntity(curator(), tc.entity, service.SubjectQuery{})
		wantRefusal(t, tc.name+": read", err, 400, tc.text)
		wantRefusal(t, tc.name+": revoke", w.svc.RevokeForEntity(curator(), tc.entity, "a.json"), 400, tc.text)
		_, err = w.svc.Prepare(curator(), ofEntity(tc.entity))
		wantRefusal(t, tc.name+": prepare", err, 400, tc.text)
	}
	missing := service.Entity{Type: "scan", ID: "a", Project: "p1"}
	const noRepository = "Repository p1-scan-entity not found"
	_, err := w.createFor(curator(), missing, `{"scan":"a"}`)
	exactRefusal(t, "create in a missing repository", err, 404, noRepository)
	_, err = w.svc.ByEntity(curator(), missing, service.SubjectQuery{})
	exactRefusal(t, "read in a missing repository", err, 404, noRepository)
	exactRefusal(t, "revoke in a missing repository", w.svc.RevokeForEntity(curator(), missing, "a.json"), 404, noRepository)
	_, err = w.svc.Prepare(curator(), ofEntity(missing))
	exactRefusal(t, "prepare in a missing repository", err, 404, noRepository)
	if len(w.files.subjects) != files || len(w.records()) != records || len(w.files.puts) != 0 {
		t.Errorf("the refusals stored something: %v", w.files.puts)
	}

	// Without a caller, and on an edge node.
	sbom := service.Entity{Type: "sbom", ID: "a"}
	if _, err := w.createFor(context.Background(), sbom, `{"sbom":"a"}`); !errors.Is(err, kernel.ErrUnauthenticated) {
		t.Errorf("a create without a caller: %v", err)
	}
	if _, err := w.svc.ByEntity(context.Background(), sbom, service.SubjectQuery{}); !errors.Is(err, kernel.ErrUnauthenticated) {
		t.Errorf("a read without a caller: %v", err)
	}
	w.svc.EdgeRole = true
	_, err = w.createFor(curator(), sbom, `{"sbom":"a"}`)
	wantRefusal(t, "a create on an edge node", err, 403, "edge node")
	wantRefusal(t, "a revocation on an edge node", w.svc.RevokeForEntity(curator(), sbom, "a.json"), 403, "edge node")
}

// TestUnitEntityStatement: the statement's subject digest must be exactly
// the entity's type and id, by the entity's route and by its placeholder's
// path, and a file below the entities folder that is no placeholder takes
// no evidence.
func TestUnitEntityStatement(t *testing.T) {
	w, _, _ := entityWorld(t)
	sbom := service.Entity{Type: "sbom", ID: "app-1", Repository: "libs-local"}
	at := register.EntityPath("sbom", "app-1")
	digests := []string{
		`{"sbom":"app-2"}`, `{"scan":"app-1"}`, `{"sha256":"` + sha("app-1") + `"}`,
		`{"sbom":"app-1","sha256":"` + sha("app-1") + `"}`,
	}
	const text = `the statement's subject digest is not exactly {"<type>": "<id>"} of the entity`
	for _, digest := range digests {
		_, err := w.createFor(curator(), sbom, digest)
		exactRefusal(t, "entity route, "+digest, err, 400, text)
	}
	if _, stored := w.files.subjects["libs-local/"+at]; stored {
		t.Error("a refused statement stored the placeholder")
	}
	_, err := w.create(curator(), "libs-local", at, w.about(`{"sbom":"app-1"}`))
	exactRefusal(t, "a placeholder that is not stored", err, 404, "File not found: libs-local/"+at)

	w.file("libs-local", at, "app-1")
	for _, digest := range digests {
		_, err := w.create(curator(), "libs-local", at, w.about(digest))
		exactRefusal(t, "subject route, "+digest, err, 400, text)
	}
	got, err := w.create(curator(), "libs-local", at, w.about(`{"sbom":"app-1"}`))
	if err != nil || got.Subject.Type != evidenceapi.SubjectEntity || got.Subject.EntityType != "sbom" || got.Subject.EntityID != "app-1" {
		t.Errorf("by the placeholder's path: %+v, %v", got.Subject, err)
	}
	req := ofArtifact("libs-local/" + at)
	prepared, err := w.svc.Prepare(curator(), req)
	if err != nil || !strings.Contains(string(prepared.Payload), `[{"digest":{"sbom":"app-1"}}]`) ||
		prepared.PostURL != "/evidence/api/v1/subject/libs-local/"+at {
		t.Errorf("prepare by the placeholder's path: %s, %s, %v", prepared.Payload, prepared.PostURL, err)
	}

	const stray = ".entities/sbom/notes.txt"
	w.file("libs-local", stray, "notes")
	const noPlaceholder = "evidence below .entities is about an entity, and the path is no entity's placeholder"
	_, err = w.create(curator(), "libs-local", stray, w.about(`{"sha256":"`+sha("notes")+`"}`))
	exactRefusal(t, "a file that is no placeholder", err, 400, noPlaceholder)
	_, err = w.svc.Prepare(curator(), ofArtifact("libs-local/"+stray))
	exactRefusal(t, "prepare of a file that is no placeholder", err, 400, noPlaceholder)
	if n := len(w.records()); n != 1 {
		t.Errorf("%d records, want the one created", n)
	}
}

// TestUnitEntityPlaceholder: a placeholder that holds anything but the id
// refuses a create with 409, whenever it is found; its evidence is not
// read; a create that lost the race to store the same placeholder is
// carried out all the same; and a store's failure is a fault.
func TestUnitEntityPlaceholder(t *testing.T) {
	const digest = `{"sbom":"app-1"}`
	sbom := service.Entity{Type: "sbom", ID: "app-1"}
	at := register.EntityPath("sbom", "app-1")
	text := "sbom-entity/" + at + " does not hold the entity's id; delete it, and the next create stores it again"

	w, _, _ := entityWorld(t)
	if _, err := w.createFor(curator(), sbom, digest); err != nil {
		t.Fatal(err)
	}
	w.file("sbom-entity", at, "something else")
	for i := range 2 {
		_, err := w.createFor(curator(), sbom, digest)
		exactRefusal(t, fmt.Sprintf("overwritten, create %d", i), err, 409, text)
	}
	_, err := w.create(curator(), "sbom-entity", at, w.about(digest))
	exactRefusal(t, "overwritten, by its path", err, 409, text)
	_, err = w.svc.Prepare(curator(), ofEntity(sbom))
	exactRefusal(t, "overwritten, prepare", err, 409, text)
	if list, err := w.svc.ByEntity(curator(), sbom, service.SubjectQuery{}); err != nil || len(list) != 0 {
		t.Errorf("overwritten, read: %v, %v; want none", list, err)
	}
	// Deleted, the next create stores it again, and the evidence stored
	// before is the entity's once more.
	delete(w.files.subjects, "sbom-entity/"+at)
	if _, err := w.svc.CreateForEntity(curator(), sbom, service.CreateRequest{
		Body: w.envelope([]byte(`{"_type":"https://in-toto.io/Statement/v1","subject":[{"digest":`+digest+
			`}],"predicateType":"https://example.test/approval/v1","predicate":{}}`), "signer", ""),
	}); err != nil {
		t.Errorf("after deleting the placeholder: %v", err)
	}
	if list, err := w.svc.ByEntity(curator(), sbom, service.SubjectQuery{}); err != nil || len(list) != 2 {
		t.Errorf("after storing it again: %v, %v; want both", list, err)
	}

	// A folder at the path.
	w, _, _ = entityWorld(t)
	w.files.invalid["sbom-entity/"+at] = true
	_, err = w.createFor(curator(), sbom, digest)
	exactRefusal(t, "a folder, create", err, 409, text)
	_, err = w.svc.Prepare(curator(), ofEntity(sbom))
	exactRefusal(t, "a folder, prepare", err, 409, text)

	// Another create stored it while this one's transaction ran.
	w, _, _ = entityWorld(t)
	tries := 0
	w.files.fail["entity"] = fmt.Errorf("the path is taken: %w", kernel.ErrConflict)
	w.files.beforeEntity = func() {
		if tries++; tries == 2 {
			delete(w.files.fail, "entity")
		}
	}
	if got, err := w.createFor(curator(), sbom, digest); err != nil || tries != 2 || got.Subject.SHA256 != sha("app-1") {
		t.Errorf("a create that lost the race: %+v, %v after %d tries; want it stored at the second", got.Subject, err, tries)
	}
	if n := len(w.records()); n != 1 {
		t.Errorf("%d records after the race, want 1", n)
	}

	// Overwritten between the placeholder's write and its lock.
	w, _, _ = entityWorld(t)
	w.files.beforeLock = func() { w.file("sbom-entity", at, "something else") }
	_, err = w.createFor(curator(), sbom, digest)
	exactRefusal(t, "overwritten before the lock", err, 409, text)

	// Faults.
	for call, op := range map[string]func(*world) error{
		"entity":  func(w *world) error { _, err := w.createFor(curator(), sbom, digest); return err },
		"subject": func(w *world) error { _, err := w.svc.Prepare(curator(), ofEntity(sbom)); return err },
	} {
		w, _, _ = entityWorld(t)
		w.files.fail[call] = errBoom
		var typed *apierror.Error
		if err := op(w); !errors.Is(err, errBoom) || errors.As(err, &typed) {
			t.Errorf("a failing %s: %v, want the fault, untyped", call, err)
		}
	}
}

// TestUnitEntityReservedTypes: the id of an artifact, a package version or
// a build names the stored file, so its evidence is the file's: created by
// one route it is read, prepared and revoked by the other.
func TestUnitEntityReservedTypes(t *testing.T) {
	for _, tc := range []struct {
		name             string
		entity           service.Entity
		repository, path string
		content          string
		want             evidenceapi.SubjectType
		pkg, version     string
	}{
		{"an artifact", service.Entity{Type: "artifact", ID: subjectPath, Repository: "libs-local"}, "libs-local", subjectPath, "content", evidenceapi.SubjectArtifact, "", ""},
		{"an artifact through a virtual repository", service.Entity{Type: "artifact", ID: "/" + subjectPath, Repository: "virt"}, "libs-local", subjectPath, "content", evidenceapi.SubjectArtifact, "", ""},
		{"a package version", service.Entity{Type: "package-version", ID: "pkg/versions/1.0", Repository: "libs-local"}, "libs-local", leadPath, "the package", evidenceapi.SubjectPackage, "pkg", "1.0"},
		{"a build", service.Entity{Type: "build-version", ID: "my/app/1"}, buildRepo, documentPath, "the build", evidenceapi.SubjectBuild, "", ""},
		{"a build of a project at a time", service.Entity{Type: "build-version", ID: "my/app/1/1700000000", Project: "p1"}, buildRepo, documentPath, "the build", evidenceapi.SubjectBuild, "", ""},
	} {
		w, _, _ := entityWorld(t)
		digest := `{"sha256":"` + sha(tc.content) + `"}`
		prepared, err := w.svc.Prepare(curator(), ofEntity(tc.entity))
		if err != nil || !strings.HasPrefix(prepared.PostURL, "/evidence/api/v1/subject/"+tc.repository+"/") ||
			!strings.Contains(string(prepared.Payload), `[{"digest":`+digest+`}]`) {
			t.Errorf("%s: prepared %s for %s, %v", tc.name, prepared.Payload, prepared.PostURL, err)
		}
		created, err := w.createFor(curator(), tc.entity, digest)
		want := evidenceapi.Subject{
			Type: tc.want, Repository: tc.repository, Path: tc.path, SHA256: sha(tc.content), Name: tc.pkg, Version: tc.version,
		}
		if err != nil || created.Subject != want {
			t.Errorf("%s: created %+v, %v; want %+v", tc.name, created.Subject, err, want)
			continue
		}
		_, err = w.createFor(curator(), tc.entity, `{"`+tc.entity.Type+`":"`+tc.entity.ID+`"}`)
		wantRefusal(t, tc.name+": a statement that names the entity", err, 400, "is not the file's sha256")

		byFile, err := w.svc.BySubject(curator(), tc.repository, tc.path, service.SubjectQuery{})
		if err != nil || len(byFile) != 1 || byFile[0].ID != created.ID {
			t.Errorf("%s: read by the file: %v, %v", tc.name, byFile, err)
		}
		byEntity, err := w.svc.ByEntity(curator(), tc.entity, service.SubjectQuery{})
		if err != nil || !reflect.DeepEqual(byEntity, byFile) {
			t.Errorf("%s: read by the entity: %v, %v; want %v", tc.name, byEntity, err, byFile)
		}
		if err := w.svc.RevokeForEntity(curator(), tc.entity, created.Name); err != nil {
			t.Errorf("%s: revoke: %v", tc.name, err)
		}
		if byFile, err = w.svc.BySubject(curator(), tc.repository, tc.path, service.SubjectQuery{}); err != nil || len(byFile) != 0 {
			t.Errorf("%s: read by the file after the revocation: %v, %v", tc.name, byFile, err)
		}
	}
}

// TestUnitEntityReservedMissing: a package version or a build with no file
// the caller may read is an empty read, a 404 to a create and a prepare,
// and a refused revocation, whether or not there is one; a missing port is
// 501; and a port's failure is a fault.
func TestUnitEntityReservedMissing(t *testing.T) {
	w, l, b := entityWorld(t)
	nobody := as("nobody")
	pkg := service.Entity{Type: "package-version", ID: "pkg/versions/1.0", Repository: "libs-local"}
	run := service.Entity{Type: "build-version", ID: "my/app/1"}
	b.err["/my/app/1/99999999999999999999"] = fmt.Errorf("started: %w", kernel.ErrInvalid)
	for _, tc := range []struct {
		name   string
		ctx    context.Context //nolint:containedctx // a table of callers
		entity service.Entity
	}{
		{"a missing version", curator(), service.Entity{Type: "package-version", ID: "pkg/versions/2.0", Repository: "libs-local"}},
		{"a missing build", curator(), service.Entity{Type: "build-version", ID: "my/app/2"}},
		{"a time no run has", curator(), service.Entity{Type: "build-version", ID: "my/app/1/99999999999999999999"}},
		{"an unreadable version", nobody, pkg},
		{"an unreadable build", nobody, run},
	} {
		if list, err := w.svc.ByEntity(tc.ctx, tc.entity, service.SubjectQuery{}); err != nil || len(list) != 0 {
			t.Errorf("%s: read %v, %v; want none", tc.name, list, err)
		}
		_, err := w.createFor(tc.ctx, tc.entity, `{"sha256":"00"}`)
		exactRefusal(t, tc.name+": create", err, 404, "subject not found")
		_, err = w.svc.Prepare(tc.ctx, ofEntity(tc.entity))
		exactRefusal(t, tc.name+": prepare", err, 404, "subject not found")
		wantRefusal(t, tc.name+": revoke", w.svc.RevokeForEntity(tc.ctx, tc.entity, "a.json"), 403, "Forbidden")
	}
	elsewhere := service.Entity{Type: "package-version", ID: "pkg/versions/1.0", Repository: "nowhere"}
	_, err := w.svc.ByEntity(curator(), elsewhere, service.SubjectQuery{})
	exactRefusal(t, "a package of a missing repository", err, 404, "Repository nowhere not found")
	exactRefusal(t, "a revocation in a missing repository", w.svc.RevokeForEntity(curator(), elsewhere, "a.json"), 404, "Repository nowhere not found")

	operations := map[string]func(service.Entity) error{
		"create": func(e service.Entity) error { _, err := w.createFor(curator(), e, `{"sha256":"00"}`); return err },
		"read": func(e service.Entity) error {
			_, err := w.svc.ByEntity(curator(), e, service.SubjectQuery{})
			return err
		},
		"revoke":  func(e service.Entity) error { return w.svc.RevokeForEntity(curator(), e, "a.json") },
		"prepare": func(e service.Entity) error { _, err := w.svc.Prepare(curator(), ofEntity(e)); return err },
	}
	faulty := func(reason string, e service.Entity) {
		t.Helper()
		for name, op := range operations {
			var typed *apierror.Error
			if err := op(e); !errors.Is(err, errBoom) || errors.As(err, &typed) {
				t.Errorf("%s: %s: %v, want the fault, untyped", reason, name, err)
			}
		}
	}
	w.repos.fail["libs-local"] = errBoom
	faulty("a failing repository", pkg)
	faulty("a failing repository of an entity", service.Entity{Type: "sbom", ID: "a", Repository: "libs-local"})
	delete(w.repos.fail, "libs-local")
	w.repos.fail[buildRepo] = errBoom
	faulty("a failing repository of a build", run)
	delete(w.repos.fail, buildRepo)
	l.err["libs-local/pkg/1.0"], b.err["/my/app/1/"] = errBoom, errBoom
	faulty("failing lead files", pkg)
	faulty("failing builds", run)

	w.svc.Leads, w.svc.Builds = nil, nil
	for name, op := range operations {
		for _, e := range []service.Entity{pkg, run} {
			if err := op(e); !errors.Is(err, apierror.ErrNotImplemented) {
				t.Errorf("%s of a %s without its port: %v, want 501", name, e.Type, err)
			}
		}
	}
}

// TestUnitEntityRights: each operation asks its own action on the path of
// the placeholder, or of the file a reserved type's id names, and the
// create and the revocation ask again in their transaction. Nothing is
// stored for a refusal.
func TestUnitEntityRights(t *testing.T) {
	folder := register.EntitiesFolder + "/sbom/"
	anonymous := accessapi.WithCaller(context.Background(), kernel.Principal{Name: "anonymous", Anonymous: true}, decider())
	sbom := service.Entity{Type: "sbom", ID: "app-1"}
	only := func(a accessapi.Actions) context.Context {
		return as("olga",
			grant{accessapi.ResourceArtifact, "sbom-entity", folder, a}, grant{accessapi.ResourceArtifact, "libs-local", "pkg/", a})
	}
	for _, tc := range []struct {
		name                 string
		ctx                  context.Context //nolint:containedctx // a table of callers
		create, read, revoke int
	}{
		{"read", only(read), 403, 0, 403},
		{"read and annotate", only(create), 0, 0, 403},
		{"read and delete", only(revoke), 403, 0, 0},
		{"nothing", as("nobody"), 403, 403, 403},
		{"anonymous", anonymous, 401, 401, 401},
		{"rights on builds", as("bill", grant{accessapi.ResourceBuild, "sbom-entity", "", create | revoke}), 403, 403, 403},
	} {
		w, _, _ := entityWorld(t)
		check := func(operation string, err error, status int) {
			t.Helper()
			if status != 0 {
				wantRefusal(t, tc.name+": "+operation, err, status, "")
			} else if err != nil {
				t.Errorf("%s: %s: %v", tc.name, operation, err)
			}
		}
		_, err := w.createFor(tc.ctx, sbom, `{"sbom":"app-1"}`)
		check("create", err, tc.create)
		_, stored := w.files.subjects["sbom-entity/"+register.EntityPath("sbom", "app-1")]
		if stored != (tc.create == 0) {
			t.Errorf("%s: the placeholder is stored: %v", tc.name, stored)
		}
		_, err = w.svc.ByEntity(tc.ctx, sbom, service.SubjectQuery{})
		check("read", err, tc.read)
		check("revoke", w.svc.RevokeForEntity(tc.ctx, sbom, "a.json"), tc.revoke)
		_, err = w.svc.Prepare(tc.ctx, ofEntity(sbom))
		if tc.read != 0 {
			exactRefusal(t, tc.name+": prepare", err, 404, "Repository sbom-entity not found")
		} else if err != nil {
			t.Errorf("%s: prepare: %v", tc.name, err)
		}
	}

	// A reader of the package may not write about it.
	w, _, _ := entityWorld(t)
	pkg := service.Entity{Type: "package-version", ID: "pkg/versions/1.0", Repository: "libs-local"}
	_, err := w.createFor(only(read), pkg, `{"sha256":"`+sha("the package")+`"}`)
	wantRefusal(t, "a create about a package with read alone", err, 403, "Forbidden")
	wantRefusal(t, "a revocation about a package with read alone", w.svc.RevokeForEntity(only(read), pkg, "a.json"), 403, "Forbidden")

	// The right went between the first question and the transaction.
	w.current = decider(grant{accessapi.ResourceArtifact, "sbom-entity", "", read})
	_, err = w.createFor(curator(), sbom, `{"sbom":"app-1"}`)
	wantRefusal(t, "a create whose right went", err, 403, "Forbidden")
	wantRefusal(t, "a revocation whose right went", w.svc.RevokeForEntity(curator(), sbom, "a.json"), 403, "Forbidden")
	if _, stored := w.files.subjects["sbom-entity/"+register.EntityPath("sbom", "app-1")]; stored {
		t.Error("a create refused in its transaction stored the placeholder")
	}
}

// index is the package index's answer for each repository/path.
type index struct {
	of  map[string][]artifactsapi.IndexVersion
	err error
}

func (i index) VersionsOfFile(_ context.Context, repository, p string) ([]artifactsapi.IndexVersion, error) {
	return i.of[repository+"/"+p], i.err
}

// TestUnitCreatePackageType: evidence about a package version's lead file
// is recorded as the package's, by whichever route it was posted. A file
// that leads no version, or more than one, is an artifact.
func TestUnitCreatePackageType(t *testing.T) {
	version := func(name, v string) artifactsapi.IndexVersion {
		return artifactsapi.IndexVersion{Package: artifactsapi.IndexPackage{Name: name}, Version: v}
	}
	pkg := service.Entity{Type: "package-version", ID: "pkg/versions/1.0", Repository: "libs-local"}
	for _, tc := range []struct {
		name          string
		index         []artifactsapi.IndexVersion
		indexErr      error
		entity        bool
		change        func(*leads)
		pkg, version  string
		fault, noPort bool
	}{
		{name: "the lead, by its path", index: []artifactsapi.IndexVersion{version("pkg", "1.0")}, pkg: "pkg", version: "1.0"},
		{name: "the lead, by the version", index: []artifactsapi.IndexVersion{version("pkg", "1.0")}, entity: true, pkg: "pkg", version: "1.0"},
		{name: "a lead the index does not hold, by its path", index: nil},
		{name: "a lead the index does not hold, by the version", index: nil, entity: true, pkg: "pkg", version: "1.0"},
		{name: "a path the index does not know, by the version", indexErr: kernel.ErrNotFound, entity: true, pkg: "pkg", version: "1.0"},
		{
			name: "a file of a version another file leads", index: []artifactsapi.IndexVersion{version("pkg", "1.0")},
			change: func(l *leads) {
				l.found["libs-local/pkg/1.0"] = artifactsapi.LeadFile{Repository: "libs-local", Path: subjectPath}
			},
		},
		{name: "a file of a version without a lead", index: []artifactsapi.IndexVersion{version("none", "1.0")}},
		{
			name: "a file of a type without leads", index: []artifactsapi.IndexVersion{version("typeless", "1.0")},
			change: func(l *leads) { l.err["libs-local/typeless/1.0"] = artifactsapi.ErrNoLeadFile },
		},
		{
			name: "the lead of two versions", index: []artifactsapi.IndexVersion{version("pkg", "1.0"), version("alias", "1.0")},
			change: func(l *leads) { l.found["libs-local/alias/1.0"] = l.found["libs-local/pkg/1.0"] },
		},
		{name: "a failing index", indexErr: errBoom, fault: true},
		{
			name: "failing lead files", index: []artifactsapi.IndexVersion{version("pkg", "1.0")},
			change: func(l *leads) { l.err["libs-local/pkg/1.0"] = errBoom }, fault: true,
		},
		{name: "no index, by its path", noPort: true},
		{name: "no index, by the version", noPort: true, entity: true, pkg: "pkg", version: "1.0"},
	} {
		w, l, _ := entityWorld(t)
		if !tc.noPort {
			w.svc.Packages = index{of: map[string][]artifactsapi.IndexVersion{"libs-local/" + leadPath: tc.index}, err: tc.indexErr}
		}
		if tc.change != nil {
			tc.change(l)
		}
		digest := `{"sha256":"` + sha("the package") + `"}`
		var (
			got evidenceapi.Evidence
			err error
		)
		if tc.entity {
			got, err = w.createFor(curator(), pkg, digest)
		} else {
			got, err = w.create(curator(), "libs-local", leadPath, w.about(digest))
		}
		if tc.fault {
			var typed *apierror.Error
			if !errors.Is(err, errBoom) || errors.As(err, &typed) || len(w.records()) != 0 {
				t.Errorf("%s: %v, want the fault, untyped, and nothing stored", tc.name, err)
			}
			continue
		}
		want := evidenceapi.SubjectArtifact
		if tc.pkg != "" {
			want = evidenceapi.SubjectPackage
		}
		if err != nil || got.Subject.Type != want || got.Subject.Name != tc.pkg || got.Subject.Version != tc.version {
			t.Errorf("%s: %+v, %v; want %s %q %q", tc.name, got.Subject, err, want, tc.pkg, tc.version)
		}
	}
}
