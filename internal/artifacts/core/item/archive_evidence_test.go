package item

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/fs"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
)

const archivedSubject = "app/a.jar"

// archiveWithEvidence is a world whose file app/a.jar has a document, an
// attachment and a document about earlier content, beside app/b.jar with
// evidence of its own, and the request that archives app/a.jar alone.
func archiveWithEvidence(t *testing.T) (*world, *recordingFeed, blob.Store, evidenceOf, artapi.ArchiveRequest) {
	t.Helper()
	w, f := feedWorld(t)
	e := w.evidenced(w.loc, archivedSubject, "one")
	w.evidenced(w.loc, "app/b.jar", "two")
	f.heard()
	subject, _ := w.get(w.loc, archivedSubject)
	return w, f, storekit.Get[*fs.Store](t)(fs.New(t.TempDir())), e, artapi.ArchiveRequest{
		Repository: w.loc.Key, Namespace: "namespace", PolicyKey: "p1", ExecutionID: 10, Actor: "archiver",
		ExpiresAt: at.AddDate(0, 1, 0),
		Item:      &artapi.ArchiveItemRef{ID: subject.ID, Path: archivedSubject, SHA256: subject.Actual.SHA256, Updated: subject.Updated},
	}
}

// archivedAt is the one archive record of the file at p of libs.
func (w *world) archivedAt(p string) model.ArchivedItem {
	w.t.Helper()
	found, err := w.db.ArchivedItems().FindItems(context.Background(), "libs", p)
	if err != nil || len(found) != 1 {
		w.t.Fatalf("%d archive records of %s, %v; want one", len(found), p, err)
	}
	return found[0]
}

// hotRefs and coldRefs count the references to a content, none when the
// index has no row of it.
func (w *world) hotRefs(sha string) int64  { return refsIn(w.t, w.db.Blobs(), sha) }
func (w *world) coldRefs(sha string) int64 { return refsIn(w.t, w.db.ColdBlobs(), sha) }

func refsIn(t *testing.T, index port.BlobIndex, sha string) int64 {
	t.Helper()
	b, err := index.Get(context.Background(), sha)
	if errors.Is(err, kernel.ErrNotFound) {
		return 0
	}
	storekit.Must(t, err)
	return b.Refs
}

// restoreUnit is the unit that restores the archived app/a.jar to prefix
// of c, as a plan would name it: the file alone.
func (w *world) restoreUnit(c repo.Config, prefix string) artapi.ArchiveRestoreUnit {
	w.t.Helper()
	record := w.archivedAt(archivedSubject)
	state := storekit.Get[model.SourceIdentity](w.t)(w.db.RemoteCache().Source(context.Background(), c.Key))
	rule := "original"
	if prefix != "" || c.Key != record.Item.RepoKey {
		rule = "custom"
	}
	return artapi.ArchiveRestoreUnit{
		Files:        []artapi.ArchiveRestoreFile{{ID: record.ID, SHA: record.ColdBlobSHA256, Size: record.Item.Size}},
		Destinations: []artapi.ArchiveRestoreDestination{{Repository: c.Key, Incarnation: string(state.Repository), Prefix: prefix, Rule: rule}},
	}
}

