package resolve

import (
	"context"
	"errors"
	"fmt"
	"strings"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/register"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// ErrUnserved is a kind of subject whose port the server was built without.
var ErrUnserved = errors.New("evidence: this kind of subject is not served")

// Files is the part of artifactsapi.EvidenceFiles that finds a file.
type Files interface {
	Subject(ctx context.Context, repository, path string) (artifactsapi.EvidenceSubject, error)
	Locate(ctx context.Context, repository, path string) (artifactsapi.EvidenceSubject, error)
}

// Subjects finds the stored file a name stands for. A nil port answers
// ErrUnserved for its kind of subject.
type Subjects struct {
	Files  Files
	Leads  artifactsapi.LeadFiles
	Builds artifactsapi.BuildSubjects
}

// Package returns the lead file of a package version, among the files the
// caller in ctx may read. A version without one, and a package type that
// has none, are kernel.ErrNotFound.
func (s Subjects) Package(ctx context.Context, repository, name, version string) (artifactsapi.EvidenceSubject, error) {
	if s.Leads == nil || s.Files == nil {
		return artifactsapi.EvidenceSubject{}, ErrUnserved
	}
	lead, err := s.Leads.LeadFile(ctx, repository, name, version)
	if errors.Is(err, artifactsapi.ErrNoLeadFile) {
		return artifactsapi.EvidenceSubject{}, fmt.Errorf("%w: %w", kernel.ErrNotFound, err)
	}
	if err != nil {
		return artifactsapi.EvidenceSubject{}, fmt.Errorf("lead file: %w", err)
	}
	// A remote repository's lead is the file its cache holds.
	return s.Files.Subject(ctx, lead.Repository, lead.Path) //nolint:wrapcheck // the port names the file
}

// Build returns the document of a build run the caller in ctx may read. A
// started that is no time is kernel.ErrInvalid.
func (s Subjects) Build(ctx context.Context, project, name, number, started string) (artifactsapi.EvidenceSubject, error) {
	if s.Builds == nil {
		return artifactsapi.EvidenceSubject{}, ErrUnserved
	}
	// No build's name holds a NUL, and PostgreSQL would answer one in a
	// parameter as a fault.
	if strings.ContainsRune(project+name+number, 0) {
		return artifactsapi.EvidenceSubject{}, fmt.Errorf("build name: %w", kernel.ErrNotFound)
	}
	return s.Builds.BuildSubject(ctx, project, name, number, started) //nolint:wrapcheck // the port names the run
}

// Reserved returns the file that the id of a reserved entity type names:
// an artifact's and a package-version's in repository, a build-version's in
// project. An id not of the type's form, and a type with no file, are
// kernel.ErrInvalid. It checks no permission on an artifact.
func (s Subjects) Reserved(ctx context.Context, entityType, id, repository, project string) (artifactsapi.EvidenceSubject, error) {
	switch entityType {
	case register.TypeArtifact:
		if s.Files == nil {
			return artifactsapi.EvidenceSubject{}, ErrUnserved
		}
		return s.Files.Locate(ctx, repository, id) //nolint:wrapcheck // the port names the file
	case register.TypePackageVersion:
		if name, version, ok := register.PackageVersion(id); ok {
			return s.Package(ctx, repository, name, version)
		}
	case register.TypeBuildVersion:
		if name, number, started, ok := register.BuildVersion(id); ok {
			return s.Build(ctx, project, name, number, started)
		}
	}
	return artifactsapi.EvidenceSubject{}, fmt.Errorf("%w: %q is not the id of a %s", kernel.ErrInvalid, id, entityType)
}

// BuildRepository is the key of the repository that holds the documents of
// a project's builds, and "" where builds are not served.
func (s Subjects) BuildRepository(project string) string {
	if s.Builds == nil {
		return ""
	}
	return s.Builds.BuildRepository(project)
}
