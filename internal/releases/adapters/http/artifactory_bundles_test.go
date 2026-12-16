package releaseshttp

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	artgen "github.com/weaveplatform/artifactweave/internal/platform/gen/artifactory"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/platform/tx/memtx"
	relinmem "github.com/weaveplatform/artifactweave/internal/releases/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/releases/core/bundlev1"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/port"
)

// folders records the folders a view delete removes.
type folders struct {
	artifactsapi.BundleItems
	removed []string
}

func (f *folders) DeleteFolder(_ context.Context, repository, path string) error {
	f.removed = append(f.removed, repository+"/"+path)
	return nil
}

// viewAPI seeds source app/1 STORED with a JWS and one artifact, app/2
// SIGNED, app/3 OPEN, and received edge/1.
func viewAPI(t *testing.T) (ReleaseBundlesAPI, port.Store, *folders) {
	t.Helper()
	st, items := relinmem.New(memtx.New()), &folders{}
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for i, b := range []model.ReleaseBundle{
		{
			Name: "app", Version: "1", State: model.BundleStored, Origin: model.BundleSource, StoringRepository: "rb",
			Description: "first", Notes: model.ReleaseNotes{Syntax: "markdown", Content: "notes"}, ManifestJWS: "h.p.s",
		},
		{Name: "app", Version: "2", State: model.BundleSigned, Origin: model.BundleSource},
		{Name: "app", Version: "3", State: model.BundleOpen, Origin: model.BundleSource},
		{Name: "edge", Version: "1", State: model.BundleStored, Origin: model.BundleReceived},
	} {
		b.Created = at.Add(time.Duration(i) * time.Minute)
		var arts []model.BundleArtifact
		if b.Version == "1" && b.Name == "app" {
			arts = []model.BundleArtifact{{
				SourcePath: "libs/a.jar", TargetPath: "prod/a.jar", Checksums: kernel.Checksums{SHA256: "sum"},
				Props: []model.PropertyValues{{Key: "k", Values: []string{"v"}}},
			}}
		}
		if err := st.Bundles().Create(t.Context(), b, arts); err != nil {
			t.Fatal(err)
		}
	}
	return ReleaseBundlesAPI{View: &bundlev1.View{Store: st, Items: items}}, st, items
}

// body renders a strict response as the router would.
func body(t *testing.T, visit func(http.ResponseWriter) error) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	if err := visit(rec); err != nil {
		t.Fatal(err)
	}
	return rec
}

// TestUnitViewWithoutService: without the view every operation answers 501,
// as a router without the module does.
func TestUnitViewWithoutService(t *testing.T) {
	ctx := as(t.Context(), admin)
	var s ReleaseBundlesAPI
	_, err := s.GetAllBundles(ctx, artgen.GetAllBundlesRequestObject{})
	wantStatus(t, err, http.StatusNotImplemented)
	_, err = s.GetAllBundleVersions(ctx, artgen.GetAllBundleVersionsRequestObject{})
	wantStatus(t, err, http.StatusNotImplemented)
	_, err = s.GetReleaseBundleVersion(ctx, artgen.GetReleaseBundleVersionRequestObject{})
	wantStatus(t, err, http.StatusNotImplemented)
	_, err = s.DeleteReleaseBundleVersion(ctx, artgen.DeleteReleaseBundleVersionRequestObject{})
	wantStatus(t, err, http.StatusNotImplemented)
}

// TestUnitViewAuthoriseFirst: a non-administrator gets 403 and an anonymous
// caller 401, before the parameters are checked or anything is removed.
func TestUnitViewAuthoriseFirst(t *testing.T) {
	s, st, items := viewAPI(t)
	bad := artgen.GetAllBundlesParamsType("x")
	for _, c := range []struct {
		p    kernel.Principal
		want int
	}{{user, http.StatusForbidden}, {anonymous, http.StatusUnauthorized}} {
		ctx := as(t.Context(), c.p)
		_, err := s.GetAllBundles(ctx, artgen.GetAllBundlesRequestObject{Params: artgen.GetAllBundlesParams{Type: &bad}})
		wantStatus(t, err, c.want)
		_, err = s.GetAllBundleVersions(ctx, artgen.GetAllBundleVersionsRequestObject{BundleName: "app"})
		wantStatus(t, err, c.want)
		_, err = s.GetReleaseBundleVersion(ctx, artgen.GetReleaseBundleVersionRequestObject{BundleName: "app", BundleVersion: "1"})
		wantStatus(t, err, c.want)
		_, err = s.DeleteReleaseBundleVersion(ctx, artgen.DeleteReleaseBundleVersionRequestObject{BundleName: "app", BundleVersion: "1"})
		wantStatus(t, err, c.want)
	}
	if _, err := st.Bundles().Get(t.Context(), "app", "1"); err != nil || len(items.removed) != 0 {
		t.Fatalf("a refused delete removed %q, %v", items.removed, err)
	}
}

