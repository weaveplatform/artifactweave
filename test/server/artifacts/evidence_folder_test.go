package artifacts_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access"
	"github.com/weaveplatform/artifactweave/internal/access/core/authn"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	appsql "github.com/weaveplatform/artifactweave/internal/app/adapters/sql"
	artifactsmodule "github.com/weaveplatform/artifactweave/internal/artifacts"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	artmodel "github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/blobtest"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/fs"
	"github.com/weaveplatform/artifactweave/internal/platform/crypt"
	"github.com/weaveplatform/artifactweave/internal/platform/instance"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/dialect"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
	"github.com/weaveplatform/artifactweave/internal/retention"
	retmodel "github.com/weaveplatform/artifactweave/internal/retention/core/model"
	"github.com/weaveplatform/artifactweave/test/server/support/harness"
)

// evidenceReadOnly is 7.x's refusal of a write below a repository's
// .evidence folder, captured for a PUT (research 46): it names the folder
// of the repository written to, never the path the client sent.
const evidenceReadOnly = "The .evidence directory is read-only: skipping the operation on: '%s/.evidence/'"

// evidenceFolderWorld is the production router over one store, with the
// evidence files port of an artifacts module over the same store and blob
// store: what the evidence module writes with, and no client can.
//
// It holds the generic repositories libs-local and other-local, and
// mvn-local, a Maven repository that handles no snapshots, whose resolver
// reads every download's path.
type evidenceFolderWorld struct {
	t     *testing.T
	h     http.Handler
	db    harness.Store
	files artifactsapi.EvidenceFiles
}

// retargetingGate is a BEFORE_UPLOAD worker that moves the upload of
// other-local/retarget.bin into libs-local's evidence folder.
type retargetingGate struct{}

func (retargetingGate) Wants(action, repoKey, p string) bool {
	return action == artifactsapi.ActionBeforeUpload && repoKey == "other-local" && p == "retarget.bin"
}

func (retargetingGate) Before(context.Context, artifactsapi.GateRequest) (artifactsapi.GateDecision, error) {
	return artifactsapi.GateDecision{ModifiedRepoPath: "libs-local/.evidence/planted.bin", ModifiedBy: "mover"}, nil
}

// overEvidenceStores runs suite over a new world on each store.
func overEvidenceStores(t *testing.T, suite func(*testing.T, *evidenceFolderWorld)) {
	t.Helper()
	overStores(t, func(t *testing.T, db harness.Store) { suite(t, newEvidenceFolderWorld(t, db)) })
}

// overStores runs suite over the in-memory store and over SQLite and
// PostgreSQL, each a new store.
func overStores(t *testing.T, suite func(*testing.T, harness.Store)) {
	t.Helper()
	t.Run("inmem", func(t *testing.T) { suite(t, inmem.New()) })
	// The composite store seals columns on every engine, as serve does.
	keys, err := crypt.New(bytes.Repeat([]byte{7}, 32))
	if err != nil {
		t.Fatal(err)
	}
	sqltest.RunModule(t, appsql.Modules(), func(s *dialect.Store) *appsql.Store { return appsql.New(s.DB(), s.Dialect(), keys) },
		func(t *testing.T, newStore func(*testing.T) *appsql.Store) { suite(t, newStore(t)) },
		sqltest.WithPostgres(), sqltest.WithKeyring(keys))
}

