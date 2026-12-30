package evidence_test

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	artifactevents "github.com/weaveplatform/artifactweave/internal/artifacts/core/events"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/item"
	artmodel "github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	artport "github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/trash"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem"
	"github.com/weaveplatform/artifactweave/internal/evidence"
	evidenceapi "github.com/weaveplatform/artifactweave/internal/evidence/api"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/facts"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/lifecycle"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/register"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/events"
	"github.com/weaveplatform/artifactweave/internal/platform/instance"
	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
	"github.com/weaveplatform/artifactweave/internal/platform/settings"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
	"github.com/weaveplatform/artifactweave/test/server/support"
	"github.com/weaveplatform/artifactweave/test/server/support/harness"
)

var errLifeStore = errors.New("the item store failed")

// lifeFaults is a store that fails the writes a test arms: "create", an
// item's creation, and "trash", a trash entry's, each named by the item's
// path; and "drop", the removal of a trash entry, named by its place
// among the drops since the fault was armed.
type lifeFaults struct {
	harness.Store
	mu    sync.Mutex
	fail  func(op, what string) bool
	drops int
}

func (s *lifeFaults) arm(fail func(op, what string) bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fail, s.drops = fail, 0
}

func (s *lifeFaults) hit(op, what string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if op == "drop" {
		s.drops++
		what = strconv.Itoa(s.drops)
	}
	if s.fail != nil && s.fail(op, what) {
		return errLifeStore
	}
	return nil
}

func (s *lifeFaults) Items() artport.ItemStore  { return faultyLifeItems{s.Store.Items(), s} }
func (s *lifeFaults) Trash() artport.TrashStore { return faultyLifeTrash{s.Store.Trash(), s} }

type faultyLifeItems struct {
	artport.ItemStore
	s *lifeFaults
}

func (i faultyLifeItems) Create(ctx context.Context, it artmodel.Item) (artmodel.Item, error) {
	if err := i.s.hit("create", it.FullPath()); err != nil {
		return artmodel.Item{}, err
	}
	return i.ItemStore.Create(ctx, it) //nolint:wrapcheck // the wrapped store's error is the answer
}

type faultyLifeTrash struct {
	artport.TrashStore
	s *lifeFaults
}

func (t faultyLifeTrash) Add(ctx context.Context, e artmodel.TrashEntry) (artmodel.TrashEntry, error) {
	if err := t.s.hit("trash", e.Record.Item.FullPath()); err != nil {
		return artmodel.TrashEntry{}, err
	}
	return t.TrashStore.Add(ctx, e) //nolint:wrapcheck // the wrapped store's error is the answer
}

func (t faultyLifeTrash) Delete(ctx context.Context, id int64) error {
	if err := t.s.hit("drop", ""); err != nil {
		return err
	}
	return t.TrashStore.Delete(ctx, id) //nolint:wrapcheck // the wrapped store's error is the answer
}

// inEvidence is a fault on any write of an evidence file of the kind op.
func inEvidence(op string) func(string, string) bool {
	return func(o, what string) bool { return o == op && strings.HasPrefix(what, artifactsapi.EvidenceFolder+"/") }
}

// lifeWorld is fileWorld with what serve adds for the life of evidence:
// the event bus and the evidence module's consumer on it, which keeps the
// records in step with the files; the local repository other-local; and a
// router whose store fails the writes a test arms.
//
// The bus is driven by sync, not by a timer, so a test reads the index
// when the consumer has seen every event and not a moment sooner.
type lifeWorld struct {
	*fileWorld
	faults *lifeFaults
	files  artifactsapi.EvidenceFiles
	queue  *work.Queue
	origin string
	// announced counts the events announce published, by repository and
	// path, to tell them from the ones the product published.
	announced map[string]int
}

