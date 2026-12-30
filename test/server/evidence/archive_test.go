package evidence_test

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	"github.com/weaveplatform/artifactweave/internal/app/config"
	"github.com/weaveplatform/artifactweave/internal/artifacts"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/aql"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/gc"
	artmodel "github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	artport "github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/repos"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/search"
	evidenceapi "github.com/weaveplatform/artifactweave/internal/evidence/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/fs"
	"github.com/weaveplatform/artifactweave/internal/retention"
	"github.com/weaveplatform/artifactweave/internal/retention/core/archive"
	retmodel "github.com/weaveplatform/artifactweave/internal/retention/core/model"
	"github.com/weaveplatform/artifactweave/test/server/support"
	"github.com/weaveplatform/artifactweave/test/server/support/harness"
)

const (
	coldPackage        = "coldpkg"
	coldPackageVersion = "1.0.0"
	// The canonical path npm gives the version's tarball.
	coldTarball = coldPackage + "/-/" + coldPackage + "-" + coldPackageVersion + ".tgz"
)

// archiveWorld is lifeWorld with a cold tier and what serve builds over
// it: the artifacts module, whose archive mover and restorer are the ones
// under test, and the retention module, whose archive runs call the
// mover as a policy's run does.
type archiveWorld struct {
	*lifeWorld
	cold      blob.Store
	art       artifacts.Store
	ret       retention.Store
	runs      archive.Runs
	restorer  artifactsapi.ArchiveRestore
	kit       *accesstest.Kit
	admin     kernel.Principal
	caller    context.Context
	namespace string
}

