package artifacts

import (
	"testing"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/api/accessapitest"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/pull"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote/source"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

func TestUnitPullRuntimeRefusesInvalidPeerBindings(t *testing.T) {
	m := &Module{}
	q := source.Request{Repo: repo.Config{Class: repo.Remote, PackageType: repo.Docker}}
	q.Resource.Path = "image/latest/manifest.json"
	for _, kind := range []repo.PackageType{repo.Generic, repo.Docker} {
		q.Repo.PackageType = kind
		q.Repo.URL = "https://invalid.example/artifactory/source?foreign=operation"
		if _, err := m.openPullPeer(t.Context(), &source.Service{}, q, "", remote.DiscoveryScope{}); err == nil {
			t.Fatal("ambiguous peer was bound")
		}
	}
}

// The peer binding chooses the storage reader by package type, and only a
// registry type's reader is wrapped in the peer whose Absent asks the
// registry: an ordinary remote wrapped that way would ask a registry it
// does not have, and a registry remote left bare would take a storage 404
// for an absent tag.
func TestUnitPullPeerBindingWrapsOnlyARegistryReader(t *testing.T) {
	f := newRemoteFixture(t, "")
	ctx := kernel.WithPrincipal(t.Context(), kernel.Principal{Name: "admin"})
	for _, kind := range []repo.PackageType{repo.Generic, repo.Docker} {
		c := *repo.Defaults(&repo.Config{
			Key: "peer-" + string(kind), Class: repo.Remote, PackageType: kind,
			URL: "https://upstream.example/artifactory/source",
		})
		if err := f.m.store.Repos().Create(ctx, c); err != nil {
			t.Fatal(err)
		}
		service := f.m.RemoteSources()
		if kind == repo.Docker {
			service = f.m.RegistrySources()
		}
		q := source.Request{
			Repo: c, Subject: accessapi.Subject{Name: "admin"}, Access: &accessapitest.Decider{Admin: true},
		}
		peer, err := f.m.openPullPeer(ctx, service, q, "", remote.DiscoveryScope{Root: true})
		if err != nil {
			t.Fatalf("%s: %v", kind, err)
		}
		native, wrapped := peer.(pull.NativePeer)
		if wrapped != (kind == repo.Docker) {
			t.Fatalf("%s: peer %T", kind, peer)
		}
		if wrapped && (native.Request.Repo.Key != c.Key || native.Registry() != f.m.RegistrySources() || native.InTx == nil) {
			t.Fatalf("%s: native peer is not bound to the request and the registry runtime: %+v", kind, native)
		}
	}
}