func newEvidenceFolderWorld(t *testing.T, db harness.Store) *evidenceFolderWorld {
	t.Helper()
	ctx := t.Context()
	cheapSeed(t, db)
	for _, c := range []repo.Config{
		{Key: "libs-local", Class: repo.Local, PackageType: repo.Generic},
		{Key: "other-local", Class: repo.Local, PackageType: repo.Generic},
		{Key: "mvn-local", Class: repo.Local, PackageType: repo.Maven, HandleSnapshots: ptr(false)},
	} {
		storekit.Must(t, db.Repos().Create(ctx, *repo.Defaults(&c)))
	}
	blobs := storekit.Get[*fs.Store](t)(fs.New(t.TempDir()))
	cold := storekit.Get[*fs.Store](t)(fs.New(t.TempDir()))
	auth := storekit.Get[*authn.Authenticator](t)(authn.NewAuthenticator(db.Users(), db.Settings(), authn.Options{Hash: testHash}))
	accessModule := storekit.Get[*access.Module](t)(access.New(access.Deps{Store: db, Authenticator: auth}))
	moduleStore, ok := db.(artifactsmodule.Store)
	if !ok {
		t.Fatalf("%T is not the artifacts module's store", db)
	}
	// The archive tier is there for the archive restore, which is one of
	// the writes the folder refuses.
	module := storekit.Get[*artifactsmodule.Module](t)(artifactsmodule.New(artifactsmodule.Deps{
		Store: moduleStore, Blobs: blobs, ColdBlobs: cold, Access: accessModule.API(),
	}))
	storekit.Must(t, instance.EnsureInstance(ctx, db))
	retentionModule := storekit.Get[*retention.Module](t)(retention.New(retention.Deps{
		Store: db, Access: accessModule.API(), ColdBlobs: cold, NamespaceID: db.Instance().NamespaceID,
		ArchiveRestorer: module.API().ArchiveRestorer,
	}))
	w := &evidenceFolderWorld{t: t, db: db, files: module.API().EvidenceFiles}
	w.h = New(Config{
		Store: db, Blobs: blobs, ColdBlobs: cold, Auth: auth, Access: accessModule.API(),
		Retention: retentionModule, Gate: retargetingGate{},
	})
	w.archive(cold, "origin", ".evidence/aa", "old.json", "archived")
	w.archive(cold, "origin", "aa", "old.txt", "archived file")
	return w
}

// archive records content as a file of the archive tier that was archived
// from repoKey at dir/name.
func (w *evidenceFolderWorld) archive(cold blob.Store, repoKey, dir, name, content string) {
	w.t.Helper()
	ctx := w.t.Context()
	namespace := storekit.Get[string](w.t)(instance.EnsureNamespace(ctx, w.db.Instance()))
	at := storekit.At(1)
	run := storekit.Get[retmodel.ArchiveExecution](w.t)(w.db.Archive().CreateExecution(ctx, retmodel.ArchiveExecution{
		Kind: retmodel.ExecutionArchive, State: retmodel.ExecutionComplete, Started: at,
	}))
	info := blobtest.Put(ctx, w.t, cold, []byte(content))
	hash := kernel.Checksums(info.Digests)
	storekit.Get[blob.Blob](w.t)(w.db.ColdBlobs().Ref(ctx, blob.Blob{Checksums: hash, Size: info.Size, Created: at}, 1))
	storekit.Get[artmodel.ArchivedItem](w.t)(w.db.ArchivedItems().AddItem(ctx, artmodel.ArchivedItem{
		Namespace: namespace, ExecutionID: run.ID, ArchivedAt: at, ColdBlobSHA256: hash.SHA256,
		Item: artmodel.Item{RepoKey: repoKey, Path: dir, Name: name, Size: info.Size, Actual: hash, Created: at},
	}))
}

// evidence stores an evidence file as the evidence module does.
func (w *evidenceFolderWorld) evidence(repoKey, p, content string, props map[string][]string) {
	w.t.Helper()
	storekit.Must(w.t, w.files.Put(w.t.Context(), artifactsapi.EvidenceFile{
		Repository: repoKey, Path: p, Content: []byte(content), Properties: props, CreatedBy: "evidence",
	}))
}

// send serves one request as the administrator; headers are name, value
// pairs.
func (w *evidenceFolderWorld) send(method, p, body string, headers ...string) *httptest.ResponseRecorder {
	w.t.Helper()
	all := basic("admin", "pw")
	for i := 0; i+1 < len(headers); i += 2 {
		all[headers[i]] = headers[i+1]
	}
	return do(w.t, w.h, method, p, all, body)
}

// put uploads content to p, a repository key and path.
func (w *evidenceFolderWorld) put(p, content string) {
	w.t.Helper()
	wantStatus(w.t, w.send(http.MethodPut, "/artifactory/"+p, content), http.StatusCreated)
}

// tree lists what a repository holds: each folder as "path/" and each
// file as "path sha256", in order.
func (w *evidenceFolderWorld) tree(repoKey string) []string {
	w.t.Helper()
	out := []string{}
	page := kernel.Page{Limit: kernel.MaxLimit}
	for {
		batch, next, err := w.db.Items().Descendants(w.t.Context(), repoKey, false, "", page)
		storekit.Must(w.t, err)
		for _, it := range batch {
			if it.Folder {
				out = append(out, it.FullPath()+"/")
				continue
			}
			out = append(out, it.FullPath()+" "+it.Actual.SHA256)
		}
		if next == "" {
			slices.Sort(out)
			return out
		}
		page.After = next
	}
}