// TestUnitViewListsBySide: type=source lists signed and stored versions
// grouped by name, newest first; target, the default, the received ones;
// another type is 400.
func TestUnitViewListsBySide(t *testing.T) {
	s, _, _ := viewAPI(t)
	ctx := as(t.Context(), admin)
	list := func(typ *artgen.GetAllBundlesParamsType) string {
		t.Helper()
		resp, err := s.GetAllBundles(ctx, artgen.GetAllBundlesRequestObject{Params: artgen.GetAllBundlesParams{Type: typ}})
		if err != nil {
			t.Fatal(err)
		}
		return body(t, resp.VisitGetAllBundlesResponse).Body.String()
	}
	source := artgen.Source
	want := `{"bundles":{"app":[{"created":"2026-12-01T00:01:00Z","status":"IN_PROGRESS","version":"2"},` +
		`{"created":"2026-12-01T00:00:00Z","status":"COMPLETE","version":"1"}]}}` + "\n"
	if got := list(&source); got != want {
		t.Fatalf("source = %s\nwant     %s", got, want)
	}
	target := artgen.Target
	want = `{"bundles":{"edge":[{"created":"2026-12-01T00:03:00Z","status":"COMPLETE","version":"1"}]}}` + "\n"
	for _, typ := range []*artgen.GetAllBundlesParamsType{nil, &target} {
		if got := list(typ); got != want {
			t.Fatalf("target = %s", got)
		}
	}
	bad := artgen.GetAllBundlesParamsType("both")
	_, err := s.GetAllBundles(ctx, artgen.GetAllBundlesRequestObject{Params: artgen.GetAllBundlesParams{Type: &bad}})
	wantStatus(t, err, http.StatusBadRequest)
}

// TestUnitViewVersions: one name's versions from either side, never an
// OPEN one; 404 for a name the view does not hold.
func TestUnitViewVersions(t *testing.T) {
	s, st, _ := viewAPI(t)
	ctx := as(t.Context(), admin)
	if err := st.Bundles().Create(t.Context(), model.ReleaseBundle{
		Name: "app", Version: "r", State: model.BundleStored, Origin: model.BundleReceived,
		Created: time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC),
	}, nil); err != nil {
		t.Fatal(err)
	}
	resp, err := s.GetAllBundleVersions(ctx, artgen.GetAllBundleVersionsRequestObject{BundleName: "app"})
	if err != nil {
		t.Fatal(err)
	}
	want := `{"versions":[{"created":"2026-12-02T00:00:00Z","status":"COMPLETE","version":"r"},` +
		`{"created":"2026-12-01T00:01:00Z","status":"IN_PROGRESS","version":"2"},` +
		`{"created":"2026-12-01T00:00:00Z","status":"COMPLETE","version":"1"}]}` + "\n"
	if got := body(t, resp.VisitGetAllBundleVersionsResponse).Body.String(); got != want {
		t.Fatalf("versions = %s", got)
	}
	_, err = s.GetAllBundleVersions(ctx, artgen.GetAllBundleVersionsRequestObject{BundleName: "none"})
	wantStatus(t, err, http.StatusNotFound)
}

// TestUnitViewVersion: the decoded manifest names each artifact by its
// target path; jws answers the stored compact JWS as application/jose;
// a version without one, OPEN or unknown is 404; another format is 400.
func TestUnitViewVersion(t *testing.T) {
	s, _, _ := viewAPI(t)
	ctx := as(t.Context(), admin)
	get := func(version string, format *artgen.GetReleaseBundleVersionParamsFormat) (*httptest.ResponseRecorder, error) {
		t.Helper()
		resp, err := s.GetReleaseBundleVersion(ctx, artgen.GetReleaseBundleVersionRequestObject{
			BundleName: "app", BundleVersion: version, Params: artgen.GetReleaseBundleVersionParams{Format: format},
		})
		if err != nil {
			return nil, err
		}
		return body(t, resp.VisitGetReleaseBundleVersionResponse), nil
	}
	jsonFormat, jws := artgen.GetReleaseBundleVersionParamsFormatJson, artgen.GetReleaseBundleVersionParamsFormatJws
	want := `{"artifacts":[{"checksum":"sum","props":[{"key":"k","values":["v"]}],"repo_path":"prod/a.jar"}],` +
		`"created":"2026-12-01T00:00:00Z","description":"first","name":"app",` +
		`"release_notes":{"content":"notes","syntax":"markdown"},"version":"1"}` + "\n"
	for _, f := range []*artgen.GetReleaseBundleVersionParamsFormat{nil, &jsonFormat} {
		rec, err := get("1", f)
		if err != nil {
			t.Fatal(err)
		}
		if got := rec.Body.String(); got != want {
			t.Fatalf("manifest = %s\nwant       %s", got, want)
		}
	}
	rec, err := get("1", &jws)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Header().Get("Content-Type") != "application/jose" || rec.Body.String() != "h.p.s" {
		t.Fatalf("jws = %q %s", rec.Header().Get("Content-Type"), rec.Body)
	}
	// A signed version without notes or a description sends neither.
	rec, err = get("2", nil)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &fields); err != nil || fields["release_notes"] != nil || fields["description"] != nil {
		t.Fatalf("app/2 = %s, %v", rec.Body, err)
	}
	for _, c := range []struct {
		version string
		format  *artgen.GetReleaseBundleVersionParamsFormat
	}{{"2", &jws}, {"3", nil}, {"9", nil}} {
		_, err := get(c.version, c.format)
		wantStatus(t, err, http.StatusNotFound)
	}
	bad := artgen.GetReleaseBundleVersionParamsFormat("jose")
	_, err = get("1", &bad)
	wantStatus(t, err, http.StatusBadRequest)
}

