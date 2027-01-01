package service

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	evidenceapi "github.com/weaveplatform/artifactweave/internal/evidence/api"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/authority"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/register"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/resolve"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

// Entity is the address of an entity: its type and id, and at most one of
// the three scopes.
type Entity struct {
	Type, ID                         string
	Repository, Project, Application string
}

var (
	errEntityScope = apierror.New(http.StatusBadRequest,
		"an entity takes only one scope: a repository, a project or an application")
	errEntityNUL = apierror.New(http.StatusBadRequest, "the entity's type, id or scope holds a NUL character")
	errFreeType  = apierror.New(http.StatusBadRequest,
		"the entity type is not one path segment of 1 to 64 of the characters [-_.A-Za-z0-9], or is reserved")
	errFreeID = apierror.New(http.StatusBadRequest,
		"the entity id is not one path segment of the characters [-_.A-Za-z0-9]")
	errArtifactID = apierror.New(http.StatusBadRequest, "the id of an artifact is a path in the repository")
	errPackageID  = apierror.New(http.StatusBadRequest, "the id of a package-version is <name>/versions/<version>")
	errBuildID    = apierror.New(http.StatusBadRequest, "the id of a build-version is <name>/<number> or <name>/<number>/<timestamp>")
	errBuildScope = apierror.New(http.StatusBadRequest, "a build-version takes no scope but a project")
	// errStatementEntity refuses a statement that does not name exactly the
	// entity it is posted for.
	errStatementEntity = apierror.New(http.StatusBadRequest,
		`the statement's subject digest is not exactly {"<type>": "<id>"} of the entity`)
	// errEntityPath refuses evidence about a file below the entities folder
	// that is no entity's placeholder: no record of it could be kept.
	errEntityPath = apierror.New(http.StatusBadRequest,
		"evidence below "+register.EntitiesFolder+" is about an entity, and the path is no entity's placeholder")
)

// placeholderChanged is the 409 for a placeholder a client overwrote [I].
// It names the file, since deleting it is the way out.
func placeholderChanged(repository, p string) error {
	return apierror.New(http.StatusConflict,
		repository+"/"+p+" does not hold the entity's id; delete it, and the next create stores it again")
}

// free reports whether e names an entity the server keeps a placeholder
// for; a reserved type names a stored file instead.
func (e Entity) free() bool {
	switch e.Type {
	case register.TypeArtifact, register.TypePackageVersion, register.TypeBuildVersion, register.TypeReleaseBundleVersion:
		return false
	}
	return true
}

// check refuses an address that is not one: a later phase's type, two
// scopes, a scope its type does not take, and a type or id not of its form.
func (e Entity) check() error {
	scopes := 0
	for _, s := range []string{e.Repository, e.Project, e.Application} {
		if s != "" {
			scopes++
		}
	}
	switch {
	case e.Type == register.TypeApplicationVersion:
		return errApplicationVersion
	case e.Type == register.TypeReleaseBundleVersion && (e.Repository != "" || e.Application != ""):
		return errBundleScope
	case scopes > 1:
		return errEntityScope
	// PostgreSQL would answer one in a parameter as a fault.
	case strings.ContainsRune(e.Type+e.ID+e.Repository+e.Project+e.Application, 0):
		return errEntityNUL
	}
	switch e.Type {
	case register.TypeArtifact, register.TypePackageVersion:
		if e.Repository == "" {
			return badRequestf("the subject of type %s needs a repository", e.Type)
		}
		if e.Type == register.TypeArtifact {
			if trimPath(e.ID) == "" {
				return errArtifactID
			}
		} else if _, _, ok := register.PackageVersion(e.ID); !ok {
			return errPackageID
		}
	case register.TypeBuildVersion:
		if e.Repository != "" || e.Application != "" {
			return errBuildScope
		}
		if _, _, _, ok := register.BuildVersion(e.ID); !ok {
			return errBuildID
		}
	case register.TypeReleaseBundleVersion:
		if _, _, ok := register.ReleaseBundleVersion(e.ID); !ok {
			return errBundleID
		}
	default:
		if !register.FreeType(e.Type) {
			return errFreeType
		}
		if !register.FreeID(e.ID) {
			return errFreeID
		}
	}
	return nil
}

// repositoryKey is the key of the repository that holds a free entity's
// placeholder.
func (e Entity) repositoryKey() string {
	if e.Repository != "" {
		return e.Repository
	}
	return register.EntityRepository(e.Project+e.Application, e.Type)
}

