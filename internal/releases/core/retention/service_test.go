package retention_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/schedule"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
	"github.com/weaveplatform/artifactweave/internal/releases/core/bundlev1"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/port"
	"github.com/weaveplatform/artifactweave/internal/releases/core/retention"
)

// start is the injected clock's first reading.
var start = time.Date(2026, 12, 2, 10, 30, 0, 0, time.UTC)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func ptr[V any](v V) *V { return &v }

// world is a retention service over a fresh store whose clock the returned
// pointer moves, and an administrator's context.
func world(t *testing.T) (retention.Service, *inmem.Store, *time.Time, context.Context) {
	t.Helper()
	db := inmem.New()
	now := start
	svc := retention.Service{Store: db, Now: func() time.Time { return now }}
	ctx := kernel.WithPrincipal(t.Context(), kernel.Principal{Name: "admin", Admin: true})
	return svc, db, &now, ctx
}

// seed stores name/version created days before start, marked keep when
// kept.
func seed(t *testing.T, db *inmem.Store, name, version string, days int, kept bool) {
	t.Helper()
	b := model.ReleaseBundle{
		Name: name, Version: version, State: model.BundleOpen, Origin: model.BundleSource,
		Created: start.AddDate(0, 0, -days),
	}
	must(t, db.Bundles().Create(t.Context(), b, nil))
	if kept {
		must(t, db.Bundles().SetKeep(t.Context(), name, version, true))
	}
}

func exists(t *testing.T, db *inmem.Store, name, version string) bool {
	t.Helper()
	_, err := db.Bundles().Get(t.Context(), name, version)
	if err != nil && !errors.Is(err, kernel.ErrNotFound) {
		t.Fatal(err)
	}
	return err == nil
}

// audits returns the whole audit, oldest first.
func audits(t *testing.T, db *inmem.Store) []model.BundleRetentionAudit {
	t.Helper()
	page, _, err := db.Bundles().AuditPage(t.Context(), port.AuditQuery{Direction: port.Ascending, Limit: kernel.MaxLimit})
	must(t, err)
	return page
}

func TestUnitRetentionRuleQueries(t *testing.T) {
	c := model.BundleRetentionConfig{VersionsToKeepPerReleaseBundle: 3, MaxDaysToKeep: 10}
	if q := retention.RuleQuery(model.RuleMaxVersions, c, start); q.KeepNewest != 3 || !q.Before.IsZero() {
		t.Errorf("versions rule = %+v", q)
	}
	if q := retention.RuleQuery(model.RuleMaxDays, c, start); q.KeepNewest != 0 || !q.Before.Equal(start.AddDate(0, 0, -10)) {
		t.Errorf("days rule = %+v", q)
	}
	for _, rule := range []model.RetentionRule{model.RuleMaxVersions, model.RuleMaxDays} {
		if q := retention.RuleQuery(rule, model.BundleRetentionConfig{}, start); !q.Off() {
			t.Errorf("a zero %s limit is not off: %+v", rule, q)
		}
	}
	q := retention.RunQuery(c, start)
	if q.KeepNewest != 3 || !q.Before.Equal(start.AddDate(0, 0, -10)) || q.OrderBy != port.CandidatesByTime ||
		q.Direction != port.Ascending || q.IncludeKeep {
		t.Errorf("run query = %+v", q)
	}
}

