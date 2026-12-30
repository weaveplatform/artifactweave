package item

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
)

// stray attaches a document to the path subject of c, which holds no file,
// as an overwrite that kept the evidence (Target.KeepEvidence) leaves one
// behind when the next push does not write that path. It returns the
// document's path.
func (w *world) stray(c repo.Config, subject string) string {
	w.t.Helper()
	doc := artapi.EvidenceSubjectFolder(subject) + "/" + sums("gone").SHA256 + "/slsa-1-0c0c0c0c.json"
	if err := w.svc.PutEvidence(context.Background(), c, artapi.EvidenceFile{
		Path: doc, Content: []byte(doc + " of " + c.Key), CreatedBy: "server",
		Properties: map[string][]string{artapi.EvidenceSubjectProperty: {subject}, "evidence.verdict": {docVerdict}},
	}); err != nil {
		w.t.Fatal(err)
	}
	return doc
}

// about is doc, a stray document about the path from, as it lies when it
// is about the path to.
func about(doc, from, to string) string {
	return artapi.EvidenceSubjectFolder(to) + strings.TrimPrefix(doc, artapi.EvidenceSubjectFolder(from))
}

// TestAccUnderiveRemovesEvidence: a file its format removes takes its
// evidence along for good, hidden evidence and attachments included: no
// evidence file, trash entry or content reference is left, and each file
// is reported on evidence_file.changed. Another file's evidence stays, and
// a failure leaves the file and its evidence as they were.
func TestAccUnderiveRemovesEvidence(t *testing.T) {
	ctx := t.Context()
	t.Run("the file's evidence goes", func(t *testing.T) {
		w, f := feedWorld(t)
		read := watchEvents(t, w)
		e := w.evidenced(w.loc, "a/meta.xml", "one")
		kept := w.evidenced(w.loc, "a/other.xml", "two")
		f.heard()
		before := len(read())
		if err := w.svc.underive(ctx, w.loc, false, "/a/meta.xml"); err != nil {
			t.Fatal(err)
		}
		if _, ok := w.get(w.loc, "a/meta.xml"); ok {
			t.Fatal("the file is still there")
		}
		if _, ok := w.get(w.loc, e.folder); ok || len(w.holds(w.loc, e.files()...)) != 0 {
			t.Errorf("evidence of the removed file is left: %q", w.tree(w.loc))
		}
		if got := w.holds(w.loc, kept.files()...); len(got) != 3 {
			t.Errorf("another file's evidence went too: %q are left", got)
		}
		if got := w.trashed(); len(got) != 0 {
			t.Errorf("trashed %q, want nothing", got)
		}
		for _, p := range e.files() {
			if n := w.refs(evidenceSHA("libs", p)); n != 0 {
				t.Errorf("%s still holds %d references", p, n)
			}
		}
		files, topics := evidenceEvents(t, read()[before:])
		if want := sorted("libs:", e.files()...); !slices.Equal(files, want) || !slices.Equal(topics, []string{artapi.ArtifactDeleted}) {
			t.Errorf("events: evidence files %q and topics %q, want %q and one artifact.deleted", files, topics, want)
		}
		heard := f.heard()
		for _, want := range []string{"delete " + e.doc, "delete " + e.attachment, "delete " + e.hidden} {
			if !slices.Contains(heard, want) {
				t.Errorf("the feed heard %q, without %q", heard, want)
			}
		}
	})
	t.Run("a failure removes nothing", func(t *testing.T) {
		for name, fail := range map[string]func(op, what string) bool{
			"the folder's root is unreadable":     func(op, what string) bool { return op == "get" && what == artapi.EvidenceFolder },
			"the file's folder cannot be deleted": func(op, what string) bool { return op == "delete" && artapi.IsEvidencePath(what) },
			"the event cannot be staged":          func(op, what string) bool { return op == "event" && what == artapi.EvidenceFileChanged },
		} {
			w := newWorld(t)
			e := w.evidenced(w.loc, "a/meta.xml", "one")
			tree := w.tree(w.loc)
			w.svc.Store = probed{Store: w.db, fail: fail}
			if err := w.svc.underive(ctx, w.loc, false, "a/meta.xml"); !errors.Is(err, errBoom) {
				t.Fatalf("%s: %v, want the store's fault", name, err)
			}
			if got := w.tree(w.loc); !slices.Equal(got, tree) {
				t.Errorf("%s: the repository is now %q, want %q", name, got, tree)
			}
			if n := w.refs(evidenceSHA("libs", e.doc)); n != 1 {
				t.Errorf("%s: the document's content has %d references, want 1", name, n)
			}
		}
	})
}

