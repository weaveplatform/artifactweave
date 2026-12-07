package archive_test

import (
	"context"
	"errors"
	"strconv"
	"testing"
	"time"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/schedule"
	platformmem "github.com/weaveplatform/artifactweave/internal/platform/store/inmem"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
	"github.com/weaveplatform/artifactweave/internal/retention/core/archive"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
	"github.com/weaveplatform/artifactweave/internal/retention/core/port"
)

func (f *archiveWorkerFixture) policies() archive.Policies {
	return archive.Policies{
		Store: f.store, Schedules: platformmem.New(f.db).Schedules(), Now: f.runs.Now,
		Authorize: func(ctx context.Context) (archive.Authority, error) {
			return f.runs.Authorize(ctx, nil)
		},
	}
}

func archiveTrigger(f *archiveWorkerFixture, revision, id string) schedule.Trigger {
	return schedule.Trigger{
		Reference: schedule.Reference{Kind: archive.RetentionScheduleKind, Key: f.policy.Key},
		Revision:  revision, Fire: f.runs.Now(), ID: id, Fence: func(context.Context) error { return nil },
	}
}

func TestUnitArchiveScheduleRefreshesOwnerAndFencesAdmission(t *testing.T) {
	t.Parallel()
	f := newArchiveWorkerFixture(t)
	ctx := t.Context()
	policies := f.policies()
	unowned := archiveTrigger(f, "legacy-schedule", "old-occurrence")
	if r := storekit.Get[archive.RunDetails](t)(f.runs.ScheduledRun(ctx, unowned)); r.ID != 0 {
		t.Fatalf("unowned legacy schedule ran: %+v", r)
	}
	old := storekit.Get[archive.PolicyStatus](t)(policies.Get(ctx, f.policy.Family, f.policy.Key))
	if !old.NextRun.IsZero() {
		t.Fatalf("unowned legacy schedule advertised a run: %+v", old)
	}
	saved := storekit.Get[archive.PolicyStatus](t)(policies.Update(ctx, f.policy.Key, f.policy))
	owner := storekit.Get[model.ArchiveScheduleOwner](t)(f.store.ArchiveRuns().ScheduleOwner(ctx, f.policy.Family, f.policy.Key))
	if owner.PolicyGeneration != f.policy.Generation || owner.Caller.TokenID != "stored-reference" || saved.NextRun.IsZero() {
		t.Fatalf("schedule edit did not bind its verified caller: %+v, %+v", owner, saved)
	}
	stale := archiveTrigger(f, "old-revision", "stale-occurrence")
	if got := storekit.Get[archive.RunDetails](t)(f.runs.ScheduledRun(ctx, stale)); got.ID != 0 {
		t.Fatalf("obsolete revision admitted a run: %+v", got)
	}

	current := archiveTrigger(f, owner.Revision, "current-occurrence")
	f.authority.Store(false)
	if got := storekit.Get[archive.RunDetails](t)(f.runs.ScheduledRun(ctx, current)); got.ID != 0 {
		t.Fatalf("revoked schedule owner admitted a run: %+v", got)
	}
	f.authority.Store(true)
	lost := current
	lost.Fence = func(context.Context) error { return kernel.ErrConflict }
	rolledBack, err := f.runs.ScheduledRun(ctx, lost)
	storekit.WantErr(t, err, kernel.ErrConflict)
	if rolledBack.ID != 0 {
		t.Fatalf("returned a rolled-back execution ID: %+v", rolledBack)
	}
	_, err = f.store.ArchiveRuns().RunForOccurrence(ctx, current.ID)
	storekit.WantErr(t, err, kernel.ErrNotFound)
	got := storekit.Get[archive.RunDetails](t)(f.runs.ScheduledRun(ctx, current))
	replay := storekit.Get[archive.RunDetails](t)(f.runs.ScheduledRun(ctx, current))
	if got.ID == 0 || got.ID != replay.ID || got.TriggeredBy != owner.Caller.Name {
		t.Fatalf("scheduled admission or replay lost its owner: %+v, %+v", got, replay)
	}
	_, err = f.runs.ManualRun(ctx, f.policy.Family, f.policy.Key, false)
	storekit.WantErr(t, err, kernel.ErrInvalid)
	other := archiveTrigger(f, owner.Revision, "overlapping-occurrence")
	if got := storekit.Get[archive.RunDetails](t)(f.runs.ScheduledRun(ctx, other)); got.ID != 0 {
		t.Fatalf("overlapping scheduled occurrence admitted more work: %+v", got)
	}
}

