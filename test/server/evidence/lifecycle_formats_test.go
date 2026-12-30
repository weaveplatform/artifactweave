package evidence_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	"github.com/weaveplatform/artifactweave/internal/app/config"
	"github.com/weaveplatform/artifactweave/internal/artifacts"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/item"
	artmodel "github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/pkgindex"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/repos"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem"
	evidenceapi "github.com/weaveplatform/artifactweave/internal/evidence/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/repopath"
	"github.com/weaveplatform/artifactweave/internal/retention"
	retapi "github.com/weaveplatform/artifactweave/internal/retention/api"
	"github.com/weaveplatform/artifactweave/internal/retention/core/cleanup"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
	"github.com/weaveplatform/artifactweave/test/server/support"
	"github.com/weaveplatform/artifactweave/test/server/support/harness"
)

// evidenced posts evidence about the file at p of repoKey, which holds
// content, and returns its record.
func (w *lifeWorld) evidenced(repoKey, p, content string) evidenceapi.Evidence {
	w.t.Helper()
	id, _ := w.created("admin", repoKey+"/"+p, w.signed(content, ""))["id"].(string)
	if id == "" {
		w.t.Fatalf("the create about %s:%s returned no id", repoKey, p)
	}
	return w.record(id)
}

// gone fails unless the evidence e of a file a server operation removed
// went with it: no file, no record, and count entries in the trash can.
func (w *lifeWorld) gone(step string, e evidenceapi.Evidence, trashed int) {
	w.t.Helper()
	w.sync()
	w.noEvidence(step, e.Subject.Repository, e.Subject.Path)
	w.noRecord(step, e.ID)
	if n := w.trashedEvidence(e.Subject.Repository, e.Subject.Path); n != trashed {
		w.t.Errorf("%s: the trash can holds %d evidence files of %s, want %d", step, n, e.Subject.Path, trashed)
	}
}

