package storetest

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
	"github.com/weaveplatform/artifactweave/internal/retention/api"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
	"github.com/weaveplatform/artifactweave/internal/retention/core/port"
)

// testCleanupSubjects proves that a store keeps release bundle and build
// subject entries whole, hands them out in position order, counts their bytes
// in a run's totals and lists their runs beside package runs.
func testCleanupSubjects(t *testing.T, store port.Store) {
	t.Helper()
	ctx, cs := t.Context(), store.Cleanup()
	p := cleanupPolicy("subjects", model.CleanupBuild, "")
	p.Criteria = model.CleanupCriteria{CreatedBeforeInDays: 30, Builds: []model.CleanupTarget{{Name: "app-*"}}}
	storekit.Must(t, cs.CreatePolicy(ctx, p))
	r := storekit.Get[model.CleanupRun](t)(cs.CreateRun(ctx, model.CleanupRun{PolicyKey: p.Key, ItemType: model.CleanupBuild, Status: api.RunInProgress, Started: storekit.At(1)}))
	r.TriggerID = r.ID
	storekit.Must(t, cs.UpdateRun(ctx, r))
	storekit.Must(t, cs.CreateExecution(ctx, model.CleanupExecution{RunID: r.ID, Policy: p, Credential: p.ExecutionCredential, At: storekit.At(1)}))
	created := time.Date(2026, 1, 2, 3, 4, 5, 6000, time.UTC)
	entry := func(id int64, state model.CleanupEntryState, bytes int64) model.CleanupEntry {
		return model.CleanupEntry{
			RunID: r.ID, EntityID: id, VersionID: id, Revision: 1, Kind: model.CleanupSubjectEntry, State: state, Reason: "selected",
			Subject: &model.CleanupSubject{
				ItemType: model.CleanupBuild, Repository: "artifactory-build-info", Name: fmt.Sprintf("app-%d", id), Version: "7",
				Created: created, Revision: fmt.Sprintf("r%d", id), Stages: []string{"QA"}, InBundle: true, Files: 2, Bytes: bytes,
			},
		}
	}
	tx := func(fn func(context.Context) error) { storekit.Must(t, store.Tx(ctx, fn)) }
	tx(func(ctx context.Context) error {
		return cs.CreateProgress(ctx, model.CleanupProgress{RunID: r.ID, Revision: 1, Phase: model.CleanupRepositories})
	})
	_, err := cs.PendingSubject(ctx, r.ID)
	storekit.WantErr(t, err, kernel.ErrNotFound)
	// Created out of order: the lowest position is pending first.
	for _, e := range []model.CleanupEntry{entry(3, model.CleanupPending, 30), entry(1, model.CleanupDeleted, 100), entry(2, model.CleanupPending, 0), entry(4, model.CleanupSelected, 5)} {
		tx(func(ctx context.Context) error {
			_, err := cs.CreateEntry(ctx, e)
			return err //nolint:wrapcheck // the store names its refusal
		})
	}
	first := storekit.Get[model.CleanupEntry](t)(cs.PendingSubject(ctx, r.ID))
	if first.EntityID != 2 || first.Kind != model.CleanupSubjectEntry || first.Subject == nil {
		t.Fatal("the first pending subject is not the lowest position", first.EntityID)
	}
	want := entry(2, model.CleanupPending, 0)
	if !model.SameCleanupIntent(want, first) || !first.Subject.Created.Equal(created) || first.Subject.Bytes != 0 || !first.Subject.InBundle ||
		len(first.Subject.Stages) != 1 || first.Subject.Revision != "r2" || first.Subject.Files != 2 {
		t.Fatal("the store did not keep the subject whole", first.Subject)
	}
	// Acknowledging it with kept paths keeps the intent and moves to the next.
	next := first
	next.Revision++
	next.State, next.Reason = model.CleanupDeleted, "removed_with_kept_paths"
	next.Subject.Kept = []string{"libs/app.jar"}
	tx(func(ctx context.Context) error { return cs.AdvanceEntry(ctx, first.Revision, next) })
	stale := first
	stale.Revision++
	stale.State = model.CleanupSkipped
	if err := store.Tx(ctx, func(ctx context.Context) error { return cs.AdvanceEntry(ctx, first.Revision, stale) }); !errors.Is(err, kernel.ErrConflict) {
		t.Fatal("a stale acknowledgement replaced a removal", err)
	}
	if storekit.Get[model.CleanupEntry](t)(cs.PendingSubject(ctx, r.ID)).EntityID != 3 {
		t.Fatal("the acknowledged subject is still pending")
	}
	rows, _, err := cs.Entries(ctx, port.CleanupEntryQuery{RunID: r.ID, Kind: model.CleanupSubjectEntry, State: model.CleanupDeleted}, kernel.Page{Limit: 10})
	storekit.Must(t, err)
	if len(rows) != 2 || rows[1].EntityID != 2 || len(rows[1].Subject.Kept) != 1 || rows[1].Subject.Kept[0] != "libs/app.jar" {
		t.Fatal("the acknowledgement lost its kept paths", rows)
	}
	// Totals: deleted 100 + 0, selected 5, pending 30; a subject has no
	// checksum, so its bytes are counted as content of its own.
	storekit.Same(t, "subject totals", model.CleanupOutcomeTotals{
		Items: 4, Pending: 1, Selected: 1, Deleted: 2,
		SelectedVirtualBytes: 5, SelectedContentBytes: 5, DeletedVirtualBytes: 100, DeletedContentBytes: 100,
	}, storekit.Get[model.CleanupOutcomeTotals](t)(cs.OutcomeTotals(ctx, r.ID)))

	r.Status, r.CleanedItems, r.CleanedSize, r.TotalItems = api.RunCompleted, 2, 100, 4
	storekit.Must(t, cs.UpdateRun(ctx, r))
	for _, tc := range []struct {
		types []model.CleanupItemType
		want  int64
	}{
		{nil, 1},
		{[]model.CleanupItemType{model.CleanupBuild}, 1},
		{[]model.CleanupItemType{model.CleanupReleaseBundle, model.CleanupBuild}, 1},
		{[]model.CleanupItemType{model.CleanupPackage}, 0},
	} {
		page := storekit.Get[port.RunPage](t)(cs.RunPage(ctx, port.RunListing{Scopes: []port.RunScope{{}}, ItemTypes: tc.types, Limit: 10}))
		if page.Total != tc.want || int64(len(page.Runs)) != tc.want {
			t.Fatal("the run page did not list the build run by its type", tc.types, page.Total)
		}
		if tc.want == 1 {
			got := page.Runs[0]
			if got.Run.ID != r.ID || got.Run.ItemType != model.CleanupBuild || got.Policy.ItemType != model.CleanupBuild || got.CleanedContentBytes != 100 ||
				got.Policy.ExecutionCredential.Name != "" || len(got.Policy.Criteria.Builds) != 1 {
				t.Fatal("the build run lost its facts", got.Run.ID, got.CleanedContentBytes)
			}
		}
	}
}
