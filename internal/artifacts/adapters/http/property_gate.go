package artifactshttp

import (
	"context"
	"errors"
	"fmt"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/aql"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/item"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// gateEdit runs the property before-actions (HOOK-05) for every item a
// property edit will change, before the edit's transaction opens (baseline
// rule 13): the target and, for a recursive edit of a folder, everything
// below it, listed with the paging the transaction uses. The first STOP
// refuses the whole edit with 403 and nothing is changed [I], since the
// edit is one transaction. Only when a worker could select the repository
// is anything read, so an edit no worker selects adds no store query. An
// item created below the folder after the listing and before the
// transaction is annotated without being asked; its creation was gated
// (BEFORE_CREATE). A missing target asks nothing, and the transaction
// answers the miss.
func gateEdit(
	ctx context.Context, items *item.Service, v storageView, cached, recursive bool, edit propertyEdit,
) error {
	if !items.GatesAnnotate(ctx, v.repo.Key, len(edit.set) > 0, len(edit.remove) > 0) {
		return nil
	}
	target, err := gateTarget(ctx, v, cached)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		return nil
	case err != nil:
		return err
	}
	if err := items.GateAnnotate(ctx, v.repo, target, edit.set, edit.remove); err != nil {
		return err //nolint:wrapcheck // the item service's refusal, answered as it is
	}
	if !recursive || !target.Folder {
		return nil
	}
	page := kernel.Page{Limit: kernel.MaxLimit}
	for {
		batch, next, err := v.st.Items().Descendants(ctx, v.repo.Key, cached, target.FullPath(), page)
		if err != nil {
			return fmt.Errorf("descendants: %w", err)
		}
		for _, it := range batch {
			// The edit passes the evidence folder over (editProperties),
			// so no worker is asked about it.
			if target.IsRoot() && item.InEvidenceFolder(v.repo, cached, it) {
				continue
			}
			if err := items.GateAnnotate(ctx, v.repo, it, edit.set, edit.remove); err != nil {
				return err //nolint:wrapcheck // as above
			}
		}
		if next == "" {
			return nil
		}
		page.After = next
	}
}

// gateTarget reads the item a property edit names without changing
// anything, as editTarget finds it: a repository root without a record is
// the root, which an edit that sets keys creates.
func gateTarget(ctx context.Context, v storageView, cached bool) (model.Item, error) {
	if v.path != "" {
		it, err := v.st.Items().Get(ctx, v.repo.Key, cached, v.path)
		if err != nil {
			return model.Item{}, fmt.Errorf("item %s/%s: %w", v.repo.Key, v.path, err)
		}
		return it, nil
	}
	it, err := v.st.Items().Root(ctx, v.repo.Key, cached)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		return model.RootItem(v.repo.Key, cached), nil
	case err != nil:
		return model.Item{}, fmt.Errorf("root of %s: %w", v.repo.Key, err)
	}
	return it, nil
}

// gateAQLUpdates runs BEFORE_PROPERTY_CREATE (HOOK-05) for each key every
// row of properties.update changes, before the action's transaction: one
// refusal refuses the whole request with 403 and nothing is changed [I],
// as for the storage API's edit. hits carry, as their properties, the keys
// each changes with their new values (updateProperties).
func gateAQLUpdates(
	ctx context.Context, items *item.Service, configs map[string]repo.Config, hits []aql.Hit,
) error {
	for _, h := range hits {
		if len(h.Properties) == 0 || !items.GatesAnnotate(ctx, h.Item.RepoKey, true, false) {
			continue
		}
		if err := items.GateAnnotate(ctx, configs[h.Item.RepoKey], h.Item, h.Properties, nil); err != nil {
			return err //nolint:wrapcheck // the item service's refusal, answered as it is
		}
	}
	return nil
}
