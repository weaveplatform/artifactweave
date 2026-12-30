package item

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	artifactevents "github.com/weaveplatform/artifactweave/internal/artifacts/core/events"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
)

// probed is a store that fails the calls fail names with errBoom and
// counts the reads of items in an evidence folder. A call is named by its
// operation and what it is about: an item's path, a content's SHA-256 or
// an event's topic.
type probed struct {
	*inmem.Store
	fail  func(op, what string) bool
	reads *int
}

func (p probed) hit(op, what string) error {
	if p.fail != nil && p.fail(op, what) {
		return errBoom
	}
	return nil
}

func (p probed) read(path string) {
	if p.reads != nil && artapi.IsEvidencePath(path) {
		*p.reads++
	}
}

func (p probed) Items() port.ItemStore     { return probedItems{p.Store.Items(), p} }
func (p probed) Blobs() port.BlobIndex     { return probedBlobs{p.Store.Blobs(), p} }
func (p probed) Trash() port.TrashStore    { return probedTrash{p.Store.Trash(), p} }
func (p probed) Events() outbox.EventStore { return probedEvents{p.Store.Events(), p} }

type probedItems struct {
	port.ItemStore
	p probed
}

// path is the path of the item with id, "" when it is gone.
func (i probedItems) path(ctx context.Context, id int64) string {
	it, err := i.ItemStore.GetByID(ctx, id)
	if err != nil {
		return ""
	}
	return it.FullPath()
}

func (i probedItems) Get(ctx context.Context, k string, c bool, path string) (model.Item, error) {
	i.p.read(path)
	if err := i.p.hit("get", path); err != nil {
		return model.Item{}, err
	}
	return i.ItemStore.Get(ctx, k, c, path)
}

func (i probedItems) PropertyValuesBelow(ctx context.Context, k string, c bool, key, prefix string) ([]string, error) {
	if err := i.p.hit("values", prefix); err != nil {
		return nil, err
	}
	return i.ItemStore.PropertyValuesBelow(ctx, k, c, key, prefix)
}

func (i probedItems) Descendants(ctx context.Context, k string, c bool, path string, pg kernel.Page) ([]model.Item, string, error) {
	i.p.read(path)
	if err := i.p.hit("descendants", path); err != nil {
		return nil, "", err
	}
	return i.ItemStore.Descendants(ctx, k, c, path, pg)
}

func (i probedItems) Properties(ctx context.Context, id int64) (model.Properties, error) {
	if err := i.p.hit("properties", i.path(ctx, id)); err != nil {
		return nil, err
	}
	return i.ItemStore.Properties(ctx, id)
}

func (i probedItems) SetProperties(ctx context.Context, id int64, props model.Properties, at time.Time) error {
	if err := i.p.hit("setProperties", i.path(ctx, id)); err != nil {
		return err
	}
	return i.ItemStore.SetProperties(ctx, id, props, at)
}

func (i probedItems) Create(ctx context.Context, it model.Item) (model.Item, error) {
	if err := i.p.hit("create", it.FullPath()); err != nil {
		return model.Item{}, err
	}
	return i.ItemStore.Create(ctx, it)
}

func (i probedItems) Delete(ctx context.Context, k string, c bool, path string) (port.DeleteResult, error) {
	if err := i.p.hit("delete", path); err != nil {
		return port.DeleteResult{}, err
	}
	return i.ItemStore.Delete(ctx, k, c, path)
}

type probedBlobs struct {
	port.BlobIndex
	p probed
}

func (b probedBlobs) Ref(ctx context.Context, bl blob.Blob, n int64) (blob.Blob, error) {
	if err := b.p.hit("ref", bl.Checksums.SHA256); err != nil {
		return blob.Blob{}, err
	}
	return b.BlobIndex.Ref(ctx, bl, n)
}

func (b probedBlobs) Unref(ctx context.Context, sha string, n int64) (blob.Blob, error) {
	if err := b.p.hit("unref", sha); err != nil {
		return blob.Blob{}, err
	}
	return b.BlobIndex.Unref(ctx, sha, n)
}

type probedTrash struct {
	port.TrashStore
	p probed
}

func (t probedTrash) Add(ctx context.Context, e model.TrashEntry) (model.TrashEntry, error) {
	if err := t.p.hit("trash", e.Record.Item.FullPath()); err != nil {
		return model.TrashEntry{}, err
	}
	return t.TrashStore.Add(ctx, e)
}

type probedEvents struct {
	outbox.EventStore
	p probed
}

func (e probedEvents) AppendEvent(ctx context.Context, ev outbox.Event) (outbox.Event, error) {
	if err := e.p.hit("event", ev.Topic); err != nil {
		return outbox.Event{}, err
	}
	return e.EventStore.AppendEvent(ctx, ev)
}

// evidenceOf is the evidence a test attaches to one file: the folder of
// the file's path, a document and an attachment about its content, and a
// document about content the file no longer has, which every read hides.
type evidenceOf struct {
	folder, doc, attachment, hidden string
}

func (e evidenceOf) files() []string { return []string{e.doc, e.attachment, e.hidden} }

