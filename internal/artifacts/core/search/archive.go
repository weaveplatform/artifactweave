package search

import (
	"context"
	"errors"
	"fmt"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/aql"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// ArchiveItemReader evaluates find queries against locally stored files.
// The caller owns preview authorization and the enclosing metadata transaction.
func ArchiveItemReader(store Store) artifactsapi.ArchiveItemReader {
	return func(ctx context.Context, in artifactsapi.ArchiveItemQuery) ([]artifactsapi.ArchiveItem, error) {
		q, err := aql.Parse(in.AQL)
		if err != nil {
			return nil, fmt.Errorf("%w: %s", kernel.ErrInvalid, err)
		}
		if q.Domain != aql.DomainItems || q.Action != aql.Find || q.Transitive {
			return nil, fmt.Errorf("archive queries must use items.find without transitive search: %w", kernel.ErrInvalid)
		}
		if err := q.CheckRelativeBounds(); err != nil {
			return nil, fmt.Errorf("%w: %s", kernel.ErrInvalid, err)
		}
		refs, err := archiveRepositories(ctx, store.Repos(), in.ProjectKey)
		if err != nil {
			return nil, err
		}
		// An archive query selects file identities, so it does not need
		// item projections, virtual expansion or synthesized root rows.
		run := &aql.Query{
			Domain: aql.DomainItems,
			Criteria: aql.And{
				q.Criteria,
				aql.RepoSet{Refs: refs},
				&aql.FieldCriterion{Field: aql.FieldType, Op: aql.OpEq, Text: "file"},
			},
			Sort: q.Sort, Offset: q.Offset, HasOffset: q.HasOffset,
			Limit: q.Limit, HasLimit: q.HasLimit,
		}
		// Resolve exact names against the admitted local keys so a legacy
		// local repository ending in -cache is read as a local repository.
		repos := make(aql.Repositories, len(refs))
		for _, ref := range refs {
			repos[ref.Key] = aql.Repository{Class: aql.RepoLocal}
		}
		run.Resolve(ctx, repos)
		hits, err := store.Items().Search(ctx, run, aql.Options{Now: in.At})
		if err != nil {
			if errors.Is(err, aql.ErrInvalid) || errors.Is(err, aql.ErrUnsupported) {
				return nil, fmt.Errorf("%w: %s", kernel.ErrInvalid, err)
			}
			return nil, fmt.Errorf("read archive item matches: %w", err)
		}
		out := make([]artifactsapi.ArchiveItem, 0, len(hits))
		for _, hit := range hits {
			item := hit.Item
			out = append(out, artifactsapi.ArchiveItem{
				ID: item.ID, Repository: item.RepoKey, Path: item.FullPath(), Parent: item.Path, Size: item.Size,
			})
		}
		return out, nil
	}
}

func archiveRepositories(ctx context.Context, repositories port.RepoStore, project string) ([]aql.RepoRef, error) {
	refs := []aql.RepoRef{}
	for _, class := range []repo.Class{repo.Local, repo.Federated} {
		page, err := repositories.Page(ctx, port.RepoListing{
			Class: class, ProjectKey: project, Visible: []port.RepoSet{{Every: true}},
		})
		if err != nil {
			return nil, fmt.Errorf("read archive repository scope: %w", err)
		}
		for _, summary := range page.Repos {
			refs = append(refs, aql.RepoRef{Key: summary.Key})
		}
	}
	return refs, nil
}
