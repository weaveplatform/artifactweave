package lifecycle_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"maps"
	"reflect"
	"strings"
	"testing"
	"time"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	evinmem "github.com/weaveplatform/artifactweave/internal/evidence/adapters/inmem"
	evidenceapi "github.com/weaveplatform/artifactweave/internal/evidence/api"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/facts"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/lifecycle"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/port"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/register"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/events"
	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
	"github.com/weaveplatform/artifactweave/internal/platform/tx/memtx"
)

var errBoom = errors.New("boom")

const (
	subjectSHA = "8f434346648f6b96df89dda901c5176b10a6d83961dd3c1ac88b59b2dc327aa4"
	docSHA     = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	attSHA     = "fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210"
	docName    = "sbom-1774941164937-01234567.json"
)

// files is the artifacts module's evidence files: what each path holds,
// and the paths it was asked for.
type files struct {
	held  map[string]artifactsapi.EvidenceFile
	fail  error
	asked []string
	// failAt fails only the read of that number, counted from 1, with
	// fail; 0 fails every read.
	failAt int
	// content is the bytes Open gives; a file without any cannot be
	// opened. openFail and setFail fail Open and SetProperties.
	content           map[string][]byte
	openFail, setFail error
	// opened counts Open; sets lists the files SetProperties wrote.
	opened int
	sets   []string
	// onOpen runs as a file is opened: what changes while the judge reads.
	onOpen func()
}

func (f *files) Open(_ context.Context, repository, path string) (io.ReadCloser, error) {
	f.opened++
	if f.onOpen != nil {
		f.onOpen()
	}
	if f.openFail != nil {
		return nil, f.openFail
	}
	raw, ok := f.content[repository+":"+path]
	if !ok {
		return nil, kernel.ErrNotFound
	}
	return io.NopCloser(bytes.NewReader(raw)), nil
}

func (f *files) SetProperties(_ context.Context, repository, path string, set map[string][]string) error {
	if f.setFail != nil {
		return f.setFail
	}
	file, ok := f.held[repository+":"+path]
	if !ok {
		return kernel.ErrNotFound
	}
	file.Properties = maps.Clone(file.Properties)
	for k, v := range set {
		if len(v) == 0 {
			delete(file.Properties, k)
			continue
		}
		file.Properties[k] = v
	}
	f.held[repository+":"+path] = file
	f.sets = append(f.sets, repository+":"+path)
	return nil
}

func (f *files) File(_ context.Context, repository, path string) (artifactsapi.EvidenceFile, error) {
	f.asked = append(f.asked, repository+":"+path)
	if f.fail != nil && (f.failAt == 0 || f.failAt == len(f.asked)) {
		return artifactsapi.EvidenceFile{}, f.fail
	}
	file, ok := f.held[repository+":"+path]
	if !ok {
		return artifactsapi.EvidenceFile{}, kernel.ErrNotFound
	}
	return file, nil
}

// put stores the document of e as the evidence module writes it.
func (f *files) put(e evidenceapi.Evidence) {
	f.held[e.Subject.Repository+":"+e.Path] = artifactsapi.EvidenceFile{
		Repository: e.Subject.Repository, Path: e.Path, SHA256: e.SHA256, Size: e.Size, Properties: facts.Of(e),
	}
}

// store is an evidence store that counts its writes and fails the calls
// named in fail.
type store struct {
	*evinmem.Store
	fail             map[string]error
	creates, deletes int
}

func (s *store) EvidenceRecords() port.EvidenceStore { return records{s.Store.EvidenceRecords(), s} }

type records struct {
	port.EvidenceStore
	s *store
}

func (r records) ByID(ctx context.Context, id string) (evidenceapi.Evidence, error) {
	if err := r.s.fail["byID"]; err != nil {
		return evidenceapi.Evidence{}, err
	}
	return r.EvidenceStore.ByID(ctx, id) //nolint:wrapcheck // test double
}

func (r records) Search(ctx context.Context, q evidenceapi.Query, p kernel.Page) ([]evidenceapi.Evidence, string, error) {
	if err := r.s.fail["search"]; err != nil {
		return nil, "", err
	}
	return r.EvidenceStore.Search(ctx, q, p) //nolint:wrapcheck // test double
}

func (r records) Reactivate(ctx context.Context, id string, v evidenceapi.Verdict) error {
	if err := r.s.fail["reactivate"]; err != nil {
		return err
	}
	return r.EvidenceStore.Reactivate(ctx, id, v) //nolint:wrapcheck // test double
}

