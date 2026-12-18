package releaseshttp

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	distributiongen "github.com/weaveplatform/artifactweave/internal/platform/gen/distribution"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/platform/tx/memtx"
	relinmem "github.com/weaveplatform/artifactweave/internal/releases/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/releases/core/bundlev1"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/port"
)

// oneFile resolves every query to libs/a.jar.
type oneFile struct{ calls int }

func (o *oneFile) Resolve(context.Context, string) ([]artifactsapi.BundleItem, error) {
	o.calls++
	return []artifactsapi.BundleItem{{
		Repository: "libs", Path: "a.jar", Checksums: kernel.Checksums{SHA256: "sum"},
		Properties: map[string][]string{"k": {"v"}},
	}}, nil
}

func bundlesAPI(t *testing.T) (DistributionAPI, port.Store, *oneFile) {
	t.Helper()
	st, q := relinmem.New(memtx.New()), &oneFile{}
	return DistributionAPI{Bundles: &bundlev1.Service{Store: st, Queries: q}}, st, q
}

// creation is a create body for app/1 with one query.
func creation() *distributiongen.ReleaseBundleCreation {
	b := &distributiongen.ReleaseBundleCreation{Name: "app", Version: "1"}
	b.Spec.Queries = append(b.Spec.Queries, struct {
		AddedProps *[]struct {
			Key    string    `json:"key"`
			Values *[]string `json:"values,omitempty"`
		} `json:"added_props,omitempty"`
		Aql                  string    `json:"aql"`
		ExcludePropsPatterns *[]string `json:"exclude_props_patterns,omitempty"`
		Mappings             *[]struct {
			Input  string `json:"input"`
			Output string `json:"output"`
		} `json:"mappings,omitempty"`
		QueryName *string `json:"query_name,omitempty"`
	}{Aql: "items.find()"})
	return b
}

// TestUnitBundlesWithoutService: without the service every version
// operation answers 501, as a router without the module does.
func TestUnitBundlesWithoutService(t *testing.T) {
	ctx := as(t.Context(), admin)
	var s DistributionAPI
	_, err := s.GetAllBundles(ctx, distributiongen.GetAllBundlesRequestObject{})
	wantStatus(t, err, http.StatusNotImplemented)
	_, err = s.CreateReleaseBundleV1Version(ctx, distributiongen.CreateReleaseBundleV1VersionRequestObject{})
	wantStatus(t, err, http.StatusNotImplemented)
	_, err = s.DeleteAllReleaseBundleV1Versions(ctx, distributiongen.DeleteAllReleaseBundleV1VersionsRequestObject{})
	wantStatus(t, err, http.StatusNotImplemented)
}

// TestUnitBundlesAuthoriseFirst: a non-administrator gets 403 and an
// anonymous caller 401 before any query runs.
func TestUnitBundlesAuthoriseFirst(t *testing.T) {
	s, _, q := bundlesAPI(t)
	for _, c := range []struct {
		p    kernel.Principal
		want int
	}{{user, http.StatusForbidden}, {anonymous, http.StatusUnauthorized}} {
		p, want := c.p, c.want
		_, err := s.CreateReleaseBundleV1Version(as(t.Context(), p),
			distributiongen.CreateReleaseBundleV1VersionRequestObject{Body: creation()})
		wantStatus(t, err, want)
		_, err = s.UpdateReleaseBundleV1Version(as(t.Context(), p),
			distributiongen.UpdateReleaseBundleV1VersionRequestObject{ReleaseBundleName: "app", ReleaseBundleVersion: "1"})
		wantStatus(t, err, want)
	}
	if q.calls != 0 {
		t.Fatalf("a refused caller ran %d queries", q.calls)
	}
}

