package item

import (
	"errors"
	"slices"
	"testing"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

const (
	memberDoc = ".evidence/aa/bb/doc.json"
	// forged is a verdict a member sends with a file, which is never stored.
	forged      = `{"signature":"valid","key_fingerprint":"forged"}`
	revokedProp = `{"revoked_at":"2026-10-13T12:00:00Z"}`
)

// memberChange is the change a member sends for the evidence file at
// memberDoc with the content of held.
func memberChange(held model.Item, props map[string][]string) artapi.ItemChange {
	return artapi.ItemChange{
		Repository: "libs", Path: memberDoc, Size: held.Size, Actual: held.Actual, Original: held.Original,
		Created: at, Modified: at, CreatedBy: "peer", ModifiedBy: "peer", Properties: props,
	}
}

// TestUnitMemberEvidenceVerdict: the verdict of an evidence file is this
// member's. One a member sends is dropped, this member's own stays while
// the content does, through a change of the other properties, and goes
// with the content. A change that changes nothing publishes nothing, and
// neither the feed nor the snapshot listing gives the verdict away.
func TestUnitMemberEvidenceVerdict(t *testing.T) {
	ctx := t.Context()
	w, f := feedWorld(t)
	read := watchEvents(t, w)
	one, two := w.must("one.txt", "document one"), w.must("two.txt", "document two")
	f.heard()
	apply := func(c artapi.ItemChange) {
		t.Helper()
		if err := w.svc.ApplyFederated(ctx, w.loc, c); err != nil {
			t.Fatal(err)
		}
	}
	// published is how many evidence_file.changed events name the document
	// since mark, failing on any other topic.
	published := func(mark int) int {
		t.Helper()
		files, topics := evidenceEvents(t, read()[mark:])
		if len(topics) != 0 {
			t.Fatalf("a member's evidence file published %q", topics)
		}
		for _, file := range files {
			if file != "libs:"+memberDoc {
				t.Fatalf("an event names %s", file)
			}
		}
		return len(files)
	}
	verdict := func() []string { return w.propsIn(w.loc, memberDoc)[artapi.EvidenceVerdictProperty] }

	mark := len(read())
	apply(memberChange(one, map[string][]string{artapi.EvidenceSubjectProperty: {"a.txt"}, artapi.EvidenceVerdictProperty: {forged}}))
	if got := verdict(); len(got) != 0 || published(mark) != 1 {
		t.Fatalf("a new file: verdict %q, %d events; want none and one", got, published(mark))
	}
	if n := w.refs(one.Actual.SHA256); n != 2 {
		t.Fatalf("the document's content has %d references, want the file's and the evidence file's", n)
	}

	// This member judges: the one property that is not fed.
	if err := w.svc.SetEvidenceProperties(ctx, w.loc, memberDoc, map[string][]string{artapi.EvidenceVerdictProperty: {docVerdict}}); err != nil {
		t.Fatal(err)
	}
	wantHeard(t, f)

	mark = len(read())
	revoked := memberChange(one, map[string][]string{
		artapi.EvidenceSubjectProperty: {"a.txt"}, artapi.EvidenceVerdictProperty: {forged}, "evidence.revocation": {revokedProp},
	})
	apply(revoked)
	props := w.propsIn(w.loc, memberDoc)
	if !slices.Equal(props[artapi.EvidenceVerdictProperty], []string{docVerdict}) || !slices.Equal(props["evidence.revocation"], []string{revokedProp}) ||
		published(mark) != 1 {
		t.Fatalf("a revocation: properties %v, %d events; want this member's verdict, the revocation and one event", props, published(mark))
	}
	// The same change again changes nothing and is not heard of.
	apply(revoked)
	if n := published(mark); n != 1 {
		t.Fatalf("a repeated change published %d events in all, want 1", n)
	}
	// Other original checksums are kept, and are no change of the evidence.
	declared := revoked
	declared.Original = kernel.Checksums{SHA1: "da39a3ee5e6b4b0d3255bfef95601890afd80709"}
	apply(declared)
	if it, _ := w.get(w.loc, memberDoc); it.Original != declared.Original || published(mark) != 1 {
		t.Fatalf("original checksums %+v, %d events", it.Original, published(mark))
	}

	// What a member is sent, and what a snapshot lists, has no verdict.
	if err := w.svc.SetEvidenceProperties(ctx, w.loc, memberDoc, map[string][]string{
		artapi.EvidenceVerdictProperty: {docVerdict}, "evidence.revocation": nil,
	}); err != nil {
		t.Fatal(err)
	}
	if len(f.got) != 1 || f.got[0].Path != memberDoc || len(f.got[0].Properties[artapi.EvidenceVerdictProperty]) != 0 ||
		!slices.Equal(f.got[0].Properties[artapi.EvidenceSubjectProperty], []string{"a.txt"}) {
		t.Fatalf("a reactivation fed %+v", f.got)
	}
	f.heard()
	// An ordinary file may hold a property of that name, which is listed.
	if err := w.db.Items().SetProperties(ctx, one.ID, model.Properties{artapi.EvidenceVerdictProperty: {"mine"}}, at); err != nil {
		t.Fatal(err)
	}
	listed, err := w.svc.ListRepositoryItems(ctx, w.loc, false, "", 100, true)
	if err != nil {
		t.Fatal(err)
	}
	seen := 0
	for _, c := range listed {
		switch c.Path {
		case memberDoc:
			seen++
			if len(c.Properties[artapi.EvidenceVerdictProperty]) != 0 || len(c.Properties[artapi.EvidenceSubjectProperty]) != 1 {
				t.Errorf("the listing gives the evidence file %v", c.Properties)
			}
		case "one.txt":
			seen++
			if !slices.Equal(c.Properties[artapi.EvidenceVerdictProperty], []string{"mine"}) {
				t.Errorf("the listing gives the ordinary file %v", c.Properties)
			}
		}
	}
	if seen != 2 {
		t.Fatalf("the listing has %d of the two files: %+v", seen, listed)
	}

	// Other content is another document: this member has not judged it.
	mark = len(read())
	apply(memberChange(two, map[string][]string{artapi.EvidenceSubjectProperty: {"a.txt"}, artapi.EvidenceVerdictProperty: {forged}}))
	props = w.propsIn(w.loc, memberDoc)
	if len(props) != 1 || !slices.Equal(props[artapi.EvidenceSubjectProperty], []string{"a.txt"}) || published(mark) != 1 {
		t.Fatalf("other content: properties %v, %d events; want the subject alone and one event", props, published(mark))
	}
	if w.refs(one.Actual.SHA256) != 1 || w.refs(two.Actual.SHA256) != 2 {
		t.Fatalf("references: %d on the replaced content and %d on the new", w.refs(one.Actual.SHA256), w.refs(two.Actual.SHA256))
	}
	wantHeard(t, f)
}

// TestUnitMemberEvidenceRemoval: an evidence file a member removed, or one
// a full synchronisation discards, goes for good with its references and
// publishes evidence_file.changed for each file; an ordinary file's
// removal keeps the evidence when the member says so, and a discard
// always does.
func TestUnitMemberEvidenceRemoval(t *testing.T) {
	ctx := t.Context()
	t.Run("an evidence file and a folder of them", func(t *testing.T) {
		w, f := feedWorld(t)
		read := watchEvents(t, w)
		e := w.evidenced(w.loc, "app/a.jar", "one")
		f.heard()
		mark := len(read())
		if err := w.svc.DeleteFederated(ctx, w.loc, e.doc, false, false); err != nil {
			t.Fatal(err)
		}
		if _, ok := w.get(w.loc, e.doc); ok || w.refs(evidenceSHA("libs", e.doc)) != 0 {
			t.Fatalf("the document is left, or its content referenced %d times", w.refs(evidenceSHA("libs", e.doc)))
		}
		if err := w.svc.DiscardFederated(ctx, w.loc, e.folder); err != nil {
			t.Fatal(err)
		}
		if got := w.holds(w.loc, e.files()...); len(got) != 0 {
			t.Fatalf("the discard left %q", got)
		}
		if _, ok := w.get(w.loc, "app/a.jar"); !ok {
			t.Fatal("the subject went with its evidence")
		}
		if got := w.trashed(); len(got) != 0 {
			t.Errorf("trashed %q, want nothing", got)
		}
		files, topics := evidenceEvents(t, read()[mark:])
		if want := sorted("libs:", e.files()...); !slices.Equal(files, want) || len(topics) != 0 {
			t.Errorf("events: evidence files %q and topics %q, want %q alone", files, topics, want)
		}
		wantHeard(t, f)
	})
	t.Run("a subject", func(t *testing.T) {
		w, _ := feedWorld(t)
		kept := w.evidenced(w.loc, "app/kept.jar", "one")
		gone := w.evidenced(w.loc, "app/gone.jar", "two")
		discarded := w.evidenced(w.loc, "app/discarded.jar", "three")
		if err := w.svc.DeleteFederated(ctx, w.loc, "app/kept.jar", false, true); err != nil {
			t.Fatal(err)
		}
		if err := w.svc.DeleteFederated(ctx, w.loc, "app/gone.jar", false, false); err != nil {
			t.Fatal(err)
		}
		if err := w.svc.DiscardFederated(ctx, w.loc, "app/discarded.jar"); err != nil {
			t.Fatal(err)
		}
		for _, p := range []string{"app/kept.jar", "app/gone.jar", "app/discarded.jar"} {
			if _, ok := w.get(w.loc, p); ok {
				t.Errorf("%s is left", p)
			}
		}
		if got := w.holds(w.loc, kept.files()...); len(got) != 3 {
			t.Errorf("a delete that keeps the evidence left %q", got)
		}
		if got := w.holds(w.loc, gone.files()...); len(got) != 0 {
			t.Errorf("a delete left the evidence %q", got)
		}
		if got := w.holds(w.loc, discarded.files()...); len(got) != 3 {
			t.Errorf("a discard left the evidence %q, want all of it", got)
		}
	})
	t.Run("faults", func(t *testing.T) {
		for name, c := range map[string]struct {
			op, what string
		}{
			"the delete":    {"delete", ""},
			"the reference": {"unref", ""},
			"the event":     {"event", artapi.EvidenceFileChanged},
		} {
			w := newWorld(t)
			e := w.evidenced(w.loc, "app/a.jar", "one")
			what := c.what
			switch c.op {
			case "delete":
				what = e.doc
			case "unref":
				what = evidenceSHA("libs", e.doc)
			}
			w.svc.Store = probed{Store: w.db, fail: func(op, about string) bool { return op == c.op && about == what }}
			if err := w.svc.DeleteFederated(ctx, w.loc, e.doc, false, false); !errors.Is(err, errBoom) {
				t.Errorf("%s fails: %v", name, err)
			}
		}
	})
}

// TestUnitMemberEvidenceFaults: every store fault of a member's evidence
// file fails the apply, and a folder in its way is a conflict.
func TestUnitMemberEvidenceFaults(t *testing.T) {
	ctx := t.Context()
	subject := map[string][]string{artapi.EvidenceSubjectProperty: {"a.txt"}}
	for name, c := range map[string]struct {
		// held says the file is there already, with the content of one.
		held bool
		// other says the change has other content than the held file.
		other    bool
		op, what string
	}{
		"the read":                   {false, false, "get", memberDoc},
		"the properties":             {false, false, "setProperties", memberDoc},
		"the event":                  {false, false, "event", artapi.EvidenceFileChanged},
		"the reference":              {false, false, "ref", ""},
		"the held properties":        {true, false, "properties", memberDoc},
		"the changed properties":     {true, false, "setProperties", memberDoc},
		"the change's event":         {true, false, "event", artapi.EvidenceFileChanged},
		"the replaced content":       {true, true, "unref", ""},
		"the new content's property": {true, true, "setProperties", memberDoc},
	} {
		w := newWorld(t)
		one, two := w.must("one.txt", "document one"), w.must("two.txt", "document two")
		if c.held {
			if err := w.svc.ApplyFederated(ctx, w.loc, memberChange(one, subject)); err != nil {
				t.Fatal(err)
			}
		}
		change := memberChange(one, map[string][]string{artapi.EvidenceSubjectProperty: {"b.txt"}})
		if c.other {
			change = memberChange(two, subject)
		}
		what := c.what
		switch c.op {
		case "ref":
			what = one.Actual.SHA256
		case "unref":
			what = one.Actual.SHA256
		}
		w.svc.Store = probed{Store: w.db, fail: func(op, about string) bool { return op == c.op && about == what }}
		if err := w.svc.ApplyFederated(ctx, w.loc, change); !errors.Is(err, errBoom) {
			t.Errorf("%s fails: %v", name, err)
		}
	}

	w := newWorld(t)
	one := w.must("one.txt", "document one")
	if err := w.svc.ApplyFederated(ctx, w.loc, artapi.ItemChange{Repository: "libs", Path: memberDoc, Folder: true, ModifiedBy: "peer"}); err != nil {
		t.Fatal(err)
	}
	if err := w.svc.ApplyFederated(ctx, w.loc, memberChange(one, subject)); !errors.Is(err, kernel.ErrConflict) {
		t.Errorf("a folder in the way: %v", err)
	}
	noDigest := memberChange(one, subject)
	noDigest.Path, noDigest.Actual = ".evidence/aa/bb/other.json", kernel.Checksums{}
	if err := w.svc.ApplyFederated(ctx, w.loc, noDigest); !errors.Is(err, kernel.ErrInvalid) {
		t.Errorf("a file without a digest: %v", err)
	}
	// Beside the folder: a new file, and then the same file under other
	// original checksums, each of which the store must write.
	beside := memberChange(one, subject)
	beside.Path = ".evidence/aa/bb/other.json"
	w.svc.Store = faulty{w.db, "put"}
	if err := w.svc.ApplyFederated(ctx, w.loc, beside); !errors.Is(err, errBoom) {
		t.Errorf("a new file the store cannot write: %v", err)
	}
	w.svc.Store = w.db
	if err := w.svc.ApplyFederated(ctx, w.loc, beside); err != nil {
		t.Fatal(err)
	}
	beside.Original = kernel.Checksums{SHA1: "da39a3ee5e6b4b0d3255bfef95601890afd80709"}
	w.svc.Store = faulty{w.db, "put"}
	if err := w.svc.ApplyFederated(ctx, w.loc, beside); !errors.Is(err, errBoom) {
		t.Errorf("original checksums the store cannot write: %v", err)
	}
}

// TestUnitEvidenceFeedOrder: the members are told of a subject before its
// evidence, and of a move's new files before the files it removed, so
// that a member always holds the evidence a verdict is taken from when
// the evidence that needs it arrives; and a removal that kept the
// evidence says so.
func TestUnitEvidenceFeedOrder(t *testing.T) {
	ctx := t.Context()
	from := func(w *world) Target { return Target{Repo: w.loc, Path: "app/a.jar"} }
	// place is where a change is in what the feed heard; every one must be.
	place := func(t *testing.T, heard []string, want string) int {
		t.Helper()
		i := slices.Index(heard, want)
		if i < 0 {
			t.Fatalf("the feed heard %q, without %q", heard, want)
		}
		return i
	}
	t.Run("delete", func(t *testing.T) {
		w, f := feedWorld(t)
		e := w.evidenced(w.loc, "app/a.jar", "one")
		f.heard()
		if _, err := w.svc.Delete(ctx, Target{Repo: w.loc, Path: "app"}, "alice"); err != nil {
			t.Fatal(err)
		}
		for _, c := range f.got {
			if c.KeepEvidence {
				t.Errorf("the removal of %s says the evidence was kept", c.Path)
			}
		}
		heard := f.heard()
		subject, folder := place(t, heard, "delete app/a.jar"), place(t, heard, "delete app/")
		for _, p := range e.files() {
			if i := place(t, heard, "delete "+p); i < subject || i < folder {
				t.Errorf("the feed heard %q: %s before what it is about", heard, p)
			}
		}
	})
	t.Run("delete that keeps the evidence", func(t *testing.T) {
		w, f := feedWorld(t)
		w.evidenced(w.loc, "app/a.jar", "one")
		f.heard()
		if _, err := w.svc.Delete(ctx, Target{Repo: w.loc, Path: "app/a.jar", KeepEvidence: true}, "alice"); err != nil {
			t.Fatal(err)
		}
		if len(f.got) != 1 || f.got[0].Path != "app/a.jar" || !f.got[0].Deleted || !f.got[0].KeepEvidence {
			t.Fatalf("fed %+v, want the file's removal alone, marked as keeping the evidence", f.got)
		}
	})
	t.Run("move", func(t *testing.T) {
		w, f := feedWorld(t)
		e := w.evidenced(w.loc, "app/a.jar", "one")
		f.heard()
		res := w.transfer(Transfer{From: from(w), To: Target{Repo: w.loc, Path: "lib/a.jar"}, Move: true, By: "bob"})
		if res.Files != 1 || res.Failed != 0 {
			t.Fatalf("the move reports %+v", res)
		}
		to := e.below("lib/a.jar")
		heard := f.heard()
		landed, left := place(t, heard, "put lib/a.jar"), place(t, heard, "delete app/a.jar")
		for i, p := range e.files() {
			carried, dropped := place(t, heard, "put "+to.files()[i]), place(t, heard, "delete "+p)
			if landed >= carried || carried >= left || left >= dropped {
				t.Errorf("the feed heard %q: want the file, its evidence, the old file, the old evidence", heard)
			}
		}
	})
	t.Run("move that keeps the evidence", func(t *testing.T) {
		w, f := feedWorld(t)
		e := w.evidenced(w.loc, "app/a.jar", "one")
		f.heard()
		source := from(w)
		source.KeepEvidence = true
		res := w.transfer(Transfer{From: source, To: Target{Repo: w.loc, Path: "lib/a.jar"}, Move: true, By: "bob"})
		if res.Files != 1 || res.Failed != 0 {
			t.Fatalf("the move reports %+v", res)
		}
		for _, c := range f.got {
			if c.Deleted && (c.Path != "app/a.jar" || !c.KeepEvidence) {
				t.Errorf("fed the removal of %s, keeping the evidence: %v", c.Path, c.KeepEvidence)
			}
		}
		if got := w.holds(w.loc, e.files()...); len(got) != 3 {
			t.Errorf("the source kept %q of its evidence", got)
		}
	})
}