func TestUnitArchiveScheduledAndManualAdmissionHaveExclusivePolicyOwnership(t *testing.T) {
	t.Parallel()
	f := newArchiveWorkerFixture(t)
	ctx := t.Context()
	_ = storekit.Get[archive.PolicyStatus](t)(f.policies().Update(ctx, f.policy.Key, f.policy))
	owner := storekit.Get[model.ArchiveScheduleOwner](t)(f.store.ArchiveRuns().ScheduleOwner(ctx, f.policy.Family, f.policy.Key))
	start := make(chan struct{})
	type result struct {
		run archive.RunDetails
		err error
	}
	manual, scheduled := make(chan result, 1), make(chan result, 1)
	go func() {
		<-start
		r, err := f.runs.ManualRun(ctx, f.policy.Family, f.policy.Key, false)
		manual <- result{r, err}
	}()
	go func() {
		<-start
		r, err := f.runs.ScheduledRun(ctx, archiveTrigger(f, owner.Revision, "raced-occurrence"))
		scheduled <- result{r, err}
	}()
	close(start)
	m, s := <-manual, <-scheduled
	if s.err != nil || m.err != nil && !errors.Is(m.err, kernel.ErrInvalid) || (s.run.ID > 0) == (m.run.ID > 0) {
		t.Fatalf("manual=%+v, scheduled=%+v; expected one admission", m, s)
	}
	other := f.policy
	other.Key = "independent-policy"
	storekit.Must(t, f.store.Archive().CreatePolicy(ctx, other))
	independent := storekit.Get[archive.RunDetails](t)(f.runs.ManualRun(ctx, other.Family, other.Key, false))
	if independent.State != model.ExecutionPending {
		t.Fatalf("independent archive policy could not admit work: %+v", independent)
	}
}

func TestUnitArchiveNoColdAdmissionAndSmartDryRun(t *testing.T) {
	t.Parallel()
	f := newArchiveWorkerFixture(t)
	ctx := t.Context()
	f.runs.ColdAvailable = false
	run := storekit.Get[archive.RunDetails](t)(f.runs.ManualRun(ctx, f.policy.Family, f.policy.Key, false))
	if run.State != model.ExecutionFailed || run.Reason != model.ArchiveColdUnavailable || run.Total != 0 ||
		run.Started.IsZero() || !run.Finished.Equal(run.Started) {
		t.Fatalf("missing-cold execution: %+v", run)
	}
	_, err := f.runs.Queue.Get(ctx, archive.WorkKind, strconv.FormatInt(run.ID, 10))
	storekit.WantErr(t, err, kernel.ErrNotFound)
	estimate := storekit.Get[archive.Estimate](t)(f.runs.Selection.Preview(ctx, f.policy, f.runs.Now()))
	if estimate.Count != 2 || estimate.TotalSize != 18 {
		t.Fatalf("missing cold changed selection: %+v", estimate)
	}

	smart := model.ArchivePolicy{Key: "smart", Family: model.ArchiveSmartV2, Generation: "smart", Enabled: false}
	storekit.Must(t, f.store.Archive().CreatePolicy(ctx, smart))
	_, err = f.runs.ManualRun(ctx, smart.Family, smart.Key, true)
	storekit.WantErr(t, err, kernel.ErrInvalid)
	smart.Enabled = true
	storekit.Must(t, f.store.Archive().UpdatePolicy(ctx, smart))
	dry := storekit.Get[archive.RunDetails](t)(f.runs.ManualRun(ctx, smart.Family, smart.Key, true))
	if dry.State != model.ExecutionPending || !dry.DryRun {
		t.Fatalf("enabled smart dry run needs no cold storage: %+v", dry)
	}
}