// TestAccArchiveTakesEvidence: archiving a file archives its evidence,
// hidden evidence and attachments included, under the file's execution
// and times and with no package version; removes it from the hot
// repository with its folder; gives it trash entries of the file's time
// and user when the policy keeps the trash can, and releases its hot
// references when not; counts the file alone; and publishes the evidence
// files' own topic, feeding nothing to a federated member. A package
// version's files take theirs the same way, and the version's lookups do
// not see it (#2781, LIFE-01a).
func TestAccArchiveTakesEvidence(t *testing.T) {
	ctx := t.Context()
	for _, skipTrashcan := range []bool{false, true} {
		name := "with the trash can"
		if skipTrashcan {
			name = "past the trash can"
		}
		t.Run(name, func(t *testing.T) {
			w, f, cold, e, req := archiveWithEvidence(t)
			read := watchEvents(t, w)
			before := len(read())
			subject, _ := w.get(w.loc, archivedSubject)
			other := w.tree(w.loc)
			result := storekit.Get[artapi.ArchiveResult](t)(NewArchiveMover(w.db, w.svc, cold, nil).Move(ctx, req, skipTrashcan, archiveChecks(t, w)))
			storekit.Same(t, "the file alone is counted", artapi.ArchiveResult{Files: 1, Bytes: subject.Size}, result)

			if _, ok := w.get(w.loc, e.folder); ok || len(w.holds(w.loc, append(e.files(), archivedSubject)...)) != 0 {
				t.Errorf("the archived file or its evidence is still hot: %q", w.tree(w.loc))
			}
			// Everything else, the folder's root and the other file's
			// evidence included, is where it was.
			var want []string
			for _, line := range other {
				if p, _, _ := strings.Cut(line, " "); p != archivedSubject && !strings.HasPrefix(p, e.folder) {
					want = append(want, line)
				}
			}
			storekit.Same(t, "what stays hot", want, w.tree(w.loc))

			lead := w.archivedAt(archivedSubject)
			for _, p := range e.files() {
				record := w.archivedAt(p)
				sha := evidenceSHA("libs", p)
				storekit.Same(t, "the companion's record of "+p, model.ArchivedItem{
					ID: record.ID, Namespace: lead.Namespace, Item: record.Item, Properties: record.Properties,
					PolicyKey: lead.PolicyKey, ExecutionID: lead.ExecutionID, ArchivedAt: lead.ArchivedAt, ExpiresAt: lead.ExpiresAt,
					ColdBlobSHA256: sha, Project: lead.Project,
				}, record)
				storekit.Same(t, "the subject it names", []string{archivedSubject}, record.Properties[artapi.EvidenceSubjectProperty])
				storekit.Same(t, "cold references of "+p, int64(1), w.coldRefs(sha))
				entries := storekit.Get[[]model.TrashEntry](t)(w.db.Trash().Find(ctx, "libs", p))
				if skipTrashcan {
					storekit.Same(t, "trash entries of "+p, 0, len(entries))
					storekit.Same(t, "hot references of "+p, int64(0), w.hotRefs(sha))
					continue
				}
				subjects := storekit.Get[[]model.TrashEntry](t)(w.db.Trash().Find(ctx, "libs", archivedSubject))
				if len(entries) != 1 || len(subjects) != 1 || !entries[0].DeletedAt.Equal(subjects[0].DeletedAt) ||
					entries[0].DeletedBy != subjects[0].DeletedBy || entries[0].DeletedBy != "archiver" {
					t.Errorf("the trash entries of %s are %+v, want one with the subject's time and user %+v", p, entries, subjects)
				}
				storekit.Same(t, "hot references of "+p, int64(1), w.hotRefs(sha))
			}
			files, topics := evidenceEvents(t, read()[before:])
			storekit.Same(t, "evidence file events", sorted("libs:", e.files()...), files)
			// The file's own event is the one an archive always published.
			storekit.Same(t, "the file's event", true, slices.Contains(topics, artapi.ArtifactDeleted))
			wantHeard(t, f)
		})
	}

	t.Run("a package version", func(t *testing.T) {
		w, _, cold, e, req := archiveWithEvidence(t)
		first, _ := w.get(w.loc, archivedSubject)
		second := w.must("app/a.pom", "metadata")
		req.Item, req.Version = nil, linkArchiveVersion(t, w, first, second)
		result := storekit.Get[artapi.ArchiveResult](t)(NewArchiveMover(w.db, w.svc, cold, nil).Move(ctx, req, true, archiveChecks(t, w)))
		storekit.Same(t, "the version's files alone are counted", artapi.ArchiveResult{Files: 2, Bytes: first.Size + second.Size}, result)
		lead := w.archivedAt(archivedSubject)
		for _, p := range e.files() {
			record := w.archivedAt(p)
			if record.PackageType != "" || record.PackageName != "" || record.PackageVersion != "" || record.ManifestName != "" ||
				record.ExecutionID != lead.ExecutionID || !record.ArchivedAt.Equal(lead.ArchivedAt) || !record.ExpiresAt.Equal(lead.ExpiresAt) {
				t.Errorf("the companion's record of %s is %+v, want the version's execution and times and no version", p, record)
			}
		}
		if len(w.holds(w.loc, e.files()...)) != 0 {
			t.Errorf("evidence of the archived version is still hot: %q", w.tree(w.loc))
		}
		reader, _ := w.db.ArchivedItems().(port.ArchivedRestoreReader)
		members := storekit.Get[[]model.ArchivedItem](t)(reader.RestoreVersion(ctx, versionKey(req), req.ExecutionID, 10))
		storekit.Same(t, "the archived version's members", 2, len(members))
	})
}

