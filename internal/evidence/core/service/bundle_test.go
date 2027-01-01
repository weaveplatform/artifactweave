package service_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	evidenceapi "github.com/weaveplatform/artifactweave/internal/evidence/api"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/service"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

const (
	bundleRepo      = "release-bundles-v2"
	statementPath   = "app/1.0.0/release-bundle.json.evd"
	bundleIDText    = "release-bundle-version entity id must be {name}/{version}"
	bundleScopeText = `use project= (or omit for default); repo and application are not allowed for entity type "release-bundle-version"`
	bundleNamesText = "release_bundle_name and release_bundle_version are required for release_bundle subject type"
	bundleFileText  = "Evidence can be attached only to the release-bundle.json.evd of a Release Bundle version"
	draftText       = "Evidence cannot be added to a draft Release Bundle"
)

// bundles finds the versions it holds, by "<repository>/<path>" of their
// statement.
type bundles struct {
	held map[string]evidenceapi.BundleSubject
	err  error
}

func (b *bundles) ByName(_ context.Context, project, name, version string) (evidenceapi.BundleSubject, error) {
	key := artifactsapi.StoringRepositoryKey(project) + "/" + artifactsapi.ManifestPath(name, version)
	if b.err != nil {
		return evidenceapi.BundleSubject{}, b.err
	}
	v, ok := b.held[key]
	if !ok {
		return evidenceapi.BundleSubject{}, fmt.Errorf("%s: %w", key, kernel.ErrNotFound)
	}
	return v, nil
}

func (b *bundles) ByPath(_ context.Context, repository, path string) (evidenceapi.BundleSubject, bool, error) {
	v, ok := b.held[repository+"/"+path]
	return v, ok, b.err
}

// bundleWorld is newWorld with the storing repository and, in it, the
// version app/1.0.0 at the stage DEV, the draft app/2.0.0 and app/3.0.0,
// which is recorded and whose statement is not stored.
func bundleWorld(t *testing.T) (*world, *bundles) {
	t.Helper()
	w := newWorld(t)
	w.repos.configs[bundleRepo] = repo.Config{Key: bundleRepo, Class: repo.Local, PackageType: repo.ReleaseBundles}
	w.file(bundleRepo, statementPath, "the statement")
	w.file(bundleRepo, "app/1.0.0/a.txt", "a")
	b := &bundles{held: map[string]evidenceapi.BundleSubject{}}
	for _, v := range []evidenceapi.BundleSubject{
		{Version: "1.0.0", SHA256: sha("the statement"), Stage: "DEV"}, {Version: "2.0.0", Draft: true}, {Version: "3.0.0"},
	} {
		v.Repository, v.Name, v.Path = bundleRepo, "app", artifactsapi.ManifestPath("app", v.Version)
		b.held[bundleRepo+"/"+v.Path] = v
	}
	w.svc.Bundles = b
	return w, b
}

// keeper holds every right on the bundles and none on artifacts.
func keeper() context.Context {
	return as("kim", grant{accessapi.ResourceReleaseBundle, bundleRepo, "", create | revoke})
}

func ofBundle(name, version string) service.PrepareRequest {
	r := ofArtifact("")
	r.SubjectType, r.ReleaseBundleName, r.ReleaseBundleVersion = "release_bundle", name, version
	return r
}

