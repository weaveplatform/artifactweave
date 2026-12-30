package trash_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/item"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/trash"
)

// stray attaches a document to the path subject of c, which holds no
// file: what an overwrite that kept the evidence leaves when the next
// write does not name that path. tag tells one such document of a path
// from another. It returns the document's path.
func (w *world) stray(t *testing.T, c repo.Config, subject, tag string) string {
	t.Helper()
	doc := artapi.EvidenceSubjectFolder(subject) + "/" + sha("gone") + "/slsa-" + tag + ".json"
	if err := w.items.PutEvidence(context.Background(), c, artapi.EvidenceFile{
		Path: doc, Content: []byte(evidenceBody(c, doc)), CreatedBy: "server",
		Properties: map[string][]string{artapi.EvidenceSubjectProperty: {subject}, "evidence.verdict": {verdict}},
	}); err != nil {
		t.Fatal(err)
	}
	return doc
}

// about is doc, a document about the path from, as it lies when it is
// about the path to.
func about(doc, from, to string) string {
	return artapi.EvidenceSubjectFolder(to) + strings.TrimPrefix(doc, artapi.EvidenceSubjectFolder(from))
}

// TestUnitRestoreTakesStrays: a restored folder brings back the evidence
// its delete trashed about paths below it that held no file, in the
// folder's transaction and as evidence about the same path below the
// place the folder lands. Of two deletes it returns the strays of the one
// whose folder it restores; evidence of a file the same delete trashed
// stays with that file; and evidence about a path in the root, which has
// no folder entry, stays in the trash can.
func TestUnitRestoreTakesStrays(t *testing.T) {
	ctx := context.Background()
	t.Run("to its own path", func(t *testing.T) {
		w := newWorld(t)
		w.trash.Batch = 1
		e := w.evidenced(t, w.libs, "app/1/a.jar", "one", "1")
		below := []string{w.stray(t, w.libs, "app/1/gone.jar", "1"), w.stray(t, w.libs, "app/1/sub/gone.jar", "1")}
		sibling := w.stray(t, w.libs, "app/10/gone.jar", "1")
		w.remove(t, w.libs, "app/1")
		if got := w.files(w.libs, below...); len(got) != 0 {
			t.Fatalf("the folder's delete left %q", got)
		}
		n, err := w.trash.Restore(ctx, "libs", "app/1", trash.Destination{Repo: w.libs}, "bob", nil)
		if err != nil || n != 2 {
			t.Fatalf("restored %d, %v; want the folder and its file", n, err)
		}
		if got := w.files(w.libs, append(e.files(), below...)...); len(got) != 5 {
			t.Errorf("the restore brought back %q, want the file's three and the two about paths without a file", got)
		}
		if got := w.subject(t, w.libs, below[1]); !slices.Equal(got, []string{"app/1/sub/gone.jar"}) {
			t.Errorf("the restored document names %q", got)
		}
		for _, f := range below {
			if n := w.refs(t, sha(evidenceBody(w.libs, f))); n != 1 {
				t.Errorf("%s holds %d references after the restore, want 1", f, n)
			}
		}
		if got := w.trashed(t); len(got) != 0 {
			t.Errorf("the trash can still holds %q", got)
		}
		if got := w.files(w.libs, sibling); len(got) != 1 {
			t.Error("the evidence about a sibling's path is gone")
		}
	})
	t.Run("to another repository and path", func(t *testing.T) {
		w := newWorld(t)
		w.deploy(t, w.libs, "app/1/a.jar", "one", nil)
		gone := w.stray(t, w.libs, "app/1/sub/gone.jar", "1")
		w.remove(t, w.libs, "app/1")
		n, err := w.trash.Restore(ctx, "libs", "app/1", trash.Destination{Repo: w.other, Path: "back/1"}, "bob", nil)
		if err != nil || n != 2 {
			t.Fatalf("restored %d, %v", n, err)
		}
		if !w.exists(w.other, "back/1/a.jar") {
			t.Fatal("the file did not land at back/1/a.jar")
		}
		landed := about(gone, "app/1/sub/gone.jar", "back/1/sub/gone.jar")
		if got := w.files(w.other, landed); len(got) != 1 {
			t.Fatalf("the document did not land at %s", landed)
		}
		if got := w.subject(t, w.other, landed); !slices.Equal(got, []string{"back/1/sub/gone.jar"}) {
			t.Errorf("the restored document names %q, want the path below the folder's new place", got)
		}
		if got := w.files(w.libs, gone); len(got) != 0 {
			t.Error("the restore also wrote the document to the original repository")
		}
		if got := w.trashed(t); len(got) != 0 {
			t.Errorf("the trash can still holds %q", got)
		}
	})
	t.Run("only the strays of the folder's delete", func(t *testing.T) {
		w := newWorld(t)
		w.deploy(t, w.libs, "app/1/a.jar", "one", nil)
		first := w.stray(t, w.libs, "app/1/gone.jar", "1")
		w.remove(t, w.libs, "app/1")
		w.clock = w.clock.Add(time.Hour)
		w.deploy(t, w.libs, "app/1/a.jar", "one", nil)
		second := w.stray(t, w.libs, "app/1/gone.jar", "2")
		w.remove(t, w.libs, "app/1")
		n, err := w.trash.Restore(ctx, "libs", "app/1", trash.Destination{Repo: w.libs}, "bob", nil)
		if err != nil || n != 2 {
			t.Fatalf("restored %d, %v", n, err)
		}
		if got := w.files(w.libs, first, second); !slices.Equal(got, []string{second}) {
			t.Errorf("the restore brought back %q, want the newest delete's %q", got, second)
		}
		want := []string{"app/1", "app/1/a.jar", first}
		slices.Sort(want)
		if got := w.trashed(t); !slices.Equal(got, want) {
			t.Errorf("the trash can holds %q, want the earlier delete's %q", got, want)
		}
	})
	t.Run("evidence of a trashed file stays with it", func(t *testing.T) {
		w := newWorld(t)
		e := w.evidenced(t, w.libs, "app/1/a.jar", "one", "1")
		w.remove(t, w.libs, "app/1")
		w.clock = w.clock.Add(time.Hour)
		// The path is written again and deleted alone: the newest entry of
		// the file is not the one the folder's delete made.
		w.deploy(t, w.libs, "app/1/a.jar", "two", nil)
		w.remove(t, w.libs, "app/1/a.jar")
		n, err := w.trash.Restore(ctx, "libs", "app/1", trash.Destination{Repo: w.libs}, "bob", nil)
		if err != nil || n != 2 {
			t.Fatalf("restored %d, %v", n, err)
		}
		if got := w.files(w.libs, e.files()...); len(got) != 0 {
			t.Errorf("the restore brought back %q, the evidence of a file it did not restore", got)
		}
		want := append([]string{"app/1/a.jar"}, e.files()...)
		slices.Sort(want)
		if got := w.trashed(t); !slices.Equal(got, want) {
			t.Errorf("the trash can holds %q, want the earlier file and its evidence %q", got, want)
		}
	})
	t.Run("a path in the root", func(t *testing.T) {
		w := newWorld(t)
		w.deploy(t, w.libs, "app/a.jar", "one", nil)
		top := w.stray(t, w.libs, "gone.jar", "1")
		w.remove(t, w.libs, "")
		n, err := w.trash.Restore(ctx, "libs", "", trash.Destination{Repo: w.libs}, "bob", nil)
		if err != nil || n != 2 {
			t.Fatalf("restored %d, %v", n, err)
		}
		if got := w.trashed(t); !slices.Equal(got, []string{top}) {
			t.Errorf("the trash can holds %q, want the document about a path in the root", got)
		}
	})
	t.Run("other evidence in the way", func(t *testing.T) {
		w := newWorld(t)
		w.deploy(t, w.libs, "app/1/a.jar", "one", nil)
		gone := w.stray(t, w.libs, "app/1/gone.jar", "1")
		w.remove(t, w.libs, "app/1")
		if err := w.items.PutEvidence(ctx, w.libs, artapi.EvidenceFile{Path: gone, Content: []byte("another"), CreatedBy: "server"}); err != nil {
			t.Fatal(err)
		}
		_, err := w.trash.Restore(ctx, "libs", "app/1", trash.Destination{Repo: w.libs}, "bob", nil)
		if !errors.Is(err, item.ErrConflict) {
			t.Fatalf("a restore onto another document: %v, want a conflict", err)
		}
		if w.exists(w.libs, "app/1") || len(w.trashed(t)) != 3 {
			t.Errorf("the failed restore brought the folder back without its evidence; trash %q", w.trashed(t))
		}
	})
	t.Run("store faults", func(t *testing.T) {
		for name, fail := range map[string]func() func(op, what string) bool{
			"the trashed evidence": func() func(string, string) bool {
				lists := 0
				return func(op, what string) bool {
					if op == "list" && what == artapi.EvidenceFolder {
						lists++
					}
					// The first asks whether any evidence is trashed.
					return op == "list" && what == artapi.EvidenceFolder && lists == 2
				}
			},
			"whether the delete trashed a file there": func() func(string, string) bool {
				return func(op, what string) bool { return op == "find" && what == "app/1/gone.jar" }
			},
			"dropping the document's entry": func() func(string, string) bool {
				return func(op, what string) bool { return op == "drop" && what == "2" }
			},
		} {
			w := newWorld(t)
			w.deploy(t, w.libs, "app/1/a.jar", "one", nil)
			w.stray(t, w.libs, "app/1/gone.jar", "1")
			w.remove(t, w.libs, "app/1")
			drops := 0
			svc := w.over(probing{Store: w.db, fail: fail(), drops: &drops})
			_, err := svc.Restore(ctx, "libs", "app/1", trash.Destination{Repo: w.libs}, "bob", nil)
			if !errors.Is(err, errBoom) {
				t.Errorf("%s: %v, want the store's fault", name, err)
			}
			if w.exists(w.libs, "app/1") || len(w.trashed(t)) != 3 {
				t.Errorf("%s: the failed restore left the folder %v and the trash %q", name, w.exists(w.libs, "app/1"), w.trashed(t))
			}
		}
	})
}

