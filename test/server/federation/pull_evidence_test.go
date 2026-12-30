package federation_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/internal/federation/core/replication"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// TestAccPullSkipsEvidence: a pull replication of a whole repository, read
// by an administrator, fetches the peer's file and none of its evidence
// folder (P23 ruling R1). The peer's evidence takes no place in a page of
// the listing, so a peer that holds evidence and nothing else, listed one
// row at a time, gives one empty page and the run ends complete (#2784).
func TestAccPullSkipsEvidence(t *testing.T) {
	t.Parallel()
	for _, backend := range []string{"sqlite", "postgres"} {
		for name, only := range map[string]bool{"beside a file": false, "only evidence": true} {
			t.Run(backend+"/"+name, func(t *testing.T) {
				t.Parallel()
				qualifyPullSkipsEvidence(t, newPushBackendWorld(t, backend), only)
			})
		}
	}
}

func qualifyPullSkipsEvidence(t *testing.T, w *pushWorld, only bool) {
	t.Helper()
	const file = "selected/file.bin"
	// The evidence sorts before the file, and is more than a page of the
	// listing below.
	evidence := make([]string, 0, 5)
	for i := range 5 {
		p := fmt.Sprintf(".evidence/%02d/doc.bin", i)
		evidence = append(evidence, p)
		w.request(w.target, http.MethodPut, pushEvidenceFixture+"target/"+p, "peer evidence", http.StatusCreated)
	}
	want := []string{}
	if !only {
		want = append(want, file)
		w.request(w.target, http.MethodPut, itemRoute("target", file), "peer file", http.StatusCreated)
	}
	// What the peer lists is what the pull reads: the evidence is in it.
	if listed, _ := w.request(
		w.target,
		http.MethodGet,
		"/artifactory/api/storage/target?list&deep=1&listFolders=0",
		"",
		http.StatusOK,
	); !strings.Contains(
		string(listed),
		"/"+evidence[0],
	) {
		t.Fatalf("the peer's file list leaves its evidence out: %s", listed)
	}
	configurePullRemote(t, w, map[string]any{"storeArtifactsLocally": true})
	principal, err := w.runtime.Auth.Basic(t.Context(), "admin", "pw")
	if err != nil {
		t.Fatal(err)
	}
	ctx := accessapi.WithCaller(t.Context(), principal, nil)

	// The listing, one row to a page: evidence counted against the limit
	// would fill the first page and leave it empty of anything selected.
	catalog := w.runtime.Artifacts.API().PullSource
	selection := artifactsapi.PullSelection{Include: "**"}
	repository, err := catalog.Repository(ctx, "pull-remote", selection)
	if err != nil {
		t.Fatal("bind the owning remote", err)
	}
	items, next, err := catalog.Items(ctx, repository, selection, kernel.Page{Limit: 1})
	if err != nil || next != "" || len(items) != len(want) || len(items) == 1 && items[0].Path != file {
		t.Fatalf("the first page of one row: %+v next=%q err=%v, want %v and no further page", items, next, err, want)
	}

	w.request(w.source, http.MethodPut, replicationPath+"pull-remote",
		`{"enabled":true,"syncProperties":false,"includePathPrefixPattern":"**"}`, http.StatusCreated)
	targets, err := w.runtime.Store.Replications().ForRepo(t.Context(), "pull-remote")
	if err != nil || len(targets) != 1 {
		t.Fatal("pull target fixture", err)
	}
	driver, err := w.runtime.Federation.Puller()
	if err != nil {
		t.Fatal(err)
	}
	run, err := driver.Start(ctx, replication.PullRequest{
		ID: "evidence-pull", TargetKey: targets[0].Key, TargetRevision: targets[0].Revision,
	}, nil)
	if err != nil {
		t.Fatal("admit the whole-repository pull", err)
	}
	for step := 0; step < 12 && !run.Phase.Terminal(); step++ {
		if run, err = driver.Step(t.Context(), run.Reference, w.fence); err != nil {
			t.Fatal("step the pull", err)
		}
	}
	if run.Phase != model.PullComplete {
		t.Fatal("the pull did not end complete", run.Phase)
	}
	pulled, more, err := w.runtime.Store.PullProgress().Items(t.Context(), run.Reference, false, kernel.Page{Limit: 10})
	if err != nil || more != "" || len(pulled) != len(want) {
		t.Fatalf("the pull's items: %+v more=%q err=%v, want %v", pulled, more, err, want)
	}
	for _, item := range pulled {
		if item.Path != file || item.Outcome != model.PullSucceeded {
			t.Error("the pull acted on", item.Path, item.Action, item.Outcome)
		}
	}
	if !only {
		if _, err := w.runtime.Store.Items().Get(t.Context(), "pull-remote", true, file); err != nil {
			t.Error("the peer's file is not in the cache", err)
		}
	}
	for _, p := range evidence {
		if n := w.bridge.count(http.MethodGet, itemRoute("target", p)); n != 0 {
			t.Error("the pull fetched the peer's evidence", p, n)
		}
		if _, err := w.runtime.Store.Items().Get(t.Context(), "pull-remote", true, p); err == nil {
			t.Error("the cache holds the peer's evidence", p)
		}
		if data, _ := w.request(w.target, http.MethodGet, itemRoute("target", p), "", http.StatusOK); string(data) != "peer evidence" {
			t.Error("the peer's evidence changed", p)
		}
	}
}