// TestAccArchiveRestoreBringsEvidence: a restore of an archived file
// brings its evidence back beside it with the properties it was archived
// with, the path of its subject rewritten for another place, as evidence
// files the federated members are fed; a path that already holds the same
// content keeps its file and takes no reference; and anything else in the
// way fails the unit whole (#2781, LIFE-01a).
func TestAccArchiveRestoreBringsEvidence(t *testing.T) {
	ctx := t.Context()
	archived := func(t *testing.T) (*world, *recordingFeed, blob.Store, evidenceOf, repo.Config) {
		t.Helper()
		w, f, cold, e, req := archiveWithEvidence(t)
		other := w.addRepo(repo.Config{Key: "other", Class: repo.Local})
		_ = storekit.Get[artapi.ArchiveResult](t)(NewArchiveMover(w.db, w.svc, cold, nil).Move(ctx, req, true, archiveChecks(t, w)))
		f.heard()
		return w, f, cold, e, other
	}
	restore := func(w *world, cold blob.Store, unit artapi.ArchiveRestoreUnit) error {
		completed := 0
		err := NewArchiveRestorer(w.db, w.svc, cold, nil).RestoreArchiveUnit(ctx, unit, archiveRestoreProgress(w, &completed))
		if (err == nil) != (completed == 1) {
			t.Errorf("the restore answered %v and recorded %d units", err, completed)
		}
		return err
	}

	t.Run("to the original path", func(t *testing.T) {
		w, f, cold, e, _ := archived(t)
		read := watchEvents(t, w)
		before := len(read())
		storekit.Must(t, restore(w, cold, w.restoreUnit(w.loc, "")))
		storekit.Same(t, "restored evidence", e.files(), w.holds(w.loc, e.files()...))
		for _, p := range e.files() {
			it, _ := w.get(w.loc, p)
			record := w.archivedAt(p)
			storekit.Same(t, "content of "+p, record.ColdBlobSHA256, it.Actual.SHA256)
			storekit.Same(t, "properties of "+p, record.Properties, w.propsIn(w.loc, p))
			storekit.Same(t, "hot references of "+p, int64(1), w.hotRefs(it.Actual.SHA256))
			storekit.Same(t, "cold references of "+p, int64(1), w.coldRefs(it.Actual.SHA256))
		}
		files, _ := evidenceEvents(t, read()[before:])
		storekit.Same(t, "evidence file events", sorted("libs:", e.files()...), files)
		heard := f.heard()
		for _, p := range append(e.files(), archivedSubject) {
			if !slices.Contains(heard, "put "+p) {
				t.Errorf("the members were not fed %s: %q", p, heard)
			}
		}
	})

	t.Run("to another repository and path", func(t *testing.T) {
		w, _, cold, e, other := archived(t)
		storekit.Must(t, restore(w, cold, w.restoreUnit(other, "back")))
		there := e.below("back/" + archivedSubject)
		storekit.Same(t, "restored evidence", there.files(), w.holds(other, there.files()...))
		storekit.Same(t, "nothing at the original place", 0, len(w.holds(w.loc, append(e.files(), archivedSubject)...)))
		for i, p := range there.files() {
			want := w.archivedAt(e.files()[i]).Properties
			want[artapi.EvidenceSubjectProperty] = []string{"back/" + archivedSubject}
			storekit.Same(t, "properties of "+p, want, w.propsIn(other, p))
		}
	})

	t.Run("the same content is in the way", func(t *testing.T) {
		w, _, cold, e, other := archived(t)
		there := e.below("back/" + archivedSubject)
		storekit.Must(t, w.svc.PutEvidence(ctx, other, artapi.EvidenceFile{
			Path: there.doc, Content: []byte(e.doc + " of libs"), CreatedBy: "server", Properties: map[string][]string{"kept": {"yes"}},
		}))
		sha := evidenceSHA("libs", e.doc)
		storekit.Same(t, "references before", int64(1), w.hotRefs(sha))
		storekit.Must(t, restore(w, cold, w.restoreUnit(other, "back")))
		storekit.Same(t, "the file that was there", model.Properties{"kept": {"yes"}}, w.propsIn(other, there.doc))
		storekit.Same(t, "references after", int64(1), w.hotRefs(sha))
		storekit.Same(t, "the rest restored", there.files(), w.holds(other, there.files()...))
	})

	t.Run("other content is in the way", func(t *testing.T) {
		w, _, cold, e, other := archived(t)
		there := e.below("back/" + archivedSubject)
		storekit.Must(t, w.svc.PutEvidence(ctx, other, artapi.EvidenceFile{Path: there.doc, Content: []byte("another document"), CreatedBy: "server"}))
		tree := w.tree(other)
		err := restore(w, cold, w.restoreUnit(other, "back"))
		storekit.WantErr(t, err, ErrConflict)
		storekit.WantErr(t, err, kernel.ErrConflict)
		storekit.Same(t, "the destination after the refused restore", tree, w.tree(other))
		storekit.Same(t, "no reference taken", int64(0), w.hotRefs(evidenceSHA("libs", e.attachment)))
	})
}

