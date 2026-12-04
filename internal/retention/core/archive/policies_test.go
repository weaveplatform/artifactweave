package archive_test

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/tx/memtx"
	"github.com/weaveplatform/artifactweave/internal/retention/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/retention/core/archive"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
	"github.com/weaveplatform/artifactweave/internal/retention/core/port"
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

func TestUnitArchivePolicyRejectsInvalidConfiguration(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, path string
		policy     model.ArchivePolicy
	}{
		{"path and document disagree", "other-key", model.ArchivePolicy{Key: "valid-key", Family: model.ArchiveSmartV2}},
		{"invalid smart key", "x.y", model.ArchivePolicy{Key: "x.y", Family: model.ArchiveSmartV2}},
		{"smart run longer than 300 minutes", "valid-key", model.ArchivePolicy{Key: "valid-key", Family: model.ArchiveSmartV2, DurationMinutes: 301}},
		{"negative legacy expiration", "valid-key", model.ArchivePolicy{Key: "valid-key", Family: model.ArchiveRetentionV1, ExpirationMonths: -1}},
		{"missing legacy cron", "valid-key", model.ArchivePolicy{Key: "valid-key", Family: model.ArchiveRetentionV1}},
		{"invalid Quartz cron", "valid-key", model.ArchivePolicy{Key: "valid-key", Family: model.ArchiveSmartV2, CronExp: "* * * * *"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			store := inmem.New(memtx.New())
			svc := archive.Policies{Store: store, Authorize: platformPolicyAuthority}
			if _, err := svc.Create(t.Context(), tc.path, tc.policy); !errors.Is(err, kernel.ErrInvalid) {
				t.Fatalf("create returned %v, want invalid configuration", err)
			}
			got, err := store.Archive().Policies(t.Context(), tc.policy.Family)
			if err != nil || len(got) != 0 {
				t.Fatalf("invalid configuration persisted: %+v, %v", got, err)
			}
		})
	}
}

func platformPolicyAuthority(context.Context) (archive.Authority, error) {
	return policyAuthority("platform"), nil
}

func TestUnitArchivePolicyChecksAuthorityAndProjectBeforeWriting(t *testing.T) {
	t.Parallel()
	unavailable := errors.New("authority unavailable")
	for _, tc := range []struct {
		name      string
		authority func(context.Context) (archive.Authority, error)
		project   func(context.Context, string) error
		want      error
	}{
		{"missing authority", nil, nil, kernel.ErrStore},
		{"authority refresh failed", func(context.Context) (archive.Authority, error) { return nil, unavailable }, nil, unavailable},
		{"foreign project", func(context.Context) (archive.Authority, error) { return policyAuthority("beta"), nil }, nil, kernel.ErrForbidden},
		{"unknown project", platformPolicyAuthority, func(context.Context, string) error { return kernel.ErrNotFound }, kernel.ErrInvalid},
		{"project lookup failed", platformPolicyAuthority, func(context.Context, string) error { return unavailable }, unavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			store := inmem.New(memtx.New())
			svc := archive.Policies{Store: store, Authorize: tc.authority, ProjectExists: tc.project}
			p := model.ArchivePolicy{Key: "archive-alpha", Family: model.ArchiveSmartV2, ProjectKey: "alpha"}
			if _, err := svc.Create(t.Context(), p.Key, p); !errors.Is(err, tc.want) {
				t.Fatalf("create returned %v, want %v", err, tc.want)
			}
			if _, err := store.Archive().Policy(t.Context(), p.Family, p.Key); !errors.Is(err, kernel.ErrNotFound) {
				t.Fatalf("failed request persisted policy: %v", err)
			}
		})
	}
}

func TestUnitArchivePolicyKeepsScopeAndAuditedStateOnRejectedChanges(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := inmem.New(memtx.New())
	now := time.Date(2026, 5, 4, 10, 0, 0, 0, time.UTC)
	svc := archive.Policies{Store: store, Authorize: platformPolicyAuthority, Now: func() time.Time { return now }}
	p := model.ArchivePolicy{Key: "archive-alpha", Family: model.ArchiveSmartV2, ProjectKey: "alpha"}
	created, err := svc.Create(ctx, p.Key, p)
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Hour)
	for _, tc := range []struct {
		name, project, cron string
	}{
		{"scope transfer", "beta", ""},
		{"invalid schedule update", "alpha", "* * * * *"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			changed := p
			changed.ProjectKey, changed.CronExp = tc.project, tc.cron
			if _, err := svc.Update(ctx, p.Key, changed); !errors.Is(err, kernel.ErrInvalid) {
				t.Fatalf("update returned %v, want invalid", err)
			}
		})
	}
	if err := svc.Enable(ctx, p.Key, false); err != nil {
		t.Fatal(err)
	}
	got, err := svc.Get(ctx, p.Family, p.Key)
	if err != nil || !reflect.DeepEqual(got.ArchivePolicy, created.ArchivePolicy) {
		t.Fatalf("rejected updates or repeated enablement changed policy: %+v, %v", got, err)
	}
	view, err := svc.List(ctx, p.Family, archive.ListOptions{View: true, ItemTypes: []string{"build"}})
	if err != nil || len(view) != 0 {
		t.Fatalf("non-package view exposed policy: %+v, %v", view, err)
	}
}

