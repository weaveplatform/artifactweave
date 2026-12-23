package restore_test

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
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
	"github.com/weaveplatform/artifactweave/internal/retention/core/caller"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
	"github.com/weaveplatform/artifactweave/internal/retention/core/restore"
)

type archiveRestorePlanner struct {
	plan func(context.Context, artapi.ArchiveRestorePlan) ([]artapi.ArchiveRestoreUnit, error)
}

// ruleWorld is what the module root binds a Service from: the tests set its
// fields and build the Service the way the root does.
type ruleWorld struct {
	db          *inmem.Store
	noPlans     bool
	cold        bool
	access      accessapi.API
	planner     restore.Planner
	namespaceID func(context.Context) (string, error)
	search      artapi.ArchivedPackageSearch
}

func (w ruleWorld) service() restore.Service {
	s := restore.Service{
		Records: w.db, Planner: w.planner, ColdAvailable: w.cold, NamespaceID: w.namespaceID,
		Callers: caller.Service{
			Projects: w.access.Projects, Authenticator: w.access.Authenticator, Authorizer: w.access.Authorizer, Store: w.db,
		},
		Projects: w.access.Projects, ArchivedPackages: w.search,
	}
	if !w.noPlans {
		s.Store = w.db
	}
	s.Refresh = s.RefreshCaller
	return s
}

func (p archiveRestorePlanner) PlanArchiveRestore(ctx context.Context, req artapi.ArchiveRestorePlan) ([]artapi.ArchiveRestoreUnit, error) {
	return p.plan(ctx, req)
}

func TestUnitLegacyRestoreRuleFailsClosed(t *testing.T) {
	lookupFailure := errors.New("cold namespace unavailable")
	planFailure := errors.New("archive index unavailable")
	admin := kernel.Principal{Name: "admin", Password: true, Admin: true}
	for _, tc := range []struct {
		name      string
		principal kernel.Principal
		configure func(*ruleWorld, *model.RestoreRequest)
		want      error
		reachPlan bool
	}{
		{name: "disabled cold tier", principal: admin, configure: func(d *ruleWorld, _ *model.RestoreRequest) { d.cold = false }, want: artapi.ErrColdTierUnavailable},
		{name: "cached authority missing", principal: kernel.Principal{Name: "user", Password: true}, want: kernel.ErrForbidden},
		{name: "unverifiable stored credential", principal: kernel.Principal{Name: "admin", Admin: true}, want: kernel.ErrBadCredentials},
		{name: "current administrator demoted", principal: admin, configure: func(d *ruleWorld, _ *model.RestoreRequest) {
			d.access.Authorizer = &accessapitest.Authorizer{DecideFunc: func(context.Context, accessapi.Subject, bool) (accessapi.Decider, error) {
				return &accessapitest.Decider{}, nil
			}}
		}, want: kernel.ErrForbidden},
		{name: "credential revoked", principal: admin, configure: func(d *ruleWorld, _ *model.RestoreRequest) {
			d.access.Authenticator = &accessapitest.Authenticator{CurrentFunc: func(context.Context, kernel.Principal) (kernel.Principal, error) {
				return kernel.Principal{}, kernel.ErrNotFound
			}}
		}, want: kernel.ErrBadCredentials},
		{name: "conflicting destinations", principal: admin, configure: func(_ *ruleWorld, req *model.RestoreRequest) { req.ToOriginal = true }, want: model.ErrInvalidRestore},
		{name: "unknown restore type", principal: admin, configure: func(_ *ruleWorld, req *model.RestoreRequest) { req.Type = "UNKNOWN" }, want: model.ErrInvalidRestore},
		{name: "central subpath", principal: admin, configure: func(_ *ruleWorld, req *model.RestoreRequest) { req.CentralPath = "warm/sub" }, want: model.ErrInvalidRestore},
		{name: "invalid fallback repository", principal: admin, configure: func(_ *ruleWorld, req *model.RestoreRequest) {
			req.ToOriginal, req.CentralPath, req.FallbackPath = true, "", "../warm"
		}, want: model.ErrInvalidRestore},
		{name: "namespace unavailable", principal: admin, configure: func(d *ruleWorld, _ *model.RestoreRequest) {
			d.namespaceID = func(context.Context) (string, error) { return "", lookupFailure }
		}, want: lookupFailure},
		{name: "selection failed", principal: admin, want: planFailure, reachPlan: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := inmem.New()
			ctx := kernel.WithPrincipal(t.Context(), tc.principal)
			deps := ruleWorld{
				db:          db,
				cold:        true,
				namespaceID: func(context.Context) (string, error) { return "archive-ns", nil },
				access: accessapi.API{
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
				planner: archiveRestorePlanner{plan: func(_ context.Context, req artapi.ArchiveRestorePlan) ([]artapi.ArchiveRestoreUnit, error) {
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
			m := deps.service()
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

func TestUnitLegacyRestoreRulesRefuseMissingPersistence(t *testing.T) {
	ctx := kernel.WithPrincipal(t.Context(), kernel.Principal{Name: "admin", Admin: true, Password: true})
	m := ruleWorld{db: inmem.New(), noPlans: true, cold: true, planner: archiveRestorePlanner{}}.service()
	storekit.WantErr(t, m.Ready(), kernel.ErrStore)
	_, err := m.RestoreHistory(ctx, time.Time{}, time.Time{})
	storekit.WantErr(t, err, kernel.ErrStore)
	_, err = m.RestoreFailures(ctx, 1)
	storekit.WantErr(t, err, kernel.ErrStore)
	_, err = m.LegacyRestore(ctx, model.RestoreRequest{Type: model.RestoreArtifact, Items: []string{"origin/file.bin"}, ToOriginal: true})
	storekit.WantErr(t, err, kernel.ErrStore)
}

func TestUnitLegacyRestoreReplayRulesCheckAuthorityAndExecution(t *testing.T) {
	ctx := t.Context()
	db := inmem.New()
	m := ruleWorld{db: db}.service()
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