func newArchiveWorld(t *testing.T, st harness.Store) *archiveWorld {
	t.Helper()
	ctx := t.Context()
	w := &archiveWorld{lifeWorld: newLifeWorld(t, st)}
	cold, err := fs.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	w.cold = cold
	var ok bool
	if w.art, ok = st.(artifacts.Store); !ok {
		t.Fatal("the composite store is not the artifacts module's")
	}
	if w.ret, ok = st.(retention.Store); !ok {
		t.Fatal("the composite store is not the retention module's")
	}
	w.kit = accesstest.Over(t, st, accesstest.WithProjectRepositories(support.ProjectRepositories(st)))
	access := w.kit.API()
	art, err := artifacts.New(artifacts.Deps{
		Store: w.art, Blobs: w.blobs, ColdBlobs: cold, Access: access, Work: w.queue, Settings: config.Default().Artifacts(),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(art.Close)
	module, err := retention.New(retention.Deps{
		Store: w.ret, Access: access, Repositories: repos.NewProjectRepositoryLookup(w.art),
		PackageIndex: art.API().PackageIndex, ArchiveItems: search.ArchiveItemReader(w.art),
		ItemRemoval: art.API().ItemRemoval, ArchiveMover: art.API().ArchiveMover,
		ArchiveRestorer: art.API().ArchiveRestorer, ColdBlobs: cold, NamespaceID: st.Instance().NamespaceID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := module.RegisterWork(w.queue); err != nil {
		t.Fatal(err)
	}
	w.runs, w.restorer = module.ArchiveRuns(), art.API().ArchiveRestorer
	if w.admin, err = access.Authenticator.Basic(ctx, "admin", "pw"); err != nil {
		t.Fatal(err)
	}
	w.caller = kernel.WithPrincipal(ctx, w.admin)
	if w.namespace, err = module.NamespaceID(ctx); err != nil {
		t.Fatal(err)
	}
	// The file frozen's evidence attaches.
	w.put("libs-local/"+reportPath, reportContent)
	return w
}

// archive runs a new policy of the legacy family with criteria to its
// end, as its manual trigger does, and returns the run.
func (w *archiveWorld) archive(key, criteria string, skipTrashcan bool) archive.RunDetails {
	w.t.Helper()
	ctx := w.t.Context()
	p := retmodel.ArchivePolicy{
		Key: key, Family: retmodel.ArchiveRetentionV1, Enabled: true, SkipTrashcan: skipTrashcan,
		Generation: key + "-generation", Criteria: []byte(criteria), ExpirationMonths: 1,
	}
	if err := w.ret.Archive().CreatePolicy(ctx, p); err != nil {
		w.t.Fatal(err)
	}
	run, err := w.runs.ManualRun(w.caller, p.Family, p.Key, false)
	if err != nil {
		w.t.Fatal(err)
	}
	if err := w.queue.EnsureFresh(ctx, archive.WorkKind, strconv.FormatInt(run.ID, 10)); err != nil {
		w.t.Fatal(err)
	}
	if run, err = w.runs.Get(w.caller, p.Family, run.ID); err != nil {
		w.t.Fatal(err)
	}
	return run
}

// archiveFile archives the one file at p of libs-local.
func (w *archiveWorld) archiveFile(key, p string, skipTrashcan bool) archive.RunDetails {
	w.t.Helper()
	folder, name := p[:strings.LastIndexByte(p, '/')], p[strings.LastIndexByte(p, '/')+1:]
	criteria, err := json.Marshal(map[string]string{
		"aqlQuery": `items.find({"repo":"libs-local","path":"` + folder + `","name":"` + name + `"})`,
	})
	if err != nil {
		w.t.Fatal(err)
	}
	return w.archive(key, string(criteria), skipTrashcan)
}

// moved fails unless run archived units units of bytes bytes and nothing
// else: the counts of a run over the same files without evidence.
func (w *archiveWorld) moved(step string, run archive.RunDetails, units, bytes int64) {
	w.t.Helper()
	if run.State != retmodel.ExecutionComplete || run.Total != units || run.Completed != units || run.Failed != 0 ||
		run.TotalBytes != bytes || run.SuccessBytes != bytes || run.FailureBytes != 0 {
		w.t.Fatalf("%s: the run ended %+v, want COMPLETE with %d units of %d bytes", step, run, units, bytes)
	}
}

// item is the file at p of repoKey.
func (w *archiveWorld) item(repoKey, p string) artmodel.Item {
	w.t.Helper()
	it, err := w.store.Items().Get(w.t.Context(), repoKey, false, p)
	if err != nil {
		w.t.Fatal(err)
	}
	return it
}

// archivedBy is the archive records of a run, the files it selected
// apart from their evidence.
func (w *archiveWorld) archivedBy(run int64) (files, evidence []artmodel.ArchivedItem) {
	w.t.Helper()
	page := kernel.Page{Limit: kernel.MaxLimit}
	for {
		batch, next, err := w.art.ArchivedItems().Items(w.t.Context(), artport.ArchivedFilter{ExecutionID: run}, page)
		if err != nil {
			w.t.Fatal(err)
		}
		for _, record := range batch {
			if artifactsapi.IsEvidencePath(record.Item.FullPath()) {
				evidence = append(evidence, record)
			} else {
				files = append(files, record)
			}
		}
		if next == "" {
			return files, evidence
		}
		page.After = next
	}
}

// coldRefs is how many archive records reference the content with the
// SHA-256, none when the cold index has no row of it.
func (w *archiveWorld) coldRefs(sha string) int64 {
	w.t.Helper()
	b, err := w.art.ColdBlobs().Get(w.t.Context(), sha)
	if errors.Is(err, kernel.ErrNotFound) {
		return 0
	}
	if err != nil {
		w.t.Fatal(err)
	}
	return b.Refs
}

// refCounts is the hot and the cold reference count of each content
// files names. An attachment's content is also the attached file's, and
// every attachment's, so a count is compared with what it was.
func (w *archiveWorld) refCounts(files map[string]string) map[string][2]int64 {
	w.t.Helper()
	out := map[string][2]int64{}
	for _, sha := range files {
		out[sha] = [2]int64{w.refs(sha), w.coldRefs(sha)}
	}
	return out
}

// wantRefs fails unless each content's counts are what they were in
// before, changed by hot and cold for each file of files that holds it.
func (w *archiveWorld) wantRefs(step string, files map[string]string, before map[string][2]int64, hot, cold int64) {
	w.t.Helper()
	holders := map[string]int64{}
	for _, sha := range files {
		holders[sha]++
	}
	for sha, n := range holders {
		wantHot, wantCold := before[sha][0]+hot*n, before[sha][1]+cold*n
		if gotHot, gotCold := w.refs(sha), w.coldRefs(sha); gotHot != wantHot || gotCold != wantCold {
			w.t.Errorf("%s: the content %s has %d hot and %d cold references, want %d and %d",
				step, sha, gotHot, gotCold, wantHot, wantCold)
		}
	}
}

// inCold fails unless the file at p of repoKey and its evidence, the
// files before names with their SHA-256, are archived by run and nowhere
// in the hot repository: no item, no record, a hot reference fewer than
// counts and a cold one more for each, and one archive record each, the
// evidence's with the file's times and no package version.
func (w *archiveWorld) inCold(
	step, repoKey, p string, before map[string]string, counts map[string][2]int64, run int64, records ...evidenceapi.Evidence,
) {
	w.t.Helper()
	w.sync()
	if _, err := w.store.Items().Get(w.t.Context(), repoKey, false, p); !errors.Is(err, kernel.ErrNotFound) {
		w.t.Errorf("%s: %s:%s is still hot (%v)", step, repoKey, p, err)
	}
	w.noEvidence(step, repoKey, p)
	for _, e := range records {
		w.noRecord(step, e.ID)
	}
	if got := w.recordsAbout(repoKey, p); len(got) != 0 {
		w.t.Errorf("%s: the index still holds %q about %s:%s", step, got, repoKey, p)
	}
	files, evidence := w.archivedBy(run)
	if len(files) != 1 || files[0].Item.FullPath() != p {
		w.t.Fatalf("%s: the run's file records are %+v, want the one of %s", step, files, p)
	}
	folder := artifactsapi.EvidenceSubjectFolder(p) + "/"
	archived := map[string]string{}
	for _, record := range evidence {
		archived[strings.TrimPrefix(record.Item.FullPath(), folder)] = record.ColdBlobSHA256
		if record.PackageType != "" || record.PackageName != "" || record.PackageVersion != "" || record.ManifestName != "" ||
			record.Namespace != files[0].Namespace || record.PolicyKey != files[0].PolicyKey ||
			!record.ArchivedAt.Equal(files[0].ArchivedAt) || !record.ExpiresAt.Equal(files[0].ExpiresAt) || record.ExpiresAt.IsZero() {
			w.t.Errorf("%s: the evidence record %+v does not follow its file's %+v", step, record, files[0])
		}
	}
	if !maps.Equal(archived, before) {
		w.t.Errorf("%s: the archived evidence is %v, want %v", step, archived, before)
	}
	w.wantRefs(step, before, counts, -1, 1)
	for _, e := range w.published() {
		if e.Topic != artifactsapi.EvidenceFileChanged && strings.Contains(string(e.Payload), artifactsapi.EvidenceFolder+"/") {
			w.t.Errorf("%s: %s names an evidence file: %s", step, e.Topic, e.Payload)
		}
	}
}

// plan asks, as the administrator, which units a restore of the archived
// paths of repoKey makes, to their original place or to to.
func (w *archiveWorld) plan(repoKey string, whole bool, to artifactsapi.ArchiveRestoreLocation, paths ...string) ([]artifactsapi.ArchiveRestoreUnit, error) {
	w.t.Helper()
	request := artifactsapi.ArchiveRestorePlan{
		Selection: artifactsapi.ArchiveRestoreSelection{Namespace: w.namespace, WholeVersion: whole, MaxFiles: 100},
		Original:  to.Repository == "", Target: to,
	}
	for _, p := range paths {
		request.Selection.Paths = append(request.Selection.Paths,
			artifactsapi.ArchiveRestorePath{Namespace: w.namespace, Repository: repoKey, Path: p})
	}
	var units []artifactsapi.ArchiveRestoreUnit
	err := w.store.Tx(w.asAdmin(w.t.Context()), func(ctx context.Context) error {
		var err error
		units, err = w.restorer.PlanArchiveRestore(ctx, request)
		return err //nolint:wrapcheck // the planner's error is the answer
	})
	return units, err //nolint:wrapcheck // the planner's error is the answer
}

// asAdmin is ctx with the administrator and their permissions, as the
// server's middleware leaves them for a handler.
func (w *archiveWorld) asAdmin(ctx context.Context) context.Context {
	w.t.Helper()
	ctx, err := w.kit.Authorize(ctx, w.admin, false)
	if err != nil {
		w.t.Fatal(err)
	}
	return ctx
}

// bring restores the archived file at p of repoKey to its original place
// or to to, as a restore job runs each unit of its plan.
func (w *archiveWorld) bring(repoKey, p string, to artifactsapi.ArchiveRestoreLocation) error {
	w.t.Helper()
	units, err := w.plan(repoKey, false, to, p)
	if err != nil {
		return err
	}
	for _, unit := range units {
		if len(unit.Files) != 1 || unit.Files[0].Path != repoKey+"/"+p {
			w.t.Errorf("the restore of %s is planned over %+v, want the file alone", p, unit.Files)
		}
		if err := w.restorer.RestoreArchiveUnit(w.t.Context(), unit, artifactsapi.ArchiveRestoreChecks{
			Authorize: func(ctx context.Context) (context.Context, error) { return w.asAdmin(ctx), nil },
			Record:    func(context.Context, artifactsapi.ArchiveRestoreDestination) error { return nil },
		}); err != nil {
			return err //nolint:wrapcheck // the restorer's error is the answer
		}
	}
	return nil
}

// frozen puts a file at p of libs-local that held earlier content with
// evidence of its own and now holds content with evidence and an
// attachment, and returns the two records, the hidden one first.
func (w *archiveWorld) frozen(p, content string) (hidden, current evidenceapi.Evidence) {
	w.t.Helper()
	w.put("libs-local/"+p, "earlier "+content)
	hidden = w.record(w.about(p, "earlier "+content, ""))
	w.put("libs-local/"+p, content)
	current = w.record(w.attached("admin", p, content))
	w.sync()
	return hidden, current
}

// TestAccEvidenceArchive: an archive run over a file and over a package
// version takes their evidence, hidden evidence and attachments included,
// out of the hot repository, the index and every read, releases its hot
// references and records it in the archive with the file's times; the
// run reports the units and bytes of the files alone. With a policy that
// keeps the trash can, the trash can holds the evidence with the file and
// a trash restore brings both back (#2781, LIFE-01a).
func TestAccEvidenceArchive(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newArchiveWorld(t, st)

		func() {
			const p = "org/cold/a.bin"
			hidden, current := w.frozen(p, "cold content")
			before := w.evidenceFiles("libs-local", p)
			if len(before) != 3 {
				t.Fatalf("the file has the evidence %v, want two documents and an attachment", before)
			}
			size, counts := w.item("libs-local", p).Size, w.refCounts(before)
			run := w.archiveFile("cold-file", p, true)
			w.moved("a file", run, 1, size)
			w.inCold("a file", "libs-local", p, before, counts, run.ID, hidden, current)
			if got := w.trashed("libs-local"); len(got) != 0 {
				t.Errorf("a policy that skips the trash can left %q in it", got)
			}
		}()

		func() {
			w.local("npm-cold", repo.NPM)
			w.must(support.Do(t, w.h, http.MethodPut, "/artifactory/api/npm/npm-cold/"+coldPackage, map[string]string{
				"Authorization": support.Basic("admin", "pw")["Authorization"], "Content-Type": "application/json",
			}, support.NPMPublishBody(coldPackage, coldPackageVersion)), http.StatusCreated)
			e := w.evidenced("npm-cold", coldTarball, string(support.NPMTarballOf(coldPackage, coldPackageVersion)))
			w.sync()
			before := w.evidenceFiles("npm-cold", coldTarball)
			if len(before) != 1 {
				t.Fatalf("the tarball has the evidence %v, want one document", before)
			}
			size, counts := w.item("npm-cold", coldTarball).Size, w.refCounts(before)
			run := w.archive("cold-version",
				`{"packageRetention":true,"packageSearchCriteriaForm":{"packageType":"npm","packageRepos":["npm-cold"]}}`, true)
			w.moved("a package version", run, 1, size)
			w.inCold("a package version", "npm-cold", coldTarball, before, counts, run.ID, e)
			files, _ := w.archivedBy(run.ID)
			if files[0].PackageName != coldPackage || files[0].PackageVersion != coldPackageVersion {
				t.Errorf("the tarball's record is of %s %s", files[0].PackageName, files[0].PackageVersion)
			}
			reader, ok := w.art.ArchivedItems().(artport.ArchivedRestoreReader)
			if !ok {
				t.Fatal("the archive store reads no version")
			}
			members, err := reader.RestoreVersion(t.Context(), artport.ArchivedVersionKey{
				Namespace: w.namespace, RepoKey: "npm-cold", PackageType: string(repo.NPM),
				PackageName: coldPackage, PackageVersion: coldPackageVersion,
			}, run.ID, 10)
			if err != nil || len(members) != 1 || members[0].ID != files[0].ID {
				t.Errorf("the archived version's members are %+v, %v; want the tarball alone", members, err)
			}
		}()

		func() {
			const p = "org/cold/kept.bin"
			hidden, current := w.frozen(p, "kept content")
			before := w.evidenceFiles("libs-local", p)
			size, counts := w.item("libs-local", p).Size, w.refCounts(before)
			run := w.archiveFile("cold-kept", p, false)
			w.moved("a policy that keeps the trash can", run, 1, size)
			w.sync()
			w.noEvidence("a policy that keeps the trash can", "libs-local", p)
			w.noRecord("a policy that keeps the trash can", current.ID)
			if n := w.trashedEvidence("libs-local", p); n != len(before) || !slices.Contains(w.trashed("libs-local"), p) {
				t.Fatalf("the trash can holds %q, want %s and its %d evidence files", w.trashed("libs-local"), p, len(before))
			}
			// A trash entry holds the reference its item held.
			w.wantRefs("a policy that keeps the trash can", before, counts, 0, 1)
			w.restore("libs-local/"+p, "")
			w.sync()
			if got := w.evidenceFiles("libs-local", p); !maps.Equal(got, before) {
				t.Errorf("the trash restore brought back %v, want %v", got, before)
			}
			w.wantRecord("after the trash restore", hidden)
			w.wantRecord("after the trash restore", current)
			if got := w.reads("libs-local/" + p); !slices.Equal(got, []string{current.ID}) {
				t.Errorf("after the trash restore a read returns %q, want %q", got, current.ID)
			}
		}()
	})
}

// TestAccEvidenceArchiveRestore: a restore of an archived file to its
// original place brings its evidence back with the ids, verdicts and
// attachments it had; to another repository and path it brings it there
// under new ids, about the file's new path; evidence already there with
// the same content is kept, and other content in its way fails the
// restore whole (#2781, LIFE-01a).
func TestAccEvidenceArchiveRestore(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newArchiveWorld(t, st)
		const p = "org/cold/b.bin"
		hidden, current := w.frozen(p, "restored content")
		before := w.evidenceFiles("libs-local", p)
		counts := w.refCounts(before)
		run := w.archiveFile("cold-restored", p, true)
		w.moved("the archive", run, 1, int64(len("restored content")))
		w.inCold("the archive", "libs-local", p, before, counts, run.ID, hidden, current)

		if err := w.bring("libs-local", p, artifactsapi.ArchiveRestoreLocation{}); err != nil {
			t.Fatal(err)
		}
		w.sync()
		if got := w.evidenceFiles("libs-local", p); !maps.Equal(got, before) {
			t.Errorf("the restore brought back %v, want %v", got, before)
		}
		w.wantRecord("at the original place", hidden)
		w.wantRecord("at the original place", current)
		if got := w.reads("libs-local/" + p); !slices.Equal(got, []string{current.ID}) {
			t.Errorf("at the original place a read returns %q, want %q", got, current.ID)
		}
		// A restore leaves the archive as it was.
		w.wantRefs("at the original place", before, counts, 0, 1)
		if got := w.download(current.Path); sha256Hex(got) != current.SHA256 {
			t.Errorf("the restored document reads %q", got)
		}
		if got := w.download(current.Attachments[0].Path); got != reportContent {
			t.Errorf("the restored attachment reads %q, want the report", got)
		}

		// The same archive again, to another repository and path.
		there := "back/" + p
		target := artifactsapi.ArchiveRestoreLocation{Repository: "other-local", Prefix: "back", Rule: "central"}
		if err := w.bring("libs-local", p, target); err != nil {
			t.Fatal(err)
		}
		w.sync()
		if got := w.evidenceFiles("other-local", there); !maps.Equal(got, before) {
			t.Errorf("the restore elsewhere brought %v, want %v", got, before)
		}
		movedHidden, movedCurrent := elsewhere(hidden, "other-local", there), elsewhere(current, "other-local", there)
		if movedCurrent.ID == current.ID {
			t.Error("the evidence restored elsewhere kept its id")
		}
		w.wantRecord("at another place", movedHidden)
		w.wantRecord("at another place", movedCurrent)
		w.wantRecord("at the original place still", current)
		if got := w.reads("other-local/" + there); !slices.Equal(got, []string{movedCurrent.ID}) {
			t.Errorf("at another place a read returns %q, want %q", got, movedCurrent.ID)
		}

		// Evidence in the way: the same content is kept, other content
		// refuses the unit and leaves nothing of it.
		same := "same/" + p
		if err := w.files.Put(t.Context(), artifactsapi.EvidenceFile{
			Repository: "other-local", Path: elsewhere(current, "other-local", same).Path,
			Content: []byte(w.download(current.Path)), CreatedBy: "alice",
		}); err != nil {
			t.Fatal(err)
		}
		target.Prefix = "same"
		if err := w.bring("libs-local", p, target); err != nil {
			t.Fatalf("the restore over evidence of the same content: %v", err)
		}
		if got := w.evidenceFiles("other-local", same); !maps.Equal(got, before) {
			t.Errorf("the restore over evidence of the same content left %v, want %v", got, before)
		}
		if got := w.refs(current.SHA256); got != counts[current.SHA256][0]+2 {
			t.Errorf("the document has %d references, want one for each of the three places it is at", got)
		}

		other := "other/" + p
		if err := w.files.Put(t.Context(), artifactsapi.EvidenceFile{
			Repository: "other-local", Path: elsewhere(current, "other-local", other).Path,
			Content: []byte("another document"), CreatedBy: "alice",
		}); err != nil {
			t.Fatal(err)
		}
		tree := w.tree("other-local")
		target.Prefix = "other"
		if err := w.bring("libs-local", p, target); !errors.Is(err, kernel.ErrConflict) {
			t.Fatalf("the restore over other evidence answered %v, want a conflict", err)
		}
		if got := w.tree("other-local"); !slices.Equal(got, tree) {
			t.Errorf("the refused restore changed other-local:\n%q\nwant\n%q", got, tree)
		}
	})
}

