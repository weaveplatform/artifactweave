package peers_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/weaveplatform/artifactweave/internal/app"
	"github.com/weaveplatform/artifactweave/internal/app/config"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/test/peers"
)

// bundleDelete names the file a /delete control call removes.
type bundleDelete struct{ Repository, Path string }

// TestAccBundleItemsInstance is the production runtime with a private
// loopback control endpoint that calls artifacts/api.BundleItems, which no
// route serves until signing (RB-05) and distribution (DIST-03) do.
func TestAccBundleItemsInstance(t *testing.T) {
	peers.RunInstanceWith(t, func(ctx context.Context, cfg config.Config, log *slog.Logger, opts app.RuntimeOptions) error {
		rt, err := app.OpenRuntime(ctx, cfg, log, opts)
		if err != nil {
			return err
		}
		items := rt.Artifacts.API().BundleItems
		r := chi.NewRouter()
		r.Post("/put", func(w http.ResponseWriter, req *http.Request) {
			var p artifactsapi.BundlePut
			if err := json.NewDecoder(req.Body).Decode(&p); err != nil {
				http.Error(w, "invalid put", http.StatusBadRequest)
				return
			}
			if err := items.Put(req.Context(), p); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		})
		r.Post("/delete", func(w http.ResponseWriter, req *http.Request) {
			var d bundleDelete
			if err := json.NewDecoder(req.Body).Decode(&d); err != nil {
				http.Error(w, "invalid delete", http.StatusBadRequest)
				return
			}
			if err := items.Delete(req.Context(), d.Repository, d.Path); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		})
		control := httptest.NewServer(r)
		defer control.Close()
		// Discovery only: the calls use the private loopback API.
		if err := os.WriteFile(filepath.Join(cfg.DataDir, "bundle-control-url"), []byte(control.URL), 0o600); err != nil {
			_ = rt.Close(context.WithoutCancel(ctx))
			return err
		}
		return app.RunRuntime(ctx, cfg, rt)
	})
}

func bundleControl(t *testing.T, in *peers.Instance, path string, input any) {
	t.Helper()
	base, err := os.ReadFile(filepath.Join(in.DataDir, "bundle-control-url"))
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, string(base)+path, strings.NewReader(string(body)))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("bundle control %s on %s: %d", path, in.Name, resp.StatusCode)
	}
}

func TestAccBundleItemsFederatedSQLite(t *testing.T) {
	t.Parallel()
	testBundleItemsFederated(t, peers.SQLite)
}

func TestAccBundleItemsFederatedPostgres(t *testing.T) {
	t.Parallel()
	testBundleItemsFederated(t, peers.Postgres)
}

// testBundleItemsFederated: a bundle's file placed in a federated
// releasebundles repository on one member reaches the other as an ordinary
// local change, which a client there cannot delete; its removal reaches the
// other member too.
func testBundleItemsFederated(t *testing.T, driver peers.Driver) {
	c := peers.Start(t, peers.Options{Instances: 2, Driver: driver, InstanceTest: "TestAccBundleItemsInstance"})
	all := c.Instances
	a, b := all[0], all[1]
	pair(t, a, b)
	const key = "rb-fed"
	federate(t, all, key, "releasebundles")

	// The content is held on a, as a source repository's file.
	do(t, a, http.MethodPut, "/artifactory/api/repositories/src", `{"rclass":"local","packageType":"generic"}`, http.StatusOK)
	do(t, a, http.MethodPut, "/artifactory/src/a.bin", "bundle content", http.StatusCreated)
	status, body := a.Do(t, http.MethodGet, "/artifactory/api/storage/src/a.bin", "")
	var info struct {
		Checksums struct{ Sha256 string } `json:"checksums"`
	}
	if status != http.StatusOK || json.Unmarshal([]byte(body), &info) != nil || info.Checksums.Sha256 == "" {
		t.Fatalf("storage info of the source: %d %s", status, body)
	}

	// A client's deploy is refused on every member, with 7.x's 404: a
	// release bundles repository is not among its local repositories
	// (UploadServiceImpl.sendInvalidTargetRepositoryError, #2504).
	for _, in := range all {
		do(t, in, http.MethodPut, "/artifactory/"+key+"/client.bin", "client", http.StatusNotFound)
	}

	bundleControl(t, a, "/put", artifactsapi.BundlePut{
		Repository: key, Path: "app/1.0/a.bin", SHA256: info.Checksums.Sha256,
		Properties: map[string][]string{"release-bundle.name": {"app"}},
	})
	awaitFile(t, all, key+"/app/1.0/a.bin", "bundle content")
	eventually(t, b, "the bundle file's properties", func() (bool, string) {
		got := properties(t, b, key+"/app/1.0/a.bin")
		return len(got["release-bundle.name"]) == 1 && got["release-bundle.name"][0] == "app", ""
	})
	// What a member received is as refused to its clients as on the sender.
	do(t, b, http.MethodDelete, "/artifactory/"+key+"/app/1.0/a.bin", "", http.StatusForbidden)

	bundleControl(t, a, "/delete", bundleDelete{Repository: key, Path: "app/1.0/a.bin"})
	awaitFile(t, all, key+"/app/1.0/a.bin", "")
}
