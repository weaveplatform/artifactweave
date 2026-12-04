package item

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/format"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
)

type archiveReindexRequest struct {
	Repository  model.RepositoryIncarnation `json:"repository"`
	PackageType repo.PackageType            `json:"package_type"`
}

var errArchiveReindexObsolete = errors.New("archive reindex repository was replaced")

func (s *Service) enqueueArchiveReindex(ctx context.Context, c repo.Config, incarnation model.RepositoryIncarnation) error {
	data, err := json.Marshal(archiveReindexRequest{Repository: incarnation, PackageType: c.PackageType})
	if err != nil {
		return fmt.Errorf("encode archive reindex request: %w", err)
	}
	return s.enqueue(ctx, format.KindArchiveReindex, c.Key, data)
}

func (s *Service) archiveReindexWork(ctx context.Context, job work.WorkItem) error {
	var req archiveReindexRequest
	if err := json.Unmarshal(job.Payload, &req); err != nil {
		return fmt.Errorf("%w: decode archive reindex request: %w", work.ErrPermanent, err)
	}
	if req.Repository == "" || req.PackageType == "" {
		return fmt.Errorf("%w: missing archive reindex repository identity", work.ErrPermanent)
	}
	c, err := s.archiveReindexRepository(ctx, job.Key, req)
	if errors.Is(err, errArchiveReindexObsolete) {
		return nil
	}
	if err != nil {
		return err
	}
	h, ok := s.format(c.PackageType).(format.Reindexer)
	if !ok {
		return fmt.Errorf("%w: archive reindex unsupported for %s", work.ErrPermanent, c.PackageType)
	}
	env := s.env()
	env.Move, env.Remove, env.Derive, env.Underive = nil, nil, nil, nil
	env.Store = archiveReindexStore{Store: env.Store, guard: func(ctx context.Context) error {
		if s.GuardAuthority != nil {
			if err := s.GuardAuthority(ctx); err != nil {
				return fmt.Errorf("guard archive reindex: %w", err)
			}
		}
		current, err := s.archiveReindexRepository(ctx, job.Key, req)
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(current, c) {
			return fmt.Errorf("archive reindex configuration changed during discovery: %w", kernel.ErrConflict)
		}
		return nil
	}}
	if err := h.Reindex(ctx, env, c); err != nil && !errors.Is(err, errArchiveReindexObsolete) {
		return fmt.Errorf("reindex archive repository: %w", err)
	}
	return nil
}

func (s *Service) archiveReindexRepository(ctx context.Context, key string, req archiveReindexRequest) (repo.Config, error) {
	source, err := s.Store.RemoteCache().Source(ctx, key)
	if errors.Is(err, kernel.ErrNotFound) {
		return repo.Config{}, errArchiveReindexObsolete
	}
	if err != nil {
		return repo.Config{}, fmt.Errorf("read archive reindex repository identity: %w", err)
	}
	if source.Repository != req.Repository {
		return repo.Config{}, errArchiveReindexObsolete
	}
	c, err := s.Store.Repos().Get(ctx, key)
	if errors.Is(err, kernel.ErrNotFound) {
		return repo.Config{}, errArchiveReindexObsolete
	}
	if err != nil {
		return repo.Config{}, fmt.Errorf("read archive reindex configuration: %w", err)
	}
	if c.PackageType != req.PackageType || (c.Class != repo.Local && c.Class != repo.Federated) {
		return repo.Config{}, errArchiveReindexObsolete
	}
	return c, nil
}

type archiveReindexStore struct {
	format.Store
	guard func(context.Context) error
}

// Native reindexers can gather content before beginning their publication
// transaction. Retake the repository lifetime lock before any queued writes.
func (s archiveReindexStore) Tx(ctx context.Context, fn func(context.Context) error) error {
	if err := s.Store.Tx(ctx, func(ctx context.Context) error {
		if err := s.guard(ctx); err != nil {
			return err
		}
		return fn(ctx)
	}); err != nil {
		return fmt.Errorf("archive reindex transaction: %w", err)
	}
	return nil
}
