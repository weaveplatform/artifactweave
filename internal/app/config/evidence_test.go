package config

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestUnitEvidenceConfig(t *testing.T) {
	if got := Default().Evidence.TrustedRootFile; got != "" {
		t.Fatalf("default evidence.trusted_root_file = %q, want empty", got)
	}
	t.Run("precedence", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "config.yaml")
		if err := os.WriteFile(path, []byte("evidence:\n  trusted_root_file: /file/roots.jsonl\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		env := map[string]string{"ARTIFACTWEAVE_EVIDENCE_TRUSTED_ROOT_FILE": "/env/roots.jsonl"}
		lookup := func(k string) (string, bool) { v, ok := env[k]; return v, ok }
		flags := map[string]string{"evidence.trusted_root_file": "/flag/roots.jsonl"}
		for _, tc := range []struct {
			opts LoadOptions
			want string
		}{
			{LoadOptions{}, ""},
			{LoadOptions{File: path}, "/file/roots.jsonl"},
			{LoadOptions{Env: lookup}, "/env/roots.jsonl"},
			{LoadOptions{Flags: flags}, "/flag/roots.jsonl"},
			{LoadOptions{File: path, Env: lookup}, "/env/roots.jsonl"},
			{LoadOptions{File: path, Flags: flags}, "/flag/roots.jsonl"},
			{LoadOptions{File: path, Env: lookup, Flags: flags}, "/flag/roots.jsonl"},
			// An empty flag still wins: it turns the roots of the file off.
			{LoadOptions{File: path, Env: lookup, Flags: map[string]string{"evidence.trusted_root_file": ""}}, ""},
		} {
			cfg, err := Load(tc.opts)
			if err != nil {
				t.Fatal(err)
			}
			if cfg.Evidence.TrustedRootFile != tc.want {
				t.Fatalf("evidence.trusted_root_file = %q, want %q", cfg.Evidence.TrustedRootFile, tc.want)
			}
		}
	})
	// The path is not opened here: config validate must pass on a host
	// that does not hold the file.
	t.Run("a path that does not exist loads", func(t *testing.T) {
		missing := filepath.Join(t.TempDir(), "absent.jsonl")
		cfg, err := Load(LoadOptions{Flags: map[string]string{"evidence.trusted_root_file": missing}})
		if err != nil || cfg.Evidence.TrustedRootFile != missing {
			t.Fatalf("Load = %q, %v", cfg.Evidence.TrustedRootFile, err)
		}
	})
	t.Run("unknown keys", func(t *testing.T) {
		if _, err := Load(LoadOptions{Flags: map[string]string{"evidence.trusted_roots": "x"}}); !errors.Is(err, ErrUnknownKey) {
			t.Fatalf("flag: err = %v, want ErrUnknownKey", err)
		}
		path := filepath.Join(t.TempDir(), "config.yaml")
		if err := os.WriteFile(path, []byte("evidence:\n  trusted_root_files: [a]\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(LoadOptions{File: path}); !errors.Is(err, ErrUnknownKey) {
			t.Fatalf("file: err = %v, want ErrUnknownKey", err)
		}
	})
}
