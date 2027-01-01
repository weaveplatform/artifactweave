package pull

import (
	"context"
	"fmt"
	"strings"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote/source"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/docker"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	platformtx "github.com/weaveplatform/artifactweave/internal/platform/tx"
)

// RuntimeStore is what Runtime reads of the metadata store, in one
// transaction: the owning repository's class and current configuration.
type RuntimeStore interface {
	platformtx.Runner
	Repos() port.RepoStore
}

// Runtime is Source's Open and Read over the module's remote read
// services. Remote and Registry return the ordinary and the registry
// service as they are now: the module opens both after it binds its API,
// so a value captured at construction would stay nil for good. Guard and
// Caller are the projects guard and the content caller of
// artifacts/core/remote (Authority.Guard, Authority.ContentCaller).
type Runtime struct {
	Store    RuntimeStore
	Remote   func() *source.Service
	Registry func() *source.Service
	Guard    func(context.Context) error
	Caller   func(context.Context) (kernel.Principal, accessapi.Decider, error)
}

// Read is Source.Read: request read from the service of its package type,
// a registry type's storage path as the registry resource it spells.
func (r Runtime) Read(ctx context.Context, request source.Request) (source.Result, error) {
	service := r.Remote()
	if docker.Serves(request.Repo.PackageType) {
		service = r.Registry()
		resource, ok := docker.StorageResource(request.Resource.Path)
		if !ok {
			return source.Result{}, source.ErrUnsupported
		}
		resource.SelectedContent = request.Resource.SelectedContent
		resource.RepositoryFile = resource.Kind == source.ResourceKindMetadata
		request.Resource = resource
	}
	if service == nil {
		return source.Result{}, source.ErrUnavailable
	}
	return service.Read(remote.WithSmart(ctx, false), request) //nolint:wrapcheck // retain the ordinary P9 refusal
}

// NativePeer is the storage Peer of a registry repository, whose Absent
// asks the registry as well.
type NativePeer struct {
	Peer
	// Registry returns the registry read service as it is now, as
	// Runtime.Registry does.
	Registry func() *source.Service
	InTx     func(context.Context) bool
	Request  source.Request
}

// Absent reports path absent only when the registry confirms it.
func (p NativePeer) Absent(ctx context.Context, path string) (bool, error) {
	absent, err := p.Peer.Absent(ctx, path)
	if err != nil {
		return false, fmt.Errorf("native pull storage absence: %w", err)
	}
	if !absent {
		return false, nil
	}
	// A storage spelling's 404 cannot prove a native digest/tag absent: an
	// index or another tag copy can still supply the registry operation.
	registry := p.Registry()
	if registry == nil || p.InTx(ctx) {
		return false, source.ErrUnavailable
	}
	content, ok := registry.HTTP.(*docker.RegistryContent)
	if !ok {
		return false, source.ErrUnavailable
	}
	missing, err := content.Missing(ctx, registry, p.Request, path)
	if err != nil {
		return false, fmt.Errorf("native pull registry absence: %w", err)
	}
	return missing, nil
}

// Open is Source.Open: the remote read service and a request for the
// repository key as its caller may read it now, under the projects guard.
// It refuses a cache alias, a repository that is not a remote and a caller
// without Read on root.
func (r Runtime) Open(ctx context.Context, key, root string) (*source.Service, source.Request, error) {
	// Resolve the runtime pointer here, after OpenRemoteSources. Capturing it
	// while New binds API would permanently capture its not-yet-open nil value.
	if r.Remote() == nil {
		return nil, source.Request{}, source.ErrUnavailable
	}
	if strings.HasSuffix(key, model.CacheSuffix) {
		return nil, source.Request{}, source.ErrInvalidRequest
	}
	var request source.Request
	err := r.Store.Tx(ctx, func(tx context.Context) error {
		if err := r.Guard(tx); err != nil {
			return err
		}
		principal, decider, err := r.Caller(tx)
		if err != nil {
			return err
		}
		metadata, err := r.Store.Repos().ProjectRepository(tx, key)
		if err != nil {
			return fmt.Errorf("owning pull repository: %w", err)
		}
		if decider == nil || !decider.AllowsFolder(accessapi.ResourceArtifact,
			accessapi.Repo{Key: key, Class: string(metadata.Class)}, root, accessapi.ActionRead) {
			return kernel.ErrForbidden
		}
		if metadata.Class != repo.Remote {
			return source.ErrInvalidRequest
		}
		config, err := r.Store.Repos().Get(tx, key)
		if err != nil {
			return fmt.Errorf("current pull configuration: %w", err)
		}
		if config.Withheld {
			return kernel.ErrForbidden
		}
		request = source.Request{Repo: config, Subject: accessapi.SubjectOf(principal), Access: decider, Project: config.ProjectKey}
		return nil
	})
	if err != nil {
		return nil, source.Request{}, fmt.Errorf("current owning pull source: %w", err)
	}
	return r.Remote(), request, nil
}
