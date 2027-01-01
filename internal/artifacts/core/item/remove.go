package item

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	artifactevents "github.com/weaveplatform/artifactweave/internal/artifacts/core/events"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// removeFiles is format.Env.Remove: it deletes each file at paths in c with
// Delete, so every hook and the trash can apply, then prunes the folders
// the deletes left empty, deepest first, up to the repository root, as
// Artifactory's cleanup prunes the folders of the snapshots it undeploys.
// An empty folder goes past the trash can: it holds nothing to restore,
// and a restore recreates the folders of what it brings back.
func (s *Service) removeFiles(ctx context.Context, c repo.Config, paths []string, by string) error {
	// A format's own cleanup (Maven's and NuGet's unique snapshots) is the
	// server's delete, which no BEFORE_DELETE worker guards (HOOK-04).
	err := s.Store.Tx(artifactevents.WithServerWrite(ctx), func(ctx context.Context) error {
		parents := map[string]bool{}
		for _, p := range paths {
			p = strings.Trim(p, "/")
			// In a cache the clean-up is the cache's own turnover, which
			// hides evidence and removes none (P23 ruling R16); in a local
			// repository it is a deletion like a client's.
			cached := c.Class == repo.Remote
			// A promoted file is left, and the cleanup goes on: asked
			// here and not left to Delete, whose refusal would undo the
			// whole cleanup and fail the deploy that caused it.
			refusal, err := s.protectedFile(ctx, c.Key, cached, p)
			if err != nil {
				return err
			}
			if refusal != nil {
				continue
			}
			_, err = s.Delete(ctx, Target{Repo: c, Cached: cached, Path: p, KeepEvidence: cached}, by)
			switch {
			case errors.Is(err, kernel.ErrNotFound):
				continue
			case err != nil:
				return err
			}
			if dir := path.Dir(p); dir != "." {
				parents[dir] = true
			}
		}
		deepest := slices.SortedFunc(maps.Keys(parents), func(a, b string) int {
			return cmp.Or(
				cmp.Compare(strings.Count(b, "/"), strings.Count(a, "/")),
				strings.Compare(a, b),
			)
		})
		for _, dir := range deepest {
			if err := s.pruneEmpty(ctx, c, dir); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err //nolint:wrapcheck // the transaction returns ours
	}
	return nil
}

// pruneEmpty removes dir while it is an empty folder, then its parent, and
// so on up to the repository root, which stays.
func (s *Service) pruneEmpty(ctx context.Context, c repo.Config, dir string) error {
	items := s.Store.Items()
	for ; dir != "." && dir != ""; dir = path.Dir(dir) {
		children, _, err := items.Children(
			ctx,
			c.Key,
			c.Class == repo.Remote,
			dir,
			kernel.Page{Limit: 1},
		)
		switch {
		case errors.Is(err, kernel.ErrNotFound):
			// Pruned already, from a deeper folder's walk.
			continue
		case err != nil:
			return fmt.Errorf("item: list %s: %w", dir, err)
		case len(children) > 0:
			return nil
		}
		it, err := items.Get(ctx, c.Key, c.Class == repo.Remote, dir)
		switch {
		case errors.Is(err, kernel.ErrNotFound):
			continue
		case err != nil:
			return fmt.Errorf("item: get %s: %w", dir, err)
		case !it.Folder:
			return nil
		}
		if _, err := items.Delete(ctx, c.Key, c.Class == repo.Remote, dir); err != nil {
			return fmt.Errorf("item: prune %s: %w", dir, err)
		}
	}
	return nil
}