// TestUnitRetentionConfigMergesAndSchedules: a write changes only the
// fields it sends, refuses a negative value or a bad cron without storing
// anything, and the schedule fires only while retention is enabled and
// automatic.
func TestUnitRetentionConfigMergesAndSchedules(t *testing.T) {
	svc, db, _, ctx := world(t)
	c, err := svc.Config(ctx)
	must(t, err)
	if c != (model.BundleRetentionConfig{}) {
		t.Fatalf("defaults = %+v", c)
	}
	must(t, svc.UpdateConfig(ctx, retention.Update{VersionsToKeepPerReleaseBundle: ptr(5), MaxDaysToKeep: ptr(30)}))
	must(t, svc.UpdateConfig(ctx, retention.Update{MaxDeletionsPerBackgroundRun: ptr(7)}))
	want := model.BundleRetentionConfig{VersionsToKeepPerReleaseBundle: 5, MaxDaysToKeep: 30, MaxDeletionsPerBackgroundRun: 7}
	if c, _ = svc.Config(ctx); c != want {
		t.Fatalf("merged = %+v, want %+v", c, want)
	}
	if _, err := db.Schedules().Get(ctx, retention.ScheduleRef); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("a schedule without a cron: %v", err)
	}
	for _, u := range []retention.Update{
		{VersionsToKeepPerReleaseBundle: ptr(-1)},
		{MaxDaysToKeep: ptr(-1), Automatic: ptr(true)},
		{MaxDeletionsPerBackgroundRun: ptr(-2)},
		{CronPattern: ptr("* * * * *")},
		{CronPattern: ptr("")},
	} {
		if err := svc.UpdateConfig(ctx, u); !errors.Is(err, kernel.ErrInvalid) {
			t.Errorf("UpdateConfig(%+v) = %v", u, err)
		}
	}
	if c, _ = svc.Config(ctx); c != want {
		t.Fatalf("a refused write changed the configuration: %+v", c)
	}

	scheduled := func() schedule.State {
		t.Helper()
		st, err := db.Schedules().Get(ctx, retention.ScheduleRef)
		must(t, err)
		return st
	}
	must(t, svc.UpdateConfig(ctx, retention.Update{CronPattern: ptr("0 0 * * * ?")}))
	if st := scheduled(); st.Enabled || st.Cron != "0 0 * * * ?" {
		t.Fatalf("disabled retention's schedule = %+v", st)
	}
	must(t, svc.SetEnabled(ctx, true))
	if st := scheduled(); st.Enabled {
		t.Fatal("the schedule fires while retention is not automatic")
	}
	must(t, svc.UpdateConfig(ctx, retention.Update{Automatic: ptr(true)}))
	if st := scheduled(); !st.Enabled || !st.Next.Equal(start.Truncate(time.Hour).Add(time.Hour)) {
		t.Fatalf("enabled automatic schedule = %+v", st)
	}
	must(t, svc.SetEnabled(ctx, false))
	if st := scheduled(); st.Enabled {
		t.Fatal("the schedule fires while retention is disabled")
	}
	if c, _ = svc.Config(ctx); c.Enabled || !c.Automatic || c.CronPattern != "0 0 * * * ?" {
		t.Fatalf("after disabling = %+v", c)
	}
}

// TestUnitRetentionDisabledRefuses: keep, report, delete and audit are
// ErrDisabled while retention is disabled, and keep marks are not
// enforced on a direct delete; enabling restores both.
func TestUnitRetentionDisabledRefuses(t *testing.T) {
	svc, db, _, ctx := world(t)
	seed(t, db, "app", "1", 1, true)
	seed(t, db, "app", "2", 1, true)
	seed(t, db, "lib", "1", 1, true)
	refused := func() map[string]error {
		_, _, report := svc.Report(ctx, retention.Report{Rule: model.RuleMaxDays})
		_, del := svc.Delete(ctx, []retention.Ref{{"app", "1"}}, true)
		_, _, audit := svc.Audit(ctx, port.AuditQuery{})
		return map[string]error{
			"keep": svc.Keep(ctx, []retention.Ref{{"app", "1"}}, nil), "report": report, "delete": del, "audit": audit,
		}
	}
	for op, err := range refused() {
		if !errors.Is(err, retention.ErrDisabled) {
			t.Errorf("%s while disabled = %v", op, err)
		}
	}
	versions := bundlev1.Service{Store: db}
	must(t, versions.Delete(ctx, "app", "1", false))
	must(t, svc.SetEnabled(ctx, true))
	for op, err := range refused() {
		if errors.Is(err, retention.ErrDisabled) {
			t.Errorf("%s while enabled = %v", op, err)
		}
	}
	if err := versions.Delete(ctx, "app", "2", false); !errors.Is(err, bundlev1.ErrKept) || !exists(t, db, "app", "2") {
		t.Fatalf("direct delete of a kept version while enabled = %v", err)
	}
	if err := versions.DeleteAll(ctx, "lib", false); !errors.Is(err, bundlev1.ErrKept) || !exists(t, db, "lib", "1") {
		t.Fatalf("direct delete of every version, one kept, while enabled = %v", err)
	}
	must(t, svc.SetEnabled(ctx, false))
	must(t, versions.DeleteAll(ctx, "lib", false))
}

