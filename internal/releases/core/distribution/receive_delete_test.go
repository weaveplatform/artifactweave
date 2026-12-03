package distribution

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	releasesapi "github.com/weaveplatform/artifactweave/internal/releases/api"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
)

// hold records name/version as origin's version on the edge, with a file
// of size 1 placed at each target path.
func (g *rig) hold(t *testing.T, name, version string, o model.BundleOrigin, paths ...string) {
	t.Helper()
	arts := make([]model.BundleArtifact, 0, len(paths))
	for _, p := range paths {
		arts = append(arts, model.BundleArtifact{TargetPath: p, Size: 1})
	}
	b := model.ReleaseBundle{Name: name, Version: version, State: model.BundleSigned, Origin: o}
	if err := g.r.Store.Bundles().Create(t.Context(), b, arts); err != nil {
		t.Fatal(err)
	}
	_ = g.db.Do(t.Context(), func() error {
		for _, p := range paths {
			g.items.placed().Put(p, artifactsapi.BundlePut{})
		}
		return nil
	})
}

// sendDelete applies a remote delete of name/version and its complete.
func (g *rig) sendDelete(t *testing.T, name, version string) {
	t.Helper()
	g.apply(t, entry(t, releasesapi.EntryDelete, releasesapi.DeleteEntry{
		V: releasesapi.PayloadVersion, TrackerID: 7, Name: name, Version: version,
	}), true)
	g.apply(t, entry(t, releasesapi.EntryComplete, releasesapi.CompleteEntry{V: releasesapi.PayloadVersion}), true)
}

func (g *rig) has(t *testing.T, path string) bool {
	t.Helper()
	_, ok := g.items.files(t)[path]
	return ok
}

// A remote delete removes the received version and its files, keeping the
// file another received version also lists, and reports Completed once;
// its delete entry alone, before complete, removes nothing.
func TestUnitReceiveDeleteRemovesTheVersion(t *testing.T) {
	g := newRig(t, "libs")
	g.hold(t, "app", "1.0", model.BundleReceived, "libs/a.bin", "libs/shared.bin")
	g.hold(t, "lib", "2.0", model.BundleReceived, "libs/shared.bin")
	g.hold(t, "own", "1.0", model.BundleSource, "libs/a.bin")

	g.apply(t, entry(t, releasesapi.EntryDelete, releasesapi.DeleteEntry{
		V: releasesapi.PayloadVersion, TrackerID: 7, Name: "app", Version: "1.0",
	}), true)
	if n := g.run(t, false); n != 0 || !g.has(t, "libs/a.bin") {
		t.Fatalf("removed before complete: %d items", n)
	}
	g.apply(t, entry(t, releasesapi.EntryComplete, releasesapi.CompleteEntry{V: releasesapi.PayloadVersion}), true)
	if n := g.run(t, false); n != 1 {
		t.Fatalf("ran %d completions", n)
	}
	s := g.outcome(t)
	if s.Status != releasesapi.StatusCompleted || s.TotalFiles != 2 || s.DistributedFiles != 2 || s.TotalBytes != 2 {
		t.Fatalf("outcome %+v", s)
	}
	// A source version listing the path does not keep it: only received
	// versions are placed there by distribution.
	if g.has(t, "libs/a.bin") || !g.has(t, "libs/shared.bin") {
		t.Fatalf("files after the delete: %v", g.items.files(t))
	}
	if _, err := g.r.Store.Bundles().Get(t.Context(), "app", "1.0"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("version kept: %v", err)
	}
	if g.staged(t) {
		t.Fatal("staging kept")
	}
	if got := g.appended(t); len(got) != 1 || got[0].Status != releasesapi.StatusCompleted {
		t.Fatalf("appended %+v", got)
	}
	// Redelivered entries of the finished job change nothing.
	g.sendDelete(t, "app", "1.0")
	if n := g.run(t, false); n != 0 || len(g.appended(t)) != 1 {
		t.Fatalf("a redelivered delete ran %d completions", n)
	}
}