// TestAccEvidenceArchiveHidden: nothing a client can ask of the archive
// names an archived evidence file: not an archive search, the package
// search, a run's units, or a restore's selection by path, by version or
// by manifest (#2781, LIFE-01a).
func TestAccEvidenceArchiveHidden(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newArchiveWorld(t, st)
		ctx := t.Context()
		const p = "org/cold/c.bin"
		_, current := w.frozen(p, "hidden content")
		file := w.archiveFile("cold-hidden-file", p, true)
		w.local("npm-cold", repo.NPM)
		w.must(support.Do(t, w.h, http.MethodPut, "/artifactory/api/npm/npm-cold/"+coldPackage, map[string]string{
			"Authorization": support.Basic("admin", "pw")["Authorization"], "Content-Type": "application/json",
		}, support.NPMPublishBody(coldPackage, coldPackageVersion)), http.StatusCreated)
		tarball := w.evidenced("npm-cold", coldTarball, string(support.NPMTarballOf(coldPackage, coldPackageVersion)))
		version := w.archive("cold-hidden-version",
			`{"packageRetention":true,"packageSearchCriteriaForm":{"packageType":"npm","packageRepos":["npm-cold"]}}`, true)
		files, evidence := w.archivedBy(version.ID)
		if _, more := w.archivedBy(file.ID); len(files) != 1 || len(evidence) != 1 || len(more) != 3 {
			t.Fatalf("the runs archived %d files and %d and %d evidence files, want 1, 1 and 3", len(files), len(evidence), len(more))
		}

		for _, query := range []string{
			`items.find({})`, `items.find({"repo":"libs-local"})`, `items.find({"path":{"$match":".evidence*"}})`,
			`items.find({"name":"` + current.Name + `"})`,
		} {
			found, err := search.ArchivedAQLSearch(ctx, w.art.ArchivedItems(), query, aql.Options{Now: time.Now()})
			if err != nil {
				t.Fatalf("%s: %v", query, err)
			}
			raw, err := json.Marshal(found.Rows)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(raw), artifactsapi.EvidenceFolder) {
				t.Errorf("the archive search %s names evidence: %s", query, raw)
			}
			if query == `items.find({})` && found.Total != 2 {
				t.Errorf("the archive search finds %d rows, want the file and the tarball: %s", found.Total, raw)
			}
		}
		packages, err := search.ArchivedPackageSearcher(w.art, time.Now)(
			ctx, artifactsapi.ArchivedScope{}, artifactsapi.ArchivedPackageQuery{PackageType: string(repo.NPM)})
		if err != nil || len(packages) != 1 || packages[0].Name != coldPackage || packages[0].ManifestName != files[0].ManifestName {
			t.Errorf("the package search finds %+v, %v; want the one version", packages, err)
		}
		for _, run := range []archive.RunDetails{file, version} {
			units, _, err := w.runs.Units(w.caller, run.PolicyFamily, run.PolicyKey, run.ID, kernel.Page{})
			if err != nil || len(units) != 1 {
				t.Fatalf("the units of run %d: %+v, %v; want one", run.ID, units, err)
			}
			if raw, err := json.Marshal(units); err != nil || strings.Contains(string(raw), artifactsapi.EvidenceFolder) {
				t.Errorf("the units of run %d name evidence: %s, %v", run.ID, raw, err)
			}
		}

		for _, path := range []string{current.Path, current.Attachments[0].Path} {
			if _, err := w.plan("libs-local", false, artifactsapi.ArchiveRestoreLocation{}, path); !errors.Is(err, kernel.ErrNotFound) {
				t.Errorf("a restore of %s answered %v, want it not found", path, err)
			}
		}
		if _, err := w.plan("npm-cold", true, artifactsapi.ArchiveRestoreLocation{}, tarball.Path); err == nil {
			t.Error("a restore of a version by its evidence was planned")
		}
		units, err := w.plan("npm-cold", true, artifactsapi.ArchiveRestoreLocation{}, coldTarball)
		if err != nil || len(units) != 1 || len(units[0].Files) != 1 || units[0].Files[0].ID != files[0].ID {
			t.Errorf("a restore of the version is planned as %+v, %v; want the tarball alone", units, err)
		}
		var byManifest []artifactsapi.ArchiveRestoreUnit
		err = w.store.Tx(w.asAdmin(ctx), func(ctx context.Context) error {
			var err error
			byManifest, err = w.restorer.PlanArchiveRestore(ctx, artifactsapi.ArchiveRestorePlan{
				Selection: artifactsapi.ArchiveRestoreSelection{
					Namespace: w.namespace, Manifests: []string{files[0].ManifestName}, WholeVersion: true, MaxFiles: 100,
				},
				Original: true,
			})
			return err //nolint:wrapcheck // the planner's error is the answer
		})
		if err != nil || len(byManifest) != 1 || len(byManifest[0].Files) != 1 || byManifest[0].Files[0].ID != files[0].ID {
			t.Errorf("a restore by manifest is planned as %+v, %v; want the tarball alone", byManifest, err)
		}
	})
}

