package debian

import (
	"context"
	"crypto/md5" //nolint:gosec // Debian Packages wire checksum.
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/format"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
)

// TestUnitDebugPackageIndexedOnlyWithDdebSupported (#1373): a .ddeb written
// to a local or federated repository is admitted whatever ddebSupported
// says. With the setting unset or false it is stored as any other file: its
// content is not read, it gets no deb.name or deb.version, joins no package
// version and is left out of Packages, by the deploy and by a reindex. With
// it on it is indexed as a .deb is. The .deb beside it is indexed either
// way, and each deploy queues the rebuild.
func TestUnitDebugPackageIndexedOnlyWithDdebSupported(t *testing.T) {
	const (
		debPath  = "pool/main/h/hello/hello_1.0-1_amd64.deb"
		ddebPath = "pool/main/h/hello/hello-dbgsym_1.0-1_amd64.ddeb"
	)
	off, on := false, true
	for _, class := range []repo.Class{repo.Local, repo.Federated} {
		for _, tc := range []struct {
			name    string
			setting *bool
			indexed bool
		}{
			{"unset", nil, false},
			{"false", &off, false},
			{"true", &on, true},
		} {
			t.Run(string(class)+" "+tc.name, func(t *testing.T) {
				ctx := t.Context()
				h := Handler{}
				c := *repo.Defaults(&repo.Config{
					Key: "deb", Class: class, PackageType: repo.Debian, DdebSupported: tc.setting,
				})
				st := inmem.New()
				if err := st.Repos().Create(ctx, c); err != nil {
					t.Fatal(err)
				}
				blobs := digestBlobs{}
				queued := 0
				generated := map[string][]byte{}
				env := format.Env{
					Store: st, Blobs: blobs,
					Now: func() time.Time { return time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC) },
					Enqueue: func(context.Context, string, string, []byte) error {
						queued++
						return nil
					},
					Derive: func(_ context.Context, d format.Derived) (model.Item, error) {
						body, err := io.ReadAll(d.Body)
						generated[d.Path] = body
						return model.Item{}, err
					},
					Underive: func(context.Context, repo.Config, bool, string) error { return nil },
				}
				coords := model.Properties{
					PropDistribution: {"stable"}, PropComponent: {"main"}, PropArchitecture: {"amd64"},
				}
				deploy := func(path string, body []byte) model.Item {
					t.Helper()
					w := format.Write{
						Op: format.OpDeploy, Path: path, Properties: coords,
						Checksums: kernel.Checksums{
							SHA256: blobs.add(body),
							MD5:    fmt.Sprintf("%x", md5.Sum(body)), //nolint:gosec // as above
						},
					}
					in, err := h.Inspect(ctx, env, c, w)
					if err != nil {
						t.Fatalf("inspect %s: %v", path, err)
					}
					if _, err := h.Admit(ctx, format.Env{Store: st, Blobs: blobs, Inspection: in}, c, w); err != nil {
						t.Fatalf("admit %s: %v", path, err)
					}
					it, err := st.Items().Put(ctx, model.Item{
						RepoKey: c.Key, Name: path, Size: int64(len(body)), Actual: w.Checksums,
					})
					if err != nil {
						t.Fatal(err)
					}
					if err := st.Items().SetProperties(ctx, it.ID, coords, time.Time{}); err != nil {
						t.Fatal(err)
					}
					if err := h.Deployed(ctx, format.Env{
						Store: st, Blobs: blobs, Inspection: in, Enqueue: env.Enqueue,
					}, c, it); err != nil {
						t.Fatalf("deployed %s: %v", path, err)
					}
					return it
				}
				deb := deploy(debPath, fixture(t, validControl))
				ddeb := deploy(ddebPath, fixture(t,
					strings.Replace(validControl, "Package: hello\n", "Package: hello-dbgsym\n", 1)))
				if queued != 2 {
					t.Errorf("queued %d rebuilds, want 2", queued)
				}
				check := func(stage string) {
					t.Helper()
					for _, it := range []model.Item{deb, ddeb} {
						props, err := st.Items().Properties(ctx, it.ID)
						if err != nil {
							t.Fatal(err)
						}
						if want := it.ID == deb.ID || tc.indexed; (len(props[PropName]) == 1) != want {
							t.Errorf("%s: %s has deb.name %q, want it %v", stage, it.Name, props[PropName], want)
						}
					}
					packages, _, err := st.Packages().List(ctx, c.Key, kernel.Page{})
					if err != nil {
						t.Fatal(err)
					}
					var names []string
					for _, p := range packages {
						names = append(names, p.Name)
					}
					want := []string{"hello"}
					if tc.indexed {
						want = []string{"hello", "hello-dbgsym"}
					}
					slices.Sort(names)
					if !slices.Equal(names, want) {
						t.Errorf("%s: package index holds %q, want %q", stage, names, want)
					}
					clear(generated)
					if err := h.Work(ctx, env, work.WorkItem{Kind: KindIndex, Key: c.Key}); err != nil {
						t.Fatal(err)
					}
					index := string(generated["dists/stable/main/binary-amd64/Packages"])
					if !strings.Contains(index, "Filename: "+debPath) {
						t.Errorf("%s: Packages leaves out the .deb: %s", stage, index)
					}
					if strings.Contains(index, "Filename: "+ddebPath) != tc.indexed {
						t.Errorf("%s: Packages lists the .ddeb %v, want %v: %s",
							stage, !tc.indexed, tc.indexed, index)
					}
				}
				check("deploy")
				if err := h.Reindex(ctx, env, c); err != nil {
					t.Fatal(err)
				}
				check("reindex")
			})
		}
	}
}

// TestUnitDebugPackageWithoutDdebSupportedIsAnOrdinaryFile (#1373): without
// ddebSupported a .ddeb takes none of a package's checks, so a path apt
// could not list, coordinates that do not match and a write with no content
// digest are all admitted, where they once answered 400 "Debian debug
// packages are disabled". With the setting on the same writes are checked.
func TestUnitDebugPackageWithoutDdebSupportedIsAnOrdinaryFile(t *testing.T) {
	on := true
	for _, w := range []format.Write{
		{Op: format.OpDeploy, Path: "pool/alpha.ddeb"},
		{Op: format.OpDeploy, Path: "../alpha.ddeb"},
		{Op: format.OpDeploy, Path: "pool/alpha.ddeb", Properties: model.Properties{PropDistribution: {"stable"}}},
	} {
		for _, class := range []repo.Class{repo.Local, repo.Federated} {
			c := *repo.Defaults(&repo.Config{Key: "deb", Class: class, PackageType: repo.Debian})
			if in, err := (Handler{}).Inspect(t.Context(), format.Env{}, c, w); err != nil ||
				in.(inspection).sha != "" {
				t.Errorf("%s %s: inspect read the file: %v %v", class, w.Path, in, err)
			}
			if _, err := (Handler{}).Admit(t.Context(), format.Env{}, c, w); err != nil {
				t.Errorf("%s %s: admit answered %v, want the file stored", class, w.Path, err)
			}
			c.DdebSupported = &on
			if _, err := (Handler{}).Admit(t.Context(), format.Env{}, c, w); err == nil {
				t.Errorf("%s %s: admit with ddebSupported on took it unchecked", class, w.Path)
			}
		}
	}
}
