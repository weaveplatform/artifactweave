package api

import (
	"context"

	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// BundleItem is one file a release bundle query selects, as the releases
// module freezes it into the bundle's artifact list.
type BundleItem struct {
	// Repository is the key AQL reports the file under: a remote's cached
	// file is under "<remote>-cache".
	Repository string
	// Path is the file's path inside Repository, without a leading slash.
	Path string
	// Checksums are the file's actual checksums.
	Checksums kernel.Checksums
	// Size is the file's length in bytes.
	Size int64
	// Properties are every property the file carries.
	Properties map[string][]string
}

// BundleQueries resolves release bundle queries through the AQL engine
// (decisions 0012 and 0023), as POST /artifactory/api/search/aql finds
// items, so a bundle can hold only what its author may read.
type BundleQueries interface {
	// Resolve runs aql, an items.find query, as the principal in ctx with
	// its decider (accessapi.DeciderFrom), and returns the files it selects
	// that the caller may read and their repository's patterns accept,
	// ordered by repository and then path; folders are left out. It writes
	// nothing and opens no transaction, so it may run inside a read the
	// caller holds.
	//
	// An anonymous or missing principal is kernel.ErrForbidden. Another
	// domain, items.delete, properties.update, a transitive query, an
	// include of another domain's fields, malformed AQL, a restricted
	// field a non-administrator may not use, and a query selecting more
	// than the configured AQL cap are errors wrapping kernel.ErrInvalid
	// whose text is the message for the client. A query the AQL timeout
	// cancels is an error wrapping context.DeadlineExceeded.
	Resolve(ctx context.Context, aql string) ([]BundleItem, error)
}
