package retention_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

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

// smartRestoreWorld composes the module with a project "team" whose
// administrator is "lead", and a planner the test answers.
type smartRestoreWorld struct {
	db       *inmem.Store
	deps     retention.Deps
	plans    []artapi.ArchiveRestorePlan
	units    []artapi.ArchiveRestoreUnit
	planErr  error
	lifetime string
}

func newSmartRestoreWorld(t *testing.T) *smartRestoreWorld {
	t.Helper()
	w := &smartRestoreWorld{db: inmem.New(), lifetime: "life-1"}
	w.deps = retention.Deps{
		Store:       w.db,
		ColdBlobs:   struct{ blob.Store }{},
		NamespaceID: func(context.Context) (string, error) { return "archive-ns", nil },
		Access: accessapi.API{
			Projects: &accessapitest.Projects{IncarnationFunc: func(_ context.Context, key string) (string, error) {
				if key != "team" {
					return "", kernel.ErrNotFound
				}
				return w.lifetime, nil
			}},
			Authenticator: &accessapitest.Authenticator{CurrentFunc: func(_ context.Context, p kernel.Principal) (kernel.Principal, error) { return p, nil }},
			Authorizer: &accessapitest.Authorizer{DecideFunc: func(_ context.Context, s accessapi.Subject, _ bool) (accessapi.Decider, error) {
				if s.Name == "admin" {
					return &accessapitest.Decider{Admin: true}, nil
				}
				return &accessapitest.Decider{
					ManagesProjectFunc:           func(key string, _ accessapi.ProjectOperation) bool { return s.Name == "lead" && key == "team" },
					HasProjectAdministrationFunc: func() bool { return s.Name == "lead" },
				}, nil
			}},
		},
		ArchiveRestorer: archiveRestorePlanner{plan: func(_ context.Context, req artapi.ArchiveRestorePlan) ([]artapi.ArchiveRestoreUnit, error) {
			w.plans = append(w.plans, req)
			return w.units, w.planErr
		}},
	}
	return w
}

func (w *smartRestoreWorld) module(t *testing.T) *retention.Module {
	t.Helper()
	return storekit.Get[*retention.Module](t)(retention.New(w.deps))
}

func smartCaller(ctx context.Context, name string) context.Context {
	return kernel.WithPrincipal(ctx, kernel.Principal{Name: name, Password: true, Admin: name == "admin"})
}

func teamUnit(project, lifetime string) []artapi.ArchiveRestoreUnit {
	return []artapi.ArchiveRestoreUnit{{
		WholeVersion: true,
		Files:        []artapi.ArchiveRestoreFile{{ID: 1, Size: 4, SHA: strings.Repeat("a", 64), Path: "team-libs/a/1.0/a.jar"}},
		Destinations: []artapi.ArchiveRestoreDestination{{
			Repository: "team-libs", Incarnation: "r1", ProjectKey: project, ProjectIncarnation: lifetime, Rule: "new",
		}},
	}}
}

