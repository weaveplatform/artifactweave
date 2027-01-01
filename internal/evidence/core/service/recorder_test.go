package service_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	evidenceapi "github.com/weaveplatform/artifactweave/internal/evidence/api"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/facts"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/port"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/register"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/service"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// removable is the world's files with the two removals, which the world's
// own do nothing for.
type removable struct {
	*files
	err error
}

func (r removable) Delete(_ context.Context, repository, p string) error {
	if r.err != nil {
		return r.err
	}
	key := repository + "/" + p
	if _, ok := r.stored[key]; !ok {
		return kernel.ErrNotFound
	}
	delete(r.stored, key)
	return nil
}

func (r removable) DeleteFolder(_ context.Context, repository, p string) error {
	if r.err != nil {
		return r.err
	}
	found := false
	for key := range r.stored {
		if strings.HasPrefix(key, repository+"/"+p+"/") {
			delete(r.stored, key)
			found = true
		}
	}
	if !found {
		return kernel.ErrNotFound
	}
	return nil
}

// recorderStore is a store whose records fail the call named.
type recorderStore struct {
	port.Store
	call string
}

func (f recorderStore) EvidenceRecords() port.EvidenceStore {
	return recorderRecords{f.Store.EvidenceRecords(), f.call}
}

type recorderRecords struct {
	port.EvidenceStore
	call string
}

func (f recorderRecords) Create(ctx context.Context, e evidenceapi.Evidence) error {
	if f.call == "create" {
		return errBoom
	}
	return f.EvidenceStore.Create(ctx, e) //nolint:wrapcheck // test double
}

func (f recorderRecords) Search(ctx context.Context, q evidenceapi.Query, p kernel.Page) ([]evidenceapi.Evidence, string, error) {
	if f.call == "search" {
		return nil, "", errBoom
	}
	return f.EvidenceStore.Search(ctx, q, p) //nolint:wrapcheck // test double
}

func (f recorderRecords) Delete(ctx context.Context, id string) error {
	if f.call == "delete" {
		return errBoom
	}
	return f.EvidenceStore.Delete(ctx, id) //nolint:wrapcheck // test double
}