// trees is every repository's tree, for a request that must change none.
func (w *evidenceFolderWorld) trees() map[string][]string {
	w.t.Helper()
	out := map[string][]string{}
	for _, key := range []string{"libs-local", "other-local", "mvn-local"} {
		out[key] = w.tree(key)
	}
	return out
}

// properties reads the properties of the item at p of repoKey.
func (w *evidenceFolderWorld) properties(repoKey, p string) artmodel.Properties {
	w.t.Helper()
	it := storekit.Get[artmodel.Item](w.t)(w.db.Items().Get(w.t.Context(), repoKey, false, p))
	return storekit.Get[artmodel.Properties](w.t)(w.db.Items().Properties(w.t.Context(), it.ID))
}

// wantEvidenceRefused fails unless rec is the folder's refusal for
// repoKey: 403 with the captured text and nothing else.
func wantEvidenceRefused(t *testing.T, rec *httptest.ResponseRecorder, repoKey string) {
	t.Helper()
	var env struct {
		Errors []struct {
			Status  int    `json:"status"`
			Message string `json:"message"`
		} `json:"errors"`
	}
	want := fmt.Sprintf(evidenceReadOnly, repoKey)
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil || rec.Code != http.StatusForbidden ||
		len(env.Errors) != 1 || env.Errors[0].Status != http.StatusForbidden || env.Errors[0].Message != want {
		t.Fatalf("answer %d %s, want 403 %q", rec.Code, rec.Body, want)
	}
}

// evidenceTree is libs-local's evidence folder as the tests seed it.
func evidenceTree(content string) []string {
	return []string{".evidence/", ".evidence/aa/", ".evidence/aa/doc.json " + sha256Hex(content)}
}

// TestAccEvidenceFolderReads: a file the port put is read as any other
// file is: its download is the bytes put, and the storage API describes it
// and lists the folders above it. A copy out of the folder is refused, as
// a move is: evidence is copied with the file it is about.
// A format's resolver has no say in the path of an evidence file: the
// Maven repository refuses a snapshot's download elsewhere and serves the
// one in its evidence folder.
func TestAccEvidenceFolderReads(t *testing.T) {
	overEvidenceStores(t, func(t *testing.T, w *evidenceFolderWorld) {
		const content = `{"evidence":true}`
		w.evidence("libs-local", ".evidence/aa/doc.json", content, map[string][]string{"release": {"1.0"}})

		rec := w.send(http.MethodGet, "/artifactory/libs-local/.evidence/aa/doc.json", "")
		wantStatus(t, rec, http.StatusOK)
		if rec.Body.String() != content {
			t.Errorf("download %q, want %q", rec.Body, content)
		}

		const storage = "/artifactory/api/storage/libs-local"
		rec = w.send(http.MethodGet, storage+"/.evidence/aa/doc.json", "")
		wantStatus(t, rec, http.StatusOK)
		file := decodeObject(t, rec.Body.String())
		sums, _ := file["checksums"].(map[string]any)
		if file["repo"] != "libs-local" || file["path"] != "/.evidence/aa/doc.json" ||
			file["size"] != strconv.Itoa(len(content)) || file["createdBy"] != "evidence" ||
			sums["sha256"] != sha256Hex(content) || sums["sha1"] != sha1Hex(content) {
			t.Errorf("file info %v", file)
		}
		rec = w.send(http.MethodGet, storage+"/.evidence/aa/doc.json?properties=release", "")
		wantStatus(t, rec, http.StatusOK)
		if got := decodeObject(t, rec.Body.String())["properties"]; !reflect.DeepEqual(got, map[string]any{"release": []any{"1.0"}}) {
			t.Errorf("properties %v", got)
		}
		for p, want := range map[string][]any{
			storage + "/.evidence/aa": {map[string]any{"uri": "/doc.json", "folder": false}},
			storage + "/.evidence":    {map[string]any{"uri": "/aa", "folder": true}},
			storage:                   {map[string]any{"uri": "/.evidence", "folder": true}},
		} {
			rec = w.send(http.MethodGet, p, "")
			wantStatus(t, rec, http.StatusOK)
			if got := decodeObject(t, rec.Body.String())["children"]; !reflect.DeepEqual(got, want) {
				t.Errorf("%s lists %v, want %v", p, got, want)
			}
		}

		// The folder is no source of a copy: evidence goes where the file
		// it is about goes, and a copy of its own would be a document with
		// a verdict at a path that has no subject (LIFE-01, #2780).
		for _, from := range []string{".evidence/aa/doc.json", ".evidence/aa", ".evidence"} {
			wantEvidenceRefused(t, w.send(http.MethodPost,
				"/artifactory/api/copy/libs-local/"+from+"?to=/other-local/copied", ""), "libs-local")
		}
		if got := w.tree("other-local"); len(got) != 0 {
			t.Errorf("a refused copy wrote %q", got)
		}
		if got := w.tree("libs-local"); !slices.Equal(got, evidenceTree(content)) {
			t.Errorf("libs-local after the reads %q", got)
		}

		// mvn-local handles no snapshots, so its resolver refuses the
		// snapshot a client stored. The same name in the evidence folder
		// is no Maven file, and is served as it is.
		const snapshot = "org/app/1.0-SNAPSHOT/app-1.0-SNAPSHOT.jar"
		w.evidence("mvn-local", ".evidence/"+snapshot, "named", nil)
		rec = w.send(http.MethodGet, "/artifactory/mvn-local/.evidence/"+snapshot, "")
		wantStatus(t, rec, http.StatusOK)
		if rec.Body.String() != "named" {
			t.Errorf("mvn-local download %q", rec.Body)
		}
		rec = w.send(http.MethodGet, "/artifactory/api/storage/mvn-local/.evidence/"+snapshot, "")
		wantStatus(t, rec, http.StatusOK)
		if got := decodeObject(t, rec.Body.String()); got["size"] != "5" {
			t.Errorf("mvn-local file info %v", got)
		}
	})
}