// TestUnitBundlesRefuseSigning: sign_immediately, or a passphrase, asks
// for a signed version, which a service built without the signing key
// store, the repositories and the work queue cannot make: each answers
// 501 and nothing is stored or resolved, as sign itself does.
func TestUnitBundlesRefuseSigning(t *testing.T) {
	s, st, q := bundlesAPI(t)
	ctx := as(t.Context(), admin)
	signed := creation()
	signed.SignImmediately = httpkit.PtrTo(true)
	_, err := s.CreateReleaseBundleV1Version(ctx, distributiongen.CreateReleaseBundleV1VersionRequestObject{Body: signed})
	wantStatus(t, err, http.StatusNotImplemented)
	_, err = s.CreateReleaseBundleV1Version(ctx, distributiongen.CreateReleaseBundleV1VersionRequestObject{
		Body: creation(), Params: distributiongen.CreateReleaseBundleV1VersionParams{XGPGPASSPHRASE: httpkit.PtrTo("p")},
	})
	wantStatus(t, err, http.StatusNotImplemented)
	_, err = s.UpdateReleaseBundleV1Version(ctx, distributiongen.UpdateReleaseBundleV1VersionRequestObject{
		ReleaseBundleName: "app", ReleaseBundleVersion: "1",
		Params: distributiongen.UpdateReleaseBundleV1VersionParams{XGPGPASSPHRASE: httpkit.PtrTo("p")},
	})
	wantStatus(t, err, http.StatusNotImplemented)
	_, err = s.SignReleaseBundleV1Version(ctx, distributiongen.SignReleaseBundleV1VersionRequestObject{
		ReleaseBundleName: "app", ReleaseBundleVersion: "1",
	})
	wantStatus(t, err, http.StatusNotImplemented)
	if _, err := st.Bundles().Get(ctx, "app", "1"); err == nil || q.calls != 0 {
		t.Fatalf("a signing request stored %v or ran %d queries", err, q.calls)
	}
}

// TestUnitBundlesBodies: create, update and the reads carry the version as
// Distribution sends it, and the update body's release notes keep their
// syntax; an unknown syntax is 400.
func TestUnitBundlesBodies(t *testing.T) {
	s, _, _ := bundlesAPI(t)
	ctx := as(t.Context(), admin)
	body := creation()
	body.Description = httpkit.PtrTo("d")
	body.Spec.SourceArtifactoryId = httpkit.PtrTo("jfrt@x")
	body.Spec.ExcludePropsPatterns = &[]string{"k"}
	res, err := s.CreateReleaseBundleV1Version(ctx, distributiongen.CreateReleaseBundleV1VersionRequestObject{Body: body})
	if err != nil {
		t.Fatal(err)
	}
	v := res.(distributiongen.CreateReleaseBundleV1Version201JSONResponse).Body
	arts := httpkit.Deref(v.Artifacts)
	if v.State != "OPEN" || httpkit.Deref(v.Status) != "OPEN" || httpkit.Deref(v.Description) != "d" ||
		httpkit.Deref(v.CreatedBy) != "admin" || v.ReleaseNotes != nil || len(arts) != 1 ||
		len(httpkit.Deref(arts[0].Props)) != 0 || httpkit.Deref(arts[0].RepoPath) != "libs/a.jar" {
		t.Fatalf("created %+v", v)
	}

	markdown := distributiongen.ReleaseBundleUpdateReleaseNotesSyntax("markdown")
	update := distributiongen.ReleaseBundleUpdate{Spec: body.Spec}
	update.ReleaseNotes = &struct {
		Content string                                                 `json:"content"`
		Syntax  *distributiongen.ReleaseBundleUpdateReleaseNotesSyntax `json:"syntax,omitempty"`
	}{Content: "# notes", Syntax: &markdown}
	up, err := s.UpdateReleaseBundleV1Version(ctx, distributiongen.UpdateReleaseBundleV1VersionRequestObject{
		ReleaseBundleName: "app", ReleaseBundleVersion: "1", Body: &update,
	})
	if err != nil {
		t.Fatal(err)
	}
	notes := up.(distributiongen.UpdateReleaseBundleV1Version200JSONResponse).Body.ReleaseNotes
	if notes == nil || notes.Content != "# notes" || httpkit.Deref(notes.Syntax) != "markdown" {
		t.Fatalf("release notes %+v", notes)
	}
	bad := distributiongen.ReleaseBundleUpdateReleaseNotesSyntax("html")
	update.ReleaseNotes.Syntax = &bad
	_, err = s.UpdateReleaseBundleV1Version(ctx, distributiongen.UpdateReleaseBundleV1VersionRequestObject{
		ReleaseBundleName: "app", ReleaseBundleVersion: "1", Body: &update,
	})
	wantStatus(t, err, http.StatusBadRequest)

	latest, err := s.GetLatestReleaseBundleV1Version(ctx,
		distributiongen.GetLatestReleaseBundleV1VersionRequestObject{ReleaseBundleName: "app"})
	if err != nil || latest.(distributiongen.GetLatestReleaseBundleV1Version200JSONResponse).Version != "1" {
		t.Fatalf("LATEST = %+v, %v", latest, err)
	}
}