func TestUnitSmartRestoreRefusesBeforeAdmission(t *testing.T) {
	newPath := model.RestoreRequest{Type: model.RestorePackage, ManifestPaths: []string{"a-1.0-1.json"}, NewPath: "team-libs"}
	for _, tc := range []struct {
		name, caller, project string
		adjust                func(*model.RestoreRequest)
		want                  error
	}{
		{name: "no manifests", caller: "admin", adjust: func(r *model.RestoreRequest) { r.ManifestPaths = nil }, want: model.ErrInvalidRestore},
		{name: "original without fallback", caller: "admin", adjust: func(r *model.RestoreRequest) { r.ToOriginal, r.NewPath = true, "" }, want: model.ErrInvalidRestore},
		{name: "original and new", caller: "admin", adjust: func(r *model.RestoreRequest) { r.ToOriginal, r.FallbackPath = true, "warm" }, want: model.ErrInvalidRestore},
		{name: "no destination", caller: "admin", adjust: func(r *model.RestoreRequest) { r.NewPath = "" }, want: model.ErrInvalidRestore},
		{name: "new with fallback", caller: "admin", adjust: func(r *model.RestoreRequest) { r.FallbackPath = "warm" }, want: model.ErrInvalidRestore},
		{name: "bad new path", caller: "admin", adjust: func(r *model.RestoreRequest) { r.NewPath = "../warm" }, want: model.ErrInvalidRestore},
		{name: "global scope needs an administrator", caller: "lead", want: kernel.ErrForbidden},
		{name: "another project", caller: "lead", project: "other", want: kernel.ErrForbidden},
		{name: "unknown project", caller: "admin", project: "ghost", want: kernel.ErrInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newSmartRestoreWorld(t)
			req := newPath
			if tc.adjust != nil {
				tc.adjust(&req)
			}
			ctx := smartCaller(t.Context(), tc.caller)
			_, err := w.module(t).SmartRestore(ctx, tc.project, req)
			storekit.WantErr(t, err, tc.want)
			storekit.Same(t, "nothing planned", 0, len(w.plans))
			_, err = w.db.Archive().Execution(ctx, 1)
			storekit.WantErr(t, err, kernel.ErrNotFound)
		})
	}
	w := newSmartRestoreWorld(t)
	w.deps.ColdBlobs = nil
	_, err := w.module(t).SmartRestore(smartCaller(t.Context(), "admin"), "", newPath)
	storekit.WantErr(t, err, artapi.ErrColdTierUnavailable)
	// Authority comes before the cold tier: a caller who may not restore is
	// refused, not told the tier is down.
	_, err = w.module(t).SmartRestore(smartCaller(t.Context(), "dev"), "", newPath)
	storekit.WantErr(t, err, kernel.ErrForbidden)
	_, err = newSmartRestoreWorld(t).module(t).SmartRestore(t.Context(), "", newPath)
	storekit.WantErr(t, err, kernel.ErrUnauthenticated)
}

func TestUnitSmartRestoreAdmitsWithinProjectScope(t *testing.T) {
	w := newSmartRestoreWorld(t)
	ctx := smartCaller(t.Context(), "lead")
	w.units = teamUnit("team", "life-1")
	req := model.RestoreRequest{Type: model.RestorePackage, ManifestPaths: []string{"a-1.0-1.json"}, NewPath: "team-libs/restored"}
	execution := storekit.Get[model.ArchiveExecution](t)(w.module(t).SmartRestore(ctx, "team", req))
	storekit.Same(t, "planned once", 1, len(w.plans))
	storekit.Same(t, "plan", artapi.ArchiveRestorePlan{
		Target: artapi.ArchiveRestoreLocation{Repository: "team-libs", Prefix: "restored", Rule: "new"},
		Selection: artapi.ArchiveRestoreSelection{
			Manifests: req.ManifestPaths, Namespace: "archive-ns", Scope: artapi.ArchivedScope{ProjectKey: "team", Incarnation: "life-1"},
			WholeVersion: true, MaxFiles: retention.MaxSmartRestoreFiles,
		},
	}, w.plans[0])
	storekit.Same(t, "smart family in the project", [2]string{string(model.ArchiveSmartV2), "team"},
		[2]string{string(execution.PolicyFamily), execution.ProjectKey})
	var destination restore.Destination
	storekit.Must(t, json.Unmarshal(execution.Destination, &destination))
	storekit.Same(t, "pinned scope", restore.Destination{Configuration: "new", ScopeIncarnation: "life-1"}, destination)
	queued := storekit.Get[[]work.WorkStats](t)(w.db.WorkQueue().Stats(ctx))
	storekit.Same(t, "restore queued", 1, len(queued))

	for name, units := range map[string][]artapi.ArchiveRestoreUnit{
		"another project's repository": teamUnit("other", "life-1"),
		"a recreated project":          teamUnit("team", "life-0"),
		"a global repository":          teamUnit("", ""),
	} {
		t.Run(name, func(t *testing.T) {
			w.units = units
			_, err := w.module(t).SmartRestore(ctx, "team", req)
			storekit.WantErr(t, err, model.ErrInvalidRestore)
		})
	}
}

