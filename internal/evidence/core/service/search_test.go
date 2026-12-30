package service_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	evidenceapi "github.com/weaveplatform/artifactweave/internal/evidence/api"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/service"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

// listing is a reader over n records, r0 onwards, that honours the page's
// limit and records each call. Its cursor is the next record's number.
type listing struct {
	evidenceapi.Reader
	n int
	// failAt fails the call of that number, from one.
	failAt int
	asked  []evidenceapi.Query
	limits []int
	// batches are the ids of each Documents call.
	batches [][]string
}

func (l *listing) Search(_ context.Context, q evidenceapi.Query, p kernel.Page) ([]evidenceapi.Match, string, error) {
	l.asked, l.limits = append(l.asked, q), append(l.limits, p.Limit)
	if len(l.asked) == l.failAt {
		return nil, "", errBoom
	}
	at := 0
	if p.After != "" {
		at, _ = strconv.Atoi(p.After)
	}
	end := min(at+p.Limit, l.n)
	out := make([]evidenceapi.Match, 0, end-at)
	for i := at; i < end; i++ {
		out = append(out, evidenceapi.Match{Evidence: evidenceapi.Evidence{ID: "r" + strconv.Itoa(i)}})
	}
	if end == l.n {
		return out, "", nil
	}
	return out, strconv.Itoa(end), nil
}

func (l *listing) Documents(_ context.Context, ids []string) (map[string]evidenceapi.Document, error) {
	l.batches = append(l.batches, ids)
	if len(l.batches) == l.failAt {
		return nil, errBoom
	}
	out := map[string]evidenceapi.Document{}
	for _, id := range ids {
		// Every tenth record's file is gone.
		if !strings.HasSuffix(id, "0") {
			out[id] = evidenceapi.Document{Predicate: []byte(`{"id":"` + id + `"}`)}
		}
	}
	return out, nil
}

// record stores evidence n minutes after the clock about the file at p of
// libs-local as it is now.
func (w *world) record(id string, n int, p string) {
	w.t.Helper()
	if err := w.st.EvidenceRecords().Create(context.Background(), evidenceapi.Evidence{
		ID: id, CreatedAt: clock.Add(time.Duration(n) * time.Minute),
		Subject: evidenceapi.Subject{
			Type: evidenceapi.SubjectArtifact, Repository: "libs-local", Path: p,
			SHA256: w.files.subjects["libs-local/"+p].SHA256,
		},
	}); err != nil {
		w.t.Fatal(err)
	}
}

