package releases

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/api/accessapitest"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	releasesapi "github.com/weaveplatform/artifactweave/internal/releases/api"
	"github.com/weaveplatform/artifactweave/internal/releases/core/bundlev2"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
)

// statements are the files of a storing repository, by path.
type statements struct {
	noItems
	byPath map[string]string
}

func (s statements) Open(_ context.Context, _, path string) (io.ReadCloser, error) {
	content, ok := s.byPath[path]
	if !ok {
		return nil, kernel.ErrNotFound
	}
	return io.NopCloser(strings.NewReader(content)), nil
}

// TestUnitVersionReader: the published reader gives a version, its files by
// path and the builds of its statement with every member, and passes the
// service's refusal on.
func TestUnitVersionReader(t *testing.T) {
	st := inmem.New()
	at := time.Date(2026, 12, 30, 19, 24, 33, 91_000_000, time.UTC)
	k := model.VersionKey{Repository: "alpha-release-bundles-v2", Name: "app", Version: "1"}
	v := model.Version{
		Key: k, ProjectKey: "alpha", Status: model.VersionCompleted, ManifestSHA256: "aa", CreatedBy: "alice", Created: at, Updated: at,
	}
	if err := st.Versions().Create(t.Context(), v); err != nil {
		t.Fatal(err)
	}
	if err := st.VersionFiles().Add(t.Context(), k, []model.VersionFile{
		{PackageType: "generic", Path: "z.txt", SourceRepository: "libs", SHA256: "zz", Size: 2},
		{
			PackageType: "npm", Path: "a.tgz", SourceRepository: "npm", SHA256: "a1", Size: 1, PackageName: "a", PackageVersion: "1.0",
			Position: 1, Properties: []model.Property{{Key: "k", Values: []string{"1", "2"}}},
		},
	}); err != nil {
		t.Fatal(err)
	}
	payload, err := bundlev2.NewStatement(v, nil, []bundlev2.Source{{ID: 1, Type: bundlev2.SourceBuilds, Builds: []bundlev2.SourceBuild{
		{Name: "ci", Number: "7", Repository: "alpha-build-info", SHA256: "dd", Started: at},
	}}}, bundlev2.Filters{}).Encode()
	if err != nil {
		t.Fatal(err)
	}
	envelope, err := json.Marshal(map[string]string{"payload": base64.StdEncoding.EncodeToString(payload)})
	if err != nil {
		t.Fatal(err)
	}
	r := versionReader{&bundlev2.Service{Store: st, Items: statements{byPath: map[string]string{k.ManifestPath(): string(envelope)}}}}

	ctx := accessapi.WithCaller(t.Context(), kernel.Principal{Name: "alice"}, &accessapitest.Decider{Admin: true})
	view, err := r.Version(ctx, k.Repository, k.Name, k.Version)
	want := releasesapi.VersionView{
		Repository: k.Repository, Name: "app", Version: "1", ProjectKey: "alpha", CreatedBy: "alice", Created: at,
		ManifestPath: "app/1/release-bundle.json.evd", ManifestSHA256: "aa",
	}
	if err != nil || view != want {
		t.Errorf("version %+v, %v; want %+v", view, err, want)
	}
	files, total, err := r.Artifacts(ctx, view, 0, 5)
	wantFiles := []releasesapi.VersionArtifact{
		{
			Path: "a.tgz", SourceRepository: "npm", SHA256: "a1", PackageType: "npm", PackageName: "a", PackageVersion: "1.0", Size: 1,
			Properties: []releasesapi.VersionProperty{{Key: "k", Values: []string{"1", "2"}}},
		},
		{Path: "z.txt", SourceRepository: "libs", SHA256: "zz", PackageType: "generic", Size: 2},
	}
	if err != nil || total != 2 || !reflect.DeepEqual(files, wantFiles) {
		t.Errorf("files %+v of %d, %v; want %+v", files, total, err, wantFiles)
	}
	builds, err := r.Builds(ctx, view)
	if wantBuilds := []releasesapi.VersionBuild{{Name: "ci", Number: "7", Repository: "alpha-build-info", Started: at}}; err != nil ||
		!reflect.DeepEqual(builds, wantBuilds) {
		t.Errorf("builds %+v, %v; want %+v", builds, err, wantBuilds)
	}

	_, one := r.Version(t.Context(), k.Repository, k.Name, k.Version)
	_, _, two := r.Artifacts(t.Context(), view, 0, 5)
	_, three := r.Builds(t.Context(), view)
	for _, err := range []error{one, two, three} {
		if !errors.Is(err, kernel.ErrForbidden) {
			t.Errorf("without a caller: %v, want forbidden", err)
		}
	}
}