// below is e's files as they lie below the evidence folder of the file at
// path, where a move or a restore of the subject takes them.
func (e evidenceOf) below(path string) evidenceOf {
	to := artapi.EvidenceSubjectFolder(path)
	move := func(p string) string { return to + strings.TrimPrefix(p, e.folder) }
	return evidenceOf{folder: to, doc: move(e.doc), attachment: move(e.attachment), hidden: move(e.hidden)}
}

// docVerdict is a document's verdict property, which a copy must carry
// unchanged.
const docVerdict = `{"signature":"valid","key_fingerprint":"abc"}`

// evidenced deploys body at p of c and attaches evidence to it as the
// evidence module does. Each evidence file's content names the file, so
// each has a blob of its own to count references on.
func (w *world) evidenced(c repo.Config, p, body string) evidenceOf {
	w.t.Helper()
	ctx := context.Background()
	if _, err := w.svc.Deploy(ctx, Deploy{Target: Target{Repo: c, Path: p}, Body: strings.NewReader(body), By: "alice"}); err != nil {
		w.t.Fatal(err)
	}
	folder := artapi.EvidenceSubjectFolder(p)
	current := folder + "/" + sums(body).SHA256
	e := evidenceOf{
		folder: folder, doc: current + "/slsa-1-0a0a0a0a.json", attachment: current + "/attachments/report.pdf",
		hidden: folder + "/" + sums("earlier "+body).SHA256 + "/slsa-0-0b0b0b0b.json",
	}
	subject := map[string][]string{artapi.EvidenceSubjectProperty: {p}}
	document := map[string][]string{artapi.EvidenceSubjectProperty: {p}, "evidence.verdict": {docVerdict}}
	for _, f := range []artapi.EvidenceFile{
		{Path: e.doc, Properties: document},
		{Path: e.attachment, Properties: subject},
		{Path: e.hidden, Properties: document},
	} {
		f.Content, f.CreatedBy = []byte(f.Path+" of "+c.Key), "server"
		if err := w.svc.PutEvidence(ctx, c, f); err != nil {
			w.t.Fatal(err)
		}
	}
	return e
}

// evidenceSHA is the SHA-256 of the content evidenced gave the file at p
// of the repository key.
func evidenceSHA(key, p string) string { return sums(p + " of " + key).SHA256 }

// holds reports which of paths are files of c.
func (w *world) holds(c repo.Config, paths ...string) []string {
	w.t.Helper()
	var out []string
	for _, p := range paths {
		if it, ok := w.get(c, p); ok && !it.Folder {
			out = append(out, p)
		}
	}
	return out
}

// propsIn reads the properties of the item at p of c.
func (w *world) propsIn(c repo.Config, p string) model.Properties {
	w.t.Helper()
	it, ok := w.get(c, p)
	if !ok {
		w.t.Fatalf("no item at %s:%s", c.Key, p)
	}
	props, err := w.db.Items().Properties(context.Background(), it.ID)
	if err != nil {
		w.t.Fatal(err)
	}
	return props
}

// trashed lists the trash can's entries of libs as their original paths,
// failing unless each was trashed by alice at the world's time.
func (w *world) trashed() []string {
	w.t.Helper()
	entries, next, err := w.db.Trash().List(context.Background(), "libs", "", kernel.Page{Limit: kernel.MaxLimit})
	if err != nil || next != "" {
		w.t.Fatalf("trash: %v, next %q", err, next)
	}
	var out []string
	for _, e := range entries {
		if !e.DeletedAt.Equal(at) || e.DeletedBy != "alice" {
			w.t.Errorf("%s was trashed at %v by %q", e.Record.Item.FullPath(), e.DeletedAt, e.DeletedBy)
		}
		out = append(out, e.Record.Item.FullPath())
	}
	slices.Sort(out)
	return out
}

// evidenceEvents splits events into the paths evidence_file.changed names,
// as "repository:path", and the other topics, failing on any other event
// that names an evidence path.
func evidenceEvents(t *testing.T, events []outbox.Event) (files, topics []string) {
	t.Helper()
	for _, e := range events {
		if e.Topic == artapi.EvidenceFileChanged {
			var facts artapi.EvidenceFileEvent
			if err := json.Unmarshal(e.Payload, &facts); err != nil {
				t.Fatal(err)
			}
			files = append(files, facts.Repository+":"+facts.Path)
			continue
		}
		if strings.Contains(string(e.Payload), artapi.EvidenceFolder+"/") {
			t.Errorf("%s names an evidence file: %s", e.Topic, e.Payload)
		}
		topics = append(topics, e.Topic)
	}
	slices.Sort(files)
	return files, topics
}

func sorted(prefix string, paths ...string) []string {
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		out = append(out, prefix+p)
	}
	slices.Sort(out)
	return out
}

