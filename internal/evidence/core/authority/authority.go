package authority

import (
	"context"
	"errors"
	"fmt"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	evidenceapi "github.com/weaveplatform/artifactweave/internal/evidence/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

// Operation is what a caller does with a piece of evidence.
type Operation int

// The operations. The zero Operation is none of them and is refused, so a
// caller that forgets to choose one is denied, not admitted.
const (
	Create Operation = iota + 1
	Read
	Revoke
)

// actions are the permissions an operation needs on the subject (decision
// 0006: evidence reuses the artifact permissions of its subject). Creating
// evidence annotates the subject; revoking it removes something stored
// about the subject.
func (op Operation) actions() accessapi.Actions {
	switch op {
	case Create:
		return accessapi.ActionRead | accessapi.ActionAnnotate
	case Read:
		return accessapi.ActionRead
	case Revoke:
		return accessapi.ActionRead | accessapi.ActionDelete
	default:
		// No action: the decider refuses a question that asks for none.
		return 0
	}
}

// Resource returns the permission section a subject of type t is judged
// in: the build section for a build's document, as the build API asks
// (artifacts/adapters/http, buildAccess), the release bundle section for a
// release bundle's statement (ruling R10), and the artifact section for
// every other subject.
func Resource(t evidenceapi.SubjectType) accessapi.ResourceType {
	switch t {
	case evidenceapi.SubjectBuild:
		return accessapi.ResourceBuild
	case evidenceapi.SubjectReleaseBundle:
		return accessapi.ResourceReleaseBundle
	}
	return accessapi.ResourceArtifact
}

// Authority decides who may create, read or revoke evidence, from the
// caller's permissions on the subject. The three contracts are the access
// module's; AllowCurrent needs all of them, Allow none.
type Authority struct {
	Authenticator accessapi.Authenticator
	Authorizer    accessapi.Authorizer
	// Projects takes the authority guard. Nil, as in a server without
	// projects, leaves AllowCurrent a current read without a fence.
	Projects accessapi.Projects
}

// Allow reports whether the caller in ctx may do op to evidence whose
// subject is path in repo, in the rt section: nil, or kernel.ErrForbidden
// when a permission is missing or ctx carries no decider. path is the
// subject's path, never the signed document's. It answers from the
// decider the request was admitted with, so it suits a read; a write asks
// AllowCurrent inside its transaction.
func (Authority) Allow(
	ctx context.Context, rt accessapi.ResourceType, repo accessapi.Repo, path string, op Operation,
) error {
	d, ok := accessapi.DeciderFrom(ctx)
	if !ok {
		return kernel.ErrForbidden
	}
	return allow(d, rt, repo, path, op)
}

func allow(d accessapi.Decider, rt accessapi.ResourceType, repo accessapi.Repo, path string, op Operation) error {
	if !d.Allows(rt, repo, path, op.actions()) {
		return kernel.ErrForbidden
	}
	return nil
}

// AllowCurrent is Allow against the caller's authority as it is now, for a
// write: called inside the publishing transaction, it takes the project
// authority guard, rechecks the credential and evaluates the permissions
// again, in the order itemkit.Kit.CurrentAccess does, so a permission or a
// token removed after the request was admitted refuses the write, and the
// guard keeps both as they are until the transaction commits. Take it
// before any other lock of the write. It answers kernel.ErrBadCredentials
// when the user or token is gone, kernel.ErrForbidden when a permission is
// missing, and kernel.ErrUnauthenticated when ctx carries no caller.
func (a Authority) AllowCurrent(
	ctx context.Context, rt accessapi.ResourceType, repo accessapi.Repo, path string, op Operation,
) error {
	p, ok := kernel.FromContext(ctx)
	if !ok {
		return kernel.ErrUnauthenticated
	}
	if a.Authenticator == nil || a.Authorizer == nil {
		return apierror.ErrNotImplemented
	}
	if a.Projects != nil {
		if err := a.Projects.Guard(ctx); err != nil {
			return fmt.Errorf("guard current evidence authority: %w", err)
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
			// An ended user or token is a credential refusal, not a missing
			// subject.
			return kernel.ErrBadCredentials
		}
		return fmt.Errorf("current evidence credential: %w", err)
	}
	// The request's decider is deliberately not an input: role, group,
	// permission and project changes since admission must count.
	d, err := a.Authorizer.For(ctx, p)
	if err != nil {
		return fmt.Errorf("current evidence permissions: %w", err)
	}
	if d == nil {
		return kernel.ErrForbidden
	}
	return allow(d, rt, repo, path, op)
}
