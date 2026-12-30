package trash_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/format"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/item"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/trash"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/settings"
)

func sha(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// evidenceOf is the evidence a test attaches to one file: a document and
// an attachment about its content and a document about content the file
// no longer has.
type evidenceOf struct {
	folder, doc, attachment, hidden string
}

func (e evidenceOf) files() []string { return []string{e.doc, e.attachment, e.hidden} }

// below is e's files as they lie below the evidence folder of path.
func (e evidenceOf) below(path string) evidenceOf {
	to := artapi.EvidenceSubjectFolder(path)
	move := func(p string) string { return to + strings.TrimPrefix(p, e.folder) }
	return evidenceOf{folder: to, doc: move(e.doc), attachment: move(e.attachment), hidden: move(e.hidden)}
}

const verdict = `{"signature":"valid"}`

// evidenced deploys body at p of c with evidence attached as the evidence
// module attaches it. tag tells the evidence of one deploy of a path from
// that of another; each file's content names its repository, path and tag,
// so each has a blob of its own.
func (w *world) evidenced(t *testing.T, c repo.Config, p, body, tag string) evidenceOf {
	t.Helper()
	w.deploy(t, c, p, body, nil)
	folder := artapi.EvidenceSubjectFolder(p)
	current := folder + "/" + sha(body)
	e := evidenceOf{
		folder: folder, doc: current + "/slsa-" + tag + ".json", attachment: current + "/attachments/report-" + tag + ".pdf",
		hidden: folder + "/" + sha("earlier "+body) + "/slsa-" + tag + ".json",
	}
	for _, f := range e.files() {
		props := map[string][]string{artapi.EvidenceSubjectProperty: {p}}
		if strings.HasSuffix(f, ".json") {
			props["evidence.verdict"] = []string{verdict}
		}
		if err := w.items.PutEvidence(context.Background(), c, artapi.EvidenceFile{
			Path: f, Content: []byte(evidenceBody(c, f)), CreatedBy: "server", Properties: props,
		}); err != nil {
			t.Fatal(err)
		}
	}
	return e
}

func evidenceBody(c repo.Config, p string) string { return c.Key + ":" + p }

// files lists which of paths are files of c.
func (w *world) files(c repo.Config, paths ...string) []string {
	var out []string
	for _, p := range paths {
		if it, err := w.db.Items().Get(context.Background(), c.Key, false, p); err == nil && !it.Folder {
			out = append(out, p)
		}
	}
	return out
}

// trashed lists the original paths in the trash can of every repository,
// sorted.
func (w *world) trashed(t *testing.T) []string {
	t.Helper()
	entries, err := w.trash.Entries(context.Background(), "", "")
	if err != nil {
		t.Fatal(err)
	}
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.Record.Item.FullPath())
	}
	slices.Sort(out)
	return out
}

func (w *world) subject(t *testing.T, c repo.Config, p string) []string {
	t.Helper()
	it, err := w.db.Items().Get(context.Background(), c.Key, false, p)
	if err != nil {
		t.Fatal(err)
	}
	props, err := w.db.Items().Properties(context.Background(), it.ID)
	if err != nil {
		t.Fatal(err)
	}
	return props[artapi.EvidenceSubjectProperty]
}

// probing is a store whose trash fails the calls fail names and counts the
// listings of an evidence path. A listing and a lookup are named by their
// path, a drop by its place among the drops since the store was made.
type probing struct {
	*inmem.Store
	fail  func(op, what string) bool
	lists *int
	drops *int
}

func (p probing) Trash() port.TrashStore { return probingTrash{p.Store.Trash(), p} }

func (p probing) Tx(ctx context.Context, fn func(context.Context) error) error {
	return p.Store.Tx(ctx, fn) //nolint:wrapcheck // test double
}

type probingTrash struct {
	port.TrashStore
	p probing
}

