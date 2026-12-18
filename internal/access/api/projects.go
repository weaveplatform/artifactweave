package api

import (
	"context"
	"time"
)

// The built-in environments. They are not stored: they cannot be renamed or
// deleted, and a repository belongs to DEV unless told otherwise.
const (
	EnvironmentDev  = "DEV"
	EnvironmentProd = "PROD"
)

// BuiltinEnvironments are the global environments every instance has.
var BuiltinEnvironments = []string{EnvironmentDev, EnvironmentProd}

// RemovedRepository says what Projects.RemoveRepository removes from
// permission targets.
type RemovedRepository int

const (
	// RemovedNone is a deletion that found no repository under the key:
	// targets naming it, which only a federation peer can send, stay.
	RemovedNone RemovedRepository = iota
	// RemovedArtifacts removes the key and "<key>-cache" from artifact
	// targets.
	RemovedArtifacts
	// RemovedReleaseBundles also removes the key from release-bundle
	// targets: the repository stored release bundles.
	RemovedReleaseBundles
)

// ProjectShare is a repository's current share with one project, as a
// project-scoped remote repository reads it. Mode is the repository-wide
// sharing mode (READ_WRITE, READ_ONLY, READ_ONLY_PROXIED or
// READ_WRITE_PROXIED); SharedAt is when the repository was shared with the
// project, by name or with every project. Revision is the repository's
// sharing revision, which every change of its owner, environments or shares
// replaces: a reader holding an old revision holds an old share. It is not
// authority by itself.
type ProjectShare struct {
	RepoKey  string
	Mode     string
	SharedAt time.Time
	Revision string
}

// Projects reads projects, their environments and their members (decision
// 0013), for the modules that check a repository's project and
// environments. Each call uses ctx for the store it reads, so a call inside
// a store transaction takes part in it.
type Projects interface {
	// Guard serializes a current authority snapshot with project, membership,
	// role and credential changes until the caller's transaction commits. Call
	// it before repository, source, work or item locks. It joins the shared
	// store transaction; outside a transaction it provides no publication fence.
	Guard(ctx context.Context) error
	// BindRepository synchronizes canonical ownership/environments in the
	// caller's transaction. fresh discards shares from an earlier repository
	// lifetime; updates retain current shares. Call after taking Guard.
	BindRepository(ctx context.Context, key, project string, environments []string, fresh bool) error
	// RemoveRepository is the access module's part of a repository
	// deletion: it removes the binding and shares, tolerating an absent
	// binding, and, unless removed is RemovedNone, the key from every
	// permission target, so a repository created later under the key
	// inherits no grant. It joins the guarded transaction that deletes the
	// repository configuration.
	RemoveRepository(ctx context.Context, key string, removed RemovedRepository) error
	// Environments returns the names of a project's environments, or of the
	// global environments for project "", ordered by name and spelled as
	// stored; a project that does not exist has none. The built-in DEV and
	// PROD are not among them.
	Environments(ctx context.Context, project string) ([]string, error)
	// Member returns nil when user is a member of project; an error matching
	// kernel.ErrNotFound when they are not, or the project does not exist.
	Member(ctx context.Context, project, user string) error
	// Exists returns nil when project exists; an error matching
	// kernel.ErrNotFound when it does not.
	Exists(ctx context.Context, project string) error
	// Shared reports whether repository key's binding shares it with
	// project, by name or with every project. It says nothing about the
	// repository's owner or class: a caller that needs either reads them
	// from the artifacts module, which stays canonical for ownership. A
	// repository without a binding is shared with no one.
	Shared(ctx context.Context, key, project string) (bool, error)
	// ProjectShare returns repository key's current share with project, by
	// name or with every project, with its revision. A repository without a
	// binding, or not shared with project, returns kernel.ErrNotFound. Like
	// Shared, it says nothing about the repository's owner or class.
	ProjectShare(ctx context.Context, key, project string) (ProjectShare, error)
	// ProjectShares returns the current shares with project, by name or with
	// every project, ordered by repository key, without revisions.
	ProjectShares(ctx context.Context, project string) ([]ProjectShare, error)
	// DisplayName reads descriptive metadata, not authority. Callers must
	// authorize the project first and hold Guard when freezing a run snapshot.
	// Missing projects and store failures retain their usual classification.
	DisplayName(ctx context.Context, project string) (string, error)
	// Incarnation returns a project's opaque lifetime identity, not authority
	// to act. A recreated key has a different identity. Hold Guard in the
	// caller's transaction when binding or checking durable background work.
	// A missing project returns kernel.ErrNotFound.
	Incarnation(ctx context.Context, project string) (string, error)
}
