package evidencehttp

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	evidenceapi "github.com/weaveplatform/artifactweave/internal/evidence/api"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/service"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	evidencegen "github.com/weaveplatform/artifactweave/internal/platform/gen/evidence"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

// bigNumber is an integer no float64 holds exactly.
const bigNumber = "12345678901234567890"

// numberedBody is an envelope about the file whose predicate holds n and
// bigNumber, signed under ci-key with a signature in URL-safe base64.
func numberedBody(n int) string {
	statement := `{"_type":"https://in-toto.io/Statement/v1","subject":[{"digest":{"sha256":"` + hexSHA(subjectContent) +
		`"}}],"predicateType":"https://slsa.dev/provenance/v1","predicate":{"big":` + bigNumber + `,"n":` + strconv.Itoa(n) + `}}`
	return `{"payload":"` + base64.StdEncoding.EncodeToString([]byte(statement)) +
		`","payloadType":"application/vnd.in-toto+json","signatures":[{"keyid":"ci-key","sig":"-_--AQ"}]}`
}

// searchWorld is subjectAPI with n records about org/app.jar, and their
// ids in the order a search lists them: one creation time, so by id.
func searchWorld(t *testing.T, n int) (api EvidenceAPI, files *oneFile, ctx context.Context, ids []string) {
	t.Helper()
	api, files, admin := subjectAPI(t)
	r := chi.NewRouter()
	api.RegisterRoutes(r)
	for i := range n {
		req := httptest.NewRequest(http.MethodPost, subjectPrefix+"libs-local/org/app.jar", strings.NewReader(numberedBody(i)))
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req.WithContext(admin(req.Context())))
		var created struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil || rec.Code != http.StatusCreated {
			t.Fatalf("create %d: %d %s", i, rec.Code, rec.Body)
		}
		ids = append(ids, created.ID)
	}
	slices.Sort(ids)
	return api, files, admin(t.Context()), ids
}

// status is the HTTP status err carries, or 0 for an error without one.
func status(err error) (int, string) {
	var typed *apierror.Error
	if !errors.As(err, &typed) {
		return 0, ""
	}
	return typed.Status, typed.Message
}

func viewIDs(views *[]evidencegen.EvidenceView) []string {
	out := []string{}
	for _, v := range *views {
		out = append(out, *v.Id)
	}
	return out
}

