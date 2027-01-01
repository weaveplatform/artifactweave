package artifacts

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/build"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/registry"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/search"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/session"
)

// errNoBundleCaller is a build source asked without the caller's
// permissions: a fault of the caller's wiring, which must never read as a
// build that does not exist.
var errNoBundleCaller = errors.New("artifacts: a release bundle source needs the caller's permissions in the context")

// bundleSources is BundleSources over the query BundleQueries runs, so a
// release bundle v2 and a v1 query agree on what a caller may read; over
// the build service, which finds a run's files as a promotion does; over
// the lead files and the package index, which name a package version and
// list its files; and over the registry service, which knows what a
// manifest links.
type bundleSources struct {
	query search.BundleQuery
	store Store
	blobs blob.Store
	leads artifactsapi.LeadFiles
	index artifactsapi.PackageIndex
}

func (b bundleSources) File(ctx context.Context, repository, path string) (artifactsapi.BundleSource, error) {
	f, err := b.query.File(ctx, repository, path)
	if err != nil {
		return artifactsapi.BundleSource{}, err //nolint:wrapcheck // the core names the file
	}
	return bundleSource(f), nil
}

func (b bundleSources) Query(ctx context.Context, aql string) ([]artifactsapi.BundleSource, error) {
	files, err := b.query.Sources(ctx, aql)
	if err != nil {
		return nil, err //nolint:wrapcheck // its text is the client's message
	}
	out := make([]artifactsapi.BundleSource, 0, len(files))
	for _, f := range files {
		out = append(out, bundleSource(f))
	}
	return out, nil
}

// bundleAccess answers the build service's permission questions from the
// caller's decider: a run in the build section of a permission, on its
// build-info repository as a local one, as BuildSubject asks it; and a file
// as an artifact of its repository.
type bundleAccess struct{ d accessapi.Decider }

func (a bundleAccess) Build(repoKey, path string, folder bool, want accessapi.Actions) bool {
	t := accessapi.Repo{Key: repoKey, Class: string(repo.Local)}
	if folder {
		return a.d.AllowsFolder(accessapi.ResourceBuild, t, path, want)
	}
	return a.d.Allows(accessapi.ResourceBuild, t, path, want)
}

func (a bundleAccess) Item(c repo.Config, path string, want accessapi.Actions) bool {
	return a.d.Allows(accessapi.ResourceArtifact, port.Target(c), path, want)
}

func (b bundleSources) Build(
	ctx context.Context, project, repository, name, number string, started time.Time, dependencies bool,
) (artifactsapi.BundleBuild, error) {
	d, ok := accessapi.DeciderFrom(ctx)
	if !ok {
		return artifactsapi.BundleBuild{}, errNoBundleCaller
	}
	if repository != "" {
		// The repository names the project, whatever project the request
		// is in (ruling R47).
		if project, ok = artifactsapi.ProjectOfBuildRepository(repository); !ok {
			return artifactsapi.BundleBuild{}, fmt.Errorf(
				"artifacts: %s is no build-info repository: %w", repository, kernel.ErrNotFound)
		}
	}
	svc := build.Service{Store: b.store}
	run, err := svc.BundleRun(ctx, project, name, number, started, dependencies, bundleAccess{d})
	if err != nil {
		return artifactsapi.BundleBuild{}, err //nolint:wrapcheck // the build service names the run
	}
	out := artifactsapi.BundleBuild{
		Repository: run.Document.RepoKey, Path: run.Document.FullPath(), SHA256: run.Document.Actual.SHA256,
		Started: run.Run.Started, Missing: run.Missing,
	}
	out.Files, err = b.stored(ctx, run.Files)
	return out, err
}

// stored turns files a core service found, and judged readable, into
// sources. One whose repository went meanwhile is a fault: the caller was
// told the file is there.
func (b bundleSources) stored(ctx context.Context, items []model.Item) ([]artifactsapi.BundleSource, error) {
	out := make([]artifactsapi.BundleSource, 0, len(items))
	for _, it := range items {
		f, err := b.query.Stored(ctx, it)
		if err != nil {
			return nil, err //nolint:wrapcheck // the core names the file
		}
		out = append(out, bundleSource(f))
	}
	return out, nil
}

