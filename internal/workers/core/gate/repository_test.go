package gate

import (
	"strings"
	"testing"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/workers/core/model"
)

// TestUnitGateRepositoryActions: a BEFORE_REPO_* worker is selected by the
// changed repository's key or class alone; its include and exclude
// patterns, which address paths, do not apply [I]; one whose repoKeys
// leave the repository out is never run.
func TestUnitGateRepositoryActions(t *testing.T) {
	st := newStore()
	create := func(w *model.Worker) { w.Action = artapi.ActionBeforeRepoCreate }
	save(t, st, "a-patterned", model.WorkerFilter{
		Present: true, RepoKeys: []string{"team-libs"}, IncludePatterns: []string{"**/*.jar"}, ExcludePatterns: []string{"**"},
	}, create)
	save(t, st, "b-locals", model.WorkerFilter{Present: true, AnyLocal: on(true)}, create)
	save(t, st, "c-other", model.WorkerFilter{Present: true, RepoKeys: []string{"other"}}, create)
	runner := &fakeRunner{}
	g := New(Deps{Store: st, Runner: runner})
	if err := g.Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !g.Wants(artapi.ActionBeforeRepoCreate, "team-libs", "") || g.Wants(artapi.ActionBeforeRepoUpdate, "team-libs", "") {
		t.Fatal("Wants does not answer by action and repository")
	}
	req := func(key string, class repo.Class) artapi.GateRequest {
		return artapi.GateRequest{
			Action: artapi.ActionBeforeRepoCreate, RepoKey: key, Principal: kernel.Principal{Name: "admin"},
			Payload: artapi.RepositoryPayload{Class: class},
		}
	}
	for _, tc := range []struct {
		key   string
		class repo.Class
		ran   string
	}{
		{"team-libs", repo.Local, "a-patterned,b-locals"},
		{"team-libs", repo.Remote, "a-patterned"},
		{"plain", repo.Virtual, ""},
	} {
		runner.ran = nil
		if _, err := g.Before(t.Context(), req(tc.key, tc.class)); err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(runner.ran, ","); got != tc.ran {
			t.Errorf("%s (%s) ran %q, want %q", tc.key, tc.class, got, tc.ran)
		}
	}
}
