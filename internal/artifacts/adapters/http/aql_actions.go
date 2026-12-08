package artifactshttp

import (
	"context"
	"errors"
	"fmt"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/http/itemkit"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/aql"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/item"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
)

// aqlAction carries out items.delete or properties.update on the rows the
// search found, in their order, and returns the rows it changed, or would
// change on a dry run (decision 0012). Rows are skipped, and left out of the
// response, when the action cannot apply to them (actsOn) or, for a
// non-admin, when the caller may not both read them and delete or annotate
// them, or their repository's patterns reject them as they would for find.
// The checks are the ones DELETE and set-properties make, so an action can
// do nothing those would refuse.
func (s ArtifactoryAPI) aqlAction(
	ctx context.Context,
	st Store,
	p kernel.Principal,
	q *aql.Query,
	configs map[string]repo.Config,
	hits []aql.Hit,
) ([]aql.Hit, error) {
	want := accessapi.ActionDelete
	if q.Action == aql.UpdateProperties {
		want = accessapi.ActionAnnotate
	}
	if !p.Admin {
		d, _ := accessapi.DeciderFrom(ctx)
		acc, err := itemkit.AccessFor(ctx, s.cfg.Access.Authorizer, p, d)
		if err != nil {
			return nil, err
		}
		hits = readableRows(acc, configs, hits, want)
	}
	kept := hits[:0]
	for _, h := range hits {
		if c, ok := configs[h.Item.RepoKey]; ok && actsOn(c, h.Item, q.Action) {
			kept = append(kept, h)
		}
	}
	items := s.Items(st)
	switch {
	case q.Action == aql.UpdateProperties:
		return kept, s.updateProperties(ctx, items, configs, q, kept)
	case q.DryRun:
		return kept, nil
	}
	target := func(h aql.Hit) item.Target {
		return item.Target{
			Repo: configs[h.Item.RepoKey], Cached: h.Item.Cached, Path: h.Item.FullPath(),
			CheckCurrent: func(ctx context.Context, path string, folder bool, want accessapi.Actions) error {
				return s.PublicationCheck(configs[h.Item.RepoKey])(ctx, path, folder, want|accessapi.ActionRead)
			},
		}
	}
	ctx, err := gateAQLDeletes(ctx, items, kept, target)
	if err != nil {
		return nil, err
	}
	for _, h := range kept {
		t := target(h)
		// A folder earlier in the rows takes the items below it with it, so
		// an item already gone when its turn comes was deleted by this run.
		if _, err := items.Delete(
			ctx,
			t,
			p.Name,
		); err != nil &&
			!errors.Is(err, kernel.ErrNotFound) {
			return nil, fmt.Errorf("delete %s/%s: %w", t.Repo.Key, t.Path, err)
		}
	}
	return kept, nil
}

// actsOn reports whether action a can change it in c. A virtual repository
// holds nothing of its own, and a remote repository's items are changed in
// its cache, which is where DELETE and set-properties address them. A
// repository root's record holds the repository's own properties, which
// properties.update may change; items.delete passes it over, because
// deleting the root would empty the whole repository, not remove one row.
func actsOn(c repo.Config, it model.Item, a aql.Action) bool {
	return c.Class != repo.Virtual && (c.Class != repo.Remote || it.Cached) &&
		(a == aql.UpdateProperties || !it.IsRoot())
}

// updateProperties replaces the values of each of q's keys that a hit has
// with q's new value, in one transaction with the formats' Annotated hooks
// unless q is a dry run, once BEFORE_PROPERTY_CREATE has allowed every
// change (gateAQLUpdates). Keys a hit lacks are not added. Each hit's
// properties become the keys it changes, with their new values, which is
// what its row shows either way.
func (s ArtifactoryAPI) updateProperties(
	ctx context.Context,
	items *item.Service,
	configs map[string]repo.Config,
	q *aql.Query,
	hits []aql.Hit,
) error {
	for n, h := range hits {
		set := model.Properties{}
		for _, k := range q.Keys {
			if _, ok := h.Properties[k]; ok {
				set[k] = []string{q.NewValue}
			}
		}
		hits[n].Properties = set
	}
	if q.DryRun {
		return nil
	}
	if err := gateAQLUpdates(ctx, items, configs, hits); err != nil {
		return err
	}
	err := s.Tx(ctx, func(ctx context.Context) error {
		p, _ := kernel.FromContext(ctx)
		d, _ := accessapi.DeciderFrom(ctx)
		acc := itemkit.Access{Decider: d}
		for _, h := range hits {
			if !acc.File(configs[h.Item.RepoKey], h.Item.FullPath(), accessapi.ActionRead|accessapi.ActionAnnotate) {
				return httpkit.Denied(p)
			}
		}
		for _, h := range hits {
			if err := items.Annotate(
				ctx,
				configs[h.Item.RepoKey],
				h.Item,
				h.Properties,
				nil,
			); err != nil {
				return fmt.Errorf("properties of %s/%s: %w", h.Item.RepoKey, h.Item.FullPath(), err)
			}
		}
		return nil
	})
	return err //nolint:wrapcheck // the transaction returns ours
}
