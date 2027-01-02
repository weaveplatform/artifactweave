package reader_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/api/accessapitest"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	evinmem "github.com/weaveplatform/artifactweave/internal/evidence/adapters/inmem"
	evidenceapi "github.com/weaveplatform/artifactweave/internal/evidence/api"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/port"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/reader"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/resolve"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/tx/memtx"
)

var errBroken = errors.New("broken")

// lookup is the repositories the subjects live in, by key; a key it does
// not hold is a repository that no longer exists. asked counts the reads.
type lookup struct {
	classes map[string]string
	err     error
	asked   map[string]int
}

func (l *lookup) ProjectRepository(_ context.Context, key string) (artifactsapi.ProjectRepository, error) {
	l.asked[key]++
	class, ok := l.classes[key]
	switch {
	case l.err != nil:
		return artifactsapi.ProjectRepository{}, l.err
	case !ok:
		return artifactsapi.ProjectRepository{}, fmt.Errorf("repository %s: %w", key, kernel.ErrNotFound)
	}
	return artifactsapi.ProjectRepository{Key: key, Class: repo.Class(class)}, nil
}

// failing is a store whose records answer Search and ByID with err.
type failing struct {
	port.EvidenceStore
	err error
}

func (f failing) EvidenceRecords() port.EvidenceStore { return f }

func (f failing) ByID(context.Context, string) (evidenceapi.Evidence, error) {
	return evidenceapi.Evidence{}, f.err
}

func (f failing) Search(context.Context, evidenceapi.Query, kernel.Page) ([]evidenceapi.Evidence, string, error) {
	return nil, "", f.err
}

// files is the content the subjects' paths hold and the signed documents.
type files struct {
	// digests is the SHA-256 at each path, by repository; a repository it
	// does not hold answers kernel.ErrNotFound.
	digests map[string]map[string]string
	docs    map[string][]byte // by repository/path
	err     error
	// asked records each CurrentDigests call, as repository:paths; opened
	// counts the reads of each document.
	asked  []string
	opened map[string]int
	// broken is a document whose content cannot be read to its end.
	broken map[string]bool
}

func (f *files) CurrentDigests(_ context.Context, repository string, paths []string) (map[string]string, error) {
	f.asked = append(f.asked, repository+":"+strings.Join(paths, ","))
	held, ok := f.digests[repository]
	switch {
	case f.err != nil:
		return nil, f.err
	case !ok:
		return nil, fmt.Errorf("repository %s: %w", repository, kernel.ErrNotFound)
	}
	out := map[string]string{}
	for _, p := range paths {
		if d, ok := held[p]; ok {
			out[p] = d
		}
	}
	return out, nil
}

// cut is a reader that fails after its content.
type cut struct{ io.Reader }

func (c cut) Read(p []byte) (int, error) {
	if n, err := c.Reader.Read(p); err == nil {
		return n, nil
	}
	return 0, errBroken
}

func (f *files) Open(_ context.Context, repository, path string) (io.ReadCloser, error) {
	name := repository + "/" + path
	f.opened[name]++
	content, ok := f.docs[name]
	switch {
	case f.err != nil:
		return nil, f.err
	case !ok:
		return nil, fmt.Errorf("file %s: %w", name, kernel.ErrNotFound)
	case f.broken[name]:
		return io.NopCloser(cut{bytes.NewReader(content)}), nil
	}
	return io.NopCloser(bytes.NewReader(content)), nil
}

// versions is the package index's answer for each repository/path.
type versions struct {
	of  map[string][]artifactsapi.IndexVersion
	err error
}

func (v *versions) VersionsOfFile(_ context.Context, repository, path string) ([]artifactsapi.IndexVersion, error) {
	if v.err != nil {
		return nil, v.err
	}
	return v.of[repository+"/"+path], nil
}

type world struct {
	t     *testing.T
	recs  port.EvidenceStore
	repos *lookup
	files *files
	r     reader.Reader
}

func newWorld(t *testing.T) *world {
	repos := &lookup{classes: map[string]string{"libs-local": "local", "builds": "local"}, asked: map[string]int{}}
	st := evinmem.New(memtx.New())
	held := &files{
		digests: map[string]map[string]string{}, docs: map[string][]byte{}, opened: map[string]int{}, broken: map[string]bool{},
	}
	return &world{
		t: t, recs: st.EvidenceRecords(), repos: repos, files: held,
		r: reader.Reader{Store: st, Repositories: repos, Files: held},
	}
}

// digestOf is the digest add gives the subject at path, and the file there.
func digestOf(path string) string { return "sha256 of " + path }

// add stores a record n minutes after the epoch about path in repo, whose
// file holds the content the record is about.
func (w *world) add(id string, n int, st evidenceapi.SubjectType, repository, path string) {
	w.t.Helper()
	w.put(evidenceapi.Evidence{
		ID: id, Subject: evidenceapi.Subject{Type: st, Repository: repository, Path: path, SHA256: digestOf(path)},
		Path: ".evidence/" + id + ".json", CreatedAt: time.Unix(int64(n)*60, 0),
	})
}

// put stores e and makes its subject's file hold the content e is about.
func (w *world) put(e evidenceapi.Evidence) {
	w.t.Helper()
	if err := w.recs.Create(context.Background(), e); err != nil {
		w.t.Fatal(err)
	}
	if w.files.digests[e.Subject.Repository] == nil {
		w.files.digests[e.Subject.Repository] = map[string]string{}
	}
	w.files.digests[e.Subject.Repository][e.Subject.Path] = e.Subject.SHA256
}

// reads is a caller who may read the open/ folder of libs-local as
// artifacts and the builds repository's app/ folder as builds.
func reads() context.Context {
	d := &accessapitest.Decider{
		AllowsFunc: func(rt accessapi.ResourceType, target accessapi.Repo, path string, want accessapi.Actions) bool {
			if want != accessapi.ActionRead || target.Class != "local" {
				return false
			}
			switch rt {
			case accessapi.ResourceArtifact:
				return target.Key == "libs-local" && strings.HasPrefix(path, "open/")
			case accessapi.ResourceBuild:
				return target.Key == "builds" && strings.HasPrefix(path, "app/")
			}
			return false
		},
	}
	return accessapi.WithCaller(context.Background(), kernel.Principal{Name: "alice"}, d)
}

func admin() context.Context {
	return accessapi.WithCaller(context.Background(), kernel.Principal{Name: "admin", Admin: true},
		&accessapitest.Decider{Admin: true})
}

func ids(list []evidenceapi.Match) []string {
	out := make([]string, len(list))
	for i, m := range list {
		out[i] = m.Evidence.ID
	}
	return out
}

