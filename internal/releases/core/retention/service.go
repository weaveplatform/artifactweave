package retention

import (
	"context"
	"errors"
	"fmt"
	"time"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/schedule"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
	"github.com/weaveplatform/artifactweave/internal/releases/core/bundlev1"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/port"
)

// ScheduleKind is the schedule owner kind of the retention run; its one
// schedule's key is "default".
const ScheduleKind = "releases.bundle-retention"

// ScheduleRef names the retention run's schedule.
var ScheduleRef = schedule.Reference{Kind: ScheduleKind, Key: "default"}

// SystemUser records the scheduled run's deletions: Artifactory's system
// user, SecurityService.USER_SYSTEM, which the formats' derived writes
// also carry.
const SystemUser = "_system_"

// ErrDisabled refuses keep, report, delete and audit while retention is
// disabled; the handlers answer it with 405, as JFrog's service does.
var ErrDisabled = errors.New("release bundle retention is disabled")

// Store is the releases store with the schedule positions and the work
// queue the retention schedule writes beside it, in one unit of work.
type Store interface {
	port.Store
	Schedules() schedule.Store
	WorkQueue() work.WorkQueue
}

// Service is release bundle v1 retention (decision 0023, "Artifactory
// side"): its configuration and schedule, keep marks, the report, deletion,
// the audit and the scheduled run. Callers authorise before calling it.
type Service struct {
	Metrics bundlev1.Metrics
	Store   Store
	// Items removes a deleted signed source version's folder from its
	// storing repository through the version delete path, as every
	// version delete does (bundlev1.RemoveStored). Without it the folder
	// stays.
	Items artifactsapi.BundleItems
	// ExportDir is the export directory a deleted version's archive is
	// removed from, as every version delete removes it
	// (bundlev1.Service.ExportDir).
	ExportDir string
	// Now is the clock; time.Now when nil.
	Now func() time.Time
}

func (s Service) now() time.Time {
	if s.Now == nil {
		return time.Now().UTC()
	}
	return s.Now().UTC()
}

// Config returns the configuration.
func (s Service) Config(ctx context.Context) (model.BundleRetentionConfig, error) {
	return s.Store.Bundles().RetentionConfig(ctx) //nolint:wrapcheck // a store sentinel
}

// Update is a configuration write: only the fields it sets change, and a
// field cannot be cleared, only overwritten.
type Update struct {
	Automatic                      *bool
	VersionsToKeepPerReleaseBundle *int
	MaxDaysToKeep                  *int
	CronPattern                    *string
	MaxDeletionsPerBackgroundRun   *int
}

// apply returns c with u's fields set, or kernel.ErrInvalid for a negative
// count or day value or a cron expression schedule.Parse refuses.
func (u Update) apply(c model.BundleRetentionConfig) (model.BundleRetentionConfig, error) {
	for _, f := range []struct {
		name string
		v    *int
		to   *int
	}{
		{"num_of_versions_to_keep_per_release_bundle", u.VersionsToKeepPerReleaseBundle, &c.VersionsToKeepPerReleaseBundle},
		{"max_days_to_keep", u.MaxDaysToKeep, &c.MaxDaysToKeep},
		{"max_deletions_per_background_run", u.MaxDeletionsPerBackgroundRun, &c.MaxDeletionsPerBackgroundRun},
	} {
		if f.v == nil {
			continue
		}
		if *f.v < 0 {
			return c, invalidf("%s %d is negative", f.name, *f.v)
		}
		*f.to = *f.v
	}
	if u.CronPattern != nil {
		if _, err := schedule.Parse(*u.CronPattern, ""); err != nil {
			return c, invalidf("cron_pattern %q is not a Quartz cron expression", *u.CronPattern)
		}
		c.CronPattern = *u.CronPattern
	}
	if u.Automatic != nil {
		c.Automatic = *u.Automatic
	}
	return c, nil
}

// reschedule brings the retention schedule in line with c, in the caller's
// transaction: it fires only while retention is enabled and automatic. A
// configuration that never had a cron has no schedule, and a cron cannot be
// cleared once set.
func (s Service) reschedule(ctx context.Context, c model.BundleRetentionConfig) error {
	if c.CronPattern == "" {
		return nil
	}
	scheduler := schedule.Service{Store: s.Store, Now: s.Now}
	if _, err := scheduler.Configure(ctx, ScheduleRef, c.CronPattern, "", c.Enabled && c.Automatic); err != nil {
		return fmt.Errorf("schedule bundle retention: %w", err)
	}
	return nil
}

