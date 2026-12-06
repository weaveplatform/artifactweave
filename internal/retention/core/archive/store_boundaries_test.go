package archive_test

import (
	"context"
	"fmt"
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

type archiveBoundaryStore struct {
	port.ArchiveRunPersistence
	fault string
}

func (s archiveBoundaryStore) Archive() port.ArchiveStore {
	return archiveBoundaryPublic{s.ArchiveRunPersistence.Archive(), s.fault}
}

func (s archiveBoundaryStore) ArchiveRuns() port.ArchiveRunsStore {
	return archiveBoundaryState{s.ArchiveRunPersistence.ArchiveRuns(), s.fault}
}

type archiveBoundaryPublic struct {
	port.ArchiveStore
	fault string
}

func (s archiveBoundaryPublic) Policy(ctx context.Context, family model.ArchiveFamily, key string) (model.ArchivePolicy, error) {
	if s.fault == "policy" {
		return model.ArchivePolicy{}, kernel.ErrStore
	}
	return s.ArchiveStore.Policy(ctx, family, key) //nolint:wrapcheck // forward the real store
}

func (s archiveBoundaryPublic) Executions(ctx context.Context, f port.ExecutionFilter, p kernel.Page) ([]model.ArchiveExecution, string, error) {
	if s.fault == "list" {
		return nil, "", kernel.ErrStore
	}
	if s.fault == "one_at_a_time" {
		p.Limit = 1
	}
	return s.ArchiveStore.Executions(ctx, f, p) //nolint:wrapcheck // forward the real store
}

func (s archiveBoundaryPublic) CreateExecution(ctx context.Context, e model.ArchiveExecution) (model.ArchiveExecution, error) {
	if s.fault == "create" {
		return model.ArchiveExecution{}, kernel.ErrStore
	}
	return s.ArchiveStore.CreateExecution(ctx, e) //nolint:wrapcheck // forward the real store
}

func (s archiveBoundaryPublic) Execution(ctx context.Context, id int64) (model.ArchiveExecution, error) {
	if s.fault == "execution" {
		return model.ArchiveExecution{}, kernel.ErrStore
	}
	return s.ArchiveStore.Execution(ctx, id) //nolint:wrapcheck // forward the real store
}

func (s archiveBoundaryPublic) UpdateExecution(ctx context.Context, e model.ArchiveExecution) error {
	if s.fault == "progress" {
		return kernel.ErrStore
	}
	return s.ArchiveStore.UpdateExecution(ctx, e) //nolint:wrapcheck // forward the real store
}

type archiveBoundaryState struct {
	port.ArchiveRunsStore
	fault string
}

func (s archiveBoundaryState) Run(ctx context.Context, id int64) (model.ArchiveRunState, error) {
	if s.fault == "run" {
		return model.ArchiveRunState{}, kernel.ErrStore
	}
	return s.ArchiveRunsStore.Run(ctx, id) //nolint:wrapcheck // forward the real store
}

func (s archiveBoundaryState) Unit(ctx context.Context, id, ordinal int64) (model.ArchiveRunUnit, error) {
	if s.fault == "unit" {
		return model.ArchiveRunUnit{}, kernel.ErrStore
	}
	unit, err := s.ArchiveRunsStore.Unit(ctx, id, ordinal)
	if s.fault == "settled_unit" {
		unit.State = model.ArchiveUnitMoved
	}
	return unit, err //nolint:wrapcheck // forward the real store
}

func (s archiveBoundaryState) Units(ctx context.Context, id int64, page kernel.Page) ([]model.ArchiveRunUnit, string, error) {
	if s.fault == "report_units" {
		return nil, "", kernel.ErrStore
	}
	if s.fault == "stalled_report" {
		return nil, page.After, nil
	}
	return s.ArchiveRunsStore.Units(ctx, id, page) //nolint:wrapcheck // forward the real store
}

func (s archiveBoundaryState) CountUnitOutcomes(ctx context.Context, id int64) (int64, int64, error) {
	if s.fault == "report_counts" {
		return 0, 0, kernel.ErrStore
	}
	return s.ArchiveRunsStore.CountUnitOutcomes(ctx, id) //nolint:wrapcheck // forward the real store
}

func (s archiveBoundaryState) RunForOccurrence(ctx context.Context, occurrence string) (int64, error) {
	if s.fault == "occurrence" {
		return 0, kernel.ErrStore
	}
	return s.ArchiveRunsStore.RunForOccurrence(ctx, occurrence) //nolint:wrapcheck // forward the real store
}

func (s archiveBoundaryState) ScheduleOwner(ctx context.Context, family model.ArchiveFamily, key string) (model.ArchiveScheduleOwner, error) {
	if s.fault == "owner_read" {
		return model.ArchiveScheduleOwner{}, kernel.ErrStore
	}
	return s.ArchiveRunsStore.ScheduleOwner(ctx, family, key) //nolint:wrapcheck // forward the real store
}

func (s archiveBoundaryState) PutScheduleOwner(ctx context.Context, family model.ArchiveFamily, key string, owner model.ArchiveScheduleOwner) error {
	if s.fault == "owner_write" {
		return kernel.ErrStore
	}
	return s.ArchiveRunsStore.PutScheduleOwner(ctx, family, key, owner) //nolint:wrapcheck // forward the real store
}

func (s archiveBoundaryState) DeleteScheduleOwner(ctx context.Context, family model.ArchiveFamily, key string) error {
	if s.fault == "owner_delete" {
		return kernel.ErrStore
	}
	return s.ArchiveRunsStore.DeleteScheduleOwner(ctx, family, key) //nolint:wrapcheck // forward the real store
}

type archiveBoundaryPosition struct {
	schedule.Store
	fault string
}

func (s archiveBoundaryPosition) Get(ctx context.Context, ref schedule.Reference) (schedule.State, error) {
	if s.fault == "position_read" {
		return schedule.State{}, kernel.ErrStore
	}
	return s.Store.Get(ctx, ref) //nolint:wrapcheck // forward the real store
}

func (s archiveBoundaryPosition) Delete(ctx context.Context, ref schedule.Reference) error {
	if s.fault == "position_delete" {
		return kernel.ErrStore
	}
	return s.Store.Delete(ctx, ref) //nolint:wrapcheck // forward the real store
}

type archiveProjectFault func(context.Context, string) (string, error)

type mismatchedArchiveCaller struct {
	testArchiveAuthority
	ref kernel.CredentialReference
}

func (a mismatchedArchiveCaller) Credential() kernel.CredentialReference { return a.ref }

func TestUnitArchiveAdmissionFaultDoesNotConsumeOccurrence(t *testing.T) {
	t.Parallel()
	for _, fault := range []string{"policy", "owner_read", "occurrence", "list", "create", "queue"} {
		t.Run(fault, func(t *testing.T) {
			f := newArchiveWorkerFixture(t)
			ctx := t.Context()
			_ = storekit.Get[archive.PolicyStatus](t)(f.policies().Update(ctx, f.policy.Key, f.policy))
			owner := storekit.Get[model.ArchiveScheduleOwner](t)(f.store.ArchiveRuns().ScheduleOwner(ctx, f.policy.Family, f.policy.Key))
			trigger := archiveTrigger(f, owner.Revision, "retry")
			broken := f.runs
			broken.Store = archiveBoundaryStore{f.store, fault}
			if fault == "queue" {
				broken.Queue = nil
			}
			got, err := broken.ScheduledRun(ctx, trigger)
			storekit.WantErr(t, err, kernel.ErrStore)
			if got.ID != 0 {
				t.Fatalf("failed occurrence returned an execution: %+v", got)
			}
			_, err = f.store.ArchiveRuns().RunForOccurrence(ctx, trigger.ID)
			storekit.WantErr(t, err, kernel.ErrNotFound)
			retried := storekit.Get[archive.RunDetails](t)(f.runs.ScheduledRun(ctx, trigger))
			if retried.ID == 0 || retried.State != model.ExecutionPending {
				t.Fatalf("retry did not admit the original occurrence: %+v", retried)
			}
		})
	}
}

func TestUnitArchiveAdmissionRejectsIncompleteCallerAndProjectIdentity(t *testing.T) {
	t.Parallel()
	for _, ref := range []kernel.CredentialReference{{}, {Name: "other-editor", TokenID: "token"}} {
		t.Run(fmt.Sprintf("caller_%q", ref.Name), func(t *testing.T) {
			f := newArchiveWorkerFixture(t)
			f.runs.Authorize = func(context.Context, *kernel.CredentialReference) (archive.RunAuthority, error) {
				return mismatchedArchiveCaller{testArchiveAuthority: testArchiveAuthority{policyAuthority: "platform"}, ref: ref}, nil
			}
			_, err := f.runs.ManualRun(t.Context(), f.policy.Family, f.policy.Key, false)
			storekit.WantErr(t, err, kernel.ErrBadCredentials)
		})
	}
	for _, tc := range []struct {
		name   string
		lookup archiveProjectFault
	}{
		{name: "missing_lookup"},
		{name: "empty_incarnation", lookup: func(context.Context, string) (string, error) { return "", nil }},
		{name: "unavailable", lookup: func(context.Context, string) (string, error) { return "", kernel.ErrStore }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newArchiveWorkerFixture(t)
			p := model.ArchivePolicy{Family: model.ArchiveSmartV2, Key: "project", ProjectKey: "alpha", Enabled: true, Generation: "live"}
			storekit.Must(t, f.store.Archive().CreatePolicy(t.Context(), p))
			f.runs.ProjectIncarnation = tc.lookup
			_, err := f.runs.ManualRun(t.Context(), p.Family, p.Key, false)
			storekit.WantErr(t, err, kernel.ErrStore)
		})
	}
}