// TestUnitReaderShowsOnlyReadableEvidence: the reader returns, counts and
// reveals only records whose subject the caller may read, judged in the
// subject's section and by its repository's class, fills each page across
// the records it passes over, and hides a record of a repository that is
// gone from everyone.
func TestUnitReaderShowsOnlyReadableEvidence(t *testing.T) {
	w := newWorld(t)
	// Newest first: r9 ... r1. Odd records are readable by reads().
	for n := 1; n <= 9; n++ {
		path := "closed/a.bin"
		if n%2 == 1 {
			path = "open/a.bin"
		}
		w.add(fmt.Sprintf("r%d", n), n, evidenceapi.SubjectArtifact, "libs-local", path)
	}
	// A build is judged in the build section: the same path as an artifact
	// subject is closed, and an artifact path in the build repository too.
	w.add("build", 20, evidenceapi.SubjectBuild, "builds", "app/1.json")
	w.add("build-as-artifact", 21, evidenceapi.SubjectArtifact, "builds", "app/1.json")
	w.add("artifact-as-build", 22, evidenceapi.SubjectBuild, "libs-local", "open/a.bin")
	// A repository that no longer exists.
	w.add("orphan", 23, evidenceapi.SubjectArtifact, "deleted-local", "open/a.bin")
	if err := w.recs.Revoke(context.Background(), "r7", "bob", time.Unix(9999, 0)); err != nil {
		t.Fatal(err)
	}

	pages := func(ctx context.Context, q evidenceapi.Query, size int) [][]string {
		t.Helper()
		var out [][]string
		p := kernel.Page{Limit: size}
		for range 50 {
			rows, next, err := w.r.Search(ctx, q, p)
			if err != nil {
				t.Fatal(err)
			}
			out = append(out, ids(rows))
			if next == "" {
				return out
			}
			p.After = next
		}
		t.Fatal("the list does not end")
		return nil
	}
	want := [][]string{{"build", "r9"}, {"r5", "r3"}, {"r1"}}
	if got := pages(reads(), evidenceapi.Query{}, 2); !slices.EqualFunc(got, want, slices.Equal[[]string]) {
		t.Errorf("pages of two = %v, want %v", got, want)
	}
	want = [][]string{{"build", "r9", "r7", "r5"}, {"r3", "r1"}}
	if got := pages(reads(), evidenceapi.Query{IncludeRevoked: true}, 4); !slices.EqualFunc(got, want, slices.Equal[[]string]) {
		t.Errorf("pages of four with revoked = %v, want %v", got, want)
	}
	// Five readable records and a page of five: the page is full and is
	// the last, so no cursor leads to an empty page.
	want = [][]string{{"build", "r9", "r5", "r3", "r1"}}
	if got := pages(reads(), evidenceapi.Query{}, 5); !slices.EqualFunc(got, want, slices.Equal[[]string]) {
		t.Errorf("a page that ends the list = %v, want %v", got, want)
	}
	if got := pages(reads(), evidenceapi.Query{Repository: "builds"}, 0); !slices.EqualFunc(got, [][]string{{"build"}}, slices.Equal[[]string]) {
		t.Errorf("the build repository = %v", got)
	}
	// One read of each repository serves a whole call.
	clear(w.repos.asked)
	if n, err := w.r.Count(reads(), evidenceapi.Query{}); err != nil || n != 5 {
		t.Errorf("Count = %d, %v; want 5", n, err)
	}
	if w.repos.asked["libs-local"] != 1 || w.repos.asked["deleted-local"] != 1 {
		t.Errorf("repository reads in one call = %v", w.repos.asked)
	}
	// Twelve records are one page of the store: each repository's files
	// are asked once, for each path of the records the caller may read
	// once, and for no other.
	w.files.asked = nil
	if n, err := w.r.Count(reads(), evidenceapi.Query{}); err != nil || n != 5 {
		t.Errorf("Count = %d, %v; want 5", n, err)
	}
	slices.Sort(w.files.asked)
	if want := []string{"builds:app/1.json", "libs-local:open/a.bin"}; !slices.Equal(w.files.asked, want) {
		t.Errorf("files asked in one call = %q, want %q", w.files.asked, want)
	}
	if n, err := w.r.Count(reads(), evidenceapi.Query{IncludeRevoked: true}); err != nil || n != 6 {
		t.Errorf("Count with revoked = %d, %v; want 6", n, err)
	}
	// An administrator reads everything but the orphan.
	if n, err := w.r.Count(admin(), evidenceapi.Query{IncludeRevoked: true}); err != nil || n != 12 {
		t.Errorf("an administrator's count = %d, %v; want 12", n, err)
	}

	for _, c := range []struct {
		ctx     context.Context
		id      string
		revoked bool
		found   bool
	}{
		{reads(), "r9", false, true},
		{reads(), "build", false, true},
		{reads(), "r8", false, false},
		{reads(), "build-as-artifact", false, false},
		{reads(), "artifact-as-build", false, false},
		{reads(), "orphan", false, false},
		{admin(), "orphan", true, false},
		{reads(), "r7", false, false},
		{reads(), "r7", true, true},
		{reads(), "missing", true, false},
		{admin(), "r8", false, true},
	} {
		e, err := w.r.ByID(c.ctx, c.id, c.revoked)
		switch {
		case c.found && (err != nil || e.ID != c.id):
			t.Errorf("ByID(%s, revoked %v) = %+v, %v", c.id, c.revoked, e, err)
		case !c.found && (err == nil || err.Error() != "evidence "+c.id+": "+kernel.ErrNotFound.Error()):
			// One text for a missing record and a hidden one.
			t.Errorf("ByID(%s, revoked %v) = %v, want not found", c.id, c.revoked, err)
		}
	}
}

