package build

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

func fullPaths(items []model.Item) []string {
	out := make([]string, 0, len(items))
	for _, it := range items {
		out = append(out, it.RepoKey+"/"+it.FullPath())
	}
	return out
}

// bundleWorld publishes run 1 of app: two modules that both list the
// artifact app/a.bin, one of them also an artifact found nowhere and one
// without a checksum; and dependencies on deps/d.bin, on the artifact
// itself, on content found nowhere and one without a checksum.
func bundleWorld(t *testing.T) *world {
	t.Helper()
	w := newWorld(t)
	w.deploy("app/a.bin", "artifact", model.Properties{"build.name": {"app"}, "build.number": {"1"}})
	w.deploy("deps/d.bin", "dependency", nil)
	w.publish(doc("app", "1", started0,
		moduleOf("first",
			[]string{entry("", "a.bin", "", "artifact"), entry("", "gone.bin", "", "nowhere"), `{"name":"unsummed.bin"}`},
			[]string{entry("dep", "", "", "dependency"), entry("lost", "", "", "lost"), `{"id":"unsummed"}`}),
		moduleOf("second",
			[]string{entry("", "a.bin", "", "artifact")},
			[]string{entry("self", "", "", "artifact")}),
	))
	return w
}

// TestUnitBundleFiles: a run's files for a release bundle are its
// artifacts, found as a promotion finds them, and its dependencies only
// when asked for; a file two entries name comes once; an entry with
// checksums that is found as no file is named, an artifact by its name and
// a dependency by its id, and so is one the caller may not read; an entry
// without checksums is neither a file nor named.
func TestUnitBundleFiles(t *testing.T) {
	w := bundleWorld(t)
	ctx := context.Background()
	run, err := w.svc.Run(ctx, "", "app", "1", time.Time{}, everyone)
	if err != nil {
		t.Fatal(err)
	}
	hidden := func(prefix string) perms {
		return perms{item: func(_ repo.Config, path string, _ api.Actions) bool { return !strings.HasPrefix(path, prefix) }}
	}
	for name, c := range map[string]struct {
		dependencies bool
		a            Access
		files        []string
		missing      []string
	}{
		"artifacts alone":        {false, everyone, []string{"libs-local/app/a.bin"}, []string{"gone.bin"}},
		"with dependencies":      {true, everyone, []string{"libs-local/app/a.bin", "libs-local/deps/d.bin"}, []string{"gone.bin", "lost"}},
		"an unreadable artifact": {false, hidden("app/"), nil, []string{"a.bin", "gone.bin", "a.bin"}},
		"an unreadable dependency": {
			true, hidden("deps/"), []string{"libs-local/app/a.bin"}, []string{"gone.bin", "dep", "lost"},
		},
	} {
		files, missing, err := w.svc.BundleFiles(ctx, run, c.dependencies, c.a)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := fullPaths(files); !slices.Equal(got, c.files) || !slices.Equal(missing, c.missing) {
			t.Errorf("%s: files %q missing %q, want %q and %q", name, got, missing, c.files, c.missing)
		}
	}
}

// TestUnitBundleRun: a run is read with its stored document and its files.
// A run that does not exist, one the caller may not read and one whose
// document is gone are all not found; a fault of the store is none of
// them.
func TestUnitBundleRun(t *testing.T) {
	w := bundleWorld(t)
	ctx := context.Background()
	w.publish(doc("app", "1", at(60), artifactModule("artifact")))

	got, err := w.svc.BundleRun(ctx, "", "app", "1", time.Time{}, true, everyone)
	if err != nil {
		t.Fatal(err)
	}
	repoKey, path := got.Run.DocumentItem()
	if got.Document.RepoKey != repoKey || got.Document.FullPath() != path || repoKey != api.BuildInfoRepository ||
		got.Document.Actual.SHA256 == "" || path != runPath("app", "1", at(60)) ||
		!slices.Equal(fullPaths(got.Files), []string{"libs-local/app/a.bin"}) || len(got.Missing) != 0 {
		t.Fatalf("the latest run is %+v", got)
	}
	first, err := ParseStarted(started0)
	if err != nil {
		t.Fatal(err)
	}
	got, err = w.svc.BundleRun(ctx, "", "app", "1", first, true, everyone)
	if err != nil {
		t.Fatal(err)
	}
	if _, path := got.Run.DocumentItem(); path != runPath("app", "1", started0) || len(got.Files) != 2 ||
		!slices.Equal(got.Missing, []string{"gone.bin", "lost"}) {
		t.Fatalf("the first run is %+v", got)
	}

	if _, err := w.svc.BundleRun(ctx, "", "app", "9", time.Time{}, false, everyone); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("an unknown run: %v", err)
	}
	if _, err := w.svc.BundleRun(ctx, "p1", "app", "1", time.Time{}, false, everyone); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("a run of another project: %v", err)
	}
	_, err = w.svc.BundleRun(ctx, "", "app", "1", time.Time{}, false, only(0))
	if !errors.Is(err, kernel.ErrNotFound) || errors.Is(err, ErrForbidden) {
		t.Errorf("a run the caller may not read: %v", err)
	}
	if _, err := w.db.Items().Delete(ctx, repoKey, false, path); err != nil {
		t.Fatal(err)
	}
	if _, err := w.svc.BundleRun(ctx, "", "app", "1", time.Time{}, false, everyone); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("a run without its document: %v", err)
	}

	w = bundleWorld(t)
	for _, fail := range []string{"get", "item", "search", "find", "repo"} {
		s := &Service{Store: faulty{w.db, fail}, Blobs: w.blobs, Formats: ecosystem.For}
		_, err := s.BundleRun(ctx, "", "app", "1", time.Time{}, true, everyone)
		if !errors.Is(err, errBoom) || errors.Is(err, kernel.ErrNotFound) {
			t.Errorf("with %s failing: %v", fail, err)
		}
	}
}