// TestUnitKeepEvidence: a delete, a purge and a move's source that keep
// the evidence leave every evidence file where it is, with nothing
// trashed, released or reported; the move gives what it moved a copy of
// the evidence of the content moved and no more.
func TestUnitKeepEvidence(t *testing.T) {
	ctx := t.Context()
	for name, remove := range map[string]func(w *world, p string) error{
		"delete": func(w *world, p string) error {
			_, err := w.svc.Delete(ctx, Target{Repo: w.loc, Path: p, KeepEvidence: true}, "alice")
			return err
		},
		"purge": func(w *world, p string) error {
			_, err := w.svc.Purge(ctx, Target{Repo: w.loc, Path: p, KeepEvidence: true})
			return err
		},
	} {
		for _, p := range []string{"app/1/a.jar", "app/1", ""} {
			t.Run(name+" of "+p, func(t *testing.T) {
				w := newWorld(t)
				read := watchEvents(t, w)
				e := w.evidenced(w.loc, "app/1/a.jar", "one")
				gone := w.stray(w.loc, "app/1/gone.jar")
				before := len(read())
				if err := remove(w, p); err != nil {
					t.Fatal(err)
				}
				if _, ok := w.get(w.loc, "app/1/a.jar"); ok {
					t.Fatal("the file is still there")
				}
				if got := w.holds(w.loc, append(e.files(), gone)...); len(got) != 4 {
					t.Errorf("the evidence kept is %q, want all four files", got)
				}
				for _, entry := range w.trashed() {
					if artapi.IsEvidencePath(entry) {
						t.Errorf("%s was trashed", entry)
					}
				}
				if files, _ := evidenceEvents(t, read()[before:]); len(files) != 0 {
					t.Errorf("evidence_file.changed names %q, want nothing", files)
				}
				if n := w.refs(evidenceSHA("libs", e.doc)); n != 1 {
					t.Errorf("the document's content has %d references, want 1", n)
				}
			})
		}
	}
	t.Run("move", func(t *testing.T) {
		w := newWorld(t)
		e := w.evidenced(w.loc, "app/1/a.jar", "one")
		gone := w.stray(w.loc, "app/1/gone.jar")
		res, err := w.svc.Transfer(ctx, Transfer{
			From: Target{Repo: w.loc, Path: "app/1", KeepEvidence: true},
			To:   Target{Repo: w.loc, Path: "lib/1"}, Move: true, FailFast: true, By: "bob",
		})
		if err != nil || res.Failed != 0 || res.Files != 1 {
			t.Fatalf("the move reports %+v, %v", res, err)
		}
		if _, ok := w.get(w.loc, "app/1"); ok {
			t.Fatal("the source folder is still there")
		}
		if got := w.holds(w.loc, append(e.files(), gone)...); len(got) != 4 {
			t.Errorf("the source keeps %q, want all four evidence files", got)
		}
		to := e.below("lib/1/a.jar")
		if got, want := w.holds(w.loc, to.files()...), []string{to.doc, to.attachment}; !slices.Equal(got, want) {
			t.Errorf("the moved file has %q, want the evidence of its content %q", got, want)
		}
		if got := w.propsIn(w.loc, to.doc)[artapi.EvidenceSubjectProperty]; !slices.Equal(got, []string{"lib/1/a.jar"}) {
			t.Errorf("the copied document names %q", got)
		}
		if _, ok := w.get(w.loc, artapi.EvidenceSubjectFolder("lib/1/gone.jar")); ok {
			t.Error("evidence about a path that holds no file moved with a source that keeps its evidence")
		}
		if n := w.refs(evidenceSHA("libs", e.doc)); n != 2 {
			t.Errorf("the document's content has %d references, want the source's and the copy's", n)
		}
	})
}

