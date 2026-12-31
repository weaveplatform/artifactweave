package cleanup

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
	"github.com/weaveplatform/artifactweave/internal/retention/api"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
)

// Reasons a removed subject's entry records [I]. A build delete can keep the
// artifacts a promotion placed; its entry names them (ruling R46).
const (
	ReasonRemoved              = "removed"
	ReasonRemovedWithKeptPaths = "removed_with_kept_paths"
)

// subjectRemovalFailure marks an error Subjects.Remove itself returned, as
// opposed to one from recording its effect: only the former is the subject's
// outcome. Either way the removal's transaction has rolled back.
type subjectRemovalFailure struct{ cause error }

func (e *subjectRemovalFailure) Error() string {
	return "cleanup subject removal failed: " + e.cause.Error()
}
func (e *subjectRemovalFailure) Unwrap() error { return e.cause }

// subjectStep runs one bounded step of a release bundle or build run. A
// subject run lists in CleanupRepositories, one page a step, then removes one
// listed subject a step in CleanupRemoving, and never walks the package index.
// Admission, the frozen execution, currentRun, publish and finish are the
// package run's own.
func (x Executor) subjectStep(ctx context.Context, e model.CleanupExecution, p model.CleanupProgress, fence func(context.Context) error) (bool, error) {
	subjects := x.Subjects[e.Policy.ItemType]
	if subjects == nil {
		return false, fmt.Errorf("cleanup has no %s subjects: %w", e.Policy.ItemType, kernel.ErrStore)
	}
	authorized := false
	err := x.withCaller(ctx, e.Credential, func(ctx context.Context, authority Policy) error {
		authorized = true
		if !authority.Allows(e.Policy.ProjectKey) {
			return &authorityRefusal{kernel.ErrForbidden}
		}
		fresh, err := x.currentRun(ctx, e)
		if err != nil {
			return err
		}
		if fresh.Status.Terminal() {
			return nil
		}
		if fresh.Started.IsZero() {
			return x.publish(ctx, e, p, fence, true, func(_ context.Context, r *model.CleanupRun, _ *model.CleanupProgress) error {
				r.Started = x.Policies.now()
				return nil
			})
		}
		switch p.Phase {
		case model.CleanupRepositories:
			return x.listSubjects(ctx, e, p, subjects, fence)
		case model.CleanupRemoving:
			return x.removeSubject(ctx, e, p, subjects, fence)
		default:
			return fmt.Errorf("unknown cleanup subject continuation %q: %w", p.Phase, kernel.ErrStore)
		}
	})
	if err != nil {
		return x.failedSubjectStep(ctx, e, p, fence, authorized, err)
	}
	fresh, err := x.Store.Cleanup().Run(ctx, e.RunID)
	if err != nil {
		return false, fmt.Errorf("read cleanup step result: %w", err)
	}
	return fresh.Status.Terminal(), nil
}

func (x Executor) failedSubjectStep(
	ctx context.Context, e model.CleanupExecution, p model.CleanupProgress, fence func(context.Context) error, authorized bool, err error,
) (bool, error) {
	if errors.Is(err, work.ErrUnsettled) {
		return false, err
	}
	var stop *stopRequired
	if errors.As(err, &stop) {
		return x.finish(ctx, e, p, fence, api.RunStopped, stop.reason)
	}
	var refusal *executionRefusal
	if errors.As(err, &refusal) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false, err
	}
	var ended *authorityRefusal
	if errors.As(err, &ended) || !authorized && errors.Is(err, kernel.ErrForbidden) || errors.Is(err, kernel.ErrBadCredentials) ||
		errors.Is(err, kernel.ErrUnauthenticated) || errors.Is(err, kernel.ErrPasswordExpired) {
		return x.finish(ctx, e, p, fence, api.RunFailed, "authority_revoked")
	}
	// A caller who may no longer read what the policy lists has lost the
	// authority the run was admitted with, as in package discovery.
	if p.Phase == model.CleanupRepositories && errors.Is(err, kernel.ErrForbidden) {
		return x.finish(ctx, e, p, fence, api.RunFailed, "authority_revoked")
	}
	var removal *subjectRemovalFailure
	if p.Phase == model.CleanupRemoving && errors.As(err, &removal) &&
		(errors.Is(err, kernel.ErrConflict) || errors.Is(err, kernel.ErrNotFound) || errors.Is(err, kernel.ErrForbidden)) {
		return false, x.refuseSubject(ctx, e, p, fence, removal.cause)
	}
	return false, err
}

