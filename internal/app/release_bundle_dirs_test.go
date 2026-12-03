package app

import (
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// TestUnitReleaseBundleDirs: start creates the import directory, under
// data_dir by default, and the export directory; an import directory that
// cannot be created or listed, or an export directory that cannot be
// created, refuses start naming it, and OpenRuntime returns that refusal.
func TestUnitReleaseBundleDirs(t *testing.T) {
	cfg := testConfig(t)
	if err := releaseBundleDirs(cfg); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{filepath.Join(cfg.DataDir, "import"), filepath.Join(cfg.DataDir, "export", "release_bundles")} {
		if st, err := os.Stat(dir); err != nil || !st.IsDir() {
			t.Fatalf("%s: %v", dir, err)
		}
	}

	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg = testConfig(t)
	cfg.Distribution.ImportDir = filepath.Join(file, "import")
	if err := releaseBundleDirs(cfg); err == nil || !strings.Contains(err.Error(), "distribution.import_dir") {
		t.Fatalf("an import directory under a file: %v", err)
	}
	if _, err := OpenRuntime(t.Context(), cfg, slog.New(slog.DiscardHandler), RuntimeOptions{}); err == nil ||
		!strings.Contains(err.Error(), "distribution.import_dir") {
		t.Fatalf("OpenRuntime: %v", err)
	}

	cfg = testConfig(t)
	if err := os.WriteFile(filepath.Join(cfg.DataDir, "export"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := releaseBundleDirs(cfg); err == nil || !strings.Contains(err.Error(), "export directory") {
		t.Fatalf("an export directory under a file: %v", err)
	}

	if runtime.GOOS == "windows" || os.Getuid() == 0 {
		return
	}
	cfg = testConfig(t)
	cfg.Distribution.ImportDir = filepath.Join(t.TempDir(), "locked")
	if err := os.Mkdir(cfg.Distribution.ImportDir, 0o300); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(cfg.Distribution.ImportDir, 0o700) })
	if err := releaseBundleDirs(cfg); err == nil || !strings.Contains(err.Error(), "distribution.import_dir") ||
		!strings.Contains(err.Error(), "not readable") {
		t.Fatalf("an unreadable import directory: %v", err)
	}
}
