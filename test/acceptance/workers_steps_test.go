package acceptance

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/cucumber/godog"
	"github.com/go-chi/chi/v5"

	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
)

// registerWorkers adds the steps the jf worker scenarios need: a directory
// to scaffold into, since `jf worker init` writes into the directory it
// runs in; a registry on a chosen database, since a saved worker's
// definition, secrets, properties and history are written to its SQL
// tables, optionally with the history on; and a request as a user who is
// not an administrator, for a shared worker. The exit scenarios
// (workers_exit.feature) add an allow-listed host for axios, requests
// that run while the scenario goes on, a kill of the server between two
// steps, and a bound on how long an execution takes to fail.
func (w *world) registerWorkers(sc *godog.ScenarioContext) {
	sc.Step(`^I run jf "([^"]*)" for the blocked remote download$`, w.runBlockedRemoteDownload)
	sc.Step(`^the blocked remote download command fails$`, w.blockedRemoteDownloadFails)
	sc.Step(`^an empty directory "([^"]*)"$`, w.emptyDirectory)
	sc.Step(`^the registry is running on "(sqlite|postgres)"$`, w.startOn)
	sc.Step(`^the registry is running on "(sqlite|postgres)" with the workers history$`, w.startOnWithHistory)
	sc.Step(`^I (POST|PUT) "([^"]*)" as "([^"]*)" with password "([^"]*)" with body:$`, w.sendAs)
	sc.Step(`^the registry will run with "([^"]*)" set to "([^"]*)"$`, w.willRunWith)
	sc.Step(`^an outbound test server is running$`, w.startOutbound)
	sc.Step(`^within (\d+) seconds the outbound test server has held (\d+) requests?$`, w.outboundHeld)
	sc.Step(`^the outbound test server lets its held requests go$`, w.releaseOutbound)
	sc.Step(`^I POST "([^"]*)" as admin in the background with body:$`, w.postInBackground)
	sc.Step(`^the registry is killed and restarts on the same data$`, w.killAndRestart)
	sc.Step(`^I POST "([^"]*)" as admin and it is answered within (\d+) seconds, with body:$`, w.postTimed)
	sc.Step(`^I POST "([^"]*)" as admin (\d+) times, each answered (\d+), with body:$`, w.postRepeatedly)
	sc.Step(`^I POST "([^"]*)" as admin (\d+) times at once, each answered (\d+), with body:$`, w.postConcurrently)
	sc.Step(`^within (\d+) seconds POST "([^"]*)" as admin answers (\d+) with body:$`, w.eventuallyPost)
	sc.Step(
		`^within (\d+) seconds GET "([^"]*)" shows "([^"]*)" and worker "([^"]*)" records two successful executions$`,
		w.waitForWorkerRecoveryHistory,
	)
	sc.Step(`^the response is a JSON array of (\d+) entries$`, w.arrayLen)
	sc.Step(`^the server log does not contain "([^"]*)"$`, w.logLacks)
	sc.Step(`^I keep the JSON path "([^"]*)" of the response as "([^"]*)"$`, w.keepJSONPath)
}

// startOnWithHistory starts the registry on backend with the execution
// history enabled, which is off by default as in 7.x.
func (w *world) startOnWithHistory(backend string) error {
	w.env = append(w.env, "ARTIFACTWEAVE_WORKERS_HISTORY_ENABLED=true")
	return w.startOn(backend)
}

// sendAs sends a body as a user other than admin: a signed-in user who
// may run only shared workers.
func (w *world) sendAs(method, path, user, password string, body *godog.DocString) error {
	return w.send(method, w.expand(path), w.expand(body.Content), func(r *http.Request) {
		r.SetBasicAuth(user, password)
	})
}

// emptyDirectory creates name among the scenario's files.
func (w *world) emptyDirectory(name string) error {
	dir, err := w.filesDir()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Join(dir, name), 0o750); err != nil {
		return fmt.Errorf("create %s: %w", name, err)
	}
	return nil
}

