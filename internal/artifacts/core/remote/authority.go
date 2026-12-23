package remote

import (
	"context"
	"errors"
	"fmt"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/item"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote/source"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	platformtx "github.com/weaveplatform/artifactweave/internal/platform/tx"
)

// AuthorityStore is what Authority reads of the metadata store: whether a
// context is inside a transaction, which scopes what it remembers, and a
// remote's saved configuration and source identity.
type AuthorityStore interface {
	InTx(context.Context) bool
	Repos() port.RepoStore
	RemoteCache() port.RemoteCacheStore
}

// Authority resolves who is reading and whether a remote read still
// stands: the caller's current credential and permissions, the project
// guard, and the fences a source service and a policy recheck a read
// against. The module root builds one and binds its methods; the format
// slices and the transport never see it.
//
// Narrow and CheckShare are the project share's part of both, which lives
// in artifacts/core/projectsource. That package imports this one, so the
// root passes its functions in. StoreFault unwraps the store's error from
// a failed read of a remote's options, which only the transport
// (artifacts/adapters/upstream) can tell apart.
type Authority struct {
	Access     accessapi.API
	Store      AuthorityStore
	Narrow     func(context.Context, kernel.Principal, accessapi.Decider) (accessapi.Decider, error)
	CheckShare func(context.Context, source.Request, source.Permit) error
	StoreFault func(error) error
}

// Guard takes the projects guard, when the access module has one.
func (a *Authority) Guard(ctx context.Context) error {
	if a.Access.Projects == nil {
		return nil
	}
	// The guard row stays locked until the transaction ends, so a pull
	// session takes it once per transaction rather than once per check.
	_, err := platformtx.Remember(ctx, a.Store.InTx(ctx), authorityGuardKey{}, func() (struct{}, error) {
		return struct{}{}, a.Access.Projects.Guard(ctx)
	})
	if err != nil {
		return fmt.Errorf("artifact current authority: %w", err)
	}
	return nil
}

type authorityGuardKey struct{}

// callerKey names one principal's resolved authority within one transaction:
// the WithPrincipal binding it came from and whether it was resolved as a
// registry credential.
type callerKey struct {
	binding  any
	registry bool
	content  bool
}

// rememberCaller resolves a caller's current credential and permissions once
// per transaction, and once for the early checks outside one, within a pull
// replication session (platformtx.WithSession). A pull step checks the same
// caller in every source, cache and publication check it makes, and each read
// the user, groups, restrictions and permissions again: about 130 resolutions
// per fetched file (#1895). Every other read keeps resolving per check.
func (a *Authority) rememberCaller(ctx context.Context, key callerKey, resolve func() (accessapi.Decider, error)) (accessapi.Decider, error) {
	if key.binding == nil {
		return resolve()
	}
	return platformtx.Remember(ctx, a.Store.InTx(ctx), key, resolve) //nolint:wrapcheck // resolve's own refusals
}

// SourceCaller is p's current authority for a remote source check:
// source.ErrDenied when its credential no longer resolves, and
// source.ErrUnavailable when its permissions cannot be read.
func (a *Authority) SourceCaller(ctx context.Context, p kernel.Principal, registry bool) (accessapi.Decider, error) {
	return a.rememberCaller(ctx, callerKey{binding: kernel.PrincipalBinding(ctx), registry: registry}, func() (accessapi.Decider, error) {
		var err error
		if registry {
			p, err = a.Access.Authenticator.CurrentRegistry(ctx, p)
		} else {
			p, err = a.Access.Authenticator.Current(ctx, p)
		}
		if err != nil {
			return nil, source.ErrDenied
		}
		_, d, err := a.Access.Authorizer.Authorize(ctx, p, p.Anonymous)
		if err != nil {
			return nil, source.ErrUnavailable
		}
		return a.Narrow(ctx, p, d)
	})
}

// ContentCaller is the authenticated caller of ctx with its current
// credential and permissions, for the content a transfer or a pull reads on
// its behalf. A registry credential is refused: it is scoped to registry
// operations and names no content it may hand on.
func (a *Authority) ContentCaller(ctx context.Context) (kernel.Principal, accessapi.Decider, error) {
	p, err := kernel.RequireAuthenticated(ctx)
	if err != nil {
		return kernel.Principal{}, nil, fmt.Errorf("content source caller: %w", err)
	}
	if a.Access.Projects == nil || a.Access.Authenticator == nil || a.Access.Authorizer == nil {
		return kernel.Principal{}, nil, fmt.Errorf("content source access contracts unavailable: %w", kernel.ErrStore)
	}
	if p.Registry != nil {
		return kernel.Principal{}, nil, kernel.ErrForbidden
	}
	resolve := func() (contentCaller, error) {
		current, err := a.Access.Authenticator.Current(ctx, p)
		if errors.Is(err, kernel.ErrNotFound) {
			return contentCaller{}, kernel.ErrBadCredentials
		}
		if err != nil {
			return contentCaller{}, fmt.Errorf("current content source credential: %w", err)
		}
		decider, err := a.Access.Authorizer.For(ctx, current)
		if err != nil {
			return contentCaller{}, fmt.Errorf("current content source permissions: %w", err)
		}
		if decider, err = a.Narrow(ctx, current, decider); err != nil {
			return contentCaller{}, err
		}
		return contentCaller{principal: current, decider: decider}, nil
	}
	key := callerKey{binding: kernel.PrincipalBinding(ctx), content: true}
	caller, err := platformtx.Remember(ctx, a.Store.InTx(ctx), key, resolve)
	if err != nil {
		return kernel.Principal{}, nil, err //nolint:wrapcheck // resolve's own refusals
	}
	return caller.principal, caller.decider, nil
}