// TestUnitSearchRoute: a search answers the page of the repository's
// evidence the parameters select, names the next page in a Link header
// only while there is one, and returns a predicate and signatures only
// when include asks for them.
func TestUnitSearchRoute(t *testing.T) {
	api, files, ctx, ids := searchWorld(t, 3)
	search := func(ctx context.Context, p evidencegen.SearchEvidenceParams) (evidencegen.SearchEvidence200JSONResponse, error) {
		t.Helper()
		res, err := api.SearchEvidence(ctx, evidencegen.SearchEvidenceRequestObject{Params: p})
		if err != nil {
			return evidencegen.SearchEvidence200JSONResponse{}, err
		}
		return res.(evidencegen.SearchEvidence200JSONResponse), nil //nolint:forcetypeassert // the one success response
	}
	key := httpkit.PtrTo("libs-local")
	for _, tc := range []struct {
		name string
		p    evidencegen.SearchEvidenceParams
		want []string
	}{
		{"the repository", evidencegen.SearchEvidenceParams{}, ids},
		{"its folder", evidencegen.SearchEvidenceParams{Path: httpkit.PtrTo("org")}, ids},
		{"its folder between slashes", evidencegen.SearchEvidenceParams{Path: httpkit.PtrTo("/org/")}, ids},
		{"the root", evidencegen.SearchEvidenceParams{Path: httpkit.PtrTo("")}, []string{}},
		{"the root as a dot", evidencegen.SearchEvidenceParams{Path: httpkit.PtrTo(".")}, []string{}},
		{"the file's whole path as a folder", evidencegen.SearchEvidenceParams{Path: httpkit.PtrTo("org/app.jar")}, []string{}},
		{"its file name", evidencegen.SearchEvidenceParams{Name: httpkit.PtrTo("app.jar")}, ids},
		{"another file name", evidencegen.SearchEvidenceParams{Name: httpkit.PtrTo("app")}, []string{}},
		{"its digest in upper case", evidencegen.SearchEvidenceParams{Sha256: httpkit.PtrTo(strings.ToUpper(hexSHA(subjectContent)))}, ids},
		{"another digest", evidencegen.SearchEvidenceParams{Sha256: httpkit.PtrTo(hexSHA("other"))}, []string{}},
		{"an offset", evidencegen.SearchEvidenceParams{Offset: httpkit.PtrTo(1)}, ids[1:]},
		{"the last page", evidencegen.SearchEvidenceParams{Offset: httpkit.PtrTo(2), Limit: httpkit.PtrTo(2)}, ids[2:]},
		{"a limit of zero", evidencegen.SearchEvidenceParams{Limit: httpkit.PtrTo(0)}, ids},
		{"with revoked", evidencegen.SearchEvidenceParams{IncludeRevoked: httpkit.PtrTo(true)}, ids},
	} {
		tc.p.RepositoryKey = key
		res, err := search(ctx, tc.p)
		if err != nil || !slices.Equal(viewIDs(res.Body.Evidence), tc.want) || res.Headers.Link != nil {
			t.Errorf("%s: %v, %v, link %v; want %v and no link", tc.name, res.Body.Evidence, err, res.Headers.Link, tc.want)
			continue
		}
		for _, v := range *res.Body.Evidence {
			if v.Predicate != nil || v.Signatures != nil || *v.Subject.Name != "" || *v.Subject.Version != "" {
				t.Errorf("%s: a view carries a predicate, signatures or a subject name nobody asked for", tc.name)
			}
		}
	}

	// A page with more behind it: the link repeats the query as sent and
	// sets offset alone.
	sent := "repository_key=libs-local&limit=2&include=predicates"
	res, err := search(httpkit.WithSearchQuery(ctx, sent), evidencegen.SearchEvidenceParams{
		RepositoryKey: key, Limit: httpkit.PtrTo(2), Include: httpkit.PtrTo("predicates"),
	})
	wantLink := `</evidence/api/v1/evidence-search?repository_key=libs-local&limit=2&include=predicates&offset=2>; rel="next"`
	if err != nil || !slices.Equal(viewIDs(res.Body.Evidence), ids[:2]) || res.Headers.Link == nil || *res.Headers.Link != wantLink {
		t.Fatalf("a first page: %v, %v, link %v; want %s", res.Body.Evidence, err, res.Headers.Link, wantLink)
	}
	rec := httptest.NewRecorder()
	if err := res.VisitSearchEvidenceResponse(rec); err != nil || rec.Code != http.StatusOK || rec.Header().Get("Link") != wantLink {
		t.Errorf("the written response: %d, Link %q, %v", rec.Code, rec.Header().Get("Link"), err)
	}
	// The predicate's large integer is written as the client signed it.
	if !strings.Contains(rec.Body.String(), `"predicate":{"big":`+bigNumber+`,"n":`) || strings.Contains(rec.Body.String(), `"signatures"`) {
		t.Errorf("include=predicates wrote %s", rec.Body)
	}
	res, err = search(httpkit.WithSearchQuery(ctx, "offset=1&repository_key=libs-local&limit=1&offset=7"), evidencegen.SearchEvidenceParams{
		RepositoryKey: key, Limit: httpkit.PtrTo(1), Offset: httpkit.PtrTo(1),
	})
	wantLink = `</evidence/api/v1/evidence-search?offset=2&repository_key=libs-local&limit=1>; rel="next"`
	if err != nil || !slices.Equal(viewIDs(res.Body.Evidence), ids[1:2]) || res.Headers.Link == nil || *res.Headers.Link != wantLink {
		t.Errorf("a middle page: %v, %v, link %v; want %s", res.Body.Evidence, err, res.Headers.Link, wantLink)
	}

	// Signatures come back in standard base64 whatever the client sent.
	for include, want := range map[string][2]bool{
		"signatures": {false, true}, "predicates": {true, false},
		" signatures , predicates ,": {true, true}, "": {false, false},
	} {
		res, err := search(ctx, evidencegen.SearchEvidenceParams{RepositoryKey: key, Include: &include})
		if err != nil || len(*res.Body.Evidence) != 3 {
			t.Fatalf("include=%q: %v, %v", include, res.Body.Evidence, err)
		}
		for _, v := range *res.Body.Evidence {
			if (v.Predicate != nil) != want[0] || (v.Signatures != nil) != want[1] {
				t.Errorf("include=%q: predicate %v, signatures %v", include, v.Predicate != nil, v.Signatures != nil)
				continue
			}
			if want[0] && (*v.Predicate)["big"] != json.Number(bigNumber) {
				t.Errorf("include=%q: predicate %v", include, *v.Predicate)
			}
			if want[1] && (len(*v.Signatures) != 1 || *(*v.Signatures)[0].Keyid != "ci-key" || *(*v.Signatures)[0].Sig != "+/++AQ==") {
				t.Errorf("include=%q: signatures %+v", include, *v.Signatures)
			}
		}
	}

	// An empty answer is an empty list, never a missing member.
	res, err = search(ctx, evidencegen.SearchEvidenceParams{RepositoryKey: httpkit.PtrTo("nowhere")})
	rec = httptest.NewRecorder()
	if err != nil || res.VisitSearchEvidenceResponse(rec) != nil || strings.TrimSpace(rec.Body.String()) != `{"evidence":[]}` {
		t.Errorf("a repository without evidence: %s, %v", rec.Body, err)
	}

	for name, tc := range map[string]struct {
		p    evidencegen.SearchEvidenceParams
		text string
	}{
		"no repository":       {evidencegen.SearchEvidenceParams{}, "repoKey is empty"},
		"an empty repository": {evidencegen.SearchEvidenceParams{RepositoryKey: httpkit.PtrTo("")}, "repoKey is empty"},
		"a negative limit":    {evidencegen.SearchEvidenceParams{RepositoryKey: key, Limit: httpkit.PtrTo(-1)}, "limit and offset cannot be negative"},
		"a negative offset":   {evidencegen.SearchEvidenceParams{RepositoryKey: key, Offset: httpkit.PtrTo(-1)}, "limit and offset cannot be negative"},
		"an unknown include":  {evidencegen.SearchEvidenceParams{RepositoryKey: key, Include: httpkit.PtrTo("predicates,attachments")}, "include takes predicates and signatures"},
	} {
		_, err := search(ctx, tc.p)
		if code, text := status(err); code != http.StatusBadRequest || text != tc.text {
			t.Errorf("%s: %v, want 400 %s", name, err, tc.text)
		}
	}
	if _, err := search(t.Context(), evidencegen.SearchEvidenceParams{RepositoryKey: key}); !errors.Is(err, kernel.ErrUnauthenticated) {
		t.Errorf("no caller: %v", err)
	}

	// A record whose file is gone is listed without the members; one whose
	// file no longer parses fails the read, and only a read that opens it.
	var kept string
	for p := range files.stored {
		kept = p
	}
	content := files.stored[kept]
	delete(files.stored, kept)
	res, err = search(ctx, evidencegen.SearchEvidenceParams{RepositoryKey: key, Include: httpkit.PtrTo("predicates,signatures")})
	with := 0
	if err == nil {
		for _, v := range *res.Body.Evidence {
			if v.Predicate != nil && v.Signatures != nil {
				with++
			}
		}
	}
	if err != nil || len(*res.Body.Evidence) != 3 || with != 2 {
		t.Errorf("a record without its file: %d of %v with the members, %v; want 2 of 3", with, res.Body.Evidence, err)
	}
	files.stored[kept] = []byte("{")
	if _, err = search(ctx, evidencegen.SearchEvidenceParams{RepositoryKey: key, Include: httpkit.PtrTo("signatures")}); !errors.Is(err, kernel.ErrStore) {
		t.Errorf("a stored document that does not parse: %v, want kernel.ErrStore", err)
	}
	if code, _ := status(err); code != 0 {
		t.Errorf("a stored document that does not parse answered %d, the client's fault", code)
	}
	if _, err = search(ctx, evidencegen.SearchEvidenceParams{RepositoryKey: key}); err != nil {
		t.Errorf("a search that opens no document: %v", err)
	}
	files.stored[kept] = content

	// The read by subject takes the same include.
	r := chi.NewRouter()
	api.RegisterRoutes(r)
	for target, want := range map[string]int{
		"?include=predicates,signatures": http.StatusOK, "?include=attachments": http.StatusBadRequest,
	} {
		req := httptest.NewRequest(http.MethodGet, subjectPrefix+"libs-local/org/app.jar"+target, nil)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req.WithContext(ctx))
		if rec.Code != want || want == http.StatusOK &&
			(strings.Count(rec.Body.String(), `"predicate":{"big":`+bigNumber) != 3 || strings.Count(rec.Body.String(), `"sig":"+/++AQ=="`) != 3) {
			t.Errorf("GET by subject%s: %d %s", target, rec.Code, rec.Body)
		}
	}
}

