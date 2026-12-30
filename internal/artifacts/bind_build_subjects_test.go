package artifacts

import (
	"context"
	"errors"
	"strconv"
	"testing"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/api/accessapitest"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/build"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/fs"
)

// anyBuild lets the fixture's publish through: the port under test asks
// the caller's own decider.
type anyBuild struct{}

func (anyBuild) Build(string, string, bool, accessapi.Actions) bool { return true }
func (anyBuild) Item(repo.Config, string, accessapi.Actions) bool   { return true }

// TestAccBuildSubjects: a published run's document is returned as an
// evidence subject, with the digest and size of the stored file, by the
// run's number alone and with its start time in seconds or milliseconds.
// The caller's decider is asked for Read in the build section, so a caller
// with rights on artifacts alone, like a run that does not exist, is
// kernel.ErrNotFound; a context without a decider is a fault.
func TestAccBuildSubjects(t *testing.T) {
	for name, open := range evidenceStores {
		t.Run(name, func(t *testing.T) {
			st := open(t)
			m := evidenceModule(t, st, repo.Config{Key: accessapi.BuildInfoRepository, Class: repo.Local, PackageType: repo.BuildInfo})
			blobs, err := fs.New(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			builds := &build.Service{Store: st, Blobs: blobs, Formats: ecosystem.For}
			started := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
			if _, err := builds.Publish(t.Context(), "", []byte(
				`{"name":"app","number":"1","started":"2026-01-02T03:04:05.000+0000"}`), "ci", anyBuild{}); err != nil {
				t.Fatal(err)
			}
			path := "app/1-" + strconv.FormatInt(started.UnixMilli(), 10) + ".json"
			it, err := st.Items().Get(t.Context(), accessapi.BuildInfoRepository, false, path)
			if err != nil {
				t.Fatal(err)
			}
			want := artifactsapi.EvidenceSubject{
				Repository: accessapi.BuildInfoRepository, Class: repo.Local, Path: path, SHA256: it.Actual.SHA256, Size: it.Size,
			}
			if want.SHA256 == "" || want.Size == 0 {
				t.Fatalf("the published document: %+v", it)
			}

			type question struct {
				rt   accessapi.ResourceType
				repo accessapi.Repo
				path string
				want accessapi.Actions
			}
			var asked []question
			as := func(section accessapi.ResourceType) *accessapitest.Decider {
				return &accessapitest.Decider{AllowsFunc: func(rt accessapi.ResourceType, r accessapi.Repo, p string, want accessapi.Actions) bool {
					asked = append(asked, question{rt, r, p, want})
					return rt == section
				}}
			}
			caller := func(d accessapi.Decider) context.Context {
				return accessapi.WithCaller(t.Context(), kernel.Principal{Name: "dave"}, d)
			}
			subjects := m.API().BuildSubjects
			for _, at := range []string{"", strconv.FormatInt(started.Unix(), 10), strconv.FormatInt(started.UnixMilli(), 10)} {
				asked = nil
				got, err := subjects.BuildSubject(caller(as(accessapi.ResourceBuild)), "default", "app", "1", at)
				if err != nil || got != want {
					t.Errorf("started %q: %+v, %v; want %+v", at, got, err, want)
				}
				if len(asked) != 1 || asked[0] != (question{
					accessapi.ResourceBuild, accessapi.Repo{Key: accessapi.BuildInfoRepository, Class: "local"}, path, accessapi.ActionRead,
				}) {
					t.Errorf("started %q: the decider was asked %+v, want Read on the run's document in the build section", at, asked)
				}
			}
			over := BuildSubjectsOver(st, m.API().EvidenceFiles)
			if got, err := over.BuildSubject(caller(as(accessapi.ResourceBuild)), "", "app", "1", ""); err != nil || got != want {
				t.Errorf("the binding over the store: %+v, %v", got, err)
			}

			// The repository's name says nothing of whether it exists.
			for project, want := range map[string]string{
				"": accessapi.BuildInfoRepository, "default": accessapi.BuildInfoRepository, "p1": "p1-build-info",
			} {
				if got := subjects.BuildRepository(project); got != want {
					t.Errorf("BuildRepository(%q) = %q, want %q", project, got, want)
				}
			}

			for what, ask := range map[string]func() error{
				"a caller with rights on artifacts alone": func() error {
					_, err := subjects.BuildSubject(caller(as(accessapi.ResourceArtifact)), "", "app", "1", "")
					return err
				},
				"a number no run has": func() error {
					_, err := subjects.BuildSubject(caller(as(accessapi.ResourceBuild)), "", "app", "2", "")
					return err
				},
				"a second no run started in": func() error {
					_, err := subjects.BuildSubject(caller(as(accessapi.ResourceBuild)), "", "app", "1", strconv.FormatInt(started.Unix()+1, 10))
					return err
				},
				"another project": func() error {
					_, err := subjects.BuildSubject(caller(as(accessapi.ResourceBuild)), "p1", "app", "1", "")
					return err
				},
			} {
				if err := ask(); !errors.Is(err, kernel.ErrNotFound) {
					t.Errorf("%s: %v, want kernel.ErrNotFound", what, err)
				}
			}
			if _, err := subjects.BuildSubject(caller(as(accessapi.ResourceBuild)), "", "app", "1", "soon"); !errors.Is(err, kernel.ErrInvalid) {
				t.Errorf("a start time that is not digits: %v, want kernel.ErrInvalid", err)
			}
			_, err = subjects.BuildSubject(t.Context(), "", "app", "1", "")
			if !errors.Is(err, errNoBuildCaller) || errors.Is(err, kernel.ErrNotFound) {
				t.Errorf("a context without a decider: %v, want a fault of its own", err)
			}
		})
	}
}
