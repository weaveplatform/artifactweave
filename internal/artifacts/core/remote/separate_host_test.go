package remote_test

import (
	"context"
	"net/url"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/upstream/fakeupstream"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote/source"
)

// TestAccPolicySeparateHostKeepsTheAvailabilityApart: failures to reach
// another host never put the upstream in the assumed-offline state, and an
// upstream in it stops no read of the other host.
func TestAccPolicySeparateHostKeepsTheAvailabilityApart(t *testing.T) {
	w := policyFixture(t)
	other := fakeupstream.New(t, fakeupstream.Options{Now: w.clock.Now})
	w.p.Options = func(context.Context, repo.Config) (remote.Options, error) {
		return remote.Options{
			Revision: "credential-1",
			CheckURL: func(context.Context, *url.URL) error { return nil },
		}, nil
	}
	request := func(path string) source.Request {
		q := w.request(path, source.ResourceKindArtifact)
		q.Resource.ExternalURL = other.URL + "/" + path
		q.Resource.NoCrossOriginAuth = true
		q.Resource.SeparateHost = true
		return q
	}
	other.Set("/down", fakeupstream.Resource{Fault: fakeupstream.Fault{DropConnection: true}})
	for range 12 {
		if _, err := w.read(request("down")); err == nil {
			t.Fatal("a dropped connection answered")
		}
	}
	if n := w.circuit(); n != 0 {
		t.Fatalf("the other host's failures counted %d against the upstream", n)
	}
	w.up.Set("/file.bin", fakeupstream.Resource{Body: []byte("module")})
	w.mustRead(w.request("file.bin", source.ResourceKindArtifact), "module")

	state, err := w.db.RemoteCache().State(t.Context(), w.c.Key)
	if err != nil {
		t.Fatal(err)
	}
	state.ConnectionFailures, state.SettingsRevision = 10, "credential-1"
	state.OfflineUntil = w.clock.Now().Add(time.Hour)
	if err = w.db.RemoteCache().PutState(t.Context(), w.c.Key, state); err != nil {
		t.Fatal(err)
	}
	if w.p.AssumedOffline(t.Context(), request("up")) {
		t.Error("the upstream's state covers another host")
	}
	other.Set("/up", fakeupstream.Resource{Body: []byte("record")})
	w.mustRead(request("up"), "record")
	if n := w.circuit(); n != 10 {
		t.Errorf("the other host's answer changed the upstream's failures to %d", n)
	}
}