func TestUnitArchiveScheduledRunRechecksProjectIncarnation(t *testing.T) {
	t.Parallel()
	f := newArchiveWorkerFixture(t)
	ctx := t.Context()
	p := model.ArchivePolicy{Family: model.ArchiveSmartV2, Key: "project", ProjectKey: "alpha", Enabled: true, Generation: "live"}
	storekit.Must(t, f.store.Archive().CreatePolicy(ctx, p))
	owner := model.ArchiveScheduleOwner{
		Revision: "rev", PolicyGeneration: p.Generation, ProjectIncarnation: "original", Caller: testArchiveAuthority{}.Credential(),
	}
	storekit.Must(t, f.store.ArchiveRuns().PutScheduleOwner(ctx, p.Family, p.Key, owner))
	trigger := archiveTrigger(f, owner.Revision, "project-occurrence")
	trigger.Reference = schedule.Reference{Kind: archive.SmartScheduleKind, Key: p.Key}
	bad := trigger
	bad.Reference.Kind = "unrecognized-job"
	_, err := f.runs.ScheduledRun(ctx, bad)
	storekit.WantErr(t, err, kernel.ErrInvalid)
	f.runs.ProjectIncarnation = func(context.Context, string) (string, error) { return "", kernel.ErrStore }
	_, err = f.runs.ScheduledRun(ctx, trigger)
	storekit.WantErr(t, err, kernel.ErrStore)
	f.runs.ProjectIncarnation = func(context.Context, string) (string, error) { return "recreated", nil }
	if got := storekit.Get[archive.RunDetails](t)(f.runs.ScheduledRun(ctx, trigger)); got.ID != 0 {
		t.Fatalf("recreated project inherited occurrence: %+v", got)
	}
	f.runs.ProjectIncarnation = func(context.Context, string) (string, error) { return "original", nil }
	accepted := storekit.Get[archive.RunDetails](t)(f.runs.ScheduledRun(ctx, trigger))
	if accepted.ID == 0 || accepted.ProjectKey != p.ProjectKey {
		t.Fatalf("original project did not admit occurrence: %+v", accepted)
	}
}

