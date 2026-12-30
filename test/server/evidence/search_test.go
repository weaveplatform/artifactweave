package evidence_test

import (
	"cmp"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/pkgindex"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem"
	"github.com/weaveplatform/artifactweave/internal/evidence"
	evidenceapi "github.com/weaveplatform/artifactweave/internal/evidence/api"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/test/server/support"
	"github.com/weaveplatform/artifactweave/test/server/support/harness"
)

const (
	searchPath = base + "/evidence-search"
	byIDPath   = base + "/evidence-by-id/"
	// secretPath is a file bob, who reads org/**, may not read.
	secretPath    = "closed/secret.bin"
	secretContent = "a secret"
	notFound      = "evidence not found: "
)

// statementAbout is an in-toto statement about content with the SHA-256
// digest, with the predicate type and predicate given.
func statementAbout(digest, predicateType, predicate string) []byte {
	return []byte(`{"_type":"https://in-toto.io/Statement/v1","subject":[{"digest":{"sha256":"` + digest +
		`"}}],"predicateType":"` + predicateType + `","predicate":` + predicate + `}`)
}

// about posts, as the administrator, an envelope the trusted key signed
// about the file at p of libs-local, which holds content, and returns the
// new record's id.
func (w *fileWorld) about(p, content, extra string) string {
	w.t.Helper()
	id, _ := w.created("admin", "libs-local/"+p, w.signed(content, extra))["id"].(string)
	if id == "" {
		w.t.Fatalf("the create about %s returned no id", p)
	}
	return id
}

func (w *fileWorld) evidenceStore() port.EvidenceStore {
	w.t.Helper()
	recs, ok := w.store.(evidence.Store)
	if !ok {
		w.t.Fatal("the composite store is not the evidence module's store")
	}
	return recs.EvidenceRecords()
}

// insert stores a record as it is, for the cases that need a creation
// time, a verdict or a number of records no request can give.
func (w *fileWorld) insert(e evidenceapi.Evidence) {
	w.t.Helper()
	if err := w.evidenceStore().Create(w.t.Context(), e); err != nil {
		w.t.Fatal(err)
	}
}

// revoke revokes the record over REST, as the administrator.
func (w *fileWorld) revoke(id string) {
	w.t.Helper()
	w.must(w.send(http.MethodDelete, w.selector(id), "admin", ""), http.StatusNoContent)
}

// subjectOf is the subject of a record about the file at p of libs-local
// while it holds content.
func subjectOf(p, content string) evidenceapi.Subject {
	return evidenceapi.Subject{Type: evidenceapi.SubjectArtifact, Repository: "libs-local", Path: p, SHA256: sha256Hex(content)}
}

// newestFirst is the ids of records in a search's default order: newest
// first, then by id.
func newestFirst(records []evidenceapi.Evidence) []string {
	records = slices.Clone(records)
	slices.SortFunc(records, func(a, b evidenceapi.Evidence) int {
		return cmp.Or(b.CreatedAt.Compare(a.CreatedAt), cmp.Compare(a.ID, b.ID))
	})
	out := make([]string, len(records))
	for i, e := range records {
		out[i] = e.ID
	}
	return out
}

// idsIn is the ids of a response's evidence list, in its order.
func idsIn(t *testing.T, list []any) []string {
	t.Helper()
	out := []string{}
	for _, entry := range list {
		record, _ := entry.(map[string]any)
		id, ok := record["id"].(string)
		if !ok {
			t.Fatalf("an entry of the list has no id: %v", entry)
		}
		out = append(out, id)
	}
	return out
}

// searched is what a search with query answers user: the evidence list
// and the Link header. The answer must hold the list and nothing else, so
// no total tells a caller how much they were not shown.
func (w *fileWorld) searched(user, query string) ([]any, string) {
	w.t.Helper()
	return w.page(user, searchPath+"?"+query)
}

func (w *fileWorld) page(user, target string) ([]any, string) {
	w.t.Helper()
	rec := w.must(w.send(http.MethodGet, target, user, ""), http.StatusOK)
	doc := decoded(w.t, rec)
	list, ok := doc["evidence"].([]any)
	if !ok || len(doc) != 1 {
		w.t.Fatalf("GET %s: %s, want an evidence list alone", target, rec.Body)
	}
	return list, rec.Header().Get("Link")
}

// walk searches with query as user and follows each Link header to the
// last page, returning the ids of each page.
func (w *fileWorld) walk(user, query string) [][]string {
	w.t.Helper()
	target := searchPath + "?" + query
	var pages [][]string
	for range 200 {
		list, link := w.page(user, target)
		pages = append(pages, idsIn(w.t, list))
		if link == "" {
			return pages
		}
		next, framed := strings.CutPrefix(link, "<")
		next, ends := strings.CutSuffix(next, `>; rel="next"`)
		if !framed || !ends || !strings.HasPrefix(next, searchPath+"?") {
			w.t.Fatalf("Link %q, want <%s?...>; rel=\"next\"", link, searchPath)
		}
		target = next
	}
	w.t.Fatal("the pages do not end")
	return nil
}

// byID reads the record with id as user; query is the request's query
// string, without the question mark.
func (w *fileWorld) byID(user, id, query string) *httptest.ResponseRecorder {
	w.t.Helper()
	target := byIDPath + id
	if query != "" {
		target += "?" + query
	}
	return w.send(http.MethodGet, target, user, "")
}

// readers is the evidence module's published reader over the world's
// store and blobs, built from the parts app builds it from, for the reads
// REST does not offer and GraphQL will: an order, a time bound, a count
// and the documents of many records.
type readers struct {
	evidenceapi.Reader
	t   *testing.T
	kit *accesstest.Kit
}

func (w *fileWorld) readers() readers {
	w.t.Helper()
	recs, ok := w.store.(evidence.Store)
	if !ok {
		w.t.Fatal("the composite store is not the evidence module's store")
	}
	kit := accesstest.Over(w.t, w.store, accesstest.WithProjectRepositories(support.ProjectRepositories(w.store)))
	files := artifacts.EvidenceFilesOver(w.store, w.blobs, ecosystem.For, kit.API().Keys)
	m, err := evidence.New(evidence.Deps{
		Store: recs, Access: kit.API(), Repositories: support.Repositories(w.store), Files: files,
		Packages: pkgindex.NewReader(w.store, ecosystem.For),
		Leads:    artifacts.LeadFilesOver(w.store, w.blobs, ecosystem.For),
		Builds:   artifacts.BuildSubjectsOver(w.store, files),
	})
	if err != nil {
		w.t.Fatal(err)
	}
	return readers{Reader: m.API().Reader, t: w.t, kit: kit}
}

