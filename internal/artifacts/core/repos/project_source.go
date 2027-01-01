package repos

import (
	"context"
	"errors"
	"fmt"
	"strings"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// The sharing modes that connect a project-scoped remote: they grant the
// receiving project no direct permission, only reads through such a remote
// (sharerepositorywithtargetproject.md).
const (
	ShareReadOnlyProxied  = "READ_ONLY_PROXIED"
	ShareReadWriteProxied = "READ_WRITE_PROXIED"
)

// MaxProjectSourceDepth bounds a chain of project-scoped remotes, each
// reading the next: configuration refuses a cycle, and a read refuses a
// chain longer than this, which only a graph saved before the check or
// imported around it can form [I].
const MaxProjectSourceDepth = 8

// Proxied reports whether mode is one of the sharing modes a project-scoped
// remote connects through.
func Proxied(mode string) bool { return mode == ShareReadOnlyProxied || mode == ShareReadWriteProxied }

// Connectable reports whether producer may be the upstreamRepoKey of a
// project-scoped remote of project and package type t, given producer's
// current share with project: a local or remote repository of the same
// package type that project does not own, shared with it in a proxied
// mode (getconnectablerepositories.md, remote-repositories.md's "Internal"
// option). A repository of no project is shared by no one.
func Connectable(producer repo.Config, project string, t repo.PackageType, share accessapi.ProjectShare) bool {
	return (producer.Class == repo.Local || producer.Class == repo.Remote) &&
		(t == "" || producer.PackageType == t) &&
		producer.ProjectKey != "" && producer.ProjectKey != project &&
		Proxied(share.Mode)
}

// prepareProjectSource applies a project-scoped remote's configuration rules
// to c, a create when stored is nil and otherwise an update of stored,
// inside the write's guarded transaction:
//
//   - A remote that is not project-scoped keeps no connection, only that it
//     once had one, and a repository of another class none of the three
//     fields.
//   - A project-scoped remote is connected for a project; All Projects
//     cannot connect (share-repositories-across-multiple-projects.md).
//   - Its upstreamRepoKey must be connectable for its project
//     (createrepository.md), checked when the connection is made or
//     changed. A later unshare, owner change or deletion of the shared
//     repository leaves the remote saved and its reads refused
//     (unshare-repositories-across-projects.md), and so does a change or
//     the loss of the remote's own project: a project is deleted, or its
//     repository detached, whatever the repository reads.
//   - An upstreamProjectKey that names another project than the shared
//     repository's owner is refused; it is derived on every read and never
//     stored (owner decision 3, #487) [I].
//   - A chain of project-scoped remotes that would return to c is refused,
//     each save of a batch seeing the ones before it (owner decision 12) [I].
//   - The URL and the HTTP credentials, proxy, client certificate and
//     headers it was sent or kept are cleared: it reads through this server,
//     never over HTTP (owner decision 4) [I].
//
// The refusals are 400 with artifactweave's wording [I].
func (r repositories) prepareProjectSource(ctx context.Context, c *repo.Config, stored *repo.Config) error {
	if c.Class != repo.Remote {
		c.ProjectScopedReadUpstream, c.UpstreamRepoKey, c.UpstreamProjectKey = nil, "", ""
		return nil
	}
	if !c.ProjectScoped() {
		c.UpstreamRepoKey, c.UpstreamProjectKey = "", ""
		// Whatever the request says of the field, it is false on a remote
		// that once was project-scoped and absent on every other, so that the
		// cache's readers can tell them apart and look no further at one that
		// never was (repo.Config.LeftProjectSource).
		c.ProjectScopedReadUpstream = nil
		if stored != nil && stored.ProjectScopedReadUpstream != nil {
			c.ProjectScopedReadUpstream = new(bool)
		}
		return nil
	}
	changed := stored == nil || !stored.ProjectScoped() || stored.UpstreamRepoKey != c.UpstreamRepoKey ||
		stored.PackageType != c.PackageType
	if changed && c.ProjectKey == "" {
		return badRequestf("A project-scoped remote repository must belong to a project; '%s' belongs to none", c.Key)
	}
	if strings.EqualFold(c.UpstreamRepoKey, c.Key) {
		return badRequestf("Repository '%s' cannot read itself as its upstream repository", c.Key)
	}
	producer, err := r.st.Repos().Get(ctx, c.UpstreamRepoKey)
	switch {
	case errors.Is(err, kernel.ErrNotFound) && !changed:
		// Deleted since: the remote keeps naming it.
		producer = repo.Config{Key: c.UpstreamRepoKey}
	case errors.Is(err, kernel.ErrNotFound):
		return notConnectable(c)
	case err != nil:
		return fmt.Errorf("read upstream repository %q: %w", c.UpstreamRepoKey, err)
	}
	if changed {
		if err := r.checkConnectable(ctx, c, producer); err != nil {
			return err
		}
	}
	if c.UpstreamProjectKey != "" && c.UpstreamProjectKey != producer.ProjectKey {
		return badRequestf("upstreamProjectKey '%s' is not the project of repository '%s'", c.UpstreamProjectKey, producer.Key)
	}
	if err := checkSourceCycle(ctx, r.st.Repos(), c.Key, producer); err != nil {
		return err
	}
	c.UpstreamRepoKey, c.UpstreamProjectKey = producer.Key, ""
	c.URL, c.Username, c.Password, c.Proxy, c.ClientTLSCertificate = "", "", "", "", ""
	c.CustomHTTPHeaders = nil
	return nil
}

func (r repositories) checkConnectable(ctx context.Context, c *repo.Config, producer repo.Config) error {
	if r.projects == nil {
		return notConnectable(c)
	}
	share, err := r.projects.ProjectShare(ctx, producer.Key, c.ProjectKey)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		return notConnectable(c)
	case err != nil:
		return fmt.Errorf("read share of %q: %w", producer.Key, err)
	}
	if !Connectable(producer, c.ProjectKey, c.PackageType, share) {
		return notConnectable(c)
	}
	return nil
}