// TestUnitBundlesSignedForms: a signed version answers HEAD with its
// digest, jose with the stored compact JWS and jws with its three parts;
// an unknown version is 404, and a signed record without a well-formed JWS
// is a server fault.
func TestUnitBundlesSignedForms(t *testing.T) {
	s, st, _ := bundlesAPI(t)
	ctx := as(t.Context(), admin)
	b := model.ReleaseBundle{
		Name: "app", Version: "1", State: model.BundleSigned, Created: time.Now(), DistributedBy: "d", Archived: true,
		ManifestSHA256: "abc123", ManifestJWS: "aGVhZA.cGF5bG9hZA.c2ln",
	}
	if err := st.Bundles().Create(ctx, b, nil); err != nil {
		t.Fatal(err)
	}
	head := distributiongen.GetReleaseBundleV1VersionSha256RequestObject{ReleaseBundleName: "app", ReleaseBundleVersion: "1"}
	h, err := s.GetReleaseBundleV1VersionSha256(ctx, head)
	if err != nil || httpkit.Deref(h.(distributiongen.GetReleaseBundleV1VersionSha256200Response).Headers.XChecksumSha256) != "abc123" {
		t.Fatalf("HEAD = %+v, %v", h, err)
	}
	form := func(f string) distributiongen.GetReleaseBundleV1VersionDetailsRequestObject {
		format := distributiongen.GetReleaseBundleV1VersionDetailsParamsFormat(f)
		return distributiongen.GetReleaseBundleV1VersionDetailsRequestObject{
			ReleaseBundleName: "app", ReleaseBundleVersion: "1",
			Params: distributiongen.GetReleaseBundleV1VersionDetailsParams{Format: &format},
		}
	}
	res, err := s.GetReleaseBundleV1VersionDetails(ctx, form("jws"))
	if j, ok := res.(distributiongen.GetReleaseBundleV1VersionDetails200ApplicationJosePlusJSONResponse); err != nil || !ok ||
		j.Protected != "aGVhZA" || j.Payload != "cGF5bG9hZA" || j.Signature != "c2ln" {
		t.Fatalf("jws = %+v, %v", res, err)
	}
	res, err = s.GetReleaseBundleV1VersionDetails(ctx, form("jose"))
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	if err := res.VisitGetReleaseBundleV1VersionDetailsResponse(rec); err != nil {
		t.Fatal(err)
	}
	if rec.Body.String() != b.ManifestJWS || rec.Header().Get("Content-Type") != "application/jose" {
		t.Fatalf("jose = %q %q", rec.Header().Get("Content-Type"), rec.Body)
	}
	get := form("json")
	get.Params.Format = nil
	res, err = s.GetReleaseBundleV1VersionDetails(ctx, get)
	if err != nil {
		t.Fatal(err)
	}
	v := res.(distributiongen.GetReleaseBundleV1VersionDetails200JSONResponse)
	if v.State != "SIGNED" || httpkit.Deref(v.DistributedBy) != "d" || !httpkit.Deref(v.Archived) {
		t.Fatalf("signed version %+v", v)
	}

	b.ManifestJWS = "not-compact"
	if err := st.Bundles().Update(ctx, b); err != nil {
		t.Fatal(err)
	}
	_, err = s.GetReleaseBundleV1VersionDetails(ctx, form("jws"))
	wantStatus(t, err, http.StatusInternalServerError)

	head.ReleaseBundleVersion = "9"
	_, err = s.GetReleaseBundleV1VersionSha256(ctx, head)
	wantStatus(t, err, http.StatusNotFound)
}

