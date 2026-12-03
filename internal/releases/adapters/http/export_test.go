package releaseshttp

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	blobfs "github.com/weaveplatform/artifactweave/internal/platform/blob/fs"
	artgen "github.com/weaveplatform/artifactweave/internal/platform/gen/artifactory"
	distributiongen "github.com/weaveplatform/artifactweave/internal/platform/gen/distribution"
	"github.com/weaveplatform/artifactweave/internal/platform/tx/memtx"
	relinmem "github.com/weaveplatform/artifactweave/internal/releases/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/releases/core/bundlev1"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/port"
)

// nopQueue accepts every work item and runs none.
type nopQueue struct{}

func (nopQueue) Enqueue(context.Context, string, string, []byte) error { return nil }

// refusingApplier refuses every import's check.
type refusingApplier struct{}

func (refusingApplier) CheckImport(context.Context, model.StagedBundle, []model.StagedArtifact) error {
	return &bundlev1Refusal{}
}

func (refusingApplier) PlaceImport(context.Context, model.StagedBundle, []model.StagedArtifact, func(context.Context) error) error {
	return nil
}

type bundlev1Refusal struct{}

func (*bundlev1Refusal) Error() string { return "Signature verification failed" }

func (*bundlev1Refusal) Unwrap() error { return kernel.ErrInvalid }

// exportAPIs are both partials over one store holding the OPEN app/1 and
// the SIGNED app/2, with an import directory holding a file that is not an
// archive.
func exportAPIs(t *testing.T) (DistributionAPI, ReleaseBundlesAPI, port.Store, string) {
	t.Helper()
	st := relinmem.New(memtx.New())
	for _, b := range []model.ReleaseBundle{
		{Name: "app", Version: "1", State: model.BundleOpen},
		{Name: "app", Version: "2", State: model.BundleSigned, Signature: []byte("sig")},
	} {
		if err := st.Bundles().Create(t.Context(), b, nil); err != nil {
			t.Fatal(err)
		}
	}
	blobs, err := blobfs.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "junk.zip"), []byte("junk"), 0o600); err != nil {
		t.Fatal(err)
	}
	im := &bundlev1.Importer{Store: st, Dir: dir, Blobs: blobs, Applier: refusingApplier{}, Work: nopQueue{}}
	ex := &bundlev1.Exporter{Store: st, Dir: t.TempDir(), Blobs: blobs, Work: nopQueue{}}
	return DistributionAPI{Exports: ex, Imports: im}, ReleaseBundlesAPI{Imports: im}, st, dir
}

func errorText(t *testing.T, err error) string {
	t.Helper()
	b, _ := json.Marshal(err)
	return err.Error() + string(b)
}

// TestUnitExportImportWithoutService: without the services every operation
// answers 501, as a router without the module does.
func TestUnitExportImportWithoutService(t *testing.T) {
	ctx := as(t.Context(), admin)
	var d DistributionAPI
	var v ReleaseBundlesAPI
	_, err := d.ExportReleaseBundleV1Version(ctx, distributiongen.ExportReleaseBundleV1VersionRequestObject{})
	wantStatus(t, err, http.StatusNotImplemented)
	_, err = d.GetExportedReleaseBundleV1Status(ctx, distributiongen.GetExportedReleaseBundleV1StatusRequestObject{})
	wantStatus(t, err, http.StatusNotImplemented)
	_, err = d.DeleteExportedReleaseBundleV1File(ctx, distributiongen.DeleteExportedReleaseBundleV1FileRequestObject{})
	wantStatus(t, err, http.StatusNotImplemented)
	_, err = d.ImportReleaseBundleV1Version(ctx, distributiongen.ImportReleaseBundleV1VersionRequestObject{})
	wantStatus(t, err, http.StatusNotImplemented)
	_, err = v.ImportReleaseBundleVersion(ctx, artgen.ImportReleaseBundleVersionRequestObject{})
	wantStatus(t, err, http.StatusNotImplemented)
	_, err = v.GetReleaseBundleVersionImportStatus(ctx, artgen.GetReleaseBundleVersionImportStatusRequestObject{})
	wantStatus(t, err, http.StatusNotImplemented)
}