// TestUnitSmartRestoreOverLimitFailsTheRun follows the guide: a selection
// past 10,000 files is answered with a run that has already failed, with
// nothing planned or queued (#2231 D4).
func TestUnitSmartRestoreOverLimitFailsTheRun(t *testing.T) {
	w := newSmartRestoreWorld(t)
	ctx := smartCaller(t.Context(), "admin")
	w.planErr = artapi.ErrArchiveRestoreLimit
	req := model.RestoreRequest{Type: model.RestorePackage, ManifestPaths: []string{"a-1.0-1.json"}, ToOriginal: true, FallbackPath: "warm"}
	execution := storekit.Get[model.ArchiveExecution](t)(w.module(t).SmartRestore(ctx, "", req))
	storekit.Same(t, "failed at admission", model.ExecutionFailed, execution.State)
	storekit.Same(t, "finished", false, execution.Finished.IsZero())
	storekit.Same(t, "original with fallback", artapi.ArchiveRestorePlan{
		Original: true, Fallback: artapi.ArchiveRestoreLocation{Repository: "warm", Rule: "fallback"},
		Selection: artapi.ArchiveRestoreSelection{
			Manifests: req.ManifestPaths, Namespace: "archive-ns", WholeVersion: true, MaxFiles: retention.MaxSmartRestoreFiles,
		},
	}, w.plans[0])
	queued := storekit.Get[[]work.WorkStats](t)(w.db.WorkQueue().Stats(ctx))
	storekit.Same(t, "nothing queued", 0, len(queued))
	_, err := w.db.ArchiveRestore().Job(ctx, execution.ID)
	storekit.WantErr(t, err, kernel.ErrNotFound)

	// A legacy restore keeps refusing an over-limit selection.
	legacy := model.RestoreRequest{Type: model.RestorePackage, Items: []string{"origin/a.jar"}, AddNamespace: true, CentralPath: "warm"}
	_, err = w.module(t).LegacyRestore(ctx, legacy)
	storekit.WantErr(t, err, artapi.ErrArchiveRestoreLimit)
}

func TestUnitSearchArchivedPackagesPinsScope(t *testing.T) {
	w := newSmartRestoreWorld(t)
	_, err := w.module(t).SearchArchivedPackages(smartCaller(t.Context(), "admin"), "", artapi.ArchivedPackageQuery{})
	storekit.WantErr(t, err, kernel.ErrStore)
	var scopes []artapi.ArchivedScope
	w.deps.ArchivedPackages = func(_ context.Context, scope artapi.ArchivedScope, _ artapi.ArchivedPackageQuery) ([]artapi.ArchivedPackageVersion, error) {
		scopes = append(scopes, scope)
		return []artapi.ArchivedPackageVersion{{ManifestName: "a-1.0-1.json"}}, nil
	}
	m := w.module(t)
	got := storekit.Get[[]artapi.ArchivedPackageVersion](t)(m.SearchArchivedPackages(smartCaller(t.Context(), "lead"), "team", artapi.ArchivedPackageQuery{}))
	storekit.Same(t, "results", 1, len(got))
	_ = storekit.Get[[]artapi.ArchivedPackageVersion](t)(m.SearchArchivedPackages(smartCaller(t.Context(), "admin"), "", artapi.ArchivedPackageQuery{}))
	storekit.Same(t, "scopes", []artapi.ArchivedScope{{ProjectKey: "team", Incarnation: "life-1"}, {}}, scopes)
	for caller, project := range map[string]string{"lead": "", "reader": "team"} {
		_, err := m.SearchArchivedPackages(smartCaller(t.Context(), caller), project, artapi.ArchivedPackageQuery{})
		storekit.WantErr(t, err, kernel.ErrForbidden)
	}
	_, err = m.SearchArchivedPackages(t.Context(), "", artapi.ArchivedPackageQuery{})
	storekit.WantErr(t, err, kernel.ErrUnauthenticated)
}

