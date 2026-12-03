package peers_test

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/test/peers"
)

func TestAccReleaseBundleExportImportSQLite(t *testing.T) {
	t.Parallel()
	testReleaseBundleExportImport(t, peers.SQLite)
}

func TestAccReleaseBundleExportImportPostgres(t *testing.T) {
	t.Parallel()
	testReleaseBundleExportImport(t, peers.Postgres)
}

// statusField is body's "status" field.
func statusField(t *testing.T, body string) string {
	t.Helper()
	var s struct {
		Status string `json:"status"`
	}
	if err := json.Unmarshal([]byte(body), &s); err != nil {
		t.Fatalf("status %s: %v", body, err)
	}
	return s.Status
}

// awaitStatus polls path on in until its status reads want.
func awaitStatus(t *testing.T, in *peers.Instance, path, want string) {
	t.Helper()
	deadline := time.Now().Add(time.Minute)
	for {
		got := statusField(t, expect(t, in, http.MethodGet, path, "", http.StatusOK))
		if got == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s on %s reads %s, want %s", path, in.Name, got, want)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// testReleaseBundleExportImport carries signed versions between two
// instances that are not paired and have no network path to each other
// (RB-07, #2098; decision 0023, "Export and import"). The source exports
// a version: its status moves to COMPLETED and the archive lands in
// <data_dir>/export/release_bundles. Copied into the other instance's
// <data_dir>/import, which trusts the signing key, it imports through the
// Distribution import with 200: the artifacts read at their target paths
// and the version is listed as a target COMPLETE. A second version goes
// through the Artifactory import by file name, 202 then COMPLETED, and its
// file is gone from the import directory.
func testReleaseBundleExportImport(t *testing.T, driver peers.Driver) {
	c := peers.Start(t, peers.Options{Instances: 2, Driver: driver})
	src, dst := c.Instances[0], c.Instances[1]

	do(t, src, http.MethodPut, "/artifactory/api/repositories/libs", `{"rclass":"local","packageType":"generic"}`, http.StatusOK)
	do(t, dst, http.MethodPut, "/artifactory/api/repositories/prod", `{"rclass":"local","packageType":"generic"}`, http.StatusOK)
	for _, f := range []string{"a.bin", "b.bin"} {
		do(t, src, http.MethodPut, "/artifactory/libs/"+f, f+" from the source", http.StatusCreated)
	}
	key := newSigningKey(t, "export secret")
	do(t, src, http.MethodPost, pgpKeys, uploadBody(t, "export", key, nil), http.StatusOK)
	body, err := json.Marshal(map[string]string{"alias": "export", "public_key": key.public})
	if err != nil {
		t.Fatal(err)
	}
	do(t, dst, http.MethodPost, trustedKeys, string(body), http.StatusCreated)

	export := func(version string) string {
		t.Helper()
		create := `{"name":"app","version":"` + version + `","sign_immediately":true,` +
			`"spec":{"queries":[{"aql":"items.find({\"repo\":\"libs\",\"name\":{\"$match\":\"*.bin\"}})",` +
			`"mappings":[{"input":"libs/(.*)","output":"prod/` + version + `/$1"}]}]}}`
		// The key was uploaded with its passphrase, which signs.
		do(t, src, http.MethodPost, "/distribution/api/v1/release_bundle", create, http.StatusCreated)
		path := "/distribution/api/v1/export/release_bundle/app/" + version
		do(t, src, http.MethodPost, path, "", http.StatusAccepted)
		awaitStatus(t, src, path+"/status", "COMPLETED")
		name := "app-" + version + ".zip"
		raw, err := os.ReadFile(filepath.Join(src.DataDir, "export", "release_bundles", name))
		if err != nil {
			t.Fatal(err)
		}
		// Carried across the air gap.
		if err := os.WriteFile(filepath.Join(dst.DataDir, "import", name), raw, 0o600); err != nil {
			t.Fatal(err)
		}
		return name
	}

	name := export("1")
	if got := expect(t, dst, http.MethodPost, "/distribution/api/release/import?file_name="+name, "", http.StatusOK); !strings.Contains(got, "was imported") {
		t.Fatalf("import: %s", got)
	}
	for _, f := range []string{"a.bin", "b.bin"} {
		if got := expect(t, dst, http.MethodGet, "/artifactory/prod/1/"+f, "", http.StatusOK); got != f+" from the source" {
			t.Fatalf("imported %s = %q", f, got)
		}
	}
	if got := expect(t, dst, http.MethodGet, "/artifactory/api/release/bundles?type=target", "", http.StatusOK); !strings.Contains(got, `"status":"COMPLETE","version":"1"`) {
		t.Fatalf("target versions: %s", got)
	}

	name = export("2")
	do(t, dst, http.MethodPost, "/artifactory/api/release/import?file_name="+name, "{}", http.StatusAccepted)
	awaitStatus(t, dst, "/artifactory/api/release/import/app/2/status", "COMPLETED")
	if got := expect(t, dst, http.MethodGet, "/artifactory/prod/2/a.bin", "", http.StatusOK); got != "a.bin from the source" {
		t.Fatalf("imported 2/a.bin = %q", got)
	}
	if _, err := os.Stat(filepath.Join(dst.DataDir, "import", name)); !os.IsNotExist(err) {
		t.Fatalf("the imported archive stayed: %v", err)
	}
}