// TestUnitEvidenceFollowsDelete: a deleted file's evidence, hidden
// evidence and attachments included, goes to the trash can in the same
// delete under the file's deletion time and caller, keeping its content's
// references; with no trash can it is removed and its references are
// released. Another file's evidence and the folder's own root stay, the
// delete reports the file alone, and only evidence_file.changed names an
// evidence file.
func TestUnitEvidenceFollowsDelete(t *testing.T) {
	ctx := t.Context()
	t.Run("to the trash can", func(t *testing.T) {
		w, f := feedWorld(t)
		read := watchEvents(t, w)
		e := w.evidenced(w.loc, "app/a.jar", "one")
		kept := w.evidenced(w.loc, "app/b.jar", "two")
		f.heard()
		before := len(read())
		res, err := w.svc.Delete(ctx, Target{Repo: w.loc, Path: "app/a.jar"}, "alice")
		if err != nil {
			t.Fatal(err)
		}
		if res.Files != 1 || res.Folders != 0 || len(res.Removed) != 1 {
			t.Errorf("the delete reports %d files, %d folders and %d items, want the file alone", res.Files, res.Folders, len(res.Removed))
		}
		if _, ok := w.get(w.loc, e.folder); ok || len(w.holds(w.loc, e.files()...)) != 0 {
			t.Errorf("evidence of the deleted file is left: %q", w.tree(w.loc))
		}
		if got := w.holds(w.loc, kept.files()...); len(got) != 3 {
			t.Errorf("another file's evidence went too: %q are left", got)
		}
		if got, want := w.trashed(), sorted("", append(e.files(), "app/a.jar")...); !slices.Equal(got, want) {
			t.Errorf("trashed %q, want %q", got, want)
		}
		for _, p := range e.files() {
			if n := w.refs(evidenceSHA("libs", p)); n != 1 {
				t.Errorf("the trash entry of %s holds %d references, want 1", p, n)
			}
		}
		files, topics := evidenceEvents(t, read()[before:])
		if want := sorted("libs:", e.files()...); !slices.Equal(files, want) || !slices.Equal(topics, []string{artapi.ArtifactDeleted}) {
			t.Errorf("events: evidence files %q and topics %q, want %q and one artifact.deleted", files, topics, want)
		}
		heard := f.heard()
		for _, want := range []string{"delete " + e.doc, "delete " + e.attachment, "delete " + e.hidden, "delete " + e.folder + "/"} {
			if !slices.Contains(heard, want) {
				t.Errorf("the feed heard %q, without %q", heard, want)
			}
		}
	})
	t.Run("for good", func(t *testing.T) {
		w := newWorld(t)
		e := w.evidenced(w.loc, "app/a.jar", "one")
		res, err := w.svc.Purge(ctx, Target{Repo: w.loc, Path: "app/a.jar"})
		if err != nil {
			t.Fatal(err)
		}
		if res.Files != 1 || len(res.Removed) != 1 {
			t.Errorf("the purge reports %+v, want the file alone", res)
		}
		if _, ok := w.get(w.loc, e.folder); ok {
			t.Errorf("the evidence folder is left: %q", w.tree(w.loc))
		}
		if got := w.trashed(); len(got) != 0 {
			t.Errorf("trashed %q", got)
		}
		for _, p := range e.files() {
			if n := w.refs(evidenceSHA("libs", p)); n != 0 {
				t.Errorf("%s still holds %d references", p, n)
			}
		}
		if _, ok := w.get(w.loc, artapi.EvidenceFolder); !ok {
			t.Error("the evidence folder's root went with its last subject")
		}
	})
	t.Run("of the root", func(t *testing.T) {
		w, _ := evidenceWorld(t)
		e := w.evidenced(w.loc, "app/a.jar", "one")
		if _, err := w.svc.Delete(ctx, Target{Repo: w.loc}, "alice"); err != nil {
			t.Fatal(err)
		}
		want := []string{".evidence/", ".evidence/aa/", ".evidence/aa/doc.json " + sums("evidence").SHA256}
		if got := w.tree(w.loc); !slices.Equal(got, want) {
			t.Errorf("the root's delete left %q, want %q", got, want)
		}
		if got, want := w.trashed(), sorted("", append(e.files(), "app", "app/a.jar")...); !slices.Equal(got, want) {
			t.Errorf("trashed %q, want %q", got, want)
		}
	})
}

