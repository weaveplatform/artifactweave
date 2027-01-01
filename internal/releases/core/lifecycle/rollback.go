package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
)

// The overwrite strategies of a rollback. "latest" is accepted and acts as
// "skip", as captured.
const (
	RollbackSkip   = "skip"
	RollbackAll    = "all"
	RollbackLatest = "latest"
)

// RollbackRequest is a rollback whose form has been checked.
type RollbackRequest struct {
	Key model.VersionKey
	// FromStage is the stage the version's latest promotion must be at, ""
	// when the request named none.
	FromStage string
	// OverwriteStrategy is as sent, "" for none, which is "skip".
	OverwriteStrategy string
}

// Rollback is what a rollback did: the stage it rolled back from and the
// stage of the version's newest remaining COMPLETED promotion, "" for
// none.
type Rollback struct{ From, To string }

// rollbackAllowed asks d the three permissions a rollback needs on the
// bundle, in the captured order: Read, distribute, Delete.
func rollbackAllowed(d accessapi.Decider, k model.VersionKey) error {
	if err := allowed(d, k); err != nil {
		return err
	}
	return mayDelete(d, k)
}

// notRolledBack is the captured refusal of a rollback for its strategy or
// for a right on a file.
func notRolledBack(stage string, k model.VersionKey) string {
	return "Failed to rollback from " + stage + " Release Bundle: " + k.String()
}

// restore is one file a move took from an earlier promotion, and what a
// rollback of the move does at its path.
type restore struct {
	row model.PromotedFile
	// put stores the file again; replace does so over other content.
	put, replace bool
	// drop forgets the row: the path holds other content that stays.
	drop bool
}

// taken is an earlier promotion with the rows the rolled-back move marked.
type taken struct {
	promotion model.Promotion
	restores  []restore
}

// RollbackPromotion reverses the latest promotion of r.Key, the newest
// COMPLETED one, which must be at r.FromStage: the record goes with the
// files it placed (removePromotion), and when it was a move the files it
// took from the earlier promotion are put back, that promotion is
// COMPLETED again and holds them as before. It ends before it returns.
//
// At a path that holds other content by now, "skip" and "latest" leave the
// content, and the earlier promotion no longer lists the path; "all"
// replaces it as a promotion does, with the property
// promotion.overwrittenBy. A path that holds the same content is left as it
// is, and the earlier promotion holds the file but does not count as the
// one that placed it, unless a live promotion did.
//
// The order of the refusals: Read, distribute and Delete on the bundle,
// the same for a version that exists and one that does not; no stage
// named; a version that is unknown or has no COMPLETED promotion; a latest
// promotion at another stage, compared with regard to case; a strategy
// that is none; and a missing right on a path: delete where a file is
// removed, write where one is put back, both where one is replaced. A
// refusal changes nothing.
func (s Service) RollbackPromotion(ctx context.Context, r RollbackRequest) (Rollback, error) {
	k := r.Key
	d, _ := accessapi.DeciderFrom(ctx)
	if err := rollbackAllowed(d, k); err != nil {
		return Rollback{}, err
	}
	if r.FromStage == "" {
		return Rollback{}, badRequest("Parameter from_stage must be provided")
	}
	out := Rollback{From: r.FromStage}
	err := s.Store.Tx(ctx, func(ctx context.Context) error {
		now, err := s.Authority.Current(ctx)
		if err != nil {
			return err //nolint:wrapcheck // a typed refusal, or the authority's own fault
		}
		if err := rollbackAllowed(now, k); err != nil {
			return err
		}
		none := badRequest("No promotions found to rollback Release Bundle: " + k.String())
		v, err := s.Store.Versions().GetForUpdate(ctx, k)
		switch {
		case errors.Is(err, kernel.ErrNotFound):
			return none
		case err != nil:
			return fmt.Errorf("read release bundle %s: %w", k, err)
		}
		all, err := s.promotionsOf(ctx, k)
		if err != nil {
			return err
		}
		// A promotion to the stage that is still placing its files is the
		// one the caller means, and it cannot be reversed yet.
		if len(all) > 0 && all[0].Status == model.PromotionStarted && all[0].Stage == r.FromStage {
			return inProgress(k)
		}
		latest, err := s.Store.Promotions().Latest(ctx, k)
		switch {
		case errors.Is(err, kernel.ErrNotFound):
			return none
		case err != nil:
			return fmt.Errorf("latest promotion of release bundle %s: %w", k, err)
		case latest.Stage != r.FromStage:
			return badRequest("Invalid rollback request for Release Bundle " + k.String() +
				": the latest promotion is at the stage " + latest.Stage + ", not " + r.FromStage)
		}
		replaces := false
		switch r.OverwriteStrategy {
		case "", RollbackSkip, RollbackLatest:
		case RollbackAll:
			replaces = true
		default:
			return badRequest(notRolledBack(r.FromStage, k))
		}
		if err := s.reverse(ctx, now, v, latest, all, replaces); err != nil {
			return err
		}
		switch remaining, err := s.Store.Promotions().Latest(ctx, k); {
		case errors.Is(err, kernel.ErrNotFound):
		case err != nil:
			return fmt.Errorf("latest promotion of release bundle %s: %w", k, err)
		default:
			out.To = remaining.Stage
		}
		return nil
	})
	if err != nil {
		return Rollback{}, err //nolint:wrapcheck // the callback names its failures
	}
	return out, nil
}