func TestUnitArchiveStopAndDurationAtUnitBoundary(t *testing.T) {
	t.Parallel()
	for _, cause := range []model.ArchiveRunReason{model.ArchiveStopped, model.ArchiveDurationExceeded, ""} {
		name := string(cause)
		if cause == "" {
			name = "last_unit_completes"
		}
		t.Run(name, func(t *testing.T) {
			f := newArchiveWorkerFixture(t)
			f.policy.DurationMinutes = 1
			storekit.Must(t, f.store.Archive().UpdatePolicy(t.Context(), f.policy))
			run := f.admitFixture(t)
			worker := f.lease(t, run.ID, "worker")
			at := f.runs.Now()
			storekit.Must(t, f.runs.Queue.Extend(t.Context(), worker.Kind, worker.Key, worker.Generation, at.Add(5*time.Minute), at))
			f.runs.Move = func(ctx context.Context, req artifactsapi.ArchiveRequest, _ bool, checks artifactsapi.ArchiveChecks) (artifactsapi.ArchiveResult, error) {
				if cause == model.ArchiveStopped && req.Item.ID == 1 || cause == "" && req.Item.ID == 2 {
					if err := f.runs.Stop(ctx, run.PolicyFamily, run.ID); err != nil {
						return artifactsapi.ArchiveResult{}, err
					}
				}
				if cause == model.ArchiveDurationExceeded && req.Item.ID == 1 {
					f.clock.Add(time.Minute.Microseconds())
				}
				size := int64(7)
				if req.Item.ID == 2 {
					size = 11
				}
				return f.commitMove(ctx, req, checks, size)
			}
			storekit.Must(t, f.runs.Execute(t.Context(), worker))
			got := storekit.Get[archive.RunDetails](t)(f.runs.Get(t.Context(), run.PolicyFamily, run.ID))
			completed, size, second := int64(1), int64(7), int64(0)
			if cause == "" {
				completed, size, second = 2, 18, 1
			}
			if got.State != model.ExecutionComplete || got.Reason != cause || got.Total != 2 || got.Completed != completed ||
				got.Failed != 0 || got.SuccessBytes != size || !got.Finished.Equal(f.runs.Now()) || f.countMoves(t, 2) != second {
				t.Fatalf("unit boundary did not preserve truthful progress: %+v", got)
			}
		})
	}
}