// TestUnitReaderRefusesAndReportsFailures: a context without a decider is
// refused before anything is read, and a failure of the store or of the
// repository read is an error, never an empty answer.
func TestUnitReaderRefusesAndReportsFailures(t *testing.T) {
	w := newWorld(t)
	w.add("r1", 1, evidenceapi.SubjectArtifact, "libs-local", "open/a.bin")
	calls := func(ctx context.Context, r reader.Reader) []error {
		_, byID := r.ByID(ctx, "r1", true)
		_, _, search := r.Search(ctx, evidenceapi.Query{}, kernel.Page{})
		_, count := r.Count(ctx, evidenceapi.Query{})
		_, documents := r.Documents(ctx, []string{"r1"})
		return []error{byID, search, count, documents}
	}
	for name, ctx := range map[string]context.Context{
		"no caller":  context.Background(),
		"no decider": kernel.WithPrincipal(context.Background(), kernel.Principal{Name: "admin", Admin: true}),
	} {
		for i, err := range calls(ctx, w.r) {
			if !errors.Is(err, kernel.ErrForbidden) {
				t.Errorf("%s, call %d = %v, want forbidden", name, i, err)
			}
		}
	}
	if len(w.repos.asked) != 0 || len(w.files.asked) != 0 {
		t.Errorf("a refused caller reached the repositories: %v, %v", w.repos.asked, w.files.asked)
	}

	broken := w.r
	broken.Store = failing{err: errBroken}
	for i, err := range calls(admin(), broken) {
		if !errors.Is(err, errBroken) {
			t.Errorf("a failing store, call %d = %v", i, err)
		}
	}
	w.repos.err = errBroken
	for i, err := range calls(admin(), w.r) {
		if !errors.Is(err, errBroken) {
			t.Errorf("a failing repository read, call %d = %v", i, err)
		}
	}
	w.repos.err = nil
	w.files.err = errBroken
	for i, err := range calls(admin(), w.r) {
		if !errors.Is(err, errBroken) {
			t.Errorf("a failing read of the subjects' content, call %d = %v", i, err)
		}
	}
	w.files.err = nil
	if _, _, err := w.r.Search(admin(), evidenceapi.Query{}, kernel.Page{After: "%"}); !errors.Is(err, kernel.ErrInvalidCursor) {
		t.Errorf("a malformed cursor = %v", err)
	}
	if _, _, err := w.r.Search(admin(), evidenceapi.Query{}, kernel.Page{After: kernel.Cursor("x")}); !errors.Is(err, kernel.ErrInvalidCursor) {
		t.Errorf("another list's cursor = %v", err)
	}
	other := evidenceapi.Order{Field: evidenceapi.OrderName}
	if _, _, err := w.r.Search(admin(), evidenceapi.Query{}, kernel.Page{After: port.Cursor(other, evidenceapi.Evidence{ID: "r1"})}); !errors.Is(err, kernel.ErrInvalidCursor) {
		t.Errorf("a cursor of another order = %v", err)
	}
	if _, _, err := w.r.Search(admin(), evidenceapi.Query{Order: evidenceapi.Order{Field: "id"}}, kernel.Page{}); !errors.Is(err, kernel.ErrInvalid) {
		t.Errorf("an order by no field = %v", err)
	}
	if _, err := w.r.Count(admin(), evidenceapi.Query{Order: evidenceapi.Order{Field: "id"}}); !errors.Is(err, kernel.ErrInvalid) {
		t.Errorf("a count in an order by no field = %v", err)
	}
}

// TestUnitReaderHidesEvidenceOfOverwrittenContent: a record is returned,
// counted and read by id, and its document given, only while the file at
// its subject's path holds the content the record is about. The moment the
// file is overwritten or deleted the record is hidden from every method,
// and the moment the same content is back it shows again (P23 ruling 62).
func TestUnitReaderHidesEvidenceOfOverwrittenContent(t *testing.T) {
	w := newWorld(t)
	w.add("kept", 3, evidenceapi.SubjectArtifact, "libs-local", "open/kept.bin")
	w.add("subject", 2, evidenceapi.SubjectArtifact, "libs-local", "open/app.bin")
	// A record that names no digest is about no content a file can hold.
	w.put(evidenceapi.Evidence{
		ID: "undigested", Subject: evidenceapi.Subject{Type: evidenceapi.SubjectArtifact, Repository: "libs-local", Path: "open/none.bin"},
		CreatedAt: time.Unix(60, 0),
	})
	delete(w.files.digests["libs-local"], "open/none.bin")
	for _, id := range []string{"kept", "subject", "undigested"} {
		w.files.docs["libs-local/.evidence/"+id+".json"] = envelope("")
	}
	shown := func(when string, want ...string) {
		t.Helper()
		rows, next, err := w.r.Search(admin(), evidenceapi.Query{}, kernel.Page{})
		if err != nil || next != "" || !slices.Equal(ids(rows), want) {
			t.Errorf("%s: Search = %v, next %q, %v; want %v", when, ids(rows), next, err, want)
		}
		if n, err := w.r.Count(admin(), evidenceapi.Query{}); err != nil || n != len(want) {
			t.Errorf("%s: Count = %d, %v; want %d", when, n, err, len(want))
		}
		docs, err := w.r.Documents(admin(), []string{"kept", "subject", "undigested"})
		if err != nil || len(docs) != len(want) {
			t.Errorf("%s: Documents = %d documents, %v; want %d", when, len(docs), err, len(want))
		}
		for _, id := range []string{"kept", "subject", "undigested"} {
			_, err := w.r.ByID(admin(), id, true)
			_, documented := docs[id]
			if found := slices.Contains(want, id); found != (err == nil) || found != documented ||
				!found && err.Error() != "evidence "+id+": "+kernel.ErrNotFound.Error() {
				t.Errorf("%s: ByID(%s) = %v, document %v; want found %v", when, id, err, documented, found)
			}
		}
	}
	shown("at first", "kept", "subject")
	w.files.digests["libs-local"]["open/app.bin"] = "sha256 of other content"
	shown("after the subject is overwritten", "kept")
	w.files.digests["libs-local"]["open/app.bin"] = digestOf("open/app.bin")
	shown("after the same content returns", "kept", "subject")
	delete(w.files.digests["libs-local"], "open/app.bin")
	shown("after the subject is deleted", "kept")
	w.files.digests["libs-local"]["open/app.bin"] = digestOf("open/app.bin")
	shown("after the subject is deployed again", "kept", "subject")

	// A repository that holds no files of its own, or that went after the
	// caller's permission on it was read, has no current content.
	held := w.files.digests["libs-local"]
	delete(w.files.digests, "libs-local")
	shown("with the repository's files gone")
	w.files.digests["libs-local"] = held
	w.files.err = fmt.Errorf("a virtual repository: %w", kernel.ErrInvalid)
	shown("with a repository that stores no subject")
	w.files.err = nil

	// Without evidence files nothing can be shown to be current.
	w.r.Files = nil
	shown("without evidence files")
}

