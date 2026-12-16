package build

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/access/api"
	appstoretest "github.com/weaveplatform/artifactweave/internal/app/storetest"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/item"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/fs"
)

// TestUnitArtifactSelectionOnSQLite runs the manifest and property routes
// over the SQL store: the document it keeps names each artifact's
// repository, and its AQL search finds the run's stamped files.
func TestUnitArtifactSelectionOnSQLite(t *testing.T) {
	ctx := context.Background()
	st, err := appstoretest.OpenSQLite(ctx, filepath.Join(t.TempDir(), "aw.db"),
		appstoretest.SQLiteOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	blobs, err := fs.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []repo.Config{
		{Key: api.BuildInfoRepository, Class: repo.Local, PackageType: repo.BuildInfo},
		{Key: "libs-local", Class: repo.Local},
		{Key: "fed", Class: repo.Federated},
	} {
		if err := st.Repos().Create(ctx, *repo.Defaults(&c)); err != nil {
			t.Fatal(err)
		}
	}
	items := &item.Service{Store: st, Blobs: blobs, Formats: ecosystem.For}
	put := func(key, path, content string, props model.Properties) {
		t.Helper()
		c, err := st.Repos().Get(ctx, key)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := items.Deploy(ctx, item.Deploy{
			Target: item.Target{Repo: c, Path: path}, Body: strings.NewReader(content),
			Properties: props,
		}); err != nil {
			t.Fatal(err)
		}
	}
	svc := &Service{Store: st, Blobs: blobs, Formats: ecosystem.For}
	found := func(name string) []string {
		t.Helper()
		run, err := svc.Run(ctx, "", name, "1", time.Time{}, everyone)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, it := range must(svc.SearchArtifacts(ctx, run, nil, everyone)) {
			out = append(out, it.RepoKey+"/"+it.FullPath())
		}
		return out
	}
	put("libs-local", "stray/a.bin", "a", buildProps("app", "1"))
	put("fed", "app/a.bin", "a", nil)
	put("libs-local", "old/b.bin", "b", timestamped("tool", "1", at(0)))
	put("libs-local", "new/b.bin", "b", timestamped("tool", "1", at(1)))
	for _, d := range []string{
		doc("app", "1", started0, moduleOf("m", []string{deployed("a.bin", "fed", "app/a.bin", "a")}, nil)),
		doc("tool", "1", at(1), moduleOf("m", []string{entry("", "b.bin", "", "b")}, nil)),
	} {
		if _, err := svc.Publish(ctx, "", []byte(d), "admin", everyone); err != nil {
			t.Fatal(err)
		}
	}
	if got := found("app"); !slices.Equal(got, []string{"fed/app/a.bin"}) {
		t.Errorf("by manifest: %v", got)
	}
	if got := found("tool"); !slices.Equal(got, []string{"libs-local/new/b.bin"}) {
		t.Errorf("by timestamp: %v", got)
	}
}
