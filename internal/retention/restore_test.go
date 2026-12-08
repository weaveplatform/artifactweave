package retention_test

import (
	"context"
	"errors"
	"testing"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/api/accessapitest"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
	"github.com/weaveplatform/artifactweave/internal/retention"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
	"github.com/weaveplatform/artifactweave/internal/retention/core/restore"
)

type archiveRestorePlanner struct {
	artapi.ArchiveRestore
	plan func(context.Context, artapi.ArchiveRestorePlan) ([]artapi.ArchiveRestoreUnit, error)
}

func (p archiveRestorePlanner) PlanArchiveRestore(ctx context.Context, req artapi.ArchiveRestorePlan) ([]artapi.ArchiveRestoreUnit, error) {
	return p.plan(ctx, req)
}

func TestUnitLegacyRestoreAdmissionFailsClosed(t *testing.T) {
	lookupFailure := errors.New("cold namespace unavailable")
	planFailure := errors.New("archive index unavailable")
	admin := kernel.Principal{Name: "admin", Password: true, Admin: true}
	for _, tc := range []struct {
		name      string
		principal kernel.Principal
		configure func(*retention.Deps, *model.RestoreRequest)
		want      error
		reachPlan bool
	}{
		{name: "disabled cold tier", principal: admin, configure: func(d *retention.Deps, _ *model.RestoreRequest) { d.ColdBlobs = nil }, want: artapi.ErrColdTierUnavailable},
		{name: "cached authority missing", principal: kernel.Principal{Name: "user", Password: true}, want: kernel.ErrForbidden},
		{name: "unverifiable stored credential", principal: kernel.Principal{Name: "admin", Admin: true}, want: kernel.ErrBadCredentials},
		{name: "current administrator demoted", principal: admin, configure: func(d *retention.Deps, _ *model.RestoreRequest) {
			d.Access.Authorizer = &accessapitest.Authorizer{DecideFunc: func(context.Context, accessapi.Subject, bool) (accessapi.Decider, error) {
				return &accessapitest.Decider{}, nil
			}}
		}, want: kernel.ErrForbidden},
		{name: "credential revoked", principal: admin, configure: func(d *retention.Deps, _ *model.RestoreRequest) {
			d.Access.Authenticator = &accessapitest.Authenticator{CurrentFunc: func(context.Context, kernel.Principal) (kernel.Principal, error) {
				return kernel.Principal{}, kernel.ErrNotFound
			}}
		}, want: kernel.ErrBadCredentials},
		{name: "conflicting destinations", principal: admin, configure: func(_ *retention.Deps, req *model.RestoreRequest) { req.ToOriginal = true }, want: model.ErrInvalidRestore},
		{name: "unknown restore type", principal: admin, configure: func(_ *retention.Deps, req *model.RestoreRequest) { req.Type = "UNKNOWN" }, want: model.ErrInvalidRestore},
		{name: "central subpath", principal: admin, configure: func(_ *retention.Deps, req *model.RestoreRequest) { req.CentralPath = "warm/sub" }, want: model.ErrInvalidRestore},
		{name: "invalid fallback repository", principal: admin, configure: func(_ *retention.Deps, req *model.RestoreRequest) {
			req.ToOriginal, req.CentralPath, req.FallbackPath = true, "", "../warm"
		}, want: model.ErrInvalidRestore},
		{name: "namespace unavailable", principal: admin, configure: func(d *retention.Deps, _ *model.RestoreRequest) {
			d.NamespaceID = func(context.Context) (string, error) { return "", lookupFailure }
		}, want: lookupFailure},
		{name: "selection failed", principal: admin, want: planFailure, reachPlan: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := inmem.New()
			ctx := kernel.WithPrincipal(t.Context(), tc.principal)
			deps := retention.Deps{
				Store:       db,
				ColdBlobs:   struct{ blob.Store }{},
				NamespaceID: func(context.Context) (string, error) { return "archive-ns", nil },
				Access: accessapi.API{
					Projects: &accessapitest.Projects{GuardFunc: func(ctx context.Context) error {
						if !db.InTx(ctx) {
							t.Fatal("archive authorization escaped the admission transaction")
						}
						return nil
					}},
					Authenticator: &accessapitest.Authenticator{CurrentFunc: func(_ context.Context, p kernel.Principal) (kernel.Principal, error) { return p, nil }},
					Authorizer: &accessapitest.Authorizer{DecideFunc: func(context.Context, accessapi.Subject, bool) (accessapi.Decider, error) {
						return &accessapitest.Decider{Admin: true}, nil
					}},
				},
				ArchiveRestorer: archiveRestorePlanner{plan: func(_ context.Context, req artapi.ArchiveRestorePlan) ([]artapi.ArchiveRestoreUnit, error) {
					if !tc.reachPlan {
						t.Fatal("invalid restore reached planning")
					}
					storekit.Same(t, "resolved local source", []artapi.ArchiveRestorePath{{Namespace: "archive-ns", Repository: "origin", Path: "file.bin"}}, req.Selection.Paths)
					return nil, planFailure
				}},
			}
			req := model.RestoreRequest{Type: model.RestoreArtifact, Items: []string{"origin/file.bin"}, AddNamespace: true, CentralPath: "warm"}
			if tc.configure != nil {
				tc.configure(&deps, &req)
			}
			m := storekit.Get[*retention.Module](t)(retention.New(deps))
			execution, err := m.LegacyRestore(ctx, req)
			storekit.WantErr(t, err, tc.want)
			storekit.Same(t, "refused execution", int64(0), execution.ID)
			_, err = db.Archive().Execution(ctx, 1)
			storekit.WantErr(t, err, kernel.ErrNotFound)
			pending := storekit.Get[[]work.WorkStats](t)(db.WorkQueue().Stats(ctx))
			storekit.Same(t, "nothing queued", 0, len(pending))
		})
	}
}