// TestUnitFolderDeleteTakesEvidenceBelow: a delete of a folder takes the
// evidence that names a path at or below it though no file is there, into
// the trash can with the folder's time and caller or for good, and leaves
// the evidence of a sibling whose name only starts alike. A delete of a
// file takes that file's evidence alone, and one of the whole repository
// takes all of it.
func TestUnitFolderDeleteTakesEvidenceBelow(t *testing.T) {
	ctx := t.Context()
	type set struct {
		e, kept          evidenceOf
		below, elsewhere []string
	}
	fill := func(w *world) set {
		return set{
			e:    w.evidenced(w.loc, "app/1/a.jar", "one"),
			kept: w.evidenced(w.loc, "app/10/b.jar", "two"),
			below: []string{
				w.stray(w.loc, "app/1/gone.jar"), w.stray(w.loc, "app/1/sub/gone.jar"), w.stray(w.loc, "app/1"),
			},
			elsewhere: []string{w.stray(w.loc, "app/10/gone.jar"), w.stray(w.loc, "app/1.jar"), w.stray(w.loc, "app/1-old/x")},
		}
	}
	t.Run("to the trash can", func(t *testing.T) {
		w := newWorld(t)
		read := watchEvents(t, w)
		s := fill(w)
		before := len(read())
		res, err := w.svc.Delete(ctx, Target{Repo: w.loc, Path: "app/1"}, "alice")
		if err != nil || res.Files != 1 {
			t.Fatalf("the delete reports %+v, %v; want the one file", res, err)
		}
		went := append(s.e.files(), s.below...)
		if got := w.holds(w.loc, went...); len(got) != 0 {
			t.Errorf("evidence about paths below the folder is left: %q", got)
		}
		if got := w.holds(w.loc, append(s.kept.files(), s.elsewhere...)...); len(got) != 6 {
			t.Errorf("evidence about other paths went: %q are left of six", got)
		}
		if got, want := w.trashed(), sorted("", append(went, "app/1", "app/1/a.jar")...); !slices.Equal(got, want) {
			t.Errorf("trashed %q, want %q", got, want)
		}
		for _, p := range s.below {
			if n := w.refs(evidenceSHA("libs", p)); n != 1 {
				t.Errorf("the trash entry of %s holds %d references, want 1", p, n)
			}
		}
		files, topics := evidenceEvents(t, read()[before:])
		if want := sorted("libs:", went...); !slices.Equal(files, want) || !slices.Equal(topics, []string{artapi.ArtifactDeleted}) {
			t.Errorf("events: evidence files %q and topics %q, want %q and one artifact.deleted", files, topics, want)
		}
	})
	t.Run("for good", func(t *testing.T) {
		w := newWorld(t)
		s := fill(w)
		if _, err := w.svc.Purge(ctx, Target{Repo: w.loc, Path: "app/1"}); err != nil {
			t.Fatal(err)
		}
		if got := w.holds(w.loc, append(s.e.files(), s.below...)...); len(got) != 0 {
			t.Errorf("evidence about paths below the folder is left: %q", got)
		}
		if got := w.trashed(); len(got) != 0 {
			t.Errorf("trashed %q", got)
		}
		for _, p := range s.below {
			if n := w.refs(evidenceSHA("libs", p)); n != 0 {
				t.Errorf("%s still holds %d references", p, n)
			}
		}
		if got := w.holds(w.loc, append(s.kept.files(), s.elsewhere...)...); len(got) != 6 {
			t.Errorf("evidence about other paths went: %q are left of six", got)
		}
	})
	t.Run("a file takes its own alone", func(t *testing.T) {
		w := newWorld(t)
		s := fill(w)
		if _, err := w.svc.Delete(ctx, Target{Repo: w.loc, Path: "app/1/a.jar"}, "alice"); err != nil {
			t.Fatal(err)
		}
		if got := w.holds(w.loc, s.e.files()...); len(got) != 0 {
			t.Errorf("the file's evidence is left: %q", got)
		}
		if got := w.holds(w.loc, append(s.below, s.elsewhere...)...); len(got) != 6 {
			t.Errorf("a file's delete took evidence about other paths: %q are left of six", got)
		}
	})
	t.Run("the whole repository", func(t *testing.T) {
		w := newWorld(t)
		s := fill(w)
		if _, err := w.svc.Delete(ctx, Target{Repo: w.loc}, "alice"); err != nil {
			t.Fatal(err)
		}
		if got, want := w.tree(w.loc), []string{".evidence/"}; !slices.Equal(got, want) {
			t.Errorf("the root's delete left %q, want %q", got, want)
		}
		all := slices.Concat(s.e.files(), s.kept.files(), s.below, s.elsewhere)
		want := sorted("", append(all, "app", "app/1", "app/1/a.jar", "app/10", "app/10/b.jar")...)
		if got := w.trashed(); !slices.Equal(got, want) {
			t.Errorf("trashed %q, want %q", got, want)
		}
	})
	t.Run("a failure removes nothing", func(t *testing.T) {
		w := newWorld(t)
		fill(w)
		tree := w.tree(w.loc)
		w.svc.Store = probed{Store: w.db, fail: func(op, what string) bool { return op == "values" && what == "app/1" }}
		if _, err := w.svc.Delete(ctx, Target{Repo: w.loc, Path: "app/1"}, "alice"); !errors.Is(err, errBoom) {
			t.Fatalf("the delete answered %v, want the store's fault", err)
		}
		if got := w.tree(w.loc); !slices.Equal(got, tree) {
			t.Errorf("the repository is now %q, want %q", got, tree)
		}
		if got := w.trashed(); len(got) != 0 {
			t.Errorf("the trash can holds %q", got)
		}
	})
}