// as is the context of a request by user: the principal the password
// authenticates, with its permissions evaluated now.
func (r readers) as(user string) context.Context {
	r.t.Helper()
	p, err := r.kit.API().Authenticator.Basic(r.t.Context(), user, "pw")
	if err != nil {
		r.t.Fatal(err)
	}
	ctx, err := r.kit.Authorize(r.t.Context(), p, false)
	if err != nil {
		r.t.Fatal(err)
	}
	return ctx
}

// all is every match of q for the caller, read in pages of size.
func (r readers) all(ctx context.Context, q evidenceapi.Query, size int) []evidenceapi.Match {
	r.t.Helper()
	var out []evidenceapi.Match
	p := kernel.Page{Limit: size}
	for range 500 {
		page, next, err := r.Search(ctx, q, p)
		if err != nil {
			r.t.Fatalf("search %+v: %v", q, err)
		}
		if len(page) > size || next != "" && (len(page) != size || next != page[len(page)-1].Cursor) {
			r.t.Fatalf("a page of %d with the next cursor %q, asked for %d: want full pages that end at their last match's cursor", len(page), next, size)
		}
		out = append(out, page...)
		if next == "" {
			return out
		}
		p.After = next
	}
	r.t.Fatal("the pages do not end")
	return nil
}

func matchIDs(matches []evidenceapi.Match) []string {
	out := make([]string, len(matches))
	for i, m := range matches {
		out[i] = m.Evidence.ID
	}
	return out
}

// only is the ids of order that are among keep, in order's order.
func only(order []string, keep ...string) []string {
	out := []string{}
	for _, id := range order {
		if slices.Contains(keep, id) {
			out = append(out, id)
		}
	}
	return out
}

