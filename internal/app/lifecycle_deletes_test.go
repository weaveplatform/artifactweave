package app

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"testing"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	configapi "github.com/weaveplatform/artifactweave/internal/configuration/api"
	"github.com/weaveplatform/artifactweave/internal/federation/core/federated"
	fedmodel "github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/instance"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/port"
)

const (
	bundleV2Delete      = "DELETE " + bundleV2Records + "/{name}/{version}"
	bundleV2Restore     = "POST " + bundleV2Records + "/{name}/{version}/restore"
	bundleV2Deleted     = "GET " + bundleV2Records + "/deleted"
	bundleV2DeletedPath = bundleV2Records + "/deleted"
)

// lifecycleDeleteStatusRows: the delete, the deleted list and the restore
// (RB-06). The fixture stores no release bundle v2 version, so the
// administrator's delete is the 404 of a version that is not recorded and
// the restore the 404 of nothing to restore. Delete, and Create for a
// restore, are asked before anything is looked up, so the user is refused
// for any name. The deleted list needs a user and narrows to what that user
// may read, so it refuses nobody who is signed in; a parameter's form is
// checked before that.
func lifecycleDeleteStatusRows() []statusCase {
	const (
		record  = bundleV2Records + "/st-app/1.0.0"
		restore = record + "/restore"
	)
	return []statusCase{
		{bundleV2Delete, record, "admin", "", 404},
		{bundleV2Delete, record + "?async=false", "admin", "", 404},
		{bundleV2Delete, record + "?async=perhaps", "admin", "", 404},
		{bundleV2Delete, record, "user", "", 403},
		{bundleV2Delete, record, "", "", 401},
		{bundleV2Delete, record, "anonymous", "", 401},
		{bundleV2Deleted, bundleV2DeletedPath, "admin", "", 200},
		{bundleV2Deleted, bundleV2DeletedPath + "?order_by=size", "user", "", 400},
		{bundleV2Deleted, bundleV2DeletedPath + "?limit=0", "admin", "", 400},
		{bundleV2Deleted, bundleV2DeletedPath, "user", "", 200},
		{bundleV2Deleted, bundleV2DeletedPath, "", "", 401},
		{bundleV2Deleted, bundleV2DeletedPath, "anonymous", "", 401},
		{bundleV2Restore, restore, "admin", "", 404},
		{bundleV2Restore, restore, "user", "", 403},
		{bundleV2Restore, restore, "", "", 401},
		{bundleV2Restore, restore, "anonymous", "", 401},
	}
}

// lifecycleDeleteMatrixRows: a delete needs Delete on the bundle and a
// restore Read and Write, as a create does, in the release bundle section
// of the permissions, where no principal of the matrix holds anything, so
// the rule is the administrators' (lifecycleMatrixRows). The deleted list
// answers every signed-in caller with the entries that caller may read.
// TestAccBundleV2DeleteRights has the holders of each.
func lifecycleDeleteMatrixRows() []matrixRow {
	return []matrixRow{
		row(bundleV2Delete, bundleV2Records+"/m-{p}/1", "", administrators, http.StatusNotFound),
		row(bundleV2Deleted, bundleV2DeletedPath, "", signedIn, http.StatusOK),
		row(bundleV2Restore, bundleV2Records+"/m-{p}/1/restore", "", administrators, http.StatusNotFound),
	}
}