// TestUnitRetentionKeep: keep and unkeep audit each mark they change, as
// the caller; a repeat changes nothing, and an unknown version or a
// malformed request changes nothing at all.
func TestUnitRetentionKeep(t *testing.T) {
	svc, db, now, ctx := world(t)
	seed(t, db, "app", "1", 1, false)
	seed(t, db, "app", "2", 1, true)
	must(t, svc.SetEnabled(ctx, true))
	must(t, svc.Keep(ctx, []retention.Ref{{"app", "1"}, {"app", "2"}}, nil))
	*now = now.Add(time.Minute)
	must(t, svc.Keep(ctx, []retention.Ref{{"app", "1"}}, []retention.Ref{{"app", "2"}}))
	must(t, svc.Keep(ctx, nil, []retention.Ref{{"app", "2"}}))
	want := []model.BundleRetentionAudit{
		{BundleName: "app", BundleVersion: "1", Operation: model.BundleKeep, Created: start, CreatedBy: "admin"},
		{BundleName: "app", BundleVersion: "2", Operation: model.BundleUnkeep, Created: start.Add(time.Minute), CreatedBy: "admin"},
	}
	if diff := cmp.Diff(want, audits(t, db)); diff != "" {
		t.Fatalf("audit (-want +got):\n%s", diff)
	}
	if err := svc.Keep(ctx, []retention.Ref{{"app", "2"}, {"app", "9"}}, nil); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("keep of an unknown version = %v", err)
	}
	if kept, _ := db.Bundles().Kept(ctx, "app", "2"); kept {
		t.Fatal("a refused keep marked a version")
	}
	for _, c := range []struct{ keep, unkeep []retention.Ref }{
		{[]retention.Ref{{"app", "1"}}, []retention.Ref{{"app", "1"}}},
		{[]retention.Ref{{"app", ""}}, nil},
		{nil, []retention.Ref{{"", "1"}}},
	} {
		if err := svc.Keep(ctx, c.keep, c.unkeep); !errors.Is(err, kernel.ErrInvalid) {
			t.Errorf("Keep(%v, %v) = %v", c.keep, c.unkeep, err)
		}
	}
	if n := len(audits(t, db)); n != 2 {
		t.Fatalf("%d audit entries after refusals", n)
	}
}

