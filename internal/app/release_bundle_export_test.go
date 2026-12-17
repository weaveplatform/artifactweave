package app

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/app/config"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
	"github.com/weaveplatform/artifactweave/internal/releases/core/bundlev1"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
)

const (
	exportRoute     = "/distribution/api/v1/export/release_bundle"
	exportStart     = "POST " + exportRoute + "/{release_bundle_name}/{release_bundle_version}"
	exportStatus    = "GET " + exportRoute + "/{release_bundle_name}/{release_bundle_version}/status"
	exportDelete    = "DELETE " + exportRoute + "/{release_bundle_name}/{release_bundle_version}"
	distImportRoute = "/distribution/api/release/import"
	distImport      = "POST " + distImportRoute
	artImportRoute  = "/artifactory/api/release/import"
	artImport       = "POST " + artImportRoute
	artImportStatus = "GET " + artImportRoute + "/{name}/{version}/status"
)

// releaseBundleExportStatusRows: export and import are an administrator's
// on both services. An unknown version's export is 404 and an OPEN one's
// 400; a status read without a record is NOT_EXPORTED, a delete without
// an archive 200; an import of a file the import directory does not hold,
// or of a path leaving it, is 400, and so is an Artifactory import naming
// no archive or asking for another format.
func releaseBundleExportStatusRows() []statusCase {
	return []statusCase{
		{bundleCreate, bundlesRoute, "admin", bundleBody("sx", "1", "get.txt", ""), 201},
		{exportStart, exportRoute + "/sx/9", "admin", "", 404},
		{exportStart, exportRoute + "/sx/1", "admin", "", 400},
		{exportStart, exportRoute + "/sx/1", "user", "", 403},
		{exportStart, exportRoute + "/sx/1", "", "", 401},
		{exportStart, exportRoute + "/sx/1", "anonymous", "", 401},
		{exportStatus, exportRoute + "/sx/1/status", "admin", "", 200},
		{exportStatus, exportRoute + "/sx/1/status", "user", "", 403},
		{exportStatus, exportRoute + "/sx/1/status", "", "", 401},
		{exportStatus, exportRoute + "/sx/1/status", "anonymous", "", 401},
		{exportDelete, exportRoute + "/sx/1", "admin", "", 200},
		{exportDelete, exportRoute + "/sx/1", "user", "", 403},
		{exportDelete, exportRoute + "/sx/1", "", "", 401},
		{exportDelete, exportRoute + "/sx/1", "anonymous", "", 401},
		{bundleDel, bundlesRoute + "/sx/1", "admin", "", 204},
		{distImport, distImportRoute + "?file_name=missing.zip", "admin", "", 400},
		{distImport, distImportRoute + "?file_name=..%2Fx.zip", "admin", "", 400},
		{distImport, distImportRoute + "?file_name=missing.zip", "user", "", 403},
		{distImport, distImportRoute + "?file_name=missing.zip", "", "", 401},
		{distImport, distImportRoute + "?file_name=missing.zip", "anonymous", "", 401},
		{artImport, artImportRoute, "admin", "", 400},
		{artImport, artImportRoute + "?file_name=missing.zip", "admin", "{}", 400},
		{artImport, artImportRoute + "?file_name=missing.zip", "user", "{}", 403},
		{artImport, artImportRoute + "?file_name=missing.zip", "", "{}", 401},
		{artImport, artImportRoute + "?file_name=missing.zip", "anonymous", "{}", 401},
		{artImportStatus, artImportRoute + "/sx/1/status", "admin", "", 200},
		{artImportStatus, artImportRoute + "/sx/1/status?format=xml", "admin", "", 400},
		{artImportStatus, artImportRoute + "/sx/1/status", "user", "", 403},
		{artImportStatus, artImportRoute + "/sx/1/status", "", "", 401},
		{artImportStatus, artImportRoute + "/sx/1/status", "anonymous", "", 401},
	}
}

