package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/releases/core/authority"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/port"
)

// PromotionQuery selects the promotions of one bundle name, or of one of
// its versions when Version is set. Prefix keeps those whose version, stage
// or creator starts with it; OrderBy is an order of port.PromotionQuery.
type PromotionQuery struct {
	Repository, Name, Version string
	Prefix                    string
	OrderBy                   string
	Asc                       bool
	port.Window
}

// Promotions returns one window of the promotions q selects, newest first
// unless q orders them otherwise, and how many q selects. Read is asked
// first, on the version or else on the name, so a caller without it is
// refused whether or not anything is recorded. A name or a version without
// a promotion is an empty list.
func (s Service) Promotions(ctx context.Context, q PromotionQuery) ([]model.Promotion, int, error) {
	var err error
	if q.Version != "" {
		err = s.Authority.Allow(ctx, model.VersionKey{Repository: q.Repository, Name: q.Name, Version: q.Version}, authority.Read)
	} else {
		err = s.Authority.AllowName(ctx, q.Repository, q.Name, authority.Read)
	}
	if err != nil {
		return nil, 0, err //nolint:wrapcheck // the typed refusal
	}
	page, total, err := s.Store.Promotions().List(ctx, port.PromotionQuery{
		Repository: q.Repository, Name: q.Name, Version: q.Version, Prefix: q.Prefix,
		OrderBy: q.OrderBy, Asc: q.Asc, Window: q.Window,
	})
	if err != nil {
		return nil, 0, fmt.Errorf("promotions of release bundle %s/%s: %w", q.Repository, q.Name, err)
	}
	return page, total, nil
}

// Promotion returns one promotion of k, or PromotionNotFound. Read is asked
// first.
func (s Service) Promotion(ctx context.Context, k model.VersionKey, created time.Time) (model.Promotion, error) {
	if err := s.Authority.Allow(ctx, k, authority.Read); err != nil {
		return model.Promotion{}, err //nolint:wrapcheck // the typed refusal
	}
	p, err := s.Store.Promotions().Get(ctx, k, created)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		return model.Promotion{}, PromotionNotFound(k, created)
	case err != nil:
		return model.Promotion{}, fmt.Errorf("read the promotion of release bundle %s: %w", k, err)
	}
	return p, nil
}

// Status returns the promotion of k whose status is asked for, with the two
// captured answers of what is not there: the version's 404 when k is not
// recorded, and "No audit record was found" when the version has no
// promotion of that time. Read is asked first.
func (s Service) Status(ctx context.Context, k model.VersionKey, created time.Time) (model.Promotion, error) {
	if err := s.Authority.Allow(ctx, k, authority.Read); err != nil {
		return model.Promotion{}, err //nolint:wrapcheck // the typed refusal
	}
	if _, err := s.version(ctx, k); err != nil {
		return model.Promotion{}, err
	}
	p, err := s.Store.Promotions().Get(ctx, k, created)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		return model.Promotion{}, errNoAudit
	case err != nil:
		return model.Promotion{}, fmt.Errorf("read the promotion of release bundle %s: %w", k, err)
	}
	return p, nil
}

// PromotedFiles returns every file the promotion of k lists, by repository
// and path: the read takes no window, as captured. A file a move took is
// left out, so a MOVED promotion lists none; a file a later promotion
// replaced stays, with the SHA-256 this promotion placed. The caller has
// read the promotion, which asked Read.
func (s Service) PromotedFiles(ctx context.Context, k model.VersionKey, created time.Time) ([]model.PromotedFile, error) {
	rows, err := s.Promoter.files(ctx, k, created)
	if err != nil {
		return nil, err
	}
	out := make([]model.PromotedFile, 0, len(rows))
	for _, f := range rows {
		if f.MovedBy.IsZero() {
			out = append(out, f)
		}
	}
	return out, nil
}

// readable is the predicate of the two reads that name no bundle: the
// versions the request's caller may read.
func (s Service) readable(ctx context.Context) func(model.VersionKey) bool {
	d, _ := accessapi.DeciderFrom(ctx)
	return func(k model.VersionKey) bool { return authority.AllowBy(d, k, authority.Read) == nil }
}

// ByStage returns one window of the versions of a storing repository whose
// current stage is stage, each as the promotion that put it there, newest
// first unless asc. It refuses no caller: the versions the caller may not
// read are left out before the window is cut, so a page does not tell how
// many there are. The stage is compared with regard to case, as captured.
func (s Service) ByStage(ctx context.Context, repository, stage string, asc bool, w port.Window) ([]model.Promotion, error) {
	versions, _, err := s.Store.Versions().List(ctx, port.VersionQuery{
		Repository: repository, Stage: stage, Statuses: []model.VersionStatus{model.VersionCompleted},
		Allowed: s.readable(ctx), OrderBy: port.OrderPromotionCreated, Asc: asc, Window: w,
	})
	if err != nil {
		return nil, fmt.Errorf("release bundles at stage %s: %w", stage, err)
	}
	out := make([]model.Promotion, 0, len(versions))
	for _, v := range versions {
		p, err := s.Store.Promotions().Get(ctx, v.Key, v.CurrentPromotion)
		switch {
		case errors.Is(err, kernel.ErrNotFound):
			// Deleted since the list was read.
			continue
		case err != nil:
			return nil, fmt.Errorf("read the promotion of release bundle %s: %w", v.Key, err)
		}
		out = append(out, p)
	}
	return out, nil
}

// ByArtifact returns one window of the promotions of a storing repository
// that list the file at repositoryPath, "<repository>/<path>", newest
// first. As ByStage it refuses no caller and leaves out what the caller may
// not read before the window is cut. A path that names no file of a
// promotion, a folder or a repository alone, is an empty list.
func (s Service) ByArtifact(ctx context.Context, repository, repositoryPath string, w port.Window) ([]model.Promotion, error) {
	if err := w.Check(); err != nil {
		return nil, err //nolint:wrapcheck // the port's sentinel
	}
	target, path, ok := strings.Cut(strings.Trim(repositoryPath, "/"), "/")
	if !ok || path == "" {
		return []model.Promotion{}, nil
	}
	rows, err := s.Store.Promotions().Protecting(ctx, target, path)
	if err != nil {
		return nil, fmt.Errorf("promotions at %s: %w", repositoryPath, err)
	}
	may := s.readable(ctx)
	out := []model.Promotion{}
	skipped := 0
	for _, p := range rows {
		if p.Key.Repository != repository || !p.Status.Live() || !may(p.Key) {
			continue
		}
		if skipped < w.Offset {
			skipped++
			continue
		}
		if len(out) < w.Limit {
			out = append(out, p)
		}
	}
	return out, nil
}