type stopWakeFault struct{ archiveFaultQueue }

func (q stopWakeFault) Enqueue(ctx context.Context, kind, key string, payload []byte, now time.Time) error {
	return q.WorkQueue.Enqueue(ctx, kind, key, payload, now) //nolint:wrapcheck // fault only the wakeup after enqueue
}

func (stopWakeFault) Expedite(context.Context, string, string, time.Time) error {
	return kernel.ErrStore
}

func TestUnitArchiveStopRollbackAndRetryAcrossPages(t *testing.T) {
	t.Parallel()
	f := newArchiveWorkerFixture(t)
	ctx := t.Context()
	var runs []archive.RunDetails
	for _, key := range []string{"global-old", "global-new"} {
		p := model.ArchivePolicy{Family: model.ArchiveSmartV2, Key: key, Enabled: true, Generation: key}
		storekit.Must(t, f.store.Archive().CreatePolicy(ctx, p))
		runs = append(runs, storekit.Get[archive.RunDetails](t)(f.runs.ManualRun(ctx, p.Family, p.Key, false)))
	}
	for _, fault := range []string{"list", "run", "cursor", "queue", "wakeup"} {
		t.Run(fault, func(t *testing.T) {
			broken := f.runs
			broken.Store = archiveBoundaryStore{f.store, fault}
			switch fault {
			case "cursor":
				broken.Store = stopWriteFailure{archiveBoundaryStore{f.store, fault}}
			case "queue":
				broken.Queue = nil
			case "wakeup":
				broken.Queue = stopWakeFault{archiveFaultQueue{f.runs.Queue}}
			}
			storekit.WantErr(t, broken.StopGlobal(ctx), kernel.ErrStore)
			for _, run := range runs {
				if got := storekit.Get[archive.RunDetails](t)(f.runs.Get(ctx, run.PolicyFamily, run.ID)); got.StopRequested {
					t.Fatalf("failed bulk stop left a committed intent: %+v", got)
				}
			}
		})
	}
	broken := f.runs
	broken.Store = archiveBoundaryStore{f.store, "list"}
	storekit.WantErr(t, broken.StopPolicy(ctx, runs[0].PolicyFamily, runs[0].PolicyKey), kernel.ErrStore)
	broken.Store = archiveBoundaryStore{f.store, "one_at_a_time"}
	storekit.Must(t, broken.StopGlobal(ctx))
	for _, run := range runs {
		if got := storekit.Get[archive.RunDetails](t)(f.runs.Get(ctx, run.PolicyFamily, run.ID)); !got.StopRequested {
			t.Fatalf("bulk stop skipped a paged run: %+v", got)
		}
	}
}