// TestUnitReaderMatchesCarryTheirCursors: in every order, each match's
// cursor continues the list after that record for the same caller, over
// the records the caller is not shown, and the next cursor is the last
// match's.
func TestUnitReaderMatchesCarryTheirCursors(t *testing.T) {
	w := newWorld(t)
	for n := 1; n <= 12; n++ {
		path := "closed/a.bin"
		if n%3 != 0 {
			path = "open/a.bin"
		}
		id := fmt.Sprintf("m%02d", n)
		w.put(evidenceapi.Evidence{
			ID: id, Name: fmt.Sprintf("doc-%d.json", n%4), PredicateType: fmt.Sprintf("https://t.invalid/%d", n%5),
			PredicateCategory: []string{"", "Audit", "Workflow"}[n%3],
			Subject:           evidenceapi.Subject{Type: evidenceapi.SubjectArtifact, Repository: "libs-local", Path: path, SHA256: digestOf(path)},
			CreatedAt:         time.Unix(int64(n%6)*60, 0),
			Verdict:           evidenceapi.Verdict{Signature: evidenceapi.SignatureValid, KeyFingerprint: []string{"", "fp"}[n%2]},
		})
	}
	fields := []evidenceapi.OrderField{
		"", evidenceapi.OrderCreatedAt, evidenceapi.OrderName, evidenceapi.OrderPredicateCategory,
		evidenceapi.OrderPredicateType, evidenceapi.OrderVerified,
	}
	for _, field := range fields {
		for _, ascending := range []bool{false, true} {
			q := evidenceapi.Query{Order: evidenceapi.Order{Field: field, Ascending: ascending}}
			all, next, err := w.r.Search(reads(), q, kernel.Page{})
			if err != nil || next != "" || len(all) != 8 {
				t.Fatalf("order %+v: %d matches, next %q, %v; want the 8 readable", q.Order, len(all), next, err)
			}
			for i := 1; i < len(all); i++ {
				if port.Compare(q.Order, all[i-1].Evidence, all[i].Evidence) >= 0 {
					t.Errorf("order %+v: %s is not before %s", q.Order, all[i-1].Evidence.ID, all[i].Evidence.ID)
				}
			}
			for i, m := range all {
				rest, _, err := w.r.Search(reads(), q, kernel.Page{After: m.Cursor})
				if err != nil || !slices.Equal(ids(rest), ids(all[i+1:])) {
					t.Errorf("order %+v after %s: %v, %v; want %v", q.Order, m.Evidence.ID, ids(rest), err, ids(all[i+1:]))
				}
			}
			page, next, err := w.r.Search(reads(), q, kernel.Page{Limit: 3})
			if err != nil || len(page) != 3 || next != page[2].Cursor || next != all[2].Cursor {
				t.Errorf("order %+v: a page of three ends with cursor %q, %v; want its last match's", q.Order, next, err)
			}
		}
	}
}

// TestUnitReaderNamesSubjectsReadByID: a read by id fills the subject's
// name and version, a build's from the path of its document and another
// file's from the package index when it belongs to exactly one version; a
// list leaves them as stored.
func TestUnitReaderNamesSubjectsReadByID(t *testing.T) {
	w := newWorld(t)
	index := &versions{of: map[string][]artifactsapi.IndexVersion{}}
	w.r.Packages = index
	version := func(name, v string) artifactsapi.IndexVersion {
		return artifactsapi.IndexVersion{Package: artifactsapi.IndexPackage{Name: name}, Version: v}
	}
	w.add("build", 1, evidenceapi.SubjectBuild, "builds", "team%2Fapp/1.0-rc-1-1700000000000.json")
	w.add("no-document", 2, evidenceapi.SubjectBuild, "builds", "team/notes.txt")
	w.add("one", 3, evidenceapi.SubjectArtifact, "libs-local", "org/app/1.0/app-1.0.jar")
	index.of["libs-local/org/app/1.0/app-1.0.jar"] = []artifactsapi.IndexVersion{version("org:app", "1.0")}
	w.add("shared", 4, evidenceapi.SubjectArtifact, "libs-local", "blobs/layer")
	index.of["libs-local/blobs/layer"] = []artifactsapi.IndexVersion{version("img", "1"), version("img", "2")}
	w.add("loose", 5, evidenceapi.SubjectArtifact, "libs-local", "notes.txt")
	// A subject stored with its name keeps it: the index is not asked.
	w.put(evidenceapi.Evidence{
		ID: "stored", CreatedAt: time.Unix(360, 0),
		Subject: evidenceapi.Subject{
			Type: evidenceapi.SubjectPackage, Repository: "libs-local", Path: "org/app/1.0/app-1.0.jar",
			SHA256: digestOf("org/app/1.0/app-1.0.jar"), Name: "as stored", Version: "9",
		},
	})
	w.repos.classes["release-bundles-v2"] = "federated"
	w.add("bundle", 7, evidenceapi.SubjectReleaseBundle, "release-bundles-v2", "rb/2.0/release-bundle.json.evd")
	for id, want := range map[string][2]string{
		"bundle": {"rb", "2.0"},
		"build":  {"team/app", "1.0-rc-1"}, "no-document": {"", ""}, "one": {"org:app", "1.0"},
		"shared": {"", ""}, "loose": {"", ""}, "stored": {"as stored", "9"},
	} {
		e, err := w.r.ByID(admin(), id, false)
		if err != nil || e.Subject.Name != want[0] || e.Subject.Version != want[1] {
			t.Errorf("ByID(%s) subject = %q %q, %v; want %q %q", id, e.Subject.Name, e.Subject.Version, err, want[0], want[1])
		}
	}
	rows, _, err := w.r.Search(admin(), evidenceapi.Query{}, kernel.Page{})
	if err != nil || len(rows) != 7 {
		t.Fatalf("Search = %d matches, %v", len(rows), err)
	}
	// Read on the bundle as a local repository's is what shows the record,
	// though the storing repository is a federated one here.
	keeper := accessapi.WithCaller(context.Background(), kernel.Principal{Name: "kim"}, &accessapitest.Decider{
		AllowsFunc: func(rt accessapi.ResourceType, target accessapi.Repo, _ string, _ accessapi.Actions) bool {
			return rt == accessapi.ResourceReleaseBundle && target.Class == "local"
		},
	})
	if got, _, err := w.r.Search(keeper, evidenceapi.Query{}, kernel.Page{}); err != nil || !slices.Equal(ids(got), []string{"bundle"}) {
		t.Errorf("with Read on release bundles alone Search = %v, %v; want the bundle's", ids(got), err)
	}
	for _, m := range rows {
		if s := m.Evidence.Subject; m.Evidence.ID != "stored" && (s.Name != "" || s.Version != "") {
			t.Errorf("Search named the subject of %s: %q %q", m.Evidence.ID, s.Name, s.Version)
		}
	}

	// A repository the index does not know leaves the names empty; any
	// other failure is the read's.
	index.err = fmt.Errorf("repository: %w", kernel.ErrNotFound)
	if e, err := w.r.ByID(admin(), "one", false); err != nil || e.Subject.Name != "" {
		t.Errorf("ByID over an index without the repository = %q, %v", e.Subject.Name, err)
	}
	index.err = errBroken
	if _, err := w.r.ByID(admin(), "one", false); !errors.Is(err, errBroken) {
		t.Errorf("ByID over a failing index = %v", err)
	}
	if e, err := w.r.ByID(admin(), "build", false); err != nil || e.Subject.Name != "team/app" {
		t.Errorf("a build's name needs no index: %q, %v", e.Subject.Name, err)
	}
	w.r.Packages = nil
	if e, err := w.r.ByID(admin(), "one", false); err != nil || e.Subject.Name != "" || e.Subject.Version != "" {
		t.Errorf("ByID without an index = %q %q, %v", e.Subject.Name, e.Subject.Version, err)
	}
}