// TestUnitKeepsSearchQuery: the two lists keep their raw query; nothing
// else under the collection does.
func TestUnitKeepsSearchQuery(t *testing.T) {
	for _, c := range []struct {
		method, path string
		want         bool
	}{
		{http.MethodGet, "/distribution/api/v1/release_bundle", true},
		{http.MethodGet, "/distribution/api/v1/release_bundle/app", true},
		{http.MethodGet, "/distribution/api/v1/release_bundle/", false},
		{http.MethodGet, "/distribution/api/v1/release_bundle/app/1", false},
		{http.MethodGet, "/distribution/api/v1/release_bundles", false},
		{http.MethodPost, "/distribution/api/v1/release_bundle", false},
	} {
		if got := KeepsSearchQuery(httptest.NewRequest(c.method, c.path, nil)); got != c.want {
			t.Errorf("%s %s: %t", c.method, c.path, got)
		}
	}
}

// TestUnitBundlesRefusals: every operation refuses a non-administrator and
// answers 404 for an absent version; malformed requests answer 400.
func TestUnitBundlesRefusals(t *testing.T) {
	s, _, _ := bundlesAPI(t)
	name, version := "app", "1"
	ops := map[string]func(context.Context) error{
		"list": func(ctx context.Context) error {
			_, err := s.GetAllBundles(ctx, distributiongen.GetAllBundlesRequestObject{})
			return err
		},
		"by name": func(ctx context.Context) error {
			_, err := s.GetReleaseBundleV1VersionsByName(ctx,
				distributiongen.GetReleaseBundleV1VersionsByNameRequestObject{ReleaseBundleName: name})
			return err
		},
		"latest": func(ctx context.Context) error {
			_, err := s.GetLatestReleaseBundleV1Version(ctx,
				distributiongen.GetLatestReleaseBundleV1VersionRequestObject{ReleaseBundleName: name})
			return err
		},
		"get": func(ctx context.Context) error {
			_, err := s.GetReleaseBundleV1VersionDetails(ctx, distributiongen.GetReleaseBundleV1VersionDetailsRequestObject{
				ReleaseBundleName: name, ReleaseBundleVersion: version,
			})
			return err
		},
		"head": func(ctx context.Context) error {
			_, err := s.GetReleaseBundleV1VersionSha256(ctx, distributiongen.GetReleaseBundleV1VersionSha256RequestObject{
				ReleaseBundleName: name, ReleaseBundleVersion: version,
			})
			return err
		},
		"update": func(ctx context.Context) error {
			_, err := s.UpdateReleaseBundleV1Version(ctx, distributiongen.UpdateReleaseBundleV1VersionRequestObject{
				ReleaseBundleName: name, ReleaseBundleVersion: version,
				Body: &distributiongen.ReleaseBundleUpdate{Spec: creation().Spec},
			})
			return err
		},
		"delete": func(ctx context.Context) error {
			_, err := s.DeleteReleaseBundleV1Version(ctx, distributiongen.DeleteReleaseBundleV1VersionRequestObject{
				ReleaseBundleName: name, ReleaseBundleVersion: version,
			})
			return err
		},
		"delete all": func(ctx context.Context) error {
			_, err := s.DeleteAllReleaseBundleV1Versions(ctx,
				distributiongen.DeleteAllReleaseBundleV1VersionsRequestObject{ReleaseBundleName: name})
			return err
		},
	}
	for op, call := range ops {
		if err := call(as(t.Context(), user)); err == nil {
			t.Errorf("%s: user was served", op)
		} else {
			wantStatus(t, err, http.StatusForbidden)
		}
		if op == "list" {
			continue
		}
		if err := call(as(t.Context(), admin)); err == nil {
			t.Errorf("%s: an absent version was served", op)
		} else {
			wantStatus(t, err, http.StatusNotFound)
		}
	}

	ctx := as(t.Context(), admin)
	neg := -1
	_, err := s.GetAllBundles(ctx, distributiongen.GetAllBundlesRequestObject{
		Params: distributiongen.GetAllBundlesParams{StartPos: &neg},
	})
	wantStatus(t, err, http.StatusBadRequest)
	_, err = s.GetReleaseBundleV1VersionsByName(ctx, distributiongen.GetReleaseBundleV1VersionsByNameRequestObject{
		ReleaseBundleName: name, Params: distributiongen.GetReleaseBundleV1VersionsByNameParams{StartPos: &neg},
	})
	wantStatus(t, err, http.StatusBadRequest)
	xml := distributiongen.GetReleaseBundleV1VersionDetailsParamsFormat("xml")
	_, err = s.GetReleaseBundleV1VersionDetails(ctx, distributiongen.GetReleaseBundleV1VersionDetailsRequestObject{
		ReleaseBundleName: name, ReleaseBundleVersion: version,
		Params: distributiongen.GetReleaseBundleV1VersionDetailsParams{Format: &xml},
	})
	wantStatus(t, err, http.StatusBadRequest)
	html := distributiongen.ReleaseBundleCreationReleaseNotesSyntax("html")
	badNotes := creation()
	badNotes.ReleaseNotes = &struct {
		Content string                                                   `json:"content"`
		Syntax  *distributiongen.ReleaseBundleCreationReleaseNotesSyntax `json:"syntax,omitempty"`
	}{Syntax: &html}
	_, err = s.CreateReleaseBundleV1Version(ctx, distributiongen.CreateReleaseBundleV1VersionRequestObject{Body: badNotes})
	wantStatus(t, err, http.StatusBadRequest)
	_, err = s.CreateReleaseBundleV1Version(ctx, distributiongen.CreateReleaseBundleV1VersionRequestObject{
		Body: &distributiongen.ReleaseBundleCreation{Name: name, Version: version},
	})
	wantStatus(t, err, http.StatusBadRequest)
}