// reverse is the change of a rollback of latest, one of all, the
// promotions of the locked version v, inside the transaction in ctx. It
// reads what it will do first, asks d's rights on every path, and only
// then changes anything.
//
// The rows of the earlier promotion are put back before a file of latest
// is removed: a file both hold, which a move to the stage it moved from
// leaves, then stays, since the earlier promotion holds it again.
func (s Service) reverse(
	ctx context.Context, d accessapi.Decider, v model.Version, latest model.Promotion, all []model.Promotion, replaces bool,
) error {
	k := v.Key
	rows, err := s.Promoter.files(ctx, k, latest.Created)
	if err != nil {
		return err
	}
	files, err := s.Promoter.removable(ctx, k, latest.Created, rows)
	if err != nil {
		return err
	}
	classes, err := s.classes(ctx)
	if err != nil {
		return err
	}
	var earlier []taken
	if latest.Operation == model.PromotionMove {
		if earlier, err = s.taken(ctx, latest, all, classes, replaces); err != nil {
			return err
		}
	}
	// A file an earlier promotion holds again is not removed.
	var put, replaced []model.PromotedFile
	for _, t := range earlier {
		for _, r := range t.restores {
			switch {
			case r.replace:
				replaced = append(replaced, r.row)
			case r.put:
				put = append(put, r.row)
			case !r.drop && !r.row.Overwritten:
				files = except(files, r.row)
			}
		}
	}
	refused := forbidden(notRolledBack(latest.Stage, k))
	if _, found := lacking(d, classes, files, accessapi.ActionDelete); found {
		return refused
	}
	if _, found := lacking(d, classes, put, accessapi.ActionWrite); found {
		return refused
	}
	if _, found := lacking(d, classes, replaced, accessapi.ActionWrite|accessapi.ActionDelete); found {
		return refused
	}

	if err := s.Store.Promotions().Delete(ctx, k, latest.Created); err != nil {
		return fmt.Errorf("delete the promotion of release bundle %s: %w", k, err)
	}
	if err := s.Store.Promotions().DropMoved(ctx, k, latest.Created); err != nil {
		return fmt.Errorf("drop what the promotion of release bundle %s moved: %w", k, err)
	}
	if err := s.Evidence.Remove(ctx, k, evidenceName(latest.Created)); err != nil {
		return err //nolint:wrapcheck // the writer names the evidence and the version
	}
	for _, t := range earlier {
		if err := s.putBack(ctx, v, t); err != nil {
			return err
		}
	}
	if err := s.discard(ctx, files); err != nil {
		return err
	}
	return stage(ctx, s.Store, s.Stages, v)
}

// except returns files without the one at row's path.
func except(files []model.PromotedFile, row model.PromotedFile) []model.PromotedFile {
	out := make([]model.PromotedFile, 0, len(files))
	for _, f := range files {
		if f.Repository != row.Repository || f.Path != row.Path {
			out = append(out, f)
		}
	}
	return out
}

