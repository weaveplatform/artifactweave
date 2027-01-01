package app

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/api/accessapitest"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
)

// TestUnitContentStoreWithholdsOncePerRequest: the handlers' store says of a
// project-scoped remote without a share that its files may be read by no
// one, the answer holds for the request that had it, and no store stays no
// store, which the handlers compare with nil.
func TestUnitContentStoreWithholdsOncePerRequest(t *testing.T) {
	if newContentStore(nil, nil) != nil {
		t.Fatal("a store out of none")
	}
	db, on := inmem.New(), true
	for _, c := range []repo.Config{
		{Key: "alpha-npm", Class: repo.Local, PackageType: repo.NPM, ProjectKey: "alpha"},
		{Key: "beta-npm", Class: repo.Remote, PackageType: repo.NPM, ProjectKey: "beta", ProjectScopedReadUpstream: &on, UpstreamRepoKey: "alpha-npm"},
	} {
		if err := db.Repos().Create(t.Context(), *repo.Defaults(&c)); err != nil {
			t.Fatal(err)
		}
	}
	projects := &accessapitest.Projects{
		Projects: map[string]accessapitest.Project{"alpha": {Incarnation: "alpha-1"}, "beta": {Incarnation: "beta-1"}},
		Shares:   map[string][]string{"alpha-npm": {"beta"}},
		Modes:    map[string]string{"alpha-npm": "READ_ONLY_PROXIED"},
	}
	st := newContentStore(db, projects)
	var unshare bool
	h := decideSharesOnce(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		before, err := st.Repos().Get(r.Context(), "beta-npm")
		if err != nil {
			t.Error(err)
		}
		if unshare {
			delete(projects.Shares, "alpha-npm")
		}
		after, err := st.Repos().Get(r.Context(), "beta-npm")
		if err != nil || after.Withheld != before.Withheld {
			t.Errorf("one request was told %v and then %v: %v", before.Withheld, after.Withheld, err)
		}
		if before.Withheld {
			w.WriteHeader(http.StatusForbidden)
		}
	}))
	ask := func() int {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
		return rec.Code
	}
	unshare = true
	if code := ask(); code != http.StatusOK {
		t.Errorf("while shared: %d", code)
	}
	if code := ask(); code != http.StatusForbidden {
		t.Errorf("the request after the unshare: %d", code)
	}
}