// TestUnitBundlesPageAndDelete: a dry run answers 200 and stores nothing;
// the lists page by start_pos with a Link while more follow, the by-name
// Link escaping the name; the deletes answer 204, or 400 with archive=true.
func TestUnitBundlesPageAndDelete(t *testing.T) {
	s, st, _ := bundlesAPI(t)
	ctx := as(t.Context(), admin)
	dry := creation()
	dry.DryRun = httpkit.PtrTo(true)
	res, err := s.CreateReleaseBundleV1Version(ctx, distributiongen.CreateReleaseBundleV1VersionRequestObject{Body: dry})
	if _, ok := res.(distributiongen.CreateReleaseBundleV1Version200JSONResponse); !ok || err != nil {
		t.Fatalf("dry run = %T, %v", res, err)
	}
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for i := range bundlev1.ListPage + 1 {
		b := model.ReleaseBundle{
			Name: "a b", Version: strconv.Itoa(i), State: model.BundleOpen,
			Created: at.Add(time.Duration(i) * time.Minute),
		}
		if err := st.Bundles().Create(ctx, b, nil); err != nil {
			t.Fatal(err)
		}
	}
	all, err := s.GetAllBundles(ctx, distributiongen.GetAllBundlesRequestObject{})
	if err != nil {
		t.Fatal(err)
	}
	page := all.(distributiongen.GetAllBundles200JSONResponse)
	if len(page.Body) != bundlev1.ListPage ||
		httpkit.Deref(page.Headers.Link) != `</distribution/api/v1/release_bundle?start_pos=100>; rel="next"` {
		t.Fatalf("first page: %d versions, Link %q", len(page.Body), httpkit.Deref(page.Headers.Link))
	}
	first, err := s.GetReleaseBundleV1VersionsByName(ctx,
		distributiongen.GetReleaseBundleV1VersionsByNameRequestObject{ReleaseBundleName: "a b"})
	if err != nil {
		t.Fatal(err)
	}
	if got := httpkit.Deref(first.(distributiongen.GetReleaseBundleV1VersionsByName200JSONResponse).Headers.Link); got !=
		`</distribution/api/v1/release_bundle/a%20b?start_pos=100>; rel="next"` {
		t.Fatalf("by-name Link %q", got)
	}
	last := bundlev1.ListPage
	byName, err := s.GetReleaseBundleV1VersionsByName(ctx, distributiongen.GetReleaseBundleV1VersionsByNameRequestObject{
		ReleaseBundleName: "a b", Params: distributiongen.GetReleaseBundleV1VersionsByNameParams{StartPos: &last},
	})
	if err != nil {
		t.Fatal(err)
	}
	tail := byName.(distributiongen.GetReleaseBundleV1VersionsByName200JSONResponse)
	if len(tail.Body) != 1 || tail.Headers.Link != nil || tail.Body[0].Created == nil ||
		httpkit.Deref(tail.Body[0].Version) != "0" {
		t.Fatalf("last page %+v", tail)
	}

	// archive=true answers 204 on both deletes and keeps every version,
	// marked archived (#2146; before, 400 under DV-213).
	if _, err := s.DeleteReleaseBundleV1Version(ctx, distributiongen.DeleteReleaseBundleV1VersionRequestObject{
		ReleaseBundleName: "a b", ReleaseBundleVersion: "0",
		Params: distributiongen.DeleteReleaseBundleV1VersionParams{Archive: httpkit.PtrTo(true)},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DeleteAllReleaseBundleV1Versions(ctx, distributiongen.DeleteAllReleaseBundleV1VersionsRequestObject{
		ReleaseBundleName: "a b", Params: distributiongen.DeleteAllReleaseBundleV1VersionsParams{Archive: httpkit.PtrTo(true)},
	}); err != nil {
		t.Fatal(err)
	}
	_, err = s.DeleteReleaseBundleV1Version(ctx, distributiongen.DeleteReleaseBundleV1VersionRequestObject{
		ReleaseBundleName: "a b", ReleaseBundleVersion: "missing",
		Params: distributiongen.DeleteReleaseBundleV1VersionParams{Archive: httpkit.PtrTo(true)},
	})
	wantStatus(t, err, http.StatusNotFound)
	for _, v := range []string{"0", strconv.Itoa(bundlev1.ListPage)} {
		if b, err := st.Bundles().Get(ctx, "a b", v); err != nil || !b.Archived {
			t.Fatalf("an archive delete did not keep version %s archived: %+v, %v", v, b, err)
		}
	}

	if _, err := s.DeleteReleaseBundleV1Version(ctx, distributiongen.DeleteReleaseBundleV1VersionRequestObject{
		ReleaseBundleName: "a b", ReleaseBundleVersion: "0",
		Params: distributiongen.DeleteReleaseBundleV1VersionParams{Archive: httpkit.PtrTo(false)},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DeleteAllReleaseBundleV1Versions(ctx,
		distributiongen.DeleteAllReleaseBundleV1VersionsRequestObject{ReleaseBundleName: "a b"}); err != nil {
		t.Fatal(err)
	}
	if bs, _, err := st.Bundles().List(ctx, port.BundleFilter{}, port.BundlePage{}); err != nil || len(bs) != 0 {
		t.Fatalf("left %d versions, %v", len(bs), err)
	}
}