// TestAccEvidenceSearchFilters: a search lists a repository's evidence,
// narrowed by the subject's folder, its file name and its digest, each
// alone and together; a folder matches the files directly in it and the
// root has two spellings; revoked evidence shows only when asked for; a
// repository without evidence of its own answers an empty list; the
// captured refusals are exact; and both time bounds of the read contract
// include the instant they name.
func TestAccEvidenceSearchFilters(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newFileWorld(t, st)
		const (
			sibling   = "org/app/1.0/other.jar"
			elsewhere = "org/app-1.0.jar"
			below     = "org/app/1.0/deep/app-1.0.jar"
			top       = "top.bin"
		)
		w.put("libs-local/"+sibling, "a sibling")
		// The same name and the same content in another folder.
		w.put("libs-local/"+elsewhere, appContent)
		w.put("libs-local/"+below, "below")
		w.put("libs-local/"+top, "at the root")

		app := w.about(appPath+"?providerId=ci", appContent, `,"stage":"dev"`)
		old := w.about(appPath, appContent, `,"stage":"old"`)
		w.revoke(old)
		sib := w.about(sibling, "a sibling", "")
		other := w.about(elsewhere, appContent, "")
		deep := w.about(below, "below", "")
		root := w.about(top, "at the root", "")
		// Signed under an alias no trusted key has: stored, unverified.
		payload := statementAbout(sha256Hex("a sibling"), "https://example.test/approval/v1", `{"approved":true}`)
		unsigned, _ := w.created("alice", "libs-local/"+sibling, envelopeOf(payload, "", w.sign(payload, "nobody")))["id"].(string)

		order := newestFirst(w.records())
		if len(order) != 7 {
			t.Fatalf("%d stored records, want 7", len(order))
		}
		digest := sha256Hex(appContent)
		const libs = "repository_key=libs-local"
		for _, c := range []struct {
			query string
			want  []string
		}{
			{libs, []string{app, sib, other, deep, root, unsigned}},
			{libs + "&include_revoked=false", []string{app, sib, other, deep, root, unsigned}},
			{libs + "&include_revoked=true", []string{app, old, sib, other, deep, root, unsigned}},
			{libs + "&path=org/app/1.0", []string{app, sib, unsigned}},
			{libs + "&path=/org/app/1.0/", []string{app, sib, unsigned}},
			{libs + "&path=org%2Fapp%2F1.0", []string{app, sib, unsigned}},
			{libs + "&path=org/app/1.0&include_revoked=true", []string{app, old, sib, unsigned}},
			// A folder that holds only a folder, and the start of a name.
			{libs + "&path=org/app", nil},
			{libs + "&path=org/ap", nil},
			{libs + "&path=org", []string{other}},
			{libs + "&path=", []string{root}},
			{libs + "&path=.", []string{root}},
			{libs + "&path=/", []string{root}},
			{libs + "&name=app-1.0.jar", []string{app, other, deep}},
			{libs + "&name=app-1.0.jar&include_revoked=true", []string{app, old, other, deep}},
			{libs + "&name=other.jar", []string{sib, unsigned}},
			{libs + "&name=other", nil},
			{libs + "&path=org&name=app-1.0.jar", []string{other}},
			{libs + "&name=app-1.0.jar&path=org/app/1.0/deep", []string{deep}},
			{libs + "&path=org&name=other.jar", nil},
			{libs + "&sha256=" + digest, []string{app, other}},
			{libs + "&sha256=" + strings.ToUpper(digest), []string{app, other}},
			{libs + "&sha256=" + digest + "&path=org", []string{other}},
			{libs + "&sha256=" + digest + "&name=app-1.0.jar&path=org/app/1.0&include_revoked=true", []string{app, old}},
			{libs + "&sha256=" + sha256Hex("nothing"), nil},
			{libs + "&limit=0", []string{app, sib, other, deep, root, unsigned}},
			{libs + "&limit=1000000", []string{app, sib, other, deep, root, unsigned}},
			{libs + "&offset=6", nil},
			// A repository that does not exist, and the classes that hold
			// no evidence of their own.
			{"repository_key=nowhere", nil},
			{"repository_key=virt", nil},
			{"repository_key=up", nil},
			{"repository_key=fed-local", nil},
			{"repository_key=virt&path=org/app/1.0&name=app-1.0.jar", nil},
		} {
			list, link := w.searched("admin", c.query)
			if got, want := idsIn(t, list), only(order, c.want...); !slices.Equal(got, want) || link != "" {
				t.Errorf("search %s: %v, Link %q; want %v and no Link", c.query, got, link, want)
			}
		}
		// The whole body of an empty answer, as captured.
		rec := w.must(w.send(http.MethodGet, searchPath+"?repository_key=nowhere", "admin", ""), http.StatusOK)
		if strings.TrimSpace(rec.Body.String()) != `{"evidence":[]}` || rec.Header().Get("Content-Type") != "application/json" {
			t.Errorf("an unknown repository: %s %q", rec.Body, rec.Header().Get("Content-Type"))
		}

		// limit and offset cut the same list, and the Link header names
		// the next page only while there is one.
		visible := only(order, app, sib, other, deep, root, unsigned)
		for _, c := range []struct {
			query string
			want  []string
			next  string
		}{
			{libs + "&limit=4", visible[:4], "<" + searchPath + "?" + libs + "&limit=4&offset=4>; rel=\"next\""},
			{libs + "&limit=4&offset=4", visible[4:], ""},
			{libs + "&offset=1&limit=2", visible[1:3], "<" + searchPath + "?" + libs + "&offset=3&limit=2>; rel=\"next\""},
			{libs + "&limit=6", visible, ""},
			{libs + "&offset=5", visible[5:], ""},
			{
				libs + "&name=app-1.0.jar&limit=1&include=predicates", only(order, app, other, deep)[:1],
				"<" + searchPath + "?" + libs + "&name=app-1.0.jar&limit=1&include=predicates&offset=1>; rel=\"next\"",
			},
		} {
			list, link := w.searched("admin", c.query)
			if got := idsIn(t, list); !slices.Equal(got, c.want) || link != c.next {
				t.Errorf("search %s: %v, Link %q; want %v, Link %q", c.query, got, link, c.want, c.next)
			}
		}

		for _, c := range []struct {
			name, target, text string
		}{
			{"no repository", searchPath, "repoKey is empty"},
			{"an empty repository", searchPath + "?repository_key=", "repoKey is empty"},
			{"no repository, with a path", searchPath + "?path=org&name=app-1.0.jar", "repoKey is empty"},
			{"a negative limit", searchPath + "?" + libs + "&limit=-1", "limit and offset cannot be negative"},
			{"a negative offset", searchPath + "?" + libs + "&offset=-1", "limit and offset cannot be negative"},
			{"a limit that is no number", searchPath + "?" + libs + "&limit=ten", ""},
			{"an offset that is no number", searchPath + "?" + libs + "&offset=1.5", ""},
			{"an empty limit", searchPath + "?" + libs + "&limit=", ""},
			{"an include_revoked that is no boolean", searchPath + "?" + libs + "&include_revoked=maybe", ""},
			{"an unknown include", searchPath + "?" + libs + "&include=predicates,attachments", "include takes predicates and signatures"},
			{"an id of 65 characters", byIDPath + strings.Repeat("a", 65), "an evidence id has at most 64 characters"},
			{"an unknown include by id", byIDPath + app + "?include=everything", "include takes predicates and signatures"},
			{"an include_revoked that is no boolean, by id", byIDPath + app + "?include_revoked=maybe", ""},
		} {
			refused(t, c.name, w.send(http.MethodGet, c.target, "admin", ""), http.StatusBadRequest, c.text)
		}
		refused(t, "a search without credentials", w.send(http.MethodGet, searchPath+"?"+libs, "", ""), http.StatusUnauthorized, "")
		refused(t, "a read by id without credentials", w.send(http.MethodGet, byIDPath+app, "", ""), http.StatusUnauthorized, "")

		// The filters of the read contract that the search does not offer,
		// asked of the module's reader as the GraphQL gateway will.
		r := w.readers()
		admin := r.as("admin")
		at := func(id string) time.Time { return w.record(id).CreatedAt }
		verified, not := true, false
		folder := "org/app/1.0"
		for _, c := range []struct {
			name string
			q    evidenceapi.Query
			want []string
		}{
			{"every repository", evidenceapi.Query{}, []string{app, sib, other, deep, root, unsigned}},
			{"from a record's instant", evidenceapi.Query{CreatedAfter: at(other)}, only(order[:slices.Index(order, other)+1], app, sib, other, deep, root, unsigned)},
			{"to a record's instant", evidenceapi.Query{CreatedBefore: at(other)}, only(order[slices.Index(order, other):], app, sib, other, deep, root, unsigned)},
			{"one instant", evidenceapi.Query{CreatedAfter: at(other), CreatedBefore: at(other)}, []string{other}},
			{"just after it", evidenceapi.Query{CreatedAfter: at(other).Add(time.Microsecond), CreatedBefore: at(other).Add(time.Microsecond)}, nil},
			{"just before it", evidenceapi.Query{CreatedAfter: at(other).Add(-time.Microsecond), CreatedBefore: at(other).Add(-time.Microsecond)}, nil},
			{"a revoked record's instant", evidenceapi.Query{CreatedAfter: at(old), CreatedBefore: at(old), IncludeRevoked: true}, []string{old}},
			{"verified", evidenceapi.Query{Verified: &verified}, []string{app, sib, other, deep, root}},
			{"unverified", evidenceapi.Query{Verified: &not}, []string{unsigned}},
			{"a predicate type", evidenceapi.Query{PredicateType: "https://example.test/approval/v1"}, []string{unsigned}},
			{"a predicate slug", evidenceapi.Query{PredicateSlug: "slsa-provenance"}, []string{app, sib, other, deep, root}},
			{"a category", evidenceapi.Query{PredicateCategories: []string{"Workflow"}}, []string{app, sib, other, deep, root}},
			{"a creator", evidenceapi.Query{CreatedBy: "alice"}, []string{unsigned}},
			{"a provider", evidenceapi.Query{ProviderID: "ci"}, []string{app}},
			{"a stage", evidenceapi.Query{Stage: "dev"}, []string{app}},
			{"a revoked record's stage", evidenceapi.Query{Stage: "old"}, nil},
			{"a document's name", evidenceapi.Query{DocumentName: w.record(deep).Name}, []string{deep}},
			{"a folder and a creator", evidenceapi.Query{Repository: "libs-local", Folder: &folder, CreatedBy: "admin"}, []string{app, sib}},
			// None of the records is about an entity (TestAccEntityQuery).
			{"an entity type", evidenceapi.Query{EntityType: "service"}, nil},
			{"a project", evidenceapi.Query{Project: "proj"}, nil},
			{"an application", evidenceapi.Query{Application: "shop"}, nil},
		} {
			for _, size := range []int{1, 100} {
				if got, want := matchIDs(r.all(admin, c.q, size)), only(order, c.want...); !slices.Equal(got, want) {
					t.Errorf("%s, pages of %d: %v, want %v", c.name, size, got, want)
				}
			}
			if n, err := r.Count(admin, c.q); err != nil || n != len(c.want) {
				t.Errorf("%s: Count = %d, %v; want %d", c.name, n, err, len(c.want))
			}
		}
	})
}