type (
	stopWriteFailure  struct{ archiveBoundaryStore }
	stopCursorFailure struct{ port.ArchiveRunsStore }
)

func (s stopWriteFailure) ArchiveRuns() port.ArchiveRunsStore {
	return stopCursorFailure{s.archiveBoundaryStore.ArchiveRuns()}
}

func (stopCursorFailure) UpdateRun(context.Context, model.ArchiveRunState) error {
	return kernel.ErrStore
}

func TestUnitArchiveStopsRejectUnauthorizedOrStaleProjectRuns(t *testing.T) {
	t.Parallel()
	f := newArchiveWorkerFixture(t)
	ctx := t.Context()
	p := model.ArchivePolicy{Family: model.ArchiveSmartV2, Key: "project", ProjectKey: "alpha", Enabled: true, Generation: "live"}
	storekit.Must(t, f.store.Archive().CreatePolicy(ctx, p))
	f.runs.ProjectIncarnation = func(context.Context, string) (string, error) { return "original", nil }
	run := storekit.Get[archive.RunDetails](t)(f.runs.ManualRun(ctx, p.Family, p.Key, false))
	f.runs.Authorize = func(context.Context, *kernel.CredentialReference) (archive.RunAuthority, error) {
		return nil, kernel.ErrBadCredentials
	}
	storekit.WantErr(t, f.runs.Stop(ctx, p.Family, run.ID), kernel.ErrBadCredentials)
	storekit.WantErr(t, f.runs.StopPolicy(ctx, p.Family, p.Key), kernel.ErrBadCredentials)
	f.runs.Authorize = func(context.Context, *kernel.CredentialReference) (archive.RunAuthority, error) {
		return testArchiveAuthority{policyAuthority: "alpha"}, nil
	}
	f.runs.ProjectIncarnation = func(context.Context, string) (string, error) { return "recreated", nil }
	storekit.WantErr(t, f.runs.Stop(ctx, p.Family, run.ID), kernel.ErrForbidden)
	storekit.WantErr(t, f.runs.StopPolicy(ctx, p.Family, p.Key), kernel.ErrForbidden)
	f.runs.ProjectIncarnation = func(context.Context, string) (string, error) { return "", kernel.ErrStore }
	_, err := f.runs.Get(ctx, p.Family, run.ID)
	storekit.WantErr(t, err, kernel.ErrStore)
	state := storekit.Get[model.ArchiveRunState](t)(f.store.ArchiveRuns().Run(ctx, run.ID))
	if state.Stop {
		t.Fatal("refused stop changed the original project's run")
	}
}

