package archive_test

import (
	"context"
	"errors"
	"fmt"
	"math"
	"testing"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
	"github.com/weaveplatform/artifactweave/internal/platform/tx"
	"github.com/weaveplatform/artifactweave/internal/retention/core/archive"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
	"github.com/weaveplatform/artifactweave/internal/retention/core/port"
)

func archiveTestFence(context.Context) error { return nil }

func TestUnitArchiveWorkerFailsClosedOnUnavailableOrInconsistentState(t *testing.T) {
	t.Parallel()
	for _, fault := range []string{"run", "execution", "identity", "unit", "settled_unit", "policy", "progress", "mover", "queue"} {
		t.Run(fault, func(t *testing.T) {
			f := newArchiveWorkerFixture(t)
			ctx := t.Context()
			run := f.admitFixture(t)
			worker := f.lease(t, run.ID, "worker")
			original := f.runs
			f.runs.Store = archiveBoundaryStore{f.store, fault}
			switch fault {
			case "identity":
				other := run
				other.PolicyGeneration = "a different admission"
				storekit.Must(t, f.store.Archive().UpdateExecution(ctx, other))
			case "unit", "settled_unit", "mover":
				_, err := f.runs.Step(ctx, run.ID, archiveTestFence)
				storekit.Must(t, err)
			case "queue":
				f.runs.Queue = nil
			}
			if fault == "settled_unit" {
				storekit.Must(t, f.runs.Execute(ctx, worker))
				got := storekit.Get[archive.RunDetails](t)(original.Get(ctx, run.PolicyFamily, run.ID))
				if got.State != model.ExecutionFailed || got.Reason != model.ArchiveExecutionError || got.Completed != 0 || f.countMoves(t, 1) != 0 {
					t.Fatalf("inconsistent unit was not contained: %+v", got)
				}
				return
			}
			storekit.WantErr(t, f.runs.Execute(ctx, worker), kernel.ErrStore)
			current := storekit.Get[model.ArchiveExecution](t)(f.store.Archive().Execution(ctx, run.ID))
			if !current.State.Active() || current.Completed != 0 || f.countMoves(t, 1) != 0 {
				t.Fatalf("unavailable work unexpectedly advanced: %+v", current)
			}
			if fault == "identity" {
				storekit.Must(t, f.store.Archive().UpdateExecution(ctx, run))
			}
			f.runs = original
			f.runs.Move = func(ctx context.Context, req artifactsapi.ArchiveRequest, _ bool, checks artifactsapi.ArchiveChecks) (artifactsapi.ArchiveResult, error) {
				if req.Item.ID == 1 {
					return f.commitMove(ctx, req, checks, 7)
				}
				return f.commitMove(ctx, req, checks, 11)
			}
			storekit.Must(t, f.runs.Execute(ctx, worker))
			got := storekit.Get[archive.RunDetails](t)(f.runs.Get(ctx, run.PolicyFamily, run.ID))
			if got.State != model.ExecutionComplete || got.Completed != 2 || got.SuccessBytes != 18 {
				t.Fatalf("worker did not resume the original state: %+v", got)
			}
		})
	}
}

