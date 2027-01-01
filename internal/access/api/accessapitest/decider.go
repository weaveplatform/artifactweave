package accessapitest

import (
	"slices"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

var _ accessapi.Decider = (*Decider)(nil)

// Decider is a Decider whose fields set its answers. The zero value is a
// subject that holds nothing: no administrator, in no group, seeing no
// repository and allowed nothing. A question whose function field is nil is
// answered with Admin, so an administrator is allowed whatever no function
// narrows, as the evaluator allows an administrator whose token scope does
// not narrow it; AllowsAll is the exception, as its comment says. Allows,
// AllowsFolder and AllowsAll refuse a question that asks for no action
// before they consult a field, as every Decider does. So do they one
// that asks for Read on an artifact of a Withheld repository.
//
// Use a *Decider: a Decider value holds functions, and an interface holding
// such a value panics when compared, as tests compare the decider a context
// carries. Its methods only read its fields, so once built it may be used
// from several goroutines, as long as its functions may.
type Decider struct {
	// Admin is IsAdmin's answer, and the answer to every question whose
	// function field is nil.
	Admin bool
	// GroupNames is what Groups returns, copied.
	GroupNames []string
	// IsRepoVisibleFunc answers IsRepoVisible.
	IsRepoVisibleFunc func(repo accessapi.Repo) bool
	// VisibleReposFunc answers VisibleRepos. A test that sets
	// IsRepoVisibleFunc and lists repositories sets it too, to the same
	// set: a listing filters in its store by VisibleRepos, never asking
	// IsRepoVisible about each repository.
	VisibleReposFunc func() accessapi.RepoVisibility
	// AllowsFunc answers Allows for a question that asks for some action.
	AllowsFunc func(
		rt accessapi.ResourceType,
		repo accessapi.Repo,
		path string,
		want accessapi.Actions,
	) bool
	// AllowsFolderFunc answers AllowsFolder for a question that asks for
	// some action.
	AllowsFolderFunc func(
		rt accessapi.ResourceType,
		repo accessapi.Repo,
		path string,
		want accessapi.Actions,
	) bool
	// AllowsAllFunc answers AllowsAll for a question that asks for some
	// action.
	AllowsAllFunc func(
		rt accessapi.ResourceType,
		repo accessapi.Repo,
		folder string,
		want accessapi.Actions,
	) bool
	// SystemFunc answers System.
	SystemFunc func(area string, want kernel.ScopeActions) bool
	// ManagesRepositoryFunc answers configuration administration separately
	// from content actions; nil answers Admin.
	ManagesRepositoryFunc        func(projectKey, class string, operation accessapi.RepositoryOperation) bool
	ManagesProjectFunc           func(projectKey string, operation accessapi.ProjectOperation) bool
	HasProjectAdministrationFunc func() bool
	ManagesWebhookFunc           func(projectKey, domain, serviceURL string, want kernel.ScopeActions) bool
	HasWebhookAccessFunc         func(serviceURL string, want kernel.ScopeActions) bool
}

// HasProjectAdministration answers its collection gate, or Admin.
func (d *Decider) HasProjectAdministration() bool {
	if d.HasProjectAdministrationFunc != nil {
		return d.HasProjectAdministrationFunc()
	}
	return d.Admin
}

// ManagesProject answers its configured administration question, or Admin.
func (d *Decider) ManagesProject(key string, operation accessapi.ProjectOperation) bool {
	if d.ManagesProjectFunc != nil {
		return d.ManagesProjectFunc(key, operation)
	}
	return d.Admin
}

// ManagesWebhook answers its configured administration question, or Admin.
func (d *Decider) ManagesWebhook(projectKey, domain, serviceURL string, want kernel.ScopeActions) bool {
	if d.ManagesWebhookFunc != nil {
		return d.ManagesWebhookFunc(projectKey, domain, serviceURL, want)
	}
	return d.Admin
}

// HasWebhookAccess answers its configured collection gate, or Admin.
func (d *Decider) HasWebhookAccess(serviceURL string, want kernel.ScopeActions) bool {
	if d.HasWebhookAccessFunc != nil {
		return d.HasWebhookAccessFunc(serviceURL, want)
	}
	return d.Admin
}

// ManagesRepository answers the configured project administration question.
func (d *Decider) ManagesRepository(projectKey, class string, operation accessapi.RepositoryOperation) bool {
	if d.ManagesRepositoryFunc != nil {
		return d.ManagesRepositoryFunc(projectKey, class, operation)
	}
	return d.Admin
}

// IsAdmin reports Admin.
func (d *Decider) IsAdmin() bool { return d.Admin }

// Groups returns a copy of GroupNames, which the caller may change.
func (d *Decider) Groups() []string { return slices.Clone(d.GroupNames) }

// IsRepoVisible answers with IsRepoVisibleFunc, or with Admin when it is
// nil.
func (d *Decider) IsRepoVisible(repo accessapi.Repo) bool {
	if d.IsRepoVisibleFunc != nil {
		return d.IsRepoVisibleFunc(repo)
	}
	return d.Admin
}

// VisibleRepos answers with VisibleReposFunc, or, when it is nil, with
// every repository for Admin and none otherwise, as IsRepoVisible answers
// without its function.
func (d *Decider) VisibleRepos() accessapi.RepoVisibility {
	switch {
	case d.VisibleReposFunc != nil:
		return d.VisibleReposFunc()
	case d.Admin:
		return nil
	default:
		return accessapi.RepoVisibility{{}}
	}
}

// Allows refuses a question that asks for no action, and answers any other
// with AllowsFunc, or with Admin when it is nil.
func (d *Decider) Allows(
	rt accessapi.ResourceType,
	repo accessapi.Repo,
	path string,
	want accessapi.Actions,
) bool {
	switch {
	case want == 0 || withheld(rt, repo, want):
		return false
	case d.AllowsFunc != nil:
		return d.AllowsFunc(rt, repo, path, want)
	default:
		return d.Admin
	}
}

// AllowsFolder refuses a question that asks for no action, and answers any
// other with AllowsFolderFunc, or with Admin when it is nil. It does not fall
// back to AllowsFunc: the evaluator also admits a folder above a permitted
// path, which a test that asks about folders states itself.
func (d *Decider) AllowsFolder(
	rt accessapi.ResourceType,
	repo accessapi.Repo,
	path string,
	want accessapi.Actions,
) bool {
	switch {
	case want == 0 || withheld(rt, repo, want):
		return false
	case d.AllowsFolderFunc != nil:
		return d.AllowsFolderFunc(rt, repo, path, want)
	default:
		return d.Admin
	}
}

// AllowsAll refuses a question that asks for no action, and answers any
// other with AllowsAllFunc. When it is nil, it answers true only for an
// administrator whose Allows and AllowsFolder no function narrows: a fake
// that narrows them without saying what it allows as a whole is taken to
// narrow every folder, so a list asks it path by path, as it would ask an
// evaluator whose permissions name paths.
func (d *Decider) AllowsAll(
	rt accessapi.ResourceType,
	repo accessapi.Repo,
	folder string,
	want accessapi.Actions,
) bool {
	switch {
	case want == 0 || withheld(rt, repo, want):
		return false
	case d.AllowsAllFunc != nil:
		return d.AllowsAllFunc(rt, repo, folder, want)
	default:
		return d.Admin && d.AllowsFunc == nil && d.AllowsFolderFunc == nil
	}
}

// withheld reports a question no Decider grants: one that asks for Read on
// an artifact of a Withheld repository.
func withheld(rt accessapi.ResourceType, repo accessapi.Repo, want accessapi.Actions) bool {
	return repo.Withheld && rt == accessapi.ResourceArtifact && want&accessapi.ActionRead != 0
}

// System answers with SystemFunc, or with Admin when it is nil.
func (d *Decider) System(area string, want kernel.ScopeActions) bool {
	if d.SystemFunc != nil {
		return d.SystemFunc(area, want)
	}
	return d.Admin
}
