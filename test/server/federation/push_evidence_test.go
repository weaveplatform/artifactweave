package federation_test

import (
	"net/http"
	"testing"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
)

// TestAccPushSkipsEvidence: a push replication of a whole repository, read
// by an administrator, sends its files and none of its evidence folder, and
// leaves the target's own evidence folder alone. With syncDeletes the run
// deletes the target's file the source lacks, and still not the target's
// evidence, which the source lacks too.
func TestAccPushSkipsEvidence(t *testing.T) {
	t.Parallel()
	for _, backend := range []string{"sqlite", "postgres"} {
		for name, deletes := range map[string]bool{"syncDeletes off": false, "syncDeletes on": true} {
			t.Run(backend+"/"+name, func(t *testing.T) {
				t.Parallel()
				qualifyPushSkipsEvidence(t, newPushBackendWorld(t, backend), deletes)
			})
		}
	}
}

func qualifyPushSkipsEvidence(t *testing.T, w *pushWorld, deletes bool) {
	t.Helper()
	const (
		sourceEvidence = ".evidence/aa/source.json"
		targetEvidence = ".evidence/bb/target.json"
	)
	w.request(w.source, http.MethodPut, itemRoute("source", "selected/file.bin"), "source file", http.StatusCreated)
	if err := w.runtime.Artifacts.API().EvidenceFiles.Put(t.Context(), artifactsapi.EvidenceFile{
		Repository: "source", Path: sourceEvidence, Content: []byte("source evidence"), CreatedBy: "evidence",
	}); err != nil {
		t.Fatal("store the source's evidence file", err)
	}
	w.request(w.target, http.MethodPut, itemRoute("target", "stale.bin"), "target only", http.StatusCreated)
	w.request(w.target, http.MethodPut, pushEvidenceFixture+"target/"+targetEvidence, "target evidence", http.StatusCreated)

	w.configure("**", "", deletes, true)
	push, run := w.startAs("admin", "whole-repository", "")
	items := w.finish(push, run)
	sent := false
	for _, item := range items {
		if item.Outcome != model.PushSucceeded {
			t.Fatal("an item of the push did not succeed", item.Path, item.Outcome, item.Reason)
		}
		if artifactsapi.IsEvidencePath(item.Path) {
			t.Error("the push acted on an evidence path", item.Path, item.Action)
		}
		sent = sent || item.Path == "selected/file.bin"
	}
	if !sent {
		t.Fatal("the push did not send the source's file", len(items))
	}

	if data, _ := w.request(w.target, http.MethodGet, itemRoute("target", "selected/file.bin"), "", http.StatusOK); string(data) != "source file" {
		t.Error("the target's copy of the file differs")
	}
	w.request(w.target, http.MethodGet, itemRoute("target", sourceEvidence), "", http.StatusNotFound)
	if data, _ := w.request(w.target, http.MethodGet, itemRoute("target", targetEvidence), "", http.StatusOK); string(data) != "target evidence" {
		t.Error("the target's evidence file changed")
	}
	if data, _ := w.request(w.source, http.MethodGet, itemRoute("source", sourceEvidence), "", http.StatusOK); string(data) != "source evidence" {
		t.Error("the source's evidence file changed")
	}
	// The stale file shows that syncDeletes did delete what it should.
	stale := http.StatusOK
	if deletes {
		stale = http.StatusNotFound
	}
	w.request(w.target, http.MethodGet, itemRoute("target", "stale.bin"), "", stale)
}
