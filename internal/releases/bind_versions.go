package releases

import (
	"context"

	releasesapi "github.com/weaveplatform/artifactweave/internal/releases/api"
	"github.com/weaveplatform/artifactweave/internal/releases/core/bundlev2"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/port"
)

// versionReader publishes the release bundle v2 service's reads as
// API().Versions.
type versionReader struct{ bundles *bundlev2.Service }

func (r versionReader) Version(ctx context.Context, repository, name, version string) (releasesapi.VersionView, error) {
	v, err := r.bundles.Visible(ctx, model.VersionKey{Repository: repository, Name: name, Version: version})
	if err != nil {
		return releasesapi.VersionView{}, err //nolint:wrapcheck // the service names the version
	}
	return releasesapi.VersionView{
		Repository: v.Key.Repository, Name: v.Key.Name, Version: v.Key.Version, ProjectKey: v.ProjectKey,
		CreatedBy: v.CreatedBy, Created: v.Created,
		ManifestPath: v.Key.ManifestPath(), ManifestSHA256: v.ManifestSHA256,
	}, nil
}

func keyOf(v releasesapi.VersionView) model.VersionKey {
	return model.VersionKey{Repository: v.Repository, Name: v.Name, Version: v.Version}
}

func (r versionReader) Artifacts(
	ctx context.Context, v releasesapi.VersionView, offset, limit int,
) ([]releasesapi.VersionArtifact, int, error) {
	files, total, err := r.bundles.FilesByPath(ctx, keyOf(v), port.Window{Offset: offset, Limit: limit})
	if err != nil {
		return nil, 0, err //nolint:wrapcheck // the service names the version
	}
	out := make([]releasesapi.VersionArtifact, 0, len(files))
	for _, f := range files {
		a := releasesapi.VersionArtifact{
			Path: f.Path, SourceRepository: f.SourceRepository, SHA256: f.SHA256,
			PackageType: f.PackageType, PackageName: f.PackageName, PackageVersion: f.PackageVersion, Size: f.Size,
		}
		for _, p := range f.Properties {
			a.Properties = append(a.Properties, releasesapi.VersionProperty{Key: p.Key, Values: p.Values})
		}
		out = append(out, a)
	}
	return out, total, nil
}

func (r versionReader) Builds(ctx context.Context, v releasesapi.VersionView) ([]releasesapi.VersionBuild, error) {
	builds, err := r.bundles.BuiltFrom(ctx, keyOf(v))
	if err != nil {
		return nil, err //nolint:wrapcheck // the service names the version
	}
	out := make([]releasesapi.VersionBuild, 0, len(builds))
	for _, b := range builds {
		out = append(out, releasesapi.VersionBuild{
			Name: b.Name, Number: b.Number, Repository: b.Repository, Started: b.Started,
		})
	}
	return out, nil
}
