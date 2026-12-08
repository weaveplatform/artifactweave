package api

import (
	"context"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// The repository before-actions (HOOK-06). Each has its own status family
// (BEFORE_REPO_CREATE_PROCEED and so on); the gate reads them, so the
// repositories API only names the action.
const (
	// ActionBeforeRepoCreate runs before a repository is created, once per
	// repository a create or batch create stores, the P2 remotes a P2
	// virtual repository plans included.
	ActionBeforeRepoCreate = "BEFORE_REPO_CREATE"
	// ActionBeforeRepoUpdate runs before a repository's configuration
	// changes.
	ActionBeforeRepoUpdate = "BEFORE_REPO_UPDATE"
	// ActionBeforeRepoDelete runs before a repository is deleted.
	ActionBeforeRepoDelete = "BEFORE_REPO_DELETE"
)

// RepoTriggerSource is a repository payload's userContext.triggerSource
// [I]: JFrog's sample reads JFROG_UI for a change made in its UI, and every
// change artifactweave gates arrives through its REST API.
const RepoTriggerSource = "REST_API"

// RepoEventContext is a repository payload's context: who acts.
type RepoEventContext struct {
	Actor string `json:"actor"`
}

// RepoMetadata is a repository payload's metadata: the repository's
// identity, as JFrog's repository worker samples (workers-code-samples.md)
// name it.
//
//nolint:tagliatelle // the names of JFrog's worker payloads
type RepoMetadata struct {
	RepositoryKey string `json:"repositoryKey"`
	// RepositoryType is the class in lower case: local, remote, virtual or
	// federated.
	RepositoryType string `json:"repositoryType"`
	PackageType    string `json:"packageType"`
	IsFederated    bool   `json:"isFederated"`
	// Project is the owning project's key, null for none.
	Project *string `json:"project"`
	// HasSharedProjects and HasReplication are always false [I]: the
	// artifacts module reads neither project shares nor replication
	// configuration, which other modules own.
	HasSharedProjects bool     `json:"hasSharedProjects"`
	HasReplication    bool     `json:"hasReplication"`
	Environments      []string `json:"environments"`
}

// NewRepoMetadata describes the repository c configures.
func NewRepoMetadata(c repo.Config) RepoMetadata {
	m := RepoMetadata{
		RepositoryKey: c.Key, RepositoryType: string(c.Class), PackageType: string(c.PackageType),
		IsFederated: c.Class == repo.Federated, Environments: c.Environments,
	}
	if c.ProjectKey != "" {
		project := c.ProjectKey
		m.Project = &project
	}
	if m.Environments == nil {
		m.Environments = []string{}
	}
	return m
}

// RepoUserContext is a repository payload's userContext: GateUserContext
// and where the change came from.
//
//nolint:tagliatelle // the names of JFrog's worker payloads
type RepoUserContext struct {
	GateUserContext
	TriggerSource string `json:"triggerSource"`
}

// NewRepoUserContext describes p for a repository payload.
func NewRepoUserContext(p kernel.Principal) RepoUserContext {
	return RepoUserContext{GateUserContext: NewGateUserContext(p), TriggerSource: RepoTriggerSource}
}

// RepoChangeAttribute is one changed field of a repository update: its
// name in the repository configuration's JSON (a nested member joined by
// "»", as JFrog joins them), and its values before and after as text,
// null where it was or becomes absent. A credential's values read "***"
// (MaskedValue).
//
//nolint:tagliatelle // the names of JFrog's worker payloads
type RepoChangeAttribute struct {
	AttributeName string  `json:"attributeName"`
	OldValue      *string `json:"oldValue"`
	NewValue      *string `json:"newValue"`
}

// MaskedValue is what a changed credential reads as in a
// RepoChangeAttribute, as JFrog's AFTER_REPO_UPDATE masks a password.
const MaskedValue = "***"

// RepositoryPayload is the input of the repository actions (the
// catalogue's BeforeRepoCreateRequest to AfterRepoDeleteRequest), as
// JFrog's 7.x samples give it: context, metadata and userContext for each,
// config for a create, changeAttributes for an update, and statusCode and
// partial after a delete. The members an action does not take are nil and
// left out.
//
//nolint:tagliatelle // the names of JFrog's worker payloads
type RepositoryPayload struct {
	Context     RepoEventContext `json:"context"`
	Metadata    RepoMetadata     `json:"metadata"`
	UserContext RepoUserContext  `json:"userContext"`
	// Config is the configuration as an administrator's read answers it
	// (repo.Full), which holds no password or sensitive header value.
	Config *repo.Config `json:"config,omitempty"`
	// ChangeAttributes is an update's changes; non-nil, possibly empty,
	// for an update.
	ChangeAttributes *[]RepoChangeAttribute `json:"changeAttributes,omitempty"`
	StatusCode       *int                   `json:"statusCode,omitempty"`
	Partial          *bool                  `json:"partial,omitempty"`
	// Class is the repository's class, which the gate's any* switches
	// match; workers never see it.
	Class repo.Class `json:"-"`
}

// GateClass returns the repository's class.
func (p RepositoryPayload) GateClass() repo.Class { return p.Class }

type seedingKey struct{}

// Seeding marks ctx as the first-start seed's: repositories created under it
// stage no repository.created event. Nothing can subscribe before the seed
// commits, and the event would resolve an instance identity of its own
// before the composition root or a fixture stores the one it means to use.
func Seeding(ctx context.Context) context.Context {
	return context.WithValue(ctx, seedingKey{}, true)
}

// IsSeeding reports whether ctx was marked by Seeding.
func IsSeeding(ctx context.Context) bool {
	seeding, _ := ctx.Value(seedingKey{}).(bool)
	return seeding
}