// TestUnitBundleEvidence: a version's statement takes evidence by its path,
// by its entity and through a virtual repository, as a record of the type
// release_bundle judged in the release bundle section; a prepare names it
// and carries its stage.
func TestUnitBundleEvidence(t *testing.T) {
	w, _ := bundleWorld(t)
	e := service.Entity{Type: "release-bundle-version", ID: "app/1.0.0"}
	want := evidenceapi.Subject{Type: evidenceapi.SubjectReleaseBundle, Repository: bundleRepo, Path: statementPath, SHA256: sha("the statement")}
	body := func(extra string) []byte { return w.envelope(statement(want.SHA256, extra), "signer", "") }
	w.files.located["virt/"+statementPath] = w.files.subjects[bundleRepo+"/"+statementPath]

	got, err := w.create(keeper(), bundleRepo, statementPath, body(""))
	if err != nil || got.Subject != want || got.Generated || !got.Verdict.Verified() {
		t.Fatalf("created by path: %+v, %v", got, err)
	}
	if got, err := w.create(keeper(), "virt", statementPath, body(`,"stage":"a"`)); err != nil || got.Subject != want {
		t.Fatalf("created through a virtual repository: %+v, %v", got, err)
	}
	second, err := w.svc.CreateForEntity(keeper(), e, service.CreateRequest{Body: body(`,"stage":"b"`)})
	if err != nil || second.Subject != want {
		t.Fatalf("created by entity: %+v, %v", second, err)
	}
	for name, read := range map[string]func() ([]evidenceapi.Evidence, error){
		"by path": func() ([]evidenceapi.Evidence, error) {
			return w.svc.BySubject(keeper(), bundleRepo, statementPath, service.SubjectQuery{})
		},
		"by entity": func() ([]evidenceapi.Evidence, error) { return w.svc.ByEntity(keeper(), e, service.SubjectQuery{}) },
	} {
		if list, err := read(); err != nil || len(list) != 3 {
			t.Errorf("read %s: %d records, %v; want 3", name, len(list), err)
		}
	}
	if err := w.svc.RevokeForEntity(keeper(), e, second.Name); err != nil {
		t.Fatal(err)
	}
	if list, err := w.svc.ByEntity(keeper(), e, service.SubjectQuery{}); err != nil || len(list) != 2 {
		t.Errorf("after the revocation: %d records, %v; want 2", len(list), err)
	}

	for name, req := range map[string]service.PrepareRequest{
		"release_bundle": ofBundle("app", "1.0.0"), "entity": ofEntity(e), "artifact": ofArtifact(bundleRepo + "/" + statementPath),
	} {
		prepared, err := w.svc.Prepare(keeper(), req)
		if err != nil || !strings.Contains(string(prepared.Payload), `"stage":"DEV"`) ||
			!strings.Contains(string(prepared.Payload), `{"sha256":"`+want.SHA256+`"}`) {
			t.Errorf("prepare as %s: %s, %v", name, prepared.Payload, err)
		}
	}
}

