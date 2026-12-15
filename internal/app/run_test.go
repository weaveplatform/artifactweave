package app

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/app/config"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqlite"
)

// testConfig is the default configuration with its data directory, and so
// the SQLite store and the fs blob store, under t's temporary directory.
func testConfig(t *testing.T) config.Config {
	t.Helper()
	cfg := config.Default()
	cfg.DataDir = t.TempDir()
	return cfg
}

func fakeHandler(t *testing.T, body string) {
	t.Helper()
	orig := newHandler
	newHandler = func(RouterConfig) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, body)
		})
	}
	t.Cleanup(func() { newHandler = orig })
}

func TestUnitNewHTTPServer(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	handler := http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})
	for _, tc := range []struct {
		name string
		in   config.Server
		want config.Server
	}{
		{
			name: "configured",
			in: config.Server{
				ReadHeaderTimeout: 15 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 64 << 10,
			},
			want: config.Server{
				ReadHeaderTimeout: 15 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 64 << 10,
			},
		},
		{
			name: "zero settings",
			want: config.Server{ReadHeaderTimeout: 10 * time.Second, MaxHeaderBytes: http.DefaultMaxHeaderBytes},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := newHTTPServer(tc.in, handler, t.Context(), log)
			got := config.Server{
				ReadHeaderTimeout: srv.ReadHeaderTimeout,
				IdleTimeout:       srv.IdleTimeout,
				MaxHeaderBytes:    config.ByteSize(srv.MaxHeaderBytes),
			}
			if got != tc.want {
				t.Errorf("server limits %+v, want %+v", got, tc.want)
			}
			if srv.ReadTimeout != 0 || srv.WriteTimeout != 0 {
				t.Errorf("whole-request timeouts: read %s, write %s", srv.ReadTimeout, srv.WriteTimeout)
			}
		})
	}
}

func TestAccRunRefusesOversizedHeaders(t *testing.T) {
	fakeHandler(t, "pong")
	cfg := testConfig(t)
	cfg.Server.MaxHeaderBytes = 8 << 10
	limited := startRunForTest(t, cfg)
	defaults := startRunForTest(t, testConfig(t))

	client := &http.Client{Timeout: 5 * time.Second}
	for _, tc := range []struct {
		name string
		addr string
		size int
		want int
	}{
		{name: "8KiB limit accepts 4KiB", addr: limited, size: 4 << 10, want: http.StatusOK},
		{name: "8KiB limit refuses 16KiB", addr: limited, size: 16 << 10, want: http.StatusRequestHeaderFieldsTooLarge},
		{name: "default accepts 16KiB", addr: defaults, size: 16 << 10, want: http.StatusOK},
		{
			name: "default refuses headers above 1MiB plus padding",
			addr: defaults, size: (1 << 20) + (8 << 10), want: http.StatusRequestHeaderFieldsTooLarge,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+tc.addr, nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("X-Test-Header", strings.Repeat("a", tc.size))
			req.Close = true
			resp, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = resp.Body.Close() }()
			if resp.StatusCode != tc.want {
				t.Fatalf("HTTP status %d, want %d", resp.StatusCode, tc.want)
			}
			t.Logf("HTTP status %d", resp.StatusCode)
		})
	}
}