func TestUnitArchiveScheduleRecoveryAndRollbackAcrossPolicyAndPosition(t *testing.T) {
	t.Parallel()
	f := newArchiveWorkerFixture(t)
	ctx := t.Context()
	p := model.ArchivePolicy{Family: model.ArchiveSmartV2, Key: "renew", Enabled: true, CronExp: f.policy.CronExp, Generation: "live"}
	storekit.Must(t, f.store.Archive().CreatePolicy(ctx, p))
	policies := f.policies()
	storekit.Must(t, policies.Enable(ctx, p.Key, true))
	readOwner := func() model.ArchiveScheduleOwner {
		return storekit.Get[model.ArchiveScheduleOwner](t)(f.store.ArchiveRuns().ScheduleOwner(ctx, p.Family, p.Key))
	}
	original := readOwner()
	for _, fault := range []string{"owner_read", "owner_write", "owner_delete", "position_read", "position_delete"} {
		t.Run(fault, func(t *testing.T) {
			broken := policies
			broken.Store = archiveBoundaryStore{f.store, fault}
			broken.Schedules = archiveBoundaryPosition{policies.Schedules, fault}
			switch fault {
			case "owner_read", "position_read":
				storekit.WantErr(t, broken.Enable(ctx, p.Key, true), kernel.ErrStore)
			case "owner_write":
				_, err := broken.Update(ctx, p.Key, p)
				storekit.WantErr(t, err, kernel.ErrStore)
			default:
				storekit.WantErr(t, broken.Enable(ctx, p.Key, false), kernel.ErrStore)
			}
			storekit.Same(t, "schedule owner", original, readOwner())
			got := storekit.Get[model.ArchivePolicy](t)(f.store.Archive().Policy(ctx, p.Family, p.Key))
			if !got.Enabled {
				t.Fatal("schedule fault committed disablement")
			}
		})
	}
	ref := schedule.Reference{Kind: archive.SmartScheduleKind, Key: p.Key}
	storekit.Must(t, policies.Schedules.Delete(ctx, ref))
	storekit.Must(t, policies.Enable(ctx, p.Key, true))
	rebuilt := readOwner()
	if rebuilt.Revision == original.Revision {
		t.Fatal("missing position was not rebuilt")
	}
	policies.Authorize = func(context.Context) (archive.Authority, error) {
		return mismatchedArchiveCaller{
			testArchiveAuthority: testArchiveAuthority{policyAuthority: "platform"},
			ref:                  kernel.CredentialReference{Name: "second-editor", TokenID: "new-token"},
		}, nil
	}
	storekit.Must(t, policies.Enable(ctx, p.Key, true))
	if got := readOwner(); got.Revision == rebuilt.Revision || got.Caller.Name != "second-editor" {
		t.Fatalf("new editor did not advance the owned schedule revision: %+v", got)
	}
	legacyFault := f.policies()
	legacyFault.Schedules = archiveBoundaryPosition{policies.Schedules, "position_read"}
	_, err := legacyFault.Get(ctx, f.policy.Family, f.policy.Key)
	storekit.WantErr(t, err, kernel.ErrStore)
}

type archivePolicyOnly struct{ port.Store }

