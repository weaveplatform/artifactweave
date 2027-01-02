package api

import (
	"context"
	"fmt"
	"time"

	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// ErrNoRepository is a VersionReader's answer to a storing repository that
// does not exist. It is a kernel.ErrNotFound: a caller that does not tell
// the two apart reads that the version is not there.
var ErrNoRepository = fmt.Errorf("no such storing repository: %w", kernel.ErrNotFound)

// VersionView is a release bundle v2 version as another module reads it.
type VersionView struct {
	Repository, Name, Version string
	ProjectKey                string // empty for a version of no project
	CreatedBy                 string
	Created                   time.Time
	// ManifestPath is where Repository holds the version's signed
	// statement, the file its evidence is about. ManifestSHA256 is empty
	// for a draft, which has none.
	ManifestPath, ManifestSHA256 string
}

// VersionArtifact is one file of a version.
type VersionArtifact struct {
	// Path is the file's path in SourceRepository, the repository the
	// version took it from, and in the version alike.
	Path, SourceRepository                   string
	SHA256                                   string
	PackageType, PackageName, PackageVersion string
	Size                                     int64
	Properties                               []VersionProperty
}

// VersionProperty is one property of a file with its values.
type VersionProperty struct {
	Key    string
	Values []string
}

// VersionBuild is a build run a version was made from.
type VersionBuild struct {
	Name, Number string
	// Repository is the build-info repository the run was read from, which
	// may be another project's than the version's.
	Repository string
	Started    time.Time
}

// VersionReader reads release bundle v2 versions for the caller in ctx, who
// needs Read on the bundle. Every method answers kernel.ErrForbidden without
// it, whether or not the version exists.
type VersionReader interface {
	// Version returns one version, a draft too. kernel.ErrNotFound for one
	// that is not recorded, and for one that is still being created, whose
	// creation failed or that is being deleted; ErrNoRepository when
	// repository does not exist either.
	Version(ctx context.Context, repository, name, version string) (VersionView, error)
	// Artifacts returns at most limit of v's files after the first offset,
	// by path and then source repository, and how many v has.
	// kernel.ErrInvalid for a negative offset and a limit that is not
	// positive; kernel.ErrNotFound when v is gone.
	Artifacts(ctx context.Context, v VersionView, offset, limit int) ([]VersionArtifact, int, error)
	// Builds returns the runs v's own statement names as its sources, in
	// its order: not those of a bundle v was made from.
	Builds(ctx context.Context, v VersionView) ([]VersionBuild, error)
}