// TestUnitExportImportAdminOnly: a non-administrator gets 403 and an
// anonymous caller 401 from every operation, before anything is read or
// started.
func TestUnitExportImportAdminOnly(t *testing.T) {
	d, v, st, _ := exportAPIs(t)
	name := "junk.zip"
	for _, c := range []struct {
		p    kernel.Principal
		want int
	}{{user, http.StatusForbidden}, {anonymous, http.StatusUnauthorized}} {
		ctx := as(t.Context(), c.p)
		_, err := d.ExportReleaseBundleV1Version(ctx, distributiongen.ExportReleaseBundleV1VersionRequestObject{
			ReleaseBundleName: "app", ReleaseBundleVersion: "2",
		})
		wantStatus(t, err, c.want)
		_, err = d.GetExportedReleaseBundleV1Status(ctx, distributiongen.GetExportedReleaseBundleV1StatusRequestObject{})
		wantStatus(t, err, c.want)
		_, err = d.DeleteExportedReleaseBundleV1File(ctx, distributiongen.DeleteExportedReleaseBundleV1FileRequestObject{})
		wantStatus(t, err, c.want)
		_, err = d.ImportReleaseBundleV1Version(ctx, distributiongen.ImportReleaseBundleV1VersionRequestObject{
			Params: distributiongen.ImportReleaseBundleV1VersionParams{FileName: name},
		})
		wantStatus(t, err, c.want)
		_, err = v.ImportReleaseBundleVersion(ctx, artgen.ImportReleaseBundleVersionRequestObject{
			Params: artgen.ImportReleaseBundleVersionParams{FileName: &name},
		})
		wantStatus(t, err, c.want)
		_, err = v.GetReleaseBundleVersionImportStatus(ctx, artgen.GetReleaseBundleVersionImportStatusRequestObject{})
		wantStatus(t, err, c.want)
	}
	if _, err := st.Bundles().Export(t.Context(), "app", "2"); err == nil {
		t.Fatal("a refused export started")
	}
}

// TestUnitExportOperations: a signed version's export answers 202 and its
// status IN_PROGRESS; an OPEN one's 400, an unknown one's 404; the status
// without a record is NOT_EXPORTED; a delete answers 200 either way.
func TestUnitExportOperations(t *testing.T) {
	d, _, _, _ := exportAPIs(t)
	ctx := as(t.Context(), admin)
	start := func(version string) error {
		_, err := d.ExportReleaseBundleV1Version(ctx, distributiongen.ExportReleaseBundleV1VersionRequestObject{
			ReleaseBundleName: "app", ReleaseBundleVersion: version,
		})
		return err
	}
	status := func(version string) string {
		t.Helper()
		resp, err := d.GetExportedReleaseBundleV1Status(ctx, distributiongen.GetExportedReleaseBundleV1StatusRequestObject{
			ReleaseBundleName: "app", ReleaseBundleVersion: version,
		})
		if err != nil {
			t.Fatal(err)
		}
		return string(*resp.(distributiongen.GetExportedReleaseBundleV1Status200JSONResponse).Status)
	}
	wantStatus(t, start("1"), http.StatusBadRequest)
	wantStatus(t, start("9"), http.StatusNotFound)
	if got := status("2"); got != "NOT_EXPORTED" {
		t.Fatalf("before = %s", got)
	}
	resp, err := d.ExportReleaseBundleV1Version(ctx, distributiongen.ExportReleaseBundleV1VersionRequestObject{
		ReleaseBundleName: "app", ReleaseBundleVersion: "2",
	})
	if err != nil {
		t.Fatal(err)
	}
	if rec := body(t, func(w http.ResponseWriter) error { return resp.VisitExportReleaseBundleV1VersionResponse(w) }); rec.Code != http.StatusAccepted {
		t.Fatalf("export = %d", rec.Code)
	}
	if got := status("2"); got != "IN_PROGRESS" {
		t.Fatalf("started = %s", got)
	}
	wantStatus(t, start("2"), http.StatusBadRequest)
	for range 2 {
		del, err := d.DeleteExportedReleaseBundleV1File(ctx, distributiongen.DeleteExportedReleaseBundleV1FileRequestObject{
			ReleaseBundleName: "app", ReleaseBundleVersion: "2",
		})
		if err != nil {
			t.Fatal(err)
		}
		if rec := body(t, func(w http.ResponseWriter) error { return del.VisitDeleteExportedReleaseBundleV1FileResponse(w) }); rec.Code != http.StatusOK {
			t.Fatalf("delete = %d", rec.Code)
		}
	}
}