func (r records) Create(ctx context.Context, e evidenceapi.Evidence) error {
	if err := r.s.fail["create"]; err != nil {
		return err
	}
	r.s.creates++
	return r.EvidenceStore.Create(ctx, e) //nolint:wrapcheck // test double
}

func (r records) Delete(ctx context.Context, id string) error {
	if err := r.s.fail["delete"]; err != nil {
		return err
	}
	r.s.deletes++
	return r.EvidenceStore.Delete(ctx, id) //nolint:wrapcheck // test double
}

type world struct {
	t     *testing.T
	st    *store
	files *files
	log   *bytes.Buffer
	r     lifecycle.Reconciler
}

func newWorld(t *testing.T) *world {
	t.Helper()
	w := &world{
		t: t, st: &store{Store: evinmem.New(memtx.New()), fail: map[string]error{}},
		files: &files{held: map[string]artifactsapi.EvidenceFile{}, content: map[string][]byte{}}, log: &bytes.Buffer{},
	}
	w.r = lifecycle.Reconciler{Store: w.st, Files: w.files, Log: slog.New(slog.NewTextHandler(w.log, nil))}
	return w
}

func (w *world) reconcile(e evidenceapi.Evidence) {
	w.t.Helper()
	if err := w.r.Reconcile(w.t.Context(), e.Subject.Repository, e.Path); err != nil {
		w.t.Fatal(err)
	}
}

// record reads the record at id, and whether there is one.
func (w *world) record(id string) (evidenceapi.Evidence, bool) {
	w.t.Helper()
	e, err := w.st.Store.EvidenceRecords().ByID(w.t.Context(), id)
	if errors.Is(err, kernel.ErrNotFound) {
		return e, false
	}
	if err != nil {
		w.t.Fatal(err)
	}
	return e, true
}

// asStored is e with its times as a store keeps them.
func asStored(e evidenceapi.Evidence) evidenceapi.Evidence {
	e.CreatedAt = e.CreatedAt.UTC().Truncate(time.Microsecond)
	e.RevokedAt = e.RevokedAt.UTC().Truncate(time.Microsecond)
	e.Verdict.DecidedAt = e.Verdict.DecidedAt.UTC().Truncate(time.Microsecond)
	if len(e.Attachments) == 0 {
		e.Attachments = nil
	}
	return e
}

// wantRecord fails unless the record of want is stored and equals it.
func (w *world) wantRecord(want evidenceapi.Evidence) {
	w.t.Helper()
	got, ok := w.record(want.ID)
	if !ok {
		w.t.Fatalf("no record at %s:%s", want.Subject.Repository, want.Path)
	}
	if got, want := asStored(got), asStored(want); !reflect.DeepEqual(got, want) {
		w.t.Fatalf("the record is\n%+v\nwant\n%+v", got, want)
	}
}

// at returns e as the evidence at the same document name of the subject
// at path of repository, which is where a copy of the subject takes it.
func at(e evidenceapi.Evidence, repository, path string) evidenceapi.Evidence {
	folder := register.Folder(path, e.Subject.SHA256)
	e.Subject.Repository, e.Subject.Path = repository, path
	e.Path = folder + "/" + e.Name
	e.ID = register.ID(repository, e.Path)
	attachments := make([]evidenceapi.Attachment, len(e.Attachments))
	for i, a := range e.Attachments {
		a.Path = register.AttachmentPath(folder, a.SHA256, a.Name)
		attachments[i] = a
	}
	e.Attachments = attachments
	return e
}

// evidence is a record with every field a document's properties carry,
// its times finer than a store keeps.
func evidence() evidenceapi.Evidence {
	created := time.Date(2026, 3, 1, 12, 0, 0, 123456789, time.UTC)
	e := evidenceapi.Evidence{
		Subject: evidenceapi.Subject{Type: evidenceapi.SubjectArtifact, SHA256: subjectSHA},
		Name:    docName, SHA256: docSHA, Size: 321,
		PredicateType: "https://slsa.dev/provenance/v1", PredicateSlug: "slsa-provenance", PredicateCategory: "Workflow",
		ProviderID: "scanner", Stage: "PROD", CreatedAt: created, CreatedBy: "alice",
		Attachments: []evidenceapi.Attachment{{Name: "report.pdf", SHA256: attSHA, Type: "application/pdf"}},
		Verdict: evidenceapi.Verdict{
			Signature: evidenceapi.SignatureValid, KeyAlias: "signer", KeyFingerprint: "fp",
			DecidedAt: created.Add(time.Second),
		},
	}
	return at(e, "libs-local", "org/app.jar")
}

