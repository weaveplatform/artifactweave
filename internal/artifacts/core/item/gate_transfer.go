package item

import (
	"context"
	"errors"
	"fmt"
	"strings"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	artifactevents "github.com/weaveplatform/artifactweave/internal/artifacts/core/events"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/format"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// gatesSettledKey marks a context whose copies, moves and deletes need no
// item gate.
type gatesSettledKey struct{}

// WithGatesSettled marks ctx's copies, moves and deletes as settled by the
// caller: it ran GateDelete for them before opening the transaction it
// makes them in (a protocol's revision delete, a Terraform workspace, an
// AQL delete), or they belong to an operation with no item action of its
// own (a registry's manifest delete or promotion, outside HOOK-04 [I]).
// The copy, move and delete gates then skip them, as they must inside a
// transaction (ErrGateInTransaction).
func WithGatesSettled(ctx context.Context) context.Context {
	return context.WithValue(ctx, gatesSettledKey{}, true)
}

// asks reports whether action's gate could run for a copy, move or delete
// in repoKey; a non-empty p asks about that item, an empty one about
// anything in the repository. It is false without a gate, for the
// server's own changes (artifactevents.WithServerWrite: format cleanups,
// archive migrations, tag retention, remote cache cleanup), a release
// bundle's, a federated member's, which its origin gated, and those whose
// caller settled them (WithGatesSettled, WithCreatesGated). Unlike a
// write's gate (wants) it asks about a remote cache's item too: a client
// deletes, copies and moves cached items as any other [I]. Only then is
// the gate's in-memory index asked, so an operation no worker selects
// reads no store and builds nothing.
func (s *Service) asks(ctx context.Context, action, repoKey, p string) bool {
	if s.Gate == nil || artifactevents.IsServerWrite(ctx) ||
		artifactevents.IsBundleWrite(ctx) || artifactevents.IsRemote(ctx) {
		return false
	}
	if settled, _ := ctx.Value(gatesSettledKey{}).(bool); settled {
		return false
	}
	// A caller that gated its creates (a registry push) may delete in the
	// same transaction, such as a tag folder it replaces.
	if gated, _ := ctx.Value(createsGatedKey{}).(bool); gated {
		return false
	}
	return s.Gate.Wants(action, repoKey, p)
}

// transferGate asks a transfer's BEFORE_COPY or BEFORE_MOVE about each item
// it plans to land.
type transferGate struct {
	s      *Service
	t      Transfer
	action string
}

// transferGate returns t's gate, or nil when no worker could run for it:
// a dry run runs none [I], as it reports a plan without running code that
// could have side effects.
func (s *Service) transferGate(ctx context.Context, t Transfer) *transferGate {
	if t.Dry {
		return nil
	}
	action := artapi.ActionBeforeCopy
	if t.Move {
		action = artapi.ActionBeforeMove
	}
	// The filter matches the source, as an item filter does everywhere
	// else [I]: the item is where it is, not yet where it goes.
	if !s.asks(ctx, action, t.From.Repo.Key, "") {
		return nil
	}
	return &transferGate{s: s, t: t, action: action}
}

// check runs the gate for st, a step planned to land. A STOP is a planning
// problem, the worker's message after the item's repository path, so the
// item is skipped and reported as an item that cannot land is [I]; a WARN
// is the worker's message, reported as a warning while the item lands.
func (g *transferGate) check(ctx context.Context, st step) (problem, warning string, err error) {
	src, from := st.src, g.t.From.Repo
	full := src.FullPath()
	if !g.s.Gate.Wants(g.action, from.Key, full) {
		return "", "", nil
	}
	var props model.Properties
	if src.ID != 0 {
		props, err = g.s.Store.Items().Properties(ctx, src.ID)
		if err != nil && !errors.Is(err, kernel.ErrNotFound) {
			return "", "", fmt.Errorf("item: properties of %s: %w", full, err)
		}
	}
	d, err := g.s.before(ctx, g.action, from, full, func(p kernel.Principal) any {
		size := src.Size
		if src.Folder {
			size = 0
		}
		return artapi.TransferPayload{
			Metadata: artapi.UploadMetadata{
				RepoPath:          artapi.NewGateRepoPath(from.Key, full, src.Folder),
				ContentLength:     size,
				LastModified:      src.Modified.UnixMilli(),
				ServletContextURL: artapi.GateClientFrom(ctx).ServletContextURL,
				RepoType:          artapi.GateRepoType(from.Class),
			},
			TargetRepoPath: artapi.NewGateRepoPath(g.t.To.Repo.Key, st.dst, src.Folder),
			Properties:     gateProperties(props),
			UserContext:    artapi.NewGateUserContext(p),
			Class:          from.Class,
		}
	})
	var refused *format.RejectionError
	if errors.As(err, &refused) {
		return fmt.Sprintf("%s:%s: %s", from.Key, full, refused.Message), "", nil
	}
	if err != nil {
		return "", "", err
	}
	if d.Outcome == artapi.GateWarn {
		return "", d.Message, nil
	}
	return "", "", nil
}

// GatesDelete reports whether a delete in repoKey could run a
// BEFORE_DELETE worker, from the gate's in-memory index alone: a caller
// that prepares for GateDelete (checks it would otherwise make in its
// transaction) does so only then.
func (s *Service) GatesDelete(ctx context.Context, repoKey string) bool {
	return s.asks(ctx, artapi.ActionBeforeDelete, repoKey, "")
}

// GateDelete runs BEFORE_DELETE for what deleting t would remove, for a
// caller that deletes in a transaction of its own; it must run before that
// transaction opens, and the caller then marks it WithGatesSettled.
func (s *Service) GateDelete(ctx context.Context, t Target) error {
	if !s.asks(ctx, artapi.ActionBeforeDelete, t.Repo.Key, "") {
		return nil
	}
	trash := !t.Cached
	if trash {
		on, err := TrashEnabled(ctx, s.Store)
		if err != nil {
			return err
		}
		trash = on
	}
	return s.beforeDelete(ctx, t, trash)
}

// beforeDelete runs BEFORE_DELETE for the item at t.Path and each file
// below it whose path a worker's filter selects, before anything is
// removed and outside the delete's transaction (baseline rule 13). The
// first STOP refuses the whole delete [I]; WARN messages go to ctx's
// warning carrier. Folders below the target are not asked about: they go
// with their files. Only when some worker could match the repository is
// anything listed, a page at a time. An item created below the target
// after the listing and before the transaction is deleted unasked; its
// creation was gated (BEFORE_CREATE). A missing target asks nothing, and
// the delete answers the miss.
func (s *Service) beforeDelete(ctx context.Context, t Target, trash bool) error {
	if !s.asks(ctx, artapi.ActionBeforeDelete, t.Repo.Key, "") {
		return nil
	}
	items := s.Store.Items()
	full := strings.Trim(t.Path, "/")
	if full != "" {
		it, err := items.Get(ctx, t.Repo.Key, t.Cached, full)
		switch {
		case errors.Is(err, kernel.ErrNotFound):
			return nil
		case err != nil:
			return fmt.Errorf("item: get %s: %w", full, err)
		}
		if err := s.gateDeleted(ctx, t, it, trash); err != nil || !it.Folder {
			return err
		}
	}
	page := kernel.Page{Limit: kernel.MaxLimit}
	for {
		batch, next, err := items.Descendants(ctx, t.Repo.Key, t.Cached, full, page)
		if err != nil {
			return fmt.Errorf("item: list below %s: %w", full, err)
		}
		if full == "" {
			// A delete of everything keeps the evidence folder (remove),
			// so no worker is asked about a file that stays.
			batch = withoutEvidence(ctx, t.Repo, t.Cached, batch)
		}
		for _, it := range batch {
			if it.Folder {
				continue
			}
			if err := s.gateDeleted(ctx, t, it, trash); err != nil {
				return err
			}
		}
		if next == "" {
			return nil
		}
		page.After = next
	}
}

// gateDeleted runs BEFORE_DELETE for it when a worker's filter selects its
// path.
func (s *Service) gateDeleted(ctx context.Context, t Target, it model.Item, trash bool) error {
	full := it.FullPath()
	if !s.Gate.Wants(artapi.ActionBeforeDelete, t.Repo.Key, full) {
		return nil
	}
	_, err := s.before(ctx, artapi.ActionBeforeDelete, t.Repo, full, func(p kernel.Principal) any {
		repoPath := artapi.NewGateRepoPath(t.Repo.Key, full, it.Folder)
		return artapi.DeletePayload{
			Metadata: artapi.DeleteMetadata{
				RepoPath: repoPath, RepoType: artapi.GateRepoType(t.Repo.Class),
				TriggerMetadataCalculation: true, SkipTrashcan: !trash,
			},
			UserContext: artapi.NewGateUserContext(p),
			ItemInfo: artapi.GateItemInfo{
				RepoPath: repoPath, Name: it.Name,
				Created: it.Created.UnixMilli(), LastModified: it.Modified.UnixMilli(),
			},
			Class: t.Repo.Class,
		}
	})
	return err
}