func newLifeWorld(t *testing.T, st harness.Store, tune ...harness.Tune) *lifeWorld {
	t.Helper()
	ctx := t.Context()
	faults := &lifeFaults{Store: st}
	tune = append([]harness.Tune{func(c *harness.Config) { c.Store = faults }}, tune...)
	w := &lifeWorld{fileWorld: newFileWorld(t, st, tune...), faults: faults, announced: map[string]int{}}
	w.local("other-local", repo.Generic)

	bus, ok := st.(events.Store)
	if !ok {
		t.Fatal("the composite store is not the event bus's store")
	}
	queue, err := work.New(bus, work.Options{})
	if err != nil {
		t.Fatal(err)
	}
	origin, err := instance.EnsureID(ctx, st)
	if err != nil {
		t.Fatal(err)
	}
	b, err := events.New(bus, queue, events.Options{Origin: origin})
	if err != nil {
		t.Fatal(err)
	}
	kit := accesstest.Over(t, st, accesstest.WithProjectRepositories(support.ProjectRepositories(st)))
	w.files = artifacts.EvidenceFilesOver(st, w.blobs, ecosystem.For, kit.API().Keys)
	m, err := evidence.New(evidence.Deps{
		Store: st, Access: kit.API(), Repositories: support.Repositories(st), Files: w.files,
		Log: slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Subscribe(b); err != nil {
		t.Fatal(err)
	}
	// A second position on the stream, which never moves: the events stay
	// for published to read after the consumer acknowledged them.
	if _, err := st.Events().RegisterConsumer(ctx, origin, "proof"); err != nil {
		t.Fatal(err)
	}
	if err := b.RegisterWork(ctx); err != nil {
		t.Fatal(err)
	}
	w.queue, w.origin = queue, origin
	return w
}

// local adds a local repository of a package type.
func (w *lifeWorld) local(key string, packageType repo.PackageType) {
	w.t.Helper()
	c := repo.Config{Key: key, Class: repo.Local, PackageType: packageType}
	if err := w.store.Repos().Create(w.t.Context(), *repo.Defaults(&c)); err != nil {
		w.t.Fatal(err)
	}
}

// sync runs the evidence module's consumer until it has handled every
// event published so far.
func (w *lifeWorld) sync() {
	w.t.Helper()
	ctx := w.t.Context()
	for range 200 {
		pending, _, err := w.store.Events().Next(ctx, w.origin, lifecycle.Consumer, 1)
		if err != nil {
			w.t.Fatal(err)
		}
		if len(pending) == 0 {
			return
		}
		if _, err := w.queue.RunDue(ctx, events.WorkKind(lifecycle.Consumer)); err != nil {
			w.t.Fatal(err)
		}
	}
	w.t.Fatal("the evidence consumer does not reach the end of the event stream")
}

// published is every event published since the world was made.
func (w *lifeWorld) published() []outbox.Event {
	w.t.Helper()
	const limit = 1000
	out, _, err := w.store.Events().Next(w.t.Context(), w.origin, "proof", limit)
	if err != nil || len(out) == limit {
		w.t.Fatalf("the published events: %d, %v; want fewer than the page", len(out), err)
	}
	return out
}

// announce publishes an evidence file event for the file at p of
// repository, as the artifacts module does when it writes or removes it.
func (w *lifeWorld) announce(repository, p string) {
	w.t.Helper()
	w.announced[repository+":"+p]++
	if err := w.store.Tx(w.t.Context(), func(ctx context.Context) error {
		return artifactevents.EmitEvidenceFile(ctx, w.store, repository, p, time.Now())
	}); err != nil {
		w.t.Fatal(err)
	}
}

// act sends a request as user and fails unless it answers status.
func (w *lifeWorld) act(method, target, user string, status int) *httptest.ResponseRecorder {
	w.t.Helper()
	return w.must(w.send(method, target, user, ""), status)
}

// transfer copies or moves from to to, each a repository key and path,
// as user.
func (w *lifeWorld) transfer(verb, from, to, user string) {
	w.t.Helper()
	w.act(http.MethodPost, "/artifactory/api/"+verb+"/"+from+"?to=/"+to, user, http.StatusOK)
}

func (w *lifeWorld) remove(p, user string) {
	w.t.Helper()
	w.act(http.MethodDelete, "/artifactory/"+p, user, http.StatusNoContent)
}

// restore brings what was trashed at from back, to its own path or to to.
func (w *lifeWorld) restore(from, to string) {
	w.t.Helper()
	target := "/artifactory/api/trash/restore/" + from
	if to != "" {
		target += "?to=" + to
	}
	w.act(http.MethodPost, target, "admin", http.StatusAccepted)
}

// attached posts, as user, evidence with the report attached about the
// file at p of libs-local, which holds content, and returns its id.
func (w *lifeWorld) attached(user, p, content string) string {
	w.t.Helper()
	id, _ := w.created(user, "libs-local/"+p, withAttachment(content, "signer", w.sign))["id"].(string)
	if id == "" {
		w.t.Fatalf("the create about %s returned no id", p)
	}
	return id
}

// evidenceFiles is the evidence a repository holds for the file at
// subject: each file's path below the subject's evidence folder, with its
// SHA-256.
func (w *lifeWorld) evidenceFiles(repoKey, subject string) map[string]string {
	w.t.Helper()
	folder := artifactsapi.EvidenceSubjectFolder(subject) + "/"
	out := map[string]string{}
	for _, line := range w.tree(repoKey) {
		if p, sum, file := strings.Cut(line, " "); file && strings.HasPrefix(p, folder) {
			out[strings.TrimPrefix(p, folder)] = sum
		}
	}
	return out
}

// noEvidence fails when repoKey holds anything, a folder included, for
// the file at subject.
func (w *lifeWorld) noEvidence(step, repoKey, subject string) {
	w.t.Helper()
	folder := artifactsapi.EvidenceSubjectFolder(subject)
	for _, line := range w.tree(repoKey) {
		if strings.HasPrefix(line, folder) {
			w.t.Errorf("%s: %s still holds %q for %s", step, repoKey, line, subject)
		}
	}
}

// trashed is the original paths of repoKey's entries in the trash can.
func (w *lifeWorld) trashed(repoKey string) []string {
	w.t.Helper()
	var out []string
	page := kernel.Page{Limit: kernel.MaxLimit}
	for {
		batch, next, err := w.store.Trash().List(w.t.Context(), repoKey, "", page)
		if err != nil {
			w.t.Fatal(err)
		}
		for _, e := range batch {
			out = append(out, e.Record.Item.FullPath())
		}
		if next == "" {
			slices.Sort(out)
			return out
		}
		page.After = next
	}
}

// trashedEvidence is how many of repoKey's trash entries are evidence
// files of the file at subject.
func (w *lifeWorld) trashedEvidence(repoKey, subject string) int {
	w.t.Helper()
	n := 0
	for _, p := range w.trashed(repoKey) {
		if strings.HasPrefix(p, artifactsapi.EvidenceSubjectFolder(subject)+"/") {
			n++
		}
	}
	return n
}

// refs is how many items and trash entries reference the content with
// the SHA-256, none when the blob index has no row of it.
func (w *lifeWorld) refs(sha string) int64 {
	w.t.Helper()
	b, err := w.store.Blobs().Find(w.t.Context(), kernel.Checksums{SHA256: sha})
	if errors.Is(err, kernel.ErrNotFound) {
		return 0
	}
	if err != nil {
		w.t.Fatal(err)
	}
	return b.Refs
}

// elsewhere is e as the evidence of the same content at p of repository:
// what a copy, a move or a restore of the subject there makes of it.
// Everything its place does not decide is e's.
func elsewhere(e evidenceapi.Evidence, repository, p string) evidenceapi.Evidence {
	from, to := register.Folder(e.Subject.Path, e.Subject.SHA256), register.Folder(p, e.Subject.SHA256)
	e.Subject.Repository, e.Subject.Path = repository, p
	e.Path = to + strings.TrimPrefix(e.Path, from)
	e.ID = register.ID(repository, e.Path)
	attachments := slices.Clone(e.Attachments)
	for i := range attachments {
		attachments[i].Path = to + strings.TrimPrefix(attachments[i].Path, from)
	}
	e.Attachments = attachments
	return e
}

// stored is the record with id, and whether the index holds one.
func (w *lifeWorld) stored(id string) (evidenceapi.Evidence, bool) {
	w.t.Helper()
	for _, e := range w.records() {
		if e.ID == id {
			return e, true
		}
	}
	return evidenceapi.Evidence{}, false
}

// wantRecord fails unless the index holds want, equal in every field.
func (w *lifeWorld) wantRecord(step string, want evidenceapi.Evidence) {
	w.t.Helper()
	got, ok := w.stored(want.ID)
	if !ok {
		w.t.Errorf("%s: no record of %s:%s", step, want.Subject.Repository, want.Path)
		return
	}
	if !sameRecord(got, want) {
		w.t.Errorf("%s: the record of %s:%s is\n%+v\nwant\n%+v", step, want.Subject.Repository, want.Path, got, want)
	}
}

// noRecord fails when the index holds the id, or a read by id finds it.
func (w *lifeWorld) noRecord(step, id string) {
	w.t.Helper()
	if e, ok := w.stored(id); ok {
		w.t.Errorf("%s: the index still holds the record of %s:%s", step, e.Subject.Repository, e.Path)
	}
	if rec := w.byID("admin", id, "include_revoked=true"); rec.Code != http.StatusNotFound {
		w.t.Errorf("%s: a read of the id answers %d %s, want 404", step, rec.Code, rec.Body)
	}
}

// about lists the ids of the records about the file at p of repository.
func (w *lifeWorld) recordsAbout(repository, p string) []string {
	w.t.Helper()
	out := []string{}
	for _, e := range w.records() {
		if e.Subject.Repository == repository && e.Subject.Path == p {
			out = append(out, e.ID)
		}
	}
	slices.Sort(out)
	return out
}

// ids is the sorted ids of records.
func ids(records ...evidenceapi.Evidence) []string {
	out := make([]string, 0, len(records))
	for _, e := range records {
		out = append(out, e.ID)
	}
	slices.Sort(out)
	return out
}

// reads is the ids a read by subject returns the administrator, sorted.
func (w *lifeWorld) reads(subject string) []string {
	w.t.Helper()
	out := idsIn(w.t, w.listed("admin", subject))
	slices.Sort(out)
	return out
}

// landed is the path below prefix of repoKey's one file named name, or of
// its one file when name is empty: where a transfer or a restore put a
// file, whichever way it read its target.
func (w *lifeWorld) landed(repoKey, prefix, name string) string {
	w.t.Helper()
	var found []string
	for _, line := range w.tree(repoKey) {
		if p, _, file := strings.Cut(line, " "); file && strings.HasPrefix(p, prefix) && (name == "" || strings.HasSuffix(p, "/"+name)) {
			found = append(found, p)
		}
	}
	if len(found) != 1 {
		w.t.Fatalf("%s holds %q below %s, want one %s", repoKey, found, prefix, name)
	}
	return found[0]
}

// planted stores, through the evidence files port, a document that
// describes itself as evidence about subject, and returns that record: for
// the subjects no route of this server creates yet. Nothing is indexed
// until the file's event is handled.
func (w *lifeWorld) planted(subject evidenceapi.Subject, name, content string) evidenceapi.Evidence {
	w.t.Helper()
	at := time.Date(2026, 5, 4, 3, 2, 1, 654321000, time.UTC)
	e := evidenceapi.Evidence{
		Subject: subject, Name: name, Path: register.Folder(subject.Path, subject.SHA256) + "/" + name,
		SHA256: sha256Hex(content), Size: int64(len(content)),
		PredicateType: slsaType, PredicateSlug: register.Slug(slsaType), PredicateCategory: register.Category(slsaType),
		ProviderID: "ci", Stage: "dev", CreatedAt: at, CreatedBy: "alice",
		Verdict: evidenceapi.Verdict{Signature: evidenceapi.SignatureValid, KeyAlias: "signer", KeyFingerprint: "fp", DecidedAt: at},
	}
	e.ID = register.ID(subject.Repository, e.Path)
	if err := w.files.Put(w.t.Context(), artifactsapi.EvidenceFile{
		Repository: subject.Repository, Path: e.Path, Content: []byte(content), Properties: facts.Of(e), CreatedBy: "alice",
	}); err != nil {
		w.t.Fatal(err)
	}
	return e
}

// TestAccEvidenceLifecycleCopyAndMove: a copy of a file gives the copy the
// file's evidence, attachment included, with the same creator, verdict
// and revocation under a new id, and leaves the source's as it was; a move
// leaves the source none, and its ids answer 404. Both hold between
// repositories and for a folder. Evidence copied to a path whose subject
// it does not name, into or out of the entities folder or to another
// entity type, is a file there and on no read (#2780, LIFE-01).
func TestAccEvidenceLifecycleCopyAndMove(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newLifeWorld(t, st)
		w.local("third-local", repo.Generic)
		w.put("libs-local/"+reportPath, reportContent)
		active := w.record(w.attached("alice", appPath, appContent))
		revoked := w.about(appPath, appContent, `,"stage":"dev"`)
		w.revoke(revoked)
		originals := []evidenceapi.Evidence{active, w.record(revoked)}
		if len(active.Attachments) != 1 || originals[1].RevokedAt.IsZero() || active.CreatedBy != "alice" {
			t.Fatalf("the evidence to carry: %+v", originals)
		}
		source := w.evidenceFiles("libs-local", appPath)

		check := func(step, repository, p string) {
			t.Helper()
			w.sync()
			var want []evidenceapi.Evidence
			for _, e := range originals {
				there := elsewhere(e, repository, p)
				if there.ID == e.ID {
					t.Fatalf("%s: the id did not change with the place", step)
				}
				w.wantRecord(step, there)
				want = append(want, there)
			}
			if got := w.recordsAbout(repository, p); !slices.Equal(got, ids(want...)) {
				t.Errorf("%s: the records about %s:%s are %q, want %q", step, repository, p, got, ids(want...))
			}
			if got := w.evidenceFiles(repository, p); !maps.Equal(got, source) {
				t.Errorf("%s: the evidence files of %s:%s are %v, want the source's bytes %v", step, repository, p, got, source)
			}
			// The revoked evidence is on no default read at the new place
			// either.
			if got := w.reads(repository + "/" + p); !slices.Equal(got, []string{elsewhere(active, repository, p).ID}) {
				t.Errorf("%s: a read by subject returns %q", step, got)
			}
		}
		unchanged := func(step string) {
			t.Helper()
			for _, e := range originals {
				w.wantRecord(step, e)
			}
			if got := w.evidenceFiles("libs-local", appPath); !maps.Equal(got, source) {
				t.Errorf("%s: the source's evidence files are now %v", step, got)
			}
		}

		// Between repositories.
		w.transfer("copy", "libs-local/"+appPath, "other-local/copied/app.jar", "admin")
		check("copy of a file", "other-local", "copied/app.jar")
		unchanged("copy of a file")

		// A folder, within the repository.
		w.transfer("copy", "libs-local/org", "libs-local/mirror", "admin")
		mirrored := w.landed("libs-local", "mirror/", "app-1.0.jar")
		check("copy of a folder", "libs-local", mirrored)
		unchanged("copy of a folder")

		// A move of the folder takes the copy's evidence on.
		w.transfer("move", "libs-local/mirror", "third-local/taken", "admin")
		taken := w.landed("third-local", "taken/", "app-1.0.jar")
		check("move of a folder", "third-local", taken)
		for _, e := range originals {
			w.noRecord("move of a folder", elsewhere(e, "libs-local", mirrored).ID)
		}
		w.noEvidence("move of a folder", "libs-local", mirrored)
		unchanged("move of a folder")

		// A move of the file itself leaves its old place nothing.
		w.transfer("move", "libs-local/"+appPath, "other-local/moved/app.jar", "admin")
		check("move of a file", "other-local", "moved/app.jar")
		for _, e := range originals {
			w.noRecord("move of a file", e.ID)
		}
		w.noEvidence("move of a file", "libs-local", appPath)

		// Into the entities folder: the document names a file, and the
		// path now claims an entity.
		entityPath := register.EntityPath("service", "checkout")
		w.transfer("copy", "other-local/moved/app.jar", "other-local/"+entityPath, "admin")
		w.sync()
		if got := w.evidenceFiles("other-local", entityPath); !maps.Equal(got, source) {
			t.Errorf("a copy into the entities folder carried the files %v, want %v", got, source)
		}
		if got := w.recordsAbout("other-local", entityPath); len(got) != 0 {
			t.Errorf("a file's evidence copied into the entities folder has the records %q", got)
		}
		if got := w.reads("other-local/" + entityPath); len(got) != 0 {
			t.Errorf("a file's evidence copied into the entities folder is read: %q", got)
		}

		// Evidence about an entity, at its placeholder.
		const placeholder = "checkout"
		w.put("libs-local/"+entityPath, placeholder)
		about := w.planted(evidenceapi.Subject{
			Type: evidenceapi.SubjectEntity, Repository: "libs-local", Path: entityPath, SHA256: sha256Hex(placeholder),
			EntityType: "service", EntityID: "checkout",
		}, "approval-1-0a0a0a0a.json", "an approval of the service")
		w.announce("libs-local", about.Path)
		w.sync()
		w.wantRecord("an entity at its path", about)
		for step, to := range map[string]string{
			"an entity copied to another type":  register.EntityPath("team", "checkout"),
			"an entity copied to another id":    register.EntityPath("service", "billing"),
			"an entity copied to a file's path": "plain/checkout",
		} {
			w.transfer("copy", "libs-local/"+entityPath, "libs-local/"+to, "admin")
			w.sync()
			if got := w.evidenceFiles("libs-local", to); len(got) != 1 {
				t.Errorf("%s: the copy carried the files %v, want the document", step, got)
			}
			if got := w.recordsAbout("libs-local", to); len(got) != 0 {
				t.Errorf("%s: the records %q", step, got)
			}
			if got := w.reads("libs-local/" + to); len(got) != 0 {
				t.Errorf("%s: a read by subject returns %q", step, got)
			}
		}
		w.wantRecord("after the copies of the entity", about)
		// Moved to its own path in another repository, the evidence that
		// had no record is indexed again.
		w.transfer("move", "libs-local/plain/checkout", "third-local/"+entityPath, "admin")
		w.sync()
		w.wantRecord("an entity moved back to its path", elsewhere(about, "third-local", entityPath))
	})
}