// releaseBundleExportMatrixRows: every export and import operation is an
// administrator's. A seeded signed version's export is accepted; the
// imports name a file the import directory does not hold.
func releaseBundleExportMatrixRows() []matrixRow {
	return []matrixRow{
		row(exportStart, exportRoute+"/v-{p}/1", "", administrators, http.StatusAccepted).seeding(seededSigned),
		row(exportStatus, exportRoute+"/v-{p}/1/status", "", administrators, http.StatusOK),
		row(exportDelete, exportRoute+"/v-{p}/1", "", administrators, http.StatusOK),
		row(distImport, distImportRoute+"?file_name=m-{p}.zip", "", administrators, http.StatusBadRequest),
		row(artImport, artImportRoute+"?file_name=m-{p}.zip", "{}", administrators, http.StatusBadRequest),
		row(artImportStatus, artImportRoute+"/m-{p}/1/status", "", administrators, http.StatusOK),
	}
}

// bundleInstance is a runtime on backend behind its router, with the admin
// password password.
type bundleInstance struct {
	cfg config.Config
	rt  *Runtime
	h   http.Handler
}

func openBundleInstance(t *testing.T, backend, password string) bundleInstance {
	t.Helper()
	cfg := testConfig(t)
	cfg.Bootstrap.AdminPassword = password
	if backend == "postgres" {
		cfg.Database.Driver = "postgres"
		cfg.Database.DSN = sqltest.ScratchDSN(t, sqltest.PostgresDSN(t))
	}
	log := slog.New(slog.DiscardHandler)
	rt, err := OpenRuntime(t.Context(), cfg, log, RuntimeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := rt.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	h := NewRouter(RouterConfig{
		Store: rt.Store, Blobs: rt.Blobs, Auth: rt.Auth, Tokens: rt.Tokens, Logger: log,
		Access: rt.modules.access.API(), Releases: rt.modules.releases, OnClose: t.Cleanup,
	})
	return bundleInstance{cfg: cfg, rt: rt, h: h}
}

// TestAccReleaseBundleExportImportOverStores exports signed versions on one
// runtime and imports them on another with no network path between them,
// on SQLite and on PostgreSQL (RB-07).
func TestAccReleaseBundleExportImportOverStores(t *testing.T) {
	for _, backend := range []string{"sqlite", "postgres"} {
		t.Run(backend, func(t *testing.T) { testReleaseBundleExportImport(t, backend) })
	}
}

// archiveEntries are an archive's entries by name.
func archiveEntries(t *testing.T, raw []byte) map[string][]byte {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string][]byte{}
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(rc)
		_ = rc.Close()
		if err != nil {
			t.Fatal(err)
		}
		out[f.Name] = b
	}
	return out
}

