package item

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// cachedEvidence caches body at p of u's remote repository and gives the
// file the evidence w.evidenced gives a local one: a document and an
// attachment about that content, and a document about earlier content.
func cachedEvidence(t *testing.T, w *world, u CacheUpload, p, body string) evidenceOf {
	t.Helper()
	// Mutable, so that a later fetch may bring other content to the path.
	cacheContent(t, w, u, p, model.RemoteMutable, body)
	folder := artapi.EvidenceSubjectFolder(p)
	current := folder + "/" + sums(body).SHA256
	e := evidenceOf{
		folder: folder, doc: current + "/slsa-1-0a0a0a0a.json", attachment: current + "/attachments/report.pdf",
		hidden: folder + "/" + sums("earlier "+body).SHA256 + "/slsa-0-0b0b0b0b.json",
	}
	for _, f := range []artapi.EvidenceFile{
		{Path: e.doc, Properties: map[string][]string{artapi.EvidenceSubjectProperty: {p}, "evidence.verdict": {docVerdict}}},
		{Path: e.attachment, Properties: map[string][]string{artapi.EvidenceSubjectProperty: {p}}},
		{Path: e.hidden, Properties: map[string][]string{artapi.EvidenceSubjectProperty: {p}, "evidence.verdict": {docVerdict}}},
	} {
		f.Content, f.CreatedBy = []byte(f.Path+" of "+u.Repo.Key), "server"
		if err := w.svc.PutEvidence(context.Background(), u.Repo, f); err != nil {
			t.Fatal(err)
		}
	}
	return e
}

// cached lists the files of c's cache, each path with its SHA-256.
func cached(t *testing.T, w *world, c repo.Config) []string {
	t.Helper()
	var out []string
	page := kernel.Page{Limit: kernel.MaxLimit}
	for {
		batch, next, err := w.db.Items().Descendants(context.Background(), c.Key, true, "", page)
		if err != nil {
			t.Fatal(err)
		}
		for _, it := range batch {
			if !it.Folder {
				out = append(out, it.FullPath()+" "+it.Actual.SHA256)
			}
		}
		if next == "" {
			slices.Sort(out)
			return out
		}
		page.After = next
	}
}

// held reports whether c's cache holds every file of e, or none of them;
// it fails the test when it holds only some.
func (e evidenceOf) held(t *testing.T, w *world, c repo.Config) bool {
	t.Helper()
	files := cached(t, w, c)
	n := 0
	for _, p := range []string{e.doc, e.attachment, e.hidden} {
		if slices.Contains(files, p+" "+sums(p+" of "+c.Key).SHA256) {
			n++
		}
	}
	if n != 0 && n != 3 {
		t.Fatalf("the cache holds %d of the 3 evidence files below %s: %q", n, e.folder, files)
	}
	return n == 3
}

// evict removes the cached file at p as the cache does on its own.
func evict(t *testing.T, w *world, c repo.Config, p string) {
	t.Helper()
	if _, err := w.svc.Delete(context.Background(), Target{Repo: c, Cached: true, Path: p, KeepEvidence: true}, "remote-cache-cleanup"); err != nil {
		t.Fatal(err)
	}
	if _, err := w.db.Items().Get(context.Background(), c.Key, true, p); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("the evicted file %s: %v, want none", p, err)
	}
}