func (t probingTrash) List(ctx context.Context, r, prefix string, pg kernel.Page) ([]model.TrashEntry, string, error) {
	if t.p.lists != nil && artapi.IsEvidencePath(prefix) {
		*t.p.lists++
	}
	if t.p.fail != nil && t.p.fail("list", prefix) {
		return nil, "", errBoom
	}
	return t.TrashStore.List(ctx, r, prefix, pg) //nolint:wrapcheck // test double
}

func (t probingTrash) Find(ctx context.Context, r, p string) ([]model.TrashEntry, error) {
	if t.p.fail != nil && t.p.fail("find", p) {
		return nil, errBoom
	}
	return t.TrashStore.Find(ctx, r, p) //nolint:wrapcheck // test double
}

func (t probingTrash) Delete(ctx context.Context, id int64) error {
	if t.p.drops != nil {
		*t.p.drops++
		if t.p.fail != nil && t.p.fail("drop", strconv.Itoa(*t.p.drops)) {
			return errBoom
		}
	}
	return t.TrashStore.Delete(ctx, id) //nolint:wrapcheck // test double
}

// over returns a trash service over the world's data through st.
func (w *world) over(st probing) *trash.Service {
	return &trash.Service{
		Store: st, Now: func() time.Time { return w.clock }, Batch: 2,
		Items: &item.Service{Store: st, Blobs: w.items.Blobs, Now: func() time.Time { return w.clock }, Formats: ecosystem.For},
	}
}