// TestAccEvidenceSearchPagesByPermission: a caller who may read the
// subjects of some records pages through exactly those, in order, with
// every page but the last full, whatever lies between them: here seven
// records the caller may not read between each three it may, more than a
// page holds. Nothing in an answer counts what was passed over.
func TestAccEvidenceSearchPagesByPermission(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newFileWorld(t, st)
		const open = "org/open.bin"
		w.put("libs-local/"+open, "open")
		w.put("libs-local/"+secretPath, secretContent)
		var readable, every []string
		// Newest first is p40 ... p01.
		for n := 40; n >= 1; n-- {
			id := fmt.Sprintf("p%02d", n)
			subject := subjectOf(secretPath, secretContent)
			if n%10 < 3 {
				subject = subjectOf(open, "open")
				readable = append(readable, id)
			}
			every = append(every, id)
			w.insert(evidenceapi.Evidence{ID: id, Subject: subject, CreatedAt: time.Unix(int64(n)*60, 0)})
		}
		if len(readable) != 12 {
			t.Fatalf("%d readable records, want 12", len(readable))
		}
		const libs = "repository_key=libs-local"
		for _, size := range []int{1, 3, 5, 12, 13} {
			pages := w.walk("bob", fmt.Sprintf("%s&limit=%d", libs, size))
			if got := slices.Concat(pages...); !slices.Equal(got, readable) {
				t.Errorf("bob, pages of %d: %v, want %v", size, got, readable)
			}
			// Twelve records: no page is short but the last, and a full
			// last page is not followed by an empty one.
			if want := (12 + size - 1) / size; len(pages) != want {
				t.Errorf("bob, pages of %d: %d pages, want %d", size, len(pages), want)
			}
			for i, page := range pages[:len(pages)-1] {
				if len(page) != size {
					t.Errorf("bob, pages of %d: page %d holds %d", size, i, len(page))
				}
			}
		}
		for offset := 0; offset <= 14; offset++ {
			list, link := w.searched("bob", fmt.Sprintf("%s&limit=2&offset=%d", libs, offset))
			want := readable[min(offset, 12):min(offset+2, 12)]
			if got := idsIn(t, list); !slices.Equal(got, want) || (link != "") != (offset+2 < 12) {
				t.Errorf("bob, offset %d: %v, Link %q; want %v", offset, got, link, want)
			}
		}
		if pages := w.walk("admin", libs+"&limit=7"); !slices.Equal(slices.Concat(pages...), every) || len(pages) != 6 {
			t.Errorf("the administrator's pages: %v", pages)
		}
		if list, link := w.searched("bob", libs); !slices.Equal(idsIn(t, list), readable) || link != "" {
			t.Errorf("bob's default page: %v, Link %q", idsIn(t, list), link)
		}
		// carol reads nothing, and learns nothing.
		rec := w.must(w.send(http.MethodGet, searchPath+"?"+libs+"&limit=1", "carol", ""), http.StatusOK)
		if strings.TrimSpace(rec.Body.String()) != `{"evidence":[]}` || rec.Header().Get("Link") != "" {
			t.Errorf("carol's search: %s, Link %q", rec.Body, rec.Header().Get("Link"))
		}

		r := w.readers()
		for user, want := range map[string]int{"bob": 12, "alice": 12, "admin": 40, "carol": 0} {
			if n, err := r.Count(r.as(user), evidenceapi.Query{Repository: "libs-local"}); err != nil || n != want {
				t.Errorf("%s counts %d, %v; want %d", user, n, err, want)
			}
		}
	})
}

// TestAccEvidenceByIDHidesTheReason: an id that names no record, a record
// whose subject the caller may not read, a revoked record not asked for
// and a record about content its subject no longer holds answer the same
// 404 with the same message, so the answer tells none of them apart.
func TestAccEvidenceByIDHidesTheReason(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newFileWorld(t, st)
		w.put("libs-local/"+secretPath, secretContent)
		w.put("libs-local/org/old.jar", "the first build")
		shown := w.about(appPath, appContent, "")
		closed := w.about(secretPath, secretContent, "")
		revoked := w.about(appPath, appContent, `,"stage":"old"`)
		w.revoke(revoked)
		overwritten := w.about("org/old.jar", "the first build", "")
		w.put("libs-local/org/old.jar", "the second build")
		unknown := strings.Repeat("0", 64)

		type ask struct{ user, id, query string }
		hidden := map[string]ask{
			"unknown":                           {"bob", unknown, ""},
			"unknown, with revoked":             {"bob", unknown, "include_revoked=true"},
			"unreadable":                        {"bob", closed, ""},
			"unreadable, with revoked":          {"bob", closed, "include_revoked=true"},
			"unreadable, with its document":     {"bob", closed, "include=predicates,signatures"},
			"revoked":                           {"bob", revoked, ""},
			"revoked, to the administrator":     {"admin", revoked, "include_revoked=false"},
			"overwritten":                       {"bob", overwritten, ""},
			"overwritten, with revoked":         {"bob", overwritten, "include_revoked=true"},
			"overwritten, to the administrator": {"admin", overwritten, "include_revoked=true"},
			"readable by others":                {"carol", shown, ""},
			"a build's reader asks":             {"dave", shown, ""},
		}
		var bodies []string
		for name, a := range hidden {
			rec := w.byID(a.user, a.id, a.query)
			refused(t, name, rec, http.StatusNotFound, notFound+a.id)
			bodies = append(bodies, strings.ReplaceAll(rec.Body.String(), a.id, "<id>")+" "+rec.Header().Get("Content-Type"))
		}
		slices.Sort(bodies)
		if bodies = slices.Compact(bodies); len(bodies) != 1 {
			t.Errorf("the hidden ids answer %d different bodies: %q", len(bodies), bodies)
		}

		for name, a := range map[string]ask{
			"readable":                             {"bob", shown, ""},
			"readable, with revoked":               {"bob", shown, "include_revoked=true"},
			"revoked, asked for":                   {"bob", revoked, "include_revoked=true"},
			"unreadable to bob, the administrator": {"admin", closed, ""},
		} {
			rec := w.byID(a.user, a.id, a.query)
			if rec.Code != http.StatusOK || decoded(t, rec)["id"] != a.id {
				t.Errorf("%s: %d %s, want the record", name, rec.Code, rec.Body)
			}
		}
	})
}

