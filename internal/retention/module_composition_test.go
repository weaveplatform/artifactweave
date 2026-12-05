package retention_test

import (
	"context"
	"errors"
	"testing"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/api/accessapitest"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
	"github.com/weaveplatform/artifactweave/internal/platform/schedule"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
	"github.com/weaveplatform/artifactweave/internal/retention"
	"github.com/weaveplatform/artifactweave/internal/retention/core/archive"
	"github.com/weaveplatform/artifactweave/internal/retention/core/cleanup"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
)

// An incompletely composed module refuses to execute, register work or
// restore a stored caller instead of running cleanup without its contracts.
func TestUnitRetentionRefusesIncompleteExecutionComposition(t *testing.T) {
	db := inmem.New()
	m, err := retention.New(retention.Deps{Store: db})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Executor(); !errors.Is(err, kernel.ErrStore) {
		t.Fatalf("executor without removal, index or access contracts: %v", err)
	}
	if err := m.RegisterWork(nil); !errors.Is(err, kernel.ErrStore) {
		t.Fatalf("registration without a queue: %v", err)
	}
	queue := storekit.Get[*work.Queue](t)(work.New(db, work.Options{}))
	storekit.WantErr(t, m.RegisterWork(queue), kernel.ErrStore)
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

func TestUnitArchiveRunAuthorityRefreshesSavedCredential(t *testing.T) {
	db := inmem.New()
	ref := kernel.CredentialReference{Name: "owner", TokenID: "saved-token"}
	expires := storekit.At(60)
	var revoked bool
	refreshes := 0
	api := accessapi.API{
		Projects: &accessapitest.Projects{GuardFunc: func(ctx context.Context) error {
			if !db.InTx(ctx) {
				t.Fatal("authority refresh escaped the transaction")
			}
			return nil
		}},
		Authenticator: &accessapitest.Authenticator{CurrentFunc: func(_ context.Context, stale kernel.Principal) (kernel.Principal, error) {
			refreshes++
			storekit.Same(t, "refresh uses the saved identity", ref, stale.CredentialReference())
			storekit.Same(t, "no inherited administrator grant", false, stale.Admin)
			if revoked {
				return kernel.Principal{}, kernel.ErrNotFound
			}
			current := ref.Principal()
			current.TokenExpires = expires
			return current, nil
		}},
		Authorizer: &accessapitest.Authorizer{DecideFunc: func(_ context.Context, _ accessapi.Subject, _ bool) (accessapi.Decider, error) {
			return &accessapitest.Decider{AllowsFunc: func(_ accessapi.ResourceType, r accessapi.Repo, p string, want accessapi.Actions) bool {
				return r.Key == "libs" && p == "artifact" && want == accessapi.ActionRead
			}}, nil
		}},
	}
	m := storekit.Get[*retention.Module](t)(retention.New(retention.Deps{Store: db, Access: api}))
	runs := m.ArchiveRuns()
	ctx := t.Context()
	_, err := runs.Authorize(ctx, nil)
	storekit.WantErr(t, err, kernel.ErrUnauthenticated)
	for _, invalid := range []kernel.CredentialReference{
		{},
		{Name: "owner"},
		{Name: "owner", Anonymous: true, Password: true},
		{Name: "owner", TokenID: "registry-token", Registry: &kernel.RegistryReference{}},
	} {
		_, err := runs.Authorize(ctx, &invalid)
		storekit.WantErr(t, err, kernel.ErrBadCredentials)
	}
	storekit.Same(t, "invalid credentials rejected before refresh", 0, refreshes)

	ctx = kernel.WithPrincipal(ctx, kernel.Principal{Name: "another-admin", Admin: true})
	storekit.Must(t, db.Tx(ctx, func(ctx context.Context) error {
		authority := storekit.Get[archive.RunAuthority](t)(runs.Authorize(ctx, &ref))
		repo := artifactsapi.ProjectRepository{Key: "libs"}
		storekit.Same(t, "current token expiry", true, expires.Equal(authority.TokenExpiration()))
		storekit.Same(t, "current read permission", true, authority.CanRead(repo, "artifact"))
		storekit.Same(t, "saved credential gained no delete permission", false, authority.CanDelete(repo, "artifact"))
		return nil
	}))
	revoked = true
	err = db.Tx(ctx, func(ctx context.Context) error {
		_, err := runs.Authorize(ctx, &ref)
		return err
	})
	storekit.WantErr(t, err, kernel.ErrBadCredentials)
	storekit.Same(t, "both saved requests refreshed the original identity", 2, refreshes)

	policies := m.ArchivePolicies()
	_, err = policies.List(t.Context(), model.ArchiveSmartV2, archive.ListOptions{})
	storekit.WantErr(t, err, kernel.ErrUnauthenticated)
	_, err = policies.List(kernel.WithPrincipal(t.Context(), ref.Principal()), model.ArchiveSmartV2, archive.ListOptions{})
	storekit.WantErr(t, err, kernel.ErrBadCredentials)
}

func TestUnitArchiveWorkRegistrationAndScheduleRefusal(t *testing.T) {
	db := inmem.New()
	m := storekit.Get[*retention.Module](t)(retention.New(retention.Deps{
		Store:        db,
		PackageIndex: struct{ artifactsapi.PackageIndex }{},
		ItemRemoval:  struct{ artifactsapi.ItemRemoval }{},
		Access: accessapi.API{
			Projects: &accessapitest.Projects{}, Authenticator: &accessapitest.Authenticator{}, Authorizer: &accessapitest.Authorizer{},
		},
	}))
	for _, kind := range []string{cleanup.WorkKind, archive.WorkKind} {
		t.Run(kind, func(t *testing.T) {
			queue := storekit.Get[*work.Queue](t)(work.New(db, work.Options{}))
			storekit.Must(t, queue.Handle(kind, func(context.Context, work.WorkItem) error { return nil }))
			storekit.WantErr(t, m.RegisterWork(queue), work.ErrDuplicateHandler)
		})
	}
	for _, kind := range []string{archive.RetentionScheduleKind, archive.SmartScheduleKind} {
		t.Run(kind, func(t *testing.T) {
			handler := m.ScheduleHandlers()[kind]
			if handler == nil {
				t.Fatal("archive schedule handler is missing")
			}
			trigger := schedule.Trigger{Reference: schedule.Reference{Kind: kind, Key: "deleted-policy"}}
			storekit.WantErr(t, handler(t.Context(), trigger), kernel.ErrInvalid)

			trigger.ID, trigger.Revision, trigger.Fire = "saved-fire", "removed-revision", storekit.At(17)
			fenced := false
			trigger.Fence = func(ctx context.Context) error {
				fenced = db.InTx(ctx)
				return nil
			}
			storekit.Must(t, handler(t.Context(), trigger))
			storekit.Same(t, "obsolete occurrence settled under its lease fence", true, fenced)
			_, err := db.ArchiveRuns().RunForOccurrence(t.Context(), trigger.ID)
			storekit.WantErr(t, err, kernel.ErrNotFound)
		})
	}
}
