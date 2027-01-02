package evidence_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/evidence"
	evidenceapi "github.com/weaveplatform/artifactweave/internal/evidence/api"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/authority"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/test/server/support"
	"github.com/weaveplatform/artifactweave/test/server/support/harness"
)

// moduleWorld is the evidence module as app builds it, over one store with
// the real access module, token service included, and the real
// repositories.
type moduleWorld struct {
	t      *testing.T
	st     harness.Store
	access *accesstest.Kit
	recs   evidence.Store
	m      *evidence.Module
}

func newModuleWorld(t *testing.T, st harness.Store) *moduleWorld {
	t.Helper()
	support.Seed(t, st)
	recs, ok := st.(evidence.Store)
	if !ok {
		t.Fatal("the composite store is not the evidence module's store")
	}
	kit := accesstest.Over(t, st, accesstest.WithTokens(),
		accesstest.WithProjectRepositories(support.ProjectRepositories(st)))
	m, err := evidence.New(evidence.Deps{Store: recs, Access: kit.API(), Repositories: support.Repositories(st)})
	if err != nil {
		t.Fatal(err)
	}
	return &moduleWorld{t: t, st: st, access: kit, recs: recs, m: m}
}

func (w *moduleWorld) user(name string) {
	w.t.Helper()
	if err := w.st.Users().Create(w.t.Context(), accesstest.User{Name: name, PasswordHash: support.CheapHash}); err != nil {
		w.t.Fatal(err)
	}
}

func (w *moduleWorld) local(key string) {
	w.t.Helper()
	c := repo.Config{Key: key, Class: repo.Local, PackageType: repo.Generic}
	if err := w.st.Repos().Create(w.t.Context(), *repo.Defaults(&c)); err != nil {
		w.t.Fatal(err)
	}
}

// grant gives user the actions on the paths include matches in target, in
// section rt, as a permission of its own under name.
func (w *moduleWorld) grant(name string, rt accessapi.ResourceType, target, include, user string, actions accessapi.Actions) {
	w.t.Helper()
	if err := w.st.Permissions().Create(w.t.Context(), accesstest.Permission{
		Name: name, Resources: map[accessapi.ResourceType]accesstest.Resource{rt: {
			Actions: accesstest.Grants{Users: map[string]accessapi.Actions{user: actions}},
			Targets: map[string]accesstest.Target{target: {Include: []string{include}}},
		}},
	}); err != nil {
		w.t.Fatal(err)
	}
}

// admit authenticates p's credential's owner as the server's middleware
// does and returns the request's context: the principal with the decider
// evaluated now.
func (w *moduleWorld) admit(p kernel.Principal, err error) context.Context {
	w.t.Helper()
	if err != nil {
		w.t.Fatal(err)
	}
	ctx, err := w.access.Authorize(w.t.Context(), p, false)
	if err != nil {
		w.t.Fatal(err)
	}
	return ctx
}

func (w *moduleWorld) password(name string) context.Context {
	w.t.Helper()
	return w.admit(w.access.API().Authenticator.Basic(w.t.Context(), name, "pw"))
}

// current asks AllowCurrent inside a transaction of the store, where a
// write asks it.
func (w *moduleWorld) current(
	ctx context.Context, rt accessapi.ResourceType, target accessapi.Repo, path string, op authority.Operation,
) error {
	return w.st.Tx(ctx, func(ctx context.Context) error {
		return w.m.Authority().AllowCurrent(ctx, rt, target, path, op)
	})
}