// statement is an in-toto statement whose predicate holds a number no
// float64 keeps and text a JSON encoder would escape.
const statement = `{"_type":"https://in-toto.io/Statement/v1","subject":[{"digest":{"sha256":"aa"}}],` +
	`"predicateType":"https://t.invalid/approval/v1","predicate":{"count":12345678901234567890,"note":"<a&b>"}}`

// signature is bytes whose base64 differs between the two alphabets and
// needs padding.
var signature = []byte{0xfb, 0xff, 0xbe, 0x01}

// envelope is a DSSE envelope of statement with two signatures, the
// first in the URL-safe alphabet without padding and the second in the
// standard one, and extra as further members.
func envelope(extra string) []byte {
	return []byte(`{"payloadType":"application/vnd.in-toto+json","payload":"` +
		base64.StdEncoding.EncodeToString([]byte(statement)) + `","signatures":[{"keyid":"first","sig":"` +
		base64.RawURLEncoding.EncodeToString(signature) + `"},{"sig":"` +
		base64.StdEncoding.EncodeToString([]byte("second")) + `"}]` + extra + `}`)
}

// bundle is a Sigstore bundle around an envelope of statement.
func bundle() []byte {
	return []byte(`{"mediaType":"application/vnd.dev.sigstore.bundle.v0.3+json","verificationMaterial":{"publicKey":{"hint":"hinted"}},` +
		`"dsseEnvelope":{"payload":"` + base64.StdEncoding.EncodeToString([]byte(statement)) +
		`","payloadType":"application/vnd.in-toto+json","signatures":[{"sig":"` +
		base64.URLEncoding.EncodeToString(signature) + `"}]}}`)
}

// TestUnitReaderDocuments: Documents returns each record's predicate as
// uploaded and its signatures in standard base64, a bundle's from the
// envelope inside it; leaves out what ByID would not return; reads each
// file once; and refuses more ids than it takes.
func TestUnitReaderDocuments(t *testing.T) {
	w := newWorld(t)
	w.add("envelope", 1, evidenceapi.SubjectArtifact, "libs-local", "open/a.bin")
	w.add("bundle", 2, evidenceapi.SubjectArtifact, "libs-local", "open/b.bin")
	w.add("closed", 3, evidenceapi.SubjectArtifact, "libs-local", "closed/a.bin")
	w.add("revoked", 4, evidenceapi.SubjectArtifact, "libs-local", "open/c.bin")
	w.add("overwritten", 5, evidenceapi.SubjectArtifact, "libs-local", "open/d.bin")
	w.add("fileless", 6, evidenceapi.SubjectArtifact, "libs-local", "open/e.bin")
	w.files.digests["libs-local"]["open/d.bin"] = "sha256 of other content"
	if err := w.recs.Revoke(context.Background(), "revoked", "bob", time.Unix(9999, 0)); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"envelope", "closed", "revoked", "overwritten"} {
		w.files.docs["libs-local/.evidence/"+id+".json"] = envelope(`,"attachments":[{"name":"a","sha256":"bb"}]`)
	}
	w.files.docs["libs-local/.evidence/bundle.json"] = bundle()

	asked := []string{"envelope", "bundle", "closed", "revoked", "overwritten", "fileless", "missing", "envelope", "bundle"}
	docs, err := w.r.Documents(reads(), asked)
	if err != nil || len(docs) != 3 {
		t.Fatalf("Documents = %d documents, %v; want envelope, bundle and revoked", len(docs), err)
	}
	std := base64.StdEncoding.EncodeToString(signature)
	for id, want := range map[string][]evidenceapi.Signature{
		"envelope": {{KeyID: "first", Sig: std}, {Sig: base64.StdEncoding.EncodeToString([]byte("second"))}},
		"revoked":  {{KeyID: "first", Sig: std}, {Sig: base64.StdEncoding.EncodeToString([]byte("second"))}},
		"bundle":   {{Sig: std}},
	} {
		doc, ok := docs[id]
		if !ok || !slices.Equal(doc.Signatures, want) {
			t.Errorf("signatures of %s = %+v, %v; want %+v", id, doc.Signatures, ok, want)
		}
		// Byte for byte what the statement holds.
		if string(doc.Predicate) != `{"count":12345678901234567890,"note":"<a&b>"}` {
			t.Errorf("predicate of %s = %s", id, doc.Predicate)
		}
	}
	if strings.ContainsAny(std, "-_") || !strings.ContainsAny(std, "+/") || !strings.HasSuffix(std, "=") {
		t.Fatalf("the signature's standard base64 %q does not tell the alphabets apart", std)
	}
	// Asked twice, opened once; never opened for a caller not shown the record.
	for name, want := range map[string]int{
		"libs-local/.evidence/envelope.json": 1, "libs-local/.evidence/bundle.json": 1,
		"libs-local/.evidence/revoked.json": 1, "libs-local/.evidence/fileless.json": 1,
		"libs-local/.evidence/closed.json": 0, "libs-local/.evidence/overwritten.json": 0,
	} {
		if w.files.opened[name] != want {
			t.Errorf("%s opened %d times, want %d", name, w.files.opened[name], want)
		}
	}
	if docs, err := w.r.Documents(reads(), nil); err != nil || len(docs) != 0 {
		t.Errorf("Documents of no id = %v, %v", docs, err)
	}

	// The limit counts the ids as given.
	many := make([]string, evidenceapi.MaxDocuments)
	for i := range many {
		many[i] = "envelope"
	}
	if docs, err := w.r.Documents(reads(), many); err != nil || len(docs) != 1 {
		t.Errorf("Documents of %d ids = %d documents, %v", len(many), len(docs), err)
	}
	clear(w.files.opened)
	if docs, err := w.r.Documents(reads(), append(many, "bundle")); !errors.Is(err, kernel.ErrInvalid) || docs != nil ||
		len(w.files.opened) != 0 {
		t.Errorf("Documents of %d ids = %v, %v; want kernel.ErrInvalid and no read", len(many)+1, docs, err)
	}

	// A stored file that no longer parses, or cannot be read to its end,
	// is the store's failure, not a document the caller sent.
	for name, content := range map[string][]byte{
		"not JSON":               []byte("not JSON"),
		"an envelope of nothing": []byte(`{"payloadType":"application/vnd.in-toto+json","payload":"e30=","signatures":[{"sig":"c2ln"}]}`),
		"a broken bundle":        []byte(`{"mediaType":"application/vnd.dev.sigstore.bundle.v0.3+json"}`),
	} {
		w.files.docs["libs-local/.evidence/envelope.json"] = content
		_, err := w.r.Documents(reads(), []string{"envelope"})
		if !errors.Is(err, kernel.ErrStore) || errors.Is(err, kernel.ErrInvalid) {
			t.Errorf("%s: %v, want kernel.ErrStore alone", name, err)
		}
	}
	w.files.docs["libs-local/.evidence/envelope.json"] = envelope("")
	w.files.broken["libs-local/.evidence/envelope.json"] = true
	if _, err := w.r.Documents(reads(), []string{"envelope"}); !errors.Is(err, kernel.ErrStore) {
		t.Errorf("a file cut short: %v, want kernel.ErrStore", err)
	}
}