// placeholder returns the subject of a free entity: the file its
// placeholder is, stored or not, and how the caller's permissions see it.
// Nothing is created: a repository that does not exist is the 404 for its
// key (P23 ruling R2), and one that is not local or federated holds none,
// nor does a storing repository.
func (s *Service) placeholder(ctx context.Context, e Entity) (resolved, error) {
	key := e.repositoryKey()
	c, err := s.repository(ctx, key)
	if err != nil {
		return resolved{}, err
	}
	if c.Class != repo.Local && c.Class != repo.Federated {
		return resolved{}, badRequestf("repository %s is %s, and entities are kept in a local or federated one", key, c.Class)
	}
	if c.StoresBundlesV2() {
		return resolved{}, errBundleFile
	}
	p := register.EntityPath(e.Type, e.ID)
	return resolved{
		subject: artifactsapi.EvidenceSubject{
			Repository: c.Key, Class: c.Class, Path: p, SHA256: register.EntityDigest(e.ID), Size: int64(len(e.ID)),
		},
		target: targetOf(c, p), entity: &e,
	}, nil
}

// named returns the file a package-version or build-version stands for,
// and the package version it was asked by. A name with no file, or none
// the caller may read, is kernel.ErrNotFound.
func (s *Service) named(ctx context.Context, e Entity) (resolved, error) {
	if e.Type == register.TypePackageVersion {
		// An unknown repository is its own answer, on this route as on the
		// subject route.
		if _, err := s.repository(ctx, e.Repository); err != nil {
			return resolved{}, err
		}
	}
	subject, err := s.subjects().Reserved(ctx, e.Type, e.ID, e.Repository, e.Project)
	switch {
	case errors.Is(err, resolve.ErrUnserved):
		return resolved{}, apierror.ErrNotImplemented
	case errors.Is(err, kernel.ErrInvalid):
		// The id was checked: what is left is a time out of range, which no
		// run has, or a path no evidence is about.
		return resolved{}, fmt.Errorf("%s %s: %w: %w", e.Type, e.ID, kernel.ErrNotFound, err)
	case err != nil:
		return resolved{}, fmt.Errorf("%s %s: %w", e.Type, e.ID, err)
	}
	c, err := s.Repositories.Get(ctx, subject.Repository)
	if err != nil {
		return resolved{}, fmt.Errorf("evidence repository %s: %w", subject.Repository, err)
	}
	found := resolved{subject: subject, target: targetOf(c, subject.Path)}
	if !s.allow(ctx, found.target, subject.Path, authority.Read) {
		return resolved{}, fmt.Errorf("%s %s: %w", e.Type, e.ID, kernel.ErrNotFound)
	}
	if e.Type == register.TypePackageVersion {
		found.name, found.version, _ = register.PackageVersion(e.ID)
	}
	return found, nil
}

// absent reports whether err is named's "no such file", which is told
// apart from an answer that is complete already.
func absent(err error) bool { return !refusal(err) && errors.Is(err, kernel.ErrNotFound) }

// CreateForEntity stores a signed document as evidence about an entity:
// for a free type about its placeholder, which it stores too when it is
// not there, and for a reserved type about the file the id names.
func (s *Service) CreateForEntity(ctx context.Context, e Entity, req CreateRequest) (evidenceapi.Evidence, error) {
	return s.create(ctx, req, func(p kernel.Principal) (resolved, error) {
		if err := e.check(); err != nil {
			return resolved{}, err
		}
		if e.Type == register.TypeArtifact {
			return s.createSubject(ctx, p, e.Repository, trimPath(e.ID))
		}
		var (
			found resolved
			err   error
		)
		switch {
		case e.free():
			found, err = s.placeholder(ctx, e)
		case e.Type == register.TypeReleaseBundleVersion:
			found, err = s.bundle(ctx, p, e, authority.Create)
		default:
			found, err = s.named(ctx, e)
		}
		if !e.free() && absent(err) {
			err = errSubjectNotFound
		}
		if err != nil {
			return resolved{}, err
		}
		if !s.allow(ctx, found.target, found.subject.Path, authority.Create) {
			return resolved{}, denied(p)
		}
		return found, nil
	})
}

// ByEntity returns the evidence of an entity, newest first, as BySubject
// does of a file. An entity without evidence, one whose placeholder does
// not hold its id, and a package version or a build that has no file the
// caller may read, are an empty list. So are a release bundle version that
// does not exist and a draft, to a caller who may read the bundle.
func (s *Service) ByEntity(ctx context.Context, e Entity, q SubjectQuery) ([]evidenceapi.Evidence, error) {
	p, ok := kernel.FromContext(ctx)
	if !ok {
		return nil, kernel.ErrUnauthenticated
	}
	if err := e.check(); err != nil {
		return nil, err
	}
	if e.Type == register.TypeArtifact {
		return s.BySubject(ctx, e.Repository, e.ID, q)
	}
	if !e.free() {
		var (
			found resolved
			err   error
		)
		if e.Type == register.TypeReleaseBundleVersion {
			found, err = s.bundle(ctx, p, e, authority.Read)
		} else {
			found, err = s.named(ctx, e)
		}
		if absent(err) || errors.Is(err, errDraft) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		return s.evidenceOf(ctx, found.subject, q)
	}
	found, err := s.placeholder(ctx, e)
	if err != nil {
		return nil, err
	}
	if !s.allow(ctx, found.target, found.subject.Path, authority.Read) {
		return nil, denied(p)
	}
	return s.evidenceOf(ctx, found.subject, q)
}