// TestUnitSearch: a search returns the page of the records the caller is
// shown, newest first; offset passes over shown records only, so a record
// the caller may not read moves no page; and the answer says whether a
// shown record follows.
func TestUnitSearch(t *testing.T) {
	w := newWorld(t)
	w.file("libs-local", "org/lib.jar", "lib")
	w.file("libs-local", "closed/secret.bin", "secret")
	// Newest first: s7 ... s1; s4 and s6 are about a file bob cannot read.
	for n, p := range []string{
		subjectPath, subjectPath, "org/lib.jar", "closed/secret.bin", subjectPath, "closed/secret.bin", "org/lib.jar",
	} {
		w.record("s"+strconv.Itoa(n+1), n+1, p)
	}
	if err := w.st.EvidenceRecords().Revoke(context.Background(), "s2", "alice", clock); err != nil {
		t.Fatal(err)
	}
	bob := as("bob", grant{accessapi.ResourceArtifact, "libs-local", "org/", read})
	org, root := "org", ""
	for _, tc := range []struct {
		name string
		ctx  context.Context //nolint:containedctx // a table of callers
		q    service.SearchQuery
		want []string
		more bool
	}{
		{"the default page", bob, service.SearchQuery{}, []string{"s7", "s5", "s3", "s1"}, false},
		{"a page", bob, service.SearchQuery{Limit: 2}, []string{"s7", "s5"}, true},
		{"the next page", bob, service.SearchQuery{Limit: 2, Offset: 2}, []string{"s3", "s1"}, false},
		{"an offset inside a page", bob, service.SearchQuery{Limit: 2, Offset: 1}, []string{"s5", "s3"}, true},
		{"the last record", bob, service.SearchQuery{Limit: 2, Offset: 3}, []string{"s1"}, false},
		{"an offset at the end", bob, service.SearchQuery{Limit: 2, Offset: 4}, nil, false},
		{"an offset past the end", bob, service.SearchQuery{Offset: 40}, nil, false},
		{"a page that ends the list", bob, service.SearchQuery{Limit: 4}, []string{"s7", "s5", "s3", "s1"}, false},
		{"with revoked", bob, service.SearchQuery{IncludeRevoked: true, Limit: 3, Offset: 2}, []string{"s3", "s2", "s1"}, false},
		{"a folder", bob, service.SearchQuery{Folder: &org}, []string{"s7", "s5", "s3", "s1"}, false},
		{"the root", bob, service.SearchQuery{Folder: &root}, nil, false},
		{"a file name", bob, service.SearchQuery{Name: "lib.jar"}, []string{"s7", "s3"}, false},
		{"a folder and a file name", bob, service.SearchQuery{Folder: &org, Name: "app.jar", Limit: 1}, []string{"s5"}, true},
		{"a digest", bob, service.SearchQuery{SHA256: sha("content")}, []string{"s5", "s1"}, false},
		{"a caller who reads every path", alice(), service.SearchQuery{Limit: 4}, []string{"s7", "s6", "s5", "s4"}, true},
		{"a caller who reads none", as("carol"), service.SearchQuery{}, nil, false},
	} {
		tc.q.Repository = "libs-local"
		got, more, err := w.svc.Search(tc.ctx, tc.q)
		var ids []string
		for _, e := range got {
			ids = append(ids, e.ID)
		}
		if err != nil || !slices.Equal(ids, tc.want) || more != tc.more {
			t.Errorf("%s: %v, more %v, %v; want %v, more %v", tc.name, ids, more, err, tc.want, tc.more)
		}
	}
	// A repository without evidence of its own, and one that does not
	// exist, select nothing.
	for _, key := range []string{"virt", "up", "nowhere"} {
		if got, more, err := w.svc.Search(alice(), service.SearchQuery{Repository: key}); err != nil || len(got) != 0 || more {
			t.Errorf("search of %s: %v, %v, %v; want nothing", key, got, more, err)
		}
	}

	_, _, err := w.svc.Search(bob, service.SearchQuery{})
	wantRefusal(t, "no repository", err, 400, "repoKey is empty")
	for _, q := range []service.SearchQuery{{Limit: -1}, {Offset: -1}} {
		q.Repository = "libs-local"
		_, _, err = w.svc.Search(bob, q)
		wantRefusal(t, "a negative number", err, 400, "limit and offset cannot be negative")
	}
	if _, _, err = w.svc.Search(context.Background(), service.SearchQuery{Repository: "libs-local"}); !errors.Is(err, kernel.ErrUnauthenticated) {
		t.Errorf("no principal: %v", err)
	}
}

// TestUnitSearchPassesOverTheOffset: the records before the offset are
// read through the reader in pages of at most kernel.MaxLimit, the page
// asked for is read after them with the request's limit, and a failure
// at any page is the search's.
func TestUnitSearchPassesOverTheOffset(t *testing.T) {
	w := newWorld(t)
	folder := "org"
	for _, tc := range []struct {
		name      string
		n, offset int
		limit     int
		limits    []int
		first     string
		count     int
		more      bool
	}{
		{"no offset, no limit", 250, 0, 0, []int{100}, "r0", 100, true},
		{"no offset", 250, 0, 300, []int{300}, "r0", 250, false},
		{"a short offset", 250, 240, 20, []int{240, 20}, "r240", 10, false},
		{"an offset of several pages", 3000, 2500, 7, []int{1000, 1000, 500, 7}, "r2500", 7, true},
		{"the list ends at the offset", 2000, 2000, 7, []int{1000, 1000}, "", 0, false},
		{"the list ends before the offset", 1500, 2500, 7, []int{1000, 1000}, "", 0, false},
		{"the page is the list's last", 2507, 2500, 7, []int{1000, 1000, 500, 7}, "r2500", 7, false},
	} {
		l := &listing{n: tc.n}
		w.svc.Reader = l
		got, more, err := w.svc.Search(alice(), service.SearchQuery{
			Repository: "libs-local", Folder: &folder, Name: "app.jar", SHA256: "abc", IncludeRevoked: true,
			Limit: tc.limit, Offset: tc.offset,
		})
		if err != nil || len(got) != tc.count || more != tc.more || !slices.Equal(l.limits, tc.limits) ||
			tc.count > 0 && got[0].ID != tc.first {
			t.Errorf("%s: %d records, more %v, %v, pages of %v; want %d from %s, more %v, pages of %v",
				tc.name, len(got), more, err, l.limits, tc.count, tc.first, tc.more, tc.limits)
		}
		for _, q := range l.asked {
			if q.Repository != "libs-local" || q.Folder == nil || *q.Folder != "org" || q.Name != "app.jar" ||
				q.SHA256 != "abc" || !q.IncludeRevoked || q.Order != (evidenceapi.Order{}) {
				t.Errorf("%s: the reader was asked %+v", tc.name, q)
			}
		}
	}
	for failAt := 1; failAt <= 3; failAt++ {
		w.svc.Reader = &listing{n: 3000, failAt: failAt}
		_, _, err := w.svc.Search(alice(), service.SearchQuery{Repository: "libs-local", Offset: 2000})
		if !errors.Is(err, errBoom) {
			t.Errorf("a reader failing at call %d: %v", failAt, err)
		}
	}
}

