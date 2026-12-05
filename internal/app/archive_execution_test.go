package app

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/app/config"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	artifactmodel "github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	artifactport "github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/npm"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/schedule"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
	"github.com/weaveplatform/artifactweave/internal/retention/core/archive"
	retentionmodel "github.com/weaveplatform/artifactweave/internal/retention/core/model"
	retentionport "github.com/weaveplatform/artifactweave/internal/retention/core/port"
)

func TestAccArchiveExecutionOverStores(t *testing.T) {
	for _, backend := range []string{"sqlite", "postgres"} {
		t.Run(backend, func(t *testing.T) { testArchiveExecution(t, backend) })
	}
}

func testArchiveExecution(t *testing.T, backend string) {
	const password = "archive-execution-admin"
	const repository = "archive-execution"
	const name = "archived-package"
	ctx := t.Context()
	cfg := testConfig(t)
	cfg.Bootstrap.AdminPassword = password
	cfg.ColdBlob = config.Blob{BlobBackend: config.BlobBackend{Backend: "fs"}}
	if backend == "postgres" {
		cfg.Database.Driver = backend
		cfg.Database.DSN = sqltest.ScratchDSN(t, sqltest.PostgresDSN(t))
	}
	rt, err := OpenRuntime(ctx, cfg, slog.New(slog.DiscardHandler), RuntimeOptions{})
	storekit.Must(t, err)
	t.Cleanup(func() { storekit.Must(t, rt.Close(context.Background())) })
	h := NewRouter(RouterConfig{Store: rt.Store, Blobs: rt.Blobs, Auth: rt.Auth, Access: rt.modules.access.API(), Retention: rt.modules.retention})
	configuration := repo.Config{Key: repository, Class: repo.Local, PackageType: repo.NPM}
	storekit.Must(t, rt.Store.Repos().Create(ctx, *repo.Defaults(&configuration)))
	seed := func(name, version string) artifactmodel.Item {
		t.Helper()
		headers := basic("admin", password)
		headers["Content-Type"] = "application/json"
		wantStatus(t, do(t, h, http.MethodPut, npmBase+repository+"/"+name, headers, npmPublishBody(name, version)), 201)
		return storekit.Get[artifactmodel.Item](t)(rt.Store.Items().Get(ctx, repository, false, npm.CanonicalPath(name, version)))
	}
	available := seed(name, "1.0.0")
	broken := seed("broken-package", "1.0.0")
	// Simulate metadata whose source object is unavailable without removing
	// any stored fixture bytes. The mover must leave this version and its
	// metadata hot while committing the other version and its progress.
	broken.Actual.SHA256 = strings.Repeat("1", 64)
	broken = storekit.Get[artifactmodel.Item](t)(rt.Store.Items().Put(ctx, broken))

	principal := storekit.Get[kernel.Principal](t)(rt.Auth.Basic(ctx, "admin", password))
	caller := kernel.WithPrincipal(ctx, principal)
	rules := []byte(`{"packageRetention":true,"packageSearchCriteriaForm":{"packageType":"npm","packageRepos":["archive-execution"]}}`)
	invocation := func(t *testing.T, key string, criteria []byte) archive.RunDetails {
		t.Helper()
		p := retentionmodel.ArchivePolicy{
			Key: key, Family: retentionmodel.ArchiveRetentionV1, Enabled: true, SkipTrashcan: true,
			Generation: key + "-generation", Criteria: criteria, ExpirationMonths: 1,
		}
		storekit.Must(t, rt.Store.Archive().CreatePolicy(ctx, p))
		run := storekit.Get[archive.RunDetails](t)(rt.modules.retention.ArchiveRuns().ManualRun(caller, p.Family, p.Key, false))
		storekit.Must(t, rt.Work.EnsureFresh(ctx, archive.WorkKind, strconv.FormatInt(run.ID, 10)))
		return storekit.Get[archive.RunDetails](t)(rt.modules.retention.ArchiveRuns().Get(caller, p.Family, run.ID))
	}

	t.Run("mixed_package_outcomes", func(t *testing.T) {
		run := invocation(t, "old-packages", rules)
		if run.State != retentionmodel.ExecutionCompleteWithErrors || run.TriggeredBy != "admin" ||
			run.Total != 2 || run.Completed != 1 || run.Failed != 1 || run.TotalBytes != available.Size+broken.Size ||
			run.SuccessBytes != available.Size || run.FailureBytes != broken.Size || run.Finished.IsZero() || run.Finished.Before(run.Started) {
			t.Fatalf("mixed archive progress: %+v", run)
		}
		records, _, err := rt.Store.ArchivedItems().Items(ctx, artifactport.ArchivedFilter{ExecutionID: run.ID}, kernel.Page{})
		storekit.Must(t, err)
		if len(records) != 1 || records[0].ExecutionID != run.ID || records[0].Item.ID != available.ID ||
			records[0].PackageName != name || records[0].PackageVersion != "1.0.0" {
			t.Fatalf("archived package records: %+v", records)
		}
		at := records[0].ArchivedAt.UTC()
		year, month, day := at.Date()
		nextMonth := time.Date(year, month+1, 1, at.Hour(), at.Minute(), at.Second(), at.Nanosecond(), time.UTC)
		last := nextMonth.AddDate(0, 1, -1).Day()
		if want := nextMonth.AddDate(0, 0, min(day, last)-1); !records[0].ExpiresAt.Equal(want) {
			t.Fatalf("expiry from publication time: got %v, want %v", records[0].ExpiresAt, want)
		}
		reader, _, err := rt.coldBlobs.Open(ctx, records[0].ColdBlobSHA256)
		storekit.Must(t, err)
		body, readErr := io.ReadAll(reader)
		storekit.Must(t, reader.Close())
		storekit.Must(t, readErr)
		storekit.Same(t, "cold package bytes", npmTarballOf(name, "1.0.0"), body)
		_, err = rt.Store.Items().GetByID(ctx, available.ID)
		storekit.WantErr(t, err, kernel.ErrNotFound)
		storekit.Same(t, "failed version left hot", broken, storekit.Get[artifactmodel.Item](t)(rt.Store.Items().GetByID(ctx, broken.ID)))
		units, next, err := rt.modules.retention.ArchiveRuns().Units(caller, run.PolicyFamily, run.PolicyKey, run.ID, kernel.Page{})
		storekit.Must(t, err)
		if next != "" || len(units) != 2 || units[0].State != retentionmodel.ArchiveUnitMoved ||
			units[1].State != retentionmodel.ArchiveUnitFailed || units[1].Reason != "blob_unavailable" {
			t.Fatalf("package outcomes: %+v, next=%q", units, next)
		}
	})
	t.Run("sibling_retag_preserves_selected_file_identity", func(t *testing.T) {
		first := seed("retagged-package", "1.0.0")
		second := seed("retagged-package", "1.0.1")
		model := []byte(`{"packageRetention":true,"packageSearchCriteriaForm":{"packageRepos":["archive-execution"],"componentName":"retagged-package"}}`)
		run := invocation(t, "retagged-versions", model)
		if run.State != retentionmodel.ExecutionComplete || run.Total != 2 || run.Completed != 2 ||
			run.SuccessBytes != first.Size+second.Size || run.Failed != 0 {
			t.Fatalf("archive skipped a selected sibling after retagging: %+v", run)
		}
		records, _, err := rt.Store.ArchivedItems().Items(ctx, artifactport.ArchivedFilter{ExecutionID: run.ID}, kernel.Page{})
		storekit.Must(t, err)
		if len(records) != 2 || records[0].Item.ID != first.ID || records[1].Item.ID != second.ID {
			t.Fatalf("retagged archive records: %+v", records)
		}
	})

	t.Run("empty_selection", func(t *testing.T) {
		run := invocation(t, "empty", []byte(`{"aqlQuery":"items.find({\"name\":\"absent.txt\"})"}`))
		if run.State != retentionmodel.ExecutionComplete || run.Total != 0 || run.Completed != 0 || run.Failed != 0 ||
			run.TotalBytes != 0 || run.Finished.IsZero() || run.Finished.Before(run.Started) {
			t.Fatalf("empty archive progress: %+v", run)
		}
	})
	t.Run("manual_and_scheduled_admission_race", func(t *testing.T) {
		rt.stopLoops()
		rt.loops.Wait()
		testArchiveAdmissionRace(t, rt, caller)
	})
}