// TestUnitByIDRoute: a read by id answers the record with the members
// include asks for, and one 404 for any id the caller is not shown.
func TestUnitByIDRoute(t *testing.T) {
	api, _, ctx, ids := searchWorld(t, 2)
	get := func(ctx context.Context, id string, p evidencegen.GetEvidenceByIdParams) (evidencegen.EvidenceView, error) {
		t.Helper()
		res, err := api.GetEvidenceById(ctx, evidencegen.GetEvidenceByIdRequestObject{Id: id, Params: p})
		if err != nil {
			return evidencegen.EvidenceView{}, err
		}
		return evidencegen.EvidenceView(res.(evidencegen.GetEvidenceById200JSONResponse)), nil //nolint:forcetypeassert // the one success response
	}
	v, err := get(ctx, ids[1], evidencegen.GetEvidenceByIdParams{})
	if err != nil || *v.Id != ids[1] || *v.Path != "org/app.jar" || v.Predicate != nil || v.Signatures != nil {
		t.Fatalf("by id: %+v, %v", v, err)
	}
	v, err = get(ctx, ids[0], evidencegen.GetEvidenceByIdParams{
		Include: httpkit.PtrTo("predicates,signatures"), IncludeRevoked: httpkit.PtrTo(true),
	})
	if err != nil || *v.Id != ids[0] || v.Predicate == nil || (*v.Predicate)["big"] != json.Number(bigNumber) ||
		v.Signatures == nil || len(*v.Signatures) != 1 || *(*v.Signatures)[0].Sig != "+/++AQ==" {
		t.Errorf("by id with the document: %+v, %v", v, err)
	}
	res, err := api.GetEvidenceById(ctx, evidencegen.GetEvidenceByIdRequestObject{Id: ids[0]})
	rec := httptest.NewRecorder()
	if err != nil || res.VisitGetEvidenceByIdResponse(rec) != nil || rec.Code != http.StatusOK ||
		!strings.Contains(rec.Body.String(), `"id":"`+ids[0]+`"`) || strings.Contains(rec.Body.String(), "predicate\"") {
		t.Errorf("the written record: %d %s, %v", rec.Code, rec.Body, err)
	}

	unknown := strings.Repeat("0", 64)
	_, err = get(ctx, unknown, evidencegen.GetEvidenceByIdParams{})
	if code, text := status(err); code != http.StatusNotFound || text != "evidence not found: "+unknown {
		t.Errorf("an unknown id: %v", err)
	}
	_, err = get(ctx, strings.Repeat("0", 65), evidencegen.GetEvidenceByIdParams{})
	if code, text := status(err); code != http.StatusBadRequest || text != "an evidence id has at most 64 characters" {
		t.Errorf("an id too long: %v", err)
	}
	_, err = get(ctx, ids[0], evidencegen.GetEvidenceByIdParams{Include: httpkit.PtrTo("everything")})
	if code, text := status(err); code != http.StatusBadRequest || text != "include takes predicates and signatures" {
		t.Errorf("an unknown include: %v", err)
	}
	if _, err = get(t.Context(), ids[0], evidencegen.GetEvidenceByIdParams{}); !errors.Is(err, kernel.ErrUnauthenticated) {
		t.Errorf("no caller: %v", err)
	}
}