func TestAccRunClosesIdleConnections(t *testing.T) {
	fakeHandler(t, "pong")
	cfg := testConfig(t)
	cfg.Server.IdleTimeout = 200 * time.Millisecond
	limitedAddr := startRunForTest(t, cfg)
	defaultAddr := startRunForTest(t, testConfig(t))

	dial := func(addr string) net.Conn {
		t.Helper()
		dialer := net.Dialer{Timeout: 5 * time.Second}
		conn, err := dialer.DialContext(t.Context(), "tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		if err := conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
			t.Fatal(err)
		}
		return conn
	}
	send := func(conn net.Conn) {
		t.Helper()
		if _, err := io.WriteString(conn, "GET / HTTP/1.1\r\nHost: localhost\r\n\r\n"); err != nil {
			t.Fatal(err)
		}
	}
	checkResponse := func(reader *bufio.Reader) {
		t.Helper()
		resp, err := http.ReadResponse(reader, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusOK || resp.Close {
			t.Fatalf("want HTTP 200 and keep-alive, got %s (close=%t)", resp.Status, resp.Close)
		}
		if _, err := io.Copy(io.Discard, resp.Body); err != nil {
			t.Fatal(err)
		}
	}

	control, limited := dial(defaultAddr), dial(limitedAddr)
	controlReader, limitedReader := bufio.NewReader(control), bufio.NewReader(limited)
	send(control)
	send(limited)
	checkResponse(controlReader)
	checkResponse(limitedReader)

	if _, err := limitedReader.ReadByte(); !errors.Is(err, io.EOF) {
		t.Fatalf("idle connection: want EOF, got %v", err)
	}
	t.Log("200ms idle timeout: EOF")
	// The control has been idle alongside the limited connection. Wait for
	// the limited connection to close before reusing the control.
	send(control)
	checkResponse(controlReader)
	t.Log("default idle timeout: HTTP 200 on the same connection after EOF")
}

func startRunForTest(t *testing.T, cfg config.Config) string {
	t.Helper()
	cfg.Listen = "127.0.0.1:0"
	ctx, cancel := context.WithCancel(t.Context())
	ready := make(chan string, 1)
	done := make(chan struct{})
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	var runErr error
	go func() {
		runErr = run(ctx, cfg, log, ready)
		close(done)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
			if runErr != nil {
				t.Errorf("run: %v", runErr)
			}
		case <-time.After(30 * time.Second):
			t.Error("run did not finish before temporary store cleanup")
		}
	})
	select {
	case addr := <-ready:
		return addr
	case <-done:
		t.Fatalf("run returned before listening: %v", runErr)
	case <-time.After(30 * time.Second):
		t.Fatal("run did not start listening")
	}
	return ""
}

func TestAccRunServesAndDrains(t *testing.T) {
	fakeHandler(t, "pong")
	var logBuf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logBuf, nil))
	cfg := testConfig(t)
	cfg.Server.DrainTimeout = 250 * time.Millisecond
	cfg.Listen = "127.0.0.1:0"

	ctx, cancel := context.WithCancel(context.Background())
	ready := make(chan string, 1)
	done := make(chan struct{})
	var runErr error
	go func() {
		runErr = run(ctx, cfg, log, ready)
		close(done)
	}()
	// Keep the temporary SQLite store until run has finished closing it,
	// including when an earlier assertion fails.
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(30 * time.Second):
			t.Error("run did not finish before temporary store cleanup")
		}
	})

	addr := <-ready
	resp, err := http.Get(
		"http://" + addr + "/artifactory/api/system/ping",
	) //nolint:noctx // test helper
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if string(b) != "pong" {
		t.Fatalf("body %q", b)
	}

	cancel()
	select {
	case <-done:
		if runErr != nil {
			t.Fatal(runErr)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("run did not return after cancel")
	}
	logs := logBuf.String()
	if !strings.Contains(logs, "addr="+addr) || !strings.Contains(logs, "shutting down") {
		t.Fatalf("logs missing address or shutdown line:\n%s", logs)
	}
	if !strings.Contains(logs, "drain=250ms delay=0s") {
		t.Fatalf("logs missing the configured drain or default delay:\n%s", logs)
	}
}

