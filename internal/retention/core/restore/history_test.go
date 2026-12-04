package restore_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
	"github.com/weaveplatform/artifactweave/internal/retention/core/port"
	"github.com/weaveplatform/artifactweave/internal/retention/core/restore"
)

func TestUnitRestoreHistoryFiltersBeforePagingAndRetriesPage(t *testing.T) {
	ctx := t.Context()
	db := inmem.New()
	from := time.Date(2026, time.November, 10, 0, 0, 0, 0, time.UTC)
	to := from.Add(time.Hour)
	add := func(kind model.ExecutionKind, start time.Time) int64 {
		t.Helper()
		return storekit.Get[model.ArchiveExecution](t)(db.Archive().CreateExecution(ctx, model.ArchiveExecution{
			Kind: kind, State: model.ExecutionComplete, Started: start,
		})).ID
	}

	older := add(model.ExecutionRestore, from.Add(-time.Microsecond))
	lower := add(model.ExecutionRestore, from)
	want := []int64{lower}
	for range kernel.DefaultLimit {
		want = append(want, add(model.ExecutionRestore, from.Add(time.Minute)))
		add(model.ExecutionArchive, from.Add(time.Minute))
		add(model.ExecutionPurge, from.Add(time.Minute))
	}
	upper := add(model.ExecutionRestore, to)
	want = append(want, upper)
	slices.Reverse(want)
	newer := add(model.ExecutionRestore, to.Add(time.Microsecond))
	unknownStart := add(model.ExecutionRestore, time.Time{})

	fault := &restoreHistoryFault{ArchiveStore: db.Archive()}
	service := restore.Service{Store: restoreArchiveOverride{Store: db, archive: fault}}
	_, err := service.History(to, from)
	storekit.WantErr(t, err, model.ErrInvalidRestore)
	storekit.Same(t, "reversed window makes no query", 0, fault.queries)
	pages := storekit.Get[*kernel.Pages[model.ArchiveExecution]](t)(service.History(from, to))

	first, ok, err := pages.Next(ctx)
	storekit.Must(t, err)
	storekit.Same(t, "one full page after filtering", kernel.DefaultLimit, len(first))
	storekit.Same(t, "first page exists", true, ok)
	storekit.Same(t, "upper bound is included and newest", upper, first[0].ID)
	_, _, err = pages.Next(ctx)
	storekit.WantErr(t, err, errRestoreHistoryPage)
	tail := restoreExecutionIDs(t, pages)
	got := append(restoreIDs(first), tail...)
	storekit.Same(t, "complete window in descending ID order", want, got)

	service.Store = db
	fromOnly := storekit.Get[*kernel.Pages[model.ArchiveExecution]](t)(service.History(from, time.Time{}))
	storekit.Same(t, "from-only window includes newer executions", append([]int64{newer}, want...), restoreExecutionIDs(t, fromOnly))
	toOnly := storekit.Get[*kernel.Pages[model.ArchiveExecution]](t)(service.History(time.Time{}, to))
	storekit.Same(t, "to-only window includes older executions", append(slices.Clone(want), older), restoreExecutionIDs(t, toOnly))
	all := storekit.Get[*kernel.Pages[model.ArchiveExecution]](t)(service.History(time.Time{}, time.Time{}))
	storekit.Same(t, "unbounded history includes restores without a start", append(append([]int64{unknownStart, newer}, want...), older), restoreExecutionIDs(t, all))
}

var errRestoreHistoryPage = errors.New("restore history page temporarily unavailable")

type restoreArchiveOverride struct {
	restore.Store
	archive port.ArchiveStore
}

func (s restoreArchiveOverride) Archive() port.ArchiveStore { return s.archive }

type restoreHistoryFault struct {
	port.ArchiveStore
	queries int
}

func (f *restoreHistoryFault) Executions(
	ctx context.Context, filter port.ExecutionFilter, page kernel.Page,
) ([]model.ArchiveExecution, string, error) {
	f.queries++
	if f.queries == 2 {
		return nil, "", errRestoreHistoryPage
	}
	return f.ArchiveStore.Executions(ctx, filter, page)
}

func restoreExecutionIDs(t *testing.T, pages *kernel.Pages[model.ArchiveExecution]) []int64 {
	t.Helper()
	var ids []int64
	for {
		items, ok, err := pages.Next(t.Context())
		storekit.Must(t, err)
		if !ok {
			return ids
		}
		ids = append(ids, restoreIDs(items)...)
	}
}

func restoreIDs(items []model.ArchiveExecution) []int64 {
	ids := make([]int64, 0, len(items))
	for _, item := range items {
		ids = append(ids, item.ID)
	}
	return ids
}