// entity is evidence about the entity checkout of type service, held in
// repository with the scope given.
func entity(repository, project, application string) evidenceapi.Evidence {
	e := evidence()
	e.Subject.Type, e.Subject.EntityType, e.Subject.EntityID = evidenceapi.SubjectEntity, "service", "checkout"
	e.Subject.Project, e.Subject.Application = project, application
	return at(e, repository, register.EntityPath("service", "checkout"))
}

// TestUnitEvidenceReconcile: the record of a document is made what the
// file is now, whatever the record was and however often or in whatever
// order the file's events arrive.
func TestUnitEvidenceReconcile(t *testing.T) {
	t.Run("a file and no record", func(t *testing.T) {
		w := newWorld(t)
		e := evidence()
		w.files.put(e)
		w.reconcile(e)
		w.wantRecord(e)
		// A repeated event finds the record equal and writes nothing.
		w.reconcile(e)
		w.wantRecord(e)
		if w.st.creates != 1 || w.st.deletes != 0 {
			t.Errorf("two events of one file made %d creates and %d deletes, want one create", w.st.creates, w.st.deletes)
		}
	})
	t.Run("a file and a record that differs", func(t *testing.T) {
		w := newWorld(t)
		e := evidence()
		w.files.put(e)
		w.reconcile(e)
		revoked := e
		revoked.RevokedBy, revoked.RevokedAt = "bob", time.Date(2026, 3, 2, 9, 0, 0, 987654321, time.UTC)
		w.files.put(revoked)
		w.reconcile(e)
		w.wantRecord(revoked)
		// Reactivated: the revocation property is gone and the verdict is
		// the new upload's.
		again := e
		again.Verdict = evidenceapi.Verdict{Signature: evidenceapi.SignatureUnchecked, Reason: evidenceapi.ReasonUnknownKey}
		w.files.put(again)
		w.reconcile(e)
		w.wantRecord(again)
		if w.st.creates != 3 || w.st.deletes != 2 {
			t.Errorf("three states made %d creates and %d deletes, want 3 and 2", w.st.creates, w.st.deletes)
		}
	})
	t.Run("no file", func(t *testing.T) {
		w := newWorld(t)
		e := evidence()
		w.files.put(e)
		w.reconcile(e)
		delete(w.files.held, e.Subject.Repository+":"+e.Path)
		w.reconcile(e)
		if _, ok := w.record(e.ID); ok {
			t.Error("the record outlived its file")
		}
		// Neither a file nor a record: the state wanted already.
		w.reconcile(e)
		if w.st.deletes != 1 {
			t.Errorf("%d deletes, want one", w.st.deletes)
		}
	})
	t.Run("a moved document", func(t *testing.T) {
		w := newWorld(t)
		e := evidence()
		e.RevokedBy, e.RevokedAt = "bob", time.Date(2026, 3, 2, 9, 0, 0, 0, time.UTC)
		w.files.put(e)
		w.reconcile(e)
		// The artifacts module moves the file with its properties and
		// rewrites the subject's path alone.
		moved := at(e, "releases-local", "final/app.jar")
		was := w.files.held[e.Subject.Repository+":"+e.Path]
		props := maps.Clone(was.Properties)
		props[facts.Subject] = []string{"final/app.jar"}
		delete(w.files.held, e.Subject.Repository+":"+e.Path)
		w.files.held["releases-local:"+moved.Path] = artifactsapi.EvidenceFile{
			Repository: "releases-local", Path: moved.Path, SHA256: was.SHA256, Size: was.Size, Properties: props,
		}
		// The target's event first, the source's second, each twice.
		for _, ev := range []evidenceapi.Evidence{moved, e, e, moved} {
			w.reconcile(ev)
		}
		if _, ok := w.record(e.ID); ok {
			t.Error("the old id still answers after the move")
		}
		// Equal to the original in every field its place does not decide.
		w.wantRecord(moved)
		if moved.ID == e.ID || moved.CreatedBy != e.CreatedBy || !moved.CreatedAt.Equal(e.CreatedAt) || moved.Verdict != e.Verdict {
			t.Fatalf("the test's moved record is not the original elsewhere: %+v", moved)
		}
	})
	t.Run("reordered events", func(t *testing.T) {
		e := evidence()
		copied := at(e, "releases-local", "final/app.jar")
		gone := at(e, "libs-local", "old/app.jar")
		orders := [][]evidenceapi.Evidence{
			{e, copied, gone},
			{gone, copied, e},
			{copied, copied, gone, e, gone, e, copied},
		}
		for _, order := range orders {
			w := newWorld(t)
			// A record whose file was removed since, and two files.
			if err := w.st.Store.EvidenceRecords().Create(t.Context(), asStored(gone)); err != nil {
				t.Fatal(err)
			}
			w.files.put(e)
			w.files.put(copied)
			for _, ev := range order {
				w.reconcile(ev)
			}
			w.wantRecord(e)
			w.wantRecord(copied)
			if _, ok := w.record(gone.ID); ok {
				t.Errorf("the record of the removed file is left after %d events", len(order))
			}
		}
	})
	t.Run("the entity rule", func(t *testing.T) {
		w := newWorld(t)
		// In its scope's repository an entity keeps its project.
		own := entity("proj-service-entity", "proj", "")
		w.files.put(own)
		w.reconcile(own)
		w.wantRecord(own)
		// Copied to another scope's repository the record names no project.
		elsewhere := entity("other-service-entity", "proj", "")
		w.files.put(elsewhere)
		w.reconcile(elsewhere)
		unscoped := elsewhere
		unscoped.Subject.Project = ""
		w.wantRecord(unscoped)
		app := entity("shop-service-entity", "", "shop")
		w.files.put(app)
		w.reconcile(app)
		w.wantRecord(app)

		// Copied to an ordinary path, to another type's folder and, for a
		// file's evidence, into the entities folder: a file and no record.
		ordinary := at(own, "proj-service-entity", "org/checkout")
		otherType := at(own, "proj-service-entity", register.EntityPath("team", "checkout"))
		file := at(evidence(), "proj-service-entity", register.EntityPath("service", "checkout"))
		file.Name = "other-" + docName
		file = at(file, file.Subject.Repository, file.Subject.Path)
		for name, misplaced := range map[string]evidenceapi.Evidence{
			"an entity at an ordinary path": ordinary, "an entity under another type": otherType, "a file in the entities folder": file,
		} {
			w.files.put(misplaced)
			w.reconcile(misplaced)
			if _, ok := w.record(misplaced.ID); ok {
				t.Errorf("%s has a record", name)
			}
		}
		// A record that is there, as one written before the file was
		// moved onto the path, is deleted.
		if err := w.st.Store.EvidenceRecords().Create(t.Context(), asStored(ordinary)); err != nil {
			t.Fatal(err)
		}
		w.reconcile(ordinary)
		if _, ok := w.record(ordinary.ID); ok {
			t.Error("a misplaced entity's record was left")
		}
		// Moved back, it is indexed again.
		w.reconcile(own)
		w.wantRecord(own)
	})
	t.Run("files that are skipped", func(t *testing.T) {
		w := newWorld(t)
		e := evidence()
		ctx := t.Context()
		for _, p := range []string{
			e.Attachments[0].Path, "org/app.jar", ".evidence", register.Folder("org/app.jar", subjectSHA),
			register.Folder("org/app.jar", subjectSHA) + "/",
		} {
			if err := w.r.Reconcile(ctx, "libs-local", p); err != nil {
				t.Errorf("%s: %v", p, err)
			}
		}
		if len(w.files.asked) != 0 {
			t.Errorf("paths that are no document's were read: %q", w.files.asked)
		}
		// A federated member's document has no verdict of this server's.
		w.files.put(e)
		file := w.files.held["libs-local:"+e.Path]
		file.Properties = maps.Clone(file.Properties)
		delete(file.Properties, facts.Verdict)
		w.files.held["libs-local:"+e.Path] = file
		w.reconcile(e)
		// Properties that do not parse are logged, and no error holds the
		// consumer back.
		broken := at(e, "libs-local", "org/broken.jar")
		w.files.put(broken)
		file = w.files.held["libs-local:"+broken.Path]
		file.Properties = maps.Clone(file.Properties)
		file.Properties[facts.Record] = []string{"{not json"}
		w.files.held["libs-local:"+broken.Path] = file
		w.reconcile(broken)
		if w.st.creates != 0 {
			t.Errorf("a file without a verdict or with a broken record was indexed: %d creates", w.st.creates)
		}
		if logged := w.log.String(); !strings.Contains(logged, "not indexed") || !strings.Contains(logged, broken.Path) ||
			strings.Contains(logged, e.Path+" ") {
			t.Errorf("the log is %q, want the broken file named once and the unjudged one not at all", logged)
		}
	})
	t.Run("store faults", func(t *testing.T) {
		e := evidence()
		for name, tc := range map[string]struct {
			fail    string
			prepare func(w *world)
		}{
			"reading the file":          {"file", func(w *world) { w.files.put(e) }},
			"reading the record":        {"byID", func(w *world) { w.files.put(e) }},
			"creating the record":       {"create", func(w *world) { w.files.put(e) }},
			"reading a record to drop":  {"byID", func(*world) {}},
			"deleting a record to drop": {"delete", func(w *world) { w.files.put(e); w.reconcile(e); delete(w.files.held, "libs-local:"+e.Path) }},
			"deleting a record to replace": {"delete", func(w *world) {
				w.files.put(e)
				w.reconcile(e)
				changed := e
				changed.Stage = "DEV"
				w.files.put(changed)
			}},
		} {
			w := newWorld(t)
			tc.prepare(w)
			if tc.fail == "file" {
				w.files.fail = errBoom
			} else {
				w.st.fail[tc.fail] = errBoom
			}
			if err := w.r.Reconcile(t.Context(), "libs-local", e.Path); !errors.Is(err, errBoom) {
				t.Errorf("%s: %v, want the fault, for the bus to retry", name, err)
			}
		}
	})
}

