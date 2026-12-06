package retentionhttp

import (
	"time"

	artgen "github.com/weaveplatform/artifactweave/internal/platform/gen/artifactory"
	"github.com/weaveplatform/artifactweave/internal/retention/core/archive"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
)

func smartArchiveSummary(summary archive.SmartRunSummary) (artgen.ArchiveRunSummaryReport, error) {
	run := summary.Run
	timing := artgen.ArchiveRunTiming{StartedAt: optionalTime(run.Started), FinishedAt: optionalTime(run.Finished)}
	end := run.Finished
	if end.IsZero() {
		end = summary.ObservedAt
	}
	if !run.Started.IsZero() && !end.Before(run.Started) {
		timing.DurationMillis = new(int(end.Sub(run.Started).Milliseconds()))
	}
	out := artgen.ArchiveRunSummaryReport{
		PolicySummary: &artgen.ArchiveRunPolicySummary{
			PolicyName: &run.PolicyKey, RunId: new(int(run.ID)), DryRun: &run.DryRun,
			Status: new(string(run.State)), TriggeredBy: optionalString(run.TriggeredBy),
		},
		ExecutionSummary: &timing,
		ProcessedItemsSummary: &artgen.ArchiveRunItemSummary{
			ItemType: new("package"),
			// A cold copy can share a blob with another item or reuse bytes
			// already uploaded by another run.
			ProcessedVirtualSizeBytes: new(int(run.SuccessBytes)),
		},
	}
	if counts := summary.Counts; counts != nil {
		out.ProcessedItemsSummary.TotalItems = new(int(counts.Total))
		out.ProcessedItemsSummary.ProcessedItems = new(int(counts.Processed))
		out.ProcessedItemsSummary.FailedItems = new(int(counts.Failed))
	}
	if summary.Policy != nil {
		cfg, err := smartArchiveRunConfiguration(*summary.Policy)
		if err != nil {
			return artgen.ArchiveRunSummaryReport{}, err
		}
		out.RunConfiguration = &cfg
	}
	return out, nil
}

func smartArchiveRunConfiguration(policy model.ArchivePolicy) (artgen.ArchiveRunConfiguration, error) {
	criteria, err := storedArchiveDocument(policy.Criteria)
	if err != nil {
		return artgen.ArchiveRunConfiguration{}, err
	}
	schedule := artgen.ArchiveRunSchedule{CronExpression: &policy.CronExp}
	if policy.DurationMinutes > 0 {
		schedule.MaxRunDurationMillis = new(policy.DurationMinutes * int(time.Minute/time.Millisecond))
	}
	out := artgen.ArchiveRunConfiguration{
		CreatedAt: optionalTime(policy.Created), ModifiedAt: optionalTime(policy.Updated),
		Description: optionalString(policy.Description), SkipTrashCan: &policy.SkipTrashcan, Schedule: &schedule,
	}
	if len(criteria) != 0 {
		values := make(map[string]any, len(criteria))
		for key, value := range criteria {
			values[key] = value
		}
		out.CleanupCriteria = &values
	}
	return out, nil
}