// TestAccArchiveCompanionsRollBack: a store failure while a file's
// evidence is archived leaves the file and all its evidence hot, with no
// archive record, trash entry or cold reference; one while it is restored
// leaves them all archived and nothing hot; and the unit run again
// succeeds (#2781, LIFE-01a).
func TestAccArchiveCompanionsRollBack(t *testing.T) {
	ctx := t.Context()
	folder := artapi.EvidenceSubjectFolder(archivedSubject)
	doc := folder + "/" + sums("one").SHA256 + "/slsa-1-0a0a0a0a.json"
	docSHA := evidenceSHA("libs", doc)
	on := func(op, what string) func(string, string) bool {
		return func(o, w string) bool { return o == op && w == what }
	}
	for _, tc := range []struct {
		name         string
		skipTrashcan bool
		fail         func(op, what string) bool
	}{
		{"the folder's root is unreadable", false, on("get", artapi.EvidenceFolder)},
		{"the file's folder cannot be listed", false, on("descendants", folder)},
		{"a document's properties are unreadable", false, on("properties", doc)},
		{"a document cannot be trashed", false, on("trash", doc)},
		{"a document cannot be deleted", false, on("delete", doc)},
		{"the file's folder cannot be pruned", false, on("delete", folder)},
		{"the event cannot be staged", false, on("event", artapi.EvidenceFileChanged)},
		{"a document's content cannot be released", true, on("unref", docSHA)},
	} {
		t.Run("archive/"+tc.name, func(t *testing.T) {
			w, _, cold, e, req := archiveWithEvidence(t)
			hot := w.tree(w.loc)
			faulty := probed{Store: w.db, fail: tc.fail}
			w.svc.Store = faulty
			_, err := NewArchiveMover(faulty, w.svc, cold, nil).Move(ctx, req, tc.skipTrashcan, archiveChecks(t, w))
			storekit.WantErr(t, err, errBoom)
			storekit.Same(t, "the hot repository", hot, w.tree(w.loc))
			for _, p := range append(e.files(), archivedSubject) {
				records := storekit.Get[[]model.ArchivedItem](t)(w.db.ArchivedItems().FindItems(ctx, "libs", p))
				entries := storekit.Get[[]model.TrashEntry](t)(w.db.Trash().Find(ctx, "libs", p))
				it, _ := w.get(w.loc, p)
				if len(records) != 0 || len(entries) != 0 || w.coldRefs(it.Actual.SHA256) != 0 || w.hotRefs(it.Actual.SHA256) != 1 {
					t.Errorf("%s has %d archive records, %d trash entries, %d cold and %d hot references after the failed archive",
						p, len(records), len(entries), w.coldRefs(it.Actual.SHA256), w.hotRefs(it.Actual.SHA256))
				}
			}
			w.svc.Store = w.db
			result := storekit.Get[artapi.ArchiveResult](t)(NewArchiveMover(w.db, w.svc, cold, nil).Move(ctx, req, tc.skipTrashcan, archiveChecks(t, w)))
			storekit.Same(t, "the unit run again", int64(1), result.Files)
			storekit.Same(t, "nothing of it left hot", 0, len(w.holds(w.loc, append(e.files(), archivedSubject)...)))
		})
	}

	target := artapi.EvidenceSubjectFolder("back/"+archivedSubject) + strings.TrimPrefix(doc, folder)
	for _, tc := range []struct {
		name string
		fail func(op, what string) bool
	}{
		{"the target path is unreadable", on("get", target)},
		{"the document cannot be created", on("create", target)},
		{"the document's properties cannot be set", on("setProperties", target)},
		{"the event cannot be staged", on("event", artapi.EvidenceFileChanged)},
		{"the document's content cannot be referenced", on("ref", docSHA)},
	} {
		t.Run("restore/"+tc.name, func(t *testing.T) {
			w, _, cold, e, req := archiveWithEvidence(t)
			_ = storekit.Get[artapi.ArchiveResult](t)(NewArchiveMover(w.db, w.svc, cold, nil).Move(ctx, req, true, archiveChecks(t, w)))
			hot := w.tree(w.loc)
			unit := w.restoreUnit(w.loc, "back")
			faulty := probed{Store: w.db, fail: tc.fail}
			w.svc.Store = faulty
			completed := 0
			err := NewArchiveRestorer(faulty, w.svc, cold, nil).RestoreArchiveUnit(ctx, unit, archiveRestoreProgress(w, &completed))
			storekit.WantErr(t, err, errBoom)
			storekit.Same(t, "units recorded", 0, completed)
			storekit.Same(t, "the hot repository", hot, w.tree(w.loc))
			for _, p := range append(e.files(), archivedSubject) {
				record := w.archivedAt(p)
				if w.coldRefs(record.ColdBlobSHA256) != 1 || w.hotRefs(record.ColdBlobSHA256) != 0 {
					t.Errorf("%s has %d cold and %d hot references after the failed restore",
						p, w.coldRefs(record.ColdBlobSHA256), w.hotRefs(record.ColdBlobSHA256))
				}
			}
			w.svc.Store = w.db
			storekit.Must(t, NewArchiveRestorer(w.db, w.svc, cold, nil).RestoreArchiveUnit(ctx, unit, archiveRestoreProgress(w, &completed)))
			there := e.below("back/" + archivedSubject)
			storekit.Same(t, "the unit run again", there.files(), w.holds(w.loc, there.files()...))
		})
	}
}

