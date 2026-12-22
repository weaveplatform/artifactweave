package harness

import (
	"context"
	"log/slog"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/app"
	"github.com/weaveplatform/artifactweave/internal/app/config"
	"github.com/weaveplatform/artifactweave/test/server/support"
)

// AppConfig returns the configuration App starts from: config.Default() with
// its data directory under t's temporary directory, so that each runtime has
// a store and blob tiers of its own.
func AppConfig(t *testing.T) config.Config {
	t.Helper()
	cfg := config.Default()
	cfg.DataDir = t.TempDir()
	return cfg
}

// AppOptions returns the costs App opens the runtime with: support.TestHash
// and the smallest RSA key Go accepts. Every runtime seeds the admin, builds
// an authenticator and generates a signing key, and production's costs made
// the suites take minutes under the race detector; verification reads the
// cost from each stored hash, so every password still checks.
func AppOptions() app.RuntimeOptions {
	return app.RuntimeOptions{PasswordHash: support.TestHash, TokenKeyBits: 1024}
}

// App opens the application runtime for t as serve opens it, over AppConfig(t)
// changed by mutate when mutate is not nil, with AppOptions' costs and a
// logger that discards, and closes it when t ends. A test that restarts the
// runtime opens it with app.OpenRuntime instead, since it closes the first
// runtime itself.
func App(t *testing.T, mutate func(*config.Config)) *app.Runtime {
	t.Helper()
	cfg := AppConfig(t)
	if mutate != nil {
		mutate(&cfg)
	}
	rt, err := app.OpenRuntime(t.Context(), cfg, slog.New(slog.DiscardHandler), AppOptions())
	if err != nil {
		t.Fatal(err)
	}
	// t's context is cancelled before the cleanups run, and Close waits on
	// its context for mirror commits that are still running.
	t.Cleanup(func() {
		if err := rt.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	return rt
}

// OpenApp opens the application runtime over cfg with opts, as serve opens
// it, with a logger that discards, for a test that restarts the runtime or
// sets options App does not, such as the CA an LDAPS directory's certificate
// chains to. The caller closes it.
func OpenApp(t *testing.T, cfg config.Config, opts app.RuntimeOptions) *app.Runtime {
	t.Helper()
	return OpenAppLogged(t, cfg, opts, slog.New(slog.DiscardHandler))
}

// OpenAppLogged is OpenApp with the runtime logging to logger, for a test
// that searches the server log, such as for a secret that must never be in
// it. The caller closes it.
func OpenAppLogged(t *testing.T, cfg config.Config, opts app.RuntimeOptions, logger *slog.Logger) *app.Runtime {
	t.Helper()
	rt, err := app.OpenRuntime(t.Context(), cfg, logger, opts)
	if err != nil {
		t.Fatal(err)
	}
	return rt
}
