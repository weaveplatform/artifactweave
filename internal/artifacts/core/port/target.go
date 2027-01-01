package port

import (
	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
)

// Target is the permission target of c, which a Decider is asked about
// before anything stored in c is read. Every question about a repository
// whose configuration is at hand names it with Target: a target written out
// from the key and the class alone leaves out Withheld, and the decider
// would then hand out the cached files of a project-scoped remote whose
// share is gone. internal/layout refuses one.
func Target(c repo.Config) accessapi.Repo {
	return accessapi.Repo{Key: c.Key, Class: string(c.Class), Withheld: c.Withheld}
}