// TestUnitRetentionReport: each rule's candidates over a synthetic
// history, kept ones only with IncludeKeep, and refusals of a malformed
// request.
func TestUnitRetentionReport(t *testing.T) {
	svc, db, _, ctx := world(t)
	for i, days := range []int{40, 30, 20, 10, 1} {
		seed(t, db, "app", string(rune('a'+i)), days, i == 1)
	}
	seed(t, db, "lib", "1", 90, false)
	must(t, svc.SetEnabled(ctx, true))
	must(t, svc.UpdateConfig(ctx, retention.Update{VersionsToKeepPerReleaseBundle: ptr(2), MaxDaysToKeep: ptr(25)}))
	names := func(page []model.RetentionCandidate) []string {
		var out []string
		for _, c := range page {
			out = append(out, c.BundleName+"/"+c.BundleVersion)
		}
		return out
	}
	for _, c := range []struct {
		r     retention.Report
		want  []string
		total int
	}{
		{retention.Report{Rule: model.RuleMaxVersions}, []string{"app/a", "app/c"}, 2},
		{retention.Report{Rule: model.RuleMaxVersions, IncludeKeep: true}, []string{"app/a", "app/b", "app/c"}, 3},
		{retention.Report{Rule: model.RuleMaxDays}, []string{"lib/1", "app/a"}, 2},
		{
			retention.Report{Rule: model.RuleMaxDays, Direction: port.Descending, IncludeKeep: true},
			[]string{"app/b", "app/a", "lib/1"},
			3,
		},
		{retention.Report{Rule: model.RuleMaxDays, Pattern: "LIB"}, []string{"lib/1"}, 1},
		{retention.Report{Rule: model.RuleMaxDays, Limit: 1, Offset: 1}, []string{"app/a"}, 2},
	} {
		page, total, err := svc.Report(ctx, c.r)
		must(t, err)
		if diff := cmp.Diff(c.want, names(page)); diff != "" || total != c.total {
			t.Errorf("Report(%+v) total %d (-want +got):\n%s", c.r, total, diff)
		}
	}
	for _, r := range []retention.Report{
		{Rule: "NEWEST"},
		{Rule: model.RuleMaxDays, OrderBy: "size"},
		{Rule: model.RuleMaxDays, Direction: "up"},
		{Rule: model.RuleMaxDays, Offset: -1},
	} {
		if _, _, err := svc.Report(ctx, r); !errors.Is(err, kernel.ErrInvalid) {
			t.Errorf("Report(%+v) = %v", r, err)
		}
	}
	for _, q := range []port.AuditQuery{{OrderBy: "size"}, {Direction: "up"}, {Offset: -1}} {
		if _, _, err := svc.Audit(ctx, q); !errors.Is(err, kernel.ErrInvalid) {
			t.Errorf("Audit(%+v) = %v", q, err)
		}
	}
}

// TestUnitRetentionDelete: a dry run deletes nothing; a delete skips kept
// versions and audits the rest as the caller; an unknown version or a
// malformed entry deletes nothing.
func TestUnitRetentionDelete(t *testing.T) {
	svc, db, _, ctx := world(t)
	seed(t, db, "app", "1", 1, false)
	seed(t, db, "app", "2", 1, true)
	seed(t, db, "app", "3", 1, false)
	must(t, svc.SetEnabled(ctx, true))
	all := []retention.Ref{{"app", "1"}, {"app", "2"}}
	if n, err := svc.Delete(ctx, all, true); err != nil || n != 0 || !exists(t, db, "app", "1") {
		t.Fatalf("dry run = %d, %v", n, err)
	}
	if _, err := svc.Delete(ctx, []retention.Ref{{"app", "3"}, {"app", "9"}}, false); !errors.Is(err, kernel.ErrNotFound) ||
		!exists(t, db, "app", "3") {
		t.Fatalf("delete with an unknown version = %v", err)
	}
	if _, err := svc.Delete(ctx, []retention.Ref{{"", "3"}}, false); !errors.Is(err, kernel.ErrInvalid) {
		t.Fatalf("delete without a name = %v", err)
	}
	n, err := svc.Delete(ctx, all, false)
	must(t, err)
	if n != 1 || exists(t, db, "app", "1") || !exists(t, db, "app", "2") {
		t.Fatalf("deleted %d; app/1 %v, app/2 %v", n, exists(t, db, "app", "1"), exists(t, db, "app", "2"))
	}
	want := []model.BundleRetentionAudit{
		{BundleName: "app", BundleVersion: "1", Operation: model.BundleDelete, Created: start, CreatedBy: "admin"},
	}
	if diff := cmp.Diff(want, audits(t, db)); diff != "" {
		t.Fatalf("audit (-want +got):\n%s", diff)
	}
}

