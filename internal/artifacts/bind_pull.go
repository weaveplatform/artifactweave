package artifacts

import (
	"context"
	"fmt"

	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/peerstorage"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/pull"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote/source"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/docker"
)

func (m *Module) openPullPeer(ctx context.Context, service *source.Service, request source.Request, root string, scope remote.DiscoveryScope) (pull.Peer, error) {
	if docker.Serves(request.Repo.PackageType) {
		reader, err := peerstorage.NewMappedFiles(ctx, service, request, docker.StorageRoot(root), scope, root, "registry-storage-v1", docker.StoragePath)
		if err != nil {
			return nil, fmt.Errorf("open native pull storage: %w", err)
		}
		return pull.NativePeer{Peer: reader, Registry: m.RegistrySources, InTx: m.store.InTx, Request: request}, nil
	}
	reader, err := peerstorage.New(ctx, service, request, root, scope)
	if err != nil {
		return nil, fmt.Errorf("open ordinary pull storage: %w", err)
	}
	return reader, nil
}
