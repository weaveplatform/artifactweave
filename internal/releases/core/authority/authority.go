package authority

import (
	"context"
	"errors"
	"fmt"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
)

// Operation is what a caller wants to do with a release bundle v2 version.
// The zero value is no operation, and is refused.
type Operation int

// The operations.
const (
	Read Operation = iota + 1
	Annotate
	Create
	// Promote needs what Distribute needs: rolling a promotion back needs
	// Delete as well, and deleting one needs Delete alone, so the lifecycle
	// service asks for those itself.
	Promote
	Distribute
	Delete
)

// actions are the actions op needs in the release bundle section. An
// operation that is none of the six needs none, which every decider
// refuses.
func (op Operation) actions() accessapi.Actions {
	switch op {
	case Read:
		return accessapi.ActionRead
	case Annotate:
		return accessapi.ActionRead | accessapi.ActionAnnotate
	case Create:
		return accessapi.ActionRead | accessapi.ActionWrite
	case Promote:
		// JFrog names a "Promote" permission that no permission target or
		// role has. Captured on JFrog 7.184.0, what promotes is the
		// release bundle action EXECUTE, the one "distribute" names, and
		// the permission to create a bundle does not (decision 79, as the
		// owner replaced it).
		return accessapi.ActionRead | accessapi.ActionExecute
	case Distribute:
		return accessapi.ActionRead | accessapi.ActionExecute
	case Delete:
		return accessapi.ActionRead | accessapi.ActionDelete
	default:
		return 0
	}
}

// storing is the storing repository as the permissions see it. The class is
// always local: a federated storing repository is judged as a local one, so
// a permission target on any local repository covers it.
func storing(repository string) accessapi.Repo {
	return accessapi.Repo{Key: repository, Class: "local"}
}

// Authority decides what a caller may do with a release bundle v2 version.
// It judges the bundle only: its caller checks the artifact permissions of
// the sources, the targets or the destination itself.
type Authority struct {
	Authenticator accessapi.Authenticator
	Authorizer    accessapi.Authorizer
	// Projects serialises a write with a change of project authority; nil
	// skips the guard.
	Projects accessapi.Projects
}

// Allow judges op on the version k by the decider the request was admitted
// with: nil, or kernel.ErrForbidden. It is the check of a read. A handler
// asks before it looks the version up, so a caller without Read gets the
// same refusal for a version that exists and one that does not.
func (Authority) Allow(ctx context.Context, k model.VersionKey, op Operation) error {
	d, ok := accessapi.DeciderFrom(ctx)
	if !ok {
		return kernel.ErrForbidden
	}
	return allow(d, k, op)
}

// AllowBy judges op on the version k by the decider d: nil, or
// kernel.ErrForbidden. A caller that has asked Current for the decider asks
// it more than one question with this.
func AllowBy(d accessapi.Decider, k model.VersionKey, op Operation) error {
	if d == nil {
		return kernel.ErrForbidden
	}
	return allow(d, k, op)
}

func allow(d accessapi.Decider, k model.VersionKey, op Operation) error {
	if !d.Allows(accessapi.ResourceReleaseBundle, storing(k.Repository), k.ManifestPath(), op.actions()) {
		return kernel.ErrForbidden
	}
	return nil
}

// AllowName judges op on the bundle name of repository by the request's
// decider: nil when the caller holds op's actions on the name's folder or
// on a path below it, so a caller permitted on one version may learn that
// the name exists. Each version is still judged by Allow.
func (Authority) AllowName(ctx context.Context, repository, name string, op Operation) error {
	d, ok := accessapi.DeciderFrom(ctx)
	if !ok || !d.AllowsFolder(accessapi.ResourceReleaseBundle, storing(repository), name, op.actions()) {
		return kernel.ErrForbidden
	}
	return nil
}

// Of reports what the request's caller may do with the version k beyond
// reading it. Without a decider nothing is permitted.
func (a Authority) Of(ctx context.Context, k model.VersionKey) model.Permissions {
	may := func(op Operation) bool { return a.Allow(ctx, k, op) == nil }
	return model.Permissions{
		Create: may(Create), Promote: may(Promote), Distribute: may(Distribute),
		Delete: may(Delete), Annotate: may(Annotate),
	}
}

// AllowCurrent judges op on the version k by the caller's authority as it
// is now: it takes the project authority guard, rechecks the credential and
// evaluates the permissions again, never reading the request's decider. A
// write calls it inside its transaction, so a permission or token removed
// after the request was admitted refuses the write. It answers
// kernel.ErrBadCredentials when the user or token is gone,
// kernel.ErrUnauthenticated without a caller and kernel.ErrForbidden for a
// missing permission.
func (a Authority) AllowCurrent(ctx context.Context, k model.VersionKey, op Operation) error {
	d, err := a.Current(ctx)
	if err != nil {
		return err
	}
	return allow(d, k, op)
}

// Current returns the decider of the caller's authority as it is now, by
// the steps and with the refusals of AllowCurrent: what a write asks when
// it has more than one question, such as a promotion, which judges the
// bundle and then every path it places a file at. It answers
// kernel.ErrForbidden when the caller has no decider.
func (a Authority) Current(ctx context.Context) (accessapi.Decider, error) {
	p, ok := kernel.FromContext(ctx)
	if !ok {
		return nil, kernel.ErrUnauthenticated
	}
	if a.Authenticator == nil || a.Authorizer == nil {
		return nil, apierror.ErrNotImplemented
	}
	if a.Projects != nil {
		if err := a.Projects.Guard(ctx); err != nil {
			return nil, fmt.Errorf("guard current release bundle authority: %w", err)
		}
	}
	var err error
	if p.Registry != nil {
		p, err = a.Authenticator.CurrentRegistry(ctx, p)
	} else {
		p, err = a.Authenticator.Current(ctx, p)
	}
	if err != nil {
		if errors.Is(err, kernel.ErrNotFound) {
			return nil, kernel.ErrBadCredentials
		}
		return nil, fmt.Errorf("current release bundle credential: %w", err)
	}
	d, err := a.Authorizer.For(ctx, p)
	if err != nil {
		return nil, fmt.Errorf("current release bundle permissions: %w", err)
	}
	if d == nil {
		return nil, kernel.ErrForbidden
	}
	return d, nil
}