// TestAccEvidenceByIDSubjectNames: a read by id names the subject, a
// build by the name and number its document's path encodes and a
// package's file by the one version the package index links it to; a file
// of no package keeps both empty, and every list leaves them empty.
func TestAccEvidenceByIDSubjectNames(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newFileWorld(t, st)
		pypi := repo.Config{Key: "pypi-local", Class: repo.Local, PackageType: repo.PyPI}
		if err := st.Repos().Create(t.Context(), *repo.Defaults(&pypi)); err != nil {
			t.Fatal(err)
		}
		const sdistPath = "p23pkg/1.0.0/p23pkg-1.0.0.tar.gz"
		sdist := support.TarGz(t, map[string]string{
			"p23pkg-1.0.0/PKG-INFO": "Metadata-Version: 2.1\nName: p23pkg\nVersion: 1.0.0\n",
		})
		w.put("pypi-local/"+sdistPath, sdist)
		w.must(support.Do(t, w.h, http.MethodPut, buildsPath, map[string]string{
			"Authorization": support.Basic("admin", "pw")["Authorization"],
			"Content-Type":  "application/vnd.org.jfrog.artifactory+json",
		}, `{"name":"app","number":"1","started":"2026-01-02T03:04:05.000+0000"}`), http.StatusNoContent)
		var document, digest string
		for _, line := range w.tree(accessapi.BuildInfoRepository) {
			if p, sum, file := strings.Cut(line, " "); file && strings.HasPrefix(p, "app/") {
				document, digest = p, sum
			}
		}
		if document == "" {
			t.Fatalf("the build published no document: %q", w.tree(accessapi.BuildInfoRepository))
		}
		payload := statementFor(digest, "")

		idOf := func(got map[string]any) string {
			t.Helper()
			id, _ := got["id"].(string)
			return id
		}
		ofPackage := idOf(w.created("admin", "pypi-local/"+sdistPath, w.signed(sdist, "")))
		ofBuild := idOf(w.created("dave", accessapi.BuildInfoRepository+"/"+document, envelopeOf(payload, "", w.sign(payload, "signer"))))
		ofFile := w.about(appPath, appContent, "")

		empty := map[string]any{"name": "", "version": ""}
		for _, c := range []struct {
			name, user, id string
			subject        map[string]any
			lists          []string
		}{
			{"a package's file", "admin", ofPackage, map[string]any{"name": "p23pkg", "version": "1.0.0"}, []string{
				searchPath + "?repository_key=pypi-local", searchPath + "?repository_key=pypi-local&name=p23pkg-1.0.0.tar.gz&path=p23pkg/1.0.0",
				subjectBase + "pypi-local/" + sdistPath,
			}},
			{"a build's document", "dave", ofBuild, map[string]any{"name": "app", "version": "1"}, []string{
				searchPath + "?repository_key=" + accessapi.BuildInfoRepository, subjectBase + accessapi.BuildInfoRepository + "/" + document,
			}},
			{"a file of no package", "bob", ofFile, empty, []string{
				searchPath + "?repository_key=libs-local", subjectBase + "libs-local/" + appPath,
			}},
		} {
			for _, query := range []string{"", "include_revoked=true", "include=predicates"} {
				rec := w.must(w.byID(c.user, c.id, query), http.StatusOK)
				if got := decoded(t, rec)["subject"]; !reflect.DeepEqual(got, any(c.subject)) {
					t.Errorf("%s by id (%s): subject %v, want %v", c.name, query, got, c.subject)
				}
			}
			for _, target := range c.lists {
				list, _ := w.page(c.user, target)
				if len(list) != 1 || idsIn(t, list)[0] != c.id {
					t.Errorf("%s: GET %s lists %v, want the record alone", c.name, target, list)
					continue
				}
				if got := list[0].(map[string]any)["subject"]; !reflect.DeepEqual(got, any(empty)) { //nolint:forcetypeassert // idsIn checked it
					t.Errorf("%s: GET %s names the subject %v, want it empty", c.name, target, got)
				}
			}
		}
	})
}

// TestAccEvidenceSearchAfterOverwrite: the moment a subject's file holds
// other content, or is deleted, no read returns or counts the evidence of
// the content it held; evidence of the new content shows in its place; and
// the moment the earlier content is back at the path, so is its evidence
// (P23 ruling 62). Nothing waits for an event.
func TestAccEvidenceSearchAfterOverwrite(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newFileWorld(t, st)
		r := w.readers()
		const next = "the next build"
		w.put("libs-local/org/kept.jar", "kept")
		kept := w.about("org/kept.jar", "kept", "")
		first := w.about(appPath, appContent, "")
		known := []string{kept, first}
		query := evidenceapi.Query{Repository: "libs-local", Path: appPath}

		// shown fails unless exactly want, of the records about appPath,
		// are shown by every read, kept beside them.
		shown := func(when string, want ...string) {
			t.Helper()
			for _, user := range []string{"admin", "bob"} {
				list, _ := w.searched(user, "repository_key=libs-local&path=org/app/1.0&include_revoked=true")
				if got := idsIn(t, list); !slices.Equal(slices.Sorted(slices.Values(got)), slices.Sorted(slices.Values(want))) {
					t.Errorf("%s: %s's search lists %v, want %v", when, user, got, want)
				}
				if got := idsIn(t, w.listed(user, "libs-local/"+appPath)); !slices.Equal(slices.Sorted(slices.Values(got)), slices.Sorted(slices.Values(want))) {
					t.Errorf("%s: %s's read by subject lists %v, want %v", when, user, got, want)
				}
				all, _ := w.searched(user, "repository_key=libs-local")
				if got := idsIn(t, all); len(got) != len(want)+1 || !slices.Contains(got, kept) {
					t.Errorf("%s: %s's search of the repository lists %v, want %v and %s", when, user, got, want, kept)
				}
				ctx := r.as(user)
				if got := matchIDs(r.all(ctx, query, 1)); !slices.Equal(slices.Sorted(slices.Values(got)), slices.Sorted(slices.Values(want))) {
					t.Errorf("%s: %s's Search = %v, want %v", when, user, got, want)
				}
				if n, err := r.Count(ctx, query); err != nil || n != len(want) {
					t.Errorf("%s: %s's Count = %d, %v; want %d", when, user, n, err, len(want))
				}
				if n, err := r.Count(ctx, evidenceapi.Query{}); err != nil || n != len(want)+1 {
					t.Errorf("%s: %s's Count of everything = %d, %v; want %d", when, user, n, err, len(want)+1)
				}
				docs, err := r.Documents(ctx, known)
				if err != nil || len(docs) != len(want)+1 {
					t.Errorf("%s: %s's Documents = %d documents, %v; want %d", when, user, len(docs), err, len(want)+1)
				}
				for _, id := range known {
					is := slices.Contains(want, id) || id == kept
					rec := w.byID(user, id, "include_revoked=true")
					_, err := r.ByID(ctx, id, true)
					_, documented := docs[id]
					if is != (rec.Code == http.StatusOK) || !is && rec.Code != http.StatusNotFound ||
						is != (err == nil) || !is && !errors.Is(err, kernel.ErrNotFound) || is != documented {
						t.Errorf("%s: %s reads %s: %d, ByID %v, document %v; want shown %v", when, user, id, rec.Code, err, documented, is)
					}
				}
			}
		}

		shown("at first", first)
		w.put("libs-local/"+appPath, next)
		shown("after the overwrite")
		second := w.about(appPath, next, "")
		known = append(known, second)
		shown("with evidence of the new content", second)
		w.put("libs-local/"+appPath, appContent)
		shown("after the first content returns", first)
		w.put("libs-local/"+appPath, next)
		shown("after the second content returns", second)
		w.must(w.send(http.MethodDelete, "/artifactory/libs-local/"+appPath, "admin", ""), http.StatusNoContent)
		shown("after the file is deleted")
		// Nothing was removed or changed to hide them.
		if got := len(w.records()); got != 3 {
			t.Errorf("%d stored records, want the 3 created", got)
		}
	})
}