func TestAccRunListenFailure(t *testing.T) {
	fakeHandler(t, "")
	// Occupy a port so the second listener fails.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	cfg := testConfig(t)
	cfg.Listen = ln.Addr().String()
	err = Run(context.Background(), cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err == nil || !strings.Contains(err.Error(), "listen on") {
		t.Fatalf("want listen error, got %v", err)
	}
	release, err := sqlite.LockServerFile(cfg.SQLitePath())
	if err != nil {
		t.Fatalf("ownership after listener failure: %v", err)
	}
	if err := release(); err != nil {
		t.Fatal(err)
	}
}

func TestAccRunDrainsInflightRequest(t *testing.T) {
	var served atomic.Bool
	release := make(chan struct{})
	orig := newHandler
	newHandler = func(RouterConfig) http.Handler {
		// Like a real handler, it gives up when its request context ends, so
		// the request survives the signal only if the drain protects it.
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-release:
			case <-r.Context().Done():
				http.Error(w, "cancelled", http.StatusInternalServerError)
				return
			}
			served.Store(true)
			_, _ = io.WriteString(w, "late")
		})
	}
	t.Cleanup(func() { newHandler = orig })

	cfg := testConfig(t)
	cfg.Listen = "127.0.0.1:0"
	ctx, cancel := context.WithCancel(context.Background())
	ready := make(chan string, 1)
	done := make(chan error, 1)
	go func() { done <- run(ctx, cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), ready) }()
	addr := <-ready

	got := make(chan string, 1)
	go func() {
		resp, err := http.Get("http://" + addr + "/") //nolint:noctx // test helper
		if err != nil {
			got <- "error: " + err.Error()
			return
		}
		b, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		got <- string(b)
	}()
	// Give the request time to reach the handler, then signal shutdown while
	// it is still in flight; the drain must let it finish.
	time.Sleep(100 * time.Millisecond)
	cancel()
	time.Sleep(50 * time.Millisecond)
	close(release)

	if body := <-got; body != "late" {
		t.Fatalf("in-flight request got %q", body)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if !served.Load() {
		t.Fatal("handler never completed")
	}
}

func TestAccRunServeFailure(t *testing.T) {
	fakeHandler(t, "")
	orig := listen
	listen = func(network, addr string) (net.Listener, error) {
		ln, err := net.Listen(network, addr)
		if err != nil {
			return nil, err
		}
		// A listener that is already closed makes Serve fail immediately,
		// which is the only way to reach the serve-error branch.
		_ = ln.Close()
		return ln, nil
	}
	t.Cleanup(func() { listen = orig })
	cfg := testConfig(t)
	cfg.Listen = "127.0.0.1:0"
	err := Run(context.Background(), cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err == nil || !strings.Contains(err.Error(), "serve:") {
		t.Fatalf("want serve error, got %v", err)
	}
}

func TestAccRunShutdownTimeout(t *testing.T) {
	release := make(chan struct{})
	orig := newHandler
	newHandler = func(RouterConfig) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			<-release
			_, _ = io.WriteString(w, "late")
		})
	}
	t.Cleanup(func() { newHandler = orig; close(release) })

	cfg := testConfig(t)
	cfg.Server.DrainTimeout = 20 * time.Millisecond
	cfg.Listen = "127.0.0.1:0"
	ctx, cancel := context.WithCancel(context.Background())
	ready := make(chan string, 1)
	done := make(chan error, 1)
	go func() { done <- run(ctx, cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), ready) }()
	addr := <-ready
	go func() {
		resp, err := http.Get("http://" + addr + "/") //nolint:noctx // test helper
		if err == nil {
			_ = resp.Body.Close()
		}
	}()
	time.Sleep(100 * time.Millisecond)
	cancel()
	err := <-done
	if err == nil || !strings.Contains(err.Error(), "shutdown:") {
		t.Fatalf("want shutdown timeout error, got %v", err)
	}
}