// TestAccEvidenceFolderRefusesWrites: every client write that would put,
// change, move or remove something in a repository's evidence folder is
// refused with 7.x's 403 and changes no repository, whichever path the
// request named: the one it sent, an archive's entry, a folder's name, a
// worker's or a restore's destination. The same name one folder down, or
// in another case, is an ordinary path.
func TestAccEvidenceFolderRefusesWrites(t *testing.T) {
	overEvidenceStores(t, func(t *testing.T, w *evidenceFolderWorld) {
		const content = "evidence"
		w.evidence("libs-local", ".evidence/aa/doc.json", content, map[string][]string{"release": {"1.0"}})
		w.put("other-local/a.txt", "a")
		w.put("other-local/libs/.evidence/inner.txt", "inner")
		w.put("other-local/old.txt", "old")
		wantStatus(t, w.send(http.MethodDelete, "/artifactory/other-local/old.txt", ""), http.StatusNoContent)

		const (
			folder  = "/artifactory/libs-local/.evidence"
			doc     = folder + "/aa/doc.json"
			storage = "/artifactory/api/storage/libs-local/.evidence"
			meta    = "/artifactory/api/metadata/libs-local/.evidence/aa/doc.json"
		)
		planted := string(zipBytes(t, map[string]string{"ok.txt": "ok", ".evidence/planted.txt": "planted"}))
		plain := string(zipBytes(t, map[string]string{"ok.txt": "ok"}))
		for _, tc := range []struct {
			name, method, path, body string
			headers                  []string
		}{
			{name: "upload", method: http.MethodPut, path: folder + "/aa/new.json", body: "new"},
			{name: "upload over a file", method: http.MethodPut, path: doc, body: "changed"},
			{name: "upload to the folder's name", method: http.MethodPut, path: folder, body: "file"},
			{
				name: "checksum deploy", method: http.MethodPut, path: folder + "/aa/reused.json",
				headers: []string{"X-Checksum-Deploy", "true", "X-Checksum-Sha256", sha256Hex(content)},
			},
			{name: "folder", method: http.MethodPut, path: folder + "/bb/"},
			{name: "the folder itself", method: http.MethodPut, path: folder + "/"},
			{name: "checksum sidecar", method: http.MethodPut, path: doc + ".sha1", body: sha1Hex(content)},
			{name: "property set", method: http.MethodPut, path: storage + "/aa/doc.json?properties=stage=qa"},
			{name: "property set on a folder", method: http.MethodPut, path: storage + "/aa?properties=stage=qa&recursive=1"},
			{name: "property delete", method: http.MethodDelete, path: storage + "/aa/doc.json?properties=release"},
			{
				name: "metadata properties", method: http.MethodPatch, path: meta, body: `{"props":{"stage":"qa"}}`,
				headers: []string{"Content-Type", "application/json"},
			},
			{
				name: "metadata statistics", method: http.MethodPatch, path: meta, body: `{"stats":{"downloadCount":7}}`,
				headers: []string{"Content-Type", "application/json"},
			},
			{
				name: "archive exploded into the folder", method: http.MethodPut, path: folder + "/aa/bundle.zip", body: plain,
				headers: []string{"X-Explode-Archive", "true"},
			},
			{
				name: "archive entry", method: http.MethodPut, path: "/artifactory/libs-local/bundle.zip", body: planted,
				headers: []string{"X-Explode-Archive", "true"},
			},
			{
				name: "atomic archive entry", method: http.MethodPut, path: "/artifactory/libs-local/bundle.zip", body: planted,
				headers: []string{"X-Explode-Archive-Atomic", "true"},
			},
			{name: "delete of a file", method: http.MethodDelete, path: doc},
			{name: "delete of a folder below", method: http.MethodDelete, path: folder + "/aa"},
			{name: "delete of the folder", method: http.MethodDelete, path: folder},
			{
				name: "trash restore", method: http.MethodPost,
				path: "/artifactory/api/trash/restore/other-local/old.txt?to=libs-local/.evidence/old.txt",
			},
			{
				name: "copy into the folder", method: http.MethodPost,
				path: "/artifactory/api/copy/other-local/a.txt?to=/libs-local/.evidence/a.txt",
			},
			{
				name: "move into the folder", method: http.MethodPost,
				path: "/artifactory/api/move/other-local/a.txt?to=/libs-local/.evidence/aa/a.txt",
			},
			{
				name: "move out of the folder", method: http.MethodPost,
				path: "/artifactory/api/move/libs-local/.evidence/aa/doc.json?to=/other-local/doc.json",
			},
			{
				name: "move of the folder", method: http.MethodPost,
				path: "/artifactory/api/move/libs-local/.evidence?to=/other-local/taken",
			},
			{
				// The request names the root; the folder's own name puts
				// it at .evidence.
				name: "copy of a folder named .evidence to the root", method: http.MethodPost,
				path: "/artifactory/api/copy/other-local/libs/.evidence?to=/libs-local/",
			},
			{
				name: "worker's modifiedRepoPath", method: http.MethodPut, path: "/artifactory/other-local/retarget.bin",
				body: "retargeted",
			},
			{
				// The file's own repository is gone, so the restore turns to
				// the fallback, the one destination that may name a folder.
				name: "archive restore", method: http.MethodPost, path: "/artifactory/api/retention/restore",
				body: `{"restoreType":"ARTIFACT_RESTORE","restoreToOriginal":true,"fallbackDestinationPath":"libs-local/.evidence",` +
					`"itemsToRestore":["origin/aa/old.txt"]}`,
				headers: []string{"Content-Type", "application/json"},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				before := w.trees()
				wantEvidenceRefused(t, w.send(tc.method, tc.path, tc.body, tc.headers...), "libs-local")
				if after := w.trees(); !reflect.DeepEqual(after, before) {
					t.Errorf("the refused write changed a repository:\n got %q\nwant %q", after, before)
				}
			})
		}
		// An archived evidence file is named by no restore: it returns with
		// its subject only, so asked for by path it is as absent as a path
		// nothing was archived at.
		t.Run("archive restore of an evidence file", func(t *testing.T) {
			before := w.trees()
			r := w.send(http.MethodPost, "/artifactory/api/retention/restore", `{"restoreType":"ARTIFACT_RESTORE",`+
				`"centralDestinationPath":"libs-local","itemsToRestore":["origin/.evidence/aa/old.json"]}`, "Content-Type", "application/json")
			if r.Code != http.StatusBadRequest || !strings.Contains(r.Body.String(), "not found") {
				t.Errorf("answer %d %s, want 400 and not found", r.Code, r.Body)
			}
			if after := w.trees(); !reflect.DeepEqual(after, before) {
				t.Errorf("the refused restore changed a repository:\n got %q\nwant %q", after, before)
			}
		})
		if got := w.properties("libs-local", ".evidence/aa/doc.json"); !reflect.DeepEqual(got, artmodel.Properties{"release": {"1.0"}}) {
			t.Errorf("the evidence file's properties are now %v", got)
		}

		// Only the folder at the root, spelled exactly, is the server's.
		for _, p := range []string{"libs-local/libs/.evidence/x", "libs-local/.Evidence/x", "libs-local/.evidence.txt"} {
			w.put(p, "ordinary")
		}
		wantStatus(t, w.send(http.MethodDelete, "/artifactory/libs-local/libs/.evidence/x", ""), http.StatusNoContent)
	})
}

