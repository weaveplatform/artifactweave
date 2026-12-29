package api

import (
	"context"
	"errors"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
)

// ErrNoLeadFile reports a repository of a package type that has no lead
// file, which 7.x answers 501 for whatever the package.
var ErrNoLeadFile = errors.New("artifacts: package type has no lead file")

// LeadFile is the one file that stands for a package version.
type LeadFile struct {
	// Repository is the repository that holds the file: the member, for a
	// virtual repository, and a remote's own key for its cache.
	Repository string
	// PackageType is Repository's, which in a virtual repository of the
	// Maven group or the OCI pair need not be the virtual's.
	PackageType repo.PackageType
	// Path is repository-relative, without a leading slash.
	Path string
}

// LeadFiles resolves a package version to its lead file, for the
// packagesSearch route and for evidence about a package.
type LeadFiles interface {
	// LeadFile names the file that stands for a package version. It looks
	// only at files the caller in ctx may read (accessapi.DeciderFrom).
	// kernel.ErrNotFound when there is none, ErrNoLeadFile for a type
	// that has no lead file.
	//
	// name and version are the package index's own, so a Maven name is
	// group:artifact and a Swift one scope.name. A PyPI name may also be in
	// any spelling of the same project, and a NuGet one in any case. A remote repository
	// answers from its cache, under its key and its -cache key alike, and
	// its upstream is never asked. A virtual one answers with the first
	// member, in download order, that has a lead the caller may read. A
	// file the caller may not read and one that does not exist are the same
	// error, whose text must still not reach a client. A ctx without a
	// decider is an error of its own, never a miss.
	LeadFile(ctx context.Context, repository, name, version string) (LeadFile, error)
}
