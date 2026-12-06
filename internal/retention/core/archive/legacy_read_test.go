package archive_test

import (
	"context"
	"testing"
	"time"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
	"github.com/weaveplatform/artifactweave/internal/retention/core/archive"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
	"github.com/weaveplatform/artifactweave/internal/retention/core/port"
)

func TestUnitArchiveSavedPreviewUsesAuthorizedReadTransaction(t *testing.T) {
	t.Parallel()
	f := newArchiveWorkerFixture(t)
	ctx := t.Context()
	policies := f.policies()
	original := f.runs.Selection.Items
	reads := 0
	f.runs.Selection.Items = func(ctx context.Context, q artifactsapi.ArchiveItemQuery) ([]artifactsapi.ArchiveItem, error) {
		if !f.store.InTx(ctx) {
			t.Fatal("saved policy selection escaped the authorized read transaction")
		}
		reads++
		return original(ctx, q) //nolint:wrapcheck // keep the reference item reader's result
	}
	_, err := policies.PreviewLegacy(ctx, "unknown", f.runs.Selection)
	storekit.WantErr(t, err, kernel.ErrNotFound)
	policies.Authorize = func(context.Context) (archive.Authority, error) { return policyAuthority("project-a"), nil }
	_, err = policies.PreviewLegacy(ctx, f.policy.Key, f.runs.Selection)
	storekit.WantErr(t, err, kernel.ErrForbidden)
	if reads != 0 {
		t.Fatal("refused previews read the item index")
	}

	policies = f.policies()
	out := storekit.Get[archive.Estimate](t)(policies.PreviewLegacy(ctx, f.policy.Key, f.runs.Selection))
	storekit.Same(t, "saved preview", archive.Estimate{Count: 2, TotalSize: 18}, out)
	runs, _, err := f.store.Archive().Executions(ctx, port.ExecutionFilter{}, kernel.Page{})
	storekit.Must(t, err)
	if reads != 1 || len(runs) != 0 {
		t.Fatalf("preview reads=%d, executions=%v", reads, runs)
	}
}

func TestUnitLegacyArchiveHistoryRefiltersEachPage(t *testing.T) {
	t.Parallel()
	f := newArchiveWorkerFixture(t)
	ctx := t.Context()
	for _, key := range []string{"cold-daily", "cold-weekly", "other"} {
		_ = storekit.Get[model.ArchiveExecution](t)(f.store.Archive().CreateExecution(ctx, model.ArchiveExecution{
			PolicyKey: key, PolicyFamily: model.ArchiveRetentionV1, Kind: model.ExecutionArchive,
		}))
	}
	f.runs.Store = archiveBoundaryStore{f.store, "one_at_a_time"}
	got := storekit.Get[[]model.ArchiveExecution](t)(f.runs.LegacyHistory(ctx, time.Time{}, time.Time{}, "cold"))
	if len(got) != 2 || got[0].PolicyKey != "cold-weekly" || got[1].PolicyKey != "cold-daily" {
		t.Fatalf("legacy history returned %+v", got)
	}

	f.runs.Store = archiveBoundaryStore{f.store, "list"}
	_, err := f.runs.LegacyHistory(ctx, time.Time{}, time.Time{}, "")
	storekit.WantErr(t, err, kernel.ErrStore)
	f.runs.Authorize = func(context.Context, *kernel.CredentialReference) (archive.RunAuthority, error) {
		return testArchiveAuthority{policyAuthority: "project-a"}, nil
	}
	_, err = f.runs.LegacyHistory(ctx, time.Time{}, time.Time{}, "")
	storekit.WantErr(t, err, kernel.ErrForbidden)
	f.runs.Authorize = func(context.Context, *kernel.CredentialReference) (archive.RunAuthority, error) {
		return nil, kernel.ErrBadCredentials
	}
	_, err = f.runs.LegacyHistory(ctx, time.Time{}, time.Time{}, "")
	storekit.WantErr(t, err, kernel.ErrBadCredentials)
}

func TestUnitLegacyArchiveReplayChecksPolicyLifetimeAndRunIdentity(t *testing.T) {
	t.Parallel()
	f := newArchiveWorkerFixture(t)
	ctx := t.Context()
	run := f.admitFixture(t)
	storekit.Must(t, f.runs.CheckRunPolicy(ctx, model.ArchiveRetentionV1, f.policy.Key))
	storekit.Must(t, f.runs.ConfirmRunAdmission(ctx, model.ArchiveRetentionV1, f.policy.Key, run.ID))

	p := f.policy
	p.Enabled = false
	storekit.Must(t, f.store.Archive().UpdatePolicy(ctx, p))
	run.State = model.ExecutionComplete
	storekit.Must(t, f.store.Archive().UpdateExecution(ctx, run))
	storekit.Must(t, f.runs.ConfirmRunAdmission(ctx, model.ArchiveRetentionV1, p.Key, run.ID))

	restore := run
	restore.Kind = model.ExecutionRestore
	restoreEntry := storekit.Get[model.ArchiveExecution](t)(f.store.Archive().CreateExecution(ctx, restore))
	storekit.WantErr(t, f.runs.ConfirmRunAdmission(ctx, model.ArchiveRetentionV1, p.Key, restoreEntry.ID), kernel.ErrNotFound)
	f.runs.Authorize = func(context.Context, *kernel.CredentialReference) (archive.RunAuthority, error) {
		return testArchiveAuthority{policyAuthority: "project-a"}, nil
	}
	storekit.WantErr(t, f.runs.CheckRunPolicy(ctx, model.ArchiveRetentionV1, p.Key), kernel.ErrForbidden)
	storekit.WantErr(t, f.runs.ConfirmRunAdmission(ctx, model.ArchiveRetentionV1, p.Key, run.ID), kernel.ErrForbidden)
	f.runs.Authorize = func(context.Context, *kernel.CredentialReference) (archive.RunAuthority, error) {
		return nil, kernel.ErrBadCredentials
	}
	storekit.WantErr(t, f.runs.CheckRunPolicy(ctx, model.ArchiveRetentionV1, p.Key), kernel.ErrBadCredentials)
	storekit.WantErr(t, f.runs.ConfirmRunAdmission(ctx, model.ArchiveRetentionV1, p.Key, run.ID), kernel.ErrBadCredentials)
	f.runs.Authorize = func(context.Context, *kernel.CredentialReference) (archive.RunAuthority, error) {
		return testArchiveAuthority{policyAuthority: "platform"}, nil
	}
	storekit.Must(t, f.store.Archive().DeletePolicy(ctx, p.Family, p.Key))
	storekit.WantErr(t, f.runs.ConfirmRunAdmission(ctx, model.ArchiveRetentionV1, p.Key, run.ID), kernel.ErrNotFound)
	p.Generation = "replacement"
	storekit.Must(t, f.store.Archive().CreatePolicy(ctx, p))
	storekit.WantErr(t, f.runs.ConfirmRunAdmission(ctx, model.ArchiveRetentionV1, p.Key, run.ID), kernel.ErrNotFound)
}