// TestAccEvidenceFolderSurvivesRootOperations: a client's operation on a
// whole repository passes its evidence folder over, and takes the
// evidence of each file it touches along (LIFE-01, #2780). A recursive
// property change leaves every evidence file as it was. A copy, a move and
// a delete of the root do their work on everything else: the evidence of
// a copied file is copied beside the copy, that of a moved file moves, and
// that of a deleted file goes to the trash can with it. Evidence about no
// file the operation touched stays, with its properties, and none of it
// reaches the destination or the trash can.
func TestAccEvidenceFolderSurvivesRootOperations(t *testing.T) {
	overEvidenceStores(t, func(t *testing.T, w *evidenceFolderWorld) {
		const content = "evidence"
		release := artmodel.Properties{"release": {"1.0"}}
		w.evidence("libs-local", ".evidence/aa/doc.json", content, release)
		w.put("libs-local/a.txt;release=1.0", "a")
		w.put("libs-local/dir/b.txt", "b")
		// The evidence of a.txt, where the evidence module stores it: below
		// the hash of the file's path and the digest of its content.
		const about = "about a.txt"
		companion := func(subject string) string {
			return artifactsapi.EvidenceSubjectFolder(subject) + "/" + sha256Hex("a") + "/doc.json"
		}
		attach := func() {
			t.Helper()
			w.evidence("libs-local", companion("a.txt"), about, map[string][]string{artifactsapi.EvidenceSubjectProperty: {"a.txt"}})
		}
		attach()
		// evidenceOf is what repoKey's evidence folder holds for the file
		// at subject: the folders and the document, or nothing.
		evidenceOf := func(repoKey, subject string) []string {
			t.Helper()
			var got []string
			for _, line := range w.tree(repoKey) {
				if strings.HasPrefix(line, artifactsapi.EvidenceSubjectFolder(subject)+"/") {
					got = append(got, line)
				}
			}
			return got
		}
		carried := func(step, repoKey, subject string) {
			t.Helper()
			folder := artifactsapi.EvidenceSubjectFolder(subject)
			want := []string{folder + "/", folder + "/" + sha256Hex("a") + "/", companion(subject) + " " + sha256Hex(about)}
			if got := evidenceOf(repoKey, subject); !slices.Equal(got, want) {
				t.Fatalf("%s: the evidence of %s:%s is %q, want %q", step, repoKey, subject, got, want)
			}
			want2 := artmodel.Properties{artifactsapi.EvidenceSubjectProperty: {subject}}
			if props := w.properties(repoKey, companion(subject)); !reflect.DeepEqual(props, want2) {
				t.Fatalf("%s: the evidence of %s:%s has the properties %v, want %v", step, repoKey, subject, props, want2)
			}
		}
		// kept: the evidence about no file of the repository is as it was.
		kept := func(step string) {
			t.Helper()
			var got []string
			for _, line := range w.tree("libs-local") {
				if line == ".evidence/" || strings.HasPrefix(line, ".evidence/aa/") {
					got = append(got, line)
				}
			}
			if !slices.Equal(got, evidenceTree(content)) {
				t.Fatalf("%s: the evidence folder is now %q", step, got)
			}
			if props := w.properties("libs-local", ".evidence/aa/doc.json"); !reflect.DeepEqual(props, release) {
				t.Fatalf("%s: the evidence file's properties are now %v", step, props)
			}
			rec := w.send(http.MethodGet, "/artifactory/libs-local/.evidence/aa/doc.json", "")
			if rec.Code != http.StatusOK || rec.Body.String() != content {
				t.Fatalf("%s: the evidence file answers %d %q", step, rec.Code, rec.Body)
			}
		}
		// without: the evidence about no file did not travel.
		without := func(step, repoKey string) {
			t.Helper()
			for _, line := range w.tree(repoKey) {
				if strings.Contains(line, ".evidence/aa") {
					t.Errorf("%s: %s holds %q", step, repoKey, line)
				}
			}
		}

		const storage = "/artifactory/api/storage/libs-local"
		wantStatus(t, w.send(http.MethodPut, storage+"?properties=stage=qa&recursive=1", ""), http.StatusNoContent)
		if got := w.properties("libs-local", "dir/b.txt"); !got.Has("stage", "qa") {
			t.Errorf("the recursive set missed dir/b.txt: %v", got)
		}
		kept("recursive property set")
		carried("recursive property set", "libs-local", "a.txt")
		wantStatus(t, w.send(http.MethodDelete, storage+"?properties=release", ""), http.StatusNoContent)
		if got := w.properties("libs-local", "a.txt"); got.Has("release", "1.0") {
			t.Errorf("the recursive delete missed a.txt: %v", got)
		}
		kept("recursive property delete")
		carried("recursive property delete", "libs-local", "a.txt")

		wantStatus(t, w.send(http.MethodPost, "/artifactory/api/copy/libs-local/?to=/other-local/copied/&suppressLayouts=1", ""), http.StatusOK)
		var copied []string
		for _, line := range w.tree("other-local") {
			if !strings.HasPrefix(line, ".evidence") {
				copied = append(copied, line)
			}
		}
		if !slices.Equal(copied, []string{
			"copied/", "copied/a.txt " + sha256Hex("a"), "copied/dir/", "copied/dir/b.txt " + sha256Hex("b"),
		}) {
			t.Errorf("the copy made %q", copied)
		}
		carried("copy", "other-local", "copied/a.txt")
		carried("copy", "libs-local", "a.txt")
		without("copy", "other-local")
		kept("copy")

		wantStatus(t, w.send(http.MethodPost, "/artifactory/api/move/libs-local/?to=/other-local/moved/&suppressLayouts=1", ""), http.StatusOK)
		without("move", "other-local")
		if got := w.tree("other-local"); !slices.Contains(got, "moved/dir/b.txt "+sha256Hex("b")) {
			t.Errorf("the move made %q", got)
		}
		carried("move", "other-local", "moved/a.txt")
		// The moved file's evidence left with it, and its folders too.
		if got := w.tree("libs-local"); !slices.Equal(got, evidenceTree(content)) {
			t.Errorf("the move left %q", got)
		}
		kept("move")

		w.put("libs-local/a.txt", "a")
		w.put("libs-local/dir/b.txt", "b")
		attach()
		wantStatus(t, w.send(http.MethodDelete, "/artifactory/libs-local/", ""), http.StatusNoContent)
		if got := w.tree("libs-local"); !slices.Equal(got, evidenceTree(content)) {
			t.Errorf("the delete left %q", got)
		}
		kept("delete")
		// What the delete removed is in the trash can, the evidence of
		// a.txt with it; the evidence about no file is not.
		const trash = "/artifactory/api/storage/auto-trashcan/libs-local"
		wantStatus(t, w.send(http.MethodGet, trash+"/dir/b.txt", ""), http.StatusOK)
		wantStatus(t, w.send(http.MethodGet, trash+"/"+companion("a.txt"), ""), http.StatusOK)
		wantStatus(t, w.send(http.MethodGet, trash+"/.evidence/aa", ""), http.StatusNotFound)
		wantStatus(t, w.send(http.MethodGet, trash+"/.evidence/aa/doc.json", ""), http.StatusNotFound)

		// With nothing else left, a delete of the root still removes
		// nothing of the folder.
		wantStatus(t, w.send(http.MethodDelete, "/artifactory/libs-local/", ""), http.StatusNoContent)
		kept("delete of a repository holding evidence alone")
	})
}