// TestUnitEvidenceFollowsTransfer: a copy takes the evidence of the
// content copied, with its verdict, to the folder of the new path and
// leaves hidden evidence behind; a move takes all of it and removes the
// source's folder. The subject property names the new path, the content
// is shared by reference, the transfer reports the file alone, and a copy
// repeated finds its evidence there and adds nothing.
func TestUnitEvidenceFollowsTransfer(t *testing.T) {
	from := func(w *world) Target { return Target{Repo: w.loc, Path: "app/a.jar"} }
	t.Run("copy", func(t *testing.T) {
		w, f := feedWorld(t)
		other := w.addRepo(repo.Config{Key: "other", Class: repo.Local})
		read := watchEvents(t, w)
		e := w.evidenced(w.loc, "app/a.jar", "one")
		source := w.tree(w.loc)
		f.heard()
		before := len(read())
		res := w.transfer(Transfer{From: from(w), To: Target{Repo: other, Path: "lib/a.jar"}, By: "bob"})
		if res.Files != 1 || res.Folders != 0 || res.Failed != 0 {
			t.Fatalf("the copy reports %+v, want one file", res)
		}
		to := e.below("lib/a.jar")
		if got := w.holds(other, to.files()...); !slices.Equal(got, []string{to.doc, to.attachment}) {
			t.Fatalf("the copy carried %q, want the document and its attachment without the hidden one", got)
		}
		if got := w.tree(w.loc); !slices.Equal(got, source) {
			t.Errorf("the copy changed its source: %q", got)
		}
		props := w.propsIn(other, to.doc)
		if !slices.Equal(props[artapi.EvidenceSubjectProperty], []string{"lib/a.jar"}) || !slices.Equal(props["evidence.verdict"], []string{docVerdict}) {
			t.Errorf("the copied document's properties are %v", props)
		}
		if got := w.propsIn(other, to.attachment)[artapi.EvidenceSubjectProperty]; !slices.Equal(got, []string{"lib/a.jar"}) {
			t.Errorf("the copied attachment names %q", got)
		}
		src, _ := w.get(w.loc, e.doc)
		dst, _ := w.get(other, to.doc)
		if !sameHistory(dst, src) || dst.Actual != src.Actual || dst.Size != src.Size {
			t.Errorf("the copied document is %+v, want the source's content and history %+v", dst, src)
		}
		if n := w.refs(evidenceSHA("libs", e.doc)); n != 2 {
			t.Errorf("the document's content has %d references, want the source's and the copy's", n)
		}
		files, topics := evidenceEvents(t, read()[before:])
		if want := sorted("other:", to.doc, to.attachment); !slices.Equal(files, want) || !slices.Equal(topics, []string{artapi.ArtifactCopied}) {
			t.Errorf("events: evidence files %q and topics %q, want %q and one artifact.copied", files, topics, want)
		}
		heard := f.heard()
		if !slices.Contains(heard, "put "+to.doc) || !slices.Contains(heard, "put "+to.attachment) {
			t.Errorf("the feed heard %q", heard)
		}

		res = w.transfer(Transfer{From: from(w), To: Target{Repo: other, Path: "lib/a.jar"}, CanOverwrite: true, By: "bob"})
		if res.Files != 1 || res.Failed != 0 {
			t.Fatalf("the second copy reports %+v", res)
		}
		if n := w.refs(evidenceSHA("libs", e.doc)); n != 2 {
			t.Errorf("a repeated copy left the document's content with %d references, want 2", n)
		}
	})
	t.Run("move", func(t *testing.T) {
		w, f := feedWorld(t)
		read := watchEvents(t, w)
		e := w.evidenced(w.loc, "app/a.jar", "one")
		f.heard()
		before := len(read())
		res := w.transfer(Transfer{From: from(w), To: Target{Repo: w.loc, Path: "lib/a.jar"}, Move: true, By: "bob"})
		if res.Files != 1 || res.Failed != 0 {
			t.Fatalf("the move reports %+v, want one file", res)
		}
		to := e.below("lib/a.jar")
		if got := w.holds(w.loc, to.files()...); len(got) != 3 {
			t.Errorf("the move carried %q, want all three files", got)
		}
		if _, ok := w.get(w.loc, e.folder); ok {
			t.Errorf("the move left the source's evidence folder: %q", w.tree(w.loc))
		}
		if got := w.propsIn(w.loc, to.hidden)[artapi.EvidenceSubjectProperty]; !slices.Equal(got, []string{"lib/a.jar"}) {
			t.Errorf("the moved hidden document names %q", got)
		}
		for _, p := range e.files() {
			if n := w.refs(evidenceSHA("libs", p)); n != 1 {
				t.Errorf("the content of %s has %d references after the move, want 1", p, n)
			}
		}
		files, topics := evidenceEvents(t, read()[before:])
		want := append(sorted("libs:", e.files()...), sorted("libs:", to.files()...)...)
		slices.Sort(want)
		if !slices.Equal(files, want) || !slices.Equal(topics, []string{artapi.ArtifactMoved}) {
			t.Errorf("events: evidence files %q and topics %q, want both ends %q and one artifact.moved", files, topics, want)
		}
		heard := f.heard()
		if !slices.Contains(heard, "put "+to.hidden) || !slices.Contains(heard, "delete "+e.hidden) {
			t.Errorf("the feed heard %q", heard)
		}
	})
	t.Run("other content in the way", func(t *testing.T) {
		w := newWorld(t)
		other := w.addRepo(repo.Config{Key: "other", Class: repo.Local})
		e := w.evidenced(w.loc, "app/a.jar", "one")
		if err := w.svc.PutEvidence(t.Context(), other, artapi.EvidenceFile{
			Path: e.below("lib/a.jar").doc, Content: []byte("another document"), CreatedBy: "server",
		}); err != nil {
			t.Fatal(err)
		}
		before := w.tree(other)
		_, err := w.svc.Transfer(t.Context(), Transfer{From: from(w), To: Target{Repo: other, Path: "lib/a.jar"}})
		if !errors.Is(err, ErrConflict) {
			t.Fatalf("a copy onto another document: %v, want a conflict", err)
		}
		if got := w.tree(other); !slices.Equal(got, before) {
			t.Errorf("the failed copy left %q, want %q", got, before)
		}
	})
	t.Run("dry run", func(t *testing.T) {
		w := newWorld(t)
		other := w.addRepo(repo.Config{Key: "other", Class: repo.Local})
		w.evidenced(w.loc, "app/a.jar", "one")
		res := w.transfer(Transfer{From: from(w), To: Target{Repo: other, Path: "lib/a.jar"}, Dry: true})
		if res.Files != 1 || len(w.tree(other)) != 0 {
			t.Errorf("the dry run reports %+v and wrote %q", res, w.tree(other))
		}
	})
}

