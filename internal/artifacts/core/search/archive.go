package search

import (
	"context"
	"errors"
	"fmt"
	"math"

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
			return nil, fmt.Errorf("%w: %w", kernel.ErrInvalid, err)
		}
		if q.Domain != aql.DomainItems || q.Action != aql.Find || q.Transitive {
			return nil, fmt.Errorf("archive queries must use items.find without transitive search: %w", kernel.ErrInvalid)
		}
		if err := q.CheckCalendarBounds(); err != nil {
			return nil, fmt.Errorf("%w: %w", kernel.ErrInvalid, err)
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
		if in.Probe != nil {
			parent, name, _, err := kernel.SplitItemPath(in.Probe.Path)
			if err != nil {
				return nil, fmt.Errorf("archive item probe: %w: %w", kernel.ErrInvalid, err)
			}
			run.Criteria = aql.And{
				run.Criteria,
				archiveExactField(aql.FieldRepo, in.Probe.Repository),
				archiveExactField(aql.FieldPath, parent),
				archiveExactField(aql.FieldName, name),
			}
			run.Offset, run.HasOffset, run.Limit, run.HasLimit = 0, false, 1, true
		}
		// Resolve exact names against the admitted local keys so a legacy
		// local repository ending in -cache is read as a local repository.
		repos := make(aql.Repositories, len(refs))
		for _, ref := range refs {
			repos[ref.Key] = aql.Repository{Class: aql.RepoLocal}
		}
		run.Resolve(ctx, repos)
		return readArchiveItems(ctx, store.Items(), run, in)
	}
}

// AQL treats a bare asterisk as a wildcard even with equality. An archive
// probe addresses a literal file path, including any asterisk in its name.
func archiveExactField(field aql.Field, value string) aql.Node {
	if value == "*" {
		return aql.And{
			&aql.FieldCriterion{Field: field, Op: aql.OpGte, Text: value},
			&aql.FieldCriterion{Field: field, Op: aql.OpLte, Text: value},
		}
	}
	return &aql.FieldCriterion{Field: field, Op: aql.OpEq, Text: value}
}

func readArchiveItems(
	ctx context.Context,
	items port.ItemStore,
	q *aql.Query,
	in artifactsapi.ArchiveItemQuery,
) ([]artifactsapi.ArchiveItem, error) {
	out := []artifactsapi.ArchiveItem{}
	offset, left := q.Window(aql.Options{})
	for {
		page := *q
		if in.Visit != nil {
			const pageLimit = 128
			page.Offset, page.HasOffset, page.Limit, page.HasLimit = offset, true, pageLimit, true
			if left >= 0 {
				page.Limit = min(page.Limit, left)
			}
		}
		hits, err := items.Search(ctx, &page, aql.Options{Now: in.At})
		if err != nil {
			if errors.Is(err, aql.ErrInvalid) || errors.Is(err, aql.ErrUnsupported) {
				return nil, fmt.Errorf("%w: %w", kernel.ErrInvalid, err)
			}
			return nil, fmt.Errorf("read archive item matches: %w", err)
		}
		for _, hit := range hits {
			item := hit.Item
			row := artifactsapi.ArchiveItem{
				ID: item.ID, Repository: item.RepoKey, Path: item.FullPath(), Parent: item.Path, Size: item.Size,
				SHA256: item.Actual.SHA256, Updated: item.Updated,
			}
			if in.Visit == nil {
				out = append(out, row)
			} else if err := in.Visit(row); err != nil {
				return nil, fmt.Errorf("visit archive item: %w", err)
			}
		}
		if in.Visit == nil {
			return out, nil
		}
		if len(hits) < page.Limit || len(hits) == 0 || left == len(hits) {
			return nil, nil
		}
		if offset > math.MaxInt-len(hits) {
			return nil, fmt.Errorf("archive item offset overflow: %w", kernel.ErrInvalid)
		}
		offset += len(hits)
		if left >= 0 {
			left -= len(hits)
		}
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