func TestUnitArchiveSmartScheduleEnableDisableAndStopScopes(t *testing.T) {
	t.Parallel()
	f := newArchiveWorkerFixture(t)
	ctx := t.Context()
	policies := f.policies()
	policies.ProjectIncarnation = func(context.Context, string) (string, error) { return "alpha-incarnation", nil }
	f.runs.ProjectIncarnation = policies.ProjectIncarnation
	project := model.ArchivePolicy{Key: "alpha-project", Family: model.ArchiveSmartV2, ProjectKey: "alpha", CronExp: f.policy.CronExp}
	global := project
	global.Key, global.ProjectKey = "global-policy", ""
	for _, p := range []model.ArchivePolicy{project, global} {
		_ = storekit.Get[archive.PolicyStatus](t)(policies.Create(ctx, p.Key, p))
		storekit.Must(t, policies.Enable(ctx, p.Key, true))
	}
	owner := storekit.Get[model.ArchiveScheduleOwner](t)(f.store.ArchiveRuns().ScheduleOwner(ctx, project.Family, project.Key))
	storekit.Must(t, policies.Enable(ctx, project.Key, true))
	storekit.Same(t, "same editor keeps schedule position", owner,
		storekit.Get[model.ArchiveScheduleOwner](t)(f.store.ArchiveRuns().ScheduleOwner(ctx, project.Family, project.Key)))

	trigger := archiveTrigger(f, owner.Revision, "project-occurrence")
	trigger.Reference = schedule.Reference{Kind: archive.SmartScheduleKind, Key: project.Key}
	projectRun := storekit.Get[archive.RunDetails](t)(f.runs.ScheduledRun(ctx, trigger))
	globalRun := storekit.Get[archive.RunDetails](t)(f.runs.ManualRun(ctx, global.Family, global.Key, false))
	projectSummary := storekit.Get[archive.SmartRunSummary](t)(f.runs.SmartSummary(ctx, projectRun.ID))
	storekit.Same(t, "scheduled summary actor", "system", projectSummary.Run.TriggeredBy)
	globalSummary := storekit.Get[archive.SmartRunSummary](t)(f.runs.SmartSummary(ctx, globalRun.ID))
	storekit.Same(t, "manual summary actor", globalRun.TriggeredBy, globalSummary.Run.TriggeredBy)
	projectPolicies := policies
	projectPolicies.Authorize = func(context.Context) (archive.Authority, error) { return policyAuthority("alpha"), nil }
	storekit.WantErr(t, projectPolicies.DisableGlobal(ctx), kernel.ErrForbidden)
	storekit.Must(t, policies.DisableGlobal(ctx))
	storekit.Must(t, policies.DisableGlobal(ctx))
	_, err := f.store.ArchiveRuns().ScheduleOwner(ctx, global.Family, global.Key)
	storekit.WantErr(t, err, kernel.ErrNotFound)
	storekit.Same(t, "global disable preserves project schedule", owner,
		storekit.Get[model.ArchiveScheduleOwner](t)(f.store.ArchiveRuns().ScheduleOwner(ctx, project.Family, project.Key)))
	_, err = f.runs.ManualRun(ctx, global.Family, global.Key, false)
	storekit.WantErr(t, err, kernel.ErrInvalid)
	disabled := storekit.Get[archive.RunDetails](t)(f.runs.Get(ctx, global.Family, globalRun.ID))
	if !disabled.State.Active() || disabled.StopRequested {
		t.Fatalf("global disable stopped admitted work: %+v", disabled)
	}
	storekit.Must(t, f.runs.StopGlobal(ctx))
	checked := storekit.Get[archive.RunDetails](t)(f.runs.Get(ctx, project.Family, projectRun.ID))
	if checked.StopRequested {
		t.Fatalf("global stop hit a project run: %+v", checked)
	}
	checked = storekit.Get[archive.RunDetails](t)(f.runs.Get(ctx, global.Family, globalRun.ID))
	if !checked.StopRequested {
		t.Fatalf("global stop missed a global run: %+v", checked)
	}

	storekit.Must(t, policies.Enable(ctx, project.Key, false))
	_, err = f.store.ArchiveRuns().ScheduleOwner(ctx, project.Family, project.Key)
	storekit.WantErr(t, err, kernel.ErrNotFound)
	trigger.ID = "disabled-project-occurrence"
	if got := storekit.Get[archive.RunDetails](t)(f.runs.ScheduledRun(ctx, trigger)); got.ID != 0 {
		t.Fatalf("disabled policy could admit scheduled work: %+v", got)
	}
	storekit.Must(t, f.runs.StopPolicy(ctx, project.Family, project.Key))
	storekit.Must(t, f.runs.StopPolicy(ctx, project.Family, project.Key))
	checked = storekit.Get[archive.RunDetails](t)(f.runs.Get(ctx, project.Family, projectRun.ID))
	if !checked.StopRequested {
		t.Fatalf("policy stop missed the current run: %+v", checked)
	}
	storekit.Must(t, f.runs.Execute(ctx, f.lease(t, projectRun.ID, "worker")))
	storekit.Must(t, f.runs.Stop(ctx, project.Family, projectRun.ID))
	storekit.Must(t, policies.Delete(ctx, project.Family, project.Key))
}