// TestAccEvidenceAuthorityIsCurrent: a write is judged by the caller's
// authority inside its transaction. A permission removed after the request
// was admitted refuses it with 403's error, though the request's own
// decider still allows; a token removed after admission refuses it as bad
// credentials; and a build's document is judged in the build section.
func TestAccEvidenceAuthorityIsCurrent(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newModuleWorld(t, st)
		ctx := t.Context()
		w.local("libs-local")
		libs := accessapi.Repo{Key: "libs-local", Class: string(repo.Local)}
		builds := accessapi.Repo{Key: accessapi.BuildInfoRepository, Class: string(repo.Local)}
		const subject = "org/app/1.0/app-1.0.jar"
		a := w.m.Authority()

		w.user("alice")
		w.grant("alice-evidence", accessapi.ResourceArtifact, "libs-local", "org/**", "alice",
			accessapi.ActionRead|accessapi.ActionAnnotate)
		w.grant("alice-builds", accessapi.ResourceBuild, accessapi.BuildInfoRepository, "app/**", "alice",
			accessapi.ActionRead|accessapi.ActionAnnotate)
		alice := w.password("alice")
		for _, c := range []struct {
			name   string
			rt     accessapi.ResourceType
			target accessapi.Repo
			path   string
			op     authority.Operation
			want   error
		}{
			{"create on the subject", accessapi.ResourceArtifact, libs, subject, authority.Create, nil},
			{"read on the subject", accessapi.ResourceArtifact, libs, subject, authority.Read, nil},
			// Read and Annotate are held; Delete is not.
			{"revoke without delete", accessapi.ResourceArtifact, libs, subject, authority.Revoke, kernel.ErrForbidden},
			{"a path outside the grant", accessapi.ResourceArtifact, libs, ".evidence/doc.json", authority.Create, kernel.ErrForbidden},
			{"a build's document", accessapi.ResourceBuild, builds, "app/1.json", authority.Create, nil},
			// The build grant says nothing in the artifact section, and
			// the artifact grant nothing in the build section.
			{"a build path as an artifact", accessapi.ResourceArtifact, builds, "app/1.json", authority.Read, kernel.ErrForbidden},
			{"an artifact path as a build", accessapi.ResourceBuild, libs, subject, authority.Read, kernel.ErrForbidden},
		} {
			if err := a.Allow(alice, c.rt, c.target, c.path, c.op); !errors.Is(err, c.want) {
				t.Errorf("Allow, %s = %v, want %v", c.name, err, c.want)
			}
			if err := w.current(alice, c.rt, c.target, c.path, c.op); !errors.Is(err, c.want) {
				t.Errorf("AllowCurrent, %s = %v, want %v", c.name, err, c.want)
			}
		}

		// The permission goes after alice's request was admitted.
		if err := st.Permissions().Delete(ctx, "alice-evidence"); err != nil {
			t.Fatal(err)
		}
		if err := a.Allow(alice, accessapi.ResourceArtifact, libs, subject, authority.Create); err != nil {
			t.Fatalf("the request's decider changed under it: %v", err)
		}
		if err := w.current(alice, accessapi.ResourceArtifact, libs, subject, authority.Create); !errors.Is(err, kernel.ErrForbidden) {
			t.Fatalf("AllowCurrent after the permission was removed = %v, want forbidden", err)
		}
		// A removal inside the same transaction counts too.
		err := st.Tx(alice, func(ctx context.Context) error {
			if err := st.Permissions().Delete(ctx, "alice-builds"); err != nil {
				return err //nolint:wrapcheck // the test reports it
			}
			return a.AllowCurrent(ctx, accessapi.ResourceBuild, builds, "app/1.json", authority.Create)
		})
		if !errors.Is(err, kernel.ErrForbidden) {
			t.Fatalf("AllowCurrent after a removal in its transaction = %v, want forbidden", err)
		}

		// A token admitted, then removed.
		w.user("bob")
		w.grant("bob-evidence", accessapi.ResourceArtifact, "libs-local", "**", "bob",
			accessapi.ActionRead|accessapi.ActionAnnotate|accessapi.ActionDelete)
		issued, err := w.access.API().Tokens.Issue(ctx, accessapi.TokenRequest{Username: "bob", ForceRevocable: true})
		if err != nil {
			t.Fatal(err)
		}
		bob := w.admit(w.access.API().Authenticator.Token(ctx, issued.AccessToken, ""))
		for _, op := range []authority.Operation{authority.Create, authority.Read, authority.Revoke} {
			if err := w.current(bob, accessapi.ResourceArtifact, libs, subject, op); err != nil {
				t.Fatalf("AllowCurrent with a live token, operation %d = %v", op, err)
			}
		}
		if err := st.Tokens().Delete(ctx, issued.TokenID); err != nil {
			t.Fatal(err)
		}
		err = w.current(bob, accessapi.ResourceArtifact, libs, subject, authority.Create)
		if !errors.Is(err, kernel.ErrBadCredentials) || errors.Is(err, kernel.ErrForbidden) {
			t.Fatalf("AllowCurrent after the token was removed = %v, want bad credentials", err)
		}
		if err := a.Allow(bob, accessapi.ResourceArtifact, libs, subject, authority.Create); err != nil {
			t.Fatalf("the request's decider changed under it: %v", err)
		}
	})
}

