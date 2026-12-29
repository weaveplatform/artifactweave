package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/app/config"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/repopath"
)

// TestUnitEvidenceTrustRootStart checks that evidence.trusted_root_file is
// read at start and that a file the operator named but that cannot serve
// stops the start, with an error naming the key and the line. Starting
// without the roots would store every certificate-signed bundle as
// unverified, which looks like a fault of the uploads.
func TestUnitEvidenceTrustRootStart(t *testing.T) {
	// Sigstore's public root, on one line as a file of several roots has it.
	var oneLine bytes.Buffer
	if err := json.Compact(&oneLine, repopath.Read(t, "internal/evidence/core/attest/testdata/public-good.json")); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	write := func(name string, content []byte) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, content, 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	withFile := func(path string) config.Config {
		cfg := testConfig(t)
		cfg.Evidence.TrustedRootFile = path
		return cfg
	}

	t.Run("unset", func(t *testing.T) {
		roots, err := loadEvidenceRoots(testConfig(t))
		if roots != nil || err != nil {
			t.Fatalf("loadEvidenceRoots = %v, %v; want no roots and no error", roots, err)
		}
	})
	t.Run("valid", func(t *testing.T) {
		for name, content := range map[string][]byte{
			"one root":  oneLine.Bytes(),
			"two roots": append(append(bytes.Clone(oneLine.Bytes()), '\n'), oneLine.Bytes()...),
		} {
			roots, err := loadEvidenceRoots(withFile(write("valid.jsonl", content)))
			if roots == nil || err != nil {
				t.Fatalf("%s: loadEvidenceRoots = %v, %v; want roots", name, roots, err)
			}
		}
	})

	missing := filepath.Join(dir, "absent.jsonl")
	bad := map[string]struct {
		path string
		want []string
	}{
		"a missing file":    {missing, []string{evidenceTrustRootKey, missing}},
		"an empty file":     {write("empty.jsonl", nil), []string{evidenceTrustRootKey, "empty.jsonl", "line 1: "}},
		"a file of nothing": {write("blank.jsonl", []byte("\n\n")), []string{evidenceTrustRootKey, "line 1: "}},
		"an invalid root":   {write("invalid.jsonl", []byte("\n\n{}\n")), []string{evidenceTrustRootKey, "invalid.jsonl", "line 3: "}},
		"an invalid second root": {
			write("second.jsonl", append(append(bytes.Clone(oneLine.Bytes()), '\n'), `{"mediaType":7}`...)),
			[]string{evidenceTrustRootKey, "second.jsonl", "line 2: "},
		},
	}
	for name, tc := range bad {
		t.Run(name, func(t *testing.T) {
			roots, err := loadEvidenceRoots(withFile(tc.path))
			if roots != nil || err == nil {
				t.Fatalf("loadEvidenceRoots = %v, %v; want an error and no roots", roots, err)
			}
			for _, want := range tc.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error = %q, want it to hold %q", err, want)
				}
			}
		})
	}
	if _, err := loadEvidenceRoots(withFile(missing)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a missing file: err = %v, want fs.ErrNotExist", err)
	}

	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	t.Run("a bad file stops the start", func(t *testing.T) {
		cfg := withFile(bad["an invalid second root"].path)
		rt, err := OpenRuntime(t.Context(), cfg, log, RuntimeOptions{})
		if err == nil {
			_ = rt.Close(context.Background())
			t.Fatal("OpenRuntime started with an invalid trust root file")
		}
		for _, want := range bad["an invalid second root"].want {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("error = %q, want it to hold %q", err, want)
			}
		}
		// The failed start closed what it had opened: the same data
		// directory starts once the file is sound.
		cfg.Evidence.TrustedRootFile = write("repaired.jsonl", oneLine.Bytes())
		rt, err = OpenRuntime(t.Context(), cfg, log, RuntimeOptions{})
		if err != nil {
			t.Fatalf("OpenRuntime on the same data directory with a sound file: %v", err)
		}
		if err := rt.Close(context.Background()); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("a valid file starts", func(t *testing.T) {
		rt, err := OpenRuntime(t.Context(), withFile(write("start.jsonl", oneLine.Bytes())), log, RuntimeOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if err := rt.Close(context.Background()); err != nil {
			t.Fatal(err)
		}
	})
}
