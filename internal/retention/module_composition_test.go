package retention_test

import (
	"context"
	"errors"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
	"github.com/weaveplatform/artifactweave/internal/platform/schedule"
	"github.com/weaveplatform/artifactweave/internal/retention"
	"github.com/weaveplatform/artifactweave/internal/retention/core/cleanup"
)

// An incompletely composed module refuses to execute, register work or
// restore a stored caller instead of running cleanup without its contracts.
func TestUnitRetentionRefusesIncompleteExecutionComposition(t *testing.T) {
	m, err := retention.New(retention.Deps{Store: inmem.New()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Executor(); !errors.Is(err, kernel.ErrStore) {
		t.Fatalf("executor without removal, index or access contracts: %v", err)
	}
	if err := m.RegisterWork(nil); !errors.Is(err, kernel.ErrStore) {
		t.Fatalf("registration without a queue: %v", err)
	}
	if _, err := m.Policies().Restore(t.Context(), kernel.CredentialReference{}); err == nil {
		t.Fatal("an empty stored caller reference was restored")
	}
	handler := m.ScheduleHandlers()[cleanup.ScheduleKind]
	if handler == nil {
		t.Fatal("package cleanup schedule handler is missing")
	}
	err = handler(t.Context(), schedule.Trigger{
		Reference: schedule.Reference{Kind: cleanup.ScheduleKind, Key: "missing"},
		Fence:     func(context.Context) error { return nil },
	})
	if err == nil {
		t.Fatal("a schedule occurrence for a missing policy was admitted")
	}
}

func TestUnitRetentionArchiveMoveComposition(t *testing.T) {
	storeFailure := errors.New("archive store failed")
	for _, tc := range []struct {
		name      string
		configure func(*retention.Deps)
		want      error
	}{
		{"missing cold tier", func(d *retention.Deps) { d.ColdBlobs = nil }, artifactsapi.ErrColdTierUnavailable},
		{"missing mover", func(d *retention.Deps) { d.ArchiveMover = nil }, kernel.ErrStore},
		{"missing namespace lookup", func(d *retention.Deps) { d.NamespaceID = nil }, kernel.ErrStore},
		{"uninitialized namespace", func(d *retention.Deps) {
			d.NamespaceID = func(context.Context) (string, error) { return "", nil }
		}, kernel.ErrStore},
		{"namespace lookup failed", func(d *retention.Deps) {
			d.NamespaceID = func(context.Context) (string, error) { return "", storeFailure }
		}, storeFailure},
	} {
		t.Run(tc.name, func(t *testing.T) {
			deps := retention.Deps{
				Store:       inmem.New(),
				ColdBlobs:   struct{ blob.Store }{},
				NamespaceID: func(context.Context) (string, error) { return "local-namespace", nil },
				ArchiveMover: archiveMoverFunc(func(context.Context, artifactsapi.ArchiveRequest, bool, artifactsapi.ArchiveChecks) (artifactsapi.ArchiveResult, error) {
					t.Fatal("incomplete composition invoked the archive mover")
					return artifactsapi.ArchiveResult{}, nil
				}),
			}
			tc.configure(&deps)
			m, err := retention.New(deps)
			if err != nil {
				t.Fatal(err)
			}
			result, err := m.MoveArchive(t.Context(), artifactsapi.ArchiveRequest{}, false, artifactsapi.ArchiveChecks{})
			if !errors.Is(err, tc.want) || result != (artifactsapi.ArchiveResult{}) {
				t.Fatalf("move = %+v, %v, want zero result and %v", result, err, tc.want)
			}
		})
	}
}

func TestUnitRetentionArchiveMoveUsesLocalNamespace(t *testing.T) {
	storeFailure := errors.New("archive store failed")
	for _, moveErr := range []error{nil, storeFailure} {
		name := "committed"
		if moveErr != nil {
			name = "mover error"
		}
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			req := artifactsapi.ArchiveRequest{
				Repository: "libs", Item: &artifactsapi.ArchiveItemRef{ID: 1, Path: "file.bin"},
				Namespace: "caller-supplied", PolicyKey: "policy", ExecutionID: 17, Actor: "maintainer",
			}
			wantReq := req
			wantReq.Namespace = "local-namespace"
			committed := artifactsapi.ArchiveResult{Files: 1, Bytes: 23}
			var recorded artifactsapi.ArchiveResult
			m, err := retention.New(retention.Deps{
				Store:       inmem.New(),
				ColdBlobs:   struct{ blob.Store }{},
				NamespaceID: func(context.Context) (string, error) { return "local-namespace", nil },
				ArchiveMover: archiveMoverFunc(
					func(ctx context.Context, got artifactsapi.ArchiveRequest, skipTrash bool, checks artifactsapi.ArchiveChecks) (artifactsapi.ArchiveResult, error) {
						if got != wantReq || !skipTrash {
							t.Fatalf("delegated move = %+v, skip trash %v, want %+v and skip trash", got, skipTrash, wantReq)
						}
						if moveErr != nil {
							return artifactsapi.ArchiveResult{}, moveErr
						}
						return committed, checks.Record(ctx, committed)
					},
				),
			})
			if err != nil {
				t.Fatal(err)
			}
			got, err := m.MoveArchive(ctx, req, true, artifactsapi.ArchiveChecks{Record: func(_ context.Context, result artifactsapi.ArchiveResult) error {
				recorded = result
				return nil
			}})
			want := committed
			if moveErr != nil {
				want = artifactsapi.ArchiveResult{}
			}
			if !errors.Is(err, moveErr) || got != want || recorded != want {
				t.Fatalf("move = %+v, %v, recorded %+v, want %+v and %v", got, err, recorded, want, moveErr)
			}
		})
	}
}

type archiveMoverFunc func(context.Context, artifactsapi.ArchiveRequest, bool, artifactsapi.ArchiveChecks) (artifactsapi.ArchiveResult, error)

func (f archiveMoverFunc) Move(ctx context.Context, req artifactsapi.ArchiveRequest, skipTrash bool, checks artifactsapi.ArchiveChecks) (artifactsapi.ArchiveResult, error) {
	return f(ctx, req, skipTrash, checks)
}
