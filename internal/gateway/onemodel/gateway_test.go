package onemodel_test

import (
	"bytes"
	"context"
	"crypto"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	evidenceapi "github.com/weaveplatform/artifactweave/internal/evidence/api"
	"github.com/weaveplatform/artifactweave/internal/gateway/onemodel"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/middleware"
	releasesapi "github.com/weaveplatform/artifactweave/internal/releases/api"
)

const graphQL = "/onemodel/api/v1/graphql"

// errFault stands for a failure of the server, whose text no client reads.
var errFault = errors.New("dial tcp 10.0.0.7: refused")

// fakeReader answers with its records whatever the query, and keeps what
// it was asked. err fails the reads of records, lateErr those that follow
// a page, the count and the documents; a panicking one panics.
type fakeReader struct {
	records   []evidenceapi.Evidence
	next      string
	err       error
	lateErr   error
	panicking bool

	mu        sync.Mutex
	searches  []evidenceapi.Query
	pages     []kernel.Page
	counts    []evidenceapi.Query
	documents [][]string
	subjects  [][]evidenceapi.SubjectRef
	batches   []evidenceapi.Query
	ids       []string
	revoked   []bool
}

func (f *fakeReader) ByID(_ context.Context, id string, includeRevoked bool) (evidenceapi.Evidence, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.panicking {
		panic(errFault)
	}
	f.ids, f.revoked = append(f.ids, id), append(f.revoked, includeRevoked)
	if f.err != nil {
		return evidenceapi.Evidence{}, f.err
	}
	for _, r := range f.records {
		if r.ID == id {
			return r, nil
		}
	}
	return evidenceapi.Evidence{}, fmt.Errorf("evidence %s: %w", id, kernel.ErrNotFound)
}

func (f *fakeReader) Search(_ context.Context, q evidenceapi.Query, p kernel.Page) ([]evidenceapi.Match, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.searches, f.pages = append(f.searches, q), append(f.pages, p)
	if f.err != nil {
		return nil, "", f.err
	}
	var out []evidenceapi.Match
	for _, r := range f.records {
		out = append(out, evidenceapi.Match{Evidence: r, Cursor: "after-" + r.ID})
	}
	return out, f.next, nil
}

func (f *fakeReader) Count(_ context.Context, q evidenceapi.Query) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.counts = append(f.counts, q)
	return len(f.records), f.lateErr
}

// BySubjects gives each subject the records about it, whatever the query.
func (f *fakeReader) BySubjects(
	_ context.Context, subjects []evidenceapi.SubjectRef, q evidenceapi.Query,
) (map[evidenceapi.SubjectRef][]evidenceapi.Evidence, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.subjects, f.batches = append(f.subjects, subjects), append(f.batches, q)
	if f.err != nil {
		return nil, f.err
	}
	out := map[evidenceapi.SubjectRef][]evidenceapi.Evidence{}
	for _, r := range f.records {
		s := evidenceapi.SubjectRef{Repository: r.Subject.Repository, Path: r.Subject.Path, SHA256: r.Subject.SHA256}
		if slices.Contains(subjects, s) {
			out[s] = append(out[s], r)
		}
	}
	return out, nil
}

func (f *fakeReader) Documents(_ context.Context, ids []string) (map[string]evidenceapi.Document, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.documents = append(f.documents, ids)
	out := map[string]evidenceapi.Document{}
	for _, id := range ids {
		if id != "gone" {
			out[id] = evidenceapi.Document{Predicate: json.RawMessage(`{"id": "` + id + `", "n": 12345678901234567890}`)}
		}
	}
	return out, f.lateErr
}

// fakeKeys holds trusted keys by alias and keeps the aliases asked for.
type fakeKeys struct {
	keys  map[string]accessapi.TrustedKey
	err   error
	mu    sync.Mutex
	asked []string
}

