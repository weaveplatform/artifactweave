package app

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/app/config"
	"github.com/weaveplatform/artifactweave/internal/platform/schedule"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/retention"
)

const (
	retentionRoute     = "/artifactory/api/v1/bundle/retention"
	retentionGetConfig = "GET " + retentionRoute + "/config"
	retentionSetConfig = "POST " + retentionRoute + "/config"
	retentionGetEnable = "GET " + retentionRoute + "/config/enable"
	retentionSetEnable = "POST " + retentionRoute + "/config/enable"
	retentionKeep      = "POST " + retentionRoute + "/keep"
	retentionReport    = "POST " + retentionRoute + "/report"
	retentionDelete    = "POST " + retentionRoute + "/delete"
	retentionAudit     = "GET " + retentionRoute + "/audit"
)

// bundleRetentionStatusRows: every retention operation is an
// administrator's; keep, report, delete and audit answer 405 while
// retention is disabled, and a direct delete of a kept version answers 403
// while it is enabled. fixture/get.txt is in libs-local from the fixture.
func bundleRetentionStatusRows() []statusCase {
	const (
		config = retentionRoute + "/config"
		enable = retentionRoute + "/config/enable"
		keep   = retentionRoute + "/keep"
		report = retentionRoute + "/report"
		del    = retentionRoute + "/delete"
		audit  = retentionRoute + "/audit"
		kept   = `{"keep":[{"bundle_name":"rt","bundle_version":"1"}]}`
		rule   = `{"type":"MAX_VERSIONS_PER_RELEASE_BUNDLE"}`
	)
	rows := []statusCase{
		{bundleCreate, bundlesRoute, "admin", bundleBody("rt", "1", "get.txt", ""), 201},
		{bundleCreate, bundlesRoute, "admin", bundleBody("rt", "2", "get.txt", ""), 201},
		{retentionGetConfig, config, "admin", "", 200},
		{retentionSetConfig, config, "admin", `{"num_of_versions_to_keep_per_release_bundle":1}`, 200},
		{retentionSetConfig, config, "admin", `{"max_days_to_keep":-1}`, 400},
		{retentionSetConfig, config, "admin", `{"cron_pattern":"* * * * *"}`, 400},
		{retentionGetEnable, enable, "admin", "", 200},
		{retentionKeep, keep, "admin", kept, 405},
		{retentionReport, report, "admin", rule, 405},
		{retentionDelete, del, "admin", `[]`, 405},
		{retentionAudit, audit, "admin", "", 405},
		{retentionSetEnable, enable, "admin", `{}`, 400},
		{retentionSetEnable, enable, "admin", `{"enable":true}`, 200},
		{retentionKeep, keep, "admin", kept, 200},
		{retentionKeep, keep, "admin", `{"keep":[{"bundle_name":"rt","bundle_version":"9"}]}`, 404},
		{retentionReport, report, "admin", rule, 200},
		{retentionReport, report + "?offset=-1", "admin", rule, 400},
		{retentionReport, report, "admin", `{"type":"NEWEST"}`, 400},
		{retentionAudit, audit, "admin", "", 200},
		{retentionAudit, audit + "?order_by=operation&direction=asc&limit=1", "admin", "", 200},
		{retentionAudit, audit + "?offset=-1", "admin", "", 400},
		{bundleDel, bundlesRoute + "/rt/1", "admin", "", 403},
		{retentionDelete, del + "?dryRun=true", "admin", `[{"bundle_name":"rt","bundle_version":"2"}]`, 200},
		{retentionDelete, del, "admin", `[{"bundle_name":"rt","bundle_version":"9"}]`, 404},
		{retentionDelete, del, "admin", `[{"bundle_name":"rt","bundle_version":"1"}]`, 200},
		{bundleGet, bundlesRoute + "/rt/1", "admin", "", 200},
		{retentionDelete, del, "admin", `[{"bundle_name":"rt","bundle_version":"2"}]`, 200},
		{bundleGet, bundlesRoute + "/rt/2", "admin", "", 404},
		{retentionSetEnable, enable, "admin", `{"enable":false}`, 200},
		{bundleDel, bundlesRoute + "/rt/1", "admin", "", 204},
	}
	for _, c := range []struct{ route, path, body string }{
		{retentionGetConfig, config, ""},
		{retentionSetConfig, config, `{"max_days_to_keep":1}`},
		{retentionGetEnable, enable, ""},
		{retentionSetEnable, enable, `{"enable":true}`},
		{retentionKeep, keep, kept},
		{retentionReport, report, rule},
		{retentionDelete, del, `[]`},
		{retentionAudit, audit, ""},
	} {
		rows = append(rows,
			statusCase{c.route, c.path, "user", c.body, 403},
			statusCase{c.route, c.path, "", c.body, 401},
			statusCase{c.route, c.path, "anonymous", c.body, 401},
		)
	}
	return rows
}