// taken reads, for each promotion of all, the rows the move of latest
// marked, and decides what the rollback does at each path from what the
// path holds now. Only those rows: what another move took is not this
// rollback's to put back. A row a later promotion had replaced before the
// move held no file then, and gets its mark cleared and nothing else. A
// repository that is not in classes was deleted since the move: nothing can
// be put back there, and the earlier promotion forgets the row.
func (s Service) taken(
	ctx context.Context, latest model.Promotion, all []model.Promotion, classes map[string]string, replaces bool,
) ([]taken, error) {
	var out []taken
	for _, rec := range all {
		if same(rec, latest.Key, latest.Created) {
			continue
		}
		rows, err := s.Promoter.files(ctx, rec.Key, rec.Created)
		if err != nil {
			return nil, err
		}
		t := taken{promotion: rec}
		for _, row := range rows {
			if !row.MovedBy.Equal(latest.Created) {
				continue
			}
			r := restore{row: row}
			if _, exists := classes[row.Repository]; !exists {
				r.drop = true
			} else if !row.Overwritten {
				at := row.Repository + "/" + row.Path
				sha, err := s.Items.SHA256(ctx, row.Repository, row.Path)
				switch {
				case errors.Is(err, kernel.ErrNotFound):
					r.put = true
				case err != nil:
					return nil, fmt.Errorf("read %s: %w", at, err)
				case sha == row.SHA256:
					// Somebody may have deployed it since the move took
					// the promotion's own file. The move being rolled back
					// still counts here: one within a stage holds the file.
					if r.row.Placed, err = s.Promoter.placedAt(ctx, rec, row); err != nil {
						return nil, err
					}
				case replaces:
					r.put, r.replace = true, true
				default:
					r.drop = true
				}
			}
			t.restores = append(t.restores, r)
		}
		if len(t.restores) > 0 {
			out = append(out, t)
		}
	}
	return out, nil
}

// putBack gives the promotion of t its rows again, without their mark,
// stores the files it decided to, and makes the promotion COMPLETED when
// the move had made it MOVED. A file it stores is one the promotion then
// placed, whatever the row said before. A replacement marks every other
// promotion's row at the path first, rows before files, as a promotion
// with the strategy "all" does.
func (s Service) putBack(ctx context.Context, v model.Version, t taken) error {
	k, rec := v.Key, t.promotion
	recorded, err := versionFiles(ctx, s.Store, k)
	if err != nil {
		return err
	}
	type name struct{ packageType, path string }
	byName := make(map[name]model.VersionFile, len(recorded))
	for _, f := range recorded {
		byName[name{f.PackageType, f.Path}] = f
	}
	rows := make([]model.PromotedFile, 0, len(t.restores))
	for _, r := range t.restores {
		if r.drop {
			continue
		}
		row := r.row
		row.MovedBy = time.Time{}
		if r.put {
			at := row.Repository + "/" + row.Path
			props := properties(byName[name{row.PackageType, row.Path}], rec.Properties)
			if r.replace {
				if err := s.Store.Promotions().MarkOverwritten(ctx, row.Repository, row.Path, k, rec.Created); err != nil {
					return fmt.Errorf("promotions at %s: %w", at, err)
				}
				props[model.OverwrittenByProperty] = []string{overwrittenBy(v)}
			}
			if err := s.Items.Put(ctx, artifactsapi.BundlePut{
				Repository: row.Repository, Path: row.Path, SHA256: row.SHA256, Properties: props,
			}); err != nil {
				return fmt.Errorf("store %s: %w", at, err)
			}
			row.Placed = true
		}
		rows = append(rows, row)
	}
	if err := s.Store.Promotions().AddFiles(ctx, k, rec.Created, rows); err != nil {
		return fmt.Errorf("record the files of the promotion of release bundle %s: %w", k, err)
	}
	if rec.Status != model.PromotionMoved {
		return nil
	}
	rec.Status = model.PromotionCompleted
	if err := s.Store.Promotions().Update(ctx, rec); err != nil {
		return fmt.Errorf("complete the promotion of release bundle %s: %w", k, err)
	}
	return nil
}