func (f *fakeKeys) ByAlias(_ context.Context, alias string) (accessapi.TrustedKey, crypto.PublicKey, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked = append(f.asked, alias)
	if f.err != nil {
		return accessapi.TrustedKey{}, nil, f.err
	}
	k, ok := f.keys[alias]
	if !ok {
		return accessapi.TrustedKey{}, nil, kernel.ErrNotFound
	}
	return k, nil, nil
}

// served is the gateway behind the profile the router gives its path and
// the access log, which log receives.
func served(reader evidenceapi.Reader, keys onemodel.PublicKeys, log io.Writer) http.Handler {
	return servedWith(reader, keys, nil, log)
}

// servedWith is served on a server that has versions.
func servedWith(
	reader evidenceapi.Reader, keys onemodel.PublicKeys, versions releasesapi.VersionReader, log io.Writer,
) http.Handler {
	g := onemodel.New(reader, keys, versions)
	profiles := httpkit.ErrorProfiles([]httpkit.ProfileRule{
		{Match: func(string) bool { return true }, Profile: apierror.ProfileOneModel},
	})
	access := middleware.AccessLog(slog.New(slog.NewTextHandler(log, nil)), func(p string) string { return p })
	return profiles(access(http.HandlerFunc(g.QuerySupergraph)))
}

// post sends body as a signed-in user.
func post(h http.Handler, body io.Reader) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, graphQL, body)
	r = r.WithContext(kernel.WithPrincipal(r.Context(), kernel.Principal{Name: "alice"}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	return rec
}

// ask sends query with variables and returns the answer, which must be a
// 200 of JSON.
func ask(t *testing.T, h http.Handler, query string, variables map[string]any) map[string]any {
	t.Helper()
	body, err := json.Marshal(map[string]any{"query": query, "variables": variables})
	if err != nil {
		t.Fatal(err)
	}
	rec := post(h, bytes.NewReader(body))
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("%s: %d %q %s, want 200 of JSON", query, rec.Code, rec.Header().Get("Content-Type"), rec.Body)
	}
	return object(t, rec.Body.String())
}

// object decodes a JSON object, with its numbers as written.
func object(t *testing.T, body string) map[string]any {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(body))
	dec.UseNumber()
	var out map[string]any
	if err := dec.Decode(&out); err != nil {
		t.Fatalf("%v: %s", err, body)
	}
	return out
}

// answers fails unless the query's whole answer is the JSON object want.
func answers(t *testing.T, h http.Handler, query, want string) {
	t.Helper()
	if got := ask(t, h, query, nil); !reflect.DeepEqual(got, object(t, want)) {
		text, _ := json.Marshal(got)
		t.Errorf("%s\nanswered %s\nwant     %s", query, text, want)
	}
}

// hex is a digest made of one hexadecimal digit.
func hex(digit string) string { return strings.Repeat(digit, 64) }

// fullRecord has a value in every field the schema shows.
func fullRecord() evidenceapi.Evidence {
	return evidenceapi.Evidence{
		ID: "e1", Name: "slsa.json", Path: ".evidence/a/b/slsa.json", SHA256: hex("d"),
		Subject: evidenceapi.Subject{
			Type: evidenceapi.SubjectEntity, Repository: "libs", Path: "com/acme/app.jar", SHA256: hex("a"),
			Project: "proj", Application: "shop", EntityType: "sbom", EntityID: "42",
		},
		PredicateType: "https://slsa.dev/provenance/v1", PredicateSlug: "slsa-provenance", PredicateCategory: "Workflow",
		ProviderID: "ci", Stage: "dev", CreatedAt: time.Date(2026, 2, 3, 4, 5, 6, 7_891_000, time.FixedZone("", 3600)), CreatedBy: "bob",
		Attachments: []evidenceapi.Attachment{
			{Name: "report.txt", SHA256: hex("c"), Type: "text/plain", Path: ".evidence/a/b/report.txt"},
			{Name: "raw", SHA256: hex("e"), Path: ".evidence/a/b/raw"},
		},
		Verdict:   evidenceapi.Verdict{Signature: evidenceapi.SignatureValid, KeyAlias: "signer", KeyFingerprint: "f1"},
		RevokedAt: time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC), RevokedBy: "rita",
	}
}

