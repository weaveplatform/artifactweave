package releases

import (
	"context"
	"fmt"
	"strconv"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	releasesapi "github.com/weaveplatform/artifactweave/internal/releases/api"
	"github.com/weaveplatform/artifactweave/internal/releases/core/bundlev1"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
)

// BundlesOf returns the BundleReader over st alone, for the artifacts
// module's AQL release domains: app builds the artifacts module before this
// one, so the reader cannot come from a Module. It reads the versions the
// Artifactory bundle view holds, with the view's status, which reads the
// store jobs through st's work queue. The errors are the store's.
func BundlesOf(st Store) releasesapi.BundleReader {
	return bundleReader{st: st}
}

type bundleReader struct {
	st Store
}

// view is built per read, not in BundlesOf, because app binds the reader
// while it assembles the modules, when no store method may be called yet.
func (r bundleReader) view() bundlev1.View {
	return bundlev1.View{Store: r.st, Work: r.st.WorkQueue()}
}

// The AQL type of a version (Artifactory's BundleType): SOURCE for one this
// instance signed, TARGET for one it received.
const (
	releaseSource = "SOURCE"
	releaseTarget = "TARGET"
)

// Releases reads one window of the view. The cursor is the store listing's
// offset after the window, which the caller passes back unchanged.
func (r bundleReader) Releases(ctx context.Context, after string, limit int) ([]releasesapi.ReleaseRow, string, error) {
	offset := 0
	if after != "" {
		n, err := strconv.Atoi(after)
		if err != nil || n < 0 {
			return nil, "", fmt.Errorf("release cursor %q: %w", after, kernel.ErrInvalid)
		}
		offset = n
	}
	entries, next, more, err := r.view().Window(ctx, offset, min(limit, kernel.MaxLimit))
	if err != nil {
		return nil, "", err //nolint:wrapcheck // a store sentinel or the view's named store job error
	}
	out := make([]releasesapi.ReleaseRow, len(entries))
	for i, e := range entries {
		b := e.Bundle
		kept, err := r.st.Bundles().Kept(ctx, b.Name, b.Version)
		if err != nil {
			return nil, "", err //nolint:wrapcheck // a store sentinel
		}
		out[i] = releasesapi.ReleaseRow{
			Name: b.Name, Version: b.Version, Status: string(e.Status), Created: b.Created,
			Signature: string(b.Signature), Type: releaseSource, StoringRepo: storingRepo(b),
		}
		if kept {
			out[i].Keep = 1
		}
		if b.Origin == model.BundleReceived {
			out[i].Type, out[i].StoringRepo, out[i].SourceServiceID = releaseTarget, "", b.SourceArtifactoryID
		}
	}
	if !more {
		return out, "", nil
	}
	return out, strconv.Itoa(next), nil
}

// ReleaseArtifacts reads a version of the view and maps each artifact to
// where this instance holds it for the version.
func (r bundleReader) ReleaseArtifacts(
	ctx context.Context,
	name, version string,
) ([]releasesapi.ReleaseArtifactRow, error) {
	got, err := r.view().Get(ctx, name, version)
	if err != nil {
		return nil, err //nolint:wrapcheck // a store sentinel
	}
	out := make([]releasesapi.ReleaseArtifactRow, len(got.Artifacts))
	for i, a := range got.Artifacts {
		out[i] = releasesapi.ReleaseArtifactRow{Path: a.TargetPath, SHA256: a.Checksums.SHA256}
		if got.Bundle.Origin == model.BundleSource {
			// The stored copy, which Storer writes under the version's
			// folder and which outlives the artifact's source.
			out[i].Path = storingRepo(got.Bundle) + "/" + bundlev1.StoreKey(name, version) + "/" + a.TargetPath
		}
	}
	return out, nil
}

// storingRepo is the repository a source version is stored in: the one it
// was signed into, or the default one, as RemoveStored reads it.
func storingRepo(b model.ReleaseBundle) string {
	if b.StoringRepository == "" {
		return accessapi.ReleaseBundlesRepository
	}
	return b.StoringRepository
}
