package app

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"path"
	"slices"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	artifactmodel "github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
)

const archiveAQLRoute = "/artifactory/api/retention/search"

func archiveSearchMatrix() []matrixRow {
	return []matrixRow{
		at("POST "+archiveAQLRoute, "text/plain:items.find({})", administrators, 200),
	}
}

func archiveSearchStatusRows() []statusCase {
	const query = "text/plain:items.find({})"
	return []statusCase{
		{"POST " + archiveAQLRoute, archiveAQLRoute, "admin", query, 200},
		{"POST " + archiveAQLRoute, archiveAQLRoute, "admin", "text/plain:builds.find({})", 400},
		{"POST " + archiveAQLRoute, archiveAQLRoute, "user", query, 403},
		{"POST " + archiveAQLRoute, archiveAQLRoute, "", query, 401},
	}
}

func TestAccArchivedDiscoveryOverStores(t *testing.T) {
	for _, backend := range []string{"sqlite", "postgres"} {
		t.Run(backend, func(t *testing.T) {
			testArchivedDiscovery(t, backend)
		})
	}
}

type archiveSearchDeniedCold struct{ blob.Store }

func (archiveSearchDeniedCold) Open(context.Context, string) (io.ReadSeekCloser, blob.Info, error) {
	panic("archive discovery attempted cold blob I/O")
}

func testArchivedDiscovery(t *testing.T, backend string) {
	const password = "archive-search-admin"
	cfg := testConfig(t)
	cfg.Bootstrap.AdminPassword = password
	if backend == "postgres" {
		cfg.Database.Driver = "postgres"
		cfg.Database.DSN = sqltest.ScratchDSN(t, sqltest.PostgresDSN(t))
	}
	rt := storekit.Get[*Runtime](t)(OpenRuntime(t.Context(), cfg, slog.New(slog.DiscardHandler), RuntimeOptions{}))
	t.Cleanup(func() { storekit.Must(t, rt.Close(context.Background())) })
	base := RouterConfig{Store: rt.Store, Blobs: rt.Blobs, Auth: rt.Auth, Access: rt.modules.access.API()}
	hot := NewRouter(base)
	base.ColdBlobs = archiveSearchDeniedCold{}
	offline := NewRouter(base)
	call := func(t *testing.T, r http.Handler, route, media, raw string, status int) []byte {
		t.Helper()
		headers := basic("admin", password)
		headers["Content-Type"] = media
		rec := do(t, r, http.MethodPost, route, headers, raw)
		wantStatus(t, rec, status)
		return rec.Body.Bytes()
	}
	const repository = "archive-search-source"
	clock := time.Now().UTC().Truncate(time.Millisecond).Add(-time.Hour)
	c := repo.Config{Key: repository, Class: repo.Local, PackageType: repo.Generic}
	storekit.Must(t, rt.Store.Repos().Create(t.Context(), *repo.Defaults(&c)))
	for _, file := range []string{"restored.bin", "hot-only.bin"} {
		_, err := rt.Store.Items().Put(t.Context(), artifactmodel.Item{RepoKey: repository, Name: "demo/" + file, Size: 10, Created: clock})
		storekit.Must(t, err)
	}
	for i, file := range []string{"archived-only.bin", "restored.bin", "old.bin"} {
		_, err := rt.Store.ArchivedItems().AddItem(t.Context(), artifactmodel.ArchivedItem{
			Namespace: "test-archive-ns", Item: artifactmodel.Item{RepoKey: repository, Name: "demo/" + file, Size: int64(i + 1), Created: clock},
			Properties: artifactmodel.Properties{"cohort": {"release"}}, Stats: artifactmodel.ItemStats{DownloadCount: int64(i + 1), LastDownloaded: clock},
			ArchivedAt: clock,
		})
		storekit.Must(t, err)
	}

	t.Run("items_snapshot_and_projection", func(t *testing.T) {
		const query = `items.find({"repo":"archive-search-source","path":"demo","@cohort":"release","stat.downloads":{"$gte":1}}).include("repo","path","name","@cohort","stat.downloads")`
		type itemPage struct {
			Rows []struct {
				Repo, Path, Name string
				Properties       []struct{ Key, Value string }
				Stats            []struct{ Downloads int }
			} `json:"results"`
			Range struct {
				Start int `json:"start_pos"`
				End   int `json:"end_pos"`
				Total int `json:"total"`
			}
		}
		for _, tc := range []struct {
			name, suffix string
			start        int
			names        []string
		}{
			{"all", "", 0, []string{"archived-only.bin", "restored.bin", "old.bin"}},
			{"first_page", ".offset(0).limit(2)", 0, []string{"archived-only.bin", "restored.bin"}},
			{"second_page", ".offset(2).limit(2)", 2, []string{"old.bin"}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				body := call(t, hot, archiveAQLRoute, "text/plain", query+tc.suffix, 200)
				if denied := call(t, offline, archiveAQLRoute, "text/plain", query+tc.suffix, 200); !bytes.Equal(body, denied) {
					t.Fatalf("archived query changed with denied cold I/O: %s / %s", body, denied)
				}
				var got itemPage
				storekit.Must(t, json.Unmarshal(body, &got))
				names := make([]string, 0, len(got.Rows))
				for i, row := range got.Rows {
					names = append(names, row.Name)
					if row.Repo != "test-archive-ns/"+repository || row.Path != "demo" ||
						path.Join(row.Repo, row.Path, row.Name) != "test-archive-ns/"+repository+"/demo/"+row.Name ||
						len(row.Stats) != 1 || row.Stats[0].Downloads != tc.start+i+1 ||
						len(row.Properties) != 1 || row.Properties[0].Key != "cohort" || row.Properties[0].Value != "release" {
						t.Fatalf("missing archived fields: %s", body)
					}
				}
				if !slices.Equal(names, tc.names) || got.Range.Start != tc.start || got.Range.Total != len(tc.names) || got.Range.End != tc.start+len(tc.names) {
					t.Fatalf("wrong archive page: %s", body)
				}
			})
		}
		call(t, hot, archiveAQLRoute, "text/plain", `builds.find({})`, 400)
	})
}