const allFields = `evidenceId downloadPath name sha256 repositoryKey path predicateCategory predicateType predicateSlug predicate createdAt createdBy
	verified systemEvidence signingKey { alias publicKey } providerId stageName attachments { name sha256 type downloadPath }
	revoked revocation { revokedAt revokedBy }
	subject { fullPath repositoryKey projectKey applicationKey path name sha256 entityType entityId }`

// TestUnitEvidenceFields: every field of a record is answered in the form
// research 46 gives it, a Date in milliseconds of UTC and the predicate's
// numbers as signed; a value the record does not hold is null, except the
// path of a subject at the repository's root, which is empty.
func TestUnitEvidenceFields(t *testing.T) {
	bare := evidenceapi.Evidence{ID: "gone", Subject: evidenceapi.Subject{Repository: "libs", Path: "app.jar"}}
	reader := &fakeReader{records: []evidenceapi.Evidence{fullRecord(), bare}}
	keys := &fakeKeys{keys: map[string]accessapi.TrustedKey{"signer": {PublicKey: "PEM", Fingerprint: "f1"}}}
	h := served(reader, keys, io.Discard)
	answers(t, h, `{ evidence { getEvidenceById(id: "e1", includeRevoked: true) { `+allFields+` } } }`,
		`{"data":{"evidence":{"getEvidenceById":{
		"evidenceId":"e1","downloadPath":"libs/.evidence/a/b/slsa.json","name":"slsa.json","sha256":"`+hex("d")+`",
		"repositoryKey":"libs","path":"com/acme/app.jar",
		"predicateCategory":"Workflow","predicateType":"https://slsa.dev/provenance/v1","predicateSlug":"slsa-provenance",
		"predicate":{"id":"e1","n":12345678901234567890},"createdAt":"2026-02-03T03:05:06.007Z","createdBy":"bob",
		"verified":true,"systemEvidence":false,"signingKey":{"alias":"signer","publicKey":"PEM"},"providerId":"ci","stageName":"dev",
		"attachments":[{"name":"report.txt","sha256":"`+hex("c")+`","type":"text/plain","downloadPath":"libs/.evidence/a/b/report.txt"},
			{"name":"raw","sha256":"`+hex("e")+`","type":null,"downloadPath":"libs/.evidence/a/b/raw"}],
		"revoked":true,"revocation":{"revokedAt":"2026-03-04T05:06:07.000Z","revokedBy":"rita"},
		"subject":{"fullPath":"libs/com/acme/app.jar","repositoryKey":"libs","projectKey":"proj","applicationKey":"shop",
			"path":"com/acme","name":"app.jar","sha256":"`+hex("a")+`","entityType":"sbom","entityId":"42"}}}}}`)
	answers(t, h, `{ evidence { getEvidenceById(id: "gone") { `+allFields+` } } }`,
		`{"data":{"evidence":{"getEvidenceById":{
		"evidenceId":"gone","downloadPath":"libs/","name":null,"sha256":null,"repositoryKey":"libs","path":"app.jar","predicateCategory":null,"predicateType":null,
		"predicateSlug":null,"predicate":null,"createdAt":null,"createdBy":null,"verified":false,"systemEvidence":false,
		"signingKey":null,"providerId":null,"stageName":null,"attachments":[],"revoked":false,"revocation":null,
		"subject":{"fullPath":"libs/app.jar","repositoryKey":"libs","projectKey":null,"applicationKey":null,
			"path":"","name":"app.jar","sha256":null,"entityType":null,"entityId":null}}}}}`)
	if want := []bool{true, false}; !reflect.DeepEqual(reader.revoked, want) {
		t.Errorf("read with includeRevoked %v, want %v", reader.revoked, want)
	}
}