// UpdateConfig applies u and reschedules the run in one transaction.
func (s Service) UpdateConfig(ctx context.Context, u Update) error {
	if _, err := u.apply(model.BundleRetentionConfig{}); err != nil {
		return err
	}
	return s.write(ctx, u.apply)
}

// write replaces the configuration with change's result and reschedules
// the run, in one transaction.
func (s Service) write(
	ctx context.Context, change func(model.BundleRetentionConfig) (model.BundleRetentionConfig, error),
) error {
	return s.Store.Tx(ctx, func(ctx context.Context) error { //nolint:wrapcheck // the store sentinels pass through
		cur, err := s.Store.Bundles().RetentionConfig(ctx)
		if err != nil {
			return err //nolint:wrapcheck // a store sentinel
		}
		next, err := change(cur)
		if err != nil {
			return err
		}
		if err := s.Store.Bundles().PutRetentionConfig(ctx, next); err != nil {
			return err //nolint:wrapcheck // a store sentinel
		}
		return s.reschedule(ctx, next)
	})
}

// SetEnabled enables or disables retention and reschedules the run.
// Disabling lifts keep protection.
func (s Service) SetEnabled(ctx context.Context, on bool) error {
	return s.write(ctx, func(c model.BundleRetentionConfig) (model.BundleRetentionConfig, error) {
		c.Enabled = on
		return c, nil
	})
}

// enabled returns the configuration, or ErrDisabled while retention is
// disabled.
func (s Service) enabled(ctx context.Context) (model.BundleRetentionConfig, error) {
	c, err := s.Store.Bundles().RetentionConfig(ctx)
	if err != nil {
		return c, err //nolint:wrapcheck // a store sentinel
	}
	if !c.Enabled {
		return c, ErrDisabled
	}
	return c, nil
}

// Ref names one bundle version.
type Ref struct{ Name, Version string }

func validRefs(field string, refs []Ref) error {
	for _, r := range refs {
		if r.Name == "" || r.Version == "" {
			return invalidf("every %s entry needs a bundle_name and a bundle_version", field)
		}
	}
	return nil
}

// Keep marks keep's versions kept and unkeep's not, recording a KEEP or
// UNKEEP audit entry by the caller for each mark it changes, in one
// transaction. A version in both lists or without a name or version is
// kernel.ErrInvalid; an unknown one kernel.ErrNotFound, changing nothing;
// ErrDisabled while retention is disabled.
func (s Service) Keep(ctx context.Context, keep, unkeep []Ref) error {
	if err := validRefs("keep", keep); err != nil {
		return err
	}
	if err := validRefs("unkeep", unkeep); err != nil {
		return err
	}
	marked := map[Ref]bool{}
	for _, r := range keep {
		marked[r] = true
	}
	for _, r := range unkeep {
		if marked[r] {
			return invalidf("%s/%s is both kept and unkept", r.Name, r.Version)
		}
	}
	caller, _ := kernel.FromContext(ctx)
	now := s.now().Truncate(time.Microsecond)
	return s.Store.Tx(ctx, func(ctx context.Context) error { //nolint:wrapcheck // the store sentinels pass through
		if _, err := s.enabled(ctx); err != nil {
			return err
		}
		bs := s.Store.Bundles()
		type change struct {
			ref  Ref
			keep bool
		}
		var changes []change
		for _, l := range []struct {
			refs []Ref
			keep bool
		}{{keep, true}, {unkeep, false}} {
			for _, r := range l.refs {
				kept, err := bs.Kept(ctx, r.Name, r.Version)
				if err != nil {
					return fmt.Errorf("release bundle %s/%s: %w", r.Name, r.Version, err)
				}
				if kept != l.keep {
					changes = append(changes, change{r, l.keep})
				}
			}
		}
		for _, c := range changes {
			op := model.BundleUnkeep
			if c.keep {
				op = model.BundleKeep
			}
			if err := bs.SetKeep(ctx, c.ref.Name, c.ref.Version, c.keep); err != nil {
				return err //nolint:wrapcheck // a store sentinel
			}
			if err := bs.AddAudit(ctx, model.BundleRetentionAudit{
				BundleName: c.ref.Name, BundleVersion: c.ref.Version, Operation: op,
				Created: now, CreatedBy: caller.Name,
			}); err != nil {
				return err //nolint:wrapcheck // a store sentinel
			}
		}
		return nil
	})
}

