package terraform_test

import (
	"encoding/json"
	"log/slog"
	"maps"
	"slices"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/app/config"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/terraform/terraformtest"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
	"github.com/weaveplatform/artifactweave/test/server/support"
	"github.com/weaveplatform/artifactweave/test/server/support/harness"
)

// Two teams publish one provider version for different platforms: the
// virtual repository lists them all in the registry's versions and in the
// network mirror's document, and every one downloads (captured on JFrog
// 7.184.0).
func TestAccTerraformVirtualProviderPlatformUnion(t *testing.T) {
	for _, backend := range []string{"sqlite", "postgres"} {
		t.Run(backend, func(t *testing.T) {
			var mutate []func(*config.Config)
			if backend == "postgres" {
				dsn := sqltest.ScratchDSN(t, sqltest.PostgresDSN(t))
				mutate = append(mutate, func(c *config.Config) { c.Database = config.Database{Driver: "postgres", DSN: dsn} })
			}
			w := harness.NewRemoteWorld(t, mutate...)
			w.H = harness.Router(harness.Config{
				Store:         w.Runtime.Store,
				Blobs:         w.Runtime.Blobs,
				Auth:          w.Runtime.Auth,
				Tokens:        w.Runtime.Tokens,
				Keys:          support.TerraformBackendKeys(t),
				RemoteSources: w.Runtime.Artifacts.RemoteSources(),
				RemoteHTTP:    w.Runtime.Artifacts.RemoteHTTP(),
				Logger:        slog.New(slog.DiscardHandler),
			})
			key, err := terraformtest.NewKey()
			if err != nil {
				t.Fatal(err)
			}
			if err := w.Runtime.Store.Keys().CreateKeypair(t.Context(), api.Keypair{Name: "team-key", Type: api.KeypairGPG, PublicKey: key.Public}); err != nil {
				t.Fatal(err)
			}
			for _, c := range []repo.Config{
				{Key: "team-a", Class: repo.Local, PackageType: repo.Terraform, TerraformType: repo.TerraformProvider, PrimaryKeyPairRef: "team-key"},
				{Key: "team-b", Class: repo.Local, PackageType: repo.Terraform, TerraformType: repo.TerraformProvider, PrimaryKeyPairRef: "team-key"},
				{Key: "teams", Class: repo.Virtual, PackageType: repo.Terraform, Repositories: []string{"team-a", "team-b"}},
			} {
				if err := w.Runtime.Store.Repos().Create(t.Context(), *repo.Defaults(&c)); err != nil {
					t.Fatal(err)
				}
			}
			for member, platforms := range map[string][]string{
				"team-a": {"linux_amd64", "darwin_arm64"},
				"team-b": {"linux_amd64", "freebsd_amd64"},
			} {
				release := terraformtest.Release{Type: "pa", Version: "1.0.0", Platforms: platforms, Protocols: []string{"5.0"}}
				for name, body := range release.Files(key) {
					harness.WantStatus(t, w.Request("PUT", "/artifactory/"+member+"/acme/pa/1.0.0/"+name, "admin", string(body)), 201)
				}
			}
			want := []string{"darwin_arm64", "freebsd_amd64", "linux_amd64"}

			const registry = "/artifactory/api/terraform/v1/providers/teams-rt-ns-acme/pa/"
			list := w.Request("GET", registry+"versions", "admin", "")
			harness.WantStatus(t, list, 200)
			var versions struct {
				Versions []struct {
					Platforms []struct{ OS, Arch string }
				}
			}
			if err := json.Unmarshal(list.Body.Bytes(), &versions); err != nil {
				t.Fatal(err)
			}
			if len(versions.Versions) != 1 {
				t.Fatalf("one version expected: %s", list.Body)
			}
			var got []string
			for _, p := range versions.Versions[0].Platforms {
				got = append(got, p.OS+"_"+p.Arch)
				harness.WantStatus(t, w.Request("GET", registry+"1.0.0/download/"+p.OS+"/"+p.Arch, "admin", ""), 200)
			}
			slices.Sort(got)
			if !slices.Equal(got, want) {
				t.Errorf("registry platforms %v, want %v", got, want)
			}

			mirror := w.Request("GET", "/artifactory/api/terraform/teams/providers/registry.terraform.io/acme/pa/1.0.0.json", "admin", "")
			harness.WantStatus(t, mirror, 200)
			var doc struct {
				Archives map[string]struct{ URL string }
			}
			if err := json.Unmarshal(mirror.Body.Bytes(), &doc); err != nil {
				t.Fatal(err)
			}
			if got := slices.Sorted(maps.Keys(doc.Archives)); !slices.Equal(got, want) {
				t.Errorf("mirror platforms %v, want %v", got, want)
			}
			for _, a := range doc.Archives {
				harness.WantStatus(t, w.Request("GET", a.URL, "", ""), 200)
			}
		})
	}
}