// TestUnitBundleEvidenceRefusals: what takes no evidence, and what a
// caller without rights on the bundle is told, which is the same for a
// version that is there and one that is not. A failure to find a version
// is the server's, and a service that was given no release bundles refuses
// them. Nothing is stored.
func TestUnitBundleEvidenceRefusals(t *testing.T) {
	w, b := bundleWorld(t)
	body := w.envelope(statement(sha("the statement"), ""), "signer", "")
	entity := func(id string) service.Entity { return service.Entity{Type: "release-bundle-version", ID: id} }
	byEntity := func(ctx context.Context, id string) error {
		_, err := w.svc.CreateForEntity(ctx, entity(id), service.CreateRequest{Body: body})
		return err
	}
	byPath := func(ctx context.Context, repository, p string) error {
		_, err := w.create(ctx, repository, p, body)
		return err
	}
	prepare := func(ctx context.Context, r service.PrepareRequest) error {
		_, err := w.svc.Prepare(ctx, r)
		return err
	}
	missing := func(version string) string {
		return "File not found: " + bundleRepo + "/" + artifactsapi.ManifestPath("app", version)
	}
	w.files.located["virt/app/1.0.0/a.txt"] = w.files.subjects[bundleRepo+"/app/1.0.0/a.txt"]
	admin := as("root", grant{accessapi.ResourceReleaseBundle, bundleRepo, "", create | revoke},
		grant{accessapi.ResourceArtifact, bundleRepo, "", create | revoke})
	for _, tc := range []struct {
		name   string
		err    error
		status int
		text   string
	}{
		{"a draft by path", byPath(keeper(), bundleRepo, artifactsapi.ManifestPath("app", "2.0.0")), 400, draftText},
		{"a draft by entity", byEntity(keeper(), "app/2.0.0"), 400, draftText},
		{"an unknown version by path", byPath(keeper(), bundleRepo, artifactsapi.ManifestPath("app", "9")), 404, missing("9")},
		{"an unknown version by entity", byEntity(keeper(), "app/9"), 404, "subject not found"},
		{"a version without its statement by entity", byEntity(keeper(), "app/3.0.0"), 404, "subject not found"},
		{"another file", byPath(keeper(), bundleRepo, "app/1.0.0/a.txt"), 400, bundleFileText},
		{"another file through a virtual repository", byPath(keeper(), "virt", "app/1.0.0/a.txt"), 400, bundleFileText},
		{"a NUL in the path", byPath(keeper(), bundleRepo, artifactsapi.ManifestPath("app", "1\x00")), 404, missing("1")},
		{"prepare of a draft", prepare(keeper(), ofBundle("app", "2.0.0")), 404, missing("2.0.0")},
		{"prepare of a draft by its path", prepare(keeper(), ofArtifact(bundleRepo+"/"+artifactsapi.ManifestPath("app", "2.0.0"))), 404, missing("2.0.0")},
		{"prepare of an unknown version", prepare(keeper(), ofBundle("app", "9")), 404, missing("9")},
		{"prepare of a version without its statement", prepare(keeper(), ofBundle("app", "3.0.0")), 404, missing("3.0.0")},
		{"prepare for another file", prepare(admin, ofArtifact(bundleRepo+"/app/1.0.0/a.txt")), 400, bundleFileText},
		{"prepare of a name with a slash", prepare(keeper(), ofBundle("a/b", "1")), 400, bundleIDText},
	} {
		wantRefusal(t, tc.name, tc.err, tc.status, tc.text)
	}
	free := service.Entity{Type: "sbom", ID: "a", Repository: bundleRepo}
	_, err := w.svc.CreateForEntity(admin, free, service.CreateRequest{Body: w.about(`{"sbom":"a"}`)})
	wantRefusal(t, "a free entity in a storing repository", err, 400, bundleFileText)

	for _, version := range []string{"2.0.0", "3.0.0", "9"} {
		if list, err := w.svc.ByEntity(keeper(), entity("app/"+version), service.SubjectQuery{}); err != nil || len(list) != 0 {
			t.Errorf("read of %s: %v, %v; want an empty list", version, list, err)
		}
	}

	files := as("fay", grant{accessapi.ResourceArtifact, bundleRepo, "", create | revoke})
	for _, version := range []string{"1.0.0", "9"} {
		_, read := w.svc.ByEntity(files, entity("app/"+version), service.SubjectQuery{})
		for name, err := range map[string]error{
			"create by path":   byPath(files, bundleRepo, artifactsapi.ManifestPath("app", version)),
			"create by entity": byEntity(files, "app/"+version),
			"read by entity":   read,
			"revoke by entity": w.svc.RevokeForEntity(files, entity("app/"+version), "x.json"),
			"prepare":          prepare(files, ofBundle("app", version)),
		} {
			if !errors.Is(err, kernel.ErrForbidden) {
				t.Errorf("%s of %s with rights on artifacts only: %v, want forbidden", name, version, err)
			}
		}
	}

	b.err = errBoom
	for name, err := range map[string]error{
		"create by path":   byPath(keeper(), bundleRepo, statementPath),
		"create by entity": byEntity(keeper(), "app/1.0.0"),
		"prepare":          prepare(keeper(), ofBundle("app", "1.0.0")),
	} {
		if !errors.Is(err, errBoom) {
			t.Errorf("%s over release bundles that cannot be read: %v", name, err)
		}
	}
	b.err = nil
	w.files.fail["subject"] = errBoom
	if err := byEntity(keeper(), "app/1.0.0"); !errors.Is(err, errBoom) {
		t.Errorf("create by entity over files that cannot be read: %v", err)
	}
	delete(w.files.fail, "subject")

	w.svc.Bundles = nil
	const none = "Release bundle subjects are not supported by this server"
	wantRefusal(t, "by path without release bundles", byPath(keeper(), bundleRepo, statementPath), 400, none)
	wantRefusal(t, "by entity without release bundles", byEntity(keeper(), "app/1.0.0"), 400, none)
	wantRefusal(t, "prepare without release bundles", prepare(keeper(), ofBundle("app", "1.0.0")), 400, none)
	if got := w.records(); len(got) != 0 || len(w.files.puts) != 0 {
		t.Errorf("the refusals stored %v and %v", got, w.files.puts)
	}
}
