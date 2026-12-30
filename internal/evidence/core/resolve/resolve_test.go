package resolve_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/register"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/resolve"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

var errBoom = errors.New("boom")

// files answers one stored file, held, and what a virtual repository's
// path resolves to.
type files struct{ held, located artifactsapi.EvidenceSubject }

func find(s artifactsapi.EvidenceSubject, key, repository, p string) (artifactsapi.EvidenceSubject, error) {
	if key != repository || s.Path != p {
		return artifactsapi.EvidenceSubject{}, fmt.Errorf("%s/%s: %w", repository, p, kernel.ErrNotFound)
	}
	return s, nil
}

func (f files) Subject(_ context.Context, repository, p string) (artifactsapi.EvidenceSubject, error) {
	return find(f.held, f.held.Repository, repository, p)
}

func (f files) Locate(_ context.Context, repository, p string) (artifactsapi.EvidenceSubject, error) {
	return find(f.located, "virt", repository, p)
}

// leads answers pkg 1.0 of libs with lead, or err for every version.
type leads struct {
	lead artifactsapi.LeadFile
	err  error
}

func (l leads) LeadFile(_ context.Context, repository, name, version string) (artifactsapi.LeadFile, error) {
	if l.err != nil {
		return artifactsapi.LeadFile{}, l.err
	}
	if repository != "libs" || name != "pkg" || version != "1.0" {
		return artifactsapi.LeadFile{}, kernel.ErrNotFound
	}
	return l.lead, nil
}

// builds answers run 7 of team/app in p1, started at 1700000000.
type builds struct{ document artifactsapi.EvidenceSubject }

func (b builds) BuildSubject(_ context.Context, project, name, number, started string) (artifactsapi.EvidenceSubject, error) {
	if project+" "+name+" "+number+" "+started != "p1 team/app 7 1700000000" {
		return artifactsapi.EvidenceSubject{}, kernel.ErrNotFound
	}
	return b.document, nil
}

func (builds) BuildRepository(project string) string { return project + "-build-info" }

// TestUnitSubjects: each reserved type's id is resolved in the scope it
// uses; a name without a file is kernel.ErrNotFound, whatever the reason;
// an id not of its type's form is kernel.ErrInvalid; a port's failure
// stays one; and a missing port is ErrUnserved.
func TestUnitSubjects(t *testing.T) {
	lead := artifactsapi.EvidenceSubject{Repository: "libs", Path: "pkg-1.0.bin"}
	located := artifactsapi.EvidenceSubject{Repository: "libs", Path: "org/app.jar"}
	document := artifactsapi.EvidenceSubject{Repository: "p1-build-info", Path: "app/7.json"}
	s := resolve.Subjects{
		Files:  files{held: lead, located: located},
		Leads:  leads{lead: artifactsapi.LeadFile{Repository: "libs", Path: "pkg-1.0.bin"}},
		Builds: builds{document},
	}
	with := func(change func(*resolve.Subjects)) resolve.Subjects {
		out := s
		change(&out)
		return out
	}
	none := artifactsapi.EvidenceSubject{}
	for _, tc := range []struct {
		name                            string
		s                               resolve.Subjects
		entityType, id, repository, prj string
		want                            artifactsapi.EvidenceSubject
		err                             error
	}{
		{"an artifact", s, register.TypeArtifact, "org/app.jar", "virt", "", located, nil},
		{"a missing artifact", s, register.TypeArtifact, "org/none.jar", "virt", "", none, kernel.ErrNotFound},
		{"a package", s, register.TypePackageVersion, "pkg/versions/1.0", "libs", "", lead, nil},
		{"a missing package", s, register.TypePackageVersion, "pkg/versions/2.0", "libs", "", none, kernel.ErrNotFound},
		{"a package's malformed id", s, register.TypePackageVersion, "pkg/1.0", "libs", "", none, kernel.ErrInvalid},
		{"a package whose type has no lead file", with(func(s *resolve.Subjects) { s.Leads = leads{err: artifactsapi.ErrNoLeadFile} }), register.TypePackageVersion, "pkg/versions/1.0", "libs", "", none, kernel.ErrNotFound},
		{"a package whose lead is gone", with(func(s *resolve.Subjects) { s.Files = files{} }), register.TypePackageVersion, "pkg/versions/1.0", "libs", "", none, kernel.ErrNotFound},
		{"failing lead files", with(func(s *resolve.Subjects) { s.Leads = leads{err: errBoom} }), register.TypePackageVersion, "pkg/versions/1.0", "libs", "", none, errBoom},
		{"a build", s, register.TypeBuildVersion, "team/app/7/1700000000", "", "p1", document, nil},
		{"a missing build", s, register.TypeBuildVersion, "team/app/8/1700000000", "", "p1", none, kernel.ErrNotFound},
		{"a build's malformed id", s, register.TypeBuildVersion, "app", "", "p1", none, kernel.ErrInvalid},
		{"a build with a NUL", s, register.TypeBuildVersion, "a\x00/7", "", "p1", none, kernel.ErrNotFound},
		{"a type with no file", s, "sbom", "app-1", "libs", "", none, kernel.ErrInvalid},
		{"an artifact without files", resolve.Subjects{}, register.TypeArtifact, "org/app.jar", "virt", "", none, resolve.ErrUnserved},
		{"a package without lead files", with(func(s *resolve.Subjects) { s.Leads = nil }), register.TypePackageVersion, "pkg/versions/1.0", "libs", "", none, resolve.ErrUnserved},
		{"a package without files", with(func(s *resolve.Subjects) { s.Files = nil }), register.TypePackageVersion, "pkg/versions/1.0", "libs", "", none, resolve.ErrUnserved},
		{"a build without builds", with(func(s *resolve.Subjects) { s.Builds = nil }), register.TypeBuildVersion, "team/app/7", "", "p1", none, resolve.ErrUnserved},
	} {
		got, err := tc.s.Reserved(t.Context(), tc.entityType, tc.id, tc.repository, tc.prj)
		if got != tc.want || !errors.Is(err, tc.err) {
			t.Errorf("%s: %+v, %v; want %+v, %v", tc.name, got, err, tc.want, tc.err)
		}
	}
	if got := s.BuildRepository("p1"); got != "p1-build-info" {
		t.Errorf("BuildRepository = %q", got)
	}
	if got := (resolve.Subjects{}).BuildRepository("p1"); got != "" {
		t.Errorf("BuildRepository without builds = %q", got)
	}
}