// TestUnitSigningKey: publicKey is the trusted key under the alias, and
// null when there is none, when another key than the one that verified the
// evidence is there now and when the server has no trusted keys. The alias
// is answered in every case.
func TestUnitSigningKey(t *testing.T) {
	keys := map[string]accessapi.TrustedKey{"signer": {PublicKey: "PEM", Fingerprint: "f1"}}
	for _, c := range []struct {
		name, alias, fingerprint, want string
		keys                           onemodel.PublicKeys
	}{
		{"the key that verified it", "signer", "f1", `"PEM"`, &fakeKeys{keys: keys}},
		{"a key that did not verify it", "signer", "", `"PEM"`, &fakeKeys{keys: keys}},
		{"another key under the alias", "signer", "f0", "null", &fakeKeys{keys: keys}},
		{"an unknown alias", "other", "", "null", &fakeKeys{keys: keys}},
		{"no trusted keys", "signer", "f1", "null", nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			reader := &fakeReader{records: []evidenceapi.Evidence{
				{ID: "e1", Verdict: evidenceapi.Verdict{KeyAlias: c.alias, KeyFingerprint: c.fingerprint}},
			}}
			answers(t, served(reader, c.keys, io.Discard), `{ evidence { getEvidenceById(id: "e1") { signingKey { alias publicKey } } } }`,
				`{"data":{"evidence":{"getEvidenceById":{"signingKey":{"alias":"`+c.alias+`","publicKey":`+c.want+`}}}}}`)
		})
	}
}

// TestUnitGraphQLRequest: a request that is not executed is answered in
// the /onemodel envelope, and reads nothing: 400 for a body that is not a
// JSON object with a string query, 401 without a user and for the
// anonymous one, 408 and 413 for a body too slow or too large, and 501 on
// a server without the evidence module.
func TestUnitGraphQLRequest(t *testing.T) {
	const (
		query     = `{"query":"{ evidence { getEvidenceById(id: \"e1\") { name } } }"}`
		malformed = `{"code":"Bad Request","message":"the request body must be a JSON object with a string query"}`
		large     = `{"code":"Request Entity Too Large","message":"request body exceeds 1048576 bytes"}`
	)
	alice := kernel.Principal{Name: "alice"}
	for _, c := range []struct {
		name   string
		body   io.Reader
		caller *kernel.Principal
		status int
		want   string
	}{
		{"an empty body", strings.NewReader(""), &alice, 400, malformed},
		{"an array", strings.NewReader("[" + query + "]"), &alice, 400, malformed},
		{"null", strings.NewReader("null"), &alice, 400, malformed},
		{"no query", strings.NewReader(`{"variables":{}}`), &alice, 400, malformed},
		{"a null query", strings.NewReader(`{"query":null}`), &alice, 400, malformed},
		{"a query that is no string", strings.NewReader(`{"query":{}}`), &alice, 400, malformed},
		{"variables that are no object", strings.NewReader(`{"query":"{evidence{__typename}}","variables":1}`), &alice, 400, malformed},
		{"text after the object", strings.NewReader(query + query), &alice, 400, malformed},
		{
			"a body that breaks off", io.MultiReader(strings.NewReader("{"), iotest.ErrReader(io.ErrUnexpectedEOF)), &alice, 400,
			`{"code":"Bad Request","message":"the request body could not be read"}`,
		},
		{
			"a body that is too slow", iotest.ErrReader(&httpkit.BodyTimeoutError{After: time.Second}), &alice, 408,
			`{"code":"Request Timeout","message":"request body was not received within 1s"}`,
		},
		{"a body declared too large", strings.NewReader(strings.Repeat(" ", 1<<20) + query), &alice, 413, large},
		{"a body found too large", io.MultiReader(strings.NewReader(strings.Repeat(" ", 1<<20) + query)), &alice, 413, large},
		{"no user", strings.NewReader(query), nil, 401, ""},
		{"the anonymous user", strings.NewReader(query), &kernel.Principal{Name: "anonymous", Anonymous: true}, 401, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			reader := &fakeReader{}
			r := httptest.NewRequest(http.MethodPost, graphQL, c.body)
			if c.caller != nil {
				r = r.WithContext(kernel.WithPrincipal(r.Context(), *c.caller))
			}
			rec := httptest.NewRecorder()
			served(reader, nil, io.Discard).ServeHTTP(rec, r)
			got := object(t, rec.Body.String())
			if rec.Code != c.status || len(got) != 2 || got["code"] != http.StatusText(c.status) || got["message"] == "" {
				t.Errorf("%d %s, want %d and its text as the code", rec.Code, rec.Body, c.status)
			}
			if c.want != "" && strings.TrimSpace(rec.Body.String()) != c.want {
				t.Errorf("body %s, want %s", rec.Body, c.want)
			}
			if len(reader.ids) != 0 {
				t.Errorf("read %v", reader.ids)
			}
		})
	}
	if rec := post(served(nil, nil, io.Discard), strings.NewReader(query)); rec.Code != http.StatusNotImplemented {
		t.Errorf("without the evidence module: %d %s, want 501", rec.Code, rec.Body)
	}
	// A client that has gone is written nothing.
	t.Run("a cancelled request", func(t *testing.T) {
		defer func() {
			if got := recover(); got != http.ErrAbortHandler { //nolint:errorlint // recover gives the value itself
				t.Errorf("recovered %v, want http.ErrAbortHandler", got)
			}
		}()
		ctx, cancel := context.WithCancel(kernel.WithPrincipal(t.Context(), alice))
		cancel()
		served(&fakeReader{}, nil, io.Discard).ServeHTTP(httptest.NewRecorder(),
			httptest.NewRequest(http.MethodPost, graphQL, strings.NewReader(query)).WithContext(ctx))
	})
}