// TestUnitArchivedEvidenceIsHidden: no restore selection names an archive
// record of an evidence file, by path, as a version's member or by a
// manifest's name, and a file's restore finds none where none was
// archived (#2781, LIFE-01a).
func TestUnitArchivedEvidenceIsHidden(t *testing.T) {
	ctx := t.Context()
	w, _, cold, e, req := archiveWithEvidence(t)
	_ = storekit.Get[artapi.ArchiveResult](t)(NewArchiveMover(w.db, w.svc, cold, nil).Move(ctx, req, true, archiveChecks(t, w)))
	restorer := archiveRestorer{store: w.db, items: w.svc, cold: cold}

	units, err := restorer.selectRestoreRecords(ctx, []artapi.ArchiveRestorePath{{Namespace: req.Namespace, Repository: "libs", Path: archivedSubject}}, false, 10)
	storekit.Must(t, err)
	if len(units) != 1 || len(units[0]) != 1 || units[0][0].Item.FullPath() != archivedSubject {
		t.Fatalf("the file's selection is %+v, want the file alone", units)
	}
	for _, p := range e.files() {
		_, err := restorer.selectRestoreRecords(ctx, []artapi.ArchiveRestorePath{{Namespace: req.Namespace, Repository: "libs", Path: p}}, false, 10)
		storekit.WantErr(t, err, kernel.ErrNotFound)
	}

	lead, companion := w.archivedAt(archivedSubject), w.archivedAt(e.doc)
	members, err := boundedRestoreRecords([]model.ArchivedItem{companion, lead}, map[int64]struct{}{}, 10)
	storekit.Must(t, err)
	storekit.Same(t, "a version's members", []model.ArchivedItem{lead}, members)
	_, err = boundedRestoreRecords([]model.ArchivedItem{companion}, map[int64]struct{}{}, 10)
	storekit.WantErr(t, err, kernel.ErrNotFound)

	named := companion
	named.ID, named.ManifestName, named.Item.Name = 0, "evidence-1-1.json", named.Item.Name+".copy"
	_ = storekit.Get[model.ArchivedItem](t)(w.db.ArchivedItems().AddItem(ctx, named))
	_, err = restorer.selectManifestRecords(ctx, artapi.ArchiveRestoreSelection{
		Namespace: req.Namespace, Manifests: []string{"evidence-1-1.json"}, WholeVersion: true, MaxFiles: 10,
	})
	storekit.WantErr(t, err, kernel.ErrInvalid)

	// A record archived before evidence was archived with its file.
	old, _, unit, records := archivedRestoreUnit(t)
	found, err := archiveRestorer{store: old.db, items: old.svc}.restoreCompanions(ctx, records, unit.Destinations[0].Prefix)
	storekit.Must(t, err)
	storekit.Same(t, "evidence of a record archived without any", 0, len(found))
}

