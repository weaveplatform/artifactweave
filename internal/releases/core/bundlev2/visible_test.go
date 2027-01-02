package bundlev2

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	releasesapi "github.com/weaveplatform/artifactweave/internal/releases/api"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/port"
)

func (f faultyFiles) ListByPath(ctx context.Context, k model.VersionKey, w port.Window) ([]model.VersionFile, int, error) {
	if err := f.s.hit("ListByPath"); err != nil {
		return nil, 0, err
	}
	return f.VersionFileStore.ListByPath(ctx, k, w) //nolint:wrapcheck // the store's own error
}

// TestUnitBundleV2Visible: a completed version and a draft are shown; one in
// any other status, and one that is not recorded, are not found, and the
// answer says so when the storing repository does not exist either. A caller
// without Read is refused alike for each of them, and nothing is looked up.
func TestUnitBundleV2Visible(t *testing.T) {
	w := readWorld(t)
	ctx := caller(t)
	for version, status := range map[string]model.VersionStatus{"5.0": model.VersionStarted, "6.0": model.VersionDeleting} {
		must(t, w.store.Store.Versions().Create(t.Context(), model.Version{
			Key: bundleKey(version), Status: status, Created: createdAt, Updated: createdAt,
		}))
	}
	for _, version := range []string{"1.0", "4.0"} {
		if v, err := w.svc.Visible(ctx, bundleKey(version)); err != nil || v.Key != bundleKey(version) || v.CreatedBy != "alice" {
			t.Errorf("app %s: %+v, %v", version, v, err)
		}
	}
	for _, version := range []string{"3.0", "5.0", "6.0", "9.0"} {
		if _, err := w.svc.Visible(ctx, bundleKey(version)); !errors.Is(err, kernel.ErrNotFound) || errors.Is(err, releasesapi.ErrNoRepository) {
			t.Errorf("app %s: %v, want not found", version, err)
		}
	}

	// A service that reads no repositories cannot tell one is missing.
	absent := model.VersionKey{Repository: "gone-release-bundles-v2", Name: "app", Version: "1.0"}
	if _, err := w.svc.Visible(ctx, absent); !errors.Is(err, kernel.ErrNotFound) || errors.Is(err, releasesapi.ErrNoRepository) {
		t.Errorf("without repositories: %v, want not found", err)
	}
	alpha := model.VersionKey{Repository: "alpha-release-bundles-v2", Name: "app", Version: "1.0"}
	w.svc.Repositories = fakeRepositories{configs: map[string]repo.Config{alpha.Repository: {Key: alpha.Repository}}}
	if _, err := w.svc.Visible(ctx, alpha); !errors.Is(err, kernel.ErrNotFound) || errors.Is(err, releasesapi.ErrNoRepository) {
		t.Errorf("a repository without the version: %v, want not found", err)
	}
	if _, err := w.svc.Visible(ctx, absent); !errors.Is(err, releasesapi.ErrNoRepository) || !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("a repository that does not exist: %v", err)
	}
	// The default repository is made by the first create.
	if _, err := w.svc.Visible(ctx, bundleKey("9.0")); errors.Is(err, releasesapi.ErrNoRepository) {
		t.Errorf("the default repository before its first version: %v", err)
	}

	w.store.calls = nil
	nobody := only(t, func(string) bool { return false })
	for _, k := range []model.VersionKey{bundleKey("1.0"), bundleKey("3.0"), bundleKey("9.0"), absent} {
		_, one := w.svc.Visible(nobody, k)
		_, _, files := w.svc.FilesByPath(nobody, k, port.Window{Limit: 1})
		_, builds := w.svc.BuiltFrom(nobody, k)
		for what, err := range map[string]error{"the version": one, "its files": files, "its builds": builds} {
			if !errors.Is(err, kernel.ErrForbidden) || err.Error() != kernel.ErrForbidden.Error() {
				t.Errorf("%s of %s without Read: %v", what, k, err)
			}
		}
	}
	if len(w.store.calls) != 0 {
		t.Errorf("a refused caller reached the store: %v", w.store.calls)
	}

	w.svc.Repositories = fakeRepositories{err: errFault}
	_, err := w.svc.Visible(ctx, absent)
	wantFault(t, "a repository that cannot be read", err)
	if !errors.Is(err, errFault) || errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("a repository that cannot be read: %v", err)
	}
	w.store.fail["Get"] = everyCall
	if _, err := w.svc.Visible(ctx, bundleKey("1.0")); !errors.Is(err, errFault) || errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("a store that fails: %v", err)
	}
}