// TestUnitEvidenceFollowsOrNothingDoes: a store fault while a file's
// evidence is trashed, removed, copied or moved fails the whole operation
// and leaves the file, its evidence, the trash can and the target as they
// were.
func TestUnitEvidenceFollowsOrNothingDoes(t *testing.T) {
	ctx := t.Context()
	const subject = "app/a.jar"
	folder := artapi.EvidenceSubjectFolder(subject)
	current := folder + "/" + sums("one").SHA256
	doc := current + "/slsa-1-0a0a0a0a.json"
	target := artapi.EvidenceSubjectFolder("lib/a.jar") + strings.TrimPrefix(doc, folder)
	docSHA := evidenceSHA("libs", doc)
	on := func(op, what string) func(string, string) bool {
		return func(o, w string) bool { return o == op && w == what }
	}
	operations := map[string]func(w *world, other repo.Config) error{
		"delete": func(w *world, _ repo.Config) error {
			_, err := w.svc.Delete(ctx, Target{Repo: w.loc, Path: subject}, "alice")
			return err
		},
		"purge": func(w *world, _ repo.Config) error {
			_, err := w.svc.Purge(ctx, Target{Repo: w.loc, Path: subject})
			return err
		},
		"copy": func(w *world, other repo.Config) error {
			_, err := w.svc.Transfer(ctx, Transfer{From: Target{Repo: w.loc, Path: subject}, To: Target{Repo: other, Path: "lib/a.jar"}})
			return err
		},
		"move": func(w *world, other repo.Config) error {
			_, err := w.svc.Transfer(ctx, Transfer{From: Target{Repo: w.loc, Path: subject}, To: Target{Repo: other, Path: "lib/a.jar"}, Move: true})
			return err
		},
	}
	for _, tc := range []struct {
		operation, name string
		fail            func(op, what string) bool
	}{
		{"delete", "the folder's root is unreadable", on("get", artapi.EvidenceFolder)},
		{"delete", "the subject's folder is unreadable", on("get", folder)},
		{"delete", "the subject's folder cannot be listed", on("descendants", folder)},
		{"delete", "a document's properties are unreadable", on("properties", doc)},
		{"delete", "a document cannot be trashed", on("trash", doc)},
		{"delete", "the subject's folder cannot be deleted", on("delete", folder)},
		{"delete", "the event cannot be staged", on("event", artapi.EvidenceFileChanged)},
		{"purge", "a document's content cannot be released", on("unref", docSHA)},
		{"copy", "the folder's root is unreadable", on("get", artapi.EvidenceFolder)},
		{"copy", "the content's folder is unreadable", on("get", current)},
		{"copy", "a document's properties are unreadable", on("properties", doc)},
		{"copy", "the target path is unreadable", on("get", target)},
		{"copy", "the document cannot be created", on("create", target)},
		{"copy", "the document's properties cannot be set", on("setProperties", target)},
		{"copy", "the event cannot be staged", on("event", artapi.EvidenceFileChanged)},
		{"copy", "the content cannot be referenced", on("ref", docSHA)},
		{"move", "the source's folder cannot be deleted", on("delete", folder)},
		{"move", "the source's content cannot be released", on("unref", docSHA)},
		{"move", "the document cannot be created", on("create", target)},
	} {
		t.Run(tc.operation+"/"+tc.name, func(t *testing.T) {
			w := newWorld(t)
			other := w.addRepo(repo.Config{Key: "other", Class: repo.Local})
			w.evidenced(w.loc, subject, "one")
			source, dest := w.tree(w.loc), w.tree(other)
			w.svc.Store = probed{Store: w.db, fail: tc.fail}
			if err := operations[tc.operation](w, other); !errors.Is(err, errBoom) {
				t.Fatalf("the operation answered %v, want the store's fault", err)
			}
			if got := w.tree(w.loc); !slices.Equal(got, source) {
				t.Errorf("the source is now %q, want %q", got, source)
			}
			if got := w.tree(other); !slices.Equal(got, dest) {
				t.Errorf("the target is now %q, want %q", got, dest)
			}
			if got := w.trashed(); len(got) != 0 {
				t.Errorf("the trash can holds %q", got)
			}
			if n := w.refs(docSHA); n != 1 {
				t.Errorf("the document's content has %d references, want 1", n)
			}
		})
	}
}