// orderLess compares two records as o orders them: the test's own
// statement of the rule, apart from the store's.
func orderLess(o evidenceapi.Order) func(a, b evidenceapi.Evidence) int {
	return func(a, b evidenceapi.Evidence) int {
		var c int
		switch o.Field {
		case "", evidenceapi.OrderCreatedAt:
			c = a.CreatedAt.Compare(b.CreatedAt)
		case evidenceapi.OrderName:
			c = strings.Compare(a.Name, b.Name)
		case evidenceapi.OrderPredicateCategory:
			c = strings.Compare(a.PredicateCategory, b.PredicateCategory)
		case evidenceapi.OrderPredicateType:
			c = strings.Compare(a.PredicateType, b.PredicateType)
		case evidenceapi.OrderVerified:
			c = cmp.Compare(btoi(a.Verdict.Verified()), btoi(b.Verdict.Verified()))
		}
		if !o.Ascending {
			c = -c
		}
		return cmp.Or(c, strings.Compare(a.ID, b.ID))
	}
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

// TestAccEvidenceSearchOrdersAndCursors: in every order and direction the
// reader lists what the caller may read by the order's field and then by
// id, text byte by byte on every database; pages of any size give the
// same list; continuing from any record's cursor returns each later
// record once, over the records the caller is not shown; and a cursor of
// another order is refused.
func TestAccEvidenceSearchOrdersAndCursors(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newFileWorld(t, st)
		w.put("libs-local/"+secretPath, secretContent)
		trusted := evidenceapi.Verdict{Signature: evidenceapi.SignatureValid, KeyAlias: "signer", KeyFingerprint: "fp:01"}
		unknown := evidenceapi.Verdict{Signature: evidenceapi.SignatureUnchecked, KeyAlias: "nobody", Reason: evidenceapi.ReasonUnknownKey}
		var open []evidenceapi.Evidence
		// The names and types differ in case and in punctuation, which a
		// locale's collation orders differently from bytes; times and
		// values repeat, so the id decides often.
		for _, c := range []struct {
			id, name, category, kind string
			verdict                  evidenceapi.Verdict
			minute                   int
			closed                   bool
		}{
			{"k01", "b.json", "Custom", "https://x.invalid/b", unknown, 3, false},
			{"k02", "A.json", "", "https://x.invalid/a", trusted, 1, false},
			{"k03", "a.json", "Audit", "https://X.invalid/a", unknown, 2, false},
			{"k04", "a_b", "audit", "https://x.invalid/a", trusted, 2, false},
			{"k05", "a-b", "Custom", "https://x.invalid/a.b", unknown, 5, false},
			{"k06", "aB", "Workflow", "https://x.invalid/a-b", trusted, 4, false},
			{"k07", "a.json", "Custom", "https://x.invalid/a_b", unknown, 4, false},
			{"k08", "Z.json", "Workflow", "https://x.invalid/aB", trusted, 0, false},
			{"k09", "a.json", "Audit", "https://x.invalid/a", trusted, 2, true},
			{"k10", "M.json", "Custom", "https://x.invalid/a", unknown, 4, true},
			{"k11", "z.json", "Workflow", "https://x.invalid/z", trusted, 9, true},
			{"k12", "", "", "https://x.invalid/", unknown, 0, true},
		} {
			e := evidenceapi.Evidence{
				ID: c.id, Name: c.name, PredicateCategory: c.category, PredicateType: c.kind, Verdict: c.verdict,
				Subject: subjectOf(appPath, appContent), CreatedAt: time.Unix(int64(c.minute)*60, 0).UTC(),
			}
			if c.closed {
				e.Subject = subjectOf(secretPath, secretContent)
			} else {
				open = append(open, e)
			}
			w.insert(e)
		}

		r := w.readers()
		bob, admin := r.as("bob"), r.as("admin")
		ids := func(list []evidenceapi.Evidence) []string {
			out := make([]string, len(list))
			for i, e := range list {
				out[i] = e.ID
			}
			return out
		}
		orders := []evidenceapi.Order{{}}
		for _, field := range []evidenceapi.OrderField{
			evidenceapi.OrderCreatedAt, evidenceapi.OrderName, evidenceapi.OrderPredicateCategory,
			evidenceapi.OrderPredicateType, evidenceapi.OrderVerified,
		} {
			orders = append(orders, evidenceapi.Order{Field: field}, evidenceapi.Order{Field: field, Ascending: true})
		}
		query := func(o evidenceapi.Order) evidenceapi.Query {
			return evidenceapi.Query{Repository: "libs-local", Order: o}
		}

		// The rule spelled out for three orders, so the comparison below
		// is not the only witness.
		for _, c := range []struct {
			order evidenceapi.Order
			want  []string
		}{
			{evidenceapi.Order{}, []string{"k05", "k06", "k07", "k01", "k03", "k04", "k02", "k08"}},
			{evidenceapi.Order{Field: evidenceapi.OrderName, Ascending: true}, []string{"k02", "k08", "k05", "k03", "k07", "k06", "k04", "k01"}},
			{evidenceapi.Order{Field: evidenceapi.OrderPredicateType}, []string{"k01", "k07", "k08", "k05", "k06", "k02", "k04", "k03"}},
		} {
			if got := matchIDs(r.all(bob, query(c.order), 100)); !slices.Equal(got, c.want) {
				t.Errorf("order %+v: %v, want %v", c.order, got, c.want)
			}
		}
		// The search lists in the default order.
		if list, _ := w.searched("bob", "repository_key=libs-local"); !slices.Equal(idsIn(t, list), []string{"k05", "k06", "k07", "k01", "k03", "k04", "k02", "k08"}) {
			t.Errorf("the search's order: %v", idsIn(t, list))
		}

		first := map[evidenceapi.Order]string{}
		for _, o := range orders {
			want := slices.Clone(open)
			slices.SortFunc(want, orderLess(o))
			full := r.all(bob, query(o), 100)
			if !slices.Equal(matchIDs(full), ids(want)) {
				t.Errorf("order %+v: %v, want %v", o, matchIDs(full), ids(want))
				continue
			}
			first[o] = full[0].Cursor
			for _, size := range []int{1, 2, 3, 7, 8} {
				if got := matchIDs(r.all(bob, query(o), size)); !slices.Equal(got, ids(want)) {
					t.Errorf("order %+v, pages of %d: %v, want %v", o, size, got, ids(want))
				}
			}
			for i, m := range full {
				rest, next, err := r.Search(bob, query(o), kernel.Page{After: m.Cursor})
				if err != nil || next != "" || !slices.Equal(matchIDs(rest), ids(want[i+1:])) {
					t.Errorf("order %+v after %s: %v, next %q, %v; want %v", o, m.Evidence.ID, matchIDs(rest), next, err, ids(want[i+1:]))
				}
			}
			// The administrator is shown the other four in their places.
			everyone := r.all(admin, query(o), 5)
			if len(everyone) != 12 || !slices.IsSortedFunc(everyone, func(a, b evidenceapi.Match) int {
				return orderLess(o)(a.Evidence, b.Evidence)
			}) {
				t.Errorf("order %+v, the administrator: %v", o, matchIDs(everyone))
			}
		}
		for _, o := range orders {
			for _, other := range orders {
				cursor, ok := first[other]
				if !ok {
					continue
				}
				// The zero order is created_at, newest first.
				same := o == other || o.Field == "" && other == (evidenceapi.Order{Field: evidenceapi.OrderCreatedAt}) ||
					other.Field == "" && o == (evidenceapi.Order{Field: evidenceapi.OrderCreatedAt})
				_, _, err := r.Search(bob, query(o), kernel.Page{After: cursor})
				if same != (err == nil) || !same && !errors.Is(err, kernel.ErrInvalidCursor) {
					t.Errorf("order %+v continued by a cursor of %+v: %v", o, other, err)
				}
			}
		}
		if _, _, err := r.Search(bob, query(evidenceapi.Order{Field: "id"}), kernel.Page{}); !errors.Is(err, kernel.ErrInvalid) {
			t.Errorf("an order by no field: %v", err)
		}
		if _, _, err := r.Search(bob, query(evidenceapi.Order{}), kernel.Page{After: "%"}); !errors.Is(err, kernel.ErrInvalidCursor) {
			t.Errorf("a cursor that is no cursor: %v", err)
		}
	})
}

