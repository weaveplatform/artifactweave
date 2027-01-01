package artifacts

import (
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
)

// contentStore is the metadata store for the bindings that answer a caller
// from stored items: its repository configurations say which project-scoped
// remotes have lost their share (projectsource.Repositories). The
// server's own work, the item service's included, keeps the store itself.
type contentStore struct {
	Store
	repositories port.RepoStore
}

func (s contentStore) Repos() port.RepoStore { return s.repositories }
