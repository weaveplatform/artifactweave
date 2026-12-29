package reader_test

import (
	"context"
	"errors"
	"fmt"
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

type world struct {
	t     *testing.T
	recs  port.EvidenceStore
	repos *lookup
	r     reader.Reader
}

func newWorld(t *testing.T) *world {
	repos := &lookup{classes: map[string]string{"libs-local": "local", "builds": "local"}, asked: map[string]int{}}
	st := evinmem.New(memtx.New())
	return &world{t: t, recs: st.EvidenceRecords(), repos: repos, r: reader.Reader{Store: st, Repositories: repos}}
}

// add stores a record n minutes after the epoch about path in repo.
func (w *world) add(id string, n int, st evidenceapi.SubjectType, repository, path string) {
	w.t.Helper()
	if err := w.recs.Create(context.Background(), evidenceapi.Evidence{
		ID: id, Subject: evidenceapi.Subject{Type: st, Repository: repository, Path: path},
		CreatedAt: time.Unix(int64(n)*60, 0),
	}); err != nil {
		w.t.Fatal(err)
	}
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

func ids(list []evidenceapi.Evidence) []string {
	out := make([]string, len(list))
	for i, e := range list {
		out[i] = e.ID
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
		return []error{byID, search, count}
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
	if len(w.repos.asked) != 0 {
		t.Errorf("a refused caller reached the repositories: %v", w.repos.asked)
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
	if _, _, err := w.r.Search(admin(), evidenceapi.Query{}, kernel.Page{After: "%"}); !errors.Is(err, kernel.ErrInvalidCursor) {
		t.Errorf("a malformed cursor = %v", err)
	}
	if _, _, err := w.r.Search(admin(), evidenceapi.Query{}, kernel.Page{After: kernel.Cursor("x")}); !errors.Is(err, kernel.ErrInvalidCursor) {
		t.Errorf("another list's cursor = %v", err)
	}
}