// TestAccEvidenceLifecycleHiddenOnTransfer: evidence about content its
// file no longer holds stays behind on a copy and travels with a move,
// where it is hidden as it was until that content is at the new path
// (#2780, LIFE-01; P23 ruling 62).
func TestAccEvidenceLifecycleHiddenOnTransfer(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newLifeWorld(t, st)
		const (
			p     = "org/hidden/app.jar"
			first = "the first build"
			next  = "the next build"
		)
		w.put("libs-local/"+p, first)
		hidden := w.record(w.about(p, first, ""))
		w.put("libs-local/"+p, next)
		shown := w.record(w.about(p, next, ""))
		source := w.evidenceFiles("libs-local", p)
		if len(source) != 2 {
			t.Fatalf("the source's evidence files: %v", source)
		}

		w.transfer("copy", "libs-local/"+p, "other-local/copy.jar", "admin")
		w.sync()
		w.wantRecord("copy", elsewhere(shown, "other-local", "copy.jar"))
		if got := w.recordsAbout("other-local", "copy.jar"); len(got) != 1 {
			t.Errorf("the copy has the records %q, want the one about its content", got)
		}
		got := w.evidenceFiles("other-local", "copy.jar")
		if len(got) != 1 || got[sha256Hex(next)+"/"+shown.Name] != source[sha256Hex(next)+"/"+shown.Name] {
			t.Errorf("the copy carried %v, want the document about its content alone", got)
		}
		w.wantRecord("copy: the source's hidden evidence", hidden)
		w.wantRecord("copy: the source's shown evidence", shown)
		if got := w.evidenceFiles("libs-local", p); !maps.Equal(got, source) {
			t.Errorf("the copy changed its source's evidence files: %v", got)
		}

		w.transfer("move", "libs-local/"+p, "other-local/moved.jar", "admin")
		w.sync()
		movedHidden, movedShown := elsewhere(hidden, "other-local", "moved.jar"), elsewhere(shown, "other-local", "moved.jar")
		w.wantRecord("move: the hidden evidence", movedHidden)
		w.wantRecord("move: the shown evidence", movedShown)
		if got := w.evidenceFiles("other-local", "moved.jar"); !maps.Equal(got, source) {
			t.Errorf("the move carried %v, want %v", got, source)
		}
		w.noRecord("move", hidden.ID)
		w.noRecord("move", shown.ID)
		w.noEvidence("move", "libs-local", p)
		if got := w.reads("other-local/moved.jar"); !slices.Equal(got, []string{movedShown.ID}) {
			t.Errorf("after the move a read returns %q, want the evidence of the content there", got)
		}
		// The earlier content returns, at the new path.
		w.put("other-local/moved.jar", first)
		if got := w.reads("other-local/moved.jar"); !slices.Equal(got, []string{movedHidden.ID}) {
			t.Errorf("with the first content back a read returns %q, want its evidence", got)
		}
	})
}