// TestAccEvidenceReaderFilters: the published reader returns, counts and
// reveals only evidence whose subject the caller may read. Readable and
// unreadable records alternate across page boundaries and every page but
// the last is full; a permission on every local repository shows the
// records in them; a build's record is judged in the build section; and a
// record whose repository was deleted is hidden from everyone. Every
// subject is a stored file that holds the content its record is about,
// without which no record is shown (TestAccEvidenceSearchAfterOverwrite).
func TestAccEvidenceReaderFilters(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newFileWorld(t, st)
		ctx := t.Context()
		for _, key := range []string{"other-local", "gone-local"} {
			c := repo.Config{Key: key, Class: repo.Local, PackageType: repo.Generic}
			if err := st.Repos().Create(ctx, *repo.Defaults(&c)); err != nil {
				t.Fatal(err)
			}
		}
		w.put("libs-local/open/a.bin", "open")
		w.put("libs-local/closed/a.bin", "closed")
		w.put("other-local/open/a.bin", "open")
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
		add := func(id string, minute int, kind evidenceapi.SubjectType, repository, path, sha string) {
			t.Helper()
			w.insert(evidenceapi.Evidence{
				ID: id, Subject: evidenceapi.Subject{Type: kind, Repository: repository, Path: path, SHA256: sha},
				CreatedAt: time.Unix(int64(minute)*60, 0),
			})
		}
		// Newest first: build, gone, other, r8 ... r1. In libs-local the odd
		// records lie under open/, the even ones under closed/.
		for n := 1; n <= 8; n++ {
			folder := "closed"
			if n%2 == 1 {
				folder = "open"
			}
			add(fmt.Sprintf("r%d", n), n, evidenceapi.SubjectArtifact, "libs-local", folder+"/a.bin", sha256Hex(folder))
		}
		add("other", 10, evidenceapi.SubjectArtifact, "other-local", "open/a.bin", sha256Hex("open"))
		add("gone", 20, evidenceapi.SubjectArtifact, "gone-local", "open/a.bin", sha256Hex("open"))
		add("build", 30, evidenceapi.SubjectBuild, accessapi.BuildInfoRepository, document, digest)
		// The repository goes; its record stays, since no event consumer
		// removes it yet (LIFE-01).
		if err := st.Repos().Delete(ctx, "gone-local"); err != nil {
			t.Fatal(err)
		}

		// erin reads open/ in libs-local and the app builds; frank reads
		// every local repository; carol holds nothing.
		for _, name := range []string{"erin", "frank"} {
			if err := st.Users().Create(ctx, accesstest.User{Name: name, PasswordHash: support.CheapHash}); err != nil {
				t.Fatal(err)
			}
		}
		w.grant("erin-open", accessapi.ResourceArtifact, "libs-local", "open/**", "erin", accessapi.ActionRead)
		w.grant("erin-builds", accessapi.ResourceBuild, accessapi.BuildInfoRepository, "app/**", "erin", accessapi.ActionRead)
		w.grant("frank-locals", accessapi.ResourceArtifact, accessapi.TargetAnyLocal, "**", "frank", accessapi.ActionRead)

		r := w.readers()
		pages := func(ctx context.Context, size int) [][]string {
			t.Helper()
			var out [][]string
			p := kernel.Page{Limit: size}
			for range 50 {
				rows, next, err := r.Search(ctx, evidenceapi.Query{}, p)
				if err != nil {
					t.Fatal(err)
				}
				out = append(out, matchIDs(rows))
				if next == "" {
					return out
				}
				p.After = next
			}
			t.Fatal("the list does not end")
			return nil
		}
		for _, c := range []struct {
			user  string
			size  int
			pages [][]string
		}{
			{"erin", 2, [][]string{{"build", "r7"}, {"r5", "r3"}, {"r1"}}},
			{"erin", 5, [][]string{{"build", "r7", "r5", "r3", "r1"}}},
			{"frank", 4, [][]string{{"other", "r8", "r7", "r6"}, {"r5", "r4", "r3", "r2"}, {"r1"}}},
			{"admin", 6, [][]string{{"build", "other", "r8", "r7", "r6", "r5"}, {"r4", "r3", "r2", "r1"}}},
			{"carol", 2, [][]string{{}}},
		} {
			caller := r.as(c.user)
			if got := pages(caller, c.size); !slices.EqualFunc(got, c.pages, slices.Equal[[]string]) {
				t.Errorf("%s, pages of %d = %v, want %v", c.user, c.size, got, c.pages)
			}
			want := 0
			for _, p := range c.pages {
				want += len(p)
			}
			if n, err := r.Count(caller, evidenceapi.Query{}); err != nil || n != want {
				t.Errorf("%s counts %d, %v; want %d", c.user, n, err, want)
			}
			shown := slices.Concat(c.pages...)
			for _, id := range []string{"build", "gone", "other", "r8", "r7", "r1", "missing"} {
				e, err := r.ByID(caller, id, false)
				switch {
				case slices.Contains(shown, id) && (err != nil || e.ID != id):
					t.Errorf("%s reads %s = %+v, %v", c.user, id, e, err)
				case !slices.Contains(shown, id) &&
					(err == nil || err.Error() != "evidence "+id+": "+kernel.ErrNotFound.Error()):
					// A hidden record and a missing one read alike.
					t.Errorf("%s reads %s = %v, want not found", c.user, id, err)
				}
			}
		}

		// A caller whose permissions were never evaluated is refused.
		bare := kernel.WithPrincipal(ctx, kernel.Principal{Name: "admin", Admin: true})
		if _, _, err := r.Search(bare, evidenceapi.Query{}, kernel.Page{}); !errors.Is(err, kernel.ErrForbidden) {
			t.Errorf("Search without a decider = %v, want forbidden", err)
		}
		if _, err := r.Count(bare, evidenceapi.Query{}); !errors.Is(err, kernel.ErrForbidden) {
			t.Errorf("Count without a decider = %v, want forbidden", err)
		}
		if _, err := r.ByID(bare, "r1", true); !errors.Is(err, kernel.ErrForbidden) {
			t.Errorf("ByID without a decider = %v, want forbidden", err)
		}
	})
}