// startOn starts the registry on backend: SQLite in its data directory, or
// a scratch database of the PostgreSQL container sqltest runs. It stops a
// registry a feature's Background started first, so a scenario of a
// feature that starts one for every scenario can run on both databases
// without leaving the first process running.
func (w *world) startOn(backend string) error {
	w.stop()
	w.env = append(w.env, "ARTIFACTWEAVE_DATABASE_DRIVER="+backend, "ARTIFACTWEAVE_DATABASE_DSN=")
	if backend == "postgres" {
		dsn := sqltest.ScratchDSN(w.t, sqltest.PostgresDSN(w.t))
		w.env = append(w.env, "ARTIFACTWEAVE_DATABASE_DSN="+dsn)
	}
	return w.start()
}

// willRunWith sets a variable, its value expanded, in the environment of
// the registry the scenario starts next.
func (w *world) willRunWith(name, value string) error {
	w.env = append(w.env, name+"="+w.expand(value))
	return nil
}

// outboundServer is a host a worker's axios may be allowed to reach. The
// policy always refuses loopback, so it listens on an address of this
// machine that is not loopback and is allow-listed by its exact origin,
// the one form an allow-list entry may resolve to a private address with
// (decision 0026, Outbound network). GET /hello answers at once; GET /hold
// is counted and held until the scenario lets it go, so a scenario knows a
// worker is running and keeps its helper busy.
type outboundServer struct {
	srv     *http.Server
	origin  string
	release chan struct{}
	once    sync.Once
	mu      sync.Mutex
	held    int
}

// startOutbound starts the scenario's outbound host; its origin is
// {outbound}.
func (w *world) startOutbound() error {
	ip, err := nonLoopbackIPv4()
	if err != nil {
		return err
	}
	l, err := net.Listen("tcp", net.JoinHostPort(ip.String(), "0"))
	if err != nil {
		return fmt.Errorf("listen on %s: %w", ip, err)
	}
	o := &outboundServer{origin: "http://" + l.Addr().String(), release: make(chan struct{})}
	r := chi.NewRouter()
	r.Get("/hello", func(rw http.ResponseWriter, _ *http.Request) {
		rw.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(rw, `{"reached":"outbound"}`)
	})
	r.Get("/hold", func(rw http.ResponseWriter, req *http.Request) {
		o.mu.Lock()
		o.held++
		o.mu.Unlock()
		select {
		case <-o.release:
		case <-req.Context().Done():
			return
		}
		rw.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(rw, `{"held":"released"}`)
	})
	o.srv = &http.Server{Handler: r, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = o.srv.Serve(l) }()
	w.outbound = o
	if w.vars == nil {
		w.vars = map[string]string{}
	}
	w.vars["outbound"] = o.origin
	w.closers = append(w.closers, func() {
		o.letGo()
		_ = o.srv.Close()
	})
	return nil
}

func (o *outboundServer) letGo() { o.once.Do(func() { close(o.release) }) }

func (o *outboundServer) heldRequests() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.held
}

// nonLoopbackIPv4 returns an IPv4 address of an interface that is up and
// not loopback or link-local, which every CI runner and workstation with
// a network has.
func nonLoopbackIPv4() (net.IP, error) {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil, fmt.Errorf("list interfaces: %w", err)
	}
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			n, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			if ip := n.IP.To4(); ip != nil && !ip.IsLoopback() && !ip.IsLinkLocalUnicast() {
				return ip, nil
			}
		}
	}
	return nil, errors.New("no network interface has an IPv4 address that is not loopback or link-local: " +
		"the allow-listed host needs one, because workers never reach loopback")
}