func TestUnitArchivePolicyChangesRequireScheduleStoreAndVerifiedOwner(t *testing.T) {
	t.Parallel()
	for _, fault := range []string{"store", "no_credential", "invalid_credential", "project", "legacy_cron"} {
		t.Run(fault, func(t *testing.T) {
			f := newArchiveWorkerFixture(t)
			ctx := t.Context()
			policies := f.policies()
			p := model.ArchivePolicy{Family: model.ArchiveSmartV2, Key: "smart-policy", CronExp: f.policy.CronExp}
			want := kernel.ErrStore
			switch fault {
			case "store":
				policies.Store = archivePolicyOnly{f.store}
				_, err := policies.Create(ctx, f.policy.Key+"-new", model.ArchivePolicy{
					Family: f.policy.Family, Key: f.policy.Key + "-new", Enabled: true, CronExp: f.policy.CronExp,
				})
				storekit.WantErr(t, err, kernel.ErrStore)
				storekit.WantErr(t, policies.Delete(ctx, f.policy.Family, f.policy.Key), kernel.ErrStore)
			case "no_credential":
				policies.Authorize = platformPolicyAuthority
				want = kernel.ErrBadCredentials
			case "invalid_credential":
				policies.Authorize = func(context.Context) (archive.Authority, error) {
					return mismatchedArchiveCaller{testArchiveAuthority: testArchiveAuthority{policyAuthority: "platform"}}, nil
				}
				want = kernel.ErrBadCredentials
			case "project":
				p.ProjectKey = "alpha"
			case "legacy_cron":
				p.CronExp = "invalid"
				want = kernel.ErrInvalid
			}

			storekit.Must(t, f.store.Archive().CreatePolicy(ctx, p))
			storekit.WantErr(t, policies.Enable(ctx, p.Key, true), want)
			stored := storekit.Get[model.ArchivePolicy](t)(f.store.Archive().Policy(ctx, p.Family, p.Key))
			if stored.Enabled {
				t.Fatalf("failed schedule change enabled %s", p.Key)
			}
			_, err := f.store.ArchiveRuns().ScheduleOwner(ctx, p.Family, p.Key)
			storekit.WantErr(t, err, kernel.ErrNotFound)
		})
	}
}

type archivePurgeExpiry func(context.Context, artifactsapi.ArchivePurgeChecks) error

func (f archivePurgeExpiry) Sweep(ctx context.Context, _ time.Time, _ int, checks artifactsapi.ArchivePurgeChecks) (artifactsapi.ArchivePurgeFailures, error) {
	return artifactsapi.ArchivePurgeFailures{}, f(ctx, checks) //nolint:wrapcheck // simulate a cooperative collector
}

type archivePurgeStore struct {
	archiveBoundaryStore
	leases work.LeaseStore
}

func (s archivePurgeStore) Leases() work.LeaseStore { return s.leases }

type archivePurgeLeaseFault struct {
	work.LeaseStore
	reject func(work.Lease) (bool, error)
}

func (s archivePurgeLeaseFault) Acquire(ctx context.Context, lease work.Lease, now time.Time) (bool, error) {
	if reject, err := s.reject(lease); reject || err != nil {
		return false, err
	}
	return s.LeaseStore.Acquire(ctx, lease, now) //nolint:wrapcheck // the real lease remains transactional
}

func TestUnitArchivePurgeStopsBeforeMutationWhenLeaseIsUnavailable(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		failAfter      int
		leaseErr, want error
		sweepCalled    bool
	}{
		{name: "no_cold_tier", want: artifactsapi.ErrColdTierUnavailable},
		{name: "busy", failAfter: 1},
		{name: "initial_read_failure", failAfter: 1, leaseErr: kernel.ErrStore, want: kernel.ErrStore},
		{name: "renewal_lost", failAfter: 2, want: kernel.ErrConflict, sweepCalled: true},
		{name: "renewal_read_failure", failAfter: 2, leaseErr: kernel.ErrStore, want: kernel.ErrStore, sweepCalled: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newArchiveWorkerFixture(t)
			ctx := t.Context()
			leases := platformmem.New(f.db).Leases()
			calls := 0
			p := archive.Purger{Store: archivePurgeStore{
				archiveBoundaryStore: archiveBoundaryStore{ArchiveRunPersistence: f.store},
				leases: archivePurgeLeaseFault{leases, func(work.Lease) (bool, error) {
					calls++
					if calls >= tc.failAfter {
						return true, tc.leaseErr
					}
					return false, nil
				}},
			}}
			sweepCalled := false
			if tc.failAfter != 0 {
				p.Expiry = archivePurgeExpiry(func(ctx context.Context, checks artifactsapi.ArchivePurgeChecks) error {
					sweepCalled = true
					return f.db.Tx(ctx, func(ctx context.Context) error {
						if err := checks.Fence(ctx); err != nil {
							return fmt.Errorf("refused cold mutation: %w", err)
						}
						return checks.Record(ctx, artifactsapi.ArchivePurgeProgress{Added: 1, AddedBytes: 12})
					})
				})
			}
			err := p.Run(ctx)
			if tc.want != nil {
				storekit.WantErr(t, err, tc.want)
			} else {
				storekit.Must(t, err)
			}
			if sweepCalled != tc.sweepCalled {
				t.Fatalf("collector invoked = %t, want %t", sweepCalled, tc.sweepCalled)
			}
			runs, _, err := f.store.Archive().Executions(ctx, port.ExecutionFilter{Kind: model.ExecutionPurge}, kernel.Page{})
			storekit.Must(t, err)
			if len(runs) != 0 || len(storekit.Get[[]work.Lease](t)(leases.List(ctx))) != 0 {
				t.Fatalf("refused purge left a run or lease behind: %+v", runs)
			}
		})
	}
}

