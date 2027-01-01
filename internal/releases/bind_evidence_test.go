package releases

import (
	"context"
	"errors"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	evidenceapi "github.com/weaveplatform/artifactweave/internal/evidence/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/port"
)

// noRecorder is a recorder that is not called.
type noRecorder struct{ evidenceapi.Recorder }

// failingVersions is a Store whose versions cannot be read.
type failingVersions struct {
	Store
	port.VersionStore
	err error
}

func (f failingVersions) Versions() port.VersionStore { return f }

func (f failingVersions) Get(context.Context, model.VersionKey) (model.Version, error) {
	return model.Version{}, f.err
}

// TestUnitEvidenceBinding: the recorder reaches the promotions and the
// delete of a version from the dependencies, and from RegisterRecorder
// when the two modules are built the other way round; without one neither
// has any.
func TestUnitEvidenceBinding(t *testing.T) {
	deps := Deps{Store: inmem.New()}
	m, err := New(t.Context(), deps)
	if err != nil {
		t.Fatal(err)
	}
	if m.evidence().Recorder != nil || m.deleter().Evidence != nil {
		t.Fatal("a module without a recorder has one")
	}
	m.RegisterRecorder(noRecorder{})
	if w := m.evidence(); w.Recorder != (noRecorder{}) || w.Versions == nil || m.deleter().Evidence != (noRecorder{}) ||
		m.promoter().Evidence.Recorder != (noRecorder{}) {
		t.Fatalf("the registered recorder is not used: %+v", w)
	}
	deps.Recorder = noRecorder{}
	deps.BaseURL = func(context.Context) string { return "https://platform.example.com" }
	if m, err = New(t.Context(), deps); err != nil {
		t.Fatal(err)
	}
	if p := m.promoter(); p.Evidence.Recorder != (noRecorder{}) || p.BaseURL(t.Context()) != "https://platform.example.com" {
		t.Fatalf("the promoter is %+v", p)
	}
}

// TestUnitBundleVersions: a version is found by its project, name and
// version and by the path of its signed statement, with its current stage
// and whether it is a draft. By name one that is not recorded is
// kernel.ErrNotFound; by path it is no error, and neither is another path.
func TestUnitBundleVersions(t *testing.T) {
	ctx, st := t.Context(), inmem.New()
	m, err := New(ctx, Deps{Store: st})
	if err != nil {
		t.Fatal(err)
	}
	versions := m.BundleVersions()
	for _, v := range []model.Version{
		{Key: model.VersionKey{Repository: "release-bundles-v2", Name: "app", Version: "1"}, Status: model.VersionCompleted, ManifestSHA256: "aa", CurrentStage: "DEV"},
		{Key: model.VersionKey{Repository: "alpha-release-bundles-v2", Name: "app", Version: "1"}, Status: model.VersionDraft},
	} {
		if err := st.Versions().Create(ctx, v); err != nil {
			t.Fatal(err)
		}
		want := evidenceapi.BundleSubject{
			Repository: v.Key.Repository, Path: "app/1/release-bundle.json.evd", SHA256: v.ManifestSHA256,
			Name: "app", Version: "1", Stage: v.CurrentStage, Draft: v.Status == model.VersionDraft,
		}
		projects := []string{"", "default"}
		if v.Key.Repository != "release-bundles-v2" {
			projects = []string{"alpha"}
		}
		for _, project := range projects {
			if got, err := versions.ByName(ctx, project, "app", "1"); err != nil || got != want {
				t.Errorf("ByName(%q) = %+v, %v; want %+v", project, got, err, want)
			}
		}
		if got, found, err := versions.ByPath(ctx, v.Key.Repository, want.Path); err != nil || !found || got != want {
			t.Errorf("ByPath(%s) = %+v, %v, %v; want %+v", v.Key, got, found, err, want)
		}
	}
	if _, err := versions.ByName(ctx, "", "app", "2"); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("ByName of an unknown version = %v", err)
	}
	for _, path := range []string{"app/2/release-bundle.json.evd", "app/1/artifacts/generic/a.txt"} {
		if got, found, err := versions.ByPath(ctx, "release-bundles-v2", path); err != nil || found {
			t.Errorf("ByPath(%s) = %+v, %v, %v; want none", path, got, found, err)
		}
	}
	errStore := errors.New("the store is down")
	broken := bundleVersions{failingVersions{err: errStore}}
	if _, _, err := broken.ByPath(ctx, "release-bundles-v2", "app/1/release-bundle.json.evd"); !errors.Is(err, errStore) {
		t.Errorf("ByPath over a store that fails = %v", err)
	}
}