// bus records what a reconciler subscribes.
type bus struct {
	topic, consumer string
	handler         events.Handler
	fail            error
}

func (b *bus) Subscribe(topic, consumer string, handler events.Handler) error {
	b.topic, b.consumer, b.handler = topic, consumer, handler
	return b.fail
}

// TestUnitEvidenceSubscription: the reconciler subscribes its one topic
// under its stored consumer name; a delivery reconciles the file its
// payload names, and a payload that names none is logged and acknowledged.
func TestUnitEvidenceSubscription(t *testing.T) {
	w := newWorld(t)
	b := &bus{}
	if err := w.r.Subscribe(b); err != nil {
		t.Fatal(err)
	}
	// The name is stored with the consumer's position: changing it loses the position.
	if lifecycle.Consumer != "evidence.lifecycle" {
		t.Fatalf("the consumer is named %q", lifecycle.Consumer)
	}
	if b.topic != artifactsapi.EvidenceFileChanged || b.consumer != lifecycle.Consumer {
		t.Fatalf("subscribed %q as %q", b.topic, b.consumer)
	}
	e := evidence()
	w.files.put(e)
	payload, err := json.Marshal(artifactsapi.EvidenceFileEvent{Repository: e.Subject.Repository, Path: e.Path})
	if err != nil {
		t.Fatal(err)
	}
	deliver := func(h events.Handler, payload []byte) error {
		return h(t.Context(), events.Delivery{Consumer: lifecycle.Consumer, Event: outbox.Event{Origin: "here", Seq: 7, Payload: payload}})
	}
	if err := deliver(b.handler, payload); err != nil {
		t.Fatal(err)
	}
	w.wantRecord(e)
	for _, unreadable := range []string{`{`, `{"repository":"libs-local"}`, `{"path":"` + e.Path + `"}`, `null`} {
		w.log.Reset()
		if err := deliver(b.handler, []byte(unreadable)); err != nil {
			t.Errorf("payload %s: %v, want it acknowledged", unreadable, err)
		}
		if !strings.Contains(w.log.String(), "skipped") || !strings.Contains(w.log.String(), "seq=7") {
			t.Errorf("payload %s logged %q", unreadable, w.log.String())
		}
	}
	// A store fault is the handler's error: the bus retries the event.
	w.st.fail["byID"] = errBoom
	if err := deliver(b.handler, payload); !errors.Is(err, errBoom) {
		t.Errorf("a store fault: %v", err)
	}

	// Without a logger the default one takes the message.
	plain := lifecycle.Reconciler{Store: w.st, Files: w.files}
	silent := &bus{}
	if err := plain.Subscribe(silent); err != nil {
		t.Fatal(err)
	}
	if err := deliver(silent.handler, []byte(`{`)); err != nil {
		t.Errorf("without a logger: %v", err)
	}
	if err := plain.Subscribe(&bus{fail: errBoom}); !errors.Is(err, errBoom) {
		t.Errorf("a bus that refuses: %v", err)
	}
}