// TestAccEvidenceLifecycleOverwrite: an overwrite moves no evidence file
// and hides the evidence of the content replaced; that content's return
// shows it again; and a delete of the file takes hidden and shown evidence
// alike (#2780, LIFE-01; P23 rulings 62 and 63).
func TestAccEvidenceLifecycleOverwrite(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newLifeWorld(t, st)
		const (
			p       = "org/over/app.jar"
			subject = "libs-local/" + p
			first   = "the first build"
			next    = "the next build"
		)
		w.put(subject, first)
		one := w.record(w.about(p, first, ""))
		files := w.evidenceFiles("libs-local", p)

		w.put(subject, next)
		w.sync()
		if got := w.reads(subject); len(got) != 0 {
			t.Errorf("after the overwrite a read returns %q", got)
		}
		w.wantRecord("after the overwrite", one)
		if got := w.evidenceFiles("libs-local", p); !maps.Equal(got, files) {
			t.Errorf("the overwrite changed the evidence files: %v, want %v", got, files)
		}
		w.put(subject, first)
		if got := w.reads(subject); !slices.Equal(got, []string{one.ID}) {
			t.Errorf("with the content back a read returns %q, want %q", got, one.ID)
		}

		w.put(subject, next)
		two := w.record(w.about(p, next, ""))
		if got := w.reads(subject); !slices.Equal(got, []string{two.ID}) {
			t.Errorf("a read returns %q, want the evidence of the content there", got)
		}
		w.remove(subject, "admin")
		w.sync()
		w.noEvidence("delete", "libs-local", p)
		w.noRecord("delete", one.ID)
		w.noRecord("delete", two.ID)
		in := w.trashed("libs-local")
		for _, e := range []evidenceapi.Evidence{one, two} {
			if !slices.Contains(in, e.Path) {
				t.Errorf("the trash can lacks %s: %q", e.Path, in)
			}
		}
	})
}