func TestUnitArchiveAdmittedPolicySnapshotAndCurrentDelete(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"edit_and_disable", "key_replaced", "delete_permission_revoked"} {
		t.Run(action, func(t *testing.T) {
			f := newArchiveWorkerFixture(t)
			ctx := t.Context()
			run := f.admitFixture(t)
			if action == "key_replaced" {
				storekit.Must(t, f.store.Archive().DeletePolicy(ctx, f.policy.Family, f.policy.Key))
				f.policy.Generation = "new-policy-lifetime"
				storekit.Must(t, f.store.Archive().CreatePolicy(ctx, f.policy))
			}
			f.runs.Move = func(ctx context.Context, req artifactsapi.ArchiveRequest, _ bool, checks artifactsapi.ArchiveChecks) (artifactsapi.ArchiveResult, error) {
				if req.Item.ID == 1 {
					return f.commitMove(ctx, req, checks, 7)
				}
				switch action {
				case "edit_and_disable":
					p := f.policy
					p.Enabled, p.Criteria = false, []byte(`{"aqlQuery":"invalid new selector"}`)
					if err := f.store.Archive().UpdatePolicy(ctx, p); err != nil {
						return artifactsapi.ArchiveResult{}, err
					}
				case "delete_permission_revoked":
					f.enforce.Store(true)
				}
				return f.commitMove(ctx, req, checks, 11)
			}
			storekit.Must(t, f.runs.Execute(ctx, f.lease(t, run.ID, "worker")))
			got := storekit.Get[archive.RunDetails](t)(f.runs.Get(ctx, run.PolicyFamily, run.ID))
			switch action {
			case "edit_and_disable":
				if got.State != model.ExecutionComplete || got.Completed != 2 || f.countMoves(t, 2) != 1 {
					t.Fatalf("admitted run lost its frozen policy: %+v", got)
				}
			case "key_replaced":
				if got.State != model.ExecutionFailed || got.Reason != model.ArchivePolicyChanged || got.Completed != 0 {
					t.Fatalf("recreated policy authorized an earlier run: %+v", got)
				}
			case "delete_permission_revoked":
				unit := storekit.Get[model.ArchiveRunUnit](t)(f.store.ArchiveRuns().Unit(ctx, run.ID, 2))
				if got.State != model.ExecutionCompleteWithErrors || got.Completed != 1 || got.Failed != 1 ||
					unit.Reason != "access_denied" || f.countMoves(t, 2) != 0 {
					t.Fatalf("archive administration bypassed missing Delete: %+v, %+v", got, unit)
				}
			}
		})
	}
}

type archiveFaultQueue struct {
	work.WorkQueue
}

func (q archiveFaultQueue) Enqueue(context.Context, string, string, []byte, time.Time) error {
	return kernel.ErrStore
}

// EnqueueNow fails too: admission enqueues, a stop request enqueues now.
func (q archiveFaultQueue) EnqueueNow(context.Context, string, string, []byte, time.Time) error {
	return kernel.ErrStore
}

func TestUnitArchiveQueueFailureRollsBackAdmissionAndStop(t *testing.T) {
	t.Parallel()
	f := newArchiveWorkerFixture(t)
	ctx := t.Context()
	queue := f.runs.Queue
	f.runs.Queue = archiveFaultQueue{queue}
	_, err := f.runs.ManualRun(ctx, f.policy.Family, f.policy.Key, false)
	storekit.WantErr(t, err, kernel.ErrStore)
	executions, _, err := f.store.Archive().Executions(ctx, port.ExecutionFilter{}, kernel.Page{})
	storekit.Must(t, err)
	if len(executions) != 0 {
		t.Fatalf("failed enqueue committed an archive run: %+v", executions)
	}

	f.runs.Queue = queue
	run := f.admitFixture(t)
	f.runs.Queue = archiveFaultQueue{queue}
	storekit.WantErr(t, f.runs.Stop(ctx, run.PolicyFamily, run.ID), kernel.ErrStore)
	status := storekit.Get[archive.RunDetails](t)(f.runs.Get(ctx, run.PolicyFamily, run.ID))
	if status.StopRequested {
		t.Fatalf("failed enqueue committed a stop intent: %+v", status)
	}
}

