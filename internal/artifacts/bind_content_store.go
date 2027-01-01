package artifacts

import (
	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/projectsource"
)

// contentStore is the metadata store for the bindings that answer a caller
// from stored items: its repository configurations say which project-scoped
// remotes have lost their share (projectsource.Repositories). The
// server's own work, the item service's included, keeps the store itself.
//
// Repos asks the store on each call and not when this is made: New does no
// I/O and may be given a store that is not open yet.
type contentStore struct {
	Store
	projects accessapi.Projects
}

func (s contentStore) Repos() port.RepoStore {
	return projectsource.Repositories(s.Store, s.projects)
}