// TestUnitViewDelete: a signed source version's folder and record go and
// the answer is 200 with an empty JSON object, as 7.161.26's
// ReleaseBundleResource.deleteSourceBundle answers; OPEN, received and
// unknown versions are 404.
func TestUnitViewDelete(t *testing.T) {
	s, st, items := viewAPI(t)
	ctx := as(t.Context(), admin)
	resp, err := s.DeleteReleaseBundleVersion(ctx, artgen.DeleteReleaseBundleVersionRequestObject{BundleName: "app", BundleVersion: "1"})
	if err != nil {
		t.Fatal(err)
	}
	rec := body(t, resp.VisitDeleteReleaseBundleVersionResponse)
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "application/json" ||
		rec.Body.String() != "{}\n" {
		t.Fatalf("delete = %d %q %s", rec.Code, rec.Header().Get("Content-Type"), rec.Body)
	}
	if _, err := st.Bundles().Get(t.Context(), "app", "1"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("the record stayed: %v", err)
	}
	if len(items.removed) != 1 || items.removed[0] != "rb/app/1" {
		t.Fatalf("removed %q", items.removed)
	}
	for _, nv := range [][2]string{{"app", "3"}, {"edge", "1"}, {"app", "9"}} {
		_, err := s.DeleteReleaseBundleVersion(ctx, artgen.DeleteReleaseBundleVersionRequestObject{BundleName: nv[0], BundleVersion: nv[1]})
		wantStatus(t, err, http.StatusNotFound)
	}
}

// TestUnitViewDeleteKept: while retention is enabled a kept version is
// refused with 7.x's 400 and text on this route, and stays; with retention
// disabled the same delete goes through.
func TestUnitViewDeleteKept(t *testing.T) {
	s, st, _ := viewAPI(t)
	ctx := as(t.Context(), admin)
	if err := st.Bundles().SetKeep(ctx, "app", "1", true); err != nil {
		t.Fatal(err)
	}
	if err := st.Bundles().PutRetentionConfig(ctx, model.BundleRetentionConfig{Enabled: true}); err != nil {
		t.Fatal(err)
	}
	del := artgen.DeleteReleaseBundleVersionRequestObject{BundleName: "app", BundleVersion: "1"}
	_, err := s.DeleteReleaseBundleVersion(ctx, del)
	var typed *apierror.Error
	if !errors.As(err, &typed) || typed.Status != http.StatusBadRequest || typed.Message !=
		"Release Bundle app/1 cannot be deleted because it was marked as 'Keep'. To delete the Release Bundle, clear the 'Keep' selection." {
		t.Fatalf("kept delete = %v", err)
	}
	if _, err := st.Bundles().Get(ctx, "app", "1"); err != nil {
		t.Fatalf("the kept version went: %v", err)
	}
	if err := st.Bundles().PutRetentionConfig(ctx, model.BundleRetentionConfig{}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DeleteReleaseBundleVersion(ctx, del); err != nil {
		t.Fatalf("delete with retention disabled: %v", err)
	}
}

// failingBundles fails every bundle read.
type failingBundles struct{ port.BundleStore }

func (failingBundles) List(context.Context, port.BundleFilter, port.BundlePage) ([]model.ReleaseBundle, bool, error) {
	return nil, false, errors.New("boom")
}

type failingStore struct{ port.Store }

func (f failingStore) Bundles() port.BundleStore { return failingBundles{f.Store.Bundles()} }

// TestUnitViewStoreFault: a store failure is a 500 whose cause only the log
// sees.
func TestUnitViewStoreFault(t *testing.T) {
	s, st, _ := viewAPI(t)
	s.View.Store = failingStore{st}
	ctx := as(t.Context(), admin)
	_, err := s.GetAllBundles(ctx, artgen.GetAllBundlesRequestObject{})
	wantStatus(t, err, http.StatusInternalServerError)
	_, err = s.GetAllBundleVersions(ctx, artgen.GetAllBundleVersionsRequestObject{BundleName: "app"})
	wantStatus(t, err, http.StatusInternalServerError)
}