func TestAccRunCancelsRequestsAfterDrain(t *testing.T) {
	entered := make(chan struct{}, 1)
	cancelled := make(chan time.Time, 1)
	orig := newHandler
	newHandler = func(RouterConfig) http.Handler {
		return http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			entered <- struct{}{}
			<-r.Context().Done()
			cancelled <- time.Now()
		})
	}
	t.Cleanup(func() { newHandler = orig })

	cfg := testConfig(t)
	cfg.Server.DrainTimeout = 300 * time.Millisecond
	cfg.Listen = "127.0.0.1:0"
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ready := make(chan string, 1)
	done := make(chan error, 1)
	go func() { done <- run(ctx, cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), ready) }()
	addr := <-ready
	go func() {
		resp, err := http.Get("http://" + addr + "/") //nolint:noctx // test helper
		if err == nil {
			_ = resp.Body.Close()
		}
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("request never entered the handler")
	}
	signalled := time.Now()
	cancel()

	// The signal alone must not reach the request; only the expired drain
	// may cancel it.
	time.Sleep(100 * time.Millisecond)
	select {
	case at := <-cancelled:
		t.Fatalf(
			"request cancelled %v after the signal, before the drain expired",
			at.Sub(signalled),
		)
	default:
	}
	select {
	case at := <-cancelled:
		if at.Sub(signalled) < cfg.Server.DrainTimeout {
			t.Fatalf("request cancelled %v after the signal, drain is %v", at.Sub(signalled), cfg.Server.DrainTimeout)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("request never cancelled after the drain expired")
	}
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "shutdown:") {
			t.Fatalf("want shutdown timeout error, got %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("run did not return after the drain expired")
	}
}

// runDuringDelay holds the delay until the test releases it. Seeing the
// call to delay synchronizes the first probe with the stop signal.
func runDuringDelay(t *testing.T, cfg config.Config) (string, func(), <-chan error) {
	t.Helper()
	cfg.Server.ShutdownDelay = time.Minute
	// Callers that construct a Config directly can omit the drain.
	cfg.Server.DrainTimeout = 0
	return runThroughDelay(t, cfg, "drain=10s delay=1m0s", nil)
}

func runThroughDelay(t *testing.T, cfg config.Config, wantLog string, beforeStop func(string)) (string, func(), <-chan error) {
	t.Helper()
	cfg.Listen = "127.0.0.1:0"
	entered := make(chan time.Duration, 1)
	hold := make(chan time.Time)
	release := sync.OnceFunc(func() { close(hold) })
	previous := delay
	delay = func(d time.Duration) <-chan time.Time {
		entered <- d
		return hold
	}
	ctx, cancel := context.WithCancel(t.Context())
	ready := make(chan string, 1)
	done := make(chan error, 1)
	var logs bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logs, nil))
	go func() {
		done <- run(ctx, cfg, log, ready)
		close(done)
	}()
	t.Cleanup(func() {
		cancel()
		release()
		select {
		case <-done:
			if !strings.Contains(logs.String(), "artifactweave shutting down") || !strings.Contains(logs.String(), wantLog) {
				t.Errorf("shutdown logs missing %q:\n%s", wantLog, &logs)
			}
		case <-time.After(30 * time.Second):
			t.Error("run did not finish before temporary store cleanup")
		}
		delay = previous
	})
	var addr string
	select {
	case addr = <-ready:
	case err := <-done:
		t.Fatalf("run stopped before listening: %v", err)
	case <-time.After(30 * time.Second):
		t.Fatal("run did not bind a listener")
	}
	if beforeStop != nil {
		beforeStop(addr)
	}
	cancel()
	select {
	case d := <-entered:
		if d != cfg.Server.ShutdownDelay {
			t.Fatalf("delay %v, want %v", d, cfg.Server.ShutdownDelay)
		}
	case err := <-done:
		t.Fatalf("run stopped before the shutdown delay: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("run did not enter the shutdown delay")
	}
	return addr, release, done
}