// TestAccBundleV2StoringRepositoryDeletedInApp: in an application built as
// serve builds it, deleting a storing repository through the artifacts
// module leaves no version and no deleted version of it. The artifacts
// module is built before the releases module and takes its lifecycles
// then, so this is the forwarding that modules.go sets afterwards; a
// forwarder that was never set does nothing.
func TestAccBundleV2StoringRepositoryDeletedInApp(t *testing.T) {
	for _, backend := range []string{"sqlite", "postgres"} {
		t.Run(backend, func(t *testing.T) {
			const password = "rb-v2-password"
			rt, h := releaseSigningRuntime(t, backend, password, slog.New(slog.DiscardHandler))
			ctx := t.Context()
			admin := basic("admin", password)
			adminJSON := map[string]string{"Authorization": admin["Authorization"], "Content-Type": "application/json"}
			wantStatus(t, do(t, h, http.MethodPut, "/artifactory/api/repositories/rb6-local", adminJSON,
				`{"rclass":"local","packageType":"generic"}`), http.StatusOK)
			wantStatus(t, do(t, h, http.MethodPut, "/artifactory/rb6-local/app/a.txt", admin, "alpha"), http.StatusCreated)
			for _, version := range []string{"0.9.0", "1.0.0"} {
				wantStatus(t, do(t, h, http.MethodPost, bundleV2CreatePath+"?async=false", adminJSON,
					`{"release_bundle_name":"app","release_bundle_version":"`+version+`","source_type":"artifacts",`+
						`"source":{"artifacts":[{"path":"rb6-local/app/a.txt"}]}}`), http.StatusCreated)
			}
			wantStatus(t, do(t, h, http.MethodDelete, bundleV2Records+"/app/0.9.0?async=false", admin, ""), http.StatusNoContent)
			live := model.VersionKey{Repository: model.DefaultRepository, Name: "app", Version: "1.0.0"}
			if _, err := rt.Store.Versions().Get(ctx, live); err != nil {
				t.Fatalf("the version before the repository is deleted: %v", err)
			}
			kept := func() (versions, deleted int) {
				t.Helper()
				_, versions, err := rt.Store.Versions().List(ctx, port.VersionQuery{
					Repository: model.DefaultRepository, Window: port.Window{Limit: 10},
				})
				if err != nil {
					t.Fatal(err)
				}
				_, deleted, err = rt.Store.DeletedVersions().List(ctx, model.DefaultRepository, "", false, port.Window{Limit: 10})
				if err != nil {
					t.Fatal(err)
				}
				return versions, deleted
			}
			if versions, deleted := kept(); versions != 1 || deleted != 1 {
				t.Fatalf("before the repository is deleted it has %d versions and %d deleted ones", versions, deleted)
			}

			unset := &lateRepositoryLifecycle{}
			if err := unset.ResetRepository(ctx, model.DefaultRepository); err != nil {
				t.Fatal(err)
			}
			if err := unset.RefreshRepository(ctx, model.DefaultRepository); err != nil {
				t.Fatal(err)
			}
			if versions, deleted := kept(); versions != 1 || deleted != 1 {
				t.Fatalf("a forwarder that was never set left %d versions and %d deleted ones", versions, deleted)
			}
			set := &lateRepositoryLifecycle{to: rt.modules.releases.RepositoryLifecycle()}
			if err := set.RefreshRepository(ctx, model.DefaultRepository); err != nil {
				t.Fatal(err)
			}
			if versions, deleted := kept(); versions != 1 || deleted != 1 {
				t.Fatalf("a refresh left %d versions and %d deleted ones", versions, deleted)
			}

			if _, found, err := rt.modules.artifacts.API().Repositories.Remove(ctx, model.DefaultRepository, "admin"); err != nil || !found {
				t.Fatalf("delete the storing repository: %v, %v", found, err)
			}
			if versions, deleted := kept(); versions != 0 || deleted != 0 {
				t.Fatalf("the deleted repository left %d versions and %d deleted ones", versions, deleted)
			}
			wantStatus(t, do(t, h, http.MethodGet, bundleV2StatusPath+"/app/1.0.0", admin, ""), http.StatusNotFound)
		})
	}
}

// TestAccBundleV2StoringRepositoryConfigApply: config apply, which runs
// without the modules, keeps the release bundles of a storing repository in
// step as the repositories API does: they take the project a descriptor
// gives the repository, and go, the deleted ones too, with a repository it
// deletes.
func TestAccBundleV2StoringRepositoryConfigApply(t *testing.T) {
	for _, backend := range []string{"sqlite", "postgres"} {
		t.Run(backend, func(t *testing.T) {
			const (
				password = "rb-v2-password"
				storing  = "alpha-release-bundles-v2"
			)
			rt, h := releaseSigningRuntime(t, backend, password, slog.New(slog.DiscardHandler))
			ctx := t.Context()
			admin := basic("admin", password)
			adminJSON := map[string]string{"Authorization": admin["Authorization"], "Content-Type": "application/json"}
			for _, project := range []string{"alpha", "beta"} {
				wantStatus(t, do(t, h, http.MethodPost, "/access/api/v1/projects", adminJSON,
					`{"project_key":"`+project+`","display_name":"`+project+`"}`), http.StatusCreated)
			}
			wantStatus(t, do(t, h, http.MethodPut, "/artifactory/api/repositories/rb6-local", adminJSON,
				`{"rclass":"local","packageType":"generic"}`), http.StatusOK)
			wantStatus(t, do(t, h, http.MethodPut, "/artifactory/rb6-local/app/a.txt", admin, "alpha"), http.StatusCreated)
			for _, version := range []string{"0.9.0", "1.0.0"} {
				wantStatus(t, do(t, h, http.MethodPost, bundleV2CreatePath+"?async=false&project=alpha", adminJSON,
					`{"release_bundle_name":"app","release_bundle_version":"`+version+`","source_type":"artifacts",`+
						`"source":{"artifacts":[{"path":"rb6-local/app/a.txt"}]}}`), http.StatusCreated)
			}
			wantStatus(t, do(t, h, http.MethodDelete, bundleV2Records+"/app/0.9.0?async=false&project=alpha", admin, ""), http.StatusNoContent)

			d := configurationOver(rt.Store, configapi.Settings{}, accessapi.Settings{}, func() int { return 0 }).Descriptor
			apply := func(entry string) {
				t.Helper()
				p, err := d.Parse([]byte("localRepositories:\n  "+storing+":"+entry+"\n"), os.LookupEnv)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := d.Apply(ctx, p, time.Now(), false); err != nil {
					t.Fatal(err)
				}
			}
			live := model.VersionKey{Repository: storing, Name: "app", Version: "1.0.0"}
			if v, err := rt.Store.Versions().Get(ctx, live); err != nil || v.ProjectKey != "alpha" {
				t.Fatalf("the version is in %q, %v; want alpha", v.ProjectKey, err)
			}
			apply("\n    projectKey: beta")
			if v, err := rt.Store.Versions().Get(ctx, live); err != nil || v.ProjectKey != "beta" {
				t.Fatalf("once its repository is given to beta the version is in %q, %v", v.ProjectKey, err)
			}
			if _, n, err := rt.Store.DeletedVersions().List(ctx, storing, "", false, port.Window{Limit: 10}); err != nil || n != 1 {
				t.Fatalf("before the repository is deleted it has %d deleted versions, %v; want 1", n, err)
			}
			apply(" null")
			if _, err := rt.Store.Versions().Get(ctx, live); !errors.Is(err, kernel.ErrNotFound) {
				t.Fatalf("the version after its repository is deleted: %v", err)
			}
			if _, n, err := rt.Store.DeletedVersions().List(ctx, storing, "", false, port.Window{Limit: 10}); err != nil || n != 0 {
				t.Fatalf("the deleted repository left %d deleted versions, %v", n, err)
			}
		})
	}
}