// TestUnitArchiveWithoutEvidenceCostsOneRead: archiving in a repository
// that never held evidence reads the evidence folder's root once in each
// of the unit's two transactions and nothing below it (#2781, LIFE-01a).
func TestUnitArchiveWithoutEvidenceCostsOneRead(t *testing.T) {
	w, cold, req, _, _ := seedArchiveVersion(t)
	reads := 0
	counting := probed{Store: w.db, reads: &reads}
	w.svc.Store = counting
	_ = storekit.Get[artapi.ArchiveResult](t)(NewArchiveMover(counting, w.svc, cold, nil).Move(t.Context(), req, true, archiveChecks(t, w)))
	storekit.Same(t, "reads of evidence paths", 2, reads)
}

// failingArchiveListing is an archive store whose listing fails while
// fail is set.
type failingArchiveListing struct {
	port.ArchivedItemStore
	fail *bool
}

func (s failingArchiveListing) Items(ctx context.Context, f port.ArchivedFilter, p kernel.Page) ([]model.ArchivedItem, string, error) {
	if *s.fail {
		return nil, "", errBoom
	}
	return s.ArchivedItemStore.Items(ctx, f, p)
}

// TestAccArchiveCompanionsChangeDuringStaging: evidence that changes
// while a unit's content is copied between the tiers fails the unit with
// a conflict or the store's error and leaves it wholly where it was, and
// the unit run again takes the evidence there is then (#2781, LIFE-01a).
func TestAccArchiveCompanionsChangeDuringStaging(t *testing.T) {
	ctx := t.Context()
	t.Run("evidence is added while the unit is archived", func(t *testing.T) {
		w, _, cold, e, req := archiveWithEvidence(t)
		added := e.folder + "/" + sums("one").SHA256 + "/late-1-0d0d0d0d.json"
		once := false
		hooked := &archiveOpenHook{Store: cold, sha: sums("one").SHA256, hook: func(r io.ReadSeekCloser) io.ReadSeekCloser {
			if !once {
				once = true
				storekit.Must(t, w.svc.PutEvidence(ctx, w.loc, artapi.EvidenceFile{
					Path: added, Content: []byte("late"), CreatedBy: "server",
					Properties: map[string][]string{artapi.EvidenceSubjectProperty: {archivedSubject}},
				}))
			}
			return r
		}}
		_, err := NewArchiveMover(w.db, w.svc, hooked, nil).Move(ctx, req, true, archiveChecks(t, w))
		storekit.WantErr(t, err, kernel.ErrConflict)
		storekit.Same(t, "the unit after the conflict", append(e.files(), added, archivedSubject),
			w.holds(w.loc, append(e.files(), added, archivedSubject)...))
		storekit.Same(t, "archive records after the conflict", 0,
			len(storekit.Get[[]model.ArchivedItem](t)(w.db.ArchivedItems().FindItems(ctx, "libs", archivedSubject))))
		_ = storekit.Get[artapi.ArchiveResult](t)(NewArchiveMover(w.db, w.svc, hooked, nil).Move(ctx, req, true, archiveChecks(t, w)))
		storekit.Same(t, "the unit run again", 0, len(w.holds(w.loc, append(e.files(), added, archivedSubject)...)))
		_ = w.archivedAt(added)
	})

	for _, tc := range []struct {
		name string
		// change is what happens to the archive once the unit is read,
		// while its evidence's content is verified in the hot tier.
		change func(w *world, e evidenceOf, fail *bool)
		want   error
	}{
		{"evidence expires while the unit is restored", func(w *world, e evidenceOf, _ *bool) {
			record := w.archivedAt(e.attachment)
			storekit.Must(w.t, w.db.Tx(ctx, func(ctx context.Context) error {
				if err := w.db.ArchivedItems().DeleteItem(ctx, record.ID); err != nil {
					return err
				}
				_, err := w.db.ColdBlobs().Unref(ctx, record.ColdBlobSHA256, 1)
				return err
			}))
		}, kernel.ErrConflict},
		{"the archive cannot be listed when the unit is published", func(_ *world, _ evidenceOf, fail *bool) { *fail = true }, errBoom},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, _, cold, e, req := archiveWithEvidence(t)
			_ = storekit.Get[artapi.ArchiveResult](t)(NewArchiveMover(w.db, w.svc, cold, nil).Move(ctx, req, true, archiveChecks(t, w)))
			hot := w.tree(w.loc)
			unit := w.restoreUnit(w.loc, "")
			fail, once := false, false
			db := restoreBoundaries(w)
			db.archived = failingArchiveListing{w.db.ArchivedItems(), &fail}
			// The hot tier still holds the archived bytes until garbage
			// collection, so staging reads them there and not from cold.
			w.svc.Blobs = &archiveOpenHook{Store: w.svc.Blobs, sha: evidenceSHA("libs", e.attachment), hook: func(r io.ReadSeekCloser) io.ReadSeekCloser {
				if !once {
					once = true
					tc.change(w, e, &fail)
				}
				return r
			}}
			completed := 0
			err := NewArchiveRestorer(db, w.svc, cold, nil).RestoreArchiveUnit(ctx, unit, archiveRestoreProgress(w, &completed))
			storekit.WantErr(t, err, tc.want)
			storekit.Same(t, "units recorded", 0, completed)
			storekit.Same(t, "the hot repository", hot, w.tree(w.loc))
			fail = false
			storekit.Same(t, "the change was made", true, once)
			storekit.Must(t, NewArchiveRestorer(db, w.svc, cold, nil).RestoreArchiveUnit(ctx, unit, archiveRestoreProgress(w, &completed)))
			want := e.files()
			if tc.want == kernel.ErrConflict {
				want = []string{e.doc, e.hidden}
			}
			storekit.Same(t, "the unit run again", want, w.holds(w.loc, e.files()...))
		})
	}

	t.Run("the archive cannot be listed when the unit is read", func(t *testing.T) {
		w, _, cold, _, req := archiveWithEvidence(t)
		_ = storekit.Get[artapi.ArchiveResult](t)(NewArchiveMover(w.db, w.svc, cold, nil).Move(ctx, req, true, archiveChecks(t, w)))
		fail := true
		db := restoreBoundaries(w)
		db.archived = failingArchiveListing{w.db.ArchivedItems(), &fail}
		completed := 0
		err := NewArchiveRestorer(db, w.svc, cold, nil).RestoreArchiveUnit(ctx, w.restoreUnit(w.loc, ""), archiveRestoreProgress(w, &completed))
		storekit.WantErr(t, err, errBoom)
		storekit.Same(t, "units recorded", 0, completed)
	})
}