// TestAccEvidenceLifecycleTrashRestore: a deleted file's evidence is in
// the trash can with it and on no read; a restore returns the evidence
// and its attachment with the same bytes under the same id; a restore to
// another path returns them there; and of two deletions of one path a
// restore returns the evidence of the one it restores (#2780, LIFE-01).
func TestAccEvidenceLifecycleTrashRestore(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newLifeWorld(t, st)
		w.put("libs-local/"+reportPath, reportContent)
		before := w.record(w.attached("alice", appPath, appContent))
		files := w.evidenceFiles("libs-local", appPath)
		if len(files) != 2 {
			t.Fatalf("the evidence files: %v", files)
		}

		w.remove("libs-local/"+appPath, "admin")
		w.sync()
		w.noEvidence("delete", "libs-local", appPath)
		w.noRecord("delete", before.ID)
		if n := w.trashedEvidence("libs-local", appPath); n != 2 {
			t.Fatalf("the trash can holds %d evidence files of the deleted file, want 2: %q", n, w.trashed("libs-local"))
		}
		// The trash can lists them, as a folder listing does.
		w.act(http.MethodGet, "/artifactory/api/storage/auto-trashcan/libs-local/"+before.Path, "admin", http.StatusOK)

		w.restore("libs-local/"+appPath, "")
		w.sync()
		w.wantRecord("restore", before)
		if got := w.evidenceFiles("libs-local", appPath); !maps.Equal(got, files) {
			t.Errorf("the restore returned the files %v, want %v", got, files)
		}
		if got := w.download(before.Path); sha256Hex(got) != before.SHA256 {
			t.Errorf("the restored document's bytes changed")
		}
		if n := w.trashedEvidence("libs-local", appPath); n != 0 {
			t.Errorf("%d evidence entries stay in the trash can after the restore", n)
		}
		if got := w.reads("libs-local/" + appPath); !slices.Equal(got, []string{before.ID}) {
			t.Errorf("after the restore a read returns %q", got)
		}

		// To another path, in another repository.
		w.remove("libs-local/"+appPath, "admin")
		w.restore("libs-local/"+appPath, "other-local/back/app.jar")
		w.sync()
		back := w.landed("other-local", "back/", "")
		w.wantRecord("restore elsewhere", elsewhere(before, "other-local", back))
		w.noRecord("restore elsewhere", before.ID)
		if got := w.evidenceFiles("other-local", back); !maps.Equal(got, files) {
			t.Errorf("the restore elsewhere returned the files %v, want %v", got, files)
		}
		w.noEvidence("restore elsewhere", "libs-local", appPath)
		if n := w.trashedEvidence("libs-local", appPath); n != 0 {
			t.Errorf("%d evidence entries stay in the trash can after the restore elsewhere", n)
		}

		// Two deletions of one path.
		const twice = "org/twice/app.jar"
		w.put("libs-local/"+twice, "a build")
		earlier := w.record(w.about(twice, "a build", `,"stage":"dev"`))
		w.remove("libs-local/"+twice, "admin")
		w.put("libs-local/"+twice, "a build")
		later := w.record(w.about(twice, "a build", `,"stage":"prod"`))
		w.remove("libs-local/"+twice, "admin")
		w.restore("libs-local/"+twice, "")
		w.sync()
		w.wantRecord("the later deletion's evidence", later)
		w.noRecord("the earlier deletion's evidence", earlier.ID)
		if got := w.evidenceFiles("libs-local", twice); len(got) != 1 || got[sha256Hex("a build")+"/"+later.Name] == "" {
			t.Errorf("the restore returned %v, want the later deletion's document alone", got)
		}
		if in := w.trashed("libs-local"); !slices.Contains(in, earlier.Path) || slices.Contains(in, later.Path) {
			t.Errorf("the trash can holds %q, want the earlier deletion's document and not the later one's", in)
		}
	})
}

