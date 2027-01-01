package app

import (
	"net/http"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/projectsource"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/repos"
)

// contentStore is a metadata store for the handlers that answer a caller
// from stored items: its repository configurations say which project-scoped
// remotes have lost their share (projectsource.Repositories), whose cached
// files the permission decider then lets no one read (#487). The modules
// that do the server's own work, and those that look a store's optional
// contracts up by type, keep the store itself.
type contentStore struct {
	RouterStore
	repositories port.RepoStore
}

func (s contentStore) Repos() port.RepoStore { return s.repositories }

// newContentStore is st as a contentStore, or nil without a store: the
// handlers compare theirs with nil.
func newContentStore(st RouterStore, projects accessapi.Projects) RouterStore {
	if st == nil {
		return nil
	}
	return contentStore{RouterStore: st, repositories: projectsource.Repositories(st, projects)}
}

// content is cfg's store as a contentStore.
func content(cfg RouterConfig) RouterStore { return newContentStore(cfg.Store, cfg.Access.Projects) }

// decideSharesOnce gives each request the memory that lets contentStore
// read a project-scoped remote's share once in it.
func decideSharesOnce(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(projectsource.WithDecisions(r.Context())))
	})
}

// repositoryStore is repos.Store with contentStore's configurations.
type repositoryStore struct {
	repos.Store
	repositories port.RepoStore
}

func (s repositoryStore) Repos() port.RepoStore { return s.repositories }

// evidenceRepositories is the evidence module's reader of a subject's
// repository, which says when its files may be read by no one: the records
// about a file are as unreadable as the file.
func evidenceRepositories(st interface {
	repos.Store
	projectsource.GateStore
}, access accessapi.API,
) artifactsapi.Repositories {
	gated := repositoryStore{Store: st, repositories: projectsource.Repositories(st, access.Projects)}
	return repos.NewRepositories(gated, access.Keys, access.Projects)
}