// refusedSearch is the whole answer to `{ evidence { searchEvidence(...`
// refused with message.
func refusedSearch(message string) string {
	return `{"errors":[{"message":"` + message + `","path":["evidence","searchEvidence"],"locations":[{"line":1,"column":14}],` +
		`"extensions":{"serviceName":"jfevd","code":"DOWNSTREAM_SERVICE_ERROR"}}],"data":null}`
}

// TestUnitGraphQLErrors: the errors clients match on. An unknown field's
// message is exactly 7.x's, also when the library would suggest another
// name; a search without a repository is the captured body; and each error
// of the Reader that the caller caused has its text and the one code.
func TestUnitGraphQLErrors(t *testing.T) {
	h := served(&fakeReader{records: []evidenceapi.Evidence{fullRecord()}}, nil, io.Discard)
	for _, field := range []string{"nosuch", "verifed"} {
		answers(t, h, `{ evidence { getEvidenceById(id: "e1") { `+field+` } } }`,
			`{"errors":[{"message":"Cannot query field \"`+field+`\" on type \"Evidence\".","locations":[{"line":1,"column":42}]}]}`)
	}
	answers(t, h, `{ evidence { searchEvidence(where: { hasSubjectWith: { path: "a" } }) { totalCount } } }`,
		refusedSearch("repositoryKey must be provided for an artifact subject"))
	// Anything else that is not GraphQL the schema takes is an error of
	// the library's, and still an answer.
	for _, query := range []string{"", "{", "mutation { x }", "{ evidence }", `query A { evidence { __typename } } query B { evidence { __typename } }`} {
		got := ask(t, h, query, nil)
		if list, _ := got["errors"].([]any); len(list) == 0 || got["data"] != nil {
			t.Errorf("%q answered %v, want errors and no data", query, got)
		}
	}

	for _, c := range []struct {
		err     error
		message string
	}{
		{kernel.ErrInvalidCursor, "after is not a cursor of this list"},
		{kernel.ErrForbidden, "access denied"},
		{evidenceapi.ErrSubjectNotFound, "subject not found"},
	} {
		h := served(&fakeReader{err: fmt.Errorf("read: %w", c.err)}, nil, io.Discard)
		const extensions = `"extensions":{"serviceName":"jfevd","code":"DOWNSTREAM_SERVICE_ERROR"}`
		answers(t, h, `{ evidence { searchEvidence(where: { hasSubjectWith: { repositoryKey: "r" } }, after: "x") { totalCount } } }`,
			`{"errors":[{"message":"`+c.message+`","path":["evidence","searchEvidence"],"locations":[{"line":1,"column":14}],`+extensions+`}],"data":null}`)
		answers(
			t,
			h,
			`{ evidence { getEvidence(repositoryKey: "r", path: "p", name: "n") { name } } }`,
			`{"errors":[{"message":"`+c.message+`","path":["evidence","getEvidence"],"locations":[{"line":1,"column":14}],`+extensions+`}],"data":{"evidence":{"getEvidence":null}}}`,
		)
	}
}