// TestAccEvidenceLifecyclePurge: once a deleted file is cleaned, emptied
// or expired from the trash can, or deleted with the trash can off, no
// evidence file, trash entry or record of it is left, and each evidence
// file's content has one reference fewer (#2780, LIFE-01; P23 ruling 63).
func TestAccEvidenceLifecyclePurge(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newLifeWorld(t, st)
		ctx := t.Context()
		w.put("libs-local/"+reportPath, reportContent)
		trashcan := func(on bool) {
			t.Helper()
			if err := st.Settings().Put(ctx, settings.SettingTrashcan, artmodel.TrashcanSettings{Enabled: on, RetentionDays: 1}); err != nil {
				t.Fatal(err)
			}
		}
		for _, c := range []struct {
			name  string
			purge func(p string)
		}{
			{"clean", func(p string) {
				w.remove("libs-local/"+p, "admin")
				w.act(http.MethodDelete, "/artifactory/api/trash/clean/libs-local/"+p, "admin", http.StatusNoContent)
			}},
			{"empty", func(p string) {
				w.remove("libs-local/"+p, "admin")
				w.act(http.MethodPost, "/artifactory/api/trash/empty", "admin", http.StatusAccepted)
			}},
			{"expiry", func(p string) {
				w.remove("libs-local/"+p, "admin")
				trashcan(true)
				// The collector's clock, two days on: past the one day
				// the entries are kept.
				svc := &trash.Service{
					Store: st, Items: &item.Service{Store: st, Blobs: w.blobs, Formats: ecosystem.For},
					Now: func() time.Time { return time.Now().Add(48 * time.Hour) },
				}
				if n, err := svc.PurgeExpired(ctx); err != nil || n < 3 {
					t.Fatalf("expired %d entries, %v; want the file, its document and its attachment at least", n, err)
				}
			}},
			{"a delete with the trash can off", func(p string) {
				trashcan(false)
				w.remove("libs-local/"+p, "admin")
				trashcan(true)
			}},
		} {
			p := "org/purged/" + strings.ReplaceAll(c.name, " ", "-") + ".jar"
			content := "the build for " + c.name
			w.put("libs-local/"+p, content)
			e := w.record(w.attached("admin", p, content))
			files := w.evidenceFiles("libs-local", p)
			if len(files) != 2 {
				t.Fatalf("%s: the evidence files: %v", c.name, files)
			}
			before, held := map[string]int64{}, map[string]int64{}
			for _, sum := range files {
				before[sum] = w.refs(sum)
				held[sum]++
			}

			c.purge(p)
			w.sync()
			w.noEvidence(c.name, "libs-local", p)
			w.noRecord(c.name, e.ID)
			if in := w.trashed("libs-local"); slices.Contains(in, p) || w.trashedEvidence("libs-local", p) != 0 {
				t.Errorf("%s: the trash can still holds %q", c.name, in)
			}
			for sum, n := range before {
				if got := w.refs(sum); got != n-held[sum] {
					t.Errorf("%s: the content %s has %d references, want %d fewer than %d", c.name, sum, got, held[sum], n)
				}
			}
			if got := w.refs(e.SHA256); got != 0 {
				t.Errorf("%s: the document's content keeps %d references", c.name, got)
			}
		}
	})
}