func TestUnitArchiveWorkerCancellationAndPolicyRevocation(t *testing.T) {
	t.Parallel()
	for _, fault := range []string{"cancel", "authority_store", "scope_revoked", "project_store", "deleted"} {
		t.Run(fault, func(t *testing.T) {
			f := newArchiveWorkerFixture(t)
			ctx := t.Context()
			f.policy.Family, f.policy.ProjectKey = model.ArchiveSmartV2, "alpha"
			storekit.Must(t, f.store.Archive().CreatePolicy(ctx, f.policy))
			f.runs.ProjectIncarnation = func(context.Context, string) (string, error) { return "incarnation", nil }
			run := f.admitFixture(t)
			worker := f.lease(t, run.ID, "worker")
			original := f.runs
			var expected error
			var reason model.ArchiveRunReason
			switch fault {
			case "cancel":
				cancelled, cancel := context.WithCancel(ctx)
				cancel()
				storekit.WantErr(t, f.runs.Execute(cancelled, worker), context.Canceled)
				expected = context.Canceled
			case "authority_store":
				f.runs.Authorize = func(context.Context, *kernel.CredentialReference) (archive.RunAuthority, error) {
					return nil, kernel.ErrStore
				}
				expected = kernel.ErrStore
			case "scope_revoked":
				f.runs.Authorize = func(context.Context, *kernel.CredentialReference) (archive.RunAuthority, error) {
					return testArchiveAuthority{policyAuthority: "beta"}, nil
				}
				reason = model.ArchiveAuthorityEnded
			case "project_store":
				f.runs.ProjectIncarnation = func(context.Context, string) (string, error) { return "", kernel.ErrStore }
				expected = kernel.ErrStore
			case "deleted":
				storekit.Must(t, f.store.Archive().DeletePolicy(ctx, f.policy.Family, f.policy.Key))
				reason = model.ArchivePolicyChanged
			}
			if fault != "cancel" {
				err := f.runs.Execute(ctx, worker)
				if expected != nil {
					storekit.WantErr(t, err, expected)
				} else {
					storekit.Must(t, err)
				}
			}
			status := storekit.Get[archive.RunDetails](t)(original.Get(ctx, run.PolicyFamily, run.ID))
			if status.Reason != reason || status.State.Active() != (expected != nil) || status.Total != 0 {
				t.Fatalf("incorrect lifecycle after %s: %+v", fault, status)
			}
		})
	}
}

type archiveRepositoryLookup func(context.Context, string) (artifactsapi.ProjectRepository, error)

func (f archiveRepositoryLookup) ProjectRepository(ctx context.Context, key string) (artifactsapi.ProjectRepository, error) {
	return f(ctx, key) //nolint:wrapcheck // inject repository state
}

func TestUnitArchiveDiscoveryRejectsUnsafeSizesAndRepositoryState(t *testing.T) {
	t.Parallel()
	for _, fault := range []string{"negative", "overflow", "lookup_missing", "lookup_failure", "repository_gone"} {
		t.Run(fault, func(t *testing.T) {
			f := newArchiveWorkerFixture(t)
			ctx := t.Context()
			run := f.admitFixture(t)
			var status model.ExecutionState
			if fault == "negative" || fault == "overflow" {
				f.runs.Selection.Items = func(context.Context, artifactsapi.ArchiveItemQuery) ([]artifactsapi.ArchiveItem, error) {
					size := int64(math.MaxInt64)
					if fault == "negative" {
						size = -1
					}
					return []artifactsapi.ArchiveItem{
						{ID: 1, Repository: "test", Path: "one", Size: size},
						{ID: 2, Repository: "test", Path: "two", Size: 1},
					}, nil
				}
			} else {
				switch fault {
				case "lookup_missing":
					f.runs.Repositories = nil
				case "lookup_failure":
					f.runs.Repositories = archiveRepositoryLookup(func(context.Context, string) (artifactsapi.ProjectRepository, error) {
						return artifactsapi.ProjectRepository{}, kernel.ErrStore
					})
				case "repository_gone":
					f.runs.Repositories = archiveRepositoryLookup(func(context.Context, string) (artifactsapi.ProjectRepository, error) {
						return artifactsapi.ProjectRepository{}, kernel.ErrNotFound
					})
					status = model.ExecutionComplete
				}
			}
			worker := f.lease(t, run.ID, "worker")
			err := f.runs.Execute(ctx, worker)
			if status == model.ExecutionComplete {
				storekit.Must(t, err)
			} else {
				storekit.WantErr(t, err, kernel.ErrStore)
				status = model.ExecutionPending
			}
			got := storekit.Get[archive.RunDetails](t)(f.runs.Get(ctx, run.PolicyFamily, run.ID))
			if got.State != status || got.Total != 0 || got.TotalBytes != 0 {
				t.Fatalf("discovery committed an unsafe candidate plan: %+v", got)
			}
			_, err = f.store.ArchiveRuns().Unit(ctx, run.ID, 1)
			storekit.WantErr(t, err, kernel.ErrNotFound)
		})
	}
}

type archiveWithoutFinalizers struct{ port.ArchiveRunPersistence }