// approval is a predicate whose numbers and text a careless round trip
// would change: an integer no float64 holds, a trailing zero, an
// exponent, and characters a JSON encoder may escape.
const (
	approvalType = "https://example.test/approval/v1"
	approval     = `{"approved":true,"count":12345678901234567890,"nested":{"list":[1,2.50,3e2],"text":"<a&b>"}}`
)

// oddSignature is bytes whose base64 differs between the two alphabets
// and needs padding in the standard one.
var oddSignature = []byte{0xfb, 0xff, 0xbe, 0x01}

// approvalEnvelope is an envelope about content whose predicate is
// approval, with two signatures in URL-safe base64 without padding: one
// under an alias no key has, and the trusted key's own.
func (w *fileWorld) approvalEnvelope(content string) (body string, signatures []evidenceapi.Signature) {
	payload := statementAbout(sha256Hex(content), approvalType, approval)
	valid := w.sign(payload, "signer")
	body = `{"payload":"` + base64.StdEncoding.EncodeToString(payload) +
		`","payloadType":"application/vnd.in-toto+json","signatures":[{"keyid":"nobody","sig":"` +
		base64.RawURLEncoding.EncodeToString(oddSignature) + `"},{"keyid":"signer","sig":"` +
		base64.RawURLEncoding.EncodeToString(valid.sig) + `"}]}`
	return body, []evidenceapi.Signature{
		{KeyID: "nobody", Sig: base64.StdEncoding.EncodeToString(oddSignature)},
		{KeyID: "signer", Sig: base64.StdEncoding.EncodeToString(valid.sig)},
	}
}