// TestAccEvidenceLifecycleBatches: with one entry a transaction, a
// restore and a purge that stop part way leave every file with its
// evidence: both back, or both in the trash can; and both gone, or both
// still there. The request repeated finishes the work (#2780, LIFE-01).
func TestAccEvidenceLifecycleBatches(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newLifeWorld(t, st)
		paths := []string{"batch/a.jar", "batch/b.jar", "batch/c.jar"}
		records := map[string]evidenceapi.Evidence{}
		for _, p := range paths {
			w.put("libs-local/"+p, "the build "+p)
			records[p] = w.record(w.about(p, "the build "+p, ""))
		}
		exists := func(p string) bool {
			_, err := st.Items().Get(t.Context(), "libs-local", false, p)
			if err != nil && !errors.Is(err, kernel.ErrNotFound) {
				t.Fatal(err)
			}
			return err == nil
		}
		// together fails when a file is in the repository or the trash
		// can without its evidence, or its evidence without it; it returns
		// how many files are in each.
		together := func(step string) (present, trashed int) {
			t.Helper()
			in := w.trashed("libs-local")
			for _, p := range paths {
				file, evidence := exists(p), len(w.evidenceFiles("libs-local", p))
				binned, binnedEvidence := slices.Contains(in, p), w.trashedEvidence("libs-local", p)
				if file != (evidence == 1) || binned != (binnedEvidence == 1) || file == binned && (file || evidence+binnedEvidence != 0) {
					t.Errorf("%s: %s is in the repository %t with %d evidence files, in the trash can %t with %d",
						step, p, file, evidence, binned, binnedEvidence)
				}
				if file {
					present++
				}
				if binned {
					trashed++
				}
			}
			return present, trashed
		}

		w.remove("libs-local/batch", "admin")
		if present, trashed := together("delete"); present != 0 || trashed != 3 {
			t.Fatalf("after the delete %d files are present and %d trashed", present, trashed)
		}
		// The second file's evidence cannot be written back.
		w.faults.arm(func(op, what string) bool {
			return op == "create" && strings.HasPrefix(what, artifactsapi.EvidenceSubjectFolder("batch/b.jar")+"/")
		})
		const restore = "/artifactory/api/trash/restore/libs-local/batch?transaction-size=1"
		if rec := w.send(http.MethodPost, restore, "admin", ""); rec.Code < 500 {
			t.Fatalf("a restore that fails part way answered %d %s", rec.Code, rec.Body)
		}
		w.faults.arm(nil)
		if present, trashed := together("a restore stopped part way"); present+trashed != 3 || trashed == 0 || exists("batch/b.jar") {
			t.Errorf("the stopped restore left %d files present and %d trashed, want the second still trashed and none lost", present, trashed)
		}
		w.act(http.MethodPost, restore, "admin", http.StatusAccepted)
		if present, trashed := together("the restore repeated"); present != 3 || trashed != 0 {
			t.Errorf("the repeated restore left %d files present and %d trashed", present, trashed)
		}
		w.sync()
		for _, p := range paths {
			w.wantRecord("the restore repeated", records[p])
		}

		// A purge, one file a transaction, stopped at every entry in turn:
		// the removal of a file's entry and of its evidence's both fail
		// once, whatever order the store lists them in.
		w.remove("libs-local/batch", "admin")
		svc := &trash.Service{
			Store: w.faults, Batch: 1,
			Items: &item.Service{Store: w.faults, Blobs: w.blobs, Formats: ecosystem.For},
		}
		stopped := 0
		for n := 1; n <= 2*len(paths)+2; n++ {
			at := strconv.Itoa(n)
			w.faults.arm(func(op, what string) bool { return op == "drop" && what == at })
			_, err := svc.Clean(t.Context(), "libs-local", "batch")
			w.faults.arm(nil)
			switch {
			case errors.Is(err, errLifeStore):
				stopped++
			case err != nil:
				t.Fatalf("a clean stopped at its entry %d: %v", n, err)
			}
			if present, _ := together("a purge stopped at its entry " + at); present != 0 {
				t.Errorf("a purge stopped at its entry %d put %d files back", n, present)
			}
		}
		if stopped < 2 {
			t.Fatalf("%d cleans were stopped part way, want one within a file's transaction at least", stopped)
		}
		if _, err := svc.Clean(t.Context(), "libs-local", "batch"); err != nil {
			t.Fatal(err)
		}
		if present, trashed := together("the purge repeated"); present != 0 || trashed != 0 {
			t.Errorf("the repeated purge left %d files present and %d trashed", present, trashed)
		}
		w.sync()
		for _, p := range paths {
			w.noRecord("the purge repeated", records[p].ID)
			if n := w.refs(records[p].SHA256); n != 0 {
				t.Errorf("the purged document of %s keeps %d references", p, n)
			}
		}
	})
}

