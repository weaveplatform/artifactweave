package remote_test

import (
	"errors"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/upstream/fakeupstream"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote/source"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// TestAccPolicyHardFailure: a hardFail remote that cannot reach its upstream
// for a file it holds no copy of fails with a HardFailure naming the remote
// and the path, which still unwraps to the connectivity failure; without
// hardFail, for an upstream's HTTP answer, for a document 7.x keeps in
// memory, and for an upstream already assumed offline, the failure is as
// before (#2515; RemoteRepoBase.handleGenericException, 7.161.26).
func TestAccPolicyHardFailure(t *testing.T) {
	for _, tc := range []struct {
		name     string
		hard     bool
		resource fakeupstream.Resource
		metadata bool
		want     bool
	}{
		{"unreachable", true, fakeupstream.Resource{Fault: fakeupstream.Fault{DropConnection: true}}, false, true},
		{"unreachable without hardFail", false, fakeupstream.Resource{Fault: fakeupstream.Fault{DropConnection: true}}, false, false},
		{"an upstream 503", true, fakeupstream.Resource{Status: 503}, false, false},
		{"a document kept in memory", true, fakeupstream.Resource{Fault: fakeupstream.Fault{DropConnection: true}}, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := policyFixture(t)
			w.up.Set("/file.txt", tc.resource)
			q := w.request("file.txt", source.ResourceKindArtifact)
			q.Resource.NoCacheFile = tc.metadata
			q.Repo.HardFail = ptr(tc.hard)
			_, err := w.read(q)
			var hard *source.HardFailure
			var failure *source.HTTPError
			if errors.As(err, &hard) != tc.want || !errors.As(err, &failure) {
				t.Fatalf("hard failure %v: %v", tc.want, err)
			}
			if tc.want && (hard.Repo != w.c.Key || hard.Path != "file.txt" ||
				hard.Error() != w.c.Key+": Error in getting information for 'file.txt'.") {
				t.Fatalf("hard failure %+v: %q", hard, hard.Error())
			}
		})
	}
	// Once the failures have the upstream assumed offline, a file read is
	// not asked of it, and misses as an offline remote's does.
	w := policyFixture(t)
	q := w.request("file.txt", source.ResourceKindArtifact)
	q.Repo.HardFail = ptr(true)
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
	if _, err := w.read(q); !errors.Is(err, kernel.ErrNotFound) || errors.As(err, new(*source.HardFailure)) {
		t.Fatalf("assumed offline: %v", err)
	}
}