// TestUnitSmartRestoreRefreshKeepsProjectLifetime checks the authority each
// restore unit rechecks: an administrator always, a project administrator
// only for a Smart restore of their project while it keeps its lifetime.
func TestUnitSmartRestoreRefreshKeepsProjectLifetime(t *testing.T) {
	w := newSmartRestoreWorld(t)
	m := w.module(t)
	ctx := t.Context()
	lead := kernel.CredentialReference{Name: "lead", Password: true}
	pinned := storekit.Get[[]byte](t)(json.Marshal(restore.Destination{Configuration: "new", ScopeIncarnation: "life-1"}))
	smart := model.ArchiveExecution{Kind: model.ExecutionRestore, PolicyFamily: model.ArchiveSmartV2, ProjectKey: "team", Destination: pinned}
	_ = storekit.Get[context.Context](t)(m.RefreshRestoreCaller(ctx, lead, smart))
	_ = storekit.Get[context.Context](t)(m.RefreshRestoreCaller(ctx, kernel.CredentialReference{Name: "admin", Password: true},
		model.ArchiveExecution{PolicyFamily: model.ArchiveRetentionV1}))
	for name, execution := range map[string]model.ArchiveExecution{
		"legacy":          {PolicyFamily: model.ArchiveRetentionV1, ProjectKey: "team"},
		"global smart":    {PolicyFamily: model.ArchiveSmartV2},
		"another project": {PolicyFamily: model.ArchiveSmartV2, ProjectKey: "other"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := m.RefreshRestoreCaller(ctx, lead, execution)
			storekit.WantErr(t, err, kernel.ErrForbidden)
		})
	}
	w.lifetime = "life-2"
	_, err := m.RefreshRestoreCaller(ctx, lead, smart)
	storekit.WantErr(t, err, kernel.ErrForbidden)
	smart.Destination = []byte("{")
	_, err = m.RefreshRestoreCaller(ctx, lead, smart)
	storekit.WantErr(t, err, kernel.ErrStore)
	_, err = m.RefreshRestoreCaller(ctx, kernel.CredentialReference{}, smart)
	storekit.WantErr(t, err, kernel.ErrBadCredentials)
}

// TestUnitSmartRestoreReplayConfirmsScopeAndReceipt covers the keyed replay's
// module checks: a signed-in guard, the scope check SmartRestore makes first,
// and a receipt that must name a Smart restore in the request's scope.
func TestUnitSmartRestoreReplayConfirmsScopeAndReceipt(t *testing.T) {
	w := newSmartRestoreWorld(t)
	m := w.module(t)
	lead := smartCaller(t.Context(), "lead")
	storekit.WantErr(t, m.GuardSmartRestoreReplay(t.Context()), kernel.ErrUnauthenticated)
	storekit.Must(t, m.GuardSmartRestoreReplay(lead))
	storekit.Must(t, m.AuthorizeSmartRestore(lead, "team"))
	storekit.WantErr(t, m.AuthorizeSmartRestore(lead, ""), kernel.ErrForbidden)
	storekit.WantErr(t, m.ConfirmSmartRestoreReplay(smartCaller(t.Context(), "dev"), "team", 1), kernel.ErrForbidden)

	w.units = teamUnit("team", "life-1")
	req := model.RestoreRequest{Type: model.RestorePackage, ManifestPaths: []string{"a-1.0-1.json"}, NewPath: "team-libs/restored"}
	execution := storekit.Get[model.ArchiveExecution](t)(m.SmartRestore(lead, "team", req))
	storekit.Must(t, m.ConfirmSmartRestoreReplay(lead, "team", execution.ID))
	storekit.WantErr(t, m.ConfirmSmartRestoreReplay(lead, "team", execution.ID+100), kernel.ErrNotFound)
	admin := smartCaller(t.Context(), "admin")
	storekit.WantErr(t, m.ConfirmSmartRestoreReplay(admin, "", execution.ID), kernel.ErrStore)
	archive := storekit.Get[model.ArchiveExecution](t)(w.db.Archive().CreateExecution(admin, model.ArchiveExecution{
		Kind: model.ExecutionArchive, PolicyFamily: model.ArchiveSmartV2, ProjectKey: "team",
	}))
	storekit.WantErr(t, m.ConfirmSmartRestoreReplay(lead, "team", archive.ID), kernel.ErrStore)
}