// listSubjects writes one entry per subject of one page that Selects accepts.
// Positions count selected subjects only, so they are dense and stable within
// the run; a restarted step rolls back its page and lists it again.
func (x Executor) listSubjects(ctx context.Context, e model.CleanupExecution, p model.CleanupProgress, subjects Subjects, fence func(context.Context) error) error {
	page, cursor, err := subjects.Page(ctx, e.Policy, p.RepositoryAfter, executionPageSize)
	if err != nil {
		return fmt.Errorf("list cleanup subjects: %w", err)
	}
	if len(page) > executionPageSize || cursor != "" && cursor == p.RepositoryAfter {
		return fmt.Errorf("cleanup subject listing made no progress: %w", kernel.ErrStore)
	}
	return x.publish(ctx, e, p, fence, true, func(ctx context.Context, r *model.CleanupRun, next *model.CleanupProgress) error {
		for _, subject := range page {
			// The report row is built from these facts alone, so a subject
			// without them could never be reported.
			if subject.ItemType != e.Policy.ItemType || subject.Repository == "" || subject.Name == "" || subject.Version == "" {
				return fmt.Errorf("cleanup subject %q/%q is incomplete: %w", subject.Name, subject.Version, kernel.ErrStore)
			}
			if selected, _ := Selects(e.Policy, subject, e.At); !selected {
				continue
			}
			if next.Subjects == math.MaxInt64 || r.TotalItems == math.MaxInt64 {
				return fmt.Errorf("cleanup selected total overflow: %w", kernel.ErrStore)
			}
			next.Subjects++
			subject.Kept = nil
			state := model.CleanupPending
			if r.DryRun {
				state = model.CleanupSelected
			}
			entry := model.CleanupEntry{
				RunID: e.RunID, EntityID: next.Subjects, VersionID: next.Subjects, Revision: 1,
				Kind: model.CleanupSubjectEntry, State: state, Subject: &subject, Reason: string(ReasonSelected),
			}
			created, err := x.Store.Cleanup().CreateEntry(ctx, entry)
			if err != nil {
				return fmt.Errorf("record cleanup subject selection: %w", err)
			}
			if created {
				r.TotalItems++
			}
		}
		next.RepositoryAfter = cursor
		if cursor == "" {
			// A dry run, or a run that selected nothing, has nothing to remove.
			next.Phase = model.CleanupRemoving
			if r.DryRun || next.Subjects == 0 {
				next.Phase = model.CleanupFinished
			}
			x.settleTraversal(r, *next)
		}
		return nil
	})
}