// TestUnitByID: a read by id returns the record the caller is shown, and
// answers one 404 for a record that does not exist, one that is revoked
// and not asked for, one the caller may not read and one whose subject was
// overwritten.
func TestUnitByID(t *testing.T) {
	w := newWorld(t)
	w.file("libs-local", "closed/secret.bin", "secret")
	w.file("libs-local", "org/old.jar", "old")
	w.record("open", 1, subjectPath)
	w.record("closed", 2, "closed/secret.bin")
	w.record("revoked", 3, subjectPath)
	w.record("overwritten", 4, "org/old.jar")
	w.file("libs-local", "org/old.jar", "new")
	if err := w.st.EvidenceRecords().Revoke(context.Background(), "revoked", "alice", clock); err != nil {
		t.Fatal(err)
	}
	bob := as("bob", grant{accessapi.ResourceArtifact, "libs-local", "org/", read})
	for _, tc := range []struct {
		id      string
		revoked bool
		found   bool
	}{
		{"open", false, true},
		{"open", true, true},
		{"revoked", true, true},
		{"revoked", false, false},
		{"closed", true, false},
		{"overwritten", true, false},
		{"missing", true, false},
		{strings.Repeat("a", 64), true, false},
	} {
		e, err := w.svc.ByID(bob, tc.id, tc.revoked)
		if tc.found {
			if err != nil || e.ID != tc.id || e.Subject.Path != subjectPath {
				t.Errorf("ByID(%s, revoked %v) = %+v, %v", tc.id, tc.revoked, e, err)
			}
			continue
		}
		// The whole message: nothing in it tells the cases apart.
		var refusal *apierror.Error
		if !errors.As(err, &refusal) || refusal.Status != 404 || refusal.Message != "evidence not found: "+tc.id {
			t.Errorf("ByID(%s, revoked %v) = %v, want 404 evidence not found: %s", tc.id, tc.revoked, err, tc.id)
		}
	}
	if e, err := w.svc.ByID(alice(), "closed", false); err != nil || e.ID != "closed" {
		t.Errorf("a caller who may read it: %+v, %v", e, err)
	}
	_, err := w.svc.ByID(bob, strings.Repeat("a", 65), true)
	wantRefusal(t, "a long id", err, 400, "an evidence id has at most 64 characters")
	if _, err = w.svc.ByID(context.Background(), "open", true); !errors.Is(err, kernel.ErrUnauthenticated) {
		t.Errorf("no principal: %v", err)
	}
	w.files.fail["digests"] = errBoom
	if _, err = w.svc.ByID(bob, "open", true); !errors.Is(err, errBoom) {
		t.Errorf("a failing read: %v", err)
	}
}

// TestUnitDocuments: the documents of any number of records are asked of
// the reader in batches of what it takes at once, and a record whose file
// is gone has none.
func TestUnitDocuments(t *testing.T) {
	w := newWorld(t)
	l := &listing{}
	w.svc.Reader = l
	found := make([]evidenceapi.Evidence, 250)
	for i := range found {
		found[i].ID = fmt.Sprintf("r%d", i)
	}
	docs, err := w.svc.Documents(alice(), found)
	if err != nil || len(docs) != 225 || len(l.batches) != 3 || len(l.batches[0]) != evidenceapi.MaxDocuments ||
		len(l.batches[1]) != evidenceapi.MaxDocuments || len(l.batches[2]) != 50 || l.batches[2][0] != "r200" {
		t.Fatalf("Documents = %d documents, %v, in %d batches", len(docs), err, len(l.batches))
	}
	if _, gone := docs["r10"]; gone || string(docs["r249"].Predicate) != `{"id":"r249"}` {
		t.Errorf("documents: r10 present %v, r249 %s", gone, docs["r249"].Predicate)
	}
	l = &listing{}
	w.svc.Reader = l
	if docs, err := w.svc.Documents(alice(), nil); err != nil || len(docs) != 0 || len(l.batches) != 0 {
		t.Errorf("no record: %v, %v, %d reads", docs, err, len(l.batches))
	}
	w.svc.Reader = &listing{failAt: 2}
	if _, err := w.svc.Documents(alice(), found); !errors.Is(err, errBoom) {
		t.Errorf("a failing reader: %v", err)
	}
}
