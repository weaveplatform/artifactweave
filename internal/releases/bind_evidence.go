package releases

import (
	"context"
	"errors"
	"fmt"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	evidenceapi "github.com/weaveplatform/artifactweave/internal/evidence/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/releases/core/bundlev2"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
)

// RegisterRecorder gives the module the evidence module's recorder when the
// two are built in an order that leaves it out of Deps.Recorder. Call it
// before the module serves a request and before its work runs.
func (m *Module) RegisterRecorder(r evidenceapi.Recorder) { m.deps.Recorder = r }

// evidence writes the evidence the module makes about its versions.
func (m *Module) evidence() bundlev2.EvidenceWriter {
	return bundlev2.EvidenceWriter{Signer: m.signer(), Recorder: m.deps.Recorder, Versions: m.deps.Store.Versions()}
}

// BundleVersions finds the module's release bundle v2 versions for the
// evidence module, which attaches evidence to their signed statements.
func (m *Module) BundleVersions() evidenceapi.BundleVersions { return bundleVersions{m.deps.Store} }

type bundleVersions struct{ store Store }

func (b bundleVersions) ByName(ctx context.Context, project, name, version string) (evidenceapi.BundleSubject, error) {
	k := model.VersionKey{Repository: artifactsapi.StoringRepositoryKey(project), Name: name, Version: version}
	v, err := b.store.Versions().Get(ctx, k)
	if err != nil {
		return evidenceapi.BundleSubject{}, fmt.Errorf("read release bundle %s: %w", k, err)
	}
	return subjectOf(v), nil
}

func (b bundleVersions) ByPath(ctx context.Context, repository, path string) (evidenceapi.BundleSubject, bool, error) {
	name, version, ok := artifactsapi.ManifestOf(repository, path)
	if !ok {
		return evidenceapi.BundleSubject{}, false, nil
	}
	k := model.VersionKey{Repository: repository, Name: name, Version: version}
	v, err := b.store.Versions().Get(ctx, k)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		return evidenceapi.BundleSubject{}, false, nil
	case err != nil:
		return evidenceapi.BundleSubject{}, false, fmt.Errorf("read release bundle %s: %w", k, err)
	}
	return subjectOf(v), true, nil
}

// subjectOf is the version v as the evidence module sees it.
func subjectOf(v model.Version) evidenceapi.BundleSubject {
	return evidenceapi.BundleSubject{
		Repository: v.Key.Repository, Path: v.Key.ManifestPath(), SHA256: v.ManifestSHA256,
		Name: v.Key.Name, Version: v.Key.Version, Stage: v.CurrentStage, Draft: v.Status == model.VersionDraft,
	}
}
