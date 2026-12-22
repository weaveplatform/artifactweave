package config

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestUnitNativeLoginConfig(t *testing.T) {
	if Default().NativeLogin.Enabled {
		t.Fatal("approval enabled by default")
	}
	env := map[string]string{"ARTIFACTWEAVE_NATIVE_LOGIN_ENABLED": "true", "ARTIFACTWEAVE_NATIVE_LOGIN_ORIGIN": "https://login.example"}
	cfg, err := Load(LoadOptions{Env: func(k string) (string, bool) { v, ok := env[k]; return v, ok }})
	if err != nil || !cfg.Access().NativeLoginEnabled || cfg.Access().NativeLoginOrigin != "https://login.example" {
		t.Fatal(cfg.NativeLogin, err)
	}
	for _, origin := range []string{"", "http://evil.example", "https://example/path", "https://example?", "https://:443", "https://example:443", "https://example:08443", "https://bücher.example", "https://127.1", "https://2130706433", "https://0x7f000001", "https://[2001:0db8::1]", "https://[fe80::1%25en0]"} {
		if _, err := Load(LoadOptions{Flags: map[string]string{"native_login.enabled": "true", "native_login.origin": origin}}); !errors.Is(err, ErrInvalidValue) {
			t.Fatal(origin, err)
		}
	}
}

func TestUnitNativeLoginSessionConfig(t *testing.T) {
	for _, tc := range []struct {
		name  string
		flags map[string]string
	}{
		{"idle_zero", map[string]string{"native_login.session_idle": "0s"}},
		{"lifetime_zero", map[string]string{"native_login.session_lifetime": "0s"}},
		{"negative", map[string]string{"native_login.session_idle": "-1m"}},
		{"idle_over_lifetime", map[string]string{"native_login.session_idle": "9h"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Load(LoadOptions{Flags: tc.flags}); !errors.Is(err, ErrInvalidValue) {
				t.Fatal(err)
			}
		})
	}
	t.Run("defaults", func(t *testing.T) {
		// A zero-byte file and a comment-only one are documents with no keys.
		for _, body := range []string{"", "# nothing configured\n"} {
			path := filepath.Join(t.TempDir(), "empty.yaml")
			if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			cfg, err := Load(LoadOptions{File: path})
			if err != nil {
				t.Fatal(err)
			}
			if got := cfg.Access(); got.NativeLoginSessionIdle != 30*time.Minute || got.NativeLoginSessionLifetime != 8*time.Hour {
				t.Fatal(got)
			}
		}
	})
	t.Run("precedence", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "config.yaml")
		if err := os.WriteFile(path, []byte("native_login:\n  session_idle: 10m\n  session_lifetime: 4h\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		env := map[string]string{"ARTIFACTWEAVE_NATIVE_LOGIN_SESSION_IDLE": "20m", "ARTIFACTWEAVE_NATIVE_LOGIN_SESSION_LIFETIME": "5h"}
		lookup := func(k string) (string, bool) { v, ok := env[k]; return v, ok }
		for _, tc := range []struct {
			opts       LoadOptions
			idle, life time.Duration
		}{
			{LoadOptions{File: path}, 10 * time.Minute, 4 * time.Hour},
			{LoadOptions{File: path, Env: lookup}, 20 * time.Minute, 5 * time.Hour},
			{LoadOptions{File: path, Env: lookup, Flags: map[string]string{"native_login.session_idle": "40m", "native_login.session_lifetime": "6h"}}, 40 * time.Minute, 6 * time.Hour},
		} {
			cfg, err := Load(tc.opts)
			if err != nil {
				t.Fatal(err)
			}
			if cfg.NativeLogin.SessionIdle != tc.idle || cfg.NativeLogin.SessionLifetime != tc.life {
				t.Fatal(cfg.NativeLogin, tc.idle, tc.life)
			}
		}
		if _, err := Load(LoadOptions{Flags: map[string]string{"native_login.session_idle": "soon"}}); !errors.Is(err, ErrInvalidValue) {
			t.Fatal(err)
		}
	})
}
