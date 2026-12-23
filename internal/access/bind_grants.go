package access

import (
	"context"
	"fmt"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/authz"
	"github.com/weaveplatform/artifactweave/internal/access/core/permission"
)

var _ accessapi.Grants = grants{}

// grants scans the stored permissions about content. The two scans are the
// ones the storage permissions view (internal/artifacts/adapters/http/storage.go) and the
// Hugging Face repository migration
// (internal/artifacts/ecosystem/huggingface/http) ran themselves, with their
// order and error texts.
type grants struct{ st Store }

func (b grants) ItemGrants(
	ctx context.Context,
	targets []string,
	path string,
	folder bool,
) (map[string]accessapi.Actions, map[string]accessapi.Actions, error) {
	users, groups := map[string]accessapi.Actions{}, map[string]accessapi.Actions{}
	seen := map[string]bool{}
	for _, t := range targets {
		perms, err := b.st.Permissions().WithTarget(ctx, t)
		if err != nil {
			return nil, nil, fmt.Errorf("permissions with target %s: %w", t, err)
		}
		for _, perm := range perms {
			res, ok := perm.Resources[accessapi.ResourceArtifact]
			if seen[perm.Name] || !ok {
				continue
			}
			tg, named := res.Targets[t]
			if !named || !authz.TargetAllows(tg, path, folder) {
				continue
			}
			// The first target whose patterns admit the path decides, so a
			// permission naming several of them counts once.
			seen[perm.Name] = true
			for u, a := range res.Actions.Users {
				users[u] |= a
			}
			for g, a := range res.Actions.Groups {
				groups[g] |= a
			}
		}
	}
	return users, groups, nil
}

func (b grants) AccessChange(
	ctx context.Context,
	repoKey, class string,
	pairs []accessapi.PathPair,
	limit int,
) (string, error) {
	//nolint:wrapcheck // the store's errors are the contract's; callers wrap them
	return permission.AccessChange(ctx, b.st, repoKey, class, pairs, limit, authz.TargetAllows)
}