func testArchiveAdmissionRace(t *testing.T, rt *Runtime, ctx context.Context) {
	t.Helper()
	p := retentionmodel.ArchivePolicy{
		Key: "raced-archive-policy", Family: retentionmodel.ArchiveRetentionV1, Enabled: true, CronExp: "0 0 * * * ?",
		Criteria: []byte(`{"aqlQuery":"items.find({})"}`),
	}
	_, err := rt.modules.retention.ArchivePolicies().Create(ctx, p.Key, p)
	storekit.Must(t, err)
	ref := schedule.Reference{Kind: archive.RetentionScheduleKind, Key: p.Key}
	position := storekit.Get[schedule.State](t)(rt.Store.Schedules().Get(ctx, ref))
	trigger := schedule.Trigger{
		Reference: ref, Revision: position.Revision, Fire: position.Next, ID: "one-logical-occurrence",
		Fence: func(context.Context) error { return nil },
	}
	start := make(chan struct{})
	type result struct {
		id  int64
		err error
	}
	manual, scheduled := make(chan result, 1), make(chan result, 1)
	runs := rt.modules.retention.ArchiveRuns()
	go func() {
		<-start
		out, err := runs.ManualRun(ctx, p.Family, p.Key, false)
		manual <- result{out.ID, err}
	}()
	go func() {
		<-start
		out, err := runs.ScheduledRun(ctx, trigger)
		scheduled <- result{out.ID, err}
	}()
	close(start)
	m, s := <-manual, <-scheduled
	if s.err != nil || m.err != nil && !errors.Is(m.err, kernel.ErrInvalid) || (s.id != 0) == (m.id != 0) {
		t.Fatalf("manual and scheduled admissions did not admit exactly one: %+v, %+v", m, s)
	}
	active, _, err := rt.Store.Archive().Executions(ctx, retentionport.ExecutionFilter{
		PolicyFamily: p.Family, PolicyKey: p.Key, Kind: retentionmodel.ExecutionArchive, ActiveOnly: true,
	}, kernel.Page{})
	storekit.Must(t, err)
	if len(active) != 1 || active[0].TriggeredBy != "admin" {
		t.Fatalf("expected exactly one active run with its verified actor: %+v", active)
	}
}