// rewritten is raw's archive with edit applied to each entry's content.
func rewritten(t *testing.T, raw []byte, edit func(name string, b []byte) []byte) []byte {
	t.Helper()
	entries := archiveEntries(t, raw)
	names := make([]string, 0, len(entries))
	for n := range entries {
		names = append(names, n)
	}
	slices.Sort(names)
	var out bytes.Buffer
	zw := zip.NewWriter(&out)
	for _, n := range names {
		w, err := zw.Create(n)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(edit(n, entries[n])); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

// testReleaseBundleExportImport: an OPEN version's export is 400; a signed
// one's is 202, and once its work item ran its status is COMPLETED and the
// archive holds the manifest, signature, JWS, bundle.json and each distinct
// content once. Deleting it answers 200 with or without the archive. On
// the other runtime, an import whose signature this instance does not
// trust, whose manifest or content was altered, which holds a v2 bundle or
// whose target repository is missing answers 400 and writes nothing, as a
// dry run does; file names leaving the import directory are refused
// without the file outside being read. The import then answers 200, the
// artifacts read at their target paths and the version is listed as a
// target COMPLETE. The Artifactory import takes a file name and an
// octet-stream body, answers 202, reads COMPLETED once its work item ran
// and leaves nothing in the import directory.
func testReleaseBundleExportImport(t *testing.T, backend string) {
	const password = "rb-export-password"
	ctx := t.Context()
	src, dst := openBundleInstance(t, backend, password), openBundleInstance(t, backend, password)
	admin := map[string]string{"Authorization": basic("admin", password)["Authorization"], "Content-Type": "application/json"}
	call := func(in bundleInstance, method, path, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		rec := do(t, in.h, method, path, admin, body)
		wantStatus(t, rec, want)
		return rec
	}

	call(src, http.MethodPut, "/artifactory/api/repositories/libs-local", `{"rclass":"local","packageType":"generic"}`, http.StatusOK)
	// c.jar holds a.jar's bytes: the archive carries that content once.
	for p, content := range map[string]string{"app/a.jar": "content A", "app/b.jar": "content B", "app/c.jar": "content A"} {
		call(src, http.MethodPut, "/artifactory/libs-local/"+p, content, http.StatusCreated)
	}
	const passphrase = "rb-export-passphrase"
	public, private := lockedPGPKey(t, passphrase)
	upload, _ := json.Marshal(map[string]string{"alias": "release", "public_key": public, "private_key": private, "passphrase": passphrase})
	call(src, http.MethodPost, pgpKeysRoute, string(upload), http.StatusOK)
	create := func(version string, sign bool) {
		t.Helper()
		body := `{"name":"app","version":"` + version + `","description":"exported",` +
			`"release_notes":{"syntax":"markdown","content":"notes"},` +
			`"spec":{"queries":[{"aql":"items.find({\"repo\":\"libs-local\",\"name\":{\"$match\":\"*.jar\"}})",` +
			`"mappings":[{"input":"libs-local/app/(.*)","output":"prod/v` + version + `/$1"}]}]}}`
		call(src, http.MethodPost, bundlesRoute, body, http.StatusCreated)
		if sign {
			call(src, http.MethodPost, bundlesRoute+"/app/"+version+"/sign", "", http.StatusOK)
		}
	}
	export := func(version string) []byte {
		t.Helper()
		call(src, http.MethodPost, exportRoute+"/app/"+version, "", http.StatusAccepted)
		if err := src.rt.Work.EnsureFresh(ctx, bundlev1.ExportKind, bundlev1.StoreKey("app", version)); err != nil {
			t.Fatalf("export app/%s: %v", version, err)
		}
		if got := jsonField(t, call(src, http.MethodGet, exportRoute+"/app/"+version+"/status", "", http.StatusOK).Body.String(), "status"); got != "COMPLETED" {
			t.Fatalf("export status of app/%s = %s", version, got)
		}
		raw, err := os.ReadFile(filepath.Join(src.cfg.DistributionExportDir(), bundlev1.ExportFile("app", version)))
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}

	// An OPEN version has nothing to export; an unknown one is not found.
	create("0", false)
	call(src, http.MethodPost, exportRoute+"/app/0", "", http.StatusBadRequest)
	call(src, http.MethodPost, exportRoute+"/app/9", "", http.StatusNotFound)
	if got := jsonField(t, call(src, http.MethodGet, exportRoute+"/app/1/status", "", http.StatusOK).Body.String(), "status"); got != "NOT_EXPORTED" {
		t.Fatalf("status without an export = %s", got)
	}

	create("1", true)
	raw := export("1")
	entries := archiveEntries(t, raw)
	sumA := sha256.Sum256([]byte("content A"))
	var blobs []string
	for name := range entries {
		if sha, ok := strings.CutPrefix(name, bundlev1.ArchiveBlobs); ok {
			blobs = append(blobs, sha)
		}
	}
	if len(entries) != 6 || len(blobs) != 2 || string(entries[bundlev1.ArchiveBlobs+hex.EncodeToString(sumA[:])]) != "content A" ||
		entries[bundlev1.ArchiveManifest] == nil || entries[bundlev1.ArchiveSignature] == nil ||
		entries[bundlev1.ArchiveJWS] == nil || entries[bundlev1.ArchiveBundle] == nil {
		t.Fatalf("archive entries %v", slices.Sorted(func(yield func(string) bool) {
			for n := range entries {
				if !yield(n) {
					return
				}
			}
		}))
	}
	b, err := src.rt.Store.Bundles().Get(ctx, "app", "1")
	if err != nil || hex.EncodeToString(func() []byte { s := sha256.Sum256(entries[bundlev1.ArchiveManifest]); return s[:] }()) != b.ManifestSHA256 {
		t.Fatalf("the archive's manifest is not the signed one: %v", err)
	}

	// Deleting the export removes the archive and the record, and answers
	// 200 again without them.
	call(src, http.MethodDelete, exportRoute+"/app/1", "", http.StatusOK)
	if _, err := os.Stat(filepath.Join(src.cfg.DistributionExportDir(), bundlev1.ExportFile("app", "1"))); !os.IsNotExist(err) {
		t.Fatalf("the deleted export's archive: %v", err)
	}
	call(src, http.MethodDelete, exportRoute+"/app/1", "", http.StatusOK)
	if got := jsonField(t, call(src, http.MethodGet, exportRoute+"/app/1/status", "", http.StatusOK).Body.String(), "status"); got != "NOT_EXPORTED" {
		t.Fatalf("status after delete = %s", got)
	}
	raw = export("1")

	importDir := dst.cfg.DistributionImportDir()
	place := func(name string, b []byte) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(importDir, name), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	distImportOf := func(name string, query string, want int) string {
		t.Helper()
		return call(dst, http.MethodPost, distImportRoute+"?file_name="+name+query, "", want).Body.String()
	}
	nothingWritten := func(when string) {
		t.Helper()
		if _, err := dst.rt.Store.Bundles().Get(ctx, "app", "1"); err == nil {
			t.Fatalf("%s: the version was recorded", when)
		}
		if ok, err := dst.rt.Blobs.Exists(ctx, hex.EncodeToString(sumA[:])); err != nil || ok {
			t.Fatalf("%s: content was written: %v", when, err)
		}
	}
	place("app-1.zip", raw)

	// Not yet trusted: the signature does not verify.
	if body := distImportOf("app-1.zip", "", http.StatusBadRequest); !strings.Contains(body, "Signature verification failed") {
		t.Fatalf("untrusted import = %s", body)
	}
	nothingWritten("untrusted")
	call(dst, http.MethodPost, "/artifactory/api/security/keys/trusted", trustedKeyBody("source", "public_key", public), http.StatusCreated)

	// A missing target repository is never created by an import.
	if body := distImportOf("app-1.zip", "", http.StatusBadRequest); !strings.Contains(body, "Missing repository prod") {
		t.Fatalf("import without the target repository = %s", body)
	}
	nothingWritten("missing repository")
	call(dst, http.MethodPut, "/artifactory/api/repositories/prod", `{"rclass":"local","packageType":"generic"}`, http.StatusOK)

	for name, c := range map[string]struct {
		edit func(string, []byte) []byte
		want string
	}{
		"manifest.zip": {func(n string, b []byte) []byte {
			if n == bundlev1.ArchiveManifest {
				return append(b, ' ')
			}
			return b
		}, "Signature verification failed"},
		"blob.zip": {func(n string, b []byte) []byte {
			if n == bundlev1.ArchiveBlobs+hex.EncodeToString(sumA[:]) {
				return []byte("content X")
			}
			return b
		}, "checksum mismatch"},
		"v2.zip": {func(n string, b []byte) []byte {
			if n == bundlev1.ArchiveBundle {
				return bytes.Replace(b, []byte(bundlev1.ArchiveTypeV1), []byte(bundlev1.ArchiveTypeV2), 1)
			}
			return b
		}, "release bundle v2"},
	} {
		place(name, rewritten(t, raw, c.edit))
		if body := distImportOf(name, "", http.StatusBadRequest); !strings.Contains(body, c.want) {
			t.Fatalf("%s: %s", name, body)
		}
		nothingWritten(name)
	}
	if body := call(dst, http.MethodPost, artImportRoute+"?file_name=v2.zip", "{}", http.StatusBadRequest).Body.String(); !strings.Contains(body, "release bundle v2") {
		t.Fatalf("Artifactory import of a v2 archive = %s", body)
	}

	// Nothing outside the import directory is read: a valid archive there
	// is never imported through a traversal, an absolute path or a link.
	outside := t.TempDir()
	sentinel := filepath.Join(outside, "sentinel.zip")
	if err := os.WriteFile(sentinel, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(sentinel, filepath.Join(importDir, "link.zip")); err != nil {
		t.Fatal(err)
	}
	rel, err := filepath.Rel(importDir, sentinel)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{rel, sentinel, "link.zip", "app-1.zip%00x"} {
		if body := distImportOf(strings.ReplaceAll(name, "/", "%2F"), "", http.StatusBadRequest); !strings.Contains(body, "import directory") {
			t.Fatalf("file_name %q: %s", name, body)
		}
	}
	nothingWritten("outside the directory")

	// A dry run validates and writes nothing.
	if body := distImportOf("app-1.zip", "&dry_run=true", http.StatusOK); !strings.Contains(body, "validated") {
		t.Fatalf("dry run = %s", body)
	}
	nothingWritten("dry run")

	// The import places the artifacts and records the version received.
	if body := distImportOf("app-1.zip", "", http.StatusOK); !strings.Contains(body, "app/1 with 3 artifacts was imported") {
		t.Fatalf("import = %s", body)
	}
	for p, content := range map[string]string{"a.jar": "content A", "b.jar": "content B", "c.jar": "content A"} {
		if got := call(dst, http.MethodGet, "/artifactory/prod/v1/"+p, "", http.StatusOK).Body.String(); got != content {
			t.Fatalf("imported %s = %q", p, got)
		}
	}
	if body := call(
		dst,
		http.MethodGet,
		"/artifactory/api/release/bundles?type=target",
		"",
		http.StatusOK,
	).Body.String(); !strings.Contains(
		body,
		`"status":"COMPLETE","version":"1"`,
	) {
		t.Fatalf("target versions = %s", body)
	}
	got, err := dst.rt.Store.Bundles().Get(ctx, "app", "1")
	if err != nil || got.Origin != model.BundleReceived || got.ManifestSHA256 != b.ManifestSHA256 || got.Description != "exported" {
		t.Fatalf("the imported version = %+v, %v", got, err)
	}
	if _, err := os.Stat(filepath.Join(importDir, "app-1.zip")); err != nil {
		t.Fatalf("the Distribution import removed its file: %v", err)
	}
	// The same archive again changes nothing and still answers 200.
	distImportOf("app-1.zip", "", http.StatusOK)

	// The Artifactory import: by file name, then as the body.
	statusOf := func(version string) (string, string) {
		t.Helper()
		body := call(dst, http.MethodGet, artImportRoute+"/app/"+version+"/status", "", http.StatusOK).Body.String()
		var s struct{ Status, Message string }
		if err := json.Unmarshal([]byte(body), &s); err != nil {
			t.Fatal(err)
		}
		return s.Status, s.Message
	}
	if st, _ := statusOf("7"); st != "NOT_EXPORTED" {
		t.Fatalf("status of a version never imported = %s", st)
	}
	await := func(version string) {
		t.Helper()
		if err := dst.rt.Work.EnsureFresh(ctx, bundlev1.ImportKind, bundlev1.ImportStream("app", version)); err != nil {
			t.Fatalf("import app/%s: %v", version, err)
		}
		if st, msg := statusOf(version); st != "COMPLETED" {
			t.Fatalf("import status of app/%s = %s %s", version, st, msg)
		}
		if got := call(dst, http.MethodGet, "/artifactory/prod/v"+version+"/b.jar", "", http.StatusOK).Body.String(); got != "content B" {
			t.Fatalf("app/%s's b.jar = %q", version, got)
		}
	}
	create("2", true)
	place("app-2.zip", export("2"))
	call(dst, http.MethodPost, artImportRoute+"?file_name=app-2.zip", "{}", http.StatusAccepted)
	await("2")
	if _, err := os.Stat(filepath.Join(importDir, "app-2.zip")); !os.IsNotExist(err) {
		t.Fatalf("the imported file stayed: %v", err)
	}

	create("3", true)
	octet := map[string]string{"Authorization": admin["Authorization"], "Content-Type": "application/octet-stream"}
	wantStatus(t, do(t, dst.h, http.MethodPost, artImportRoute, octet, string(export("3"))), http.StatusAccepted)
	await("3")

	// Work replay (#2396): the queue delivers at least once, so the item
	// that placed app/2 and removed its file may run again before the
	// queue settles it. Replayed through the real queue, the item finds
	// no file, keeps COMPLETED and leaves the placed contents as they are;
	// a spooled upload's replay does the same.
	replay := func(version, payload string) {
		t.Helper()
		stream := bundlev1.ImportStream("app", version)
		if err := dst.rt.Work.EnqueueNow(ctx, bundlev1.ImportKind, stream, []byte(payload)); err != nil {
			t.Fatal(err)
		}
		if err := dst.rt.Work.EnsureFresh(ctx, bundlev1.ImportKind, stream); err != nil {
			t.Fatalf("replay app/%s: %v", version, err)
		}
	}
	replay("2", `{"file":"app-2.zip"}`)
	await("2")
	replay("3", `{"file":".upload-gone.zip","uploaded":true}`)
	await("3")
	// An import that never completed and whose file went before it ran
	// keeps its failure, and places nothing.
	create("4", true)
	place("app-4.zip", export("4"))
	call(dst, http.MethodPost, artImportRoute+"?file_name=app-4.zip", "{}", http.StatusAccepted)
	if err := os.Remove(filepath.Join(importDir, "app-4.zip")); err != nil {
		t.Fatal(err)
	}
	if err := dst.rt.Work.EnsureFresh(ctx, bundlev1.ImportKind, bundlev1.ImportStream("app", "4")); err != nil {
		t.Fatalf("import app/4: %v", err)
	}
	if st, msg := statusOf("4"); st != "FAILED" || msg != `file_name "app-4.zip" names no file in the import directory` {
		t.Fatalf("import status of app/4 without its file = %s %q", st, msg)
	}
	if _, err := dst.rt.Store.Bundles().Get(ctx, "app", "4"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("app/4 without its file was placed: %v", err)
	}
	call(dst, http.MethodGet, "/artifactory/prod/v4/b.jar", "", http.StatusNotFound)
	// A distinct request keeps its own checks: a file that is not there is
	// refused at once, and one that is runs and completes as before.
	call(dst, http.MethodPost, artImportRoute+"?file_name=app-2.zip", "{}", http.StatusBadRequest)
	place("app-4.zip", export("4"))
	call(dst, http.MethodPost, artImportRoute+"?file_name=app-4.zip", "{}", http.StatusAccepted)
	await("4")

	// A failed Artifactory import reads FAILED with its reason.
	place("blob-2.zip", rewritten(t, raw, func(n string, b []byte) []byte {
		if n == bundlev1.ArchiveBlobs+hex.EncodeToString(sumA[:]) {
			return []byte("content X")
		}
		return b
	}))
	call(dst, http.MethodPost, artImportRoute+"?file_name=blob-2.zip", "{}", http.StatusAccepted)
	_ = dst.rt.Work.EnsureFresh(ctx, bundlev1.ImportKind, bundlev1.ImportStream("app", "1"))
	if st, msg := statusOf("1"); st != "FAILED" || !strings.Contains(msg, "checksum mismatch") {
		t.Fatalf("a refused import's status = %s %q", st, msg)
	}

	left, err := os.ReadDir(importDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range left {
		if strings.HasPrefix(e.Name(), ".upload-") {
			t.Fatalf("a spooled archive stayed: %s", e.Name())
		}
	}

	// Deleting an exported version removes its export record and archive
	// with it; another version's archive stays.
	exported := func(version string) string {
		return filepath.Join(src.cfg.DistributionExportDir(), bundlev1.ExportFile("app", version))
	}
	call(src, http.MethodDelete, bundlesRoute+"/app/2", "", http.StatusNoContent)
	if _, err := os.Stat(exported("2")); !os.IsNotExist(err) {
		t.Fatalf("the deleted version's archive stayed: %v", err)
	}
	if _, err := src.rt.Store.Bundles().Export(ctx, "app", "2"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("the deleted version's export record: %v", err)
	}
	if _, err := os.Stat(exported("3")); err != nil {
		t.Fatalf("another version's archive went: %v", err)
	}
}