// TestAccEvidenceByIDDocuments: Documents returns, for each record the
// caller would be shown by id, the predicate byte for byte as uploaded
// and the signatures, equal to the uploaded ones once decoded and written
// in standard base64, a bundle's from the envelope inside it. It leaves
// out the ids the caller is not shown and refuses more than 100; the read
// by id returns the same members.
func TestAccEvidenceByIDDocuments(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newFileWorld(t, st)
		w.put("libs-local/"+secretPath, secretContent)
		body, signatures := w.approvalEnvelope(appContent)
		got := w.created("alice", "libs-local/"+appPath, body)
		envelope, _ := got["id"].(string)
		if got["verified"] != true {
			t.Fatalf("the envelope with the trusted key's signature second: %v, want it verified", got)
		}
		inner := statementAbout(sha256Hex(appContent), slsaType, `{"builder":"ci","n":1}`)
		bundle, _ := w.created("alice", "libs-local/"+appPath, bundleOf(inner, "hinted"))["id"].(string)
		closed := w.about(secretPath, secretContent, "")
		revoked := w.about(appPath, appContent, `,"stage":"old"`)
		w.revoke(revoked)
		unknown := strings.Repeat("0", 64)

		r := w.readers()
		asked := []string{envelope, bundle, closed, revoked, unknown, envelope}
		for user, want := range map[string][]string{
			"bob": {envelope, bundle, revoked}, "alice": {envelope, bundle, revoked},
			"admin": {envelope, bundle, closed, revoked}, "carol": {}, "dave": {},
		} {
			docs, err := r.Documents(r.as(user), asked)
			if err != nil {
				t.Fatalf("%s's Documents: %v", user, err)
			}
			var ids []string
			for id := range docs {
				ids = append(ids, id)
			}
			if !slices.Equal(slices.Sorted(slices.Values(ids)), slices.Sorted(slices.Values(want))) {
				t.Errorf("%s's Documents hold %v, want %v", user, ids, want)
			}
		}
		docs, err := r.Documents(r.as("bob"), asked)
		if err != nil {
			t.Fatal(err)
		}
		if doc := docs[envelope]; string(doc.Predicate) != approval || !slices.Equal(doc.Signatures, signatures) {
			t.Errorf("the envelope's document: %s %+v, want %s %+v", doc.Predicate, doc.Signatures, approval, signatures)
		}
		for i, s := range docs[envelope].Signatures {
			raw, err := base64.StdEncoding.DecodeString(s.Sig)
			sent, _ := base64.StdEncoding.DecodeString(signatures[i].Sig)
			if err != nil || !slices.Equal(raw, sent) {
				t.Errorf("signature %d: %q, %v; want the uploaded bytes in standard base64", i, s.Sig, err)
			}
		}
		if doc := docs[bundle]; string(doc.Predicate) != `{"builder":"ci","n":1}` ||
			!slices.Equal(doc.Signatures, []evidenceapi.Signature{{Sig: "c2ln"}}) {
			t.Errorf("the bundle's document: %s %+v, want its envelope's predicate and one signature", doc.Predicate, doc.Signatures)
		}
		if doc := docs[revoked]; string(doc.Predicate) != `{"builder":"ci"}` || len(doc.Signatures) != 1 || doc.Signatures[0].KeyID != "signer" {
			t.Errorf("the revoked record's document: %s %+v", doc.Predicate, doc.Signatures)
		}

		// One hundred ids, and one more.
		many := slices.Repeat([]string{envelope}, evidenceapi.MaxDocuments)
		if docs, err := r.Documents(r.as("bob"), many); err != nil || len(docs) != 1 {
			t.Errorf("Documents of %d ids: %d documents, %v", len(many), len(docs), err)
		}
		if docs, err := r.Documents(r.as("bob"), append(many, bundle)); !errors.Is(err, kernel.ErrInvalid) || docs != nil {
			t.Errorf("Documents of %d ids: %v, %v; want kernel.ErrInvalid", len(many)+1, docs, err)
		}
		bare := kernel.WithPrincipal(t.Context(), kernel.Principal{Name: "admin", Admin: true})
		if _, err := r.Documents(bare, asked); !errors.Is(err, kernel.ErrForbidden) {
			t.Errorf("Documents without a decider = %v, want forbidden", err)
		}

		// The read by id gives the same members.
		rec := w.must(w.byID("bob", envelope, "include=predicates,signatures"), http.StatusOK)
		record := decoded(t, rec)
		wantSignatures := []any{}
		for _, s := range signatures {
			wantSignatures = append(wantSignatures, map[string]any{"keyid": s.KeyID, "sig": s.Sig})
		}
		if !reflect.DeepEqual(record["signatures"], any(wantSignatures)) {
			t.Errorf("by id: signatures %v, want %v", record["signatures"], wantSignatures)
		}
		// The numbers as the client wrote them.
		if !strings.Contains(rec.Body.String(), `"count":12345678901234567890,"nested":{"list":[1,2.50,3e2],`) {
			t.Errorf("by id: the predicate's numbers changed: %s", rec.Body)
		}
		if nested, _ := record["predicate"].(map[string]any)["nested"].(map[string]any); nested["text"] != "<a&b>" ||
			record["predicate"].(map[string]any)["approved"] != true { //nolint:forcetypeassert // checked on the line
			t.Errorf("by id: predicate %v", record["predicate"])
		}
		rec = w.must(w.byID("bob", bundle, "include=signatures"), http.StatusOK)
		if got := decoded(t, rec); !reflect.DeepEqual(got["signatures"], any([]any{map[string]any{"keyid": "", "sig": "c2ln"}})) || got["predicate"] != nil {
			t.Errorf("by id, a bundle: signatures %v, predicate %v", got["signatures"], got["predicate"])
		}
	})
}

// TestAccEvidenceSearchInclude: on the search, the read by id and the
// read by subject, include adds the predicate, the signatures or both to
// each record, in either order, and without it neither member is there.
// A value that is neither is refused on all three.
func TestAccEvidenceSearchInclude(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newFileWorld(t, st)
		body, signatures := w.approvalEnvelope(appContent)
		id, _ := w.created("alice", "libs-local/"+appPath, body)["id"].(string)
		wantSignatures := []any{}
		for _, s := range signatures {
			wantSignatures = append(wantSignatures, map[string]any{"keyid": s.KeyID, "sig": s.Sig})
		}
		wantPredicate := map[string]any{
			"approved": true, "count": float64(12345678901234567890),
			"nested": map[string]any{"list": []any{float64(1), 2.5, float64(300)}, "text": "<a&b>"},
		}
		reads := map[string]string{
			"the search":          searchPath + "?repository_key=libs-local&path=org/app/1.0",
			"the read by id":      byIDPath + id + "?include_revoked=false",
			"the read by subject": subjectBase + "libs-local/" + appPath + "?include_revoked=false",
		}
		for name, target := range reads {
			for include, want := range map[string][2]bool{
				"":                                  {false, false},
				"&include=":                         {false, false},
				"&include=predicates":               {true, false},
				"&include=signatures":               {false, true},
				"&include=predicates,signatures":    {true, true},
				"&include=signatures,%20predicates": {true, true},
				"&include=predicates,predicates,":   {true, false},
			} {
				for _, user := range []string{"bob", "admin"} {
					rec := w.must(w.send(http.MethodGet, target+include, user, ""), http.StatusOK)
					record := decoded(t, rec)
					if list, listed := record["evidence"].([]any); listed {
						if len(list) != 1 {
							t.Fatalf("%s%s lists %v, want one record", name, include, list)
						}
						record, _ = list[0].(map[string]any)
					}
					predicate, hasPredicate := record["predicate"]
					sigs, hasSignatures := record["signatures"]
					if record["id"] != id || hasPredicate != want[0] || hasSignatures != want[1] {
						t.Errorf("%s%s as %s: predicate %v, signatures %v, in %v", name, include, user, hasPredicate, hasSignatures, record)
						continue
					}
					if want[0] && (!reflect.DeepEqual(predicate, any(wantPredicate)) || !strings.Contains(rec.Body.String(), `"count":12345678901234567890,`)) {
						t.Errorf("%s%s as %s: predicate %v in %s", name, include, user, predicate, rec.Body)
					}
					if want[1] && !reflect.DeepEqual(sigs, any(wantSignatures)) {
						t.Errorf("%s%s as %s: signatures %v, want %v", name, include, user, sigs, wantSignatures)
					}
				}
			}
			for _, include := range []string{"&include=attachments", "&include=predicates,all", "&include=Predicates"} {
				refused(t, name+include, w.send(http.MethodGet, target+include, "bob", ""), http.StatusBadRequest,
					"include takes predicates and signatures")
			}
		}
	})
}