func (s archiveWithoutFinalizers) Tx(ctx context.Context, fn func(context.Context) error) error {
	return s.ArchiveRunPersistence.Tx(ctx, func(ctx context.Context) error {
		var closed tx.Finalizers
		closed.Close()
		return fn(closed.Bind(ctx))
	}) //nolint:wrapcheck // forward the actual transaction outcome
}

func TestUnitArchiveMissingPublicationProtectionRollsBackWrites(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"publication_check", "lease_registration"} {
		t.Run(mode, func(t *testing.T) {
			f := newArchiveWorkerFixture(t)
			ctx := t.Context()
			_ = storekit.Get[archive.PolicyStatus](t)(f.policies().Update(ctx, f.policy.Key, f.policy))
			owner := storekit.Get[model.ArchiveScheduleOwner](t)(f.store.ArchiveRuns().ScheduleOwner(ctx, f.policy.Family, f.policy.Key))
			trigger := archiveTrigger(f, owner.Revision, "guarded")
			broken := f.runs
			want := kernel.ErrStore
			if mode == "publication_check" {
				broken.Guard = func(ctx context.Context) error {
					if err := tx.SetPublicationCheck(ctx, func(context.Context) error { return kernel.ErrStore }); err != nil {
						return fmt.Errorf("bind fixture publication check: %w", err)
					}
					return nil
				}
			} else {
				broken.Store = archiveWithoutFinalizers{f.store}
				want = tx.ErrBeforeCommit
			}
			_, err := broken.ScheduledRun(ctx, trigger)
			storekit.WantErr(t, err, want)
			_, err = f.store.ArchiveRuns().RunForOccurrence(ctx, trigger.ID)
			storekit.WantErr(t, err, kernel.ErrNotFound)

			run := f.admitFixture(t)
			_, err = broken.Step(ctx, run.ID, archiveTestFence)
			storekit.WantErr(t, err, want)
			state := storekit.Get[model.ArchiveRunState](t)(f.store.ArchiveRuns().Run(ctx, run.ID))
			if state.Selected || state.UnitCount != 0 {
				t.Fatalf("publication fault committed discovery state: %+v", state)
			}
			_, err = f.store.ArchiveRuns().Unit(ctx, run.ID, 1)
			storekit.WantErr(t, err, kernel.ErrNotFound)
		})
	}
}

func TestUnitArchiveReadErrorsDoNotExposePartialOutcomes(t *testing.T) {
	t.Parallel()
	f := newArchiveWorkerFixture(t)
	ctx := t.Context()
	run := f.admitFixture(t)
	faulted := f.runs
	faulted.Store = archiveBoundaryStore{f.store, "run"}
	_, err := faulted.Get(ctx, run.PolicyFamily, run.ID)
	storekit.WantErr(t, err, kernel.ErrStore)
	_, err = f.runs.Step(ctx, run.ID, archiveTestFence)
	storekit.Must(t, err)
	rows, next, err := f.runs.Units(ctx, run.PolicyFamily, run.PolicyKey, run.ID, kernel.Page{After: "not-a-cursor"})
	if err == nil || len(rows) != 0 || next != "" {
		t.Fatalf("outcomes accepted an invalid cursor: rows=%v next=%q err=%v", rows, next, err)
	}
	if !errors.Is(err, kernel.ErrInvalidCursor) {
		t.Fatalf("invalid cursor returned the wrong error: %v", err)
	}
}

type archivePublicationFault struct {
	port.ArchiveRunPersistence
	blocked *bool
}

func (s archivePublicationFault) ArchiveRuns() port.ArchiveRunsStore {
	fault := ""
	if *s.blocked {
		fault = "run"
	}
	return archiveBoundaryState{s.ArchiveRunPersistence.ArchiveRuns(), fault}
}