// TestAccEvidenceBySubjects: the evidence of many files in one call, each
// under the file it is about: what the caller may read, about the content
// asked for, kept by the filters and newest first. A file the caller may not
// read is missing as one without evidence is, and more than MaxDocuments
// files are refused.
func TestAccEvidenceBySubjects(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newFileWorld(t, st)
		ref := func(path, content string) evidenceapi.SubjectRef {
			return evidenceapi.SubjectRef{Repository: "libs-local", Path: path, SHA256: sha256Hex(content)}
		}
		add := func(id string, minute int, s evidenceapi.SubjectRef, slug string, revoked bool) {
			t.Helper()
			e := evidenceapi.Evidence{
				ID: id, PredicateSlug: slug, CreatedAt: time.Unix(int64(minute)*60, 0),
				Subject: evidenceapi.Subject{Type: evidenceapi.SubjectArtifact, Repository: s.Repository, Path: s.Path, SHA256: s.SHA256},
			}
			if revoked {
				e.RevokedAt = time.Unix(int64(minute+1)*60, 0)
			}
			w.insert(e)
		}
		a, b, closed := ref("open/a.bin", "a"), ref("open/b.bin", "b"), ref("closed/c.bin", "c")
		bare, overwritten := ref("open/bare.bin", "bare"), ref("open/a.bin", "before")
		for s, content := range map[evidenceapi.SubjectRef]string{a: "a", b: "b", closed: "c", bare: "bare"} {
			w.put("libs-local/"+s.Path, content)
		}
		add("a1", 1, a, "slsa", false)
		add("a2", 2, a, "sbom", false)
		add("a3", 3, a, "slsa", true)
		add("b1", 4, b, "slsa", false)
		add("c1", 5, closed, "slsa", false)
		add("old", 6, overwritten, "slsa", false)
		if err := st.Users().Create(t.Context(), accesstest.User{Name: "erin", PasswordHash: support.CheapHash}); err != nil {
			t.Fatal(err)
		}
		w.grant("erin-open", accessapi.ResourceArtifact, "libs-local", "open/**", "erin", accessapi.ActionRead)

		r := w.readers()
		asked := []evidenceapi.SubjectRef{a, b, closed, bare, overwritten}
		type answer = map[evidenceapi.SubjectRef][]string
		for _, c := range []struct {
			name, user string
			q          evidenceapi.Query
			want       answer
		}{
			{"an administrator", "admin", evidenceapi.Query{}, answer{a: {"a2", "a1"}, b: {"b1"}, closed: {"c1"}}},
			{"who may read a folder", "erin", evidenceapi.Query{}, answer{a: {"a2", "a1"}, b: {"b1"}}},
			{"who may read nothing", "carol", evidenceapi.Query{}, answer{}},
			{"with revoked", "erin", evidenceapi.Query{IncludeRevoked: true}, answer{a: {"a3", "a2", "a1"}, b: {"b1"}}},
			{"of one slug", "erin", evidenceapi.Query{PredicateSlug: "slsa"}, answer{a: {"a1"}, b: {"b1"}}},
		} {
			found, err := r.BySubjects(r.as(c.user), asked, c.q)
			if err != nil {
				t.Fatalf("%s: %v", c.name, err)
			}
			got := answer{}
			for s, list := range found {
				for _, e := range list {
					got[s] = append(got[s], e.ID)
				}
			}
			if !reflect.DeepEqual(got, c.want) {
				t.Errorf("%s: %v, want %v", c.name, got, c.want)
			}
		}

		many := make([]evidenceapi.SubjectRef, evidenceapi.MaxDocuments+1)
		for i := range many {
			many[i] = ref(fmt.Sprintf("open/%d.bin", i), "x")
		}
		many[0] = a
		if found, err := r.BySubjects(r.as("erin"), many[:evidenceapi.MaxDocuments], evidenceapi.Query{}); err != nil || len(found) != 1 {
			t.Errorf("%d files: %v, %v; want the evidence of one", evidenceapi.MaxDocuments, found, err)
		}
		if _, err := r.BySubjects(r.as("erin"), many, evidenceapi.Query{}); !errors.Is(err, kernel.ErrInvalid) {
			t.Errorf("%d files: %v, want invalid", len(many), err)
		}
	})
}
