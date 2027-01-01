package evidencehttp

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/api/accessapitest"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	evinmem "github.com/weaveplatform/artifactweave/internal/evidence/adapters/inmem"
	evidenceapi "github.com/weaveplatform/artifactweave/internal/evidence/api"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/authority"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/reader"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/service"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/platform/tx/memtx"
)

const subjectContent = "content"

// serviceClock is the time of every write subjectAPI's service makes.
var serviceClock = time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)

func hexSHA(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

// oneFile is evidence files over a repository that holds one file,
// org/app.jar, and whatever evidence files are put.
type oneFile struct {
	artifactsapi.EvidenceFiles
	stored     map[string][]byte
	properties map[string]map[string][]string
	// entities are the placeholders stored, by path.
	entities map[string]artifactsapi.EvidenceSubject
}

func (f *oneFile) Subject(_ context.Context, repository, p string) (artifactsapi.EvidenceSubject, error) {
	if s, ok := f.entities[p]; ok {
		return s, nil
	}
	if p != "org/app.jar" {
		return artifactsapi.EvidenceSubject{}, fmt.Errorf("%s: %w", p, kernel.ErrNotFound)
	}
	return artifactsapi.EvidenceSubject{
		Repository: repository, Class: repo.Local, Path: p, SHA256: hexSHA(subjectContent), Size: int64(len(subjectContent)),
	}, nil
}

func (f *oneFile) PutEntity(_ context.Context, repository, entityType, id string) (artifactsapi.EvidenceSubject, error) {
	p := artifactsapi.EntityPlaceholder(entityType, id)
	if f.entities == nil {
		f.entities = map[string]artifactsapi.EvidenceSubject{}
	}
	f.entities[p] = artifactsapi.EvidenceSubject{Repository: repository, Class: repo.Local, Path: p, SHA256: hexSHA(id), Size: int64(len(id))}
	return f.entities[p], nil
}

// Locate is Subject: the repository is local.
func (f *oneFile) Locate(ctx context.Context, repository, p string) (artifactsapi.EvidenceSubject, error) {
	return f.Subject(ctx, repository, p)
}

func (f *oneFile) CurrentDigests(_ context.Context, _ string, paths []string) (map[string]string, error) {
	out := map[string]string{}
	for _, p := range paths {
		if p == "org/app.jar" {
			out[p] = hexSHA(subjectContent)
		}
		if s, ok := f.entities[p]; ok {
			out[p] = s.SHA256
		}
	}
	return out, nil
}

func (f *oneFile) LockSubject(ctx context.Context, repository, p string) (artifactsapi.EvidenceSubject, error) {
	return f.Subject(ctx, repository, p)
}

func (f *oneFile) Put(_ context.Context, file artifactsapi.EvidenceFile) error {
	f.stored[file.Path] = file.Content
	return nil
}

// SetProperties keeps the last properties set on each file.
func (f *oneFile) SetProperties(_ context.Context, _, p string, set map[string][]string) error {
	if f.properties == nil {
		f.properties = map[string]map[string][]string{}
	}
	f.properties[p] = set
	return nil
}

func (f *oneFile) Open(_ context.Context, _, p string) (io.ReadCloser, error) {
	content, ok := f.stored[p]
	if !ok {
		return nil, fmt.Errorf("%s: %w", p, kernel.ErrNotFound)
	}
	return io.NopCloser(bytes.NewReader(content)), nil
}

// localRepos answers libs-local, a local generic repository, and nothing
// else.
type localRepos struct{}

func (localRepos) Get(_ context.Context, key string) (repo.Config, error) {
	if key != "libs-local" {
		return repo.Config{}, fmt.Errorf("repository %s: %w", key, kernel.ErrNotFound)
	}
	return repo.Config{Key: key, Class: repo.Local, PackageType: repo.Generic}, nil
}

func (r localRepos) ProjectRepository(ctx context.Context, key string) (artifactsapi.ProjectRepository, error) {
	c, err := r.Get(ctx, key)
	return artifactsapi.ProjectRepository{Key: c.Key, Class: c.Class}, err
}

// subjectAPI is the module's API over a service on one file, and admin,
// the context of the administrator who calls it.
func subjectAPI(t *testing.T) (api EvidenceAPI, files *oneFile, admin func(context.Context) context.Context) {
	t.Helper()
	st := evinmem.New(memtx.New())
	files = &oneFile{stored: map[string][]byte{}}
	decider := &accessapitest.Decider{Admin: true}
	auth := authority.Authority{
		Authenticator: &accessapitest.Authenticator{},
		Authorizer: &accessapitest.Authorizer{DecideFunc: func(context.Context, accessapi.Subject, bool) (accessapi.Decider, error) {
			return decider, nil
		}},
		Projects: &accessapitest.Projects{},
	}
	api = EvidenceAPI{Service: &service.Service{
		Store: st, Files: files, Repositories: localRepos{}, Authority: auth,
		Reader: reader.Reader{Store: st, Repositories: localRepos{}, Authority: auth, Files: files},
		Now:    func() time.Time { return serviceClock },
	}}
	admin = func(ctx context.Context) context.Context {
		ctx = accessapi.WithCaller(ctx, kernel.Principal{Name: "admin", Admin: true}, decider)
		return httpkit.WithProfileRules(ctx, []httpkit.ProfileRule{
			{Match: func(string) bool { return true }, Profile: apierror.ProfileEvidence},
		})
	}
	return api, files, admin
}

// subjectRouter is the module's routes over subjectAPI, whose caller is
// put in each request's context as the router's middleware does.
func subjectRouter(t *testing.T) (http.Handler, *oneFile) {
	t.Helper()
	api, files, admin := subjectAPI(t)
	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			next.ServeHTTP(w, req.WithContext(admin(req.Context())))
		})
	})
	api.RegisterRoutes(r)
	return r, files
}