// TestUnitRestoreTakesEvidence: a restored file brings back the evidence
// its delete trashed with it, hidden evidence and attachments included, in
// the file's transaction, below the folder of the path it lands at and
// naming that path. The count is the file's alone, each content keeps the
// one reference its entry held, and evidence of an earlier delete of the
// same path stays trashed.
func TestUnitRestoreTakesEvidence(t *testing.T) {
	ctx := context.Background()
	t.Run("to its own path", func(t *testing.T) {
		w := newWorld(t)
		e := w.evidenced(t, w.libs, "app/a.jar", "one", "1")
		w.remove(t, w.libs, "app/a.jar")
		if got := w.files(w.libs, e.files()...); len(got) != 0 {
			t.Fatalf("the delete left %q", got)
		}
		n, err := w.trash.Restore(ctx, "libs", "app/a.jar", trash.Destination{Repo: w.libs, Path: "app/a.jar"}, "bob", nil)
		if err != nil || n != 1 {
			t.Fatalf("restored %d, %v; want the file alone counted", n, err)
		}
		if got := w.files(w.libs, e.files()...); len(got) != 3 {
			t.Errorf("the restore brought back %q, want all three evidence files", got)
		}
		for _, f := range e.files() {
			if n := w.refs(t, sha(evidenceBody(w.libs, f))); n != 1 {
				t.Errorf("%s holds %d references after the restore, want 1", f, n)
			}
		}
		if got := w.subject(t, w.libs, e.hidden); !slices.Equal(got, []string{"app/a.jar"}) {
			t.Errorf("the restored hidden document names %q", got)
		}
		if got := w.trashed(t); len(got) != 0 {
			t.Errorf("the trash can still holds %q", got)
		}
	})
	t.Run("to another repository and path", func(t *testing.T) {
		w := newWorld(t)
		e := w.evidenced(t, w.libs, "app/a.jar", "one", "1")
		w.remove(t, w.libs, "app/a.jar")
		n, err := w.trash.Restore(ctx, "libs", "app/a.jar", trash.Destination{Repo: w.other, Path: "lib/b.jar"}, "bob", nil)
		if err != nil || n != 1 {
			t.Fatalf("restored %d, %v", n, err)
		}
		to := e.below("lib/b.jar")
		if got := w.files(w.other, to.files()...); len(got) != 3 {
			t.Fatalf("the restore brought %q to the other repository, want all three", got)
		}
		if got := w.subject(t, w.other, to.doc); !slices.Equal(got, []string{"lib/b.jar"}) {
			t.Errorf("the restored document names %q, want the path its file landed at", got)
		}
		if got := w.files(w.libs, e.files()...); len(got) != 0 {
			t.Errorf("the restore also wrote %q to the original repository", got)
		}
		if n := w.refs(t, sha(evidenceBody(w.libs, e.doc))); n != 1 {
			t.Errorf("the document holds %d references, want 1", n)
		}
	})
	t.Run("a folder, one file a transaction", func(t *testing.T) {
		w := newWorld(t)
		w.trash.Batch = 1
		var all []string
		for _, p := range []string{"app/a.jar", "app/b.jar", "app/sub/c.jar"} {
			all = append(all, w.evidenced(t, w.libs, p, "content of "+p, "1").files()...)
		}
		w.remove(t, w.libs, "app")
		n, err := w.trash.Restore(ctx, "libs", "app", trash.Destination{Repo: w.libs}, "bob", nil)
		if err != nil || n != 5 {
			t.Fatalf("restored %d, %v; want two folders and three files", n, err)
		}
		if got := w.files(w.libs, all...); len(got) != len(all) {
			t.Errorf("the restore brought back %d of %d evidence files", len(got), len(all))
		}
		if got := w.trashed(t); len(got) != 0 {
			t.Errorf("the trash can still holds %q", got)
		}
	})
	t.Run("only the evidence of the delete restored", func(t *testing.T) {
		w := newWorld(t)
		first := w.evidenced(t, w.libs, "app/a.jar", "one", "1")
		w.remove(t, w.libs, "app/a.jar")
		w.clock = w.clock.Add(time.Hour)
		second := w.evidenced(t, w.libs, "app/a.jar", "one", "2")
		w.remove(t, w.libs, "app/a.jar")
		n, err := w.trash.Restore(ctx, "libs", "app/a.jar", trash.Destination{Repo: w.libs, Path: "app/a.jar"}, "bob", nil)
		if err != nil || n != 1 {
			t.Fatalf("restored %d, %v", n, err)
		}
		if got := w.files(w.libs, append(first.files(), second.files()...)...); !slices.Equal(got, second.files()) {
			t.Errorf("the restore brought back %q, want the newest delete's %q", got, second.files())
		}
		want := append([]string{"app/a.jar"}, first.files()...)
		slices.Sort(want)
		if got := w.trashed(t); !slices.Equal(got, want) {
			t.Errorf("the trash can holds %q, want the earlier delete's %q", got, want)
		}
	})
	t.Run("the whole repository", func(t *testing.T) {
		w := newWorld(t)
		e := w.evidenced(t, w.libs, "app/a.jar", "one", "1")
		w.remove(t, w.libs, "app")
		n, err := w.trash.Restore(ctx, "libs", "", trash.Destination{Repo: w.libs}, "bob", nil)
		if err != nil || n != 2 {
			t.Fatalf("restored %d, %v; want the folder and the file, no evidence counted", n, err)
		}
		if got := w.files(w.libs, e.files()...); len(got) != 3 {
			t.Errorf("the restore brought back %q", got)
		}
	})
	t.Run("naming the evidence folder", func(t *testing.T) {
		w := newWorld(t)
		e := w.evidenced(t, w.libs, "app/a.jar", "one", "1")
		w.remove(t, w.libs, "app/a.jar")
		for _, from := range []string{artapi.EvidenceFolder, e.folder, "/" + e.doc} {
			_, err := w.trash.Restore(ctx, "libs", from, trash.Destination{Repo: w.libs, Path: from}, "bob", nil)
			var refused *format.RejectionError
			if !errors.As(err, &refused) || refused.Status != http.StatusForbidden {
				t.Errorf("a restore of %s: %v, want the folder's refusal", from, err)
			}
		}
		if got := w.trashed(t); len(got) != 4 {
			t.Errorf("the refused restores left %q", got)
		}
	})
	t.Run("other evidence in the way", func(t *testing.T) {
		w := newWorld(t)
		e := w.evidenced(t, w.libs, "app/a.jar", "one", "1")
		w.remove(t, w.libs, "app/a.jar")
		if err := w.items.PutEvidence(ctx, w.libs, artapi.EvidenceFile{Path: e.doc, Content: []byte("another"), CreatedBy: "server"}); err != nil {
			t.Fatal(err)
		}
		_, err := w.trash.Restore(ctx, "libs", "app/a.jar", trash.Destination{Repo: w.libs, Path: "app/a.jar"}, "bob", nil)
		if !errors.Is(err, item.ErrConflict) {
			t.Fatalf("a restore onto another document: %v, want a conflict", err)
		}
		if w.exists(w.libs, "app/a.jar") || len(w.trashed(t)) != 4 {
			t.Errorf("the failed restore brought the file back without its evidence; trash %q", w.trashed(t))
		}
	})
	t.Run("store faults", func(t *testing.T) {
		for name, fail := range map[string]func(op, what string) bool{
			"whether evidence is trashed": func(op, what string) bool { return op == "list" && what == artapi.EvidenceFolder },
			"the file's evidence":         func(op, what string) bool { return op == "list" && what == artapi.EvidenceSubjectFolder("app/a.jar") },
			"dropping an evidence entry":  func(op, what string) bool { return op == "drop" && what == "2" },
		} {
			w := newWorld(t)
			w.evidenced(t, w.libs, "app/a.jar", "one", "1")
			w.remove(t, w.libs, "app/a.jar")
			drops := 0
			svc := w.over(probing{Store: w.db, fail: fail, drops: &drops})
			_, err := svc.Restore(ctx, "libs", "app/a.jar", trash.Destination{Repo: w.libs, Path: "app/a.jar"}, "bob", nil)
			if !errors.Is(err, errBoom) {
				t.Errorf("%s: %v, want the store's fault", name, err)
			}
			if w.exists(w.libs, "app/a.jar") || len(w.trashed(t)) != 4 {
				t.Errorf("%s: the failed restore left the file %v and the trash %q", name, w.exists(w.libs, "app/a.jar"), w.trashed(t))
			}
		}
	})
}