func TestAccArchiveRunWithoutColdTier(t *testing.T) {
	const password = "archive-dry-run-admin"
	const repository = "archive-dry-run"
	const name = "pkg"
	ctx := t.Context()
	cfg := testConfig(t)
	cfg.Bootstrap.AdminPassword = password
	rt, err := OpenRuntime(ctx, cfg, slog.New(slog.DiscardHandler), RuntimeOptions{})
	storekit.Must(t, err)
	t.Cleanup(func() { storekit.Must(t, rt.Close(context.Background())) })
	h := NewRouter(RouterConfig{
		Store: rt.Store, Blobs: rt.Blobs, Auth: rt.Auth, Access: rt.modules.access.API(), Retention: rt.modules.retention,
	})
	c := repo.Config{Key: repository, Class: repo.Local, PackageType: repo.NPM}
	storekit.Must(t, rt.Store.Repos().Create(ctx, *repo.Defaults(&c)))
	for _, version := range []string{"1.0.0", "1.0.1"} {
		headers := basic("admin", password)
		headers["Content-Type"] = "application/json"
		wantStatus(t, do(t, h, http.MethodPut, npmBase+repository+"/"+name, headers, npmPublishBody(name, version)), 201)
	}
	path := npm.CanonicalPath(name, "1.0.0")
	before := storekit.Get[artifactmodel.Item](t)(rt.Store.Items().Get(ctx, repository, false, path))
	caller := kernel.WithPrincipal(ctx, storekit.Get[kernel.Principal](t)(rt.Auth.Basic(ctx, "admin", password)))
	policy := retentionmodel.ArchivePolicy{
		Key: "dry-run", Family: retentionmodel.ArchiveSmartV2, Enabled: true, Generation: "dry-run-policy",
		Criteria: []byte(`{"packageTypes":["npm"],"repos":["archive-dry-run"],"includedPackages":["pkg"]}`),
	}
	storekit.Must(t, rt.Store.Archive().CreatePolicy(ctx, policy))
	runs := rt.modules.retention.ArchiveRuns()
	failed := storekit.Get[archive.RunDetails](t)(runs.ManualRun(caller, policy.Family, policy.Key, false))
	if failed.State != retentionmodel.ExecutionFailed || failed.Reason != retentionmodel.ArchiveColdUnavailable || failed.Total != 0 {
		t.Fatalf("missing-cold run did not fail before effects: %+v", failed)
	}
	dry := storekit.Get[archive.RunDetails](t)(runs.ManualRun(caller, policy.Family, policy.Key, true))
	storekit.Must(t, rt.Work.EnsureFresh(ctx, archive.WorkKind, strconv.FormatInt(dry.ID, 10)))
	dry = storekit.Get[archive.RunDetails](t)(runs.Get(caller, policy.Family, dry.ID))
	units, next, err := runs.Units(caller, policy.Family, policy.Key, dry.ID, kernel.Page{})
	storekit.Must(t, err)
	if dry.State != retentionmodel.ExecutionComplete || !dry.DryRun || dry.Total != 1 || dry.Completed != 1 ||
		dry.SuccessBytes != before.Size || len(units) != 1 || next != "" ||
		units[0].State != retentionmodel.ArchiveUnitDryRun || units[0].Candidate.Items[0].ID != before.ID {
		t.Fatalf("dry archive progress does not match selected item: %+v %+v", dry, units)
	}
	after := storekit.Get[artifactmodel.Item](t)(rt.Store.Items().Get(ctx, repository, false, path))
	storekit.Same(t, "dry run leaves hot item intact", before, after)
	records, _, err := rt.Store.ArchivedItems().Items(ctx, artifactport.ArchivedFilter{}, kernel.Page{})
	storekit.Must(t, err)
	if len(records) != 0 {
		t.Fatalf("dry run created archive records: %+v", records)
	}
}