// TestUnitRecorder: a generated document is stored in its subject's folder
// with a record that is never verified, though the key that signed it is a
// trusted one. A name that is taken is a conflict that stores nothing and
// leaves the caller's transaction usable; a document that is no statement
// about the file is refused. A removal takes the one document named, and
// the removal of a subject every document about it.
func TestUnitRecorder(t *testing.T) {
	w, _ := bundleWorld(t)
	ctx := t.Context()
	r := service.Recorder{Store: w.st, Files: removable{files: w.files}}
	created := clock.Add(1234567 * time.Nanosecond)
	generated := func(name, extra string) evidenceapi.Generated {
		return evidenceapi.Generated{
			Repository: bundleRepo, SubjectPath: statementPath, Name: name,
			Envelope: w.envelope(statement(sha("the statement"), extra), "signer", ""),
			KeyAlias: "signer", ProviderID: "jfrog", CreatedBy: "alice", CreatedAt: created,
		}
	}
	g := generated("promotion-1.json", `,"stage":"DEV"`)
	got, err := r.Record(ctx, g)
	if err != nil {
		t.Fatal(err)
	}
	p := register.Folder(statementPath, sha("the statement")) + "/promotion-1.json"
	at := created.Truncate(time.Microsecond)
	want := evidenceapi.Evidence{
		ID: register.ID(bundleRepo, p), Name: "promotion-1.json", Path: p, SHA256: sha(string(g.Envelope)), Size: int64(len(g.Envelope)),
		Subject: evidenceapi.Subject{
			Type: evidenceapi.SubjectReleaseBundle, Repository: bundleRepo, Path: statementPath, SHA256: sha("the statement"),
		},
		PredicateType: slsa, PredicateSlug: "slsa-provenance", PredicateCategory: register.Category("slsa-provenance"),
		ProviderID: "jfrog", Stage: "DEV", CreatedAt: at, CreatedBy: "alice", Generated: true,
		Verdict: evidenceapi.Verdict{
			Signature: evidenceapi.SignatureUnchecked, KeyAlias: "signer", Reason: evidenceapi.ReasonGenerated, DecidedAt: at,
		},
	}
	if !reflect.DeepEqual(got, want) || got.Verdict.Verified() {
		t.Fatalf("recorded\n%+v, want\n%+v", got, want)
	}
	file := w.files.stored[bundleRepo+"/"+p]
	if string(file.Content) != string(g.Envelope) || file.CreatedBy != "alice" || !reflect.DeepEqual(file.Properties, facts.Of(want)) {
		t.Fatalf("the file is %+v", file)
	}

	// Posted again by a client once it was revoked, it keeps its verdict.
	if err := w.svc.Revoke(keeper(), bundleRepo, statementPath, "promotion-1.json"); err != nil {
		t.Fatal(err)
	}
	if again, err := w.create(keeper(), bundleRepo, statementPath, g.Envelope); err != nil || !again.Generated || again.Verdict != want.Verdict {
		t.Fatalf("reactivated %+v, %v", again, err)
	}

	err = w.st.Tx(ctx, func(ctx context.Context) error {
		if _, err := r.Record(ctx, generated("promotion-1.json", "")); !errors.Is(err, kernel.ErrConflict) {
			t.Errorf("a name that is taken: %v, want kernel.ErrConflict", err)
		}
		_, err := r.Record(ctx, generated("promotion-2.json", `,"stage":"QA"`))
		return err
	})
	if err != nil || len(w.records()) != 2 {
		t.Fatalf("a record after the conflict: %v, %d records", err, len(w.records()))
	}

	for name, change := range map[string]func(*evidenceapi.Generated){
		"no envelope":         func(g *evidenceapi.Generated) { g.Envelope = []byte("{}") },
		"other content":       func(g *evidenceapi.Generated) { g.Envelope = w.signed() },
		"a file not there":    func(g *evidenceapi.Generated) { g.SubjectPath = "app/9/release-bundle.json.evd" },
		"an ordinary subject": func(g *evidenceapi.Generated) { g.Repository, g.SubjectPath = "libs-local", subjectPath },
	} {
		g := generated("promotion-3.json", "")
		change(&g)
		wanted := kernel.ErrInvalid
		if name == "a file not there" {
			wanted = kernel.ErrNotFound
		}
		if _, err := r.Record(ctx, g); !errors.Is(err, wanted) {
			t.Errorf("%s: %v, want %v", name, err, wanted)
		}
	}
	ordinary := generated("generated.json", "")
	ordinary.Repository, ordinary.SubjectPath, ordinary.Envelope = "libs-local", subjectPath, w.signed()
	if e, err := r.Record(ctx, ordinary); err != nil || e.Subject.Type != evidenceapi.SubjectArtifact {
		t.Errorf("evidence about a file = %+v, %v", e, err)
	}

	for range 2 {
		if err := r.Remove(ctx, bundleRepo, statementPath, "promotion-1.json"); err != nil {
			t.Fatal(err)
		}
	}
	if _, kept := w.files.stored[bundleRepo+"/"+p]; kept || len(w.records()) != 2 {
		t.Fatalf("the removal kept the file (%v) or left %d records, want 2", kept, len(w.records()))
	}
	// The second time the subject itself is gone.
	for range 2 {
		if err := r.RemoveSubject(ctx, bundleRepo, statementPath); err != nil {
			t.Fatal(err)
		}
		delete(w.files.subjects, bundleRepo+"/"+statementPath)
	}
	if got := w.records(); len(got) != 1 || got[0].Subject.Repository != "libs-local" || len(w.files.stored) != 1 {
		t.Fatalf("the removal of the subject left the records %+v and %d files", got, len(w.files.stored))
	}
}

