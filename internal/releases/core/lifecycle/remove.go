package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path"
	"slices"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/releases/core/authority"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/port"
)

// inProgress is the refusal of a delete or a rollback of a promotion whose
// files are still being placed.
func inProgress(k model.VersionKey) error {
	return apierror.New(http.StatusConflict, "Promotion of Release Bundle "+k.String()+" is in progress")
}

// mayDelete asks d the permission a deleted promotion needs on the bundle,
// with its captured refusal. The text names the bundle and never the
// version or the promotion, so it is the same whether or not they exist.
func mayDelete(d accessapi.Decider, k model.VersionKey) error {
	if authority.AllowBy(d, k, authority.Delete) != nil {
		return forbidden("No permission to delete a Release Bundle in path: " + k.Repository + "/" + k.Name)
	}
	return nil
}

// classes returns the class of every repository by its key, which a
// permission on a path is judged with.
func (s Service) classes(ctx context.Context) (map[string]string, error) {
	all, err := s.Repositories.List(ctx, artifactsapi.RepoFilter{})
	if err != nil {
		return nil, fmt.Errorf("repositories: %w", err)
	}
	out := make(map[string]string, len(all))
	for _, c := range all {
		out[c.Key] = string(c.Class)
	}
	return out, nil
}

// lacking returns the first of files on whose path d does not allow want,
// and whether there is one.
func lacking(
	d accessapi.Decider, classes map[string]string, files []model.PromotedFile, want accessapi.Actions,
) (model.PromotedFile, bool) {
	i := slices.IndexFunc(files, func(f model.PromotedFile) bool {
		target := accessapi.Repo{Key: f.Repository, Class: classes[f.Repository]}
		return !d.Allows(accessapi.ResourceArtifact, target, f.Path, want)
	})
	if i < 0 {
		return model.PromotedFile{}, false
	}
	return files[i], true
}

// discard deletes files, whose rows the caller has dropped or marked (rows
// before files), and then the folders that leaves empty.
func (s Service) discard(ctx context.Context, files []model.PromotedFile) error {
	for _, f := range files {
		if err := s.Items.Delete(ctx, f.Repository, f.Path); err != nil {
			return fmt.Errorf("remove %s/%s: %w", f.Repository, f.Path, err)
		}
	}
	for _, f := range files {
		dir := path.Dir(f.Path)
		if dir == "." {
			continue
		}
		if err := s.Items.PruneFolder(ctx, f.Repository, dir); err != nil {
			return fmt.Errorf("prune %s/%s: %w", f.Repository, dir, err)
		}
	}
	return nil
}

// promotionsOf reads every promotion of the version k, newest first.
func (s Service) promotionsOf(ctx context.Context, k model.VersionKey) ([]model.Promotion, error) {
	q := port.PromotionQuery{
		Repository: k.Repository, Name: k.Name, Version: k.Version, Window: port.Window{Limit: filesPage},
	}
	var out []model.Promotion
	for {
		page, total, err := s.Store.Promotions().List(ctx, q)
		if err != nil {
			return nil, fmt.Errorf("promotions of release bundle %s: %w", k, err)
		}
		out = append(out, page...)
		q.Offset += len(page)
		if len(page) == 0 || q.Offset >= total {
			return out, nil
		}
	}
}

// removePromotion removes the promotion rec inside the transaction in ctx,
// whose caller holds the version's lock: the record with its rows and its
// evidence first, then files, the files the promotion placed and that go
// with it (Promoter.removable, read before anything changed), then the
// folders that empties. A file that was at its target before the promotion
// stays, and so does one another live promotion holds.
//
// The rows the promotion's move marked on earlier promotions go as well:
// deleting a move does not put back what it took, so those promotions hold
// no file at the paths, and a mark left behind would name a promotion that
// is gone.
func (s Service) removePromotion(ctx context.Context, rec model.Promotion, files []model.PromotedFile) error {
	k := rec.Key
	if err := s.Store.Promotions().Delete(ctx, k, rec.Created); err != nil {
		return fmt.Errorf("delete the promotion of release bundle %s: %w", k, err)
	}
	if err := s.Store.Promotions().DropMoved(ctx, k, rec.Created); err != nil {
		return fmt.Errorf("drop what the promotion of release bundle %s moved: %w", k, err)
	}
	if err := s.Evidence.Remove(ctx, k, evidenceName(rec.Created)); err != nil {
		return err //nolint:wrapcheck // the writer names the evidence and the version
	}
	return s.discard(ctx, files)
}

