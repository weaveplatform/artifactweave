package caller

import (
	"context"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// Policy is one caller's current authority. A single value answers the
// cleanup policies, the archive policies and runs, and the restore rules,
// which is why it lives in none of their packages.
type Policy struct {
	principal  kernel.Principal
	decider    accessapi.Decider
	name       string
	credential kernel.CredentialReference
}

// Any reports whether the caller administers at least one project.
func (p Policy) Any() bool { return p.decider.HasProjectAdministration() }

// Allows reports whether the caller manages project.
func (p Policy) Allows(project string) bool {
	return p.decider.ManagesProject(project, accessapi.ProjectManage)
}

// Name is the refreshed principal's name.
func (p Policy) Name() string { return p.name }

// Credential returns a copy of the reference a run saves to act as the
// caller later.
func (p Policy) Credential() kernel.CredentialReference { return kernel.Clone(p.credential) }

// TokenExpiration is zero for a credential that does not expire.
func (p Policy) TokenExpiration() time.Time { return p.principal.TokenExpires }

// CanRead reports the caller's read permission on path in r.
func (p Policy) CanRead(r artifactsapi.ProjectRepository, path string) bool {
	return p.decider.Allows(accessapi.ResourceArtifact, accessapi.Repo{Key: r.Key, Class: string(r.Class)}, path, accessapi.ActionRead)
}

// CanDelete reports the caller's delete permission on path in r.
func (p Policy) CanDelete(r artifactsapi.ProjectRepository, path string) bool {
	return p.decider.Allows(accessapi.ResourceArtifact, accessapi.Repo{Key: r.Key, Class: string(r.Class)}, path, accessapi.ActionDelete)
}

// IsAdmin reports a platform administrator, whom the restore rules admit
// without a project scope.
func (p Policy) IsAdmin() bool { return p.decider.IsAdmin() }

// WithCaller binds the refreshed principal and its decider to ctx. The
// fields stay unexported so that a context can only carry the pair Current
// evaluated together.
func (p Policy) WithCaller(ctx context.Context) context.Context {
	return accessapi.WithCaller(ctx, p.principal, p.decider)
}
