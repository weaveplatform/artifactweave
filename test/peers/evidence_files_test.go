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
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/weaveplatform/artifactweave/internal/app"
	"github.com/weaveplatform/artifactweave/internal/app/config"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/test/peers"
)

// evidenceDelete names the evidence file a /delete control call removes.
type evidenceDelete struct{ Repository, Path string }

// TestAccEvidenceFilesInstance is the production runtime with a private
// loopback control endpoint that calls artifacts/api.EvidenceFiles, which
// no route reaches until the evidence module stores files (EVD-01).
func TestAccEvidenceFilesInstance(t *testing.T) {
	peers.RunInstanceWith(t, func(ctx context.Context, cfg config.Config, log *slog.Logger, opts app.RuntimeOptions) error {
		rt, err := app.OpenRuntime(ctx, cfg, log, opts)
		if err != nil {
			return err
		}
		files := rt.Artifacts.API().EvidenceFiles
		r := chi.NewRouter()
		r.Post("/put", func(w http.ResponseWriter, req *http.Request) {
			var f artifactsapi.EvidenceFile
			if err := json.NewDecoder(req.Body).Decode(&f); err != nil {
				http.Error(w, "invalid put", http.StatusBadRequest)
				return
			}
			if err := files.Put(req.Context(), f); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		})
		r.Post("/delete", func(w http.ResponseWriter, req *http.Request) {
			var d evidenceDelete
			if err := json.NewDecoder(req.Body).Decode(&d); err != nil {
				http.Error(w, "invalid delete", http.StatusBadRequest)
				return
			}
			if err := files.Delete(req.Context(), d.Repository, d.Path); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		})
		control := httptest.NewServer(r)
		defer control.Close()
		// Discovery only: the calls use the private loopback API.
		if err := os.WriteFile(filepath.Join(cfg.DataDir, "evidence-control-url"), []byte(control.URL), 0o600); err != nil {
			_ = rt.Close(context.WithoutCancel(ctx))
			return err
		}
		return app.RunRuntime(ctx, cfg, rt)
	})
}

func evidenceControl(t *testing.T, in *peers.Instance, path string, input any) {
	t.Helper()
	base, err := os.ReadFile(filepath.Join(in.DataDir, "evidence-control-url"))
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
		t.Fatalf("evidence control %s on %s: %d", path, in.Name, resp.StatusCode)
	}
}

func TestAccEvidenceFilesFederatedSQLite(t *testing.T) {
	t.Parallel()
	testEvidenceFilesFederated(t, peers.SQLite)
}

func TestAccEvidenceFilesFederatedPostgres(t *testing.T) {
	t.Parallel()
	testEvidenceFilesFederated(t, peers.Postgres)
}

// testEvidenceFilesFederated: a local repository that holds an evidence
// file is made federated, and the full synchronisation gives the other
// member the file's bytes and properties beside the repository's ordinary
// file. From then on an evidence file the server stores or removes on one
// member reaches the other, where a client can change it no more than on
// the member that wrote it.
func testEvidenceFilesFederated(t *testing.T, driver peers.Driver) {
	c := peers.Start(t, peers.Options{Instances: 2, Driver: driver, InstanceTest: "TestAccEvidenceFilesInstance"})
	all := c.Instances
	a, b := all[0], all[1]
	pair(t, a, b)
	const (
		key    = "ev-fed"
		before = key + "/.evidence/aa/before.json"
		after  = key + "/.evidence/bb/after.json"
	)

	// The repository holds its evidence file before it has any member.
	do(t, a, http.MethodPut, "/artifactory/api/repositories/"+key, `{"rclass":"local","packageType":"generic"}`, http.StatusOK)
	do(t, a, http.MethodPut, "/artifactory/"+key+"/app/a.bin", "subject", http.StatusCreated)
	evidenceControl(t, a, "/put", artifactsapi.EvidenceFile{
		Repository: key, Path: ".evidence/aa/before.json", Content: []byte(`{"before":true}`),
		Properties: map[string][]string{"evidence.kind": {"test"}}, CreatedBy: "evidence",
	})
	time.Sleep(20 * time.Millisecond)
	do(t, a, http.MethodPost, "/artifactory/api/federation/migrate/"+key, "", http.StatusOK)
	do(t, a, http.MethodPost, "/artifactory/api/repositories/"+key, membersBody(all, key, nil), http.StatusOK)
	for _, in := range all {
		await(t, in, key, "every member", func(r federatedRepo) bool { return len(r.Members) == len(all) })
	}
	do(t, a, http.MethodPost, "/artifactory/api/federation/fullSync/"+key+"?mirror="+member(b, key), "", http.StatusOK)
	awaitFile(t, all, key+"/app/a.bin", "subject")
	awaitFile(t, all, before, `{"before":true}`)
	eventually(t, b, "the evidence file's properties", func() (bool, string) {
		got := properties(t, b, before)
		return len(got["evidence.kind"]) == 1 && got["evidence.kind"][0] == "test", ""
	})

	// What a member received is the server's there too.
	for _, in := range all {
		status, body := in.Do(t, http.MethodDelete, "/artifactory/"+before, "")
		if status != http.StatusForbidden || !strings.Contains(body, "The .evidence directory is read-only") {
			t.Fatalf("a client's delete of the evidence file on %s: %d %s", in.Name, status, body)
		}
		do(t, in, http.MethodPut, "/artifactory/"+key+"/.evidence/client.json", "client", http.StatusForbidden)
	}

	// A file stored once the repository is federated follows the stream,
	// and so does its removal.
	evidenceControl(t, a, "/put", artifactsapi.EvidenceFile{
		Repository: key, Path: ".evidence/bb/after.json", Content: []byte(`{"after":true}`), CreatedBy: "evidence",
	})
	awaitFile(t, all, after, `{"after":true}`)
	evidenceControl(t, a, "/delete", evidenceDelete{Repository: key, Path: ".evidence/bb/after.json"})
	awaitFile(t, all, after, "")
	if got, ok := file(t, b, before); !ok || got != `{"before":true}` {
		t.Fatalf("%s lost the first evidence file: %q", b.Name, got)
	}
}