// TestUnitReaderNamesARemoteByItsCache: a search and a count of a remote
// repository's cache ("<key>-cache") are those of the repository, whose
// key its records carry; a repository that has such a key as its own
// keeps it, and the cache of a repository that is not remote names
// nothing (#2783, LIFE-01b).
func TestUnitReaderNamesARemoteByItsCache(t *testing.T) {
	w := newWorld(t)
	w.repos.classes["up"] = "remote"
	w.repos.classes["own-cache"] = "local"
	w.add("r1", 1, evidenceapi.SubjectArtifact, "up", "pkg/a.bin")
	w.add("r2", 2, evidenceapi.SubjectArtifact, "own-cache", "pkg/a.bin")
	w.add("r3", 3, evidenceapi.SubjectArtifact, "libs-local", "open/a.bin")
	for key, want := range map[string][]string{
		"up": {"r1"}, "up-cache": {"r1"}, "own-cache": {"r2"}, "libs-local-cache": nil, "nowhere-cache": nil,
	} {
		got, _, err := w.r.Search(admin(), evidenceapi.Query{Repository: key}, kernel.Page{})
		if err != nil || !slices.Equal(ids(got), want) {
			t.Errorf("a search of %s = %v, %v; want %v", key, ids(got), err, want)
		}
		if n, err := w.r.Count(admin(), evidenceapi.Query{Repository: key}); err != nil || n != len(want) {
			t.Errorf("a count of %s = %d, %v; want %d", key, n, err, len(want))
		}
	}
	w.repos.err = errBroken
	if _, _, err := w.r.Search(admin(), evidenceapi.Query{Repository: "up-cache"}, kernel.Page{}); !errors.Is(err, errBroken) {
		t.Errorf("a search of a cache over a failing repository read = %v", err)
	}
	if _, err := w.r.Count(admin(), evidenceapi.Query{Repository: "up-cache"}); !errors.Is(err, errBroken) {
		t.Errorf("a count of a cache over a failing repository read = %v", err)
	}
}

// names resolves a reserved type's id as resolve.Subjects does, by
// "<type> <id> <repository> <project>".
type names struct {
	of  map[string]artifactsapi.EvidenceSubject
	err error
}

func (n names) Reserved(_ context.Context, entityType, id, repository, project string) (artifactsapi.EvidenceSubject, error) {
	if n.err != nil {
		return artifactsapi.EvidenceSubject{}, n.err
	}
	s, ok := n.of[entityType+" "+id+" "+repository+" "+project]
	if !ok {
		return artifactsapi.EvidenceSubject{}, fmt.Errorf("%s %s: %w", entityType, id, kernel.ErrNotFound)
	}
	return s, nil
}

func (names) BuildRepository(project string) string { return project + "builds" }