// documents is a reader that answers Documents alone.
type documents struct {
	evidenceapi.Reader
	docs map[string]evidenceapi.Document
	err  error
}

func (d documents) Documents(context.Context, []string) (map[string]evidenceapi.Document, error) {
	return d.docs, d.err
}

// TestUnitSearchWithoutAService: a module built without evidence files
// answers 501 for both reads before it looks at the request, and a
// document the reader cannot give, or gives broken, fails the read.
func TestUnitSearchWithoutAService(t *testing.T) {
	var bare EvidenceAPI
	if _, err := bare.SearchEvidence(t.Context(), evidencegen.SearchEvidenceRequestObject{}); !errors.Is(err, apierror.ErrNotImplemented) {
		t.Errorf("search without a service: %v", err)
	}
	_, err := bare.GetEvidenceById(t.Context(), evidencegen.GetEvidenceByIdRequestObject{
		Id: "x", Params: evidencegen.GetEvidenceByIdParams{Include: httpkit.PtrTo("everything")},
	})
	if !errors.Is(err, apierror.ErrNotImplemented) {
		t.Errorf("by id without a service: %v", err)
	}

	found := []evidenceapi.Evidence{{ID: "a"}}
	failing := errors.New("the files are away")
	api := EvidenceAPI{Service: &service.Service{Reader: documents{err: failing}}}
	if _, err := api.views(t.Context(), found, included{signatures: true}); !errors.Is(err, failing) {
		t.Errorf("a failing document read: %v", err)
	}
	if views, err := api.views(t.Context(), found, included{}); err != nil || len(views) != 1 {
		t.Errorf("no include reads no document: %v, %v", views, err)
	}
	api.Service.Reader = documents{docs: map[string]evidenceapi.Document{"a": {Predicate: []byte("[")}}}
	if _, err := api.views(t.Context(), found, included{predicates: true}); err == nil || !strings.Contains(err.Error(), "evidence a: stored predicate") {
		t.Errorf("a predicate that is no object: %v", err)
	}
	if views, err := api.views(t.Context(), found, included{signatures: true}); err != nil || views[0].Signatures == nil || len(*views[0].Signatures) != 0 {
		t.Errorf("a document without signatures: %v, %v; want an empty list", views, err)
	}
}

// TestUnitKeepsSearchQuery: only the search's GET has its raw query kept.
func TestUnitKeepsSearchQuery(t *testing.T) {
	for _, c := range []struct {
		method, target string
		want           bool
	}{
		{http.MethodGet, "/evidence/api/v1/evidence-search?repository_key=a", true},
		{http.MethodGet, "/evidence/api/v1/evidence-search", true},
		{http.MethodPost, "/evidence/api/v1/evidence-search", false},
		{http.MethodGet, "/evidence/api/v1/evidence-search/", false},
		{http.MethodGet, "/evidence/api/v1/evidence-by-id/a", false},
	} {
		if got := KeepsSearchQuery(httptest.NewRequest(c.method, c.target, nil)); got != c.want {
			t.Errorf("KeepsSearchQuery(%s %s) = %t", c.method, c.target, got)
		}
	}
}