// TestUnitCompanionsCostOneRead: in a repository without an evidence
// folder a delete, a copy and a move each read one evidence path, the
// folder's root, and nothing else of it; a dry run and a delete of cached
// content read none.
func TestUnitCompanionsCostOneRead(t *testing.T) {
	ctx := t.Context()
	w := newWorld(t)
	other := w.addRepo(repo.Config{Key: "other", Class: repo.Local})
	for _, p := range []string{"a.txt", "dir/b.txt", "dir/c.txt", "m.txt", "n.txt"} {
		w.must(p, p)
	}
	if _, err := w.db.Items().Put(ctx, model.Item{RepoKey: w.loc.Key, Cached: true, Name: "cached.txt", Created: at, Modified: at, Updated: at}); err != nil {
		t.Fatal(err)
	}
	reads := 0
	w.svc.Store = probed{Store: w.db, reads: &reads}
	in := func(p string) Target { return Target{Repo: w.loc, Path: p} }
	for _, tc := range []struct {
		name string
		run  func() error
		want int
	}{
		{"delete of a file", func() error { _, err := w.svc.Delete(ctx, in("a.txt"), "alice"); return err }, 1},
		{"delete of a folder", func() error { _, err := w.svc.Delete(ctx, in("dir"), "alice"); return err }, 1},
		{"copy", func() error {
			_, err := w.svc.Transfer(ctx, Transfer{From: in("m.txt"), To: Target{Repo: other, Path: "m.txt"}})
			return err
		}, 1},
		{"move", func() error {
			_, err := w.svc.Transfer(ctx, Transfer{From: in("m.txt"), To: Target{Repo: other, Path: "moved.txt"}, Move: true})
			return err
		}, 1},
		{"dry run", func() error {
			_, err := w.svc.Transfer(ctx, Transfer{From: in("n.txt"), To: Target{Repo: other, Path: "n.txt"}, Dry: true})
			return err
		}, 0},
		{"delete from a cache", func() error {
			_, err := w.svc.Delete(ctx, Target{Repo: w.loc, Cached: true, Path: "cached.txt"}, "alice")
			return err
		}, 0},
	} {
		reads = 0
		if err := tc.run(); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if reads != tc.want {
			t.Errorf("%s read %d evidence paths, want %d", tc.name, reads, tc.want)
		}
	}
}

// lateEvidence is a store whose first delete of path finds that late has
// just committed: on PostgreSQL the delete waits for the row lock a create
// of evidence holds on its subject, and what the create wrote is there
// when the wait ends.
type lateEvidence struct {
	*inmem.Store
	path string
	late func(ctx context.Context) error
	done *bool
}

func (l lateEvidence) Items() port.ItemStore { return lateItems{l.Store.Items(), l} }

type lateItems struct {
	port.ItemStore
	l lateEvidence
}

func (i lateItems) Delete(ctx context.Context, k string, c bool, path string) (port.DeleteResult, error) {
	if path == i.l.path && !*i.l.done {
		*i.l.done = true
		if err := i.l.late(ctx); err != nil {
			return port.DeleteResult{}, err
		}
	}
	return i.ItemStore.Delete(ctx, k, c, path)
}

// TestUnitMoveTakesLateEvidence: the repository's first evidence, created
// while the move of its subject waits for the subject's lock, goes with
// the subject. A move that looked for the evidence folder before it had
// deleted the source would leave the evidence at a path that is gone.
func TestUnitMoveTakesLateEvidence(t *testing.T) {
	w := newWorld(t)
	w.must("app/a.jar", "one")
	folder := artapi.EvidenceSubjectFolder("app/a.jar")
	doc := "/" + sums("one").SHA256 + "/slsa-1-0a0a0a0a.json"
	done := false
	w.svc.Store = lateEvidence{Store: w.db, path: "app/a.jar", done: &done, late: func(ctx context.Context) error {
		return w.svc.PutEvidence(ctx, w.loc, artapi.EvidenceFile{
			Path: folder + doc, Content: []byte("late"), CreatedBy: "server",
			Properties: map[string][]string{artapi.EvidenceSubjectProperty: {"app/a.jar"}, "evidence.verdict": {docVerdict}},
		})
	}}
	res := w.transfer(Transfer{
		From: Target{Repo: w.loc, Path: "app/a.jar"}, To: Target{Repo: w.loc, Path: "lib/a.jar"}, Move: true, By: "bob",
	})
	if !done || res.Files != 1 || res.Failed != 0 {
		t.Fatalf("evidence created: %v, the move reports %+v", done, res)
	}
	to := artapi.EvidenceSubjectFolder("lib/a.jar") + doc
	if got := w.holds(w.loc, folder+doc, to); !slices.Equal(got, []string{to}) {
		t.Errorf("after the move the evidence is at %q, want only %q", got, to)
	}
	if n := w.refs(sums("late").SHA256); n != 1 {
		t.Errorf("the evidence's content has %d references, want 1", n)
	}
}