// outboundHeld waits until the outbound host has held want requests.
func (w *world) outboundHeld(seconds, want int) error {
	if w.outbound == nil {
		return errors.New("no outbound test server is running")
	}
	deadline := time.Now().Add(time.Duration(seconds) * time.Second)
	for {
		held := w.outbound.heldRequests()
		if held == want {
			return nil
		}
		if held > want || time.Now().After(deadline) {
			return fmt.Errorf("the outbound test server has held %d requests, want %d", held, want)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// releaseOutbound answers every held request and every later one at once.
func (w *world) releaseOutbound() error {
	if w.outbound == nil {
		return errors.New("no outbound test server is running")
	}
	w.outbound.letGo()
	return nil
}

// postInBackground sends a request the scenario does not wait for, such
// as an execution that holds the only helper. Its answer, or the error of
// a server killed under it, is dropped; the scenario's end waits for it.
func (w *world) postInBackground(path string, body *godog.DocString) error {
	req, err := http.NewRequestWithContext(w.t.Context(), http.MethodPost, w.url+w.expand(path),
		strings.NewReader(w.expand(body.Content)))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.SetBasicAuth("admin", testAdminPassword)
	done := make(chan struct{})
	go func() {
		defer close(done)
		resp, err := http.DefaultClient.Do(req)
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
		}
	}()
	w.closers = append(w.closers, func() { <-done })
	return nil
}

// killAndRestart kills the server without warning, as a crash would, and
// starts the same command again, so the data directory, database, port
// and environment are unchanged. Unlike restart, nothing is handed back:
// whatever the server was doing is lost mid-way.
func (w *world) killAndRestart() error {
	if w.server == nil {
		return errors.New("the registry is not running")
	}
	args, env := w.server.Args, w.server.Env
	if err := w.server.Process.Kill(); err != nil {
		return fmt.Errorf("kill the registry: %w", err)
	}
	// A helper process the killed server started may still hold its
	// standard error open for a moment.
	w.server.WaitDelay = 10 * time.Second
	_ = w.server.Wait()
	w.server = exec.Command(args[0], args[1:]...)
	w.server.Env, w.server.Stderr = env, &w.stderr
	if err := w.server.Start(); err != nil {
		return err
	}
	return w.waitReady()
}

// postTimed sends a request as admin and fails unless it is answered
// within seconds, for a limit whose bound the scenario states.
func (w *world) postTimed(path string, seconds int, body *godog.DocString) error {
	start := time.Now()
	if err := w.sendAsAdmin(http.MethodPost, path, body); err != nil {
		return err
	}
	if took := time.Since(start); took > time.Duration(seconds)*time.Second {
		return fmt.Errorf("answered %d after %s, want within %d s: %s", w.status, took.Round(time.Millisecond), seconds, w.body)
	}
	return nil
}

// postRepeatedly sends the same request n times, each of which must be
// answered with want.
func (w *world) postRepeatedly(path string, n, want int, body *godog.DocString) error {
	for i := range n {
		if err := w.sendAsAdmin(http.MethodPost, path, body); err != nil {
			return err
		}
		if w.status != want {
			return fmt.Errorf("request %d of %d answered %d, want %d: %s", i+1, n, w.status, want, w.body)
		}
	}
	return nil
}

// postConcurrently sends the same request n times at once, each of which
// must be answered with want, for triggers that race each other.
func (w *world) postConcurrently(path string, n, want int, body *godog.DocString) error {
	url, content := w.url+w.expand(path), w.expand(body.Content)
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			req, err := http.NewRequestWithContext(w.t.Context(), http.MethodPost, url, strings.NewReader(content))
			if err != nil {
				errs[i] = err
				return
			}
			req.Header.Set("Content-Type", "application/json")
			req.SetBasicAuth("admin", testAdminPassword)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				errs[i] = err
				return
			}
			b, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode != want {
				errs[i] = fmt.Errorf("request %d answered %d, want %d: %s", i+1, resp.StatusCode, want, b)
			}
		})
	}
	wg.Wait()
	return errors.Join(errs...)
}

// eventuallyPost resends a request until it is answered with want, or
// seconds have gone, for a refusal that lifts after a while.
func (w *world) eventuallyPost(seconds int, path string, want int, body *godog.DocString) error {
	deadline := time.Now().Add(time.Duration(seconds) * time.Second)
	for {
		err := w.sendAsAdmin(http.MethodPost, path, body)
		if err == nil {
			err = w.statusIs(want)
		}
		if err == nil || time.Now().After(deadline) {
			return err
		}
		time.Sleep(500 * time.Millisecond)
	}
}