func TestUnitLegacyRestoreCompositionRejectsMissingPersistence(t *testing.T) {
	ctx := kernel.WithPrincipal(t.Context(), kernel.Principal{Name: "admin", Admin: true, Password: true})
	m := storekit.Get[*retention.Module](t)(retention.New(retention.Deps{
		Store: struct{ retention.Store }{}, ColdBlobs: struct{ blob.Store }{}, ArchiveRestorer: archiveRestorePlanner{},
	}))
	storekit.WantErr(t, m.RegisterRestoreWork(nil), kernel.ErrStore)
	_, err := m.RestoreHistory(ctx, time.Time{}, time.Time{})
	storekit.WantErr(t, err, kernel.ErrStore)
	_, err = m.RestoreFailures(ctx, 1)
	storekit.WantErr(t, err, kernel.ErrStore)
	_, err = m.LegacyRestore(ctx, model.RestoreRequest{Type: model.RestoreArtifact, Items: []string{"origin/file.bin"}, ToOriginal: true})
	storekit.WantErr(t, err, kernel.ErrStore)
}

func TestUnitLegacyRestoreWorkerRegistrationRejectsDuplicate(t *testing.T) {
	db := inmem.New()
	m := storekit.Get[*retention.Module](t)(retention.New(retention.Deps{
		Store: db, ColdBlobs: struct{ blob.Store }{}, ArchiveRestorer: archiveRestorePlanner{},
	}))
	queue := storekit.Get[*work.Queue](t)(work.New(db, work.Options{}))
	storekit.Must(t, m.RegisterRestoreWork(queue))
	storekit.WantErr(t, m.RegisterRestoreWork(queue), work.ErrDuplicateHandler)
}

func TestUnitLegacyRestoreReplayChecksAuthorityAndExecution(t *testing.T) {
	ctx := t.Context()
	db := inmem.New()
	m := storekit.Get[*retention.Module](t)(retention.New(retention.Deps{Store: db}))
	storekit.WantErr(t, m.GuardLegacyRestoreReplay(ctx), kernel.ErrUnauthenticated)
	_, err := m.RestoreHistory(ctx, time.Time{}, time.Time{})
	storekit.WantErr(t, err, kernel.ErrUnauthenticated)
	admin := kernel.WithPrincipal(ctx, kernel.Principal{Name: "admin", Admin: true, Password: true})
	now := time.Now()
	_, err = m.RestoreHistory(admin, now, now.Add(-time.Second))
	storekit.WantErr(t, err, model.ErrInvalidRestore)
	_, err = m.RestoreFailures(ctx, 17)
	storekit.WantErr(t, err, kernel.ErrUnauthenticated)
	none := storekit.Get[[]restore.FailedUnit](t)(m.RestoreFailures(admin, 17))
	storekit.Same(t, "no failures for an execution without any", 0, len(none))

	storekit.WantErr(t, m.ConfirmLegacyRestoreReplay(ctx, 17), kernel.ErrNotFound)
	for _, row := range []model.ArchiveExecution{
		{Kind: model.ExecutionArchive, PolicyFamily: model.ArchiveRetentionV1},
		{Kind: model.ExecutionRestore, PolicyFamily: model.ArchiveSmartV2},
	} {
		row.State = model.ExecutionPending
		saved := storekit.Get[model.ArchiveExecution](t)(db.Archive().CreateExecution(ctx, row))
		storekit.WantErr(t, m.ConfirmLegacyRestoreReplay(ctx, saved.ID), kernel.ErrStore)
	}
}