func TestUnitArchivePublicationCallbacksFailClosed(t *testing.T) {
	t.Parallel()
	for _, fault := range []string{"guard", "authorize_read", "record_read", "stale_replay"} {
		t.Run(fault, func(t *testing.T) {
			f := newArchiveWorkerFixture(t)
			ctx := t.Context()
			run := f.admitFixture(t)
			var blocked, inMover bool
			f.runs.Store = archivePublicationFault{f.store, &blocked}
			f.runs.Guard = func(context.Context) error {
				if fault == "guard" && inMover {
					return kernel.ErrStore
				}
				return nil
			}
			f.runs.Move = func(ctx context.Context, req artifactsapi.ArchiveRequest, _ bool, checks artifactsapi.ArchiveChecks) (artifactsapi.ArchiveResult, error) {
				inMover = true
				defer func() { inMover, blocked = false, false }()
				result := artifactsapi.ArchiveResult{Files: 1, Bytes: 7}
				err := f.db.Tx(ctx, func(ctx context.Context) error {
					blocked = fault == "authorize_read"
					if err := checks.Authorize(ctx); err != nil {
						return fmt.Errorf("archive authorization callback: %w", err)
					}
					blocked = fault == "record_read"
					if err := checks.Record(ctx, result); err != nil {
						return fmt.Errorf("archive record callback: %w", err)
					}
					// Simulate a callback replay against an already advanced cursor
					// within the same transaction. The attempt must roll back.
					if fault == "stale_replay" {
						if err := checks.Authorize(ctx); err != nil {
							return fmt.Errorf("replayed archive callback: %w", err)
						}
					}
					return nil
				})
				return result, err
			}
			worker := f.lease(t, run.ID, "worker")
			err := f.runs.Execute(ctx, worker)
			if fault == "stale_replay" {
				storekit.WantErr(t, err, kernel.ErrConflict)
			} else {
				storekit.WantErr(t, err, kernel.ErrStore)
			}
			got := storekit.Get[archive.RunDetails](t)(f.runs.Get(ctx, run.PolicyFamily, run.ID))
			unit := storekit.Get[model.ArchiveRunUnit](t)(f.store.ArchiveRuns().Unit(ctx, run.ID, 1))
			if got.Completed != 0 || !got.State.Active() || unit.State != model.ArchiveUnitPending {
				t.Fatalf("refused publication callback advanced a checkpoint: %+v / %+v", got, unit)
			}
		})
	}
}

func TestUnitArchiveFinalErrorDoesNotOverwriteAlreadySettledRun(t *testing.T) {
	t.Parallel()
	f := newArchiveWorkerFixture(t)
	ctx := t.Context()
	run := f.admitFixture(t)
	f.runs.Move = func(ctx context.Context, _ artifactsapi.ArchiveRequest, _ bool, _ artifactsapi.ArchiveChecks) (artifactsapi.ArchiveResult, error) {
		// A worker can return an error after the execution was settled elsewhere.
		err := f.db.Tx(ctx, func(ctx context.Context) error {
			latest, err := f.store.Archive().Execution(ctx, run.ID)
			if err != nil {
				return fmt.Errorf("read execution to settle: %w", err)
			}
			latest.State = model.ExecutionComplete
			latest.Finished = f.runs.Now()
			if err := f.store.Archive().UpdateExecution(ctx, latest); err != nil {
				return fmt.Errorf("settle completed execution: %w", err)
			}
			return nil
		})
		if err != nil {
			return artifactsapi.ArchiveResult{}, err
		}
		return artifactsapi.ArchiveResult{}, kernel.ErrStore
	}
	worker := f.lease(t, run.ID, "worker")
	worker.FinalAttempt = true
	storekit.Must(t, f.runs.Execute(ctx, worker))
	got := storekit.Get[archive.RunDetails](t)(f.runs.Get(ctx, run.PolicyFamily, run.ID))
	if got.State != model.ExecutionComplete || got.Reason != "" || got.Finished.IsZero() {
		t.Fatalf("stale worker failure rewrote a terminal result: %+v", got)
	}
}

type archiveDryIndex struct {
	artifactsapi.PackageIndex
	version artifactsapi.IndexVersion
	file    artifactsapi.IndexFile
	fault   string
	reads   int
}

func (i *archiveDryIndex) Version(context.Context, artifactsapi.IndexVersion, int) (artifactsapi.IndexVersion, error) {
	i.reads++
	v := i.version
	if i.fault == "refresh_missing" {
		return v, kernel.ErrNotFound
	}
	if i.fault == "dry_revision" && i.reads == 3 {
		v.MutationRevision = "replacement"
	}
	return v, nil
}

