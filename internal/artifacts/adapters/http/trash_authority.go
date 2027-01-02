package artifactshttp

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/http/itemkit"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// trashRestoreAuthority shares the restore's permission rule and its native
// restrictions between initial selection and each current-authority batch,
// keeping their refusal messages. Each request owns its instance; its
// disposition is never shared across callers.
type trashRestoreAuthority struct {
	store                                     Store
	from, to                                  string
	destination                               repo.Config
	nativeMetadataRelocation, modelRelocation bool
	// landingRefused is the destination of an item refused only for want
	// of delete there.
	landingRefused string
	// landing is where each selected item lands, by its original path,
	// recorded when the restore first asks about it: a batch is handed its
	// entries alone, and must judge each at the same destination.
	landing map[string]string
}

// trashRestoreRefusal names what a restore needs of an item, at the path a
// refusal reports.
const trashRestoreRefusal = "Read and delete permission, and deploy or manage permission, on everything " +
	"trashed at '%s', and delete permission where it is restored, are required"

// permit is the restore's rule for a caller who is not an administrator, as
// 7.161.26's flat move applies it to each item (TrashServiceImpl.restoreBulk,
// RepositoryServiceImpl.moveFlat): the caller sees the item in the trash
// can, which is the read the move asks of its source, and holds delete at
// its original path (AuthorizationMoveValidator) and where it lands
// (AuthorizationMoveCopyValidator, whose target item the flat move always
// sets, so it never falls back to deploy). That seeing it takes read at the
// original path, as the views captured on 7.184.0 do, is inferred here: a
// restore elsewhere would otherwise hand over content the caller may not
// read. What the origin needs is also
// asked at from before the trash is read, so a refusal there never tells
// the caller whether anything is trashed.
func (a *trashRestoreAuthority) permit(
	ctx context.Context,
	p kernel.Principal,
	acc itemkit.Access,
) (func(model.TrashRecord, string) bool, error) {
	if p.Admin {
		return nil, nil //nolint:nilnil // a nil permit admits every item
	}
	fromKey, fromPath := cutRepoPath(a.from)
	toKey, toPath := cutRepoPath(a.to)
	origin, err := a.origin(ctx, fromKey)
	if err != nil {
		return nil, err
	}
	if !restores(acc, origin, fromPath, false) {
		return nil, trashRefusalf(p,
			"Read and delete permission, and deploy or manage permission, on '%s' are required",
			strings.Trim(a.from, "/"))
	}
	// A whole repository lands on the destination's root, where JFrog
	// 7.184.0 asks delete too, whether or not there are root properties to
	// restore (#2883). No item lands there, so the rule below never asks it.
	if fromPath == "" && toPath == "" && !acc.File(a.destination, "", api.ActionDelete) {
		return nil, trashRefusalf(p, "Delete permission on '%s' is required", a.destination.Key)
	}
	// An exclude pattern, or an include that admits from but not what lies
	// below it, can still refuse an item the checks above allowed.
	relocated := toKey != fromKey || toPath != "" && toPath != fromPath
	return func(rec model.TrashRecord, to string) bool {
		it := rec.Item
		if !restores(acc, origin, it.FullPath(), it.Folder) {
			return false
		}
		if !acc.File(a.destination, to, api.ActionDelete) {
			a.landingRefused = a.destination.Key + "/" + to
			return false
		}
		c := origin
		if c.Key == "" {
			c = repo.Config{Key: fromKey, PackageType: repo.PackageType(rec.PackageType)}
		}
		// Restored native metadata bytes must remain behind the native filtering route.
		// Restore preflights the entire selection before its first batch.
		if (protocolPrivateItem(c, it.FullPath()) || chefMetadataItem(c, it.FullPath())) &&
			relocated {
			a.nativeMetadataRelocation = true
			return false
		}
		if machineLearningPrivate(c, it.FullPath()) && relocated {
			a.modelRelocation = true
			return false
		}
		return true
	}, nil
}

// origin returns the repository the items were trashed from, or the zero
// Config once it is gone. 7.161.26 then judges its paths with no repository
// type (AuthorizationServiceImpl.createArtifactPermissionScope), which only
// a grant on every repository matches, and the delete has already taken
// its key out of every permission
// (RepositoryServiceImpl.deleteRepoFromAllRelatedRepoAcls), as ours does
// (permission.ForgetRepository). A permission a federation peer sends may
// still name the key, so the zero Config, judged under no key, is what
// keeps only a grant on every repository reaching it.
func (a *trashRestoreAuthority) origin(ctx context.Context, key string) (repo.Config, error) {
	c, err := a.store.Repos().Get(ctx, key)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		return repo.Config{}, nil
	case err != nil:
		return repo.Config{}, fmt.Errorf("current trash origin: %w", err)
	}
	return c, nil
}

// restores reports whether a may restore what lies at path in c: it sees it
// in the trash can and may delete it there.
func restores(a itemkit.Access, c repo.Config, path string, folder bool) bool {
	return seesTrash(a, c, path, folder) && a.File(c, path, api.ActionDelete)
}

// record notes where rec lands, and returns permit's answer for it.
func (a *trashRestoreAuthority) record(
	permit func(model.TrashRecord, string) bool,
	rec model.TrashRecord,
	to string,
) bool {
	if a.landing == nil {
		a.landing = map[string]string{}
	}
	a.landing[rec.Item.RepoKey+"/"+rec.Item.FullPath()] = to
	return permit == nil || permit(rec, to)
}

// landed returns where rec was recorded to land.
func (a *trashRestoreAuthority) landed(rec model.TrashRecord) (string, bool) {
	to, ok := a.landing[rec.Item.RepoKey+"/"+rec.Item.FullPath()]
	return to, ok
}
