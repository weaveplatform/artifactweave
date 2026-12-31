package cleanup

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
	"github.com/weaveplatform/artifactweave/internal/retention/core/selection"
)

// Subjects lists and removes the release bundle versions or build runs of one
// item type. The owning module's binding implements it in the module root, so
// the retention core imports no other module's core (ADR 0044).
type Subjects interface {
	// Page returns the subjects the frozen policy may delete at all, after the
	// cursor, ordered by project, name and Created, oldest first. The
	// implementation applies the project scope and any rule about the
	// subject's own state (CLN-01b: source versions that are COMPLETED or FAILED).
	// Every subject names its Repository, Name and Version.
	Page(ctx context.Context, p model.CleanupPolicy, after string, limit int) ([]model.CleanupSubject, string, error)
	// Remove deletes one subject as its owner's own delete does. ctx is already
	// bound to the run's caller by the executor's withCaller; cred names that
	// caller for the record. It calls record inside that transaction with Kept set.
	// kernel.ErrConflict when Revision is stale, ErrNotFound when gone,
	// ErrForbidden when the caller lacks Delete, *SubjectRefusal for a refusal
	// with its own reason; nothing is removed on any error.
	Remove(
		ctx context.Context, cred kernel.CredentialReference, p model.CleanupPolicy, s model.CleanupSubject,
		record func(context.Context, model.CleanupSubject) error,
	) error
}

// SubjectRefusal is a refusal whose reason the report shows. It matches kernel.ErrConflict.
type SubjectRefusal struct{ Reason string }

func (r *SubjectRefusal) Error() string { return "cleanup subject refused: " + r.Reason }

// Is lets a caller that knows only the kernel's classes treat the refusal as a
// conflict, which is what it is: the subject's own state forbids its removal.
func (r *SubjectRefusal) Is(target error) bool { return target == kernel.ErrConflict }

// Reasons Selects gives for a subject it does not select. They are not stored:
// an unselected subject gets no entry, as an unselected package version gets none.
const (
	ReasonNameNotIncluded Reason = "name_not_included"
	ReasonStageExcluded   Reason = "excluded_stage"
	ReasonInBundle        Reason = "in_release_bundle"
)

// everyStage is the stage entry that excludes every promoted subject.
const everyStage = "**"

// Selects applies the frozen policy's criteria to one subject Page returned,
// at the run's selection clock. Page owns the project scope; Selects does not
// repeat it.
func Selects(p model.CleanupPolicy, s model.CleanupSubject, at time.Time) (bool, Reason) {
	c := p.Criteria
	targets := c.Bundles
	if s.ItemType == model.CleanupBuild {
		targets = c.Builds
	}
	named := slices.ContainsFunc(targets, func(t model.CleanupTarget) bool {
		return t.ProjectKey == s.ProjectKey && selection.Matches(selection.CompilePatterns([]string{t.Name}), s.Name)
	})
	if !named {
		return false, ReasonNameNotIncluded
	}
	// createdBeforeInDays wins over createdBeforeInMonths, and a month is 30
	// days, as the specification says; OldEnough already compares that way.
	if !selection.OldEnough(s.Created, at, c.CreatedBeforeInDays, c.CreatedBeforeInMonths) {
		return false, ReasonCreated
	}
	if len(s.Stages) != 0 && (c.ExcludeAllPromotedEnvironments || slices.Contains(c.ExcludePromotedEnvironments, everyStage)) {
		return false, ReasonStageExcluded
	}
	for _, stage := range s.Stages {
		if slices.ContainsFunc(c.ExcludePromotedEnvironments, func(excluded string) bool { return strings.EqualFold(excluded, stage) }) {
			return false, ReasonStageExcluded
		}
	}
	if c.ExcludeBuildsWithReleaseBundles && s.InBundle {
		return false, ReasonInBundle
	}
	return true, ReasonSelected
}

// subjectType reports whether runs of this item type list and remove subjects
// rather than walking the package index.
func subjectType(t model.CleanupItemType) bool {
	return t == model.CleanupBuild || t == model.CleanupReleaseBundle
}
