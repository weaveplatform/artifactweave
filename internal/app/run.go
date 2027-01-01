package app

import (
	"context"
	"errors"
	"fmt"
	stdlog "log"
	"log/slog"
	"net"
	"net/http"
	"sync/atomic"
	"time"

	nativeloginhttp "github.com/weaveplatform/artifactweave/internal/access/adapters/http/login"
	"github.com/weaveplatform/artifactweave/internal/app/config"
	artifactshttp "github.com/weaveplatform/artifactweave/internal/artifacts/adapters/http"
	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/http/itemkit"
	"github.com/weaveplatform/artifactweave/internal/platform/apilimit"
	"github.com/weaveplatform/artifactweave/internal/platform/buildinfo"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqlite"
)

// newHandler builds the HTTP handler. It is a variable so tests can run the
// server lifecycle without the real router.
var newHandler = NewRouter

// Tests replace listen to inject a broken listener and delay to hold the
// listener open during shutdown without waiting on the clock.
var (
	listen = net.Listen
	delay  = time.After
)

// Run opens the store and blob stores, serves until ctx is cancelled, then
// drains and closes them and returns nil. Any startup, listener or serve
// failure is returned wrapped.
func Run(ctx context.Context, cfg config.Config, log *slog.Logger) error {
	return run(ctx, cfg, log, nil)
}

// run is Run with an optional channel that receives the bound address once
// the listener is open, so tests can connect without racing the startup.
func run(ctx context.Context, cfg config.Config, log *slog.Logger, ready chan<- string) (runErr error) {
	// The store opens first, so migrations finish before the port accepts
	// a request.
	keys, err := prepareRuntimeStorage(cfg)
	if err != nil {
		return fmt.Errorf("start: %w", err)
	}
	if path := cfg.SQLitePath(); cfg.Database.Driver != "postgres" && path != sqlite.Memory {
		release, err := sqlite.LockServerFile(path)
		if err != nil {
			return fmt.Errorf("start: %w", err)
		}
		defer func() { runErr = errors.Join(runErr, release()) }()
	}
	rt, err := openRuntime(ctx, cfg, log, RuntimeOptions{}, keys)
	if err != nil {
		return fmt.Errorf("start: %w", err)
	}
	return runRuntime(ctx, cfg, rt, ready)
}

// RunRuntime serves an already composed runtime with Run's router, limits,
// logging and shutdown lifecycle, including closing the runtime on failure.
// Callers may register a stream kind before exposing the listener.
func RunRuntime(ctx context.Context, cfg config.Config, rt *Runtime) error {
	return runRuntime(ctx, cfg, rt, nil)
}

func runRuntime(ctx context.Context, cfg config.Config, rt *Runtime, ready chan<- string) error {
	// RunRuntime callers can assemble a Config without config.Default.
	if cfg.Server.DrainTimeout == 0 {
		cfg.Server.DrainTimeout = config.DefaultServerDrainTimeout
	}
	err := serve(ctx, cfg, rt, ready)
	// Mirror commits still running after the drain get as long again to be
	// recorded.
	closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cfg.Server.DrainTimeout)
	defer cancel()
	return errors.Join(err, rt.Close(closeCtx))
}