// RuleQuery is the candidate query of one rule under c at now: the newest
// VersionsToKeepPerReleaseBundle of each bundle kept, or every version older
// than MaxDaysToKeep days. A zero limit turns its rule off.
func RuleQuery(rule model.RetentionRule, c model.BundleRetentionConfig, now time.Time) port.CandidateQuery {
	var q port.CandidateQuery
	switch rule {
	case model.RuleMaxVersions:
		q.KeepNewest = c.VersionsToKeepPerReleaseBundle
	case model.RuleMaxDays:
		if c.MaxDaysToKeep > 0 {
			q.Before = now.AddDate(0, 0, -c.MaxDaysToKeep)
		}
	}
	return q
}

// RunQuery is the scheduled run's query: the union of both rules'
// candidates, kept versions left out, oldest first.
func RunQuery(c model.BundleRetentionConfig, now time.Time) port.CandidateQuery {
	q := RuleQuery(model.RuleMaxVersions, c, now)
	q.Before = RuleQuery(model.RuleMaxDays, c, now).Before
	q.OrderBy, q.Direction = port.CandidatesByTime, port.Ascending
	return q
}

// Report asks for one window of one rule's candidates.
type Report struct {
	Rule        model.RetentionRule
	IncludeKeep bool
	Pattern     string
	OrderBy     port.CandidateOrder
	Direction   port.Direction
	Offset      int
	Limit       int
}

// Report returns one window of rule's candidates and how many there are in
// all; kernel.ErrInvalid for an unknown rule, order, direction or a negative
// offset, ErrDisabled while retention is disabled.
func (s Service) Report(ctx context.Context, r Report) ([]model.RetentionCandidate, int, error) {
	if !r.Rule.Valid() {
		return nil, 0, invalidf("type %q is not MAX_VERSIONS_PER_RELEASE_BUNDLE or MAX_DAYS_TO_KEEP", r.Rule)
	}
	c, err := s.enabled(ctx)
	if err != nil {
		return nil, 0, err
	}
	switch r.OrderBy {
	case "", port.CandidatesByBundleName, port.CandidatesByBundleVersion, port.CandidatesByTime, port.CandidatesByKeep:
	default:
		return nil, 0, invalidf("order_by %q is not bundle_name, bundle_version, distribution_time or keep", r.OrderBy)
	}
	if err := checkWindow(r.Offset, r.Direction); err != nil {
		return nil, 0, err
	}
	q := RuleQuery(r.Rule, c, s.now())
	q.IncludeKeep, q.Pattern, q.OrderBy, q.Direction = r.IncludeKeep, r.Pattern, r.OrderBy, r.Direction
	q.Offset, q.Limit = r.Offset, r.Limit
	return s.Store.Bundles().Candidates(ctx, q) //nolint:wrapcheck // a store sentinel
}

// checkWindow refuses a negative offset and an unknown direction with the
// client's message, before the store would refuse them with its own.
func checkWindow(offset int, d port.Direction) error {
	if offset < 0 {
		return invalidf("offset %d is negative", offset)
	}
	if d != "" && d != port.Ascending && d != port.Descending {
		return invalidf("direction %q is not asc or desc", d)
	}
	return nil
}

// Audit returns one window of the audit and how many entries it holds;
// kernel.ErrInvalid for an unknown order or direction or a negative offset,
// ErrDisabled while retention is disabled.
func (s Service) Audit(ctx context.Context, q port.AuditQuery) ([]model.BundleRetentionAudit, int, error) {
	if _, err := s.enabled(ctx); err != nil {
		return nil, 0, err
	}
	switch q.OrderBy {
	case "", port.AuditByBundleName, port.AuditByBundleVersion, port.AuditByOperation, port.AuditByCreated,
		port.AuditByCreatedBy:
	default:
		return nil, 0, invalidf("order_by %q is not bundle_name, bundle_version, operation, created or created_by",
			q.OrderBy)
	}
	if err := checkWindow(q.Offset, q.Direction); err != nil {
		return nil, 0, err
	}
	return s.Store.Bundles().AuditPage(ctx, q) //nolint:wrapcheck // a store sentinel
}