func (b bundleSources) Package(
	ctx context.Context, repository, packageType, name, version string,
) (artifactsapi.BundlePackage, error) {
	none := artifactsapi.BundlePackage{}
	lead, err := b.leads.LeadFile(ctx, repository, name, version)
	if errors.Is(err, artifactsapi.ErrNoLeadFile) {
		return none, fmt.Errorf("%w: %w", kernel.ErrInvalid, err)
	}
	if err != nil {
		return none, err //nolint:wrapcheck // the resolver names the package
	}
	// Asked only now, of a repository the caller reads a file in, so a
	// wrong type tells nothing about a repository the caller may not see.
	if !strings.EqualFold(packageType, string(lead.PackageType)) {
		return none, &artifactsapi.PackageTypeError{Type: lead.PackageType}
	}
	c, err := b.store.Repos().Get(ctx, lead.Repository)
	if err != nil {
		return none, fmt.Errorf("artifacts: repository %s of a package source: %w", lead.Repository, err)
	}
	out := artifactsapi.BundlePackage{Name: name, Version: version}
	if !search.CanBeSource(c) {
		// The lead alone, with its repository's class: the releases
		// module refuses it by name, as it refuses any such file.
		it, err := b.store.Items().Get(ctx, c.Key, c.Class == repo.Remote, lead.Path)
		if err != nil {
			return none, fmt.Errorf("artifacts: lead file %s:%s: %w", c.Key, lead.Path, err)
		}
		out.Files, err = b.stored(ctx, []model.Item{it})
		return out, err
	}
	versions, err := b.index.VersionsOfFile(ctx, lead.Repository, lead.Path)
	if err != nil {
		return none, fmt.Errorf("artifacts: versions of %s:%s: %w", lead.Repository, lead.Path, err)
	}
	paths := []string{lead.Path}
	if len(versions) > 0 {
		chosen := versions[0]
		for _, v := range versions {
			if v.Version == version {
				chosen = v
				break
			}
		}
		out.Name, out.Version = chosen.Package.Name, chosen.Version
		if paths, err = b.linked(ctx, chosen); err != nil {
			return none, err
		}
	}
	for _, p := range paths {
		// As File reads it: with the caller's Read, so one linked file the
		// caller may not read hides the whole package.
		f, err := b.query.File(ctx, lead.Repository, p)
		if err != nil {
			return none, err //nolint:wrapcheck // the core names the file
		}
		out.Files = append(out.Files, bundleSource(f))
	}
	return out, nil
}

// linked walks the package index's files of v to the last page. v comes
// from VersionsOfFile, which leaves the revision markers unset, so it is
// refreshed first.
func (b bundleSources) linked(ctx context.Context, v artifactsapi.IndexVersion) ([]string, error) {
	v, err := b.index.Version(ctx, v, 0)
	if err != nil {
		return nil, fmt.Errorf("artifacts: version %s of %s: %w", v.Version, v.Package.Name, err)
	}
	var paths []string
	page := kernel.Page{Limit: kernel.MaxLimit}
	for {
		files, next, err := b.index.Files(ctx, v, nil, page)
		if err != nil {
			return nil, fmt.Errorf("artifacts: files of %s %s: %w", v.Package.Name, v.Version, err)
		}
		for _, f := range files {
			paths = append(paths, f.Path)
		}
		if next == "" {
			return paths, nil
		}
		page.After = next
	}
}

// linkedStore is the module's store as the registry service takes one. The
// service is built here only to read what a manifest links, which opens no
// upload session, and the module's store has none to give.
type linkedStore struct{ Store }

func (linkedStore) Uploads() session.UploadStore { return nil }

func (b bundleSources) ManifestFiles(
	ctx context.Context, manifest artifactsapi.BundleSource,
) ([]artifactsapi.BundleSource, error) {
	if !manifest.IsManifest() {
		return nil, nil
	}
	c, err := b.store.Repos().Get(ctx, manifest.Repository)
	if err != nil {
		return nil, fmt.Errorf("artifacts: repository %s of a manifest: %w", manifest.Repository, err)
	}
	m, err := b.store.Items().Get(ctx, c.Key, false, manifest.Path)
	if err != nil {
		return nil, fmt.Errorf("artifacts: manifest %s:%s: %w", c.Key, manifest.Path, err)
	}
	svc := registry.Service{Store: linkedStore{b.store}, Blobs: b.blobs}
	linked, err := svc.LinkedFiles(ctx, c, m)
	var missing *registry.MissingLinkedError
	if errors.As(err, &missing) {
		return nil, &artifactsapi.MissingLinkedFileError{Repository: c.Key, Path: missing.Path}
	}
	if err != nil {
		return nil, err //nolint:wrapcheck // the registry names the file
	}
	out := make([]artifactsapi.BundleSource, 0, len(linked))
	for _, it := range linked {
		// With the caller's Read, as a named file: a layer the caller may
		// not read is a missing one.
		f, err := b.query.File(ctx, c.Key, it.FullPath())
		if errors.Is(err, kernel.ErrNotFound) {
			return nil, &artifactsapi.MissingLinkedFileError{Repository: c.Key, Path: it.FullPath()}
		}
		if err != nil {
			return nil, err //nolint:wrapcheck // the core names the file
		}
		out = append(out, bundleSource(f))
	}
	return out, nil
}

func bundleSource(f search.SourceFile) artifactsapi.BundleSource {
	return artifactsapi.BundleSource{
		BundleItem: artifactsapi.BundleItem{
			Repository: f.Hit.Item.ReportedRepoKey(),
			Path:       f.Hit.Item.FullPath(),
			Checksums:  f.Hit.Item.Actual,
			Size:       f.Hit.Item.Size,
			Properties: f.Hit.Properties,
		},
		PackageType: f.Repo.PackageType,
		Class:       f.Repo.Class,
		Modified:    f.Hit.Item.Modified,
	}
}