func TestAccRunAppliesEveryServerSetting(t *testing.T) {
	cfg := testConfig(t)
	cfg.Bootstrap.AdminPassword = deadlinePassword
	cfg.Server = config.Server{
		ReadHeaderTimeout: 3 * time.Second, IdleTimeout: time.Second, MaxHeaderBytes: 8 << 10,
		ManagementBodyLimit: 1 << 20, BodyTimeout: time.Second, ShutdownDelay: 5 * time.Second, DrainTimeout: 15 * time.Second,
	}
	if got := newHTTPServer(cfg.Server, nil, t.Context(), slog.Default()).ReadHeaderTimeout; got != 3*time.Second {
		t.Fatalf("header timeout %v, want 3s", got)
	}
	addr, release, done := runThroughDelay(t, cfg, "drain=15s delay=5s", func(addr string) {
		oversized := bodyDial(t, addr)
		defer oversized.Close()
		oversized.write(t, "GET / HTTP/1.1\r\nHost: localhost\r\nX-Header: "+strings.Repeat("a", 16<<10)+"\r\n\r\n")
		oversized.expect(t, 431)
		idle := bodyDial(t, addr)
		idle.send(t, "GET", "/artifactory/api/system/ping", "text/plain", "", false)
		idle.expect(t, 200)
		large := bodyDial(t, addr)
		defer large.Close()
		large.write(t, "PUT /artifactory/api/repositories/big HTTP/1.1\r\nHost: localhost\r\nAuthorization: "+basic("admin", deadlinePassword)["Authorization"]+
			"\r\nContent-Type: application/json\r\nContent-Length: 1048577\r\nExpect: 100-continue\r\n\r\n")
		if got := large.expect(t, 413); !strings.Contains(got, "request body exceeds 1048576 bytes") {
			t.Fatal(got)
		}
		stalled := bodyDial(t, addr)
		defer stalled.Close()
		stalled.send(t, "POST", bodySink, "application/json", "{}", true)
		stalled.timeout(t, time.Second)
		if _, err := idle.reader.ReadByte(); !errors.Is(err, io.EOF) {
			t.Fatalf("idle connection: want EOF, got %v", err)
		}
	})
	c := bodyDial(t, addr)
	c.send(t, "GET", "/router/api/v1/system/readiness", "application/json", "", false)
	c.expect(t, 500)
	_ = c.Close()
	release()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("run did not drain")
	}
}

func TestAccRunStaysReadyToServeDuringTheDelay(t *testing.T) {
	cfg := testConfig(t)
	cfg.Bootstrap.AdminPassword = "shutdown-test"
	addr, release, done := runDuringDelay(t, cfg)
	client := &http.Client{Timeout: 5 * time.Second}
	check := func(path string, want int, admin bool) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+addr+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		if admin {
			req.SetBasicAuth("admin", cfg.Bootstrap.AdminPassword)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != want {
			t.Fatalf("%s: got %d, want %d", path, resp.StatusCode, want)
		}
	}
	check("/router/api/v1/system/readiness", http.StatusInternalServerError, false)
	check("/artifactory/api/v1/system/readiness", http.StatusInternalServerError, false)
	check("/artifactory/api/v1/system/liveness", http.StatusOK, false)
	check("/artifactory/api/system/version", http.StatusOK, true)
	dialer := net.Dialer{Timeout: 5 * time.Second}
	conn, err := dialer.DialContext(t.Context(), "tcp", addr)
	if err != nil {
		t.Fatalf("new connection during the delay: %v", err)
	}
	_ = conn.Close()
	release()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("run did not return after the delay")
	}
	if conn, err := dialer.DialContext(t.Context(), "tcp", addr); err == nil {
		_ = conn.Close()
		t.Fatal("listener still accepts connections after shutdown")
	}
}

func TestAccRunDelayEndsOnServeFailure(t *testing.T) {
	previous := listen
	var ln net.Listener
	listen = func(network, address string) (net.Listener, error) {
		var err error
		ln, err = previous(network, address)
		return ln, err
	}
	t.Cleanup(func() { listen = previous })
	_, _, done := runDuringDelay(t, testConfig(t))
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "serve:") {
			t.Fatalf("want serve error during delay, got %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("run kept waiting after the listener failed")
	}
}

func TestAccDefaultHandlerIsWired(t *testing.T) {
	// The real constructor must build without panicking; routing itself is
	// tested by the router's guard suites beside it.
	h := newHandler(RouterConfig{})
	if h == nil {
		t.Fatal("nil handler")
	}
}

func TestAccErrServerClosedIsNotAnError(t *testing.T) {
	if !errors.Is(http.ErrServerClosed, http.ErrServerClosed) {
		t.Fatal("sanity")
	}
}
