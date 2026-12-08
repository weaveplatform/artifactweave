package artifactshttp

import (
	"context"
	"strings"

	"github.com/weaveplatform/artifactweave/internal/artifacts/core/aql"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/item"
)

// gateAQLDeletes runs BEFORE_DELETE (HOOK-04) for every row items.delete
// is about to delete, before it deletes any: one refusal refuses the whole
// action, 403 with the worker's message, and nothing is deleted [I], as a
// DELETE of a folder deletes nothing when one of its files is refused. A
// row below a folder row already asked about is not asked about again. It
// returns ctx marked so the deletes do not ask again.
func gateAQLDeletes(
	ctx context.Context, items *item.Service, rows []aql.Hit, target func(aql.Hit) item.Target,
) (context.Context, error) {
	var folders []string
	for _, h := range rows {
		t := target(h)
		if !items.GatesDelete(ctx, t.Repo.Key) {
			continue
		}
		key := t.Repo.Key + "/" + t.Path
		if covered(folders, key) {
			continue
		}
		if err := items.GateDelete(ctx, t); err != nil {
			return ctx, err //nolint:wrapcheck // the item service's refusal, answered as it is
		}
		if h.Item.Folder {
			folders = append(folders, key)
		}
	}
	return item.WithGatesSettled(ctx), nil
}

// covered reports whether key is below one of folders.
func covered(folders []string, key string) bool {
	for _, f := range folders {
		if strings.HasPrefix(key, f+"/") {
			return true
		}
	}
	return false
}