// TestUnitCacheKeepsEvidence: what a cache removes on its own takes no
// evidence. The unused clean-up evicts a file and passes its evidence
// files over, though by age they are as unused; a zap, a refetch of other
// content, a format's own removal and its clean-up of files leave the
// evidence where it is too (#2783, LIFE-01b; P23 ruling R16).
func TestUnitCacheKeepsEvidence(t *testing.T) {
	ctx := context.Background()
	w, u := remoteWorld(t)
	hours := 1
	u.Repo.UnusedArtifactsCleanupPeriodHours = &hours
	if err := w.db.Repos().Update(ctx, u.Repo); err != nil {
		t.Fatal(err)
	}
	unused := cachedEvidence(t, w, u, "pkg/unused.bin", "unused")
	refetched := cachedEvidence(t, w, u, "pkg/refetched.bin", "first")
	derived := cachedEvidence(t, w, u, "pkg/derived.xml", "derived")
	cleaned := cachedEvidence(t, w, u, "snap/app-1.jar", "snapshot")
	all := []evidenceOf{unused, refetched, derived, cleaned}
	wantAll := func(step string) {
		t.Helper()
		for _, e := range all {
			if !e.held(t, w, u.Repo) {
				t.Errorf("%s: the evidence below %s is gone", step, e.folder)
			}
		}
	}

	if _, err := w.svc.Zap(ctx, Target{Repo: u.Repo, Cached: true}); err != nil {
		t.Fatal(err)
	}
	wantAll("zap")

	cacheContent(t, w, u, "pkg/refetched.bin", model.RemoteMutable, "second")
	wantAll("a refetch of other content")

	if err := w.svc.underive(ctx, u.Repo, true, "pkg/derived.xml"); err != nil {
		t.Fatal(err)
	}
	if _, err := w.db.Items().Get(ctx, u.Repo.Key, true, "pkg/derived.xml"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("the file its format removed: %v, want none", err)
	}
	wantAll("a format's removal")

	if err := w.svc.removeFiles(ctx, u.Repo, []string{"snap/app-1.jar", "snap/none.jar"}, "cleanup"); err != nil {
		t.Fatal(err)
	}
	if _, err := w.db.Items().Get(ctx, u.Repo.Key, true, "snap"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("the folder the clean-up emptied: %v, want none", err)
	}
	wantAll("a format's clean-up")

	// Two hours on, everything in the cache is unused, and by age so is
	// each evidence file: it has no retrieval entry and no download.
	now := at.Add(2 * time.Hour)
	q := maintenanceQueue(t, w, &now)
	runCleanup(t, q)
	for _, p := range []string{"pkg/unused.bin", "pkg/refetched.bin"} {
		if _, err := w.db.Items().Get(ctx, u.Repo.Key, true, p); !errors.Is(err, kernel.ErrNotFound) {
			t.Errorf("the unused file %s after the clean-up: %v, want none", p, err)
		}
	}
	wantAll("the unused clean-up")
	for _, e := range all {
		for _, p := range []string{e.doc, e.attachment, e.hidden} {
			if n := w.refs(sums(p + " of " + u.Repo.Key).SHA256); n != 1 {
				t.Errorf("the content of %s has %d references, want 1", p, n)
			}
		}
	}
}

// TestUnitCacheDeletionTakesEvidence: a client's deletion of a cached
// file removes its evidence, hidden evidence included, for good; so does
// the deletion of a path whose file the cache evicted, which is the only
// way left to name that evidence, and of a folder with evicted files in
// it. A path that holds nothing and has no evidence stays not found, a
// path that only starts alike keeps its evidence, and in a local
// repository a missing path's evidence is not a delete's to take (#2783,
// LIFE-01b).
func TestUnitCacheDeletionTakesEvidence(t *testing.T) {
	ctx := context.Background()
	w, u := remoteWorld(t)
	read := watchEvents(t, w)
	in := func(p string) Target { return Target{Repo: u.Repo, Cached: true, Path: p} }
	gone := func(step string, e evidenceOf) {
		t.Helper()
		if e.held(t, w, u.Repo) {
			t.Errorf("%s: the evidence below %s is still there", step, e.folder)
		}
		if _, err := w.db.Items().Get(ctx, u.Repo.Key, true, e.folder); !errors.Is(err, kernel.ErrNotFound) {
			t.Errorf("%s: the evidence folder %s: %v, want none", step, e.folder, err)
		}
		for _, p := range []string{e.doc, e.attachment, e.hidden} {
			if n := w.refs(sums(p + " of " + u.Repo.Key).SHA256); n != 0 {
				t.Errorf("%s: the content of %s keeps %d references", step, p, n)
			}
		}
	}

	present := cachedEvidence(t, w, u, "pkg/present.bin", "present")
	before := len(read())
	if _, err := w.svc.Delete(ctx, in("pkg/present.bin"), "alice"); err != nil {
		t.Fatal(err)
	}
	gone("the cached file's deletion", present)
	files, _ := evidenceEvents(t, read()[before:])
	slices.Sort(files)
	want := []string{"remote:" + present.attachment, "remote:" + present.doc, "remote:" + present.hidden}
	slices.Sort(want)
	if !slices.Equal(files, want) {
		t.Errorf("the deletion published evidence files %q, want %q", files, want)
	}
	if entries, _, err := w.db.Trash().List(ctx, u.Repo.Key, "", kernel.Page{Limit: 10}); err != nil || len(entries) != 0 {
		t.Errorf("the deletion trashed %d entries, %v; a cache has no trash can", len(entries), err)
	}

	evicted := cachedEvidence(t, w, u, "pkg/evicted.bin", "evicted")
	evict(t, w, u.Repo, "pkg/evicted.bin")
	if !evicted.held(t, w, u.Repo) {
		t.Fatal("the eviction took the evidence")
	}
	if _, err := w.svc.Delete(ctx, in("pkg/evicted.bin"), "alice"); err != nil {
		t.Fatalf("the deletion of an evicted path: %v", err)
	}
	gone("an evicted path's deletion", evicted)

	// A folder: one file evicted, one present, and evidence about a path
	// below it that the cache never held a file for.
	inside := cachedEvidence(t, w, u, "dir/sub/evicted.bin", "inside")
	evict(t, w, u.Repo, "dir/sub/evicted.bin")
	beside := cachedEvidence(t, w, u, "dir/present.bin", "beside")
	alike := cachedEvidence(t, w, u, "dirx/alike.bin", "alike")
	evict(t, w, u.Repo, "dirx/alike.bin")
	if _, err := w.svc.Delete(ctx, in("dir"), "alice"); err != nil {
		t.Fatal(err)
	}
	gone("a folder's deletion, the evicted file", inside)
	gone("a folder's deletion, the present file", beside)
	if !alike.held(t, w, u.Repo) {
		t.Error("the deletion of dir took the evidence of dirx/alike.bin")
	}

	// A folder path that holds no item: the evidence names paths below it.
	deep := w.stray(u.Repo, "never/deep/file.bin")
	if _, err := w.svc.Delete(ctx, in("never/deep"), "alice"); err != nil {
		t.Fatalf("the deletion of a folder path that holds no item: %v", err)
	}
	if _, err := w.db.Items().Get(ctx, u.Repo.Key, true, deep); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("the evidence about a path below the deleted folder: %v, want none", err)
	}

	// Nothing there and no evidence about it: not found, as before.
	if _, err := w.svc.Delete(ctx, in("never/known.bin"), "alice"); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("the deletion of an unknown path: %v, want kernel.ErrNotFound", err)
	}
	// The cache's own removal of a missing path takes nothing.
	kept := in("dirx/alike.bin")
	kept.KeepEvidence = true
	if _, err := w.svc.Delete(ctx, kept, "remote-cache-cleanup"); err != nil && !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("the cache's removal of an evicted path: %v", err)
	}
	if !alike.held(t, w, u.Repo) {
		t.Error("the cache's removal of an evicted path took its evidence")
	}
	// A local repository: a file's evidence goes with the file, so a
	// missing path is not found and what names it stays.
	local := w.stray(w.loc, "missing.bin")
	if _, err := w.svc.Delete(ctx, Target{Repo: w.loc, Path: "missing.bin"}, "alice"); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("the deletion of a missing path in a local repository: %v, want kernel.ErrNotFound", err)
	}
	if _, ok := w.get(w.loc, local); !ok {
		t.Error("the deletion of a missing path in a local repository took evidence")
	}

	// Each store failure fails the deletion.
	for _, op := range []string{"get", "values", "delete"} {
		w.svc.Store = probed{Store: w.db, fail: func(o, what string) bool {
			switch op {
			case "get":
				return o == "get" && what == artapi.EvidenceFolder
			case "values":
				return o == "values"
			}
			return o == "delete" && strings.HasPrefix(what, artapi.EvidenceFolder+"/")
		}}
		if _, err := w.svc.Delete(ctx, in("dirx/alike.bin"), "alice"); !errors.Is(err, errBoom) {
			t.Errorf("a deletion over a store that fails %s: %v, want the failure", op, err)
		}
	}
	w.svc.Store = w.db
}

