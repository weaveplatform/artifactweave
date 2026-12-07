package app

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
)

// TestAccWorkersBeforeUploadOverStores runs BEFORE_UPLOAD and
// BEFORE_CREATE workers (HOOK-03) through the real server, engine and
// worker-host pool over SQLite and PostgreSQL. Filtered to wup-local, the
// upload worker refuses *.secret with 403 in the Artifactory envelope,
// warns on *.tmp with X-JFrog-Worker-Warning, moves *.move to wup-other
// with modifiedRepoPath and refuses when it is sent a credential header;
// a worker saved under the alias BEFORE_UPLOAD_REQUEST refuses *.alias
// with the number 2; the create worker refuses *.denied files and the folder blocked, which
// refuses a deploy, a checksum deploy, a folder, an explode holding such a
// file and a restore from the trash, each storing nothing.
func TestAccWorkersBeforeUploadOverStores(t *testing.T) {
	for _, backend := range []string{"sqlite", "postgres"} {
		t.Run(backend, func(t *testing.T) { testWorkersBeforeUploadOverStores(t, backend) })
	}
}

// uploadGuardSource is the BEFORE_UPLOAD worker the test saves.
const uploadGuardSource = `export default async (context, data) => {
	const p = data.metadata.repoPath.path;
	const leaked = Object.keys(data.headers).filter((h) => /^(authorization|cookie|x-jfrog-art-api)$/i.test(h));
	if (leaked.length > 0) {
		return { status: "UPLOAD_STOP", message: "leaked " + leaked.join(",") };
	}
	if (p.endsWith(".secret")) {
		return { status: "UPLOAD_STOP", message: "secret " + p + " by " + data.userContext.id };
	}
	if (p.endsWith(".tmp")) {
		return { status: "UPLOAD_WARN", message: "temporary " + data.artifactProperties.kind.value[0] };
	}
	if (p.endsWith(".move")) {
		return { status: "UPLOAD_PROCEED", modifiedRepoPath: { key: "wup-other", path: "moved/" + p } };
	}
	return { status: "UPLOAD_PROCEED" };
};`

// createGuardSource is the BEFORE_CREATE worker the test saves.
const createGuardSource = `export default async (context, data) => {
	const rp = data.itemInfo.repoPath;
	if (rp.path.endsWith(".denied") || (rp.isFolder && rp.path === "blocked")) {
		return { status: "STOP", message: "no " + rp.path };
	}
	return { status: "PROCEED" };
};`