// removeSubject removes the listed subject with the lowest position, or
// finishes the run when none is pending. The owner's effect and its entry
// commit in one transaction behind the work-lease fence.
func (x Executor) removeSubject(ctx context.Context, e model.CleanupExecution, p model.CleanupProgress, subjects Subjects, fence func(context.Context) error) error {
	entry, err := x.Store.Cleanup().PendingSubject(ctx, e.RunID)
	if errors.Is(err, kernel.ErrNotFound) {
		return x.publish(ctx, e, p, fence, true, func(_ context.Context, r *model.CleanupRun, next *model.CleanupProgress) error {
			next.Phase = model.CleanupFinished
			x.settleTraversal(r, *next)
			return nil
		})
	}
	if err != nil {
		return fmt.Errorf("read next cleanup subject: %w", err)
	}
	if entry.Subject == nil {
		return fmt.Errorf("pending cleanup subject has no subject: %w", kernel.ErrStore)
	}
	recorded := false
	var recordErr error
	err = subjects.Remove(ctx, e.Credential, e.Policy, *entry.Subject, func(ctx context.Context, removed model.CleanupSubject) error {
		recordErr = x.publish(ctx, e, p, fence, true, func(ctx context.Context, r *model.CleanupRun, _ *model.CleanupProgress) error {
			return x.acknowledgeSubject(ctx, r, entry, removed)
		})
		recorded = recordErr == nil
		return recordErr
	})
	if err != nil {
		if recordErr != nil {
			return err //nolint:wrapcheck // the record callback's own refusal keeps its classification
		}
		return &subjectRemovalFailure{err}
	}
	if !recorded {
		return fmt.Errorf("cleanup subject removal recorded no effect: %w", kernel.ErrStore)
	}
	return nil
}

func (x Executor) acknowledgeSubject(ctx context.Context, r *model.CleanupRun, entry model.CleanupEntry, removed model.CleanupSubject) error {
	s := *entry.Subject
	if removed.ItemType != s.ItemType || removed.Repository != s.Repository || removed.Name != s.Name || removed.Version != s.Version || removed.Revision != s.Revision {
		return fmt.Errorf("cleanup subject removal acknowledged another subject: %w", kernel.ErrStore)
	}
	s.Kept = nil
	if len(removed.Kept) != 0 {
		s.Kept = slices.Clone(removed.Kept)
	}
	old := entry.Revision
	entry.Revision++
	entry.State, entry.Subject, entry.Reason = model.CleanupDeleted, &s, ReasonRemoved
	if len(s.Kept) != 0 {
		entry.Reason = ReasonRemovedWithKeptPaths
	}
	if err := x.Store.Cleanup().AdvanceEntry(ctx, old, entry); err != nil {
		return fmt.Errorf("acknowledge cleanup subject removal: %w", err)
	}
	if r.CleanedItems == math.MaxInt64 || s.Bytes > math.MaxInt64-r.CleanedSize {
		return fmt.Errorf("cleanup acknowledged totals overflow: %w", kernel.ErrStore)
	}
	r.CleanedItems++
	r.CleanedSize += s.Bytes
	return nil
}

// refuseSubject records a removal the owner refused, after its transaction
// rolled back: a stale or missing subject and a refusal with its own reason
// are skipped, a forbidden one is failed, and the run goes on with the next.
func (x Executor) refuseSubject(ctx context.Context, e model.CleanupExecution, p model.CleanupProgress, fence func(context.Context) error, cause error) error {
	state, reason, failed := model.CleanupSkipped, string(ReasonChanged), false
	var refusal *SubjectRefusal
	switch {
	case errors.As(cause, &refusal) && refusal.Reason != "":
		reason = refusal.Reason
	case errors.Is(cause, kernel.ErrForbidden):
		state, reason, failed = model.CleanupEntryFailed, "delete_permission_denied", true
	}
	return x.withCaller(ctx, e.Credential, func(ctx context.Context, authority Policy) error {
		if !authority.Allows(e.Policy.ProjectKey) {
			return kernel.ErrForbidden
		}
		if err := x.Policies.currentProject(ctx, e.Policy); err != nil {
			return err
		}
		return x.publish(ctx, e, p, fence, true, func(ctx context.Context, _ *model.CleanupRun, current *model.CleanupProgress) error {
			entry, err := x.Store.Cleanup().PendingSubject(ctx, e.RunID)
			if err != nil {
				return fmt.Errorf("read refused cleanup subject: %w", err)
			}
			old := entry.Revision
			entry.Revision++
			entry.State, entry.Reason = state, reason
			if err := x.Store.Cleanup().AdvanceEntry(ctx, old, entry); err != nil {
				return fmt.Errorf("record refused cleanup subject: %w", err)
			}
			current.HadErrors = current.HadErrors || failed
			return nil
		})
	})
}