// TestUnitImportOperations: an import of what is not an archive, of a name
// leaving the import directory, or refused by the checks answers 400 with
// the reason; the Artifactory import without a body or file_name is 400; a
// status read without an import is NOT_EXPORTED, a FAILED one carries its
// reason, and a format other than json is 400.
func TestUnitImportOperations(t *testing.T) {
	d, v, st, _ := exportAPIs(t)
	ctx := as(t.Context(), admin)
	distImport := func(name string) error {
		_, err := d.ImportReleaseBundleV1Version(ctx, distributiongen.ImportReleaseBundleV1VersionRequestObject{
			Params: distributiongen.ImportReleaseBundleV1VersionParams{FileName: name},
		})
		return err
	}
	for name, want := range map[string]string{
		"junk.zip":    "not a release bundle archive",
		"../junk.zip": "file_name must name a file in the import directory",
		"none.zip":    "names no file",
	} {
		err := distImport(name)
		wantStatus(t, err, http.StatusBadRequest)
		if !strings.Contains(errorText(t, err), want) {
			t.Errorf("%s: %v, want %q", name, err, want)
		}
	}
	artImport := func(req artgen.ImportReleaseBundleVersionRequestObject) error {
		_, err := v.ImportReleaseBundleVersion(ctx, req)
		return err
	}
	wantStatus(t, artImport(artgen.ImportReleaseBundleVersionRequestObject{}), http.StatusBadRequest)
	junk := "junk.zip"
	wantStatus(t, artImport(artgen.ImportReleaseBundleVersionRequestObject{
		Params: artgen.ImportReleaseBundleVersionParams{FileName: &junk},
	}), http.StatusBadRequest)
	wantStatus(t, artImport(artgen.ImportReleaseBundleVersionRequestObject{Body: strings.NewReader("junk")}), http.StatusBadRequest)

	status := func(format *artgen.GetReleaseBundleVersionImportStatusParamsFormat) (artgen.GetReleaseBundleVersionImportStatus200JSONResponse, error) {
		resp, err := v.GetReleaseBundleVersionImportStatus(ctx, artgen.GetReleaseBundleVersionImportStatusRequestObject{
			Name: "app", Version: "3", Params: artgen.GetReleaseBundleVersionImportStatusParams{Format: format},
		})
		if err != nil {
			return artgen.GetReleaseBundleVersionImportStatus200JSONResponse{}, err
		}
		return resp.(artgen.GetReleaseBundleVersionImportStatus200JSONResponse), nil
	}
	got, err := status(nil)
	if err != nil || *got.Status != "NOT_EXPORTED" || got.Message != nil {
		t.Fatalf("never imported = %+v, %v", got, err)
	}
	xml := artgen.GetReleaseBundleVersionImportStatusParamsFormat("xml")
	_, err = status(&xml)
	wantStatus(t, err, http.StatusBadRequest)
	if err := st.Received().PutReceipt(t.Context(), model.BundleReceipt{
		Origin: bundlev1.ImportOrigin, Stream: bundlev1.ImportStream("app", "3"), Status: model.ImportFailed,
		GeneralError: "Signature verification failed",
	}); err != nil {
		t.Fatal(err)
	}
	jsonFormat := artgen.GetReleaseBundleVersionImportStatusParamsFormatJson
	got, err = status(&jsonFormat)
	if err != nil || *got.Status != "FAILED" || got.Message == nil || *got.Message != "Signature verification failed" {
		t.Fatalf("failed = %+v, %v", got, err)
	}
}
