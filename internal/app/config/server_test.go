package config

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestUnitServerConfig(t *testing.T) {
	t.Run("defaults", func(t *testing.T) {
		cfg, err := Load(LoadOptions{})
		want := Server{ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 0, MaxHeaderBytes: 1 << 20, ManagementBodyLimit: 64 << 20}
		if err != nil || cfg.Server != want {
			t.Fatalf("defaults: %+v, want %+v (load error: %v)", cfg.Server, want, err)
		}
	})

	t.Run("precedence", func(t *testing.T) {
		file := writeFile(t, "server:\n  read_header_timeout: 20s\n  idle_timeout: 30s\n  max_header_bytes: 16KiB\n")
		opts := LoadOptions{File: file}
		check := func(layer string, want Server) {
			t.Helper()
			cfg, err := Load(opts)
			if err != nil || cfg.Server != want {
				t.Fatalf("%s: %+v, want %+v (load error: %v)", layer, cfg.Server, want, err)
			}
		}
		check("file", Server{ReadHeaderTimeout: 20 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 16 << 10, ManagementBodyLimit: 64 << 20})

		opts.Env = envOf(map[string]string{
			"ARTIFACTWEAVE_SERVER_READ_HEADER_TIMEOUT": "40s",
			"ARTIFACTWEAVE_SERVER_IDLE_TIMEOUT":        "50s",
			"ARTIFACTWEAVE_SERVER_MAX_HEADER_BYTES":    "32KiB",
		})
		check("env", Server{ReadHeaderTimeout: 40 * time.Second, IdleTimeout: 50 * time.Second, MaxHeaderBytes: 32 << 10, ManagementBodyLimit: 64 << 20})

		opts.Flags = map[string]string{"server.max_header_bytes": "64KiB"}
		check("flags", Server{ReadHeaderTimeout: 40 * time.Second, IdleTimeout: 50 * time.Second, MaxHeaderBytes: 64 << 10, ManagementBodyLimit: 64 << 20})
	})

	t.Run("refusals", func(t *testing.T) {
		for _, tc := range []struct{ key, value string }{
			{key: "read_header_timeout", value: "0s"},
			{key: "read_header_timeout", value: "6m"},
			{key: "idle_timeout", value: "500ms"},
			{key: "idle_timeout", value: "25h"},
			{key: "max_header_bytes", value: "4KiB"},
			{key: "max_header_bytes", value: "32MiB"},
		} {
			t.Run(tc.key+"="+tc.value, func(t *testing.T) {
				file := writeFile(t, "server:\n  "+tc.key+": "+tc.value+"\n")
				_, err := Load(LoadOptions{File: file})
				if !errors.Is(err, ErrInvalidValue) || !strings.Contains(err.Error(), "server."+tc.key) {
					t.Fatalf("want ErrInvalidValue for server.%s, got %v", tc.key, err)
				}
			})
		}
		cfg, err := Load(LoadOptions{Flags: map[string]string{"server.idle_timeout": "0s"}})
		if err != nil || cfg.Server.IdleTimeout != 0 {
			t.Fatalf("idle timeout 0s: %+v %v", cfg.Server, err)
		}
	})

	t.Run("management_body_limit", func(t *testing.T) {
		const key = "server.management_body_limit"
		var opts LoadOptions
		check := func(layer string, want ByteSize) {
			t.Helper()
			cfg, err := Load(opts)
			if err != nil || cfg.Server.ManagementBodyLimit != want {
				t.Fatalf("%s: management body limit %v, want %v (load error %v)", layer, cfg.Server.ManagementBodyLimit, want, err)
			}
		}
		check("default", 64<<20)
		opts.File = writeFile(t, "server:\n  management_body_limit: 1MiB\n")
		check("file", 1<<20)
		opts.Env = envOf(map[string]string{"ARTIFACTWEAVE_SERVER_MANAGEMENT_BODY_LIMIT": "8MiB"})
		check("env", 8<<20)
		opts.Flags = map[string]string{key: "1GiB"}
		check("flags", 1<<30)
		for _, value := range []string{"512KiB", "2GiB"} {
			opts.Flags[key] = value
			if _, err := Load(opts); !errors.Is(err, ErrInvalidValue) || !strings.Contains(err.Error(), key) {
				t.Errorf("%s: want ErrInvalidValue for %s, got %v", value, key, err)
			}
		}
	})

	t.Run("unknown", func(t *testing.T) {
		_, err := Load(LoadOptions{File: writeFile(t, "server:\n  timeout: 10s\n")})
		if !errors.Is(err, ErrUnknownKey) {
			t.Fatalf("unknown file key: want ErrUnknownKey, got %v", err)
		}
		_, err = Load(LoadOptions{Flags: map[string]string{"server.timeout": "10s"}})
		if !errors.Is(err, ErrUnknownKey) {
			t.Fatalf("unknown dotted key: want ErrUnknownKey, got %v", err)
		}
	})
}