// TestUnitCopyFromCacheCarriesEvidence: a copy of a cached file to a
// local repository takes the evidence of the content copied, as a copy
// between local repositories does, and the cache keeps its own (#2783,
// LIFE-01b).
func TestUnitCopyFromCacheCarriesEvidence(t *testing.T) {
	ctx := context.Background()
	w, u := remoteWorld(t)
	e := cachedEvidence(t, w, u, "pkg/app.bin", "app")
	res, err := w.svc.Transfer(ctx, Transfer{
		From: Target{Repo: u.Repo, Cached: true, Path: "pkg/app.bin"}, To: Target{Repo: w.loc, Path: "copied/app.bin"}, By: "alice",
	})
	if err != nil || res.Failed != 0 {
		t.Fatalf("the copy: %+v, %v", res, err)
	}
	to := artapi.EvidenceSubjectFolder("copied/app.bin")
	for _, p := range []string{e.doc, e.attachment} {
		target := to + strings.TrimPrefix(p, e.folder)
		it, ok := w.get(w.loc, target)
		if !ok || it.Actual.SHA256 != sums(p+" of "+u.Repo.Key).SHA256 {
			t.Errorf("the copy's evidence file %s: %+v, present %v", target, it, ok)
			continue
		}
		props, err := w.db.Items().Properties(ctx, it.ID)
		if err != nil || !slices.Equal(props[artapi.EvidenceSubjectProperty], []string{"copied/app.bin"}) {
			t.Errorf("the copy's evidence file %s names %v, %v; want the copy", target, props[artapi.EvidenceSubjectProperty], err)
		}
	}
	// Evidence of content the file no longer holds stays hidden where it is.
	if _, ok := w.get(w.loc, to+strings.TrimPrefix(e.hidden, e.folder)); ok {
		t.Error("the copy took evidence of content the cached file does not hold")
	}
	if !e.held(t, w, u.Repo) {
		t.Error("the copy took the cache's evidence away")
	}
}
