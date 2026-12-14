package acceptance

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAccSQLiteServerOwnership(t *testing.T) {
	start := func(dsn string) *world {
		t.Helper()
		w := newWorld(t)
		w.env = []string{"ARTIFACTWEAVE_DATABASE_DRIVER=sqlite", "ARTIFACTWEAVE_DATABASE_DSN=" + dsn}
		if err := w.launchIn(t.TempDir()); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(w.stop)
		return w
	}
	ready := func(w *world) {
		t.Helper()
		if err := w.waitReady(); err != nil {
			t.Fatal(err)
		}
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "metadata#one.db")
	first := start(path)
	ready(first)
	alias := filepath.Join(dir, "alias.db")
	if err := os.Symlink(path, alias); err != nil {
		t.Fatal(err)
	}
	aliasDSN := "file:" + alias
	second := start(aliasDSN)
	state, err := second.waitForRefusal()
	if state == nil || state.ExitCode() != 1 {
		t.Fatalf("second server on alias: expected exit 1, got %v (%v)", state, err)
	}
	const refusal = "another artifactweave server owns this SQLite database. Stop that server or configure a different database.dsn"
	if !strings.Contains(second.stderr.String(), refusal) {
		t.Fatalf("second server missing ownership diagnostic: %s", second.stderr.String())
	}
	if err := first.get("/artifactory/api/v1/system/readiness"); err != nil || first.status != http.StatusOK {
		t.Fatalf("first server readiness: HTTP %d, error %v", first.status, err)
	}
	t.Log("alias refused with exit 1 and documented diagnostic; first server readiness HTTP 200")

	ready(start(filepath.Join(dir, "independent.db")))
	t.Log("independent file serves concurrently")
	if err := first.stopCleanly(); err != nil {
		t.Fatal(err)
	}
	ready(start(aliasDSN))
	t.Log("successor ready through alias after clean shutdown")

	ready(start(":memory:"))
	ready(start("file::memory:"))
	t.Log("two private in-memory servers ready concurrently")
}