// TestUnitCleanTakesStrays: a clean of a folder purges the trashed
// evidence about paths below it that no trashed file names, with the
// folder's files and their evidence, releases its content, and leaves
// what is about a sibling's path.
func TestUnitCleanTakesStrays(t *testing.T) {
	ctx := context.Background()
	fill := func(t *testing.T, w *world) (gone string, kept []string) {
		t.Helper()
		w.evidenced(t, w.libs, "app/1/a.jar", "one", "1")
		gone = w.stray(t, w.libs, "app/1/gone.jar", "1")
		w.remove(t, w.libs, "app/1")
		w.deploy(t, w.libs, "app/10/b.jar", "two", nil)
		kept = []string{"app/10", "app/10/b.jar", w.stray(t, w.libs, "app/10/gone.jar", "1")}
		w.remove(t, w.libs, "app/10")
		slices.Sort(kept)
		return gone, kept
	}
	t.Run("a folder", func(t *testing.T) {
		w := newWorld(t)
		gone, kept := fill(t, w)
		n, err := w.trash.Clean(ctx, "libs", "/app/1/")
		if err != nil || n != 6 {
			t.Fatalf("cleaned %d, %v; want the folder, its file, the file's three evidence files and the one without a file", n, err)
		}
		if n := w.refs(t, sha(evidenceBody(w.libs, gone))); n != 0 {
			t.Errorf("the purged document still holds %d references", n)
		}
		if got := w.trashed(t); !slices.Equal(got, kept) {
			t.Errorf("the trash can holds %q, want %q", got, kept)
		}
	})
	t.Run("a store fault", func(t *testing.T) {
		w := newWorld(t)
		fill(t, w)
		lists := 0
		svc := w.over(probing{Store: w.db, fail: func(op, what string) bool {
			if op == "list" && what == artapi.EvidenceFolder {
				lists++
			}
			return op == "list" && what == artapi.EvidenceFolder && lists == 2
		}})
		if _, err := svc.Clean(ctx, "libs", "app/1"); !errors.Is(err, errBoom) {
			t.Fatalf("the clean answered %v, want the store's fault", err)
		}
		if got := w.trashed(t); len(got) != 9 {
			t.Errorf("the failed clean left %q", got)
		}
	})
}