func (i *archiveDryIndex) Files(context.Context, artifactsapi.IndexVersion, map[string][]string, kernel.Page) ([]artifactsapi.IndexFile, string, error) {
	return []artifactsapi.IndexFile{i.file}, "", nil
}

func TestUnitArchiveDryRunRechecksPackageBeforeRecordingOutcome(t *testing.T) {
	t.Parallel()
	for _, fault := range []string{"refresh_missing", "dry_revision", "repository_moved", "authority_revoked"} {
		t.Run(fault, func(t *testing.T) {
			f := newArchiveWorkerFixture(t)
			ctx := t.Context()
			p := model.ArchivePolicy{
				Family: model.ArchiveSmartV2, Key: "smart-dry", Enabled: true, Generation: "dry",
				Criteria: []byte(`{"packageTypes":["npm"],"repos":["test"],"includedPackages":["pkg"]}`),
			}
			storekit.Must(t, f.store.Archive().CreatePolicy(ctx, p))
			run := storekit.Get[archive.RunDetails](t)(f.runs.ManualRun(ctx, p.Family, p.Key, true))
			v := artifactsapi.IndexVersion{
				ID: 1, Version: "1.0", MutationRevision: "current", Created: storekit.At(1),
				Package: artifactsapi.IndexPackage{ID: 1, Name: "pkg", Repository: artifactsapi.IndexRepository{Key: "test"}},
			}
			file := artifactsapi.IndexFile{Version: v, ID: 1, Path: "first.tgz", Size: 7}
			f.runs.Selection.PackageIndex = &archiveDryIndex{version: v, file: file, fault: fault}
			unit := model.ArchiveRunUnit{
				RunID: run.ID, Ordinal: 1, State: model.ArchiveUnitPending,
				Candidate: model.ArchiveCandidate{Version: &v, Items: []model.ArchiveCandidateItem{{ID: file.ID, Repository: "test", Path: file.Path, Size: file.Size}}},
			}
			storekit.Must(t, f.store.ArchiveRuns().CreateUnit(ctx, unit))
			cursor := storekit.Get[model.ArchiveRunState](t)(f.store.ArchiveRuns().Run(ctx, run.ID))
			cursor.Selected, cursor.UnitCount = true, 1
			storekit.Must(t, f.store.ArchiveRuns().UpdateRun(ctx, cursor))
			progress := run.ArchiveExecution
			progress.State, progress.Total, progress.TotalBytes = model.ExecutionInProgress, 1, file.Size
			storekit.Must(t, f.store.Archive().UpdateExecution(ctx, progress))
			if fault == "repository_moved" {
				f.runs.Repositories = archiveRepositoryLookup(func(context.Context, string) (artifactsapi.ProjectRepository, error) {
					return artifactsapi.ProjectRepository{Key: "test", ProjectKey: "different"}, nil
				})
			}
			if fault == "authority_revoked" {
				current := f.runs.Authorize
				var reads int
				f.runs.Authorize = func(ctx context.Context, ref *kernel.CredentialReference) (archive.RunAuthority, error) {
					if ref != nil {
						reads++
						if reads > 1 {
							return nil, kernel.ErrBadCredentials
						}
					}
					return current(ctx, ref) //nolint:wrapcheck // forward current authority
				}
			}
			storekit.Must(t, f.runs.Execute(ctx, f.lease(t, run.ID, "worker")))
			got := storekit.Get[archive.RunDetails](t)(f.runs.Get(ctx, p.Family, run.ID))
			outcome := storekit.Get[model.ArchiveRunUnit](t)(f.store.ArchiveRuns().Unit(ctx, run.ID, 1))
			if fault == "authority_revoked" {
				if got.Reason != model.ArchiveAuthorityEnded || outcome.State != model.ArchiveUnitPending {
					t.Fatalf("revocation settled unauthorized work: %+v / %+v", got, outcome)
				}
				return
			}
			if got.Completed != 0 || got.Failed != 1 || outcome.State != model.ArchiveUnitFailed || outcome.Reason != "selection_changed" {
				t.Fatalf("invalid or stale package was included in dry-run totals: %+v / %+v", got, outcome)
			}
		})
	}
}