// envelopeBody is an envelope, signed by no known key, about the file.
func envelopeBody() string {
	statement := `{"_type":"https://in-toto.io/Statement/v1","subject":[{"digest":{"sha256":"` + hexSHA(subjectContent) +
		`"}}],"predicateType":"https://slsa.dev/provenance/v1","predicate":{},"stage":"dev"}`
	return `{"payload":"` + base64.StdEncoding.EncodeToString([]byte(statement)) +
		`","payloadType":"application/vnd.in-toto+json","signatures":[{"keyid":"ci-key","sig":"c2ln"}]}`
}

// failingBody fails every read.
type failingBody struct{}

func (failingBody) Read([]byte) (int, error) { return 0, errors.New("the connection broke") }

// TestUnitSubjectRoutes: a create answers 201 with the record's view, the
// read by subject lists it, and both spellings of the path, escaped into
// one segment and plain, name the same file.
func TestUnitSubjectRoutes(t *testing.T) {
	h, files := subjectRouter(t)
	body := envelopeBody()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, subjectPrefix+"libs-local%2Forg%2Fapp.jar?providerId=ci", strings.NewReader(body)))
	if rec.Code != http.StatusCreated || rec.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("create: %d %s", rec.Code, rec.Body)
	}
	var created map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	folder := ".evidence/" + hexSHA("org/app.jar") + "/" + hexSHA(subjectContent)
	name := "slsa-provenance-1772366400000-" + hexSHA(body)[:8] + ".json"
	want := map[string]any{
		"id":                 hexSHA("libs-local:" + folder + "/" + name),
		"name":               name,
		"uri":                "libs-local/" + folder + "/" + name,
		"sha256":             hexSHA(body),
		"repository":         "libs-local",
		"path":               "org/app.jar",
		"subject":            map[string]any{"name": "", "version": ""},
		"predicate_type":     "https://slsa.dev/provenance/v1",
		"predicate_slug":     "slsa-provenance",
		"predicate_category": "Workflow",
		"provider_id":        "ci",
		"stage":              "dev",
		"created_at":         "2026-03-01T12:00:00Z",
		"created_by":         "admin",
		"attachments":        []any{},
		"signing_key":        map[string]any{"alias": "ci-key"},
		"verified":           false,
		"system_evidence":    false,
	}
	if got, wanted := fmt.Sprint(created), fmt.Sprint(want); got != wanted {
		t.Errorf("created view\n%s, want\n%s", got, wanted)
	}
	if string(files.stored[folder+"/"+name]) != body {
		t.Errorf("stored document %q, want the request's bytes", files.stored[folder+"/"+name])
	}

	for _, target := range []string{
		subjectPrefix + "libs-local/org/app.jar",
		subjectPrefix + "libs-local%2Forg%2Fapp.jar",
		subjectPrefix + "libs-local/org/app.jar/?include_revoked=true&predicate_categories=Workflow,%20Other,",
	} {
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
		var listed struct {
			Evidence []map[string]any `json:"evidence"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &listed); err != nil || rec.Code != http.StatusOK ||
			len(listed.Evidence) != 1 || fmt.Sprint(listed.Evidence[0]) != fmt.Sprint(want) {
			t.Errorf("GET %s: %d %s, want the created record alone", target, rec.Code, rec.Body)
		}
	}
	// None is an empty list, never a missing member.
	for _, target := range []string{
		subjectPrefix + "libs-local/none.bin",
		subjectPrefix + "libs-local/org/app.jar?predicate_categories=Other",
	} {
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
		if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"evidence":[]}` {
			t.Errorf("GET %s: %d %s, want an empty list", target, rec.Code, rec.Body)
		}
	}
}