// TestUnitReaderResolvesReservedTypes: a query by a reserved entity type
// finds the evidence of the file its id names, or with no id that of every
// subject the type is stored as; one that names nothing matches nothing,
// and a free type stays the record's own.
func TestUnitReaderResolvesReservedTypes(t *testing.T) {
	w := newWorld(t)
	w.repos.classes["p1-builds"] = "local"
	w.add("file", 1, evidenceapi.SubjectArtifact, "libs-local", "a.jar")
	w.add("lead", 2, evidenceapi.SubjectPackage, "libs-local", "pkg-1.0.jar")
	w.add("run", 3, evidenceapi.SubjectBuild, "builds", "app/7.json")
	w.add("other run", 4, evidenceapi.SubjectBuild, "p1-builds", "app/7.json")
	w.put(evidenceapi.Evidence{
		ID: "sbom", Path: ".evidence/sbom.json", CreatedAt: time.Unix(300, 0),
		Subject: evidenceapi.Subject{
			Type: evidenceapi.SubjectEntity, Repository: "libs-local", Path: ".entities/sbom/aa/app-1", SHA256: "d",
			EntityType: "sbom", EntityID: "app-1",
		},
	})
	const bundles, alpha = "release-bundles-v2", "alpha-release-bundles-v2"
	w.repos.classes[bundles], w.repos.classes[alpha] = "local", "local"
	w.add("one", 6, evidenceapi.SubjectReleaseBundle, bundles, "app/1/release-bundle.json.evd")
	w.add("two", 7, evidenceapi.SubjectReleaseBundle, bundles, "app/2/release-bundle.json.evd")
	w.add("alpha's", 8, evidenceapi.SubjectReleaseBundle, alpha, "app/1/release-bundle.json.evd")
	version := func(id string) evidenceapi.Query {
		return evidenceapi.Query{EntityType: "release-bundle-version", EntityID: id}
	}
	scoped := func(q evidenceapi.Query, repository, project, application string) evidenceapi.Query {
		q.Repository, q.Project, q.Application = repository, project, application
		return q
	}
	elsewhere := version("app/1")
	elsewhere.Path = "app/2/release-bundle.json.evd"
	resolver := names{of: map[string]artifactsapi.EvidenceSubject{
		"artifact a.jar libs-local ":             {Repository: "libs-local", Path: "a.jar"},
		"artifact pkg-1.0.jar libs-local ":       {Repository: "libs-local", Path: "pkg-1.0.jar"},
		"package-version pkg/versions/1.0 virt ": {Repository: "libs-local", Path: "pkg-1.0.jar"},
		"build-version app/7  ":                  {Repository: "builds", Path: "app/7.json"},
		"build-version app/7  p1-":               {Repository: "p1-builds", Path: "app/7.json"},
		"artifact unread.jar libs-local ":        {Repository: "libs-local", Path: "unread.jar"},
		"build-version app/7 builds ":            {Repository: "builds", Path: "app/7.json"},
	}}
	w.r.Names = resolver
	for _, tc := range []struct {
		name string
		q    evidenceapi.Query
		want []string
	}{
		{"an artifact", evidenceapi.Query{EntityType: "artifact", EntityID: "a.jar", Repository: "libs-local"}, []string{"file"}},
		{"an artifact that leads a package", evidenceapi.Query{EntityType: "artifact", EntityID: "pkg-1.0.jar", Repository: "libs-local"}, []string{"lead"}},
		{"every artifact", evidenceapi.Query{EntityType: "artifact", Repository: "libs-local"}, []string{"lead", "file"}},
		{"a package through a virtual repository", evidenceapi.Query{EntityType: "package-version", EntityID: "pkg/versions/1.0", Repository: "virt"}, []string{"lead"}},
		{"every package", evidenceapi.Query{EntityType: "package-version", Repository: "libs-local"}, []string{"lead"}},
		{"a build", evidenceapi.Query{EntityType: "build-version", EntityID: "app/7"}, []string{"run"}},
		{"a build in its own repository", evidenceapi.Query{EntityType: "build-version", EntityID: "app/7", Repository: "builds"}, []string{"run"}},
		{"a build in another repository", evidenceapi.Query{EntityType: "build-version", EntityID: "app/7", Repository: "libs-local"}, nil},
		{"a project's build", evidenceapi.Query{EntityType: "build-version", EntityID: "app/7", Project: "p1-"}, []string{"other run"}},
		{"every build of a project", evidenceapi.Query{EntityType: "build-version", Project: "p1-"}, []string{"other run"}},
		{"a build of an application", evidenceapi.Query{EntityType: "build-version", Application: "shop"}, nil},
		{"a missing artifact", evidenceapi.Query{EntityType: "artifact", EntityID: "none.jar", Repository: "libs-local"}, nil},
		{"an artifact without evidence", evidenceapi.Query{EntityType: "artifact", EntityID: "unread.jar", Repository: "libs-local"}, nil},
		{"an artifact at another path", evidenceapi.Query{EntityType: "artifact", EntityID: "a.jar", Repository: "libs-local", Path: "b.jar"}, nil},
		{"a free entity", evidenceapi.Query{EntityType: "sbom", EntityID: "app-1"}, []string{"sbom"}},
		{"every entity of a free type", evidenceapi.Query{EntityType: "sbom"}, []string{"sbom"}},
		{"a type of a later phase", evidenceapi.Query{EntityType: "application-version"}, nil},
		{"a release bundle version", version("app/1"), []string{"one"}},
		{"one of the default project", scoped(version("app/1"), "", "default", ""), []string{"one"}},
		{"one of a project", scoped(version("app/1"), "", "alpha", ""), []string{"alpha's"}},
		{"one in its own repository", scoped(version("app/1"), bundles, "", ""), []string{"one"}},
		{"one in another repository", scoped(version("app/1"), alpha, "", ""), nil},
		{"one of an application", scoped(version("app/1"), "", "", "shop"), nil},
		{"one that is not recorded", version("app/9"), nil},
		{"one whose id is malformed", version("app/1/2"), nil},
		{"one at another path", elsewhere, nil},
		{"every version of no project", version(""), []string{"two", "one"}},
		{"every version of a project", scoped(version(""), "", "alpha", ""), []string{"alpha's"}},
	} {
		list, next, err := w.r.Search(admin(), tc.q, kernel.Page{})
		if err != nil || next != "" || !slices.Equal(ids(list), tc.want) {
			t.Errorf("%s: %v, %q, %v; want %v", tc.name, ids(list), next, err, tc.want)
		}
		if n, err := w.r.Count(admin(), tc.q); err != nil || n != len(tc.want) {
			t.Errorf("%s: count %d, %v; want %d", tc.name, n, err, len(tc.want))
		}
	}

	// A caller without Read on the version is told the same whether or not it
	// exists, and a list of every version leaves out what it may not read.
	for _, id := range []string{"app/1", "app/9"} {
		_, _, err := w.r.Search(reads(), version(id), kernel.Page{})
		_, counted := w.r.Count(reads(), version(id))
		if !errors.Is(err, evidenceapi.ErrSubjectNotFound) || !errors.Is(counted, evidenceapi.ErrSubjectNotFound) {
			t.Errorf("%s without Read: %v and %v, want ErrSubjectNotFound", id, err, counted)
		}
	}
	if n, err := w.r.Count(reads(), version("")); err != nil || n != 0 {
		t.Errorf("every version without Read: %d, %v; want none", n, err)
	}

	reserved := evidenceapi.Query{EntityType: "artifact", EntityID: "a.jar", Repository: "libs-local"}
	for name, err := range map[string]error{
		"a malformed id": kernel.ErrInvalid, "a kind that is not served": resolve.ErrUnserved,
	} {
		w.r.Names = names{err: err}
		if n, err := w.r.Count(admin(), reserved); err != nil || n != 0 {
			t.Errorf("%s: %d, %v; want none", name, n, err)
		}
	}
	w.r.Names = names{err: errBroken}
	if _, err := w.r.Count(admin(), reserved); !errors.Is(err, errBroken) {
		t.Errorf("a failing port: %v", err)
	}
	w.r.Names = nil
	if n, err := w.r.Count(admin(), reserved); err != nil || n != 0 {
		t.Errorf("without a resolver: %d, %v; want none", n, err)
	}
}