// TestUnitFolderMoveTakesEvidenceBelow: a move of a folder takes the
// evidence that names a path below it though no file is there, as
// evidence about the same path below the folder's target. A folder that
// partly stays keeps it, and so does a move of a whole repository.
func TestUnitFolderMoveTakesEvidenceBelow(t *testing.T) {
	ctx := t.Context()
	for _, where := range []string{"libs", "other"} {
		t.Run("to "+where, func(t *testing.T) {
			w := newWorld(t)
			read := watchEvents(t, w)
			dst := w.loc
			if where == "other" {
				dst = w.addRepo(repo.Config{Key: "other", Class: repo.Local})
			}
			e := w.evidenced(w.loc, "app/1/a.jar", "one")
			gone := w.stray(w.loc, "app/1/sub/gone.jar")
			sibling := w.stray(w.loc, "app/10/gone.jar")
			before := len(read())
			res, err := w.svc.Transfer(ctx, Transfer{
				From: Target{Repo: w.loc, Path: "app/1"}, To: Target{Repo: dst, Path: "lib/1"}, Move: true, By: "bob",
			})
			if err != nil || res.Failed != 0 || res.Files != 1 {
				t.Fatalf("the move reports %+v, %v", res, err)
			}
			landed := about(gone, "app/1/sub/gone.jar", "lib/1/sub/gone.jar")
			if got := w.holds(dst, landed); len(got) != 1 {
				t.Fatalf("the evidence about a path with no file did not land at %s: %q", landed, w.tree(dst))
			}
			if got := w.propsIn(dst, landed); !slices.Equal(got[artapi.EvidenceSubjectProperty], []string{"lib/1/sub/gone.jar"}) ||
				!slices.Equal(got["evidence.verdict"], []string{docVerdict}) {
				t.Errorf("the moved document has %v", got)
			}
			if got := w.holds(w.loc, append(e.files(), gone)...); len(got) != 0 {
				t.Errorf("the source keeps %q", got)
			}
			if got := w.holds(w.loc, sibling); len(got) != 1 {
				t.Error("the evidence about a sibling's path went")
			}
			if got := w.holds(dst, e.below("lib/1/a.jar").files()...); len(got) != 3 {
				t.Errorf("the moved file has %q, want its three evidence files", got)
			}
			if n := w.refs(evidenceSHA("libs", gone)); n != 1 {
				t.Errorf("the moved document's content has %d references, want 1", n)
			}
			files, _ := evidenceEvents(t, read()[before:])
			for _, want := range []string{"libs:" + gone, where + ":" + landed} {
				if !slices.Contains(files, want) {
					t.Errorf("evidence_file.changed names %q, without %q", files, want)
				}
			}
		})
	}
	t.Run("a folder that partly stays", func(t *testing.T) {
		w := newWorld(t)
		w.evidenced(w.loc, "app/1/a.jar", "one")
		w.must("app/1/sub/b.jar", "two")
		gone := w.stray(w.loc, "app/1/gone.jar")
		// A file where the folder app/1/sub must land: that subtree stays.
		w.must("lib/1/sub", "in the way")
		res, err := w.svc.Transfer(ctx, Transfer{
			From: Target{Repo: w.loc, Path: "app/1"}, To: Target{Repo: w.loc, Path: "lib"}, Move: true, By: "bob",
		})
		if err != nil || res.Failed == 0 {
			t.Fatalf("the move reports %+v, %v; want a failed item", res, err)
		}
		if _, ok := w.get(w.loc, "app/1/sub/b.jar"); !ok {
			t.Fatal("the file that could not land is gone")
		}
		if _, ok := w.get(w.loc, "lib/1/a.jar"); !ok {
			t.Fatal("the file that could land did not")
		}
		if got := w.holds(w.loc, gone); len(got) != 1 {
			t.Error("the evidence about a path below a folder that stays went")
		}
	})
	t.Run("the whole repository", func(t *testing.T) {
		w := newWorld(t)
		other := w.addRepo(repo.Config{Key: "other", Class: repo.Local})
		e := w.evidenced(w.loc, "app/1/a.jar", "one")
		gone := w.stray(w.loc, "app/1/gone.jar")
		res, err := w.svc.Transfer(ctx, Transfer{From: Target{Repo: w.loc}, To: Target{Repo: other}, Move: true, By: "bob"})
		if err != nil || res.Failed != 0 {
			t.Fatalf("the move reports %+v, %v", res, err)
		}
		if got := w.holds(other, e.files()...); len(got) != 3 {
			t.Errorf("the moved file has %q, want its three evidence files", got)
		}
		if got := w.holds(w.loc, gone); len(got) != 1 {
			t.Error("the evidence about a path with no file left a repository moved whole")
		}
	})
	t.Run("a failure moves nothing", func(t *testing.T) {
		landed := about(artapi.EvidenceSubjectFolder("app/1/gone.jar")+"/"+sums("gone").SHA256+"/slsa-1-0c0c0c0c.json",
			"app/1/gone.jar", "lib/1/gone.jar")
		for name, fail := range map[string]func() func(op, what string) bool{
			"the paths named cannot be read": func() func(string, string) bool {
				return func(op, what string) bool { return op == "values" && what == "app/1" }
			},
			"whether the folder went cannot be read": func() func(string, string) bool {
				deleted := false
				return func(op, what string) bool {
					deleted = deleted || op == "delete" && what == "app/1"
					return deleted && op == "get" && what == "app/1"
				}
			},
			"the document cannot be created": func() func(string, string) bool {
				return func(op, what string) bool { return op == "create" && what == landed }
			},
			"the source's folder cannot be deleted": func() func(string, string) bool {
				return func(op, what string) bool {
					return op == "delete" && what == artapi.EvidenceSubjectFolder("app/1/gone.jar")
				}
			},
		} {
			w := newWorld(t)
			w.evidenced(w.loc, "app/1/a.jar", "one")
			w.stray(w.loc, "app/1/gone.jar")
			tree := w.tree(w.loc)
			w.svc.Store = probed{Store: w.db, fail: fail()}
			_, err := w.svc.Transfer(ctx, Transfer{
				From: Target{Repo: w.loc, Path: "app/1"}, To: Target{Repo: w.loc, Path: "lib/1"}, Move: true, By: "bob",
			})
			if !errors.Is(err, errBoom) {
				t.Fatalf("%s: the move answered %v, want the store's fault", name, err)
			}
			if got := w.tree(w.loc); !slices.Equal(got, tree) {
				t.Errorf("%s: the repository is now %q, want %q", name, got, tree)
			}
		}
	})
}