// remoteConfigKey and remoteIdentityKey name a remote's configuration and
// source identity in a pull session's memo.
type (
	remoteConfigKey   string
	remoteIdentityKey string
)

type contentCaller struct {
	principal kernel.Principal
	decider   accessapi.Decider
}

// fenceStoreFault is err, a failed read of the store inside a remote read's
// authority fence (fence), as a storage fault when a statement the store
// ran failed (kernel.ErrStore), and nil otherwise or once ctx has ended.
// The read then answers 500 "internal error" and the router logs the
// fault, as a failed store call elsewhere in a remote read does (#1470);
// it answered 503 as a superseded read. No 7.x source has this fence;
// 7.161.26 answers a failure of its own database as a server fault, never
// as an upstream's or a changed configuration's [I]
// (https://github.com/weaveplatform/artifactweave/issues/1489).
func fenceStoreFault(ctx context.Context, fence bool, err error) error {
	if !fence || err == nil || ctx.Err() != nil || !errors.Is(err, kernel.ErrStore) {
		return nil
	}
	return item.MarkStorageFault(ctx, err, err) //nolint:wrapcheck // the store's own error, marked
}

// Identity is c's current source identity. In the authority fence a
// failed read of the repository is the server's fault when the store
// failed (fenceStoreFault); around the backend read the source service
// makes, it supersedes the read as it did.
func (a *Authority) Identity(ctx context.Context, c repo.Config, fence bool) (model.SourceIdentity, error) {
	// A pull session reads the remote's configuration and source identity
	// once per transaction and once for its early checks, as
	// rememberCaller does the caller. Only configuration edits and layout
	// changes, never a pull's own cache writes, replace the identity.
	inTx := a.Store.InTx(ctx)
	current, err := platformtx.Remember(ctx, inTx, remoteConfigKey(c.Key), func() (repo.Config, error) {
		return a.Store.Repos().Get(ctx, c.Key)
	})
	if err != nil {
		if fault := fenceStoreFault(ctx, fence, err); fault != nil {
			return model.SourceIdentity{}, fault
		}
		return model.SourceIdentity{}, source.ErrSuperseded
	}
	// A request carries a project-scoped remote's derived upstream
	// settings (SourceConfig), which the saved one never has;
	// compared raw, every read through the share would be superseded.
	if port.RemotePolicyChanged(SourceConfig(c), SourceConfig(current)) {
		return model.SourceIdentity{}, source.ErrSuperseded
	}
	id, err := platformtx.Remember(ctx, inTx, remoteIdentityKey(c.Key), func() (model.SourceIdentity, error) {
		return a.Store.RemoteCache().Source(ctx, c.Key)
	})
	if err != nil {
		return model.SourceIdentity{}, fmt.Errorf("remote identity: %w", err)
	}
	return id, nil
}

// Revalidate rechecks q, a read admitted under permit: the projects guard,
// the source identity the permit holds, the caller's current Read on the
// path, the project share and the resource's own policy. registry resolves
// a registry credential as one; fence is Identity's.
func (a *Authority) Revalidate(ctx context.Context, q source.Request, permit source.Permit, registry, fence bool) error {
	if err := a.Guard(ctx); err != nil {
		return err
	}
	id, err := a.Identity(ctx, q.Repo, fence)
	if err != nil {
		return err
	}
	if id != permit.Identity {
		return source.ErrSuperseded
	}
	p, ok := kernel.FromContext(ctx)
	if !ok {
		return source.ErrDenied
	}
	d, err := a.SourceCaller(ctx, p, registry && p.Registry != nil)
	if err != nil {
		return err
	}
	path := q.Resource.Path
	allows := d.Allows
	if q.Resource.PermissionRoot {
		path = ""
	} else if q.Resource.PermissionFolder {
		path = q.Resource.PermissionPath
		allows = d.AllowsFolder
	}
	if q.Resource.ChecksumOnly {
		file, ok := source.ChecksumSubject(path)
		if !ok {
			return source.ErrInvalidRequest
		}
		path = file
	}
	if !allows(
		accessapi.ResourceArtifact,
		accessapi.Repo{Key: q.Repo.Key, Class: string(q.Repo.Class)},
		path,
		accessapi.ActionRead,
	) {
		return source.ErrDenied
	}
	if err := a.CheckShare(ctx, q, permit); err != nil {
		return err
	}
	return q.Resource.CheckPolicy(q.Repo, path) //nolint:wrapcheck // the resource's own policy refusal
}

// CheckCurrent is the authority fence (decision 0032), as a
// Policy.CheckCurrent: options that read but changed supersede the read,
// 503, and so does a failed read of them, unless the store failed to run
// its statement. options is the reader the policy itself holds
// (Policy.Options), so the fence compares the revision the fetch ran under
// with the one a fetch would run under now.
func (a *Authority) CheckCurrent(
	options func(context.Context, repo.Config) (Options, error), registry bool,
) func(context.Context, Store, source.Request, source.Permit, string) error {
	return func(ctx context.Context, _ Store, q source.Request, permit source.Permit, revision string) error {
		if err := a.Revalidate(ctx, q, permit, registry, true); err != nil {
			return err
		}
		opts, err := options(ctx, q.Repo)
		if err != nil {
			if fault := fenceStoreFault(ctx, true, a.StoreFault(err)); fault != nil {
				return fault
			}
			return source.ErrSuperseded
		}
		if opts.Revision != revision {
			return source.ErrSuperseded
		}
		return nil
	}
}
