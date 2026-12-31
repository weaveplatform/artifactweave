package api

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/kernel"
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
	// Build reads one run of a build with the files it produced, and those
	// it depends on when dependencies is set. repository is the request's
	// build_repository: "" means the build-info repository of project; any
	// other key names the project whose build-info repository it is, and
	// project is then not used. A key that is no project's build-info
	// repository, a build that project does not have and a run the caller
	// may not read there are all kernel.ErrNotFound. The zero started
	// means the latest run of the number. A ctx without a decider is an
	// error that is not kernel.ErrNotFound.
	Build(ctx context.Context, project, repository, name, number string, started time.Time, dependencies bool) (BundleBuild, error)
	// Package returns the files of one package version: every file the
	// package index links to it in the repository that holds its lead
	// file. kernel.ErrNotFound for no repository, no such version, and
	// anything of it the caller may not read; kernel.ErrInvalid wrapping
	// ErrNoLeadFile for a package type that has no lead file, and wrapping
	// ErrPackageType when packageType is not the repository's.
	Package(ctx context.Context, repository, packageType, name, version string) (BundlePackage, error)
	// ManifestFiles returns the files that belong with a registry manifest
	// (IsManifest): the config and layers linked in its folder and, for a
	// list, each platform manifest with its own. The manifest itself is
	// not returned. A linked file that is missing, or that the caller may
	// not read, is a *MissingLinkedFileError. Any other file has none.
	ManifestFiles(ctx context.Context, manifest BundleSource) ([]BundleSource, error)
}

// ErrPackageType reports a package source whose package type is not its
// repository's.
var ErrPackageType = errors.New("artifacts: package type is not the repository's")

// The properties and file names by which a stored registry manifest is
// known (decision 0031), repeated here for a module that may import only
// this package.
const (
	manifestTypeProperty = "docker.manifest.type"
	manifestFile         = "manifest.json"
	listManifestFile     = "list.manifest.json"
)

// IsManifest reports whether the file is a registry manifest: a
// manifest.json or list.manifest.json of a docker, oci or helmoci
// repository. docker is whether it is a Docker one, by the media type it
// was stored with; any other manifest, one stored without a media type
// included, is an OCI one.
func (s BundleSource) IsManifest() (manifest, docker bool) {
	if s.PackageType != repo.Docker && s.PackageType != repo.OCI && s.PackageType != repo.HelmOCI {
		return false, false
	}
	name := s.Path[strings.LastIndexByte(s.Path, '/')+1:]
	if name != manifestFile && name != listManifestFile {
		return false, false
	}
	for _, t := range s.Properties[manifestTypeProperty] {
		if strings.HasPrefix(t, "application/vnd.docker.") {
			return true, true
		}
	}
	return true, false
}

// BundleBuild is one run of a build as a release bundle v2 source.
type BundleBuild struct {
	// Repository is the build-info repository the run was read from, and
	// Path its document there: "<name>/<number>-<started millis>.json"
	// with the segments encoded.
	Repository, Path string
	// SHA256 is the stored document's.
	SHA256  string
	Started time.Time
	// Files are the run's artifacts, and its dependencies when asked for,
	// each once, in module and entry order.
	Files []BundleSource
	// Missing names the artifact and dependency entries found as no file
	// the caller may read.
	Missing []string
}

// BundlePackage is one package version as a release bundle v2 source: its
// name and version as the package index spells them, and its files.
type BundlePackage struct {
	Name, Version string
	Files         []BundleSource
}

// MissingLinkedFileError is a file a manifest names that its repository
// does not hold, or that the caller may not read: Path is where the file
// would be beside its manifest. It matches kernel.ErrNotFound.
type MissingLinkedFileError struct{ Repository, Path string }

func (e *MissingLinkedFileError) Error() string {
	return "artifacts: linked file " + e.Repository + ":" + e.Path + " not found"
}

// Unwrap makes the error a missing file to a caller that asks no more.
func (*MissingLinkedFileError) Unwrap() error { return kernel.ErrNotFound }

// PackageTypeError is a package source whose package type is not the one
// of the repository that holds the package, which is Type. It matches
// ErrPackageType and kernel.ErrInvalid.
type PackageTypeError struct{ Type repo.PackageType }

func (e *PackageTypeError) Error() string {
	return ErrPackageType.Error() + ", which is " + string(e.Type)
}

// Unwrap gives both what the error is and what kind of error it is.
func (*PackageTypeError) Unwrap() []error { return []error{ErrPackageType, kernel.ErrInvalid} }
