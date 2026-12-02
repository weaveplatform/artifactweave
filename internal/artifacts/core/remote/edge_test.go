package remote_test

import (
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/upstream/fakeupstream"
	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/format"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote/source"
)

// On an edge a remote that is not a Smart Remote answers each read that
// would ask its upstream with 403 and the edge's message, while the cache
// still answers what it holds fresh, and while the upstream is assumed
// offline the read goes on as before. A Smart Remote reads and caches.
func TestAccPolicyEdgeRefusesNonSmartRemotes(t *testing.T) {
	w := policyFixture(t)
	w.up.Set("/held.txt", fakeupstream.Resource{Body: []byte("held")})
	w.up.Set("/new.txt", fakeupstream.Resource{Body: []byte("new")})
	held := w.request("held.txt", source.ResourceKindArtifact)
	w.mustRead(held, "held")
	w.p.EdgeRole = true
	asked := len(w.up.Requests())

	w.mustRead(held, "held")
	_, err := w.read(w.request("new.txt", source.ResourceKindArtifact))
	var rejected *format.RejectionError
	if !errors.As(err, &rejected) || rejected.Status != http.StatusForbidden || rejected.Message != artapi.MsgEdgeRemote {
		t.Fatalf("a read through a non-smart remote: %v", err)
	}
	if len(w.up.Requests()) != asked {
		t.Fatalf("the upstream was asked: %v", w.up.Requests()[asked:])
	}

	state, err := w.db.RemoteCache().State(t.Context(), w.c.Key)
	if err != nil {
		t.Fatal(err)
	}
	state.ConnectionFailures = 10
	state.OfflineUntil = w.clock.Now().Add(time.Hour)
	state.SettingsRevision = "credential-1"
	if err = w.db.RemoteCache().PutState(t.Context(), w.c.Key, state); err != nil {
		t.Fatal(err)
	}
	if _, err := w.read(w.request("new.txt", source.ResourceKindArtifact)); !errors.Is(err, source.ErrAssumedOffline) {
		t.Fatalf("a read while the upstream is not responding: %v", err)
	}

	smart := w.request("new.txt", source.ResourceKindArtifact)
	smart.Repo.ContentSynchronisation = &repo.ContentSynchronisation{Enabled: true}
	w.clock.Advance(2 * time.Hour)
	w.mustRead(smart, "new")
}
