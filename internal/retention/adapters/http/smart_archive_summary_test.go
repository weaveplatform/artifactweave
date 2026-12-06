package retentionhttp

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	artgen "github.com/weaveplatform/artifactweave/internal/platform/gen/artifactory"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
	"github.com/weaveplatform/artifactweave/internal/retention/core/archive"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
)

func TestUnitSmartArchiveSummaryProjectsDurableVirtualTotals(t *testing.T) {
	t.Parallel()
	start := time.Unix(1000, 0).UTC()
	finish := start.Add(500 * time.Millisecond)
	policy := model.ArchivePolicy{
		Description: "the admitted configuration", Created: start.Add(-time.Hour), Updated: start.Add(-time.Minute),
		CronExp: "0 0 2 * * ?", DurationMinutes: 5, SkipTrashcan: true,
		Criteria: []byte(`{"future":9007199254740993,"repos":["old-npm"]}`),
	}
	run := model.ArchiveExecution{
		ID: 20, PolicyKey: "original-policy", State: model.ExecutionCompleteWithErrors,
		Started: start, Finished: finish, TriggeredBy: "operator", Total: 4,
		Completed: 2, Failed: 1, TotalBytes: 300, SuccessBytes: 120, FailureBytes: 30,
	}
	summary := storekit.Get[artgen.ArchiveRunSummaryReport](t)(smartArchiveSummary(archive.SmartRunSummary{
		Run: run, Policy: &policy, ObservedAt: finish.Add(time.Hour),
		Counts: &archive.SmartRunCounts{Total: 3, Processed: 1, Failed: 1},
	}))
	storekit.Same(t, "timing", &artgen.ArchiveRunTiming{
		StartedAt: &start, FinishedAt: &finish, DurationMillis: new(500),
	}, summary.ExecutionSummary)
	storekit.Same(t, "run identity", &artgen.ArchiveRunPolicySummary{
		PolicyName: new("original-policy"), RunId: new(20), DryRun: new(false),
		Status: new("COMPLETE_WITH_ERRORS"), TriggeredBy: new("operator"),
	}, summary.PolicySummary)
	storekit.Same(t, "actual item and virtual byte totals", &artgen.ArchiveRunItemSummary{
		ItemType: new("package"), TotalItems: new(3), ProcessedItems: new(1),
		FailedItems: new(1), ProcessedVirtualSizeBytes: new(120),
	}, summary.ProcessedItemsSummary)
	data := storekit.Get[[]byte](t)(json.Marshal(summary))
	for _, field := range []string{`"future":9007199254740993`, `"maxRunDurationMillis":300000`, `"skipTrashCan":true`} {
		if !strings.Contains(string(data), field) {
			t.Fatalf("summary missing %s: %s", field, data)
		}
	}
	if strings.Contains(string(data), "processedPhysicalSizeBytes") {
		t.Fatalf("summary reported unmeasured physical bytes: %s", data)
	}
}

func TestUnitSmartArchiveSummaryRejectsCorruptFrozenCriteria(t *testing.T) {
	t.Parallel()
	_, err := smartArchiveSummary(archive.SmartRunSummary{Policy: &model.ArchivePolicy{Criteria: []byte(`[1]`)}})
	storekit.WantErr(t, err, kernel.ErrStore)
}

func TestUnitSmartArchiveSummaryKeepsDryAndPendingState(t *testing.T) {
	t.Parallel()
	at := time.Unix(1000, 0).UTC()
	run := model.ArchiveExecution{ID: 21, DryRun: true, State: model.ExecutionPending}
	waiting := storekit.Get[artgen.ArchiveRunSummaryReport](t)(smartArchiveSummary(archive.SmartRunSummary{Run: run, ObservedAt: at, Counts: &archive.SmartRunCounts{}}))
	storekit.Same(t, "pending timing", &artgen.ArchiveRunTiming{}, waiting.ExecutionSummary)
	storekit.Same(t, "new pending run has known zero counts", &artgen.ArchiveRunItemSummary{
		ItemType: new("package"), TotalItems: new(0), ProcessedItems: new(0),
		FailedItems: new(0), ProcessedVirtualSizeBytes: new(0),
	}, waiting.ProcessedItemsSummary)
	if waiting.RunConfiguration != nil {
		t.Fatal("summary invented policy configuration")
	}
	run.Started, run.State = at, model.ExecutionInProgress
	run.Total, run.Completed, run.SuccessBytes = 2, 1, 100
	active := storekit.Get[artgen.ArchiveRunSummaryReport](t)(smartArchiveSummary(archive.SmartRunSummary{
		Run: run, ObservedAt: at.Add(100 * time.Millisecond),
		Counts: &archive.SmartRunCounts{Total: 1, Processed: 1},
	}))
	storekit.Same(t, "active timing", &artgen.ArchiveRunTiming{
		StartedAt: &at, DurationMillis: new(100),
	}, active.ExecutionSummary)
	storekit.Same(t, "active dry progress", &artgen.ArchiveRunItemSummary{
		ItemType: new("package"), TotalItems: new(1), ProcessedItems: new(1),
		FailedItems: new(0), ProcessedVirtualSizeBytes: new(100),
	}, active.ProcessedItemsSummary)
}

func TestUnitSmartArchiveSummaryOmitsUnknownHistoricalCounts(t *testing.T) {
	t.Parallel()
	run := model.ArchiveExecution{
		ID: 22, State: model.ExecutionCompleteWithErrors, Total: 5, Completed: 3, Failed: 2, SuccessBytes: 128,
	}
	summary := storekit.Get[artgen.ArchiveRunSummaryReport](t)(smartArchiveSummary(archive.SmartRunSummary{Run: run}))
	storekit.Same(t, "historical wire bytes and only known fields",
		`{"itemType":"package","processedVirtualSizeBytes":128}`,
		string(storekit.Get[[]byte](t)(json.Marshal(summary.ProcessedItemsSummary))))
}