// TestUnitBundleV2FilesByPath: the files list by path, and a store that
// fails is a fault.
func TestUnitBundleV2FilesByPath(t *testing.T) {
	w := readWorld(t)
	k := bundleKey("1.0")
	must(t, w.store.Store.VersionFiles().Add(t.Context(), k, []model.VersionFile{
		{PackageType: "generic", Path: "a.txt", SourceRepository: "libs-local", SHA256: "a", Position: 1},
	}))
	files, total, err := w.svc.FilesByPath(caller(t), k, port.Window{Limit: 5})
	if err != nil || total != 2 || len(files) != 2 || files[0].Path != "a.txt" || files[1].Path != "x/f.txt" {
		t.Errorf("files %+v of %d, %v", files, total, err)
	}
	w.store.fail["ListByPath"] = everyCall
	if _, _, err := w.svc.FilesByPath(caller(t), k, port.Window{Limit: 5}); !errors.Is(err, errFault) {
		t.Errorf("a store that fails: %v", err)
	}
}

// TestUnitBundleV2BuiltFrom: the runs of every BUILDS source of the
// version's own statement, in its order, from the signed statement and from
// a draft's document; a source of another type gives none. A version whose
// statement is gone is a fault, not a version without builds.
func TestUnitBundleV2BuiltFrom(t *testing.T) {
	w := readWorld(t)
	ctx := caller(t)
	run := func(name, number, repository string) SourceBuild {
		return SourceBuild{Name: name, Number: number, Repository: repository, SHA256: "s", Started: time.UnixMilli(1_798_658_673_091).UTC()}
	}
	one, two, three := run("app", "7", "artifactory-build-info"), run("lib", "1/2", "alpha-build-info"), run("app", "6", "artifactory-build-info")
	sources := []Source{
		{ID: 1, Type: SourceBuilds, Builds: []SourceBuild{one, two}},
		{ID: 2, Type: SourceReleaseBundles, ReleaseBundles: []SourceBundle{{Name: "base", Version: "1", RepositoryKey: model.DefaultRepository}}},
		{ID: 3, Type: SourceBuilds, Builds: []SourceBuild{three}},
	}
	signed := func(k model.VersionKey, sources []Source) {
		payload, err := encode(NewStatement(w.version(t, k), nil, sources, Filters{}))
		must(t, err)
		content, err := json.Marshal(map[string]any{"payload": base64.StdEncoding.EncodeToString(payload), "payloadType": PayloadType})
		must(t, err)
		must(t, w.items.Put(t.Context(), artifactsapi.BundlePut{Repository: k.Repository, Path: k.ManifestPath(), Content: content}))
	}
	signed(bundleKey("1.0"), sources)
	signed(bundleKey("2.0"), []Source{{ID: 1, Type: SourceArtifacts, Artifacts: []string{"libs-local/y/g.txt"}}})
	draft := bundleKey("4.0")
	content, err := draftContent(w.version(t, draft), nil, sources[:1], Filters{})
	must(t, err)
	must(t, w.items.Put(t.Context(), artifactsapi.BundlePut{Repository: draft.Repository, Path: draft.DraftPath(), Content: content}))

	same := func(a, b SourceBuild) bool {
		return a.Name == b.Name && a.Number == b.Number && a.Repository == b.Repository && a.Started.Equal(b.Started)
	}
	for version, want := range map[string][]SourceBuild{"1.0": {one, two, three}, "2.0": nil, "4.0": {one, two}} {
		if got, err := w.svc.BuiltFrom(ctx, bundleKey(version)); err != nil || !slices.EqualFunc(got, want, same) {
			t.Errorf("app %s: %+v, %v; want %+v", version, got, err, want)
		}
	}
	if _, err := w.svc.BuiltFrom(ctx, bundleKey("3.0")); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("a failed version: %v, want not found", err)
	}
	web := model.VersionKey{Repository: model.DefaultRepository, Name: "web", Version: "1.0"}
	if _, err := w.svc.BuiltFrom(ctx, web); !errors.Is(err, errNoStatement) || errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("a version whose statement is gone: %v", err)
	}
}
