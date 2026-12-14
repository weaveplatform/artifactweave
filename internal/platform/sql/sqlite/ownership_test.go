package sqlite_test

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqlite"
)

func TestUnitSQLiteServerProcessLock(t *testing.T) {
	const childPath = "ARTIFACTWEAVE_TEST_SERVER_LOCK_PATH"
	if path := os.Getenv(childPath); path != "" {
		release, err := sqlite.LockServerFile(path)
		if os.Getenv("ARTIFACTWEAVE_TEST_SERVER_LOCK_BUSY") == "1" {
			if !errors.Is(err, sqlite.ErrServerOwned) {
				t.Fatalf("want ownership refusal, got %v", err)
			}
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		if err := release(); err != nil {
			t.Fatal(err)
		}
		return
	}

	probe := func(path, busy string) {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestUnitSQLiteServerProcessLock$")
		cmd.Env = append(os.Environ(), childPath+"="+path, "ARTIFACTWEAVE_TEST_SERVER_LOCK_BUSY="+busy)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("child lock probe: %v\n%s", err, out)
		}
	}

	dir := t.TempDir()
	path, alias := filepath.Join(dir, "db"), filepath.Join(dir, "alias")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(path, alias); err != nil {
		t.Fatal(err)
	}
	release, err := sqlite.LockServerFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// A connection must be able to write under ownership and close without
	// dropping it. POSIX process locks disappear on any close of the inode.
	db := openDB(t, path, sqlite.Options{})
	mustExec(t, db, "CREATE TABLE ownership_test (id INTEGER PRIMARY KEY)")
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	probe(alias, "1")
	probe(filepath.Join(dir, "other"), "0")
	if err := release(); err != nil {
		t.Fatal(err)
	}
	probe(alias, "0")
}

func TestUnitSQLiteServerFileErrors(t *testing.T) {
	if _, err := sqlite.LockServerFile(""); !errors.Is(err, sqlite.ErrPathRequired) {
		t.Fatalf("empty path: %v", err)
	}
	if _, err := sqlite.LockServerFile(filepath.Join(t.TempDir(), "absent", "db")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("absent parent: %v", err)
	}
}