// TestAccEvidenceLifecycleCleanupAndRegistry: the server's own removals
// and moves take evidence with the file, as a client's do: a cleanup
// policy's run, a registry client's delete of a manifest, the CRAN
// archive migration and a delete of a repository's root. The policy's run
// and the migration count the files they counted before, and no evidence
// (#2780, LIFE-01).
func TestAccEvidenceLifecycleCleanupAndRegistry(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newLifeWorld(t, st, func(c *harness.Config) { c.CranArchiveMoverEnabled = true })
		ctx := t.Context()

		func() {
			w.local("cleaned-local", repo.Generic)
			var held []evidenceapi.Evidence
			for _, name := range []string{"one.bin", "two.bin"} {
				p := "package/1/" + name
				w.put("cleaned-local/"+p, "real-"+name)
				it, err := st.Items().Get(ctx, "cleaned-local", false, p)
				if err != nil {
					t.Fatal(err)
				}
				version := pkgindex.Version{RepoKey: "cleaned-local", PackageType: repo.Generic, Package: "package", Version: "1"}
				if err := pkgindex.Link(ctx, st, version, it.ID, time.Now()); err != nil {
					t.Fatal(err)
				}
				held = append(held, w.evidenced("cleaned-local", p, "real-"+name))
			}
			// A newer version, so the policy keeps that one and removes
			// version 1.
			pkg, err := st.Packages().Find(ctx, "cleaned-local", "package")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := st.Packages().PutVersion(ctx, artmodel.PackageVersion{PackageID: pkg.ID, Version: "2"}); err != nil {
				t.Fatal(err)
			}

			access := accesstest.Over(t, st, accesstest.WithProjectRepositories(support.ProjectRepositories(st))).API()
			artStore, ok := st.(artifacts.Store)
			if !ok {
				t.Fatal("the composite store is not the artifacts module's")
			}
			retStore, ok := st.(retention.Store)
			if !ok {
				t.Fatal("the composite store is not the retention module's")
			}
			art, err := artifacts.New(artifacts.Deps{
				Store: artStore, Blobs: w.blobs, Access: access, Work: w.queue, Settings: config.Default().Artifacts(),
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(art.Close)
			module, err := retention.New(retention.Deps{
				Store: retStore, Access: access, Repositories: repos.NewProjectRepositoryLookup(artStore),
				PackageIndex: art.API().PackageIndex, ItemRemoval: art.API().ItemRemoval,
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := module.RegisterWork(w.queue); err != nil {
				t.Fatal(err)
			}
			principal, err := access.Authenticator.Basic(ctx, "admin", "pw")
			if err != nil {
				t.Fatal(err)
			}
			caller := kernel.WithPrincipal(ctx, principal)
			policies := module.Policies()
			if _, err := policies.Create(caller, "evidence-policy", model.CleanupPolicy{
				Key: "evidence-policy", DurationMinutes: 1,
				Criteria: model.CleanupCriteria{
					PackageTypes: []string{"generic"}, Repos: []string{"cleaned-local"}, IncludedPackages: []string{"**"},
					// A keep count turns the default ages off, as the
					// retention fixtures do.
					KeepLastNVersions: 1, IncludedProjects: []string{"default"},
				},
			}); err != nil {
				t.Fatal(err)
			}
			if err := policies.Enable(caller, "evidence-policy", true); err != nil {
				t.Fatal(err)
			}
			run, err := policies.ManualRun(caller, "evidence-policy", false)
			if err != nil {
				t.Fatal(err)
			}
			for range 50 {
				if run, err = st.Cleanup().Run(ctx, run.ID); err != nil {
					t.Fatal(err)
				}
				if run.Status.Terminal() {
					break
				}
				if _, err := w.queue.RunDue(ctx, cleanup.WorkKind); err != nil {
					t.Fatal(err)
				}
			}
			// Two files, as the run counted before evidence existed.
			if run.Status != retapi.RunCompleted || run.TotalItems != 2 || run.CleanedItems != 2 {
				t.Fatalf("the run ended %s with %d of %d items cleaned, want COMPLETED with 2 of 2",
					run.Status, run.CleanedItems, run.TotalItems)
			}
			for _, e := range held {
				if _, err := st.Items().Get(ctx, "cleaned-local", false, e.Subject.Path); err == nil {
					t.Errorf("the run left %s", e.Subject.Path)
				}
				w.gone("cleanup policy", e, 1)
			}
		}()

		func() {
			w.local("docker-local", repo.Docker)
			c, err := st.Repos().Get(ctx, "docker-local")
			if err != nil {
				t.Fatal(err)
			}
			// The layer the manifest lists, uploaded as a client leaves it.
			if _, err := (&item.Service{Store: st, Blobs: w.blobs, Formats: ecosystem.For}).Deploy(ctx, item.Deploy{
				Target: item.Target{Repo: c, Path: "app/_uploads/sha256__" + support.RegistryLayer[len("sha256:"):]},
				Body:   strings.NewReader("registry layer"),
			}); err != nil {
				t.Fatal(err)
			}
			manifest := support.RegistryManifest("v1")
			support.PushImage(t, st, w.blobs, c, "app", "v1", manifest)
			e := w.evidenced("docker-local", "app/v1/manifest.json", manifest)
			if len(w.evidenceFiles("docker-local", "app/v1/manifest.json")) != 1 {
				t.Fatal("the manifest has no evidence file")
			}
			w.act(http.MethodDelete, "/v2/docker-local/app/manifests/v1", "admin", http.StatusAccepted)
			if _, err := st.Items().Get(ctx, "docker-local", false, "app/v1/manifest.json"); err == nil {
				t.Fatal("the delete left the manifest")
			}
			w.gone("manifest delete", e, 1)
		}()

		func() {
			const (
				legacy   = "src/contrib/Archive/assertthat/0.2.1/assertthat_0.2.1.tar.gz"
				migrated = "src/contrib/Archive/assertthat/assertthat_0.2.1.tar.gz"
			)
			w.local("cran-local", repo.Cran)
			body := string(repopath.Read(t, "internal/artifacts/ecosystem/cran/testdata/assertthat_0.2.1.tar.gz"))
			w.put("cran-local/"+legacy, body)
			e := w.evidenced("cran-local", legacy, body)
			files := w.evidenceFiles("cran-local", legacy)

			report := w.act(http.MethodGet, "/artifactory/api/cran/cran-local/move-archives", "admin", http.StatusOK)
			// One file moved: its evidence is in no count.
			if !strings.Contains(report.Body.String(), `"moved":1`) {
				t.Fatalf("the migration reports %s, want one file moved", report.Body)
			}
			w.sync()
			w.wantRecord("archive migration", elsewhere(e, "cran-local", migrated))
			w.noRecord("archive migration", e.ID)
			w.noEvidence("archive migration", "cran-local", legacy)
			got := w.evidenceFiles("cran-local", migrated)
			if len(got) != 1 || got[e.Subject.SHA256+"/"+e.Name] != files[e.Subject.SHA256+"/"+e.Name] {
				t.Errorf("the migrated file's evidence is %v, want %v", got, files)
			}
			if n := w.trashedEvidence("cran-local", legacy); n != 0 {
				t.Errorf("the migration trashed %d evidence files", n)
			}
		}()

		func() {
			w.local("emptied-local", repo.Generic)
			var held []evidenceapi.Evidence
			for _, p := range []string{"top.jar", "deep/down/app.jar"} {
				w.put("emptied-local/"+p, "the build "+p)
				held = append(held, w.evidenced("emptied-local", p, "the build "+p))
			}
			w.act(http.MethodDelete, "/artifactory/emptied-local/", "admin", http.StatusNoContent)
			for _, e := range held {
				w.gone("root delete", e, 1)
			}
			// What a restore brings back is the file with its evidence.
			w.restore("emptied-local/deep", "")
			w.sync()
			w.wantRecord("root delete, restored", held[1])
			w.noRecord("root delete, restored", held[0].ID)
		}()
	})
}