// deleteOne deletes one version through the version delete path with a
// DELETE audit entry by by, in a transaction of its own, after fence when
// one is given. A kept or vanished version is skipped, reported false.
func (s Service) deleteOne(ctx context.Context, r Ref, by string, fence func(context.Context) error) (bool, error) {
	deleted := false
	err := s.Store.Tx(ctx, func(ctx context.Context) error {
		if _, err := s.enabled(ctx); err != nil {
			return err
		}
		kept, err := s.Store.Bundles().Kept(ctx, r.Name, r.Version)
		if errors.Is(err, kernel.ErrNotFound) || err == nil && kept {
			return nil
		}
		if err != nil {
			return err //nolint:wrapcheck // a store sentinel
		}
		versions := bundlev1.Service{Metrics: s.Metrics, Store: s.Store, Now: s.Now, ExportDir: s.ExportDir}
		// Set only when present: a nil pointer in the interface field would
		// pass the service's nil check and fail on first use.
		if s.Items != nil {
			versions.Items = s.Items
		}
		if err := versions.Delete(ctx, r.Name, r.Version, false); err != nil {
			return err //nolint:wrapcheck // a store sentinel
		}
		if err := s.Store.Bundles().AddAudit(ctx, model.BundleRetentionAudit{
			BundleName: r.Name, BundleVersion: r.Version, Operation: model.BundleDelete,
			Created: s.now().Truncate(time.Microsecond), CreatedBy: by,
		}); err != nil {
			return err //nolint:wrapcheck // a store sentinel
		}
		if fence != nil {
			// Last in the transaction: a run whose lease expired publishes
			// nothing, and the queue's retry repeats it.
			if err := fence(ctx); err != nil {
				return err
			}
		}
		deleted = true
		return nil
	})
	return deleted, err //nolint:wrapcheck // the store sentinels pass through
}

// Delete deletes the listed versions as the caller, each in a transaction
// of its own with a DELETE audit entry, skipping kept ones, and returns how
// many it deleted. A dry run checks the request and deletes nothing. An
// entry without a name or version is kernel.ErrInvalid and an unknown
// version kernel.ErrNotFound, both before anything is deleted; ErrDisabled
// while retention is disabled.
func (s Service) Delete(ctx context.Context, refs []Ref, dryRun bool) (int, error) {
	if err := validRefs("delete", refs); err != nil {
		return 0, err
	}
	err := s.Store.ReadTx(ctx, func(ctx context.Context) error {
		if _, err := s.enabled(ctx); err != nil {
			return err
		}
		for _, r := range refs {
			if _, err := s.Store.Bundles().Get(ctx, r.Name, r.Version); err != nil {
				return fmt.Errorf("release bundle %s/%s: %w", r.Name, r.Version, err)
			}
		}
		return nil
	})
	if err != nil || dryRun {
		return 0, err //nolint:wrapcheck // the store sentinels pass through
	}
	caller, _ := kernel.FromContext(ctx)
	deleted := 0
	for _, r := range refs {
		ok, err := s.deleteOne(ctx, r, caller.Name, nil)
		if err != nil {
			return deleted, err
		}
		if ok {
			deleted++
		}
	}
	return deleted, nil
}

// ScheduledRun deletes, as SystemUser, at most MaxDeletionsPerBackgroundRun
// of the union of both rules' candidates, oldest first, kept versions left
// out, each in a transaction of its own fenced by trigger's lease, and
// returns how many it deleted. The next run continues the backlog. It does
// nothing while retention is disabled or not automatic, or with a zero cap.
func (s Service) ScheduledRun(ctx context.Context, trigger schedule.Trigger) (int, error) {
	c, err := s.Store.Bundles().RetentionConfig(ctx)
	if err != nil {
		return 0, err //nolint:wrapcheck // a store sentinel
	}
	if !c.Enabled || !c.Automatic || c.MaxDeletionsPerBackgroundRun <= 0 {
		return 0, nil
	}
	q := RunQuery(c, s.now())
	deleted := 0
	for deleted < c.MaxDeletionsPerBackgroundRun {
		// A deleted or newly kept version leaves the candidates, so every
		// pass reads the first window.
		q.Limit = min(c.MaxDeletionsPerBackgroundRun-deleted, kernel.MaxLimit)
		page, _, err := s.Store.Bundles().Candidates(ctx, q)
		if err != nil {
			return deleted, err //nolint:wrapcheck // a store sentinel
		}
		progress := false
		for _, v := range page {
			ok, err := s.deleteOne(ctx, Ref{v.BundleName, v.BundleVersion}, SystemUser, trigger.Fence)
			if errors.Is(err, ErrDisabled) {
				return deleted, nil
			}
			if err != nil {
				return deleted, err
			}
			if ok {
				deleted, progress = deleted+1, true
			}
		}
		if !progress {
			break
		}
	}
	return deleted, nil
}