// fire ticks the scheduler at now and runs the one occurrence it queues
// through the schedule's work item, as the runtime's queue would.
func fire(t *testing.T, db *inmem.Store, svc retention.Service, now time.Time) int {
	t.Helper()
	ctx := t.Context()
	scheduler := schedule.Service{Store: db, Now: func() time.Time { return now }}
	queued, err := scheduler.Tick(ctx, 10)
	must(t, err)
	if queued != 1 {
		t.Fatalf("%d occurrences queued at %s", queued, now)
	}
	items, err := db.WorkQueue().Lease(ctx, work.WorkLease{
		Kinds: []string{schedule.WorkKind}, Holder: "retention-test", Limit: 1, Now: now, Until: now.Add(time.Minute),
	})
	must(t, err)
	if len(items) != 1 {
		t.Fatal("the occurrence was not queued")
	}
	deleted := 0
	must(t, scheduler.Execute(ctx, items[0], map[string]schedule.Handler{
		retention.ScheduleKind: func(ctx context.Context, trigger schedule.Trigger) error {
			n, err := svc.ScheduledRun(ctx, trigger)
			deleted += n
			return err
		},
	}))
	must(t, db.WorkQueue().Complete(ctx, items[0].Kind, items[0].Key, items[0].Generation, now))
	return deleted
}

// TestUnitRetentionScheduledRun: each run deletes at most the cap of the
// union of both rules' candidates, oldest first and never a kept one, as
// the system user, and the next run continues; disabled, it does nothing.
func TestUnitRetentionScheduledRun(t *testing.T) {
	svc, db, now, ctx := world(t)
	// app keeps its newest 2 (e, d); everything older than 25 days goes too.
	for i, days := range []int{40, 30, 20, 10, 1} {
		seed(t, db, "app", string(rune('a'+i)), days, i == 1)
	}
	seed(t, db, "lib", "1", 90, false)
	seed(t, db, "lib", "2", 5, false)
	must(t, svc.UpdateConfig(ctx, retention.Update{
		VersionsToKeepPerReleaseBundle: ptr(2), MaxDaysToKeep: ptr(25), MaxDeletionsPerBackgroundRun: ptr(2),
		Automatic: ptr(true), CronPattern: ptr("0 0 * * * ?"),
	}))
	must(t, svc.SetEnabled(ctx, true))
	*now = start.Add(time.Hour)
	if n := fire(t, db, svc, *now); n != 2 || exists(t, db, "lib", "1") || exists(t, db, "app", "a") {
		t.Fatalf("first run deleted %d", n)
	}
	*now = now.Add(time.Hour)
	if n := fire(t, db, svc, *now); n != 1 || exists(t, db, "app", "c") {
		t.Fatalf("second run deleted %d", n)
	}
	for _, v := range [][2]string{{"app", "b"}, {"app", "d"}, {"app", "e"}, {"lib", "2"}} {
		if !exists(t, db, v[0], v[1]) {
			t.Errorf("%s/%s was deleted", v[0], v[1])
		}
	}
	var got []string
	for _, a := range audits(t, db) {
		if a.Operation != model.BundleDelete || a.CreatedBy != retention.SystemUser {
			t.Errorf("audit entry %+v", a)
		}
		got = append(got, a.BundleName+"/"+a.BundleVersion)
	}
	if diff := cmp.Diff([]string{"lib/1", "app/a", "app/c"}, got); diff != "" {
		t.Fatalf("deletions (-want +got):\n%s", diff)
	}

	// Disabled, the run that is already queued does nothing.
	seed(t, db, "lib", "0", 100, false)
	must(t, svc.UpdateConfig(ctx, retention.Update{Automatic: ptr(false)}))
	if n, err := svc.ScheduledRun(ctx, schedule.Trigger{}); err != nil || n != 0 || !exists(t, db, "lib", "0") {
		t.Fatalf("a run while not automatic = %d, %v", n, err)
	}
}