func notConnectable(c *repo.Config) error {
	return badRequestf("Repository '%s' is not a connectable repository of project '%s'", c.UpstreamRepoKey, c.ProjectKey)
}

// checkSourceCycle follows the project-scoped remotes from producer and
// refuses a chain that returns to key or runs past MaxProjectSourceDepth.
func checkSourceCycle(ctx context.Context, repos port.RepoStore, key string, producer repo.Config) error {
	seen := map[string]bool{strings.ToLower(key): true}
	for depth := 1; producer.ProjectScoped(); depth++ {
		next := strings.ToLower(producer.UpstreamRepoKey)
		if seen[next] || depth >= MaxProjectSourceDepth {
			return badRequestf("Repository '%s' would read itself through project-scoped remote repository '%s'", key, producer.Key)
		}
		seen[next] = true
		var err error
		producer, err = repos.Get(ctx, producer.UpstreamRepoKey)
		if errors.Is(err, kernel.ErrNotFound) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read upstream repository: %w", err)
		}
	}
	return nil
}

// UpstreamProject sets c's upstreamProjectKey, for a project-scoped remote,
// to the current owner of the repository it reads, which every read
// reports; a shared repository that no longer exists leaves it empty.
func UpstreamProject(ctx context.Context, repos port.RepoStore, c *repo.Config) error {
	if !c.ProjectScoped() || c.UpstreamRepoKey == "" {
		return nil
	}
	p, err := repos.ProjectRepository(ctx, c.UpstreamRepoKey)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		c.UpstreamProjectKey = ""
		return nil
	case err != nil:
		return fmt.Errorf("read upstream repository %q: %w", c.UpstreamRepoKey, err)
	}
	c.UpstreamProjectKey = p.ProjectKey
	return nil
}