// TestAccEvidenceLifecycleRightsAndRollback: a user who may copy, move
// and delete a file, and holds nothing on either evidence folder, takes
// its evidence along; and a copy, a move and a delete whose evidence
// cannot be written fail whole, leaving the file, its evidence, the
// target, the trash can and the index as they were (#2780, LIFE-01).
func TestAccEvidenceLifecycleRightsAndRollback(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newLifeWorld(t, st)
		// mona holds what the three operations need on the files
		// themselves: nothing matches a path below .evidence.
		w.user("mona", accessapi.ResourceArtifact, "libs-local", "org/**", accessapi.ActionRead|accessapi.ActionDelete)
		w.grant("mona-dest", accessapi.ResourceArtifact, "other-local", "dest/**", "mona", accessapi.ActionRead|accessapi.ActionWrite)
		const p = "org/rights/app.jar"
		w.put("libs-local/"+p, "a build")
		e := w.record(w.about(p, "a build", ""))

		snapshot := func() map[string][]string {
			t.Helper()
			w.sync()
			return map[string][]string{
				"libs-local": w.tree("libs-local"), "other-local": w.tree("other-local"),
				"trash": append(w.trashed("libs-local"), w.trashed("other-local")...), "records": ids(w.records()...),
			}
		}
		same := func(step string, before map[string][]string) {
			t.Helper()
			after := snapshot()
			for what, want := range before {
				if !slices.Equal(after[what], want) {
					t.Errorf("%s: %s is now %q, want %q", step, what, after[what], want)
				}
			}
		}
		before := snapshot()
		for _, c := range []struct{ name, method, target, op string }{
			{"copy", http.MethodPost, "/artifactory/api/copy/libs-local/" + p + "?to=/other-local/dest/copy.jar", "create"},
			{"move", http.MethodPost, "/artifactory/api/move/libs-local/" + p + "?to=/other-local/dest/moved.jar", "create"},
			{"delete", http.MethodDelete, "/artifactory/libs-local/" + p, "trash"},
		} {
			w.faults.arm(inEvidence(c.op))
			rec := w.send(c.method, c.target, "mona", "")
			w.faults.arm(nil)
			if rec.Code < 500 {
				t.Errorf("a %s whose evidence cannot be written answered %d %s", c.name, rec.Code, rec.Body)
			}
			same("a failed "+c.name, before)
		}

		w.transfer("copy", "libs-local/"+p, "other-local/dest/copy.jar", "mona")
		w.sync()
		w.wantRecord("mona's copy", elsewhere(e, "other-local", "dest/copy.jar"))
		w.wantRecord("mona's copy: the source", e)
		w.transfer("move", "libs-local/"+p, "other-local/dest/moved.jar", "mona")
		w.sync()
		w.wantRecord("mona's move", elsewhere(e, "other-local", "dest/moved.jar"))
		w.noRecord("mona's move", e.ID)
		w.noEvidence("mona's move", "libs-local", p)

		w.put("libs-local/"+p, "a build")
		again := w.record(w.about(p, "a build", ""))
		w.remove("libs-local/"+p, "mona")
		w.sync()
		w.noRecord("mona's delete", again.ID)
		w.noEvidence("mona's delete", "libs-local", p)
		if n := w.trashedEvidence("libs-local", p); n != 1 {
			t.Errorf("mona's delete trashed %d evidence files, want 1", n)
		}
		// She was given nothing on the folder by any of it.
		rec := w.send(http.MethodDelete, "/artifactory/other-local/"+elsewhere(e, "other-local", "dest/copy.jar").Path, "mona", "")
		if rec.Code != http.StatusForbidden {
			t.Errorf("mona's delete of an evidence file answered %d %s, want 403", rec.Code, rec.Body)
		}
	})
}