// TestUnitRecorderFaults: a store or a file that fails is the recorder's
// failure, and not the sentinel of an answer.
func TestUnitRecorderFaults(t *testing.T) {
	for name, arrange := range map[string]func(w *world, r *service.Recorder){
		"the files are read":   func(w *world, _ *service.Recorder) { w.files.fail["open"] = errBoom },
		"the file is stored":   func(w *world, _ *service.Recorder) { w.files.fail["put"] = errBoom },
		"the subject is held":  func(w *world, _ *service.Recorder) { w.files.fail["lock"] = errBoom },
		"the record is stored": func(w *world, r *service.Recorder) { r.Store = recorderStore{w.st, "create"} },
	} {
		w, _ := bundleWorld(t)
		r := service.Recorder{Store: w.st, Files: removable{files: w.files}}
		arrange(w, &r)
		if _, err := r.Record(t.Context(), evidenceapi.Generated{
			Repository: bundleRepo, SubjectPath: statementPath, Name: "promotion-1.json",
			Envelope: w.envelope(statement(sha("the statement"), ""), "signer", ""),
		}); !errors.Is(err, errBoom) {
			t.Errorf("a fault as %s: %v", name, err)
		}
	}
	// A conflict that is not the name's has failed the transaction, which a
	// taken name has not, so it is a fault.
	for _, at := range []string{"lock", "put"} {
		w, _ := bundleWorld(t)
		w.files.fail[at] = fmt.Errorf("changed meanwhile: %w", kernel.ErrConflict)
		r := service.Recorder{Store: w.st, Files: removable{files: w.files}}
		_, err := r.Record(t.Context(), evidenceapi.Generated{
			Repository: bundleRepo, SubjectPath: statementPath, Name: "promotion-1.json",
			Envelope: w.envelope(statement(sha("the statement"), ""), "signer", ""),
		})
		if errors.Is(err, kernel.ErrConflict) || !errors.Is(err, kernel.ErrStore) || !strings.Contains(err.Error(), "changed meanwhile") {
			t.Errorf("a conflict of %s: %v, want a fault of the store that names it", at, err)
		}
	}

	w, _ := bundleWorld(t)
	working := service.Recorder{Store: w.st, Files: removable{files: w.files}}
	if _, err := working.Record(t.Context(), evidenceapi.Generated{
		Repository: bundleRepo, SubjectPath: statementPath, Name: "promotion-1.json",
		Envelope: w.envelope(statement(sha("the statement"), ""), "signer", ""),
	}); err != nil {
		t.Fatal(err)
	}
	remove := func(r service.Recorder) error {
		return r.Remove(t.Context(), bundleRepo, statementPath, "promotion-1.json")
	}
	subject := func(r service.Recorder) error { return r.RemoveSubject(t.Context(), bundleRepo, statementPath) }
	search := service.Recorder{Store: recorderStore{w.st, "search"}, Files: working.Files}
	drop := service.Recorder{Store: recorderStore{w.st, "delete"}, Files: working.Files}
	for name, err := range map[string]error{
		"a removal that cannot search":            remove(search),
		"a removal of a subject, no search":       subject(search),
		"a removal that cannot drop the record":   remove(drop),
		"a removal that cannot delete the file":   remove(service.Recorder{Store: w.st, Files: removable{w.files, errBoom}}),
		"a removal that cannot delete the folder": subject(service.Recorder{Store: w.st, Files: removable{w.files, errBoom}}),
	} {
		if !errors.Is(err, errBoom) {
			t.Errorf("%s: %v", name, err)
		}
	}
	for _, call := range []string{"subject", "lock"} {
		w.files.fail[call] = errBoom
		if err := subject(working); !errors.Is(err, errBoom) {
			t.Errorf("the removal of a subject whose %s read fails: %v", call, err)
		}
		delete(w.files.fail, call)
	}
}