// TestAccBundleV2ProjectDeletedByPeer: a project another instance's change
// deletes leaves its storing repository without one, and the versions stored
// there follow it. The change is applied by the access module serve builds
// and by the one a router builds for itself, each with its own binding of
// the repositories.
func TestAccBundleV2ProjectDeletedByPeer(t *testing.T) {
	for _, backend := range []string{"sqlite", "postgres"} {
		t.Run(backend, func(t *testing.T) {
			const password = "rb-v2-password"
			rt, h := releaseSigningRuntime(t, backend, password, slog.New(slog.DiscardHandler))
			ctx := t.Context()
			admin := basic("admin", password)
			adminJSON := map[string]string{"Authorization": admin["Authorization"], "Content-Type": "application/json"}
			wantStatus(t, do(t, h, http.MethodPut, "/artifactory/api/repositories/rb8-local", adminJSON,
				`{"rclass":"local","packageType":"generic"}`), http.StatusOK)
			wantStatus(t, do(t, h, http.MethodPut, "/artifactory/rb8-local/app/a.txt", admin, "alpha"), http.StatusCreated)
			for project, applier := range map[string]accessapi.IdentityApplier{
				"alpha": rt.modules.access.API().IdentityApplier,
				"beta":  withAccess(RouterConfig{Store: rt.Store, Releases: rt.modules.releases}).Access.IdentityApplier,
			} {
				change := func(op accessapi.IdentityOperation, payload accessapi.IdentityPayload) {
					t.Helper()
					if err := applier.Apply(ctx, accessapi.IdentityApply{Origin: "jfrt@peer-a", Change: accessapi.IdentityChange{
						Entity: accessapi.IdentityProjects, Operation: op, Key: project, Payload: payload,
					}}); err != nil {
						t.Fatal(err)
					}
				}
				wantProject := func(step, want string) {
					t.Helper()
					v, err := rt.Store.Versions().Get(ctx, model.VersionKey{
						Repository: project + "-release-bundles-v2", Name: "app", Version: "1.0.0",
					})
					if err != nil || v.ProjectKey != want {
						t.Errorf("%s: %s the version is in %q, %v; want %q", project, step, v.ProjectKey, err, want)
					}
				}
				change(accessapi.IdentityUpsert, accessapi.IdentityPayload{
					Project: &accessapi.FederatedProject{Key: project, DisplayName: project},
				})
				wantStatus(t, do(t, h, http.MethodPost, bundleV2CreatePath+"?async=false&project="+project, adminJSON,
					`{"release_bundle_name":"app","release_bundle_version":"1.0.0","source_type":"artifacts",`+
						`"source":{"artifacts":[{"path":"rb8-local/app/a.txt"}]}}`), http.StatusCreated)
				wantProject("once created", project)
				change(accessapi.IdentityDelete, accessapi.IdentityPayload{})
				wantProject("once the project is deleted", "")
				c, err := rt.Store.Repos().Get(ctx, project+"-release-bundles-v2")
				if err != nil || c.ProjectKey != "" || len(c.Environments) != 0 {
					t.Errorf("%s: its storing repository is in project %q with %v, %v; want neither",
						project, c.ProjectKey, c.Environments, err)
				}
			}
		})
	}
}

