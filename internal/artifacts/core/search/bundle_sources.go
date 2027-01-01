package search

import (
	"context"
	"errors"
	"fmt"
	"strings"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/aql"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// SourceFile is a file a release bundle v2 may take as a source, with the
// repository that holds it.
type SourceFile struct {
	Hit  aql.Hit
	Repo repo.Config
}

// Sources is Files with each file's repository. It refuses no file for its
// repository: the caller, which knows the names its refusals carry, does.
// A file whose repository was deleted while the query ran is left out.
func (b BundleQuery) Sources(ctx context.Context, text string) ([]SourceFile, error) {
	hits, configs, err := b.find(ctx, text)
	if err != nil {
		return nil, err
	}
	out := make([]SourceFile, 0, len(hits))
	for _, h := range hits {
		c, ok := configs[h.Item.RepoKey]
		if !ok {
			// An administrator's rows are not filtered by repository, so
			// the query's own map may lack one.
			c, err = b.Store.Repos().Get(ctx, h.Item.RepoKey)
			if errors.Is(err, kernel.ErrNotFound) {
				continue
			}
			if err != nil {
				return nil, fmt.Errorf("repository %s of a release bundle source: %w", h.Item.RepoKey, err)
			}
			configs[c.Key] = c
		}
		out = append(out, SourceFile{Hit: h, Repo: c})
	}
	return out, nil
}

// CanBeSource reports whether a release bundle v2 may copy files out of c:
// a local or federated repository that is not itself a storing repository
// of release bundles.
func CanBeSource(c repo.Config) bool {
	return (c.Class == repo.Local || c.Class == repo.Federated) && c.PackageType != repo.ReleaseBundles
}

// File reads the file at path of repository as the caller in ctx, with
// every property. kernel.ErrNotFound for no repository, nothing or a folder
// at the path, and a file the caller may not read or the repository's
// patterns do not accept, so that a caller cannot tell a file it may not
// read from one that is not there. kernel.ErrInvalid for a repository that
// cannot be a source (CanBeSource), told only to a caller who may read
// something in it. An anonymous or missing principal is
// kernel.ErrForbidden, as for Files.
func (b BundleQuery) File(ctx context.Context, repository, path string) (SourceFile, error) {
	p, ok := kernel.FromContext(ctx)
	if !ok || p.Anonymous {
		return SourceFile{}, fmt.Errorf("release bundle sources need an authenticated user: %w", kernel.ErrForbidden)
	}
	d, err := AQLFind{Principal: p, Authorizer: b.Authorizer}.decider(ctx)
	if err != nil {
		return SourceFile{}, fmt.Errorf("permissions of %s: %w", p.Name, err)
	}
	full := strings.Trim(path, "/")
	missing := fmt.Errorf("release bundle source %s:%s: %w", repository, full, kernel.ErrNotFound)
	c, err := b.Store.Repos().Get(ctx, repository)
	if errors.Is(err, kernel.ErrNotFound) {
		return SourceFile{}, missing
	}
	if err != nil {
		return SourceFile{}, fmt.Errorf("repository %s of a release bundle source: %w", repository, err)
	}
	target := port.Target(c)
	if !CanBeSource(c) {
		if !d.AllowsFolder(accessapi.ResourceArtifact, target, "", accessapi.ActionRead) {
			return SourceFile{}, missing
		}
		return SourceFile{}, fmt.Errorf("release bundle source %s:%s: a %s %s repository is no source: %w",
			repository, full, c.Class, c.PackageType, kernel.ErrInvalid)
	}
	if full == "" {
		return SourceFile{}, missing
	}
	it, err := b.Store.Items().Get(ctx, c.Key, false, full)
	if errors.Is(err, kernel.ErrNotFound) {
		return SourceFile{}, missing
	}
	if err != nil {
		return SourceFile{}, fmt.Errorf("release bundle source %s:%s: %w", repository, full, err)
	}
	if it.Folder || len(ReadableHits(d, map[string]repo.Config{c.Key: c}, []aql.Hit{{Item: it}}, 0)) == 0 {
		return SourceFile{}, missing
	}
	props, err := b.Store.Items().Properties(ctx, it.ID)
	if err != nil {
		return SourceFile{}, fmt.Errorf("properties of release bundle source %s:%s: %w", repository, full, err)
	}
	return SourceFile{Hit: aql.Hit{Item: it, Properties: props}, Repo: c}, nil
}

// Stored returns it, a file some other read already found and judged
// readable, as a source file: with every property and its repository.
// kernel.ErrNotFound when the repository is gone.
func (b BundleQuery) Stored(ctx context.Context, it model.Item) (SourceFile, error) {
	c, err := b.Store.Repos().Get(ctx, it.RepoKey)
	if err != nil {
		return SourceFile{}, fmt.Errorf("repository %s of a release bundle source: %w", it.RepoKey, err)
	}
	props, err := b.Store.Items().Properties(ctx, it.ID)
	if err != nil {
		return SourceFile{}, fmt.Errorf("properties of release bundle source %s:%s: %w", it.RepoKey, it.FullPath(), err)
	}
	return SourceFile{Hit: aql.Hit{Item: it, Properties: props}, Repo: c}, nil
}