func serve(
	ctx context.Context,
	cfg config.Config,
	rt *Runtime,
	ready chan<- string,
) error {
	log := rt.Logging.Logger("artifactweave")
	adapters := rt.SignInAdapters
	if err := nativeloginhttp.CheckAdapters(adapters); err != nil {
		return fmt.Errorf("native login sign-in adapters: %w", err)
	}
	limits, err := apilimit.New(rt.Store, cfg.API, nil)
	if err != nil {
		return fmt.Errorf("configure API limits: %w", err)
	}
	ln, err := listen("tcp", cfg.Listen)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", cfg.Listen, err)
	}
	// Requests must not run on ctx: the shutdown signal cancels it, which
	// would fail every in-flight request with a 500 before the drain below
	// could let it finish. They are cancelled only once the drain has expired.
	reqCtx, cancelRequests := context.WithCancel(context.WithoutCancel(ctx))
	defer cancelRequests()
	// The artifacts module publishes no settings (decision 0044), so its
	// options come from the configuration; the other modules' come from
	// the modules, which were built with the same ones.
	accessAPI, artifactsSettings := rt.modules.access.API(), cfg.Artifacts()
	art := rt.modules.artifacts
	var stopping atomic.Bool
	srv := newHTTPServer(
		cfg.Server,
		newHandler(RouterConfig{
			Draining:       stopping.Load,
			Revocation:     rt.Revocation,
			RequestLimits:  limits,
			Keys:           rt.Keys,
			BaseURL:        cfg.BaseURL,
			CompatVersion:  cfg.Compat.ArtifactoryVersion,
			Revision:       buildinfo.Version(),
			Logger:         log,
			Logging:        rt.Logging,
			Store:          rt.Store,
			Blobs:          rt.Blobs,
			ColdBlobs:      rt.coldBlobs,
			Auth:           rt.Auth,
			LDAP:           rt.LDAP,
			GC:             art.GC(),
			GCOnPass:       rt.gcOnPass,
			BlobLocation:   rt.location,
			Mirrors:        rt.mirrorsAdmin(),
			Multipart:      rt.multipart,
			Tokens:         rt.Tokens,
			Access:         accessAPI,
			Metrics:        rt.modules.operations.HTTP(),
			Meters:         rt.Telemetry.Meters(),
			Notifications:  rt.modules.notifications,
			Configuration:  rt.modules.configuration.API(),
			Retention:      rt.modules.retention,
			Federation:     rt.modules.federation,
			Releases:       rt.modules.releases,
			Workers:        rt.modules.workers,
			Evidence:       rt.modules.evidence,
			ReleaseBundles: art.ReleaseBundles(),
			PeerRemote:     rt.PeerRemote,
			Redirect: itemkit.Redirect{
				MinSize: artifactsSettings.RedirectMinSize, TTL: artifactsSettings.RedirectTTL,
				CDNMaxSize: cdnMaxSize(cfg.Blob),
			},
			ManagementBodyLimit:         int64(cfg.Server.ManagementBodyLimit),
			BodyTimeout:                 cfg.Server.BodyTimeout,
			FolderDownloadMaxConcurrent: artifactsSettings.FolderDownloadMaxConcurrent,
			AQL: artifactshttp.AQLLimits{
				MaxResults:    artifactsSettings.AQLMaxResults,
				ScanFactor:    artifactsSettings.AQLScanFactor,
				Timeout:       artifactsSettings.AQLTimeout,
				StreamTimeout: artifactsSettings.AQLStreamTimeout,
			},
			Search: artifactshttp.SearchLimits{
				UserQueryLimit:     artifactsSettings.UserQueryLimit,
				LimitInternalUsers: artifactsSettings.LimitInternalUsers,
			},
			DockerSubdomainMatch:           rt.modules.configuration.Settings().DockerSubdomainMatch,
			AllowBasicAuthTokens:           accessAPI.Settings.AllowBasicAuthTokens,
			AllowDuplicateBuildEntries:     artifactsSettings.AllowDuplicateBuildEntries,
			EnforceIdenticalChecksumDeploy: artifactsSettings.EnforceIdenticalChecksumDeploy,
			NPMLoginTokenExpiry:            artifactsSettings.NPMLoginTokenExpiry,
			NPMMaxPublishSize:              artifactsSettings.NPMMaxPublishSize,
			FormatSettings:                 art.FormatSettings(),
			CranArchiveMoverEnabled:        artifactsSettings.CranArchiveMoverEnabled,
			HuggingFaceXetEnabled:          artifactsSettings.HuggingFaceXetEnabled,
			GlobalEnvironmentLimit:         accessAPI.Settings.GlobalEnvironmentLimit,
			SignInProviders:                rt.SignIn,
			SignInAdapters:                 adapters,
			Work:                           rt.Work,
			RemoteHTTP:                     art.RemoteHTTP(),
			RemoteSources:                  art.RemoteSources(),
			RegistrySources:                art.RegistrySources(),
			RemoteStatus:                   art.RemoteStatus,
			VirtualCache:                   art.VirtualCache(),
			EdgeRole:                       cfg.Distribution.EdgeRole,
			Gate:                           art.Gate(),
			Protector:                      art.Protector(),
			AfterHook:                      art.AfterHook(),
			RemoteHooks:                    art.RemoteHooks(),

			// The same list the runtime's settings and middleware count.
			HTTPSSO: rt.HTTPSSO, HTTPSSOTrustedProxies: cfg.HTTPSSO.ParsedTrustedProxies(),
		}),
		reqCtx,
		log,
	)
	// A worker's platformHttp runs its requests through this router
	// in-process, which exists only now that the modules are built; it is
	// bound before the listener serves, so no worker runs before it.
	if rt.modules.workers != nil {
		rt.modules.workers.SetPlatformHandler(srv.Handler)
	}
	// A project-scoped remote reads the repository shared with its project
	// through the same router, in process (#487).
	art.SetProjectSourceHandler(srv.Handler)
	logSigning(ctx, log, rt.Store, rt.Blobs)
	log.Info("artifactweave listening",
		"addr", ln.Addr().String(),
		"version", buildinfo.Version(),
		"compat_version", cfg.Compat.ArtifactoryVersion,
	)
	if ready != nil {
		ready <- ln.Addr().String()
	}

	errCh := make(chan error, 1)
	go func() { errCh <- srv.Serve(ln) }()

	select {
	case err := <-errCh:
		// Serve only returns before shutdown on a real failure.
		return fmt.Errorf("serve: %w", err)
	case <-ctx.Done():
	}
	// Let load balancers observe the readiness change before Shutdown
	// closes the listener. In-flight requests keep their full drain budget.
	stopping.Store(true)
	log.Info("artifactweave shutting down", "drain", cfg.Server.DrainTimeout.String(), "delay", cfg.Server.ShutdownDelay.String())
	if cfg.Server.ShutdownDelay > 0 {
		select {
		case <-delay(cfg.Server.ShutdownDelay):
		case err := <-errCh:
			return fmt.Errorf("serve: %w", err)
		}
	}
	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cfg.Server.DrainTimeout)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		// Shutdown leaves active connections open when the drain expires;
		// cancelling and closing them keeps shutdown bounded.
		cancelRequests()
		_ = srv.Close()
		return fmt.Errorf("shutdown: %w", err)
	}
	// Serve returns ErrServerClosed after Shutdown; anything else is a bug.
	if err := <-errCh; !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("serve: %w", err)
	}
	return nil
}

// newHTTPServer limits how long a client gets to finish the headers.
// There is deliberately no WriteTimeout or whole-request ReadTimeout:
// downloads and uploads stream for as long as the client needs, and
// per-request deadlines belong in the handlers. The router applies
// server.body_timeout only while receiving a bounded request body.
func newHTTPServer(s config.Server, h http.Handler, base context.Context, log *slog.Logger) *http.Server {
	// RunRuntime callers can assemble a Config without config.Default.
	if s.ReadHeaderTimeout == 0 {
		s.ReadHeaderTimeout = config.DefaultServerReadHeaderTimeout
	}
	if s.MaxHeaderBytes == 0 {
		s.MaxHeaderBytes = config.DefaultServerMaxHeaderBytes
	}
	return &http.Server{
		Handler:           h,
		ReadHeaderTimeout: s.ReadHeaderTimeout,
		IdleTimeout:       s.IdleTimeout,
		MaxHeaderBytes:    int(s.MaxHeaderBytes),
		BaseContext:       func(net.Listener) context.Context { return base },
		ErrorLog:          stdlog.New(serverLog{log}, "", 0),
	}
}