// TestUnitGraphQLFault: a resolver's fault and its panic answer "internal
// error" with no code, and the cause is in the access log alone, once
// however many records it failed.
func TestUnitGraphQLFault(t *testing.T) {
	many := []evidenceapi.Evidence{
		{ID: "e1", Verdict: evidenceapi.Verdict{KeyAlias: "signer"}},
		{ID: "e2", Verdict: evidenceapi.Verdict{KeyAlias: "signer"}},
	}
	const search = `{ evidence { searchEvidence(where: { hasSubjectWith: { repositoryKey: "r" } }) { `
	for _, c := range []struct {
		name, query string
		reader      *fakeReader
		keys        *fakeKeys
		errors      int
	}{
		{"a read by id", `{ evidence { getEvidenceById(id: "e1") { name } } }`, &fakeReader{err: errFault}, &fakeKeys{}, 1},
		{"a panic", `{ evidence { getEvidenceById(id: "e1") { name } } }`, &fakeReader{panicking: true}, &fakeKeys{}, 1},
		{"a search", search + `totalCount } } }`, &fakeReader{err: errFault}, &fakeKeys{}, 1},
		{"a count", search + `totalCount } } }`, &fakeReader{records: many, lateErr: errFault}, &fakeKeys{}, 1},
		{"a page's keys", search + `edges { node { signingKey { publicKey } } } } } }`, &fakeReader{records: many}, &fakeKeys{err: errFault}, 2},
		{"a batch of subjects", bundleQuery(`artifactsConnection(where: { hasEvidence: true }) { totalCount }`), &fakeReader{err: errFault}, &fakeKeys{}, 1},
		{"a page's documents", search + `edges { node { predicate } } } } }`, &fakeReader{records: many, lateErr: errFault}, &fakeKeys{}, 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			var log bytes.Buffer
			got := ask(t, servedWith(c.reader, c.keys, manyArtifacts(1), &log), c.query, nil)
			list, _ := got["errors"].([]any)
			if len(list) != c.errors {
				t.Fatalf("answered %v, want %d errors", got, c.errors)
			}
			for _, entry := range list {
				e, _ := entry.(map[string]any)
				if e["message"] != "internal error" || !reflect.DeepEqual(e["extensions"], map[string]any{"serviceName": "jfevd"}) ||
					e["path"] == nil || e["locations"] == nil {
					t.Errorf("error %v, want internal error with its place and no code", e)
				}
			}
			if text, _ := json.Marshal(got); strings.Contains(string(text), "10.0.0.7") {
				t.Errorf("the answer names the cause: %s", text)
			}
			if n := strings.Count(log.String(), errFault.Error()); n != 1 || !strings.Contains(log.String(), "level=ERROR") {
				t.Errorf("the log names the cause %d times, want once at ERROR: %s", n, log.String())
			}
		})
	}
}