// TestUnitReaderBySubjects: the evidence of each subject, newest first, that
// the caller may read, about the content asked for and the content its path
// holds now, with q's filters; a subject without any has no entry. A cache's
// key finds what is recorded under its remote repository, and the answer has
// the key that was asked for. More than MaxDocuments subjects are refused,
// and that many are one read of the store.
func TestUnitReaderBySubjects(t *testing.T) {
	w := newWorld(t)
	w.repos.classes["up"] = "remote"
	ref := func(repository, path string) evidenceapi.SubjectRef {
		return evidenceapi.SubjectRef{Repository: repository, Path: path, SHA256: digestOf(path)}
	}
	w.add("a1", 1, evidenceapi.SubjectArtifact, "libs-local", "open/a.bin")
	w.add("a2", 2, evidenceapi.SubjectArtifact, "libs-local", "open/a.bin")
	w.add("b1", 3, evidenceapi.SubjectArtifact, "libs-local", "open/b.bin")
	w.add("closed", 4, evidenceapi.SubjectArtifact, "libs-local", "closed/c.bin")
	w.add("unasked", 5, evidenceapi.SubjectArtifact, "libs-local", "open/d.bin")
	w.add("cached", 6, evidenceapi.SubjectArtifact, "up", "e.bin")
	if err := w.recs.Revoke(t.Context(), "a1", "rita", time.Unix(999, 0)); err != nil {
		t.Fatal(err)
	}
	a, b, closed, cached := ref("libs-local", "open/a.bin"), ref("libs-local", "open/b.bin"), ref("libs-local", "closed/c.bin"), ref("up-cache", "e.bin")
	// The path of a holds another content than this one.
	old := evidenceapi.SubjectRef{Repository: "libs-local", Path: "open/a.bin", SHA256: "overwritten"}
	none := ref("libs-local", "open/none.bin")
	asked := []evidenceapi.SubjectRef{a, b, closed, old, none, cached, ref("up", "e.bin"), a}

	for _, c := range []struct {
		name string
		ctx  context.Context
		q    evidenceapi.Query
		want map[evidenceapi.SubjectRef][]string
	}{
		{"who may read all", admin(), evidenceapi.Query{}, map[evidenceapi.SubjectRef][]string{
			a: {"a2"}, b: {"b1"}, closed: {"closed"}, cached: {"cached"}, ref("up", "e.bin"): {"cached"},
		}},
		{"who may read a folder", reads(), evidenceapi.Query{}, map[evidenceapi.SubjectRef][]string{a: {"a2"}, b: {"b1"}}},
		{"with revoked", reads(), evidenceapi.Query{IncludeRevoked: true}, map[evidenceapi.SubjectRef][]string{a: {"a2", "a1"}, b: {"b1"}}},
		{
			"oldest first", reads(),
			evidenceapi.Query{IncludeRevoked: true, Order: evidenceapi.Order{Ascending: true}},
			map[evidenceapi.SubjectRef][]string{a: {"a1", "a2"}, b: {"b1"}},
		},
		{"by a filter that keeps none", admin(), evidenceapi.Query{PredicateSlug: "other"}, map[evidenceapi.SubjectRef][]string{}},
	} {
		found, err := w.r.BySubjects(c.ctx, asked, c.q)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		got := map[evidenceapi.SubjectRef][]string{}
		for s, list := range found {
			for _, e := range list {
				got[s] = append(got[s], e.ID)
			}
		}
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}

	w.files.digests["libs-local"]["open/a.bin"] = "overwritten"
	if found, err := w.r.BySubjects(admin(), asked, evidenceapi.Query{}); err != nil || len(found[a])+len(found[old]) != 0 {
		t.Errorf("after an overwrite: %v, %v; want none about a", found, err)
	}
	if found, err := w.r.BySubjects(admin(), nil, evidenceapi.Query{}); err != nil || len(found) != 0 {
		t.Errorf("no subject: %v, %v; want nothing", found, err)
	}

	many := make([]evidenceapi.SubjectRef, evidenceapi.MaxDocuments+1)
	for i := range many {
		many[i] = ref("libs-local", fmt.Sprintf("open/%d.bin", i))
	}
	if _, err := w.r.BySubjects(admin(), many, evidenceapi.Query{}); !errors.Is(err, kernel.ErrInvalid) {
		t.Errorf("%d subjects: %v, want invalid", len(many), err)
	}
	counted := &counting{Records: w.r.Store}
	w.r.Store = counted
	if _, err := w.r.BySubjects(admin(), many[1:], evidenceapi.Query{}); err != nil || counted.reads != 1 {
		t.Errorf("%d subjects: %v in %d reads of the store, want one", len(many)-1, err, counted.reads)
	}
	if _, err := w.r.BySubjects(t.Context(), asked, evidenceapi.Query{}); !errors.Is(err, kernel.ErrForbidden) {
		t.Errorf("without a decider: %v, want forbidden", err)
	}
	w.r.Store = failing{err: errBroken}
	if _, err := w.r.BySubjects(admin(), asked, evidenceapi.Query{}); !errors.Is(err, errBroken) {
		t.Errorf("a failing store: %v", err)
	}
	w.repos.err = errBroken
	if _, err := w.r.BySubjects(admin(), asked, evidenceapi.Query{}); !errors.Is(err, errBroken) {
		t.Errorf("a failing repository read: %v", err)
	}
}

// endless is a store whose every page is full of records about the one file
// and is followed by another, until it has given left records.
type endless struct {
	port.EvidenceStore
	path  string
	left  int
	pages int
}

func (s *endless) EvidenceRecords() port.EvidenceStore { return s }

func (s *endless) Search(_ context.Context, _ evidenceapi.Query, p kernel.Page) ([]evidenceapi.Evidence, string, error) {
	s.pages++
	out := make([]evidenceapi.Evidence, min(p.Limit, s.left))
	for i := range out {
		out[i] = evidenceapi.Evidence{
			ID: fmt.Sprint(s.left - i),
			Subject: evidenceapi.Subject{
				Type: evidenceapi.SubjectArtifact, Repository: "libs-local", Path: s.path, SHA256: digestOf(s.path),
			},
		}
	}
	if s.left -= len(out); s.left == 0 {
		return out, "", nil
	}
	return out, "more", nil
}

// TestUnitReaderBySubjectsRecords: MaxSubjectRecords records are returned,
// and one more is refused. The store is read no further than it takes to
// know, and records the caller may not read do not count.
func TestUnitReaderBySubjectsRecords(t *testing.T) {
	const most = evidenceapi.MaxSubjectRecords
	for _, c := range []struct {
		name, path  string
		ctx         context.Context
		held, pages int
		want        int
		err         error
	}{
		{"as many as are returned", "open/a.bin", reads(), most, most / kernel.MaxLimit, most, nil},
		{"one more", "open/a.bin", reads(), most + 1, most/kernel.MaxLimit + 1, 0, evidenceapi.ErrTooManyRecords},
		{"far more", "open/a.bin", reads(), 10 * most, most/kernel.MaxLimit + 1, 0, evidenceapi.ErrTooManyRecords},
		{"more that may not be read", "closed/a.bin", reads(), 2 * most, 2 * most / kernel.MaxLimit, 0, nil},
	} {
		w := newWorld(t)
		w.files.digests["libs-local"] = map[string]string{c.path: digestOf(c.path)}
		store := &endless{path: c.path, left: c.held}
		w.r.Store = store
		about := evidenceapi.SubjectRef{Repository: "libs-local", Path: c.path, SHA256: digestOf(c.path)}
		found, err := w.r.BySubjects(c.ctx, []evidenceapi.SubjectRef{about}, evidenceapi.Query{})
		if !errors.Is(err, c.err) || len(found[about]) != c.want || store.pages != c.pages {
			t.Errorf("%s: %d records and %v after %d pages, want %d and %v after %d",
				c.name, len(found[about]), err, store.pages, c.want, c.err, c.pages)
		}
	}
}

// counting counts how often a store's records are asked for.
type counting struct {
	reader.Records
	reads int
}

func (c *counting) EvidenceRecords() port.EvidenceStore {
	c.reads++
	return c.Records.EvidenceRecords()
}