// RevokeForEntity revokes the evidence called name of an entity, as Revoke
// does of a file. A package version or a build that has no file the caller
// may read is refused as a virtual repository without the file is.
func (s *Service) RevokeForEntity(ctx context.Context, e Entity, name string) error {
	return s.revokeWith(ctx, name, func(p kernel.Principal) (repository, subject string, t target, err error) {
		if err := e.check(); err != nil {
			return "", "", t, err
		}
		switch e.Type {
		case register.TypeArtifact:
			return s.revokeSubject(ctx, p, e.Repository, trimPath(e.ID))
		case register.TypeReleaseBundleVersion:
			// As for a file: whether the version exists is not asked.
			repository, subject = e.bundleAddress()
			if t = bundleTarget(repository); !s.allow(ctx, t, subject, authority.Revoke) {
				return "", "", t, denied(p)
			}
			return repository, subject, t, nil
		}
		var found resolved
		if e.free() {
			found, err = s.placeholder(ctx, e)
		} else if found, err = s.named(ctx, e); absent(err) {
			err = denied(p)
		}
		if err != nil {
			return "", "", t, err
		}
		if !s.allow(ctx, found.target, found.subject.Path, authority.Revoke) {
			return "", "", t, denied(p)
		}
		return found.subject.Repository, found.subject.Path, found.target, nil
	})
}

// describe is the subject a new record of found holds, but for the package
// version it may lead (leadOf).
//
// A file below the entities folder is an entity's placeholder, whichever
// route it was reached by; the scope is known only to the entity route.
// Any other is a build's document, a release bundle's statement or an
// artifact.
func describe(found resolved) (evidenceapi.Subject, error) {
	out := evidenceapi.Subject{
		Type: subjectType(found.target), Repository: found.subject.Repository,
		Path: found.subject.Path, SHA256: found.subject.SHA256,
	}
	if !register.InEntities(out.Path) {
		return out, nil
	}
	var ok bool
	if out.EntityType, out.EntityID, ok = register.EntityOf(out.Path); !ok {
		return out, errEntityPath
	}
	out.Type = evidenceapi.SubjectEntity
	if found.entity != nil {
		out.Project, out.Application = found.entity.Project, found.entity.Application
	}
	return out, nil
}

// leadOf returns the package version found is the lead file of, and ""
// when it leads none or several, or is no package's file at all.
//
// The index names the versions a file belongs to. Some types keep no
// index of their files: such a lead is known only when the request named
// the version itself.
func (s *Service) leadOf(ctx context.Context, found resolved) (name, version string, err error) {
	if subjectType(found.target) != evidenceapi.SubjectArtifact || register.InEntities(found.subject.Path) {
		return "", "", nil
	}
	if s.Packages == nil || s.Leads == nil {
		return found.name, found.version, nil
	}
	versions, err := s.Packages.VersionsOfFile(ctx, found.subject.Repository, found.subject.Path)
	if err != nil && !errors.Is(err, kernel.ErrNotFound) {
		return "", "", fmt.Errorf("package of %s/%s: %w", found.subject.Repository, found.subject.Path, err)
	}
	if len(versions) == 0 {
		return found.name, found.version, nil
	}
	for _, v := range versions {
		lead, err := s.Leads.LeadFile(ctx, found.subject.Repository, v.Package.Name, v.Version)
		switch {
		case errors.Is(err, kernel.ErrNotFound), errors.Is(err, artifactsapi.ErrNoLeadFile):
			continue
		case err != nil:
			return "", "", fmt.Errorf("lead file of %s %s: %w", v.Package.Name, v.Version, err)
		case lead.Repository != found.subject.Repository || lead.Path != found.subject.Path:
			continue
		case name != "":
			return "", "", nil
		}
		name, version = v.Package.Name, v.Version
	}
	return name, version, nil
}

// hasDigest refuses a placeholder that does not hold its entity's id. Its
// evidence names the id, and its records are about the id's digest.
func hasDigest(s evidenceapi.Subject) error {
	if s.Type == evidenceapi.SubjectEntity && s.SHA256 != register.EntityDigest(s.EntityID) {
		return placeholderChanged(s.Repository, s.Path)
	}
	return nil
}
