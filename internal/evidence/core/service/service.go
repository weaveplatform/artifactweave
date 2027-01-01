package service

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	evidenceapi "github.com/weaveplatform/artifactweave/internal/evidence/api"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/authority"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/port"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/register"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/resolve"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/verify"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

// Repositories gives a repository its class and package type:
// artifactsapi.Repositories.Get.
type Repositories interface {
	Get(ctx context.Context, key string) (repo.Config, error)
}

// Versions is artifactsapi.PackageIndex's read from a file to its package
// versions.
type Versions interface {
	VersionsOfFile(ctx context.Context, repository, path string) ([]artifactsapi.IndexVersion, error)
}

// Service is the evidence operations over the module's store and the
// artifacts module's evidence files.
type Service struct {
	Store        port.Store
	Files        artifactsapi.EvidenceFiles
	Repositories Repositories
	// Leads and Builds find the file a package version and a build run
	// stand for. Nil answers 501 for that kind of subject.
	Leads  artifactsapi.LeadFiles
	Builds artifactsapi.BuildSubjects
	// Bundles finds the release bundle v2 versions evidence can be about.
	// Nil refuses a release bundle subject with 400.
	Bundles evidenceapi.BundleVersions
	// Packages names the package versions a file belongs to, for the type a
	// create records. Nil records every file as an artifact.
	Packages  Versions
	Authority authority.Authority
	Judge     verify.Judge
	// Reader reads records for the caller; the reads here add only what a
	// request's path means.
	Reader evidenceapi.Reader
	// EdgeRole is distribution.edge_role: an edge node takes no evidence
	// writes, as it takes no other.
	EdgeRole bool
	// Now is the clock; nil is time.Now.
	Now func() time.Time
}

// subjects finds the file a package version or a build run stands for.
func (s *Service) subjects() resolve.Subjects {
	return resolve.Subjects{Files: s.Files, Leads: s.Leads, Builds: s.Builds}
}

// now is the time of a write, cut to the microsecond the store keeps, so
// the record a create returns is the record a read returns.
func (s *Service) now() time.Time {
	now := time.Now
	if s.Now != nil {
		now = s.Now
	}
	return now().UTC().Truncate(time.Microsecond)
}

// errEdge refuses a write on an edge node [I]: 7.x documents no such answer.
var errEdge = apierror.New(http.StatusForbidden, "Evidence cannot be changed on an edge node")

func badRequestf(format string, a ...any) error {
	return apierror.New(http.StatusBadRequest, fmt.Sprintf(format, a...))
}

// repositoryNotFound is 7.x's answer for an unknown repository, captured
// for the read by subject (research 46, "REST reads").
func repositoryNotFound(key string) error {
	return apierror.New(http.StatusNotFound, "Repository "+key+" not found")
}

// fileNotFound is 7.x's answer for a subject that does not exist, captured
// for prepare (research 46, "Prepare").
func fileNotFound(repository, path string) error {
	return apierror.New(http.StatusNotFound, "File not found: "+repository+"/"+path)
}

// target is a subject as the caller's permissions see it: the repository
// that stores it, never a virtual one, and the section it is judged in.
type target struct {
	resource accessapi.ResourceType
	repo     accessapi.Repo
}

// targetOf is the permission target of the file at p of c. A build-info
// repository's files are builds: a user with rights on a build and on no
// artifact reaches its document. An entity's placeholder is no build
// wherever it is kept, and the Reader judges its records as an artifact's.
// A storing repository's files are release bundles.
func targetOf(c repo.Config, p string) target {
	if c.StoresBundlesV2() {
		return bundleTarget(c.Key)
	}
	t := target{resource: accessapi.ResourceArtifact, repo: accessapi.Repo{
		Key: c.Key, Class: string(c.Class), Withheld: c.Withheld,
	}}
	if c.PackageType == repo.BuildInfo && !register.InEntities(p) {
		t.resource = accessapi.ResourceBuild
	}
	return t
}

func (s *Service) allow(ctx context.Context, t target, path string, op authority.Operation) bool {
	return s.Authority.Allow(ctx, t.resource, t.repo, path, op) == nil
}

// subjectType is the type recorded for a subject reached by its path.
func subjectType(t target) evidenceapi.SubjectType {
	switch t.resource {
	case accessapi.ResourceBuild:
		return evidenceapi.SubjectBuild
	case accessapi.ResourceReleaseBundle:
		return evidenceapi.SubjectReleaseBundle
	}
	return evidenceapi.SubjectArtifact
}

// repository is the repository a request names, or the 404 for a key no
// repository has. A remote repository answers to its cache's key too
// ("<key>-cache", repo.ResolveKey), as its files do everywhere else; the
// configuration returned carries its own key, which is the one records,
// paths and permissions use.
func (s *Service) repository(ctx context.Context, key string) (repo.Config, error) {
	// No repository's key holds a NUL, which PostgreSQL would answer as a
	// fault.
	if strings.ContainsRune(key, 0) {
		return repo.Config{}, repositoryNotFound(strings.ReplaceAll(key, "\x00", ""))
	}
	c, err := s.Repositories.Get(ctx, key)
	if stored, cached := repo.ResolveKey(key); cached && errors.Is(err, kernel.ErrNotFound) {
		if c, err = s.Repositories.Get(ctx, stored); err == nil && c.Class != repo.Remote {
			return repo.Config{}, repositoryNotFound(key)
		}
	}
	if errors.Is(err, kernel.ErrNotFound) {
		return repo.Config{}, repositoryNotFound(key)
	}
	if err != nil {
		return repo.Config{}, fmt.Errorf("evidence repository %s: %w", key, err)
	}
	return c, nil
}

// trimPath is a request's subject path without the slashes around it.
func trimPath(p string) string { return strings.Trim(p, "/") }