// The folders the removed files leave empty go with them; a folder that
// still holds another version's file stays, and so does the folder above.
func TestUnitReceiveDeletePrunesFolders(t *testing.T) {
	g := newRig(t, "libs")
	g.hold(t, "app", "1.0", model.BundleReceived,
		"libs/app/1.0/bin/a.bin", "libs/app/1.0/bin/b.bin", "libs/app/1.0/doc/c.txt", "libs/common/shared.bin", "libs/top.bin")
	g.hold(t, "lib", "2.0", model.BundleReceived, "libs/common/shared.bin")
	_ = g.db.Do(t.Context(), func() error {
		g.items.placed().Put("libs/app/other.bin", artifactsapi.BundlePut{})
		return nil
	})
	g.sendDelete(t, "app", "1.0")
	g.run(t, false)
	if s := g.outcome(t); s.Status != releasesapi.StatusCompleted {
		t.Fatalf("outcome %+v", s)
	}
	want := []string{"libs/app/1.0/bin", "libs/app/1.0", "libs/app/1.0/doc"}
	if !slices.Equal(g.items.pruned, want) {
		t.Fatalf("pruned %v, want %v", g.items.pruned, want)
	}
	if !g.has(t, "libs/common/shared.bin") || !g.has(t, "libs/app/other.bin") || g.has(t, "libs/top.bin") {
		t.Fatalf("files after the delete: %v", g.items.files(t))
	}
}

// A folder BundleItems will not remove fails the job, with the file
// removals rolled back.
func TestUnitReceiveDeletePruneFailure(t *testing.T) {
	g := newRig(t, "libs")
	g.hold(t, "app", "1.0", model.BundleReceived, "libs/app/a.bin")
	g.items.fail["libs/app/"] = fmt.Errorf("%w: refused", kernel.ErrConflict)
	g.sendDelete(t, "app", "1.0")
	g.run(t, false)
	s := g.outcome(t)
	if s.Status != releasesapi.StatusFailed || s.GeneralError != releasesapi.GeneralRemoval ||
		len(s.FileErrors) != 1 || s.FileErrors[0] != "libs/app: store: conflict: refused" {
		t.Fatalf("outcome %+v", s)
	}
	if !g.has(t, "libs/app/a.bin") {
		t.Fatal("the file removal was not rolled back")
	}
}

// A version the edge does not hold completes without change.
func TestUnitReceiveDeleteAbsentVersion(t *testing.T) {
	g := newRig(t, "libs")
	g.hold(t, "lib", "2.0", model.BundleReceived, "libs/b.bin")
	g.sendDelete(t, "app", "1.0")
	g.run(t, false)
	if s := g.outcome(t); s.Status != releasesapi.StatusCompleted || s.TotalFiles != 0 {
		t.Fatalf("outcome %+v", s)
	}
	if !g.has(t, "libs/b.bin") {
		t.Fatal("another version's file removed")
	}
}