// TestUnitRestoreEvidence: a trashed evidence file returns as it was
// trashed, at the path given and naming the subject given, with its trash
// entry's reference and no restore property. A path that already holds
// the same content keeps its file and the entry's reference is released;
// other content there, and a path outside the folder, are refused.
func TestUnitRestoreEvidence(t *testing.T) {
	ctx := t.Context()
	w, f := feedWorld(t)
	other := w.addRepo(repo.Config{Key: "other", Class: repo.Local})
	read := watchEvents(t, w)
	e := w.evidenced(w.loc, "app/a.jar", "one")
	if _, err := w.svc.Delete(ctx, Target{Repo: w.loc, Path: "app/a.jar"}, "alice"); err != nil {
		t.Fatal(err)
	}
	entries, err := w.db.Trash().Find(ctx, "libs", e.doc)
	if err != nil || len(entries) != 1 {
		t.Fatalf("the trashed document: %v, %v", entries, err)
	}
	rec := entries[0].Record
	sha := evidenceSHA("libs", e.doc)
	to := e.below("lib/a.jar")
	f.heard()
	before := len(read())

	// The trash can calls it inside the restore's transaction, which the
	// event needs.
	restore := func(path string, rec model.TrashRecord) error {
		return w.svc.Store.Tx(ctx, func(ctx context.Context) error {
			return w.svc.RestoreEvidence(ctx, Target{Repo: other, Path: path}, rec, "lib/a.jar")
		})
	}
	if err := restore(to.doc, rec); err != nil {
		t.Fatal(err)
	}
	got, ok := w.get(other, to.doc)
	if !ok || got.Actual.SHA256 != sha || got.CreatedBy != "server" || !got.Created.Equal(rec.Item.Created) {
		t.Fatalf("the restored document is %+v, %v", got, ok)
	}
	want := model.Properties{artapi.EvidenceSubjectProperty: {"lib/a.jar"}, "evidence.verdict": {docVerdict}}
	if props := w.propsIn(other, to.doc); len(props) != 2 || !slices.Equal(props[artapi.EvidenceSubjectProperty], want[artapi.EvidenceSubjectProperty]) ||
		!slices.Equal(props["evidence.verdict"], want["evidence.verdict"]) {
		t.Errorf("the restored document's properties are %v, want %v", props, want)
	}
	if n := w.refs(sha); n != 1 {
		t.Errorf("the restored document's content has %d references, want the one its entry held", n)
	}
	files, topics := evidenceEvents(t, read()[before:])
	if !slices.Equal(files, []string{"other:" + to.doc}) || len(topics) != 0 {
		t.Errorf("events: evidence files %q and topics %q", files, topics)
	}
	wantHeard(t, f, "put "+to.doc)

	// A second entry of the same document, as a second deletion leaves:
	// its reference has no file to go to.
	if _, err := w.db.Blobs().Ref(ctx, blob.Blob{Checksums: rec.Item.Actual, Size: rec.Item.Size, Created: at}, 1); err != nil {
		t.Fatal(err)
	}
	if err := restore(to.doc, rec); err != nil {
		t.Fatal(err)
	}
	if n := w.refs(sha); n != 1 {
		t.Errorf("a restore onto the same document left %d references, want 1", n)
	}
	wantHeard(t, f)

	w.svc.Store = probed{Store: w.db, fail: func(op, what string) bool { return op == "unref" && what == sha }}
	if err := restore(to.doc, rec); !errors.Is(err, errBoom) {
		t.Errorf("a release that fails: %v", err)
	}
	w.svc.Store = w.db

	clash := rec
	clash.Item.Actual.SHA256 = sums("something else").SHA256
	if err := restore(to.doc, clash); !errors.Is(err, ErrConflict) {
		t.Errorf("a restore onto another document: %v, want a conflict", err)
	}
	if err := restore("lib/doc.json", rec); !errors.Is(err, kernel.ErrInvalid) {
		t.Errorf("a restore outside the folder: %v, want an invalid path", err)
	}
	// A record without properties, as a trashed folder's file can be,
	// returns without any.
	bare := model.TrashRecord{Item: rec.Item}
	if err := restore(to.hidden, bare); err != nil {
		t.Fatal(err)
	}
	if props := w.propsIn(other, to.hidden); len(props) != 0 {
		t.Errorf("a record without properties was restored with %v", props)
	}
}