// TestUnitArchiveCompanionEdges: an evidence file is no archive unit of
// its own; a restore takes the evidence of its file's namespace alone and
// refuses evidence whose archived content is missing or of another size;
// and an evidence folder that holds a file the unit did not is left with
// it (#2781, LIFE-01a).
func TestUnitArchiveCompanionEdges(t *testing.T) {
	ctx := t.Context()
	w, _, cold, e, req := archiveWithEvidence(t)
	mover := archiveMover{store: w.db, items: w.svc, cold: cold}

	// The folder still holds the file's evidence, and a folder that is
	// gone needs no pruning.
	storekit.Must(t, w.db.Tx(ctx, func(ctx context.Context) error { return mover.pruneEvidenceFolder(ctx, w.loc, e.folder) }))
	storekit.Same(t, "evidence after pruning a folder in use", e.files(), w.holds(w.loc, e.files()...))
	storekit.Must(t, mover.pruneEvidenceFolder(ctx, w.loc, artapi.EvidenceSubjectFolder("app/none.jar")))

	doc, _ := w.get(w.loc, e.doc)
	alone := req
	alone.Item = &artapi.ArchiveItemRef{ID: doc.ID, Path: e.doc, SHA256: doc.Actual.SHA256, Updated: doc.Updated}
	_, err := NewArchiveMover(w.db, w.svc, cold, nil).Move(ctx, alone, true, archiveChecks(t, w))
	storekit.WantErr(t, err, kernel.ErrInvalid)
	storekit.Same(t, "evidence after the refused unit", e.files(), w.holds(w.loc, e.files()...))

	_ = storekit.Get[artapi.ArchiveResult](t)(NewArchiveMover(w.db, w.svc, cold, nil).Move(ctx, req, true, archiveChecks(t, w)))
	restorer := archiveRestorer{store: w.db, items: w.svc, cold: cold}
	lead, companion := w.archivedAt(archivedSubject), w.archivedAt(e.doc)
	foreign := companion
	foreign.ID, foreign.Namespace, foreign.Item.Name = 0, "another namespace", companion.Item.Name+".foreign"
	_ = storekit.Get[model.ArchivedItem](t)(w.db.ArchivedItems().AddItem(ctx, foreign))
	found := storekit.Get[[]restoreCompanion](t)(restorer.restoreCompanions(ctx, []model.ArchivedItem{lead}, "to"))
	storekit.Same(t, "the file's archived evidence", 3, len(found))
	there := e.below("to/" + archivedSubject)
	var paths []string
	for _, c := range found {
		paths = append(paths, c.path)
		storekit.Same(t, "the restored subject", "to/"+archivedSubject, c.subject)
	}
	slices.Sort(paths)
	storekit.Same(t, "where the evidence lands", sorted("", there.files()...), paths)

	missing := companion
	missing.ID = 1 << 40
	_, err = restorer.stageRestoreEvidence(ctx, []restoreCompanion{{record: missing}})
	storekit.WantErr(t, err, kernel.ErrNotFound)
	resized := companion
	resized.Item.Size++
	_, err = restorer.stageRestoreEvidence(ctx, []restoreCompanion{{record: companion}, {record: resized}})
	storekit.WantErr(t, err, kernel.ErrStore)
}