func TestUnitArchiveReplacementWorkerDoesNotStartStoppedUnit(t *testing.T) {
	t.Parallel()
	f := newArchiveWorkerFixture(t)
	ctx := t.Context()
	run := f.admitFixture(t)
	worker := f.lease(t, run.ID, "old-worker")
	item := make(chan work.WorkItem, 1)
	f.runs.Move = func(ctx context.Context, req artifactsapi.ArchiveRequest, _ bool, checks artifactsapi.ArchiveChecks) (artifactsapi.ArchiveResult, error) {
		if req.Item.ID != 1 {
			t.Error("replacement worker started later archive content")
			return artifactsapi.ArchiveResult{}, kernel.ErrConflict
		}
		storekit.Must(t, f.runs.Stop(ctx, run.PolicyFamily, run.ID))
		f.clock.Add(2 * time.Minute.Microseconds())
		item <- f.lease(t, run.ID, "replacement-worker")
		return f.commitMove(ctx, req, checks, 7)
	}
	storekit.WantErr(t, f.runs.Execute(ctx, worker), work.ErrUnsettled)
	storekit.Must(t, f.runs.Execute(ctx, <-item))
	status := storekit.Get[archive.RunDetails](t)(f.runs.Get(ctx, run.PolicyFamily, run.ID))
	if status.State != model.ExecutionComplete || status.Reason != model.ArchiveStopped || status.Completed != 0 ||
		status.Failed != 0 || f.countMoves(t, 1) != 0 || f.countMoves(t, 2) != 0 {
		t.Fatalf("replacement worker changed stopped content or counts: %+v", status)
	}
}

type archiveScheduleFault struct {
	schedule.Store
}

func (archiveScheduleFault) Put(context.Context, schedule.State) error { return kernel.ErrStore }

func TestUnitArchiveScheduleWriteFailureRollsBackOwnerAndPolicy(t *testing.T) {
	t.Parallel()
	f := newArchiveWorkerFixture(t)
	ctx := t.Context()
	policies := f.policies()
	policies.Schedules = archiveScheduleFault{policies.Schedules}
	p := f.policy
	p.Description = "must roll back"
	_, err := policies.Update(ctx, p.Key, p)
	storekit.WantErr(t, err, kernel.ErrStore)
	_, err = f.store.ArchiveRuns().ScheduleOwner(ctx, p.Family, p.Key)
	storekit.WantErr(t, err, kernel.ErrNotFound)
	saved := storekit.Get[model.ArchivePolicy](t)(f.store.Archive().Policy(ctx, p.Family, p.Key))
	storekit.Same(t, "policy unchanged after position fault", f.policy, saved)
}

func TestUnitArchiveAdmissionRefusesInvalidRequestAndCurrentScope(t *testing.T) {
	t.Parallel()
	f := newArchiveWorkerFixture(t)
	ctx := t.Context()
	runs := f.runs
	_, err := runs.ManualRun(ctx, f.policy.Family, f.policy.Key, true)
	storekit.WantErr(t, err, kernel.ErrInvalid)
	_, err = runs.ManualRun(ctx, f.policy.Family, "unknown", false)
	storekit.WantErr(t, err, kernel.ErrNotFound)
	_, err = runs.ScheduledRun(ctx, schedule.Trigger{Reference: schedule.Reference{Kind: archive.SmartScheduleKind}})
	storekit.WantErr(t, err, kernel.ErrInvalid)
	storekit.WantErr(t, runs.StopPolicy(ctx, "unknown", f.policy.Key), kernel.ErrInvalid)
	runs.Authorize = func(context.Context, *kernel.CredentialReference) (archive.RunAuthority, error) {
		return testArchiveAuthority{policyAuthority: "alpha"}, nil
	}
	storekit.WantErr(t, runs.StopGlobal(ctx), kernel.ErrForbidden)
	storekit.WantErr(t, runs.StopPolicy(ctx, f.policy.Family, f.policy.Key), kernel.ErrForbidden)
	_, err = runs.ManualRun(ctx, f.policy.Family, f.policy.Key, false)
	storekit.WantErr(t, err, kernel.ErrForbidden)
	p := model.ArchivePolicy{Key: "foreign", Family: model.ArchiveSmartV2, Enabled: true, ProjectKey: "beta"}
	storekit.Must(t, f.store.Archive().CreatePolicy(ctx, p))
	_, err = runs.ManualRun(ctx, p.Family, p.Key, false)
	storekit.WantErr(t, err, kernel.ErrForbidden)
	runs.Authorize = func(context.Context, *kernel.CredentialReference) (archive.RunAuthority, error) {
		return nil, kernel.ErrBadCredentials
	}
	_, err = runs.ManualRun(ctx, f.policy.Family, f.policy.Key, false)
	storekit.WantErr(t, err, kernel.ErrBadCredentials)
	storekit.WantErr(t, runs.StopGlobal(ctx), kernel.ErrBadCredentials)
}