// TestAccEvidenceArchiveExpiry: the sweep that expires an archived file
// expires its evidence with it, since both carry one expiry time: no
// record and no cold reference of either is left (#2781, LIFE-01a).
func TestAccEvidenceArchiveExpiry(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newArchiveWorld(t, st)
		ctx := t.Context()
		const p = "org/cold/d.bin"
		w.frozen(p, "expiring content")
		before := w.evidenceFiles("libs-local", p)
		// A file archived later, which the cutoff between the two leaves.
		const later = "org/cold/e.bin"
		w.frozen(later, "lasting content")
		lasting := w.evidenceFiles("libs-local", later)
		run := w.archiveFile("cold-expiring", p, true)
		files, evidence := w.archivedBy(run.ID)
		if len(files) != 1 || len(evidence) != len(before) || len(before) != 3 {
			t.Fatalf("the run archived %d files and %d evidence files, want 1 and 3", len(files), len(evidence))
		}
		kept := w.archiveFile("cold-lasting", later, true)
		keptFiles, _ := w.archivedBy(kept.ID)
		if len(keptFiles) != 1 || !keptFiles[0].ExpiresAt.After(files[0].ExpiresAt) {
			t.Fatalf("the later archive expires at %v, want after %v", keptFiles, files[0].ExpiresAt)
		}

		store, ok := st.(gc.ColdStore)
		if !ok {
			t.Fatal("the composite store is not the cold collector's")
		}
		sweep := &gc.Cold{Store: store, Blobs: w.cold}
		var expired int64
		checks := artifactsapi.ArchivePurgeChecks{
			Fence: func(context.Context) error { return nil },
			Record: func(_ context.Context, progress artifactsapi.ArchivePurgeProgress) error {
				expired += progress.Added
				return nil
			},
		}
		// Before the expiry nothing goes.
		if _, err := sweep.Sweep(ctx, files[0].ExpiresAt.Add(-time.Hour), 0, checks); err != nil {
			t.Fatal(err)
		}
		if again, held := w.archivedBy(run.ID); len(again) != 1 || len(held) != 3 || expired != 0 {
			t.Fatalf("a sweep before the expiry left %d files and %d evidence files and expired %d", len(again), len(held), expired)
		}
		// The first run's records expire at files[0].ExpiresAt, the
		// second's later: a cutoff just past the first takes them alone.
		if _, err := sweep.Sweep(ctx, files[0].ExpiresAt.Add(time.Microsecond), 0, checks); err != nil {
			t.Fatal(err)
		}
		if again, held := w.archivedBy(run.ID); len(again) != 0 || len(held) != 0 {
			t.Errorf("the sweep left %d file records and %d evidence records", len(again), len(held))
		}
		if expired != 4 {
			t.Errorf("the sweep expired %d records, want the file's and its three evidence files'", expired)
		}
		if again, held := w.archivedBy(kept.ID); len(again) != 1 || len(held) != len(lasting) {
			t.Errorf("the sweep left %d file records and %d evidence records of the later archive, want 1 and %d", len(again), len(held), len(lasting))
		}
		// Each content keeps the references of the later archive's
		// records alone: the attachment's is in both.
		left := map[string]int64{keptFiles[0].ColdBlobSHA256: 1}
		for _, sha := range lasting {
			left[sha]++
		}
		expiredContent := maps.Clone(before)
		expiredContent[p] = files[0].ColdBlobSHA256
		for name, sha := range expiredContent {
			if n := w.coldRefs(sha); n != left[sha] {
				t.Errorf("the expired %s keeps %d cold references, want %d", name, n, left[sha])
			}
		}
		for sha, want := range left {
			if n := w.coldRefs(sha); n != want {
				t.Errorf("the later archive's content %s has %d cold references, want %d", sha, n, want)
			}
		}
	})
}