// retentionOn enables retention in f's store.
func retentionOn(t *testing.T, f *matrixFixture, _ string) {
	t.Helper()
	if err := f.db.Bundles().PutRetentionConfig(t.Context(), model.BundleRetentionConfig{Enabled: true}); err != nil {
		t.Fatal(err)
	}
}

// bundleRetentionMatrixRows: every retention operation is an
// administrator's, with retention enabled where an operation needs it.
func bundleRetentionMatrixRows() []matrixRow {
	onWithBundle := func(t *testing.T, f *matrixFixture, p string) {
		t.Helper()
		retentionOn(t, f, p)
		seededBundle(t, f, p)
	}
	version := `{"bundle_name":"m-{p}","bundle_version":"1"}`
	return []matrixRow{
		at(retentionGetConfig, "", administrators, http.StatusOK),
		at(retentionSetConfig, `{"max_days_to_keep":1}`, administrators, http.StatusOK),
		at(retentionGetEnable, "", administrators, http.StatusOK),
		at(retentionSetEnable, `{"enable":true}`, administrators, http.StatusOK),
		at(retentionKeep, `{"keep":[`+version+`]}`, administrators, http.StatusOK).seeding(onWithBundle),
		at(retentionReport, `{"type":"MAX_DAYS_TO_KEEP"}`, administrators, http.StatusOK).seeding(retentionOn),
		at(retentionDelete, `[`+version+`]`, administrators, http.StatusOK).seeding(onWithBundle),
		at(retentionAudit, "", administrators, http.StatusOK).seeding(retentionOn),
	}
}

// TestUnitBundleRetentionScheduledByRuntime: the runtime's scheduler
// dispatches the retention schedule's occurrence to the releases module,
// whose run deletes what the rules select as the system user.
func TestUnitBundleRetentionScheduledByRuntime(t *testing.T) {
	db := inmem.New()
	ctx := t.Context()
	now := time.Now().UTC()
	for i, days := range []int{3, 2, 1} {
		b := model.ReleaseBundle{
			Name: "app", Version: strings.Repeat("v", i+1), State: model.BundleOpen, Created: now.AddDate(0, 0, -days),
		}
		if err := db.Bundles().Create(ctx, b, nil); err != nil {
			t.Fatal(err)
		}
	}
	mods, err := buildModules(t.Context(), config.Default(), moduleDeps{store: db})
	if err != nil {
		t.Fatal(err)
	}
	svc := retention.Service{Store: db}
	one, automatic, cron := 1, true, "0 * * * * ?"
	if err := svc.UpdateConfig(ctx, retention.Update{
		VersionsToKeepPerReleaseBundle: &one, MaxDeletionsPerBackgroundRun: &one,
		Automatic: &automatic, CronPattern: &cron,
	}); err != nil {
		t.Fatal(err)
	}
	if err := svc.SetEnabled(ctx, true); err != nil {
		t.Fatal(err)
	}
	later := now.Add(2 * time.Minute)
	scheduler := &schedule.Service{Store: db, Now: func() time.Time { return later }}
	if n, err := scheduler.Tick(ctx, 10); err != nil || n != 1 {
		t.Fatalf("Tick = %d, %v", n, err)
	}
	items, err := db.WorkQueue().Lease(ctx, work.WorkLease{
		Kinds: []string{schedule.WorkKind}, Holder: "test", Limit: 1, Now: later, Until: later.Add(time.Minute),
	})
	if err != nil || len(items) != 1 {
		t.Fatalf("Lease = %v, %v", items, err)
	}
	if err := scheduler.Execute(ctx, items[0], mods.releases.ScheduleHandlers()); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Bundles().Get(ctx, "app", "v"); err == nil {
		t.Fatal("the oldest version survived the run")
	}
	if _, err := db.Bundles().Get(ctx, "app", "vv"); err != nil {
		t.Fatalf("the run went past its cap: %v", err)
	}
	if got, _ := db.Schedules().Get(ctx, retention.ScheduleRef); !got.Enabled {
		t.Fatal("the schedule is not enabled")
	}
}
