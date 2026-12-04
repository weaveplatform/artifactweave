package archive_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/tx/memtx"
	"github.com/weaveplatform/artifactweave/internal/retention/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/retention/core/archive"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
)

type policyAuthority string

func (a policyAuthority) Any() bool                  { return a != "" }
func (a policyAuthority) Allows(project string) bool { return a == "platform" || string(a) == project }

func TestUnitArchivePolicyAdministration(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := inmem.New(memtx.New())
	now := time.Date(2026, 5, 4, 10, 0, 0, 0, time.UTC)
	current := policyAuthority("platform")
	svc := archive.Policies{Store: store, Authorize: func(context.Context) (archive.Authority, error) {
		return current, nil
	}, Now: func() time.Time { return now }}
	const key = "shared-key"
	smart := model.ArchivePolicy{Key: key, Family: model.ArchiveSmartV2, ProjectKey: "alpha", CronExp: "0 0 11 * * ?"}
	legacy := model.ArchivePolicy{Key: key, Family: model.ArchiveRetentionV1, Enabled: true, CronExp: smart.CronExp}

	for _, p := range []model.ArchivePolicy{smart, legacy} {
		if _, err := svc.Create(ctx, key, p); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.Create(ctx, key, p); !errors.Is(err, kernel.ErrConflict) {
			t.Fatalf("%s duplicate: %v", p.Family, err)
		}
	}

	current = "alpha"
	if _, err := svc.Get(ctx, legacy.Family, key); !errors.Is(err, kernel.ErrForbidden) {
		t.Fatalf("legacy access for project admin: %v", err)
	}
	if err := svc.Enable(ctx, key, true); err != nil {
		t.Fatal(err)
	}
	got, err := svc.Update(ctx, key, smart)
	if err != nil || !got.Enabled {
		t.Fatalf("update changed enablement: %+v, %v", got, err)
	}
	run, err := store.Archive().CreateExecution(ctx, model.ArchiveExecution{
		PolicyKey: key, PolicyFamily: got.Family, ProjectKey: got.ProjectKey, PolicyGeneration: got.Generation,
		Kind: model.ExecutionArchive, State: model.ExecutionInProgressWithErrors, Started: now, DryRun: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Update(ctx, key, smart); !errors.Is(err, kernel.ErrInvalid) {
		t.Fatalf("active update: %v", err)
	}
	if err := svc.Delete(ctx, smart.Family, key); !errors.Is(err, kernel.ErrInvalid) {
		t.Fatalf("active deletion: %v", err)
	}
	view, err := svc.List(ctx, smart.Family, archive.ListOptions{View: true})
	if err != nil || len(view) != 1 || view[0].LastRun == nil || view[0].LastRun.ID != run.ID ||
		!view[0].NextRun.Equal(now.Add(time.Hour)) {
		t.Fatalf("unexpected view %+v: %v", view, err)
	}
	current = "platform"
	v1, err := svc.Get(ctx, legacy.Family, key)
	if err != nil || v1.LastRun != nil || !v1.NextRun.Equal(now.Add(time.Hour)) {
		t.Fatalf("legacy history crossed families: %+v, %v", v1, err)
	}
	run.State = model.ExecutionCompleteWithErrors
	if err := store.Archive().UpdateExecution(ctx, run); err != nil {
		t.Fatal(err)
	}
	if err := svc.Delete(ctx, smart.Family, key); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Archive().Execution(ctx, run.ID); err != nil {
		t.Fatalf("deletion lost history: %v", err)
	}
	if _, err := svc.Create(ctx, key, smart); err != nil {
		t.Fatal(err)
	}
	view, err = svc.List(ctx, smart.Family, archive.ListOptions{View: true})
	if err != nil || len(view) != 1 || view[0].LastRun != nil {
		t.Fatalf("recreated policy inherited old history: %+v, %v", view, err)
	}
}