// Refusals: a version this edge created, and a file BundleItems will not
// remove, fail the job with every removal rolled back; a store failure is
// retried, and its final attempt fails the job.
func TestUnitReceiveDeleteRefusals(t *testing.T) {
	t.Run("source version", func(t *testing.T) {
		g := newRig(t, "libs")
		g.hold(t, "app", "1.0", model.BundleSource, "libs/a.bin")
		g.sendDelete(t, "app", "1.0")
		g.run(t, false)
		s := g.outcome(t)
		if s.Status != releasesapi.StatusFailed || s.GeneralError != fmt.Sprintf(releasesapi.GeneralNotReceived, "app", "1.0") {
			t.Fatalf("outcome %+v", s)
		}
		if !g.has(t, "libs/a.bin") || g.staged(t) {
			t.Fatal("the source version's file removed, or staging kept")
		}
	})
	t.Run("items refusal", func(t *testing.T) {
		g := newRig(t, "libs")
		g.hold(t, "app", "1.0", model.BundleReceived, "libs/a.bin", "libs/b.bin")
		g.items.fail["libs/b.bin"] = fmt.Errorf("%w: a folder is in the way", kernel.ErrConflict)
		g.sendDelete(t, "app", "1.0")
		g.run(t, false)
		s := g.outcome(t)
		if s.Status != releasesapi.StatusFailed || s.GeneralError != releasesapi.GeneralRemoval ||
			len(s.FileErrors) != 1 || s.FileErrors[0] != "libs/b.bin: store: conflict: a folder is in the way" {
			t.Fatalf("outcome %+v", s)
		}
		if !g.has(t, "libs/a.bin") {
			t.Fatal("a removal was not rolled back")
		}
		if _, err := g.r.Store.Bundles().Get(t.Context(), "app", "1.0"); err != nil {
			t.Fatalf("version removed: %v", err)
		}
	})
	t.Run("store failure", func(t *testing.T) {
		g := newRig(t, "libs")
		g.hold(t, "app", "1.0", model.BundleReceived, "libs/a.bin")
		g.items.fail["libs/a.bin"] = fmt.Errorf("%w: database gone", kernel.ErrStore)
		g.sendDelete(t, "app", "1.0")
		items := g.work.take(t)
		if len(items) != 1 {
			t.Fatalf("queued %d", len(items))
		}
		if err := g.r.Run(t.Context(), items[0]); !errors.Is(err, kernel.ErrStore) {
			t.Fatalf("a retried attempt: %v", err)
		}
		final := items[0]
		final.FinalAttempt = true
		if err := g.r.Run(t.Context(), final); err != nil {
			t.Fatal(err)
		}
		if s := g.outcome(t); s.Status != releasesapi.StatusFailed || s.GeneralError != releasesapi.GeneralRemoval {
			t.Fatalf("outcome %+v", s)
		}
	})
	t.Run("entry without a version", func(t *testing.T) {
		g := newRig(t, "libs")
		err := g.r.Apply(t.Context(), origin, stream, entry(t, releasesapi.EntryDelete,
			releasesapi.DeleteEntry{V: releasesapi.PayloadVersion, Name: "app"}), true)
		if !errors.Is(err, kernel.ErrInvalid) {
			t.Fatalf("Apply = %v", err)
		}
		err = g.r.Apply(t.Context(), origin, stream,
			releasesapi.Entry{Type: releasesapi.EntryDelete, Payload: []byte("{")}, true)
		if !errors.Is(err, kernel.ErrInvalid) {
			t.Fatalf("Apply of a payload that is not JSON = %v", err)
		}
	})
	t.Run("aborted", func(t *testing.T) {
		g := newRig(t, "libs")
		g.hold(t, "app", "1.0", model.BundleReceived, "libs/a.bin")
		g.apply(t, entry(t, releasesapi.EntryDelete, releasesapi.DeleteEntry{
			V: releasesapi.PayloadVersion, TrackerID: 7, Name: "app", Version: "1.0",
		}), true)
		g.apply(t, entry(t, releasesapi.EntryAbort, releasesapi.AbortEntry{V: releasesapi.PayloadVersion}), true)
		if s := g.outcome(t); s.Status != releasesapi.StatusFailed || s.GeneralError != releasesapi.GeneralAborted {
			t.Fatalf("outcome %+v", s)
		}
		if !g.has(t, "libs/a.bin") {
			t.Fatal("an aborted delete removed a file")
		}
	})
}

// A remote delete removes the received version's export archive once the
// version's record is gone, as every version delete does; another
// version's archive stays.
func TestUnitReceiveDeleteRemovesTheExportArchive(t *testing.T) {
	g := newRig(t, "libs")
	dir := t.TempDir()
	g.r.ExportArchive = func(name, version string) string { return filepath.Join(dir, name+"-"+version+".zip") }
	g.hold(t, "app", "1.0", model.BundleReceived, "libs/a.bin")
	g.hold(t, "app", "2.0", model.BundleReceived, "libs/b.bin")
	for _, v := range []string{"1.0", "2.0"} {
		if err := os.WriteFile(filepath.Join(dir, "app-"+v+".zip"), []byte("zip"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	g.sendDelete(t, "app", "1.0")
	if n := g.run(t, false); n != 1 {
		t.Fatalf("ran %d completions", n)
	}
	if _, err := os.Stat(filepath.Join(dir, "app-1.0.zip")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the removed version's archive stayed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "app-2.0.zip")); err != nil {
		t.Fatalf("another version's archive went: %v", err)
	}
}
