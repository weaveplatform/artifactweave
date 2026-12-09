package execute

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/workers/core/model"
)

// fakeReach is a project's reach over a map of repository keys to the
// projects that reach them; a key missing from it is no repository, and
// err answers every call.
type fakeReach struct {
	repos map[string][]string
	err   error
}

func (r fakeReach) Includes(_ context.Context, project, key string) (bool, error) {
	if r.err != nil {
		return false, r.err
	}
	reached, ok := r.repos[key]
	if !ok {
		return false, fmt.Errorf("repository %q: %w", key, kernel.ErrNotFound)
	}
	for _, p := range reached {
		if p == project {
			return true, nil
		}
	}
	return false, nil
}

// TestUnitEngineProjectReach: a project worker of a repository action runs
// only for a repository its project reaches, whatever its anyLocal says;
// a removed repository is judged by the owner its event recorded. A
// platform worker, a run with no target and a build action are not
// limited. A reach that cannot be told is ErrRetry, and an engine without
// Reach runs a project worker for no repository.
func TestUnitEngineProjectReach(t *testing.T) {
	f := newFixture(t, nil)
	f.engine.d.Reach = fakeReach{repos: map[string][]string{
		"p1-libs": {"p1"}, "p2-shared": {"p2", "p1"}, "p2-libs": {"p2"}, "plat-libs": nil,
	}}
	ctx := t.Context()
	anyLocal := model.WorkerFilter{Present: true, AnyLocal: yes()}
	project := f.save(t, model.Worker{Key: "pw", Action: "BEFORE_DOWNLOAD", Enabled: true, ProjectKey: "p1", Filter: anyLocal})
	platform := f.save(t, model.Worker{Key: "gw", Action: "BEFORE_DOWNLOAD", Enabled: true, Filter: anyLocal})
	unfiltered := f.save(t, model.Worker{Key: "ad", Action: "AFTER_DELETE", Enabled: true, ProjectKey: "p1"})
	build := f.save(t, model.Worker{Key: "bw", Action: "BEFORE_BUILD_INFO_SAVE", Enabled: true, ProjectKey: "p1"})
	generic := f.save(t, model.Worker{Key: "ge", Action: "GENERIC_EVENT", Enabled: true, ProjectKey: "p1"})

	runs := func(w model.Worker, target *Target) bool {
		t.Helper()
		before := f.sandbox.count()
		out, err := f.engine.Run(ctx, w, model.TriggerEvent, json.RawMessage(`{}`), RunOptions{Target: target})
		if err != nil {
			t.Fatalf("%s for %+v: %v", w.Key, target, err)
		}
		return out.Ran && f.sandbox.count() == before+1
	}
	local := func(key, owner string) *Target {
		return &Target{RepoKey: key, Class: repo.Local, Path: "a.jar", Owner: owner}
	}
	for key, want := range map[string]bool{"p1-libs": true, "p2-shared": true, "p2-libs": false, "plat-libs": false} {
		if got := runs(project, local(key, "")); got != want {
			t.Errorf("the project worker for %s ran %v, want %v", key, got, want)
		}
		if !runs(platform, local(key, "")) {
			t.Errorf("the platform worker did not run for %s", key)
		}
		// AFTER_DELETE's filter is optional: without one, the project
		// worker still keeps to its project.
		if got := runs(unfiltered, local(key, "")); got != want {
			t.Errorf("the unfiltered project worker for %s ran %v, want %v", key, got, want)
		}
	}
	// A removed repository: the owner its event recorded decides.
	if !runs(unfiltered, local("gone", "p1")) || runs(unfiltered, local("gone", "p2")) || runs(unfiltered, local("gone", "")) {
		t.Error("a removed repository was not judged by its recorded owner")
	}
	if !runs(project, nil) || !runs(build, local("p2-libs", "")) || !runs(generic, local("p2-libs", "")) {
		t.Error("a run without a repository target was limited")
	}

	errDown := errors.New("down")
	f.engine.d.Reach = fakeReach{err: errDown}
	out, err := f.engine.Run(ctx, project, model.TriggerEvent, json.RawMessage(`{}`), RunOptions{Target: local("p1-libs", "")})
	if !errors.Is(err, ErrRetry) || !errors.Is(err, errDown) || out.Ran || out.Decision != model.Proceed {
		t.Fatalf("a reach read failure: %+v %v", out, err)
	}
	f.engine.d.Reach = nil
	if runs(project, local("p1-libs", "p1")) {
		t.Error("an engine without Reach ran a project worker")
	}
	if !runs(platform, local("p1-libs", "")) {
		t.Error("an engine without Reach did not run a platform worker")
	}
}
