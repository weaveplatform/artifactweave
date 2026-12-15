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
		want := Server{ReadHeaderTimeout: 10 * time.Second, MaxHeaderBytes: 1 << 20, ManagementBodyLimit: 64 << 20, DrainTimeout: 10 * time.Second, BodyTimeout: 5 * time.Minute}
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
		want := Server{
			ReadHeaderTimeout:   20 * time.Second,
			IdleTimeout:         30 * time.Second,
			MaxHeaderBytes:      16 << 10,
			ManagementBodyLimit: 64 << 20,
			DrainTimeout:        10 * time.Second,
			BodyTimeout:         5 * time.Minute,
		}
		check("file", want)

		opts.Env = envOf(map[string]string{
			"ARTIFACTWEAVE_SERVER_READ_HEADER_TIMEOUT": "40s",
			"ARTIFACTWEAVE_SERVER_IDLE_TIMEOUT":        "50s",
			"ARTIFACTWEAVE_SERVER_MAX_HEADER_BYTES":    "32KiB",
		})
		want.ReadHeaderTimeout, want.IdleTimeout, want.MaxHeaderBytes = 40*time.Second, 50*time.Second, 32<<10
		check("env", want)

		opts.Flags = map[string]string{"server.max_header_bytes": "64KiB"}
		want.MaxHeaderBytes = 64 << 10
		check("flags", want)
	})

	t.Run("lifecycle", func(t *testing.T) {
		opts := LoadOptions{}
		check := func(layer string, timeout, delay time.Duration) {
			t.Helper()
			cfg, err := Load(opts)
			if err != nil || cfg.Server.DrainTimeout != timeout || cfg.Server.ShutdownDelay != delay {
				t.Fatalf("%s: %+v, want drain %v and delay %v (load error: %v)", layer, cfg.Server, timeout, delay, err)
			}
		}
		check("defaults", 10*time.Second, 0)
		opts.File = writeFile(t, "server:\n  drain_timeout: 1s\n  shutdown_delay: 5m\n")
		check("file", time.Second, 5*time.Minute)
		opts.Env = envOf(map[string]string{
			"ARTIFACTWEAVE_SERVER_DRAIN_TIMEOUT":  "30s",
			"ARTIFACTWEAVE_SERVER_SHUTDOWN_DELAY": "15s",
		})
		check("env", 30*time.Second, 15*time.Second)
		opts.Flags = map[string]string{"server.drain_timeout": "1h", "server.shutdown_delay": "0s"}
		check("flags", time.Hour, 0)
		for _, tc := range []struct{ key, value string }{
			{"server.drain_timeout", "0s"},
			{"server.drain_timeout", "500ms"},
			{"server.drain_timeout", "2h"},
			{"server.shutdown_delay", "-1s"},
			{"server.shutdown_delay", "6m"},
		} {
			_, err := Load(LoadOptions{Flags: map[string]string{tc.key: tc.value}})
			if !errors.Is(err, ErrInvalidValue) || !strings.Contains(err.Error(), tc.key) {
				t.Errorf("%s=%s: want ErrInvalidValue naming the key, got %v", tc.key, tc.value, err)
			}
		}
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

	t.Run("body_timeout", func(t *testing.T) {
		const key = "server.body_timeout"
		var opts LoadOptions
		check := func(layer string, want time.Duration) {
			t.Helper()
			cfg, err := Load(opts)
			if err != nil || cfg.Server.BodyTimeout != want {
				t.Fatalf("%s: body timeout %v, want %v (load error %v)", layer, cfg.Server.BodyTimeout, want, err)
			}
		}
		check("default", 5*time.Minute)
		opts.File = writeFile(t, "server:\n  body_timeout: 1s\n")
		check("file", time.Second)
		opts.Env = envOf(map[string]string{"ARTIFACTWEAVE_SERVER_BODY_TIMEOUT": "1h"})
		check("env", time.Hour)
		opts.Flags = map[string]string{key: "0s"}
		check("off", 0)
		for _, value := range []string{"-1s", "500ms", "2h"} {
			opts.Flags[key] = value
			if _, err := Load(opts); !errors.Is(err, ErrInvalidValue) || !strings.Contains(err.Error(), key) {
				t.Errorf("%s: want ErrInvalidValue for %s, got %v", value, key, err)
			}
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