// TestUnitPurgeTakesEvidence: a purge drops a file and the evidence its
// delete trashed with it in one transaction and releases every reference,
// whichever of them the purge came upon first; the authority to purge is
// asked about the file. A clean of a path leaves evidence whose file is
// still trashed elsewhere, and purges evidence that has no file left.
func TestUnitPurgeTakesEvidence(t *testing.T) {
	ctx := context.Background()
	released := func(t *testing.T, w *world, e evidenceOf, want int64) {
		t.Helper()
		for _, f := range e.files() {
			if n := w.refs(t, sha(evidenceBody(w.libs, f))); n != want {
				t.Errorf("%s holds %d references, want %d", f, n, want)
			}
		}
	}
	// leads records what each batch's authority was asked about.
	leads := func(w *world) *[][]string {
		var asked [][]string
		w.trash.AuthorizeBatch = func(_ context.Context, entries []model.TrashEntry) error {
			var batch []string
			for _, e := range entries {
				batch = append(batch, e.Record.Item.FullPath())
			}
			asked = append(asked, batch)
			return nil
		}
		return &asked
	}
	t.Run("clean of the file", func(t *testing.T) {
		w := newWorld(t)
		e := w.evidenced(t, w.libs, "app/a.jar", "one", "1")
		kept := w.evidenced(t, w.libs, "app/b.jar", "two", "1")
		w.remove(t, w.libs, "app/a.jar")
		w.remove(t, w.libs, "app/b.jar")
		asked := leads(w)
		n, err := w.trash.Clean(ctx, "libs", "app/a.jar")
		if err != nil || n != 4 {
			t.Fatalf("cleaned %d, %v; want the file and its three evidence files", n, err)
		}
		released(t, w, e, 0)
		released(t, w, kept, 1)
		if !slices.EqualFunc(*asked, [][]string{{"app/a.jar"}}, slices.Equal[[]string]) {
			t.Errorf("the purge asked authority over %q, want the file alone", *asked)
		}
		want := append([]string{"app/b.jar"}, kept.files()...)
		slices.Sort(want)
		if got := w.trashed(t); !slices.Equal(got, want) {
			t.Errorf("the trash can holds %q, want %q", got, want)
		}
	})
	t.Run("clean of the evidence folder", func(t *testing.T) {
		w := newWorld(t)
		e := w.evidenced(t, w.libs, "app/a.jar", "one", "1")
		w.remove(t, w.libs, "app/a.jar")
		n, err := w.trash.Clean(ctx, "libs", artapi.EvidenceFolder)
		if err != nil || n != 0 {
			t.Fatalf("cleaned %d, %v; want nothing while the file is trashed", n, err)
		}
		released(t, w, e, 1)
		// With its file's entry gone the evidence has nothing to return
		// with, and the clean takes it.
		subject, err := w.db.Trash().Find(ctx, "libs", "app/a.jar")
		if err != nil || len(subject) != 1 {
			t.Fatalf("the file's entry: %v, %v", subject, err)
		}
		if err := w.db.Trash().Delete(ctx, subject[0].ID); err != nil {
			t.Fatal(err)
		}
		if n, err = w.trash.Clean(ctx, "libs", artapi.EvidenceFolder); err != nil || n != 3 {
			t.Fatalf("cleaned %d, %v; want the three files left without a subject", n, err)
		}
		released(t, w, e, 0)
	})
	t.Run("empty", func(t *testing.T) {
		w := newWorld(t)
		var all []evidenceOf
		for _, p := range []string{"app/a.jar", "app/b.jar", "zed/c.jar"} {
			all = append(all, w.evidenced(t, w.libs, p, "content of "+p, "1"))
			w.remove(t, w.libs, p)
		}
		// Evidence that only claims a file: its property names one that
		// does not hash to its folder, so it is purged on its own.
		if _, err := w.db.Trash().Add(ctx, model.TrashEntry{
			Record: model.TrashRecord{
				Item:       model.Item{RepoKey: "libs", Path: ".evidence/zz", Name: "claim.json"},
				Properties: model.Properties{artapi.EvidenceSubjectProperty: {"app/a.jar"}},
			},
			DeletedAt: w.clock, DeletedBy: "alice",
		}); err != nil {
			t.Fatal(err)
		}
		asked := leads(w)
		n, err := w.trash.Empty(ctx)
		if err != nil || n != 13 {
			t.Fatalf("emptied %d, %v; want three files, nine evidence files and the claim", n, err)
		}
		for _, e := range all {
			released(t, w, e, 0)
		}
		for _, batch := range *asked {
			for _, p := range batch {
				if artapi.IsEvidencePath(p) && p != ".evidence/zz/claim.json" {
					t.Errorf("the purge asked authority over the evidence file %s", p)
				}
			}
		}
		if got := w.trashed(t); len(got) != 0 {
			t.Errorf("the trash can still holds %q", got)
		}
	})
	t.Run("expiry", func(t *testing.T) {
		w := newWorld(t)
		old := w.evidenced(t, w.libs, "app/a.jar", "one", "1")
		w.remove(t, w.libs, "app/a.jar")
		w.clock = w.clock.Add(48 * time.Hour)
		fresh := w.evidenced(t, w.libs, "app/b.jar", "two", "1")
		w.remove(t, w.libs, "app/b.jar")
		if err := w.db.Settings().Put(ctx, settings.SettingTrashcan, model.TrashcanSettings{Enabled: true, RetentionDays: 1}); err != nil {
			t.Fatal(err)
		}
		w.clock = w.clock.Add(time.Hour)
		n, err := w.trash.PurgeExpired(ctx)
		if err != nil || n != 4 {
			t.Fatalf("expired %d, %v; want the old file and its three evidence files", n, err)
		}
		released(t, w, old, 0)
		released(t, w, fresh, 1)
		want := append([]string{"app/b.jar"}, fresh.files()...)
		slices.Sort(want)
		if got := w.trashed(t); !slices.Equal(got, want) {
			t.Errorf("the trash can holds %q, want %q", got, want)
		}
	})
	t.Run("store faults", func(t *testing.T) {
		folder := artapi.EvidenceSubjectFolder("app/a.jar")
		for name, tc := range map[string]struct {
			fail func(op, what string) bool
			run  func(*trash.Service) error
		}{
			"clean: whether evidence is trashed": {
				func(op, what string) bool { return op == "list" && what == artapi.EvidenceFolder },
				func(s *trash.Service) error { _, err := s.Clean(ctx, "libs", "app/a.jar"); return err },
			},
			"clean: the file's evidence": {
				func(op, what string) bool { return op == "list" && what == folder },
				func(s *trash.Service) error { _, err := s.Clean(ctx, "libs", "app/a.jar"); return err },
			},
			"empty: whether evidence is trashed": {
				func(op, what string) bool { return op == "list" && what == artapi.EvidenceFolder },
				func(s *trash.Service) error { _, err := s.Empty(ctx); return err },
			},
			"empty: the evidence's file": {
				func(op, what string) bool { return op == "find" && what == "app/a.jar" },
				func(s *trash.Service) error { _, err := s.Empty(ctx); return err },
			},
			"empty: the pulled file's evidence": {
				func(op, what string) bool { return op == "list" && what == folder },
				func(s *trash.Service) error { _, err := s.Empty(ctx); return err },
			},
			"expiry: whether evidence is trashed": {
				func(op, what string) bool { return op == "list" && what == artapi.EvidenceFolder },
				func(s *trash.Service) error { _, err := s.PurgeExpired(ctx); return err },
			},
		} {
			w := newWorld(t)
			e := w.evidenced(t, w.libs, "app/a.jar", "one", "1")
			w.remove(t, w.libs, "app/a.jar")
			if err := tc.run(w.over(probing{Store: w.db, fail: tc.fail})); !errors.Is(err, errBoom) {
				t.Errorf("%s: %v, want the store's fault", name, err)
			}
			if got := w.trashed(t); len(got) != 4 {
				t.Errorf("%s: the failed purge left %q", name, got)
			}
			released(t, w, e, 1)
		}
	})
}