// MayDeletePromotion asks the caller's permission to delete a promotion of
// k, the first thing DeletePromotion asks: for a caller that must refuse
// before it reads the rest of a request.
func (s Service) MayDeletePromotion(ctx context.Context, k model.VersionKey) error {
	d, _ := accessapi.DeciderFrom(ctx)
	return mayDelete(d, k)
}

// DeletePromotion removes the promotion of k created at created: its
// record, and the files it placed that no other live promotion holds. It
// ends before it returns. The version's stage then follows its newest
// remaining COMPLETED promotion.
//
// Delete on the bundle is asked first, so a caller without it is refused
// whether or not the promotion exists; then the promotion (an unknown
// version answers as an unknown promotion), its status, and delete on each
// path that would be removed. A refusal changes nothing.
func (s Service) DeletePromotion(ctx context.Context, k model.VersionKey, created time.Time) error {
	d, _ := accessapi.DeciderFrom(ctx)
	if err := mayDelete(d, k); err != nil {
		return err
	}
	return s.Store.Tx(ctx, func(ctx context.Context) error { //nolint:wrapcheck // the callback names its failures
		now, err := s.Authority.Current(ctx)
		if err != nil {
			return err //nolint:wrapcheck // a typed refusal, or the authority's own fault
		}
		if err := mayDelete(now, k); err != nil {
			return err
		}
		v, err := s.Store.Versions().GetForUpdate(ctx, k)
		switch {
		case errors.Is(err, kernel.ErrNotFound):
			return PromotionNotFound(k, created)
		case err != nil:
			return fmt.Errorf("read release bundle %s: %w", k, err)
		}
		rec, err := s.Store.Promotions().Get(ctx, k, created)
		switch {
		case errors.Is(err, kernel.ErrNotFound):
			return PromotionNotFound(k, created)
		case err != nil:
			return fmt.Errorf("read the promotion of release bundle %s: %w", k, err)
		case rec.Status == model.PromotionStarted:
			return inProgress(k)
		}
		rows, err := s.Promoter.files(ctx, k, created)
		if err != nil {
			return err
		}
		files, err := s.Promoter.removable(ctx, k, created, rows)
		if err != nil {
			return err
		}
		classes, err := s.classes(ctx)
		if err != nil {
			return err
		}
		if f, found := lacking(now, classes, files, accessapi.ActionDelete); found {
			return forbidden("No permission to delete an artifact in path: " + f.Repository + "/" + f.Path)
		}
		if err := s.removePromotion(ctx, rec, files); err != nil {
			return err
		}
		return stage(ctx, s.Store, s.Stages, v)
	})
}

// RemoveAll removes every promotion of the version k with the files they
// placed, inside the transaction in ctx, for the delete of the version
// (bundlev2.PromotionRemover). It asks no permission: the caller has. All
// the records go before any file, so that one promotion of the version
// does not keep a file for another, and the version's stage is left to the
// caller, who deletes the version.
func (s Service) RemoveAll(ctx context.Context, k model.VersionKey) error {
	all, err := s.promotionsOf(ctx, k)
	if err != nil {
		return err
	}
	rows := make([][]model.PromotedFile, len(all))
	for i, rec := range all {
		if rows[i], err = s.Promoter.files(ctx, k, rec.Created); err != nil {
			return err
		}
	}
	for _, rec := range all {
		if err := s.Store.Promotions().Delete(ctx, k, rec.Created); err != nil {
			return fmt.Errorf("delete the promotion of release bundle %s: %w", k, err)
		}
	}
	for i, rec := range all {
		files, err := s.Promoter.removable(ctx, k, rec.Created, rows[i])
		if err != nil {
			return err
		}
		if err := s.discard(ctx, files); err != nil {
			return err
		}
	}
	return nil
}