func TestUnitArchiveLegacySmartEnablementRestoresScheduleOwner(t *testing.T) {
	t.Parallel()
	f := newArchiveWorkerFixture(t)
	ctx := t.Context()
	p := model.ArchivePolicy{Key: "historical-smart", Family: model.ArchiveSmartV2, Generation: "historical", Enabled: true, CronExp: f.policy.CronExp}
	storekit.Must(t, f.store.Archive().CreatePolicy(ctx, p))
	policies := f.policies()
	storekit.Must(t, policies.Enable(ctx, p.Key, true))
	owner := storekit.Get[model.ArchiveScheduleOwner](t)(f.store.ArchiveRuns().ScheduleOwner(ctx, p.Family, p.Key))
	ref := schedule.Reference{Kind: archive.SmartScheduleKind, Key: p.Key}
	position := storekit.Get[schedule.State](t)(policies.Schedules.Get(ctx, ref))
	if owner.Caller.TokenID != "stored-reference" || owner.Revision != position.Revision {
		t.Fatalf("authorized enablement missed the durable schedule owner: %+v, %+v", owner, position)
	}
}

func TestUnitArchiveWorkRechecksColdAvailabilityAndProjectLifetime(t *testing.T) {
	t.Parallel()
	t.Run("cold_tier_removed", func(t *testing.T) {
		f := newArchiveWorkerFixture(t)
		run := f.admitFixture(t)
		f.runs.ColdAvailable = false
		storekit.Must(t, f.runs.Execute(t.Context(), f.lease(t, run.ID, "worker")))
		got := storekit.Get[archive.RunDetails](t)(f.runs.Get(t.Context(), run.PolicyFamily, run.ID))
		if got.Reason != model.ArchiveColdUnavailable || got.State != model.ExecutionFailed || got.Total != 0 {
			t.Fatalf("cold disappeared before work: %+v", got)
		}
	})
	t.Run("project_recreated", func(t *testing.T) {
		f := newArchiveWorkerFixture(t)
		p := model.ArchivePolicy{Key: "project-scope", Family: model.ArchiveSmartV2, Generation: "original", Enabled: true, ProjectKey: "alpha"}
		storekit.Must(t, f.store.Archive().CreatePolicy(t.Context(), p))
		incarnation := "original-incarnation"
		f.runs.ProjectIncarnation = func(context.Context, string) (string, error) { return incarnation, nil }
		run := storekit.Get[archive.RunDetails](t)(f.runs.ManualRun(t.Context(), p.Family, p.Key, false))
		incarnation = "recreated-incarnation"
		storekit.Must(t, f.runs.Execute(t.Context(), f.lease(t, run.ID, "worker")))
		got := storekit.Get[archive.RunDetails](t)(f.runs.Get(t.Context(), p.Family, run.ID))
		if got.Reason != model.ArchiveAuthorityEnded || got.State != model.ExecutionFailed || got.Total != 0 {
			t.Fatalf("recreated project inherited archive execution: %+v", got)
		}
	})
}