// TestAccBundleV2StoringRepositoryFederated: a configuration a federation
// member sends gives a federated storing repository another project, and
// the versions stored here follow it. It is received by the federation
// module serve builds and by the one a router builds for itself, each with
// its own binding of the repositories.
func TestAccBundleV2StoringRepositoryFederated(t *testing.T) {
	for _, backend := range []string{"sqlite", "postgres"} {
		t.Run(backend, func(t *testing.T) {
			const (
				password = "rb-v2-password"
				storing  = "alpha-release-bundles-v2"
				self     = "https://self.example"
				member   = "https://member.example"
			)
			ctx := t.Context()
			cfg := testConfig(t)
			cfg.Bootstrap.AdminPassword, cfg.BaseURL = password, self
			if backend == "postgres" {
				cfg.Database.Driver = backend
				cfg.Database.DSN = sqltest.ScratchDSN(t, sqltest.PostgresDSN(t))
			}
			rt, err := OpenRuntime(ctx, cfg, slog.New(slog.DiscardHandler), RuntimeOptions{})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := rt.Close(context.Background()); err != nil {
					t.Error(err)
				}
			})
			routing := RouterConfig{
				Store: rt.Store, Blobs: rt.Blobs, Auth: rt.Auth, Tokens: rt.Tokens, BaseURL: self,
				Access: rt.modules.access.API(), Releases: rt.modules.releases, OnClose: t.Cleanup,
			}
			h := NewRouter(routing)
			admin := basic("admin", password)
			adminJSON := map[string]string{"Authorization": admin["Authorization"], "Content-Type": "application/json"}
			for _, project := range []string{"alpha", "beta"} {
				wantStatus(t, do(t, h, http.MethodPost, "/access/api/v1/projects", adminJSON,
					`{"project_key":"`+project+`","display_name":"`+project+`"}`), http.StatusCreated)
			}
			for key, body := range map[string]string{
				"rb7-local": `{"rclass":"local","packageType":"generic"}`,
				storing:     `{"rclass":"federated","packageType":"releasebundles","projectKey":"alpha"}`,
			} {
				wantStatus(t, do(t, h, http.MethodPut, "/artifactory/api/repositories/"+key, adminJSON, body), http.StatusOK)
			}
			wantStatus(t, do(t, h, http.MethodPut, "/artifactory/rb7-local/app/a.txt", admin, "alpha"), http.StatusCreated)
			wantStatus(t, do(t, h, http.MethodPost, bundleV2CreatePath+"?async=false&project=alpha", adminJSON,
				`{"release_bundle_name":"app","release_bundle_version":"1.0.0","source_type":"artifacts",`+
					`"source":{"artifacts":[{"path":"rb7-local/app/a.txt"}]}}`), http.StatusCreated)

			sender := fedmodel.Peer{
				InstanceID: "jfrt@00000000-0000-4000-8000-0000000000d1", BaseURL: member, PublicKey: make([]byte, 32),
				ProtocolVersion: instance.ProtocolVersion, Status: fedmodel.PeerOnline, LastSeen: time.Now(),
				UseCases: []fedmodel.UseCase{fedmodel.UseFederatedRepo},
			}
			if err := rt.Store.Peers().Put(ctx, sender); err != nil {
				t.Fatal(err)
			}
			wantProject := func(step, project string) {
				t.Helper()
				v, err := rt.Store.Versions().Get(ctx, model.VersionKey{Repository: storing, Name: "app", Version: "1.0.0"})
				if err != nil || v.ProjectKey != project {
					t.Fatalf("%s the version is in %q, %v; want %s", step, v.ProjectKey, err, project)
				}
			}
			wantProject("once created", "alpha")
			for i, c := range []struct {
				name, project string
				module        interface {
					Receiver() (federated.Receiver, error)
				}
			}{
				{"received by the runtime's module,", "beta", rt.modules.federation},
				{"received by the router's own module,", "alpha", withFederation(routing).Federation},
			} {
				receiver, err := c.module.Receiver()
				if err != nil {
					t.Fatal(err)
				}
				if _, err := receiver.Apply(ctx, sender, storing, map[string]any{
					"key": storing, "rclass": "federated", "packageType": "releasebundles", "projectKey": c.project,
					"members": []any{
						map[string]any{"url": self + "/artifactory/" + storing, "enabled": true},
						map[string]any{"url": member + "/artifactory/" + storing, "enabled": true},
					},
				}, fedmodel.ConfigStamp{Counter: int64(i + 100), Origin: sender.InstanceID}, false); err != nil {
					t.Fatalf("%s %v", c.name, err)
				}
				wantProject(c.name, c.project)
			}
		})
	}
}