// TestUnitShareEvidence: a folder that holds the same files as another
// takes a copy of the evidence of each file's content: not of content the
// source no longer has, not for a file it lacks or holds with other
// content, and nothing twice.
func TestUnitShareEvidence(t *testing.T) {
	ctx := t.Context()
	fill := func(w *world) (same, differs, lacking evidenceOf) {
		same = w.evidenced(w.loc, "img/latest/manifest.json", "manifest")
		differs = w.evidenced(w.loc, "img/latest/sha256__aa", "layer")
		lacking = w.evidenced(w.loc, "img/latest/sha256__bb", "another layer")
		w.evidenced(w.loc, "img/latest/sub/deep", "deep")
		w.must("img/twin/manifest.json", "manifest")
		w.must("img/twin/sha256__aa", "not the layer")
		w.must("img/twin/sub/deep/in-the-way", "a folder where the file is")
		return same, differs, lacking
	}
	t.Run("the same content", func(t *testing.T) {
		w := newWorld(t)
		same, differs, lacking := fill(w)
		for range 2 {
			if err := w.svc.ShareEvidence(ctx, w.loc, "/img/latest/", "img/twin"); err != nil {
				t.Fatal(err)
			}
		}
		to := same.below("img/twin/manifest.json")
		if got, want := w.holds(w.loc, to.files()...), []string{to.doc, to.attachment}; !slices.Equal(got, want) {
			t.Errorf("the twin's manifest has %q, want %q", got, want)
		}
		if got := w.propsIn(w.loc, to.doc); !slices.Equal(got[artapi.EvidenceSubjectProperty], []string{"img/twin/manifest.json"}) ||
			!slices.Equal(got["evidence.verdict"], []string{docVerdict}) {
			t.Errorf("the copied document has %v", got)
		}
		if n := w.refs(evidenceSHA("libs", same.doc)); n != 2 {
			t.Errorf("the document's content has %d references, want the tag's and the twin's", n)
		}
		for _, p := range []string{"img/twin/sha256__aa", "img/twin/sha256__bb", "img/twin/sub/deep"} {
			if _, ok := w.get(w.loc, artapi.EvidenceSubjectFolder(p)); ok {
				t.Errorf("%s took evidence", p)
			}
		}
		if got := w.holds(w.loc, slices.Concat(same.files(), differs.files(), lacking.files())...); len(got) != 9 {
			t.Errorf("the source keeps %q, want all nine files", got)
		}
	})
	t.Run("nothing to share", func(t *testing.T) {
		w := newWorld(t)
		w.must("img/latest/manifest.json", "manifest")
		w.must("img/twin/manifest.json", "manifest")
		if err := w.svc.ShareEvidence(ctx, w.loc, "img/latest", "img/twin"); err != nil {
			t.Fatal(err)
		}
		w.stray(w.loc, "elsewhere")
		tree := w.tree(w.loc)
		if err := w.svc.ShareEvidence(ctx, w.loc, "img/none", "img/twin"); err != nil {
			t.Fatal(err)
		}
		if got := w.tree(w.loc); !slices.Equal(got, tree) {
			t.Errorf("the repository is now %q, want %q", got, tree)
		}
	})
	t.Run("a failure shares nothing", func(t *testing.T) {
		doc := artapi.EvidenceSubjectFolder("img/latest/manifest.json") + "/" + sums("manifest").SHA256 + "/slsa-1-0a0a0a0a.json"
		for name, fail := range map[string]func(op, what string) bool{
			"the folder's root is unreadable": func(op, what string) bool { return op == "get" && what == artapi.EvidenceFolder },
			"the source is unreadable":        func(op, what string) bool { return op == "get" && what == "img/latest" },
			"the twin's file is unreadable":   func(op, what string) bool { return op == "get" && what == "img/twin/manifest.json" },
			"the document cannot be created": func(op, what string) bool {
				return op == "create" && what == about(doc, "img/latest/manifest.json", "img/twin/manifest.json")
			},
			"the content cannot be referenced": func(op, what string) bool { return op == "ref" && what == evidenceSHA("libs", doc) },
		} {
			w := newWorld(t)
			fill(w)
			tree := w.tree(w.loc)
			w.svc.Store = probed{Store: w.db, fail: fail}
			if err := w.svc.ShareEvidence(ctx, w.loc, "img/latest", "img/twin"); !errors.Is(err, errBoom) {
				t.Fatalf("%s: %v, want the store's fault", name, err)
			}
			if got := w.tree(w.loc); !slices.Equal(got, tree) {
				t.Errorf("%s: the repository is now %q, want %q", name, got, tree)
			}
		}
	})
}
