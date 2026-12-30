package search

import (
	"container/heap"
	"context"
	"fmt"
	"math"
	"slices"
	"time"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/aql"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// ArchivedAQLSearch evaluates item criteria over the cold metadata index.
func ArchivedAQLSearch(ctx context.Context, store port.ArchivedItemStore, query string, opts aql.Options) (aql.Response, error) {
	q, err := parseArchivedAQL(query)
	if err != nil {
		return aql.Response{}, err
	}
	if opts.Now.IsZero() {
		opts.Now = time.Now().UTC()
	}
	return findArchivedAQL(ctx, store, q, opts)
}

func parseArchivedAQL(raw string) (*aql.Query, error) {
	q, err := aql.Parse(raw)
	if err != nil {
		return nil, invalid(AQLMessage(err), err)
	}
	switch {
	case q.Domain != aql.DomainItems || q.Action != aql.Find:
		return nil, invalid("archive AQL requires items.find", nil)
	case q.Transitive || q.Joins() || q.Relates() || q.VirtualRepos():
		return nil, invalid("archive AQL supports archived item fields, properties and statistics", nil)
	}
	if err := q.CheckCalendarBounds(); err != nil {
		return nil, invalid(AQLMessage(err), err)
	}
	return q, nil
}

// archivedAQLRow keeps the archive metadata paired with its ordinary item
// representation. Matching and ordering use the original item coordinates.
type archivedAQLRow struct {
	namespace string
	hit       aql.Hit
}

func archivedRow(record model.ArchivedItem) (archivedAQLRow, error) {
	it := record.Item
	parent, name, depth, err := kernel.SplitItemPath(it.FullPath())
	if err != nil {
		return archivedAQLRow{}, fmt.Errorf("read archived item path: %w", err)
	}
	// Copies of one hot item have distinct archive IDs. That is also the
	// index order for ties, irrespective of the original item's lifecycle.
	it.ID, it.Path, it.Name, it.Depth = record.ID, parent, name, depth
	hit := aql.Hit{Item: it, Properties: record.Properties}
	if record.Stats != (model.ItemStats{}) {
		hit.Stats = &record.Stats
	}
	return archivedAQLRow{namespace: record.Namespace, hit: hit}, nil
}

func findArchivedAQL(
	ctx context.Context, store port.ArchivedItemStore, q *aql.Query, opts aql.Options,
) (aql.Response, error) {
	offset, limit := q.Window(opts)
	if limit == 0 {
		return q.Response(nil), nil
	}
	if store == nil {
		return aql.Response{}, fmt.Errorf("archive metadata index unavailable: %w", kernel.ErrStore)
	}
	// One extra match detects hard-cap truncation without counting the
	// entire archive for queries in its natural ID order.
	canTrim := opts.Max > 0 && (!q.HasLimit || q.Limit > opts.Max)
	lookahead := limit
	if canTrim && lookahead < math.MaxInt {
		lookahead++
	}
	rows, err := scanArchivedAQL(ctx, store, q, opts.Now, offset, lookahead)
	if err != nil {
		return aql.Response{}, err
	}
	trimmed := limit >= 0 && len(rows) > limit
	if trimmed {
		rows = rows[:limit]
	}
	hits := make([]aql.Hit, 0, len(rows))
	for _, row := range rows {
		hit := row.hit
		hit.Item.RepoKey = row.namespace + "/" + hit.Item.RepoKey
		hits = append(hits, hit)
	}
	out := q.Response(hits)
	if trimmed {
		out.Notification = aql.TrimmedNotification
	}
	return out, nil
}

func scanArchivedAQL(
	ctx context.Context, store port.ArchivedItemStore, q *aql.Query, at time.Time, offset, limit int,
) ([]archivedAQLRow, error) {
	rows := archiveRowHeap{query: q}
	ordered := q.Sort == nil
	keep := math.MaxInt
	if !ordered && limit >= 0 && offset <= math.MaxInt-limit {
		keep = offset + limit
	}
	page := kernel.Page{Limit: kernel.MaxLimit}
	for {
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("scan archived AQL: %w", err)
		}
		batch, next, err := store.Items(ctx, port.ArchivedFilter{}, page)
		if err != nil {
			return nil, fmt.Errorf("read archived AQL page: %w", err)
		}
		for _, record := range batch {
			// Archived evidence is restored with the file it is about and
			// found by no search, as hot evidence is.
			if record.Expired(at) || artifactsapi.IsEvidencePath(record.Item.FullPath()) {
				continue
			}
			row, err := archivedRow(record)
			if err != nil {
				return nil, err
			}
			if !q.Match(row.hit, at) {
				continue
			}
			if ordered {
				if offset != 0 {
					offset--
					continue
				}
				rows.values = append(rows.values, row)
				if len(rows.values) == limit {
					return rows.values, nil
				}
			} else {
				rows.offer(row, keep)
			}
		}
		if next == "" {
			break
		}
		page.After = next
	}
	if !ordered {
		slices.SortFunc(rows.values, rows.compare)
		return rows.values[min(offset, len(rows.values)):], nil
	}
	return rows.values, nil
}

// archiveRowHeap retains the best offset+limit rows for custom sorts. Its
// root is the last retained row, so better candidates replace it in O(log n).
type archiveRowHeap struct {
	query  *aql.Query
	values []archivedAQLRow
}

func (h archiveRowHeap) compare(a, b archivedAQLRow) int {
	return h.query.Compare(a.hit.Item, b.hit.Item)
}
func (h archiveRowHeap) Len() int           { return len(h.values) }
func (h archiveRowHeap) Less(i, j int) bool { return h.compare(h.values[i], h.values[j]) > 0 }
func (h archiveRowHeap) Swap(i, j int)      { h.values[i], h.values[j] = h.values[j], h.values[i] }
func (h *archiveRowHeap) Push(x any)        { h.values = append(h.values, x.(archivedAQLRow)) }
func (h *archiveRowHeap) Pop() any {
	last := len(h.values) - 1
	out := h.values[last]
	h.values[last] = archivedAQLRow{}
	h.values = h.values[:last]
	return out
}

func (h *archiveRowHeap) offer(row archivedAQLRow, keep int) {
	if len(h.values) < keep {
		heap.Push(h, row)
	} else if h.compare(row, h.values[0]) < 0 {
		h.values[0] = row
		heap.Fix(h, 0)
	}
}