// TestAccEvidenceFolderHiddenFromSearch: no search returns an evidence
// file or folder, an administrator's that names the path included, while
// the file beside it with the same content and properties is found. A
// build whose artifact has a copy in the folder promotes and deletes the
// artifact alone.
func TestAccEvidenceFolderHiddenFromSearch(t *testing.T) {
	overEvidenceStores(t, func(t *testing.T, w *evidenceFolderWorld) {
		const artifact = "artifact"
		build := map[string][]string{"build.name": {"app"}, "build.number": {"1"}, "team": {"core"}}
		w.put("libs-local/app/a.bin;build.name=app;build.number=1;team=core", artifact)
		w.evidence("libs-local", ".evidence/aa/a.bin", artifact, build)
		w.evidence("libs-local", ".evidence/aa/promotion-1.json", `{"promotion":1}`, map[string][]string{"team": {"core"}})
		evidence := []string{
			".evidence/", ".evidence/aa/", ".evidence/aa/a.bin " + sha256Hex(artifact),
			".evidence/aa/promotion-1.json " + sha256Hex(`{"promotion":1}`),
		}

		for query, want := range map[string][]string{
			`items.find({"repo":"libs-local","type":"any"})`:                                                 {".", "app", "app/a.bin"},
			`items.find({"repo":"libs-local"})`:                                                              {"app/a.bin"},
			`items.find({"name":"a.bin"})`:                                                                   {"app/a.bin"},
			`items.find({"@team":"core"})`:                                                                   {"app/a.bin"},
			`items.find({"@build.name":"app","@build.number":"1"})`:                                          {"app/a.bin"},
			`items.find({"actual_sha1":"` + sha1Hex(artifact) + `"})`:                                        {"app/a.bin"},
			`items.find({"name":"promotion-1.json"})`:                                                        {},
			`items.find({"repo":"libs-local","path":".evidence/aa"})`:                                        {},
			`items.find({"repo":"libs-local","path":{"$match":".evidence*"},"type":"any"})`:                  {},
			`items.find({"repo":"libs-local","type":"folder","name":".evidence"})`:                           {},
			`items.find({"repo":"libs-local","path":".evidence/aa","name":"a.bin"}).sort({"$asc":["name"]})`: {},
			`items.find({"$or":[{"path":".evidence/aa"},{"name":{"$match":"promotion*"}}]}).limit(5)`:        {},
		} {
			rec := w.send(http.MethodPost, "/artifactory/api/search/aql", query, "Content-Type", "text/plain")
			got := []string{}
			for _, hit := range hitsOf(t, rec) {
				p, _ := hit["path"].(string)
				name, _ := hit["name"].(string)
				got = append(got, strings.TrimPrefix(p+"/"+name, "./"))
			}
			slices.Sort(got)
			if !slices.Equal(got, want) {
				t.Errorf("%s found %q, want %q", query, got, want)
			}
		}

		found := func(search string, want ...string) {
			t.Helper()
			got := []string{}
			for _, hit := range hitsOf(t, w.send(http.MethodGet, "/artifactory/api/search/"+search, "")) {
				uri, _ := hit["uri"].(string)
				_, p, _ := strings.Cut(uri, "/api/storage/")
				got = append(got, p)
			}
			if !slices.Equal(got, want) {
				t.Errorf("%s found %q, want %q", search, got, want)
			}
		}
		found("prop?team=core", "libs-local/app/a.bin")
		found("prop?build.name=app&repos=libs-local", "libs-local/app/a.bin")
		found("artifact?name=a.bin", "libs-local/app/a.bin")
		found("artifact?name=promotion-1.json")
		found("artifact?name=promotion*&repos=libs-local")
		found("checksum?sha1="+sha1Hex(artifact), "libs-local/app/a.bin")
		found("checksum?sha256=" + sha256Hex(`{"promotion":1}`))
		rec := w.send(http.MethodGet, "/artifactory/api/search/pattern?pattern=libs-local:.evidence/*/*", "")
		wantStatus(t, rec, http.StatusOK)
		if files := decodeObject(t, rec.Body.String())["files"]; fmt.Sprint(files) != "[]" {
			t.Errorf("the pattern search found %v", files)
		}

		// The run's artifact has the checksum and the build properties of
		// the copy in the folder. Promotion copies the artifact, and the
		// delete of the run's artifacts removes it; neither touches the
		// folder.
		wantStatus(t, w.send(http.MethodPut, buildsPath, artifactDoc("app", "1", testStarted, artifact),
			"Content-Type", vendorJSON), http.StatusNoContent)
		rec = w.send(http.MethodPost, buildsPath+"/promote/app/1",
			`{"targetRepo":"other-local","copy":true,"dependencies":false}`, "Content-Type", "application/json")
		wantStatus(t, rec, http.StatusOK)
		if got := w.tree("other-local"); !slices.Equal(got, []string{"app/", "app/a.bin " + sha256Hex(artifact)}) {
			t.Errorf("the promotion made %q: %s", got, rec.Body)
		}
		if strings.Contains(rec.Body.String(), ".evidence") {
			t.Errorf("the promotion's report names the folder: %s", rec.Body)
		}
		wantStatus(t, w.send(http.MethodDelete, buildsPath+"/app?buildNumbers=1&artifacts=1", ""), http.StatusOK)
		got := w.tree("libs-local")
		if slices.Contains(got, "app/a.bin "+sha256Hex(artifact)) {
			t.Errorf("the delete of the run's artifacts left the artifact: %q", got)
		}
		got = slices.DeleteFunc(got, func(line string) bool { return !strings.HasPrefix(line, ".evidence") })
		if !slices.Equal(got, evidence) {
			t.Errorf("the delete of the run's artifacts left %q of the folder, want %q", got, evidence)
		}
	})
}