func TestUnitArchivePolicyReadsOldSchedulesWithoutInventingNextRun(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, cron string }{
		{"invalid saved schedule", "* * * * *"},
		{"valid but expired", "0 0 11 * * ? 2020"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			store := inmem.New(memtx.New())
			svc := archive.Policies{Store: store, Authorize: platformPolicyAuthority}
			p := model.ArchivePolicy{Key: "old-archive", Family: model.ArchiveRetentionV1, Enabled: true, CronExp: tc.cron}
			if err := store.Archive().CreatePolicy(ctx, p); err != nil {
				t.Fatal(err)
			}
			got, err := svc.Get(ctx, p.Family, p.Key)
			if err != nil || got.Key != p.Key || !got.NextRun.IsZero() {
				t.Fatalf("old policy read: %+v, %v", got, err)
			}
		})
	}
}

type archiveFaultStore struct {
	port.Store
	faulty port.ArchiveStore
}

func (s archiveFaultStore) Archive() port.ArchiveStore { return s.faulty }

type archiveFaults struct {
	port.ArchiveStore
	operation string
	err       error
}

func (s archiveFaults) Policies(ctx context.Context, family model.ArchiveFamily) ([]model.ArchivePolicy, error) {
	if s.operation == "list" {
		return nil, s.err
	}
	return s.ArchiveStore.Policies(ctx, family)
}

func (s archiveFaults) Executions(ctx context.Context, q port.ExecutionFilter, page kernel.Page) ([]model.ArchiveExecution, string, error) {
	if s.operation == "history" {
		return nil, "", s.err
	}
	return s.ArchiveStore.Executions(ctx, q, page)
}

func (s archiveFaults) UpdatePolicy(ctx context.Context, p model.ArchivePolicy) error {
	if s.operation == "update" {
		return s.err
	}
	return s.ArchiveStore.UpdatePolicy(ctx, p)
}

func (s archiveFaults) DeletePolicy(ctx context.Context, family model.ArchiveFamily, key string) error {
	if s.operation == "delete" {
		return s.err
	}
	return s.ArchiveStore.DeletePolicy(ctx, family, key)
}

func TestUnitArchivePolicyStoreFailuresPreserveRecords(t *testing.T) {
	t.Parallel()
	legacy := model.ArchivePolicy{Key: "archive-legacy", Family: model.ArchiveRetentionV1, CronExp: "0 0 11 * * ?"}
	smart := model.ArchivePolicy{Key: "archive-smart", Family: model.ArchiveSmartV2}
	for _, tc := range []struct {
		name, operation string
		policy          model.ArchivePolicy
		act             func(context.Context, archive.Policies, model.ArchivePolicy) error
	}{
		{"policy list failure", "list", legacy, func(ctx context.Context, s archive.Policies, p model.ArchivePolicy) error {
			_, err := s.List(ctx, p.Family, archive.ListOptions{})
			return err
		}},
		{"run history failure in list", "history", legacy, func(ctx context.Context, s archive.Policies, p model.ArchivePolicy) error {
			_, err := s.List(ctx, p.Family, archive.ListOptions{})
			return err
		}},
		{"rollback legacy update after reading run history fails", "history", legacy, func(ctx context.Context, s archive.Policies, p model.ArchivePolicy) error {
			p.Description = "uncommitted update"
			_, err := s.Update(ctx, p.Key, p)
			return err
		}},
		{"failed idle check blocks deletion", "history", smart, func(ctx context.Context, s archive.Policies, p model.ArchivePolicy) error {
			return s.Delete(ctx, p.Family, p.Key)
		}},
		{"update write failure", "update", smart, func(ctx context.Context, s archive.Policies, p model.ArchivePolicy) error {
			p.Description = "uncommitted update"
			_, err := s.Update(ctx, p.Key, p)
			return err
		}},
		{"enablement write failure", "update", smart, func(ctx context.Context, s archive.Policies, p model.ArchivePolicy) error {
			return s.Enable(ctx, p.Key, true)
		}},
		{"delete write failure", "delete", smart, func(ctx context.Context, s archive.Policies, p model.ArchivePolicy) error {
			return s.Delete(ctx, p.Family, p.Key)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			db := inmem.New(memtx.New())
			if err := db.Archive().CreatePolicy(ctx, tc.policy); err != nil {
				t.Fatal(err)
			}
			fault := errors.New("archive store failure")
			store := archiveFaultStore{Store: db, faulty: archiveFaults{ArchiveStore: db.Archive(), operation: tc.operation, err: fault}}
			svc := archive.Policies{Store: store, Authorize: platformPolicyAuthority}
			if err := tc.act(ctx, svc, tc.policy); !errors.Is(err, fault) {
				t.Fatalf("operation returned %v, want original store error", err)
			}
			stored, err := db.Archive().Policy(ctx, tc.policy.Family, tc.policy.Key)
			if err != nil || !reflect.DeepEqual(stored, tc.policy) {
				t.Fatalf("failed operation changed stored policy: %+v, %v", stored, err)
			}
		})
	}
}