func testWorkersBeforeUploadOverStores(t *testing.T, backend string) {
	const password = "workers-upload-admin"
	cfg := testConfig(t)
	cfg.Listen = "127.0.0.1:0"
	cfg.Bootstrap.AdminPassword = password
	if backend == "postgres" {
		cfg.Database.Driver = backend
		cfg.Database.DSN = sqltest.ScratchDSN(t, sqltest.PostgresDSN(t))
	}
	ctx, cancel := context.WithCancel(context.Background())
	ready := make(chan string, 1)
	done := make(chan error, 1)
	go func() { done <- run(ctx, cfg, slog.New(slog.DiscardHandler), ready) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	addr := "http://" + <-ready
	send := func(method, path string, body []byte, headers map[string]string) (*http.Response, string) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), method, addr+path, bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.SetBasicAuth("admin", password)
		if bytes.HasPrefix(body, []byte("{")) {
			req.Header.Set("Content-Type", "application/json")
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		b, _ := io.ReadAll(resp.Body)
		return resp, strings.TrimSpace(string(b))
	}
	must := func(want int, method, path, body string, headers map[string]string) (*http.Response, string) {
		t.Helper()
		resp, out := send(method, path, []byte(body), headers)
		if resp.StatusCode != want {
			t.Fatalf("%s %s: %d %s, want %d", method, path, resp.StatusCode, out, want)
		}
		return resp, out
	}
	refused := func(method, path, body string, headers map[string]string, message string) {
		t.Helper()
		_, out := must(403, method, path, body, headers)
		if want := `{"errors":[{"message":"` + message + `","status":403}]}`; out != want {
			t.Fatalf("%s %s: %s, want %s", method, path, out, want)
		}
		must(404, http.MethodGet, "/artifactory/api/storage/"+strings.TrimPrefix(path, "/artifactory/"), "", nil)
	}

	for _, key := range []string{"wup-local", "wup-other"} {
		must(200, http.MethodPut, "/artifactory/api/repositories/"+key, `{"rclass":"local","packageType":"generic"}`, nil)
	}
	held := "held content"
	must(201, http.MethodPut, "/artifactory/wup-other/held.txt", held, nil)
	must(201, http.MethodPut, "/artifactory/wup-other/r/x.txt", "restore me", nil)
	for key, def := range map[string]map[string]any{
		"upguard":     {"action": "BEFORE_UPLOAD", "sourceCode": uploadGuardSource},
		"createguard": {"action": "BEFORE_CREATE", "sourceCode": createGuardSource},
		// Saved under the alias, and answering with the number 2: it
		// refuses as a BEFORE_UPLOAD worker returning UPLOAD_STOP does.
		"aliasguard": {"action": "BEFORE_UPLOAD_REQUEST", "sourceCode": `export default async (context, data) =>
			data.metadata.repoPath.path.endsWith(".alias") ? { status: 2, message: "alias stop" } : { status: 1 };`},
	} {
		def["key"], def["enabled"] = key, true
		def["filterCriteria"] = map[string]any{"artifactFilterCriteria": map[string]any{"repoKeys": []string{"wup-local"}}}
		b, _ := json.Marshal(def)
		must(201, http.MethodPost, "/worker/api/v1/workers", string(b), nil)
	}

	// BEFORE_UPLOAD: refused without credentials in its headers, warned
	// with the matrix parameters it was sent, and moved.
	refused(http.MethodPut, "/artifactory/wup-local/a.secret", "a", map[string]string{"Cookie": "c=1"},
		"secret a.secret by admin")
	resp, _ := must(201, http.MethodPut, "/artifactory/wup-local/b.tmp;kind=scratch", "b", nil)
	if got := resp.Header.Get("X-JFrog-Worker-Warning"); got != "temporary scratch" {
		t.Fatalf("warning %q", got)
	}
	must(201, http.MethodPut, "/artifactory/wup-local/c.move", "c", nil)
	must(404, http.MethodGet, "/artifactory/wup-local/c.move", "", nil)
	if _, out := must(200, http.MethodGet, "/artifactory/wup-other/moved/c.move", "", nil); out != "c" {
		t.Fatalf("moved %q", out)
	}
	refused(http.MethodPut, "/artifactory/wup-local/g.alias", "g", nil, "alias stop")
	// Outside the filter nothing is asked.
	must(201, http.MethodPut, "/artifactory/wup-other/a.secret", "a", nil)

	// BEFORE_CREATE: a deploy, a checksum deploy, a folder and an explode.
	refused(http.MethodPut, "/artifactory/wup-local/d.denied", "d", nil, "no d.denied")
	h := sha256.Sum256([]byte(held))
	refused(http.MethodPut, "/artifactory/wup-local/e.denied", "", map[string]string{
		"X-Checksum-Deploy": "true", "X-Checksum-Sha256": hex.EncodeToString(h[:]),
	}, "no e.denied")
	refused(http.MethodPut, "/artifactory/wup-local/blocked/", "", nil, "no blocked")
	var zbuf bytes.Buffer
	zw := zip.NewWriter(&zbuf)
	for _, name := range []string{"ok.txt", "f.denied"} {
		f, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.WriteString(f, name)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if resp, out := send(http.MethodPut, "/artifactory/wup-local/arc/x.zip", zbuf.Bytes(),
		map[string]string{"X-Explode-Archive": "true"}); resp.StatusCode != 403 || !strings.Contains(out, "no arc/f.denied") {
		t.Fatalf("explode: %d %s", resp.StatusCode, out)
	}
	must(404, http.MethodGet, "/artifactory/wup-local/arc/ok.txt", "", nil)

	// A restore from the trash into wup-local asks BEFORE_CREATE there,
	// and a refusal leaves the item in the trash.
	must(204, http.MethodDelete, "/artifactory/wup-other/r", "", nil)
	if resp, out := send(http.MethodPost, "/artifactory/api/trash/restore/wup-other/r?to=wup-local/r.denied", nil, nil); resp.StatusCode != 403 ||
		!strings.Contains(out, "no r.denied") {
		t.Fatalf("restore: %d %s", resp.StatusCode, out)
	}
	must(404, http.MethodGet, "/artifactory/api/storage/wup-local/r.denied", "", nil)
	must(200, http.MethodGet, "/artifactory/api/storage/auto-trashcan/wup-other/r/x.txt", "", nil)
}
