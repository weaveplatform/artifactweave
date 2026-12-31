package api

import (
	"context"
	"time"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
)

// BundleSource is one file a release bundle v2 takes from a repository: the
// file as a query reports it, and what the releases module needs to place
// it in a version and to choose between two files of one path.
type BundleSource struct {
	// BundleItem holds Repository, Path, Checksums, Size and Properties.
	BundleItem
	// PackageType and Class are those of the repository that holds the
	// file. Query reports them and refuses nothing; the caller refuses a
	// file by name.
	PackageType repo.PackageType
	Class       repo.Class
	// Modified is when the file was last deployed.
	Modified time.Time
}

// BundleSources reads the files a release bundle v2 is created from, as the
// principal in ctx with its decider, so a version holds only what its
// author may read (decision 0046). It writes nothing and opens no
// transaction.
type BundleSources interface {
	// File reads one file. kernel.ErrNotFound for no repository, no file, a
	// folder, and a file the caller may not read; kernel.ErrInvalid for a
	// repository that is not local or federated, or is a releasebundles
	// one, when the caller may read something in it. An anonymous or
	// missing principal is kernel.ErrForbidden.
	File(ctx context.Context, repository, path string) (BundleSource, error)
	// Query is BundleQueries.Resolve with the same errors, returning
	// BundleSource. It returns every file the query selects, a remote's
	// cached file under <remote>-cache included, and refuses none for its
	// repository: Class and PackageType let the caller refuse by name.
	Query(ctx context.Context, aql string) ([]BundleSource, error)
}