func TestUnitArchivePurgeFailedAccountingPreservesCheckpointForRetry(t *testing.T) {
	t.Parallel()
	for _, fault := range []string{"list", "create", "progress", "missing_run", "inconsistent_delta", "pending_transfer"} {
		t.Run(fault, func(t *testing.T) {
			f := newArchiveWorkerFixture(t)
			ctx := t.Context()
			first := artifactsapi.ArchivePurgeProgress{Added: 1, AddedBytes: 12}
			pending := first
			var prior model.ArchiveExecution
			if fault == "progress" || fault == "inconsistent_delta" {
				prior = storekit.Get[model.ArchiveExecution](t)(f.store.Archive().CreateExecution(ctx, model.ArchiveExecution{
					Kind: model.ExecutionPurge, State: model.ExecutionInProgress, Total: 1, TotalBytes: 12,
				}))
				pending = artifactsapi.ArchivePurgeProgress{Completed: 1, FreedBytes: 12}
				if fault == "inconsistent_delta" {
					pending.FreedBytes++
				}
			} else if fault == "missing_run" {
				pending = artifactsapi.ArchivePurgeProgress{Completed: 1, FreedBytes: 12}
			}

			p := archive.Purger{Store: archivePurgeStore{archiveBoundaryStore{f.store, fault}, platformmem.New(f.db).Leases()}}
			delta := pending
			p.Expiry = archivePurgeExpiry(func(ctx context.Context, checks artifactsapi.ArchivePurgeChecks) error {
				return f.db.Tx(ctx, func(ctx context.Context) error {
					if err := checks.Fence(ctx); err != nil {
						return fmt.Errorf("fence accounting fixture: %w", err)
					}
					if err := checks.Record(ctx, delta); err != nil {
						return fmt.Errorf("record accounting fixture: %w", err)
					}
					return nil
				})
			})
			if fault == "pending_transfer" {
				storekit.Must(t, p.Run(ctx))
			} else {
				storekit.WantErr(t, p.Run(ctx), kernel.ErrStore)
			}

			runs, _, err := f.store.Archive().Executions(ctx, port.ExecutionFilter{Kind: model.ExecutionPurge}, kernel.Page{})
			storekit.Must(t, err)
			wantRecords := 0
			if prior.ID != 0 || fault == "pending_transfer" {
				wantRecords = 1
			}
			if len(runs) != wantRecords || len(runs) == 1 && (runs[0].Completed != 0 || runs[0].SuccessBytes != 0 || !runs[0].State.Active()) {
				t.Fatalf("failed or deferred sweep advanced purge checkpoint: %+v", runs)
			}

			var checkpointID int64
			if len(runs) == 1 {
				checkpointID = runs[0].ID
			}
			delta = artifactsapi.ArchivePurgeProgress{Completed: 1, FreedBytes: 12}
			if wantRecords == 0 {
				delta.Added = first.Added
				delta.AddedBytes = first.AddedBytes
			}
			p.Store = archivePurgeStore{archiveBoundaryStore{ArchiveRunPersistence: f.store}, platformmem.New(f.db).Leases()}
			storekit.Must(t, p.Run(ctx))
			runs, _, err = f.store.Archive().Executions(ctx, port.ExecutionFilter{Kind: model.ExecutionPurge}, kernel.Page{})
			storekit.Must(t, err)
			if len(runs) != 1 || runs[0].State != model.ExecutionComplete || runs[0].Completed != 1 || runs[0].SuccessBytes != 12 ||
				(checkpointID != 0 && runs[0].ID != checkpointID) {
				t.Fatalf("retry did not settle the original checkpoint exactly once: %+v", runs)
			}
		})
	}
}
