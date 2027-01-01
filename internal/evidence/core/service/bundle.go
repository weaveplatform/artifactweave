package service

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	evidenceapi "github.com/weaveplatform/artifactweave/internal/evidence/api"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/authority"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/register"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

var (
	// errNoBundles refuses a release bundle subject on a server whose
	// release bundles this module was not told of.
	errNoBundles = apierror.New(http.StatusBadRequest, "Release bundle subjects are not supported by this server")
	// errBundleFile refuses any other file of a storing repository: the
	// statement names each of them, so evidence belongs to the version [I].
	errBundleFile = apierror.New(http.StatusBadRequest,
		"Evidence can be attached only to the release-bundle.json.evd of a Release Bundle version")
	// errDraft refuses a version that can still take sources: evidence is
	// about a statement, and a draft has none yet. Status and text are [I].
	errDraft = apierror.New(http.StatusBadRequest, "Evidence cannot be added to a draft Release Bundle")
	// The next three texts are captured (research 46, "Release bundle
	// versions").
	errBundleID    = apierror.New(http.StatusBadRequest, "release-bundle-version entity id must be {name}/{version}")
	errBundleScope = apierror.New(http.StatusBadRequest,
		`use project= (or omit for default); repo and application are not allowed for entity type "release-bundle-version"`)
	errBundleNames = apierror.New(http.StatusBadRequest,
		"release_bundle_name and release_bundle_version are required for release_bundle subject type")
)

// bundleTarget is the permission target of a file of the storing
// repository key. The class is always local, as the releases module judges
// it: a federated storing repository is no other to a permission target.
func bundleTarget(key string) target {
	return target{resource: accessapi.ResourceReleaseBundle, repo: accessapi.Repo{Key: key, Class: string(repo.Local)}}
}

// fileSubjectType is the subject type of evidence about the file at p of
// repository, as far as the path alone says it.
func fileSubjectType(repository, p string) evidenceapi.SubjectType {
	if _, _, ok := artifactsapi.ManifestOf(repository, p); ok {
		return evidenceapi.SubjectReleaseBundle
	}
	return evidenceapi.SubjectArtifact
}

// attachable refuses evidence about the file at p of the storing
// repository key unless it is the statement of a version that is no draft,
// whose current stage it returns. Its caller has asked the permission.
func (s *Service) attachable(ctx context.Context, key, p string) (stage string, err error) {
	if _, _, ok := artifactsapi.ManifestOf(key, p); !ok {
		return "", errBundleFile
	}
	if s.Bundles == nil {
		return "", errNoBundles
	}
	if strings.ContainsRune(p, 0) {
		return "", fileNotFound(key, strings.ReplaceAll(p, "\x00", ""))
	}
	b, found, err := s.Bundles.ByPath(ctx, key, p)
	switch {
	case err != nil:
		return "", fmt.Errorf("release bundle at %s/%s: %w", key, p, err)
	case !found:
		return "", fileNotFound(key, p)
	case b.Draft:
		return "", errDraft
	}
	return b.Stage, nil
}

// bundleAddress is the storing repository and the path of the statement
// the release-bundle-version e names, recorded or not.
func (e Entity) bundleAddress() (key, p string) {
	name, version, _ := register.ReleaseBundleVersion(e.ID)
	return artifactsapi.StoringRepositoryKey(e.Project), artifactsapi.ManifestPath(name, version)
}

// bundle returns the statement of the release bundle version e names, for
// a caller who may do op.
//
// The permission, which has Read in it for every op, is asked first, and a
// caller without it is refused whether or not the version exists (ruling
// R41). A version that is not recorded, or whose
// statement is not stored, is kernel.ErrNotFound (absent), and a draft is
// errDraft.
func (s *Service) bundle(ctx context.Context, p kernel.Principal, e Entity, op authority.Operation) (resolved, error) {
	key, at := e.bundleAddress()
	t := bundleTarget(key)
	if !s.allow(ctx, t, at, op) {
		return resolved{}, denied(p)
	}
	if s.Bundles == nil {
		return resolved{}, errNoBundles
	}
	name, version, _ := register.ReleaseBundleVersion(e.ID)
	b, err := s.Bundles.ByName(ctx, e.Project, name, version)
	if err != nil {
		return resolved{}, fmt.Errorf("release bundle %s of %s: %w", e.ID, key, err)
	}
	if b.Draft {
		return resolved{}, errDraft
	}
	subject, err := s.Files.Subject(ctx, b.Repository, b.Path)
	switch {
	case errors.Is(err, kernel.ErrNotFound), errors.Is(err, kernel.ErrInvalid):
		return resolved{}, fmt.Errorf("statement of release bundle %s of %s: %w", e.ID, key, kernel.ErrNotFound)
	case err != nil:
		return resolved{}, fmt.Errorf("evidence subject %s/%s: %w", b.Repository, b.Path, err)
	}
	return resolved{subject: subject, target: t, stage: b.Stage}, nil
}

// prepareBundle finds the subject of a statement about the release bundle
// version e names. A version that is not recorded and a draft are captured
// as a missing statement.
func (s *Service) prepareBundle(ctx context.Context, e Entity) (resolved, error) {
	p, _ := kernel.FromContext(ctx)
	found, err := s.bundle(ctx, p, e, authority.Read)
	if absent(err) || errors.Is(err, errDraft) {
		err = fileNotFound(e.bundleAddress())
	}
	return found, err
}