// TestUnitCompanionsCostOneRead: with no evidence in the trash can a
// restore, a clean, an emptying and an expiry each ask once whether any is
// trashed and look for no file's evidence.
func TestUnitCompanionsCostOneRead(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	lists := 0
	svc := w.over(probing{Store: w.db, lists: &lists})
	fill := func() {
		t.Helper()
		for _, p := range []string{"app/a.jar", "app/b.jar", "app/sub/c.jar"} {
			w.deploy(t, w.libs, p, "content of "+p, nil)
		}
		w.remove(t, w.libs, "app")
	}
	if err := w.db.Settings().Put(ctx, settings.SettingTrashcan, model.TrashcanSettings{Enabled: true, RetentionDays: 1}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		run  func() (int, error)
		want int
	}{
		{"restore", func() (int, error) {
			return svc.Restore(ctx, "libs", "app", trash.Destination{Repo: w.libs}, "bob", nil)
		}, 5},
		{"clean", func() (int, error) { return svc.Clean(ctx, "libs", "app") }, 5},
		{"empty", func() (int, error) { return svc.Empty(ctx) }, 5},
		{"expiry", func() (int, error) {
			w.clock = w.clock.Add(72 * time.Hour)
			return svc.PurgeExpired(ctx)
		}, 5},
	} {
		fill()
		lists = 0
		n, err := tc.run()
		if err != nil || n != tc.want {
			t.Fatalf("%s: %d, %v; want %d", tc.name, n, err, tc.want)
		}
		if lists != 1 {
			t.Errorf("%s listed evidence paths of the trash can %d times, want once", tc.name, lists)
		}
	}
}
