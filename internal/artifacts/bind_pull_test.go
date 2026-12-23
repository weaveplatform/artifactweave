package artifacts

import (
	"testing"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote/source"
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