// TestUnitEvidenceFileInfo: the port's read of a file gives its digest,
// size, creator and properties without content; nothing at the path, a
// folder, a path outside the folder and a repository that keeps no
// evidence are all not found.
func TestUnitEvidenceFileInfo(t *testing.T) {
	ctx := t.Context()
	w := newWorld(t)
	e := w.evidenced(w.loc, "app/a.jar", "one")
	got, err := w.svc.EvidenceFileInfo(ctx, w.loc, "/"+e.doc)
	if err != nil {
		t.Fatal(err)
	}
	content := e.doc + " of libs"
	if got.Repository != "libs" || got.Path != e.doc || got.SHA256 != sums(content).SHA256 || got.Size != int64(len(content)) ||
		got.CreatedBy != "server" || got.Content != nil || !slices.Equal(got.Properties["evidence.verdict"], []string{docVerdict}) {
		t.Errorf("the file is %+v", got)
	}
	virtual := repo.Config{Key: "virt", Class: repo.Virtual}
	for name, read := range map[string]func() error{
		"nothing at the path":  func() error { _, err := w.svc.EvidenceFileInfo(ctx, w.loc, e.doc+".gone"); return err },
		"a folder":             func() error { _, err := w.svc.EvidenceFileInfo(ctx, w.loc, e.folder); return err },
		"outside the folder":   func() error { _, err := w.svc.EvidenceFileInfo(ctx, w.loc, "app/a.jar"); return err },
		"a virtual repository": func() error { _, err := w.svc.EvidenceFileInfo(ctx, virtual, e.doc); return err },
		"a cache without it": func() error {
			_, err := w.svc.EvidenceFileInfo(ctx, repo.Config{Key: "up", Class: repo.Remote}, e.doc)
			return err
		},
		"the folder's own path": func() error { _, err := w.svc.EvidenceFileInfo(ctx, w.loc, artapi.EvidenceFolder); return err },
	} {
		if err := read(); !errors.Is(err, kernel.ErrNotFound) {
			t.Errorf("%s: %v, want not found", name, err)
		}
	}
	w.svc.Store = probed{Store: w.db, fail: func(op, what string) bool { return op == "properties" && what == e.doc }}
	if _, err := w.svc.EvidenceFileInfo(ctx, w.loc, e.doc); !errors.Is(err, errBoom) {
		t.Errorf("unreadable properties: %v", err)
	}
}

// TestUnitEvidenceFileEventsOfAMember: an evidence file a federated member
// wrote, changed or deleted publishes evidence_file.changed, by which the
// evidence module judges and indexes it, and no artifact or property event
// a webhook would see. The verdict the member sent is not stored. The
// server's own removal of an evidence file publishes the internal topic.
func TestUnitEvidenceFileEventsOfAMember(t *testing.T) {
	ctx := t.Context()
	w := newWorld(t)
	read := watchEvents(t, w)
	held := w.must("held.txt", "evidence of a member")
	change := artapi.ItemChange{
		Repository: "libs", Path: ".evidence/aa/bb/doc.json", Size: held.Size, Actual: held.Actual, Original: held.Original,
		Created: at, Modified: at, CreatedBy: "peer", ModifiedBy: "peer", Properties: map[string][]string{"evidence.verdict": {docVerdict}},
	}
	before := len(read())
	if err := w.svc.ApplyFederated(ctx, w.loc, change); err != nil {
		t.Fatal(err)
	}
	change.Properties = map[string][]string{"evidence.verdict": {docVerdict}, "evidence.revocation": {`{"revoked_at":"2026-10-13T12:00:00Z"}`}}
	if err := w.svc.ApplyFederated(ctx, w.loc, change); err != nil {
		t.Fatal(err)
	}
	if got := w.propsIn(w.loc, change.Path)["evidence.revocation"]; len(got) != 1 {
		t.Fatalf("the member's property change was not applied: %v", got)
	}
	if got := w.propsIn(w.loc, change.Path)["evidence.verdict"]; len(got) != 0 {
		t.Fatalf("the verdict a member sent was stored: %v", got)
	}
	if err := w.svc.DeleteFederated(ctx, w.loc, change.Path, false, false); err != nil {
		t.Fatal(err)
	}
	// The file, its revocation and its removal: one event each.
	member := "libs:" + change.Path
	if files, topics := evidenceEvents(t, read()[before:]); !slices.Equal(files, []string{member, member, member}) || len(topics) != 0 {
		t.Errorf("a member's evidence file published evidence files %q and topics %q", files, topics)
	}

	if err := w.svc.PutEvidence(ctx, w.loc, artapi.EvidenceFile{Path: ".evidence/cc/doc.json", Content: []byte("own"), CreatedBy: "server"}); err != nil {
		t.Fatal(err)
	}
	before = len(read())
	if _, err := w.svc.Purge(ctx, Target{Repo: w.loc, Path: ".evidence/cc"}); err != nil {
		t.Fatal(err)
	}
	files, topics := evidenceEvents(t, read()[before:])
	if !slices.Equal(files, []string{"libs:.evidence/cc/doc.json"}) || len(topics) != 0 {
		t.Errorf("the server's removal published evidence files %q and topics %q", files, topics)
	}
	if !artifactevents.IsEvidenceFile(model.Item{RepoKey: "libs", Name: ".evidence/cc/doc.json"}) ||
		!artifactevents.IsEvidenceFile(model.Item{RepoKey: "up", Cached: true, Name: ".evidence/cc/doc.json"}) ||
		artifactevents.IsEvidenceFile(model.Item{RepoKey: "up", Cached: true, Name: "cc/doc.json"}) ||
		artifactevents.IsEvidenceFile(model.Item{RepoKey: "libs", Name: ".evidence/cc", Folder: true}) {
		t.Error("IsEvidenceFile misjudges a file, a cached file or a folder")
	}
}