// waitForWorkerRecoveryHistory uses the second artifact's existing budget
// for both observations. The property commits before the worker's script
// returns, and the engine records history after the return.
func (w *world) waitForWorkerRecoveryHistory(seconds int, propertyPath, stamp, worker string) error {
	ctx, cancel := context.WithTimeout(w.t.Context(), time.Duration(seconds)*time.Second)
	defer cancel()
	if w.outbound == nil {
		return errors.New("no outbound test server is running")
	}
	if err := pollWorkerRecovery(ctx, func() (bool, error) {
		if err := w.getWorkerRecoveryEvidence(ctx, propertyPath); err != nil {
			return false, err
		}
		held := w.outbound.heldRequests()
		if held > 2 {
			return false, fmt.Errorf("outbound server held %d requests, want the crash holder and second execution", held)
		}
		return held == 2 && w.status == http.StatusOK && w.bodyContains(stamp) == nil, nil
	}); err != nil {
		return fmt.Errorf("second stamp %q and held execution: %w; status %d; body: %s", stamp, err, w.status, w.body)
	}
	historyPath := "/worker/api/v1/execution_history?workerKey=" + url.QueryEscape(worker)
	count, err := w.successfulWorkerHistory(ctx, historyPath)
	if err != nil {
		return err
	}
	if count != 1 {
		return fmt.Errorf("second artifact is stamped but its execution is held: history has %d entries, want 1: %s", count, w.body)
	}
	w.t.Logf("worker %s stamped the second artifact while its execution was held and history had one success", worker)
	w.outbound.letGo()

	if err := pollWorkerRecovery(ctx, func() (bool, error) {
		count, err = w.successfulWorkerHistory(ctx, historyPath)
		if err != nil {
			return false, err
		}
		if count > 2 {
			return false, fmt.Errorf("history has %d successful entries, want exactly 2", count)
		}
		return count == 2, nil
	}); err != nil {
		return fmt.Errorf("worker %s history has %d successful entries, want exactly 2: %w; body: %s", worker, count, err, w.body)
	}
	w.t.Logf("worker %s published both successful executions after the second run was released", worker)
	return nil
}

func pollWorkerRecovery(ctx context.Context, check func() (bool, error)) error {
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	for ctx.Err() == nil {
		ready, err := check()
		if err != nil {
			return err
		}
		if ready {
			break
		}
		select {
		case <-ctx.Done():
		case <-ticker.C:
		}
	}
	return ctx.Err()
}

func (w *world) getWorkerRecoveryEvidence(ctx context.Context, path string) error {
	return w.sendContext(ctx, http.MethodGet, w.expand(path), "", func(r *http.Request) {
		r.SetBasicAuth("admin", w.adminPassword())
	})
}

func (w *world) successfulWorkerHistory(ctx context.Context, path string) (int, error) {
	if err := w.getWorkerRecoveryEvidence(ctx, path); err != nil {
		return 0, err
	}
	if err := w.statusIs(http.StatusOK); err != nil {
		return 0, err
	}
	var entries []struct {
		Status  string `json:"executionStatus"`
		TraceID string `json:"traceId"`
	}
	if err := json.Unmarshal(w.body, &entries); err != nil {
		return 0, fmt.Errorf("decode worker execution history: %w; body: %s", err, w.body)
	}
	if entries == nil {
		return 0, fmt.Errorf("worker execution history is not an array: %s", w.body)
	}
	seen := make(map[string]bool, len(entries))
	for _, entry := range entries {
		if entry.Status != "STATUS_SUCCESS" || entry.TraceID == "" || seen[entry.TraceID] {
			return 0, fmt.Errorf("worker history contains a failed, incomplete or duplicate execution: %s", w.body)
		}
		seen[entry.TraceID] = true
	}
	return len(entries), nil
}

// arrayLen checks that the response is a JSON array of want entries, such
// as the bare array the execution history answers.
func (w *world) arrayLen(want int) error {
	var list []json.RawMessage
	if err := json.Unmarshal(w.body, &list); err != nil {
		return fmt.Errorf("the response is not a JSON array: %w; body: %s", err, w.body)
	}
	if len(list) != want {
		return fmt.Errorf("the response has %d entries, want %d: %s", len(list), want, w.body)
	}
	return nil
}

// logLacks checks that the server never logged unwanted, such as a
// secret's value.
func (w *world) logLacks(unwanted string) error {
	if strings.Contains(w.stderr.String(), unwanted) {
		return fmt.Errorf("the server log contains %q", unwanted)
	}
	return nil
}

// keepJSONPath keeps the string at a dotted path of the response, such as
// "4.traceId", the oldest of five history entries, which keepOutputField
// cannot reach because it takes the first object's field.
func (w *world) keepJSONPath(path, name string) error {
	v, err := w.jsonField(path)
	if err != nil {
		return err
	}
	s, ok := v.(string)
	if !ok || s == "" {
		return fmt.Errorf("field %q is %#v, want a string", path, v)
	}
	if w.vars == nil {
		w.vars = map[string]string{}
	}
	w.vars[name] = s
	return nil
}
