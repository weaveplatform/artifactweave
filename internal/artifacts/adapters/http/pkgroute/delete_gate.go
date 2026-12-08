package pkgroute

import (
	"net/http"

	"github.com/weaveplatform/artifactweave/internal/artifacts/core/item"
)

// GateDeletes runs BEFORE_DELETE (HOOK-04) for each of paths in the
// request's repository, for a handler that deletes them with Delete inside
// a transaction of its own, where no worker may run (baseline rule 13). It
// must run before that transaction opens, once the caller is known to hold
// Delete on each path, and the handler then uses the request it returns,
// whose deletes the item service does not gate again. The first refusal is
// answered as any item error, 403 with the worker's message.
func (k *Kit) GateDeletes(r *http.Request, paths ...string) (*http.Request, error) {
	ctx := r.Context()
	c := RequestFrom(r).Repo
	items := k.o.Items()
	for _, p := range paths {
		if err := items.GateDelete(ctx, k.writeTarget(c, p)); err != nil {
			return r, k.o.ItemError(ctx, "delete", err)
		}
	}
	return r.WithContext(item.WithGatesSettled(ctx)), nil
}
