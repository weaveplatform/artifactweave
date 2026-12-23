package permission

import (
	"context"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/access/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// PermissionSource is the stored permissions AccessChange pages through.
// The application's composite store satisfies it.
type PermissionSource interface {
	Permissions() port.PermissionStore
}

// AccessChange names the first permission whose grants on repoKey differ
// between the two ends of one of pairs, "" when a move changes nobody's
// access. It reads at most limit permissions and answers
// accessapi.ErrScanLimit past that. allows is the evaluator's target matcher
// (authz.TargetAllows), a parameter because core/authz reaches this package
// through core/project.
func AccessChange(
	ctx context.Context,
	st PermissionSource,
	repoKey, class string,
	pairs []accessapi.PathPair,
	limit int,
	allows func(model.Target, string, bool) bool,
) (string, error) {
	page := kernel.Page{Limit: limit}
	seen := 0
	for {
		perms, next, err := st.Permissions().List(ctx, page)
		if err != nil {
			return "", err //nolint:wrapcheck // the store's errors are the contract's; callers wrap them
		}
		for _, perm := range perms {
			// Counted before it is compared: the permission past the limit
			// refuses the scan whether or not it would change access.
			seen++
			if seen > limit {
				return "", accessapi.ErrScanLimit
			}
			// Each permission's whole target union for the repository is
			// compared, so every grant it makes, to users, groups and the
			// anonymous user, exclusions included, applies after the move
			// exactly as before.
			resource := perm.Resources[accessapi.ResourceArtifact]
			var covering []model.Target
			for key, rule := range resource.Targets {
				if model.MatchesRepository(key, repoKey, class) {
					covering = append(covering, rule)
				}
			}
			for _, pair := range pairs {
				if admits(covering, pair.Source, pair.Folder, allows) !=
					admits(covering, pair.Destination, pair.Folder, allows) {
					return perm.Name, nil
				}
			}
		}
		if next == "" {
			return "", nil
		}
		page.After = next
	}
}

// admits reports whether any of targets admits path.
func admits(targets []model.Target, path string, folder bool, allows func(model.Target, string, bool) bool) bool {
	for _, t := range targets {
		if allows(t, path, folder) {
			return true
		}
	}
	return false
}
