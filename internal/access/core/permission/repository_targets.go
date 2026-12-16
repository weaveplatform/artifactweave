package permission

import (
	"context"
	"fmt"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/access/core/port"
)

// ForgetRepository removes a deleted repository's key, and its
// "<key>-cache" form, from every permission's artifact targets, and the key
// from release-bundle targets when the repository stored release bundles,
// as 7.161.26's RepositoryServiceImpl.deleteRepoFromAllRelatedRepoAcls and
// deleteRepoFromAllRelatedReleaseBundleAcls do. Without it a repository
// created later under the key would inherit every old grant. It runs in the
// caller's transaction, which holds the projects guard that permission
// writes take, so no concurrent write can name the key again before the
// delete commits.
//
// A permission is kept when its last target goes, matching nothing, as 7.x
// keeps the ACL. Unlike 7.x, whose patterns belong to the whole permission
// target, the patterns go with the target (DV-218). Build, destination and
// pipeline_source sections never name a repository key, so they are left
// alone, and 7.x removes both spellings where its short-circuit removal
// keeps the "-cache" one, which is its bug, not its intent.
func ForgetRepository(
	ctx context.Context,
	perms port.PermissionStore,
	key string,
	releaseBundles bool,
	now time.Time,
) error {
	seen := map[string]bool{}
	for _, t := range []string{key, key + model.RemoteCacheSuffix} {
		named, err := perms.WithTarget(ctx, t)
		if err != nil {
			return fmt.Errorf("permissions naming %s: %w", t, err)
		}
		for _, p := range named {
			if seen[p.Name] {
				continue
			}
			seen[p.Name] = true
			if !forgetTargets(p, key, releaseBundles) {
				continue
			}
			p.Updated = now
			if err := perms.Update(ctx, p); err != nil {
				return fmt.Errorf("update permission %s: %w", p.Name, err)
			}
		}
	}
	return nil
}

// forgetTargets removes key's targets from p and reports whether it had any.
func forgetTargets(p model.Permission, key string, releaseBundles bool) bool {
	drop := func(rt accessapi.ResourceType, names ...string) bool {
		dropped := false
		for _, n := range names {
			if _, ok := p.Resources[rt].Targets[n]; ok {
				delete(p.Resources[rt].Targets, n)
				dropped = true
			}
		}
		return dropped
	}
	dropped := drop(accessapi.ResourceArtifact, key, key+model.RemoteCacheSuffix)
	if releaseBundles && drop(accessapi.ResourceReleaseBundle, key) {
		dropped = true
	}
	return dropped
}
