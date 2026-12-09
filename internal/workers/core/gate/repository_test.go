package gate

import (
	"bytes"
	"log/slog"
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

	// A repository about to be created has no owner to read yet, so the
	// project its payload records travels with the target (#2331).
	project := "p1"
	runner.opts = nil
	r := req("p1-libs", repo.Local)
	r.Payload = artapi.RepositoryPayload{Class: repo.Local, Metadata: artapi.RepoMetadata{Project: &project}}
	if _, err := g.Before(t.Context(), r); err != nil {
		t.Fatal(err)
	}
	if len(runner.opts) == 0 || runner.opts[0].Target.Owner != "p1" {
		t.Fatalf("the payload's project did not reach the target: %+v", runner.opts)
	}
}

// TestUnitGateSkipsUnfilteredRepositoryCreate: an enabled BEFORE_REPO_CREATE
// worker stored without the repository filter its action requires (#2301),
// which a save now refuses, is left out of the index with one WARN line
// however often the index refreshes, so it runs for no repository. A
// BEFORE_REPO_UPDATE worker without a filter, which 7.x does not require,
// still runs for every repository. Storing a filter brings the create
// worker back.
func TestUnitGateSkipsUnfilteredRepositoryCreate(t *testing.T) {
	st := newStore()
	save(t, st, "legacy", model.WorkerFilter{}, func(w *model.Worker) { w.Action = artapi.ActionBeforeRepoCreate })
	save(t, st, "updates", model.WorkerFilter{}, func(w *model.Worker) { w.Action = artapi.ActionBeforeRepoUpdate })
	var logs bytes.Buffer
	g := New(Deps{Store: st, Runner: &fakeRunner{}, Log: slog.New(slog.NewTextHandler(&logs, nil))})
	for range 3 {
		if err := g.Refresh(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if g.Has(artapi.ActionBeforeRepoCreate) || g.Wants(artapi.ActionBeforeRepoCreate, "any", "") {
		t.Fatal("an unfiltered BEFORE_REPO_CREATE worker was indexed")
	}
	if !g.Wants(artapi.ActionBeforeRepoUpdate, "any", "") {
		t.Fatal("an unfiltered BEFORE_REPO_UPDATE worker was left out")
	}
	out := logs.String()
	if n := strings.Count(out, "worker=legacy"); n != 1 ||
		!strings.Contains(out, "requires a repository filter") || strings.Contains(out, "updates") {
		t.Fatalf("logged %d lines for legacy:\n%s", n, out)
	}

	w, err := st.Workers().Get(t.Context(), "legacy")
	if err != nil {
		t.Fatal(err)
	}
	w.Filter = model.WorkerFilter{Present: true, AnyLocal: on(true)}
	if err := st.Workers().Update(t.Context(), w); err != nil {
		t.Fatal(err)
	}
	if err := g.Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !g.Wants(artapi.ActionBeforeRepoCreate, "any", "") {
		t.Fatal("a filtered BEFORE_REPO_CREATE worker was left out")
	}
}