// TestUnitSubjectRouteRefusals: a path that is no key and path, a query
// value that is no boolean, a body past the limit, declared or not, and a
// body that cannot be read are refused before the service is asked; the
// service's refusal is answered as it is.
func TestUnitSubjectRouteRefusals(t *testing.T) {
	h, files := subjectRouter(t)
	do := func(method, target string, body io.Reader) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(method, target, body))
		return rec
	}
	message := func(rec *httptest.ResponseRecorder) string {
		var doc struct {
			Errors []struct {
				Message string `json:"message"`
			} `json:"errors"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil || len(doc.Errors) != 1 {
			t.Errorf("error body %s", rec.Body)
			return ""
		}
		return doc.Errors[0].Message
	}
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		for _, target := range []string{"libs-local", "libs-local/", "libs-local%2F", "%2Forg", "libs-local//"} {
			rec := do(method, subjectPrefix+target, strings.NewReader(envelopeBody()))
			if rec.Code != http.StatusBadRequest || message(rec) != "the path is not a repository key and a path" {
				t.Errorf("%s %s: %d %s, want 400", method, target, rec.Code, rec.Body)
			}
		}
	}
	rec := do(http.MethodGet, subjectPrefix+"libs-local/org/app.jar?include_revoked=maybe", nil)
	if rec.Code != http.StatusBadRequest || message(rec) != "include_revoked is not a boolean" {
		t.Errorf("a query value that is no boolean: %d %s", rec.Code, rec.Body)
	}
	rec = do(http.MethodGet, subjectPrefix+"nowhere/org/app.jar", nil)
	if rec.Code != http.StatusNotFound || message(rec) != "Repository nowhere not found" {
		t.Errorf("read in an unknown repository: %d %s", rec.Code, rec.Body)
	}
	rec = do(http.MethodPost, subjectPrefix+"libs-local/org/app.jar", strings.NewReader("{"))
	if rec.Code != http.StatusBadRequest || message(rec) != "the request body is not a JSON object" {
		t.Errorf("a malformed body: %d %s", rec.Code, rec.Body)
	}

	tooLarge := "request body exceeds " + fmt.Sprint(FileSizeLimitMB<<20) + " bytes"
	// Declared: refused before a byte is read.
	declared := httptest.NewRequest(http.MethodPost, subjectPrefix+"libs-local/org/app.jar", failingBody{})
	declared.ContentLength = maxBody + 1
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, declared)
	if rec.Code != http.StatusRequestEntityTooLarge || message(rec) != tooLarge {
		t.Errorf("a declared length past the limit: %d %s", rec.Code, rec.Body)
	}
	// Undeclared: the read stops one byte past the limit.
	chunked := httptest.NewRequest(http.MethodPost, subjectPrefix+"libs-local/org/app.jar",
		io.LimitReader(zeroes{}, maxBody+1))
	chunked.ContentLength = -1
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, chunked)
	if rec.Code != http.StatusRequestEntityTooLarge || message(rec) != tooLarge {
		t.Errorf("an undeclared body past the limit: %d %s", rec.Code, rec.Body)
	}
	broken := httptest.NewRequest(http.MethodPost, subjectPrefix+"libs-local/org/app.jar", failingBody{})
	broken.ContentLength = -1
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, broken)
	if rec.Code != http.StatusInternalServerError {
		t.Errorf("a body that cannot be read: %d %s, want 500", rec.Code, rec.Body)
	}
	if len(files.stored) != 0 {
		t.Errorf("the refusals stored %d files", len(files.stored))
	}

	// Without evidence files both operations answer 501 and read nothing.
	bare := chi.NewRouter()
	EvidenceAPI{}.RegisterRoutes(bare)
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		for _, target := range []string{"libs-local/org/app.jar", "libs-local%2Forg%2Fapp.jar"} {
			rec := httptest.NewRecorder()
			bare.ServeHTTP(rec, httptest.NewRequest(method, subjectPrefix+target, failingBody{}))
			if rec.Code != http.StatusNotImplemented {
				t.Errorf("%s %s without evidence files: %d %s, want 501", method, target, rec.Code, rec.Body)
			}
		}
	}
}

// zeroes is an endless body.
type zeroes struct{}

func (zeroes) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

// TestUnitEvidenceView: a record with an attachment and a verified verdict,
// as the API returns it.
func TestUnitEvidenceView(t *testing.T) {
	at := time.Date(2026, 3, 1, 12, 0, 0, 0, time.FixedZone("east", 3600))
	got, err := json.Marshal(view(evidenceapi.Evidence{
		ID: "id", Name: "doc.json", Path: ".evidence/a/b/doc.json", SHA256: "d0c",
		Subject:   evidenceapi.Subject{Repository: "libs-local", Path: "org/app.jar"},
		CreatedAt: at,
		Attachments: []evidenceapi.Attachment{{
			Name: "scan.pdf", SHA256: "a77", Type: "application/pdf", Path: ".evidence/a/b/attachments/x-scan.pdf",
		}},
		Verdict: evidenceapi.Verdict{Signature: evidenceapi.SignatureValid, KeyAlias: "signer", KeyFingerprint: "fp"},
	}))
	if err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{
		`"attachments":[{"download_path":"libs-local/.evidence/a/b/attachments/x-scan.pdf","name":"scan.pdf","sha256":"a77","type":"application/pdf"}]`,
		`"created_at":"2026-03-01T11:00:00Z"`,
		`"signing_key":{"alias":"signer"}`,
		`"uri":"libs-local/.evidence/a/b/doc.json"`,
		`"verified":true`,
	} {
		if !strings.Contains(string(got), part) {
			t.Errorf("view %s lacks %s", got, part)
		}
	}
	if strings.Contains(string(got), "revoked") {
		t.Errorf("view %s names a revocation of evidence that is not revoked", got)
	}
}
