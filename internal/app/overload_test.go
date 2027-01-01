package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/app/adapters/sql/postgres"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/aql"
	artmodel "github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	artport "github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/platform/apilimit"
	"github.com/weaveplatform/artifactweave/internal/platform/observe/observetest"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
	"github.com/weaveplatform/artifactweave/test/server/support"
)

const (
	loadPassword = "Overload-fixture-7"
	loadAQL      = "/artifactory/api/search/aql"
	loadQuery    = `items.find({"repo":"overload-local"})`
	loadVersion  = "/artifactory/api/system/version"
	loadRecovery = "/artifactory/api/artifactweave/api-restrictions/admin"
	loadRepo     = "/artifactory/overload-local/"
)

// Each hold is consumed once, before entering the database. Holding a write
// transaction instead would serialize SQLite writers before they reach the gate.
type loadHold struct {
	key              string
	entered, release chan struct{}
}

type gatedStore struct {
	RouterStore
	next atomic.Pointer[loadHold]
}

type gatedItems struct {
	artport.ItemStore
	gate *gatedStore
}

func (g *gatedStore) Items() artport.ItemStore {
	return gatedItems{g.RouterStore.Items(), g}
}

func (g *gatedStore) wait(ctx context.Context, key string) {
	h := g.next.Load()
	if h == nil || h.key != key || !g.next.CompareAndSwap(h, nil) {
		return
	}
	close(h.entered)
	select {
	case <-h.release:
	case <-ctx.Done():
	}
}

func (i gatedItems) Get(ctx context.Context, key string, cached bool, path string) (artmodel.Item, error) {
	if key == "overload-local" {
		i.gate.wait(ctx, path)
	}
	return i.ItemStore.Get(ctx, key, cached, path)
}

func (i gatedItems) Search(ctx context.Context, q *aql.Query, o aql.Options) ([]aql.Hit, error) {
	i.gate.wait(ctx, loadAQL)
	return i.ItemStore.Search(ctx, q, o)
}

type loadClient struct {
	url, password string
	gate          *gatedStore
}

type loadAnswer struct {
	status int
	header http.Header
	body   string
	err    error
}

func (a loadAnswer) want(t *testing.T, status int) {
	t.Helper()
	if a.err != nil || a.status != status {
		t.Fatalf("want HTTP %d, got %d: %.240s (%v)", status, a.status, a.body, a.err)
	}
}

func (c loadClient) send(ctx context.Context, method, path, user, body string) loadAnswer {
	req, err := http.NewRequestWithContext(ctx, method, c.url+path, strings.NewReader(body))
	if err != nil {
		return loadAnswer{err: err}
	}
	if user != "" {
		req.SetBasicAuth(user, c.password)
		support.SignInOver(http.DefaultClient, req)
	}
	if path == loadAQL {
		req.Header.Set("Content-Type", "text/plain")
	} else if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return loadAnswer{err: err}
	}
	defer func() { _ = res.Body.Close() }()
	data, err := io.ReadAll(res.Body)
	return loadAnswer{res.StatusCode, res.Header, string(data), err}
}

func overloadServer(t *testing.T, driver string, permits int) loadClient {
	t.Helper()
	cfg := testConfig(t)
	cfg.Bootstrap.AdminPassword = loadPassword
	cfg.Listen = "127.0.0.1:0"
	cfg.Metrics.Enabled = true
	cfg.API.MaxConcurrent, cfg.API.ExpensiveConcurrent, cfg.API.ExpensivePrincipalConcurrent = permits, 2, 1
	if driver == "postgres" {
		cfg.Database.Driver, cfg.Database.DSN = driver, sqltest.ScratchDSN(t, sqltest.PostgresDSN(t))
	}
	g := new(gatedStore)
	before := newHandler
	newHandler = func(c RouterConfig) http.Handler { g.RouterStore = c.Store; c.Store = g; return NewRouter(c) }
	ctx, cancel := context.WithCancel(t.Context())
	ready := make(chan string, 1)
	done := make(chan struct{})
	var runErr error
	go func() { defer close(done); runErr = run(ctx, cfg, slog.New(slog.DiscardHandler), ready) }()
	t.Cleanup(func() {
		cancel()
		<-done
		newHandler = before
		if runErr != nil {
			t.Error(runErr)
		}
	})
	client := loadClient{password: loadPassword, gate: g}
	select {
	case addr := <-ready:
		client.url = "http://" + addr
	case <-done:
		t.Fatalf("server stopped before ready: %v", runErr)
	}
	client.send(ctx, http.MethodPut, "/artifactory/api/repositories/overload-local", "admin", `{"rclass":"local","packageType":"generic"}`).want(t, 200)
	for n := 1; n <= 4; n++ {
		key := fmt.Sprintf("held-%d", n)
		client.send(ctx, http.MethodPut, loadRepo+key, "admin", key).want(t, 201)
	}
	for _, name := range []string{"alice", "bob", "carol"} {
		body := fmt.Sprintf(`{"username":%q,"email":"%s@example.org","password":%q}`, name, name, loadPassword)
		client.send(ctx, http.MethodPost, "/access/api/v2/users", "admin", body).want(t, 201)
	}
	return client
}

func checkLoadClass(t *testing.T, method, path, want string) {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), method, path, nil)
	if got := newLimitOptions(nil).cost(req); got != want {
		t.Fatalf("%s %s class %s, want %s", method, path, got, want)
	}
}

func (c loadClient) hold(t *testing.T, key, user string) func() loadAnswer {
	t.Helper()
	method, path, body := http.MethodGet, loadRepo+key, ""
	if key == loadAQL {
		method, path, body = http.MethodPost, key, loadQuery
	}
	h := &loadHold{key, make(chan struct{}), make(chan struct{})}
	c.gate.next.Store(h)
	release := sync.OnceFunc(func() { close(h.release) })
	t.Cleanup(release)
	result := make(chan loadAnswer, 1)
	go func() { result <- c.send(t.Context(), method, path, user, body) }()
	select {
	case <-h.entered:
		return func() loadAnswer { release(); return <-result }
	case a := <-result:
		t.Fatalf("%s did not reach store: %d %.180s %v", key, a.status, a.body, a.err)
	case <-time.After(15 * time.Second):
		t.Fatalf("no store call for %s", key)
	}
	return nil
}

func checkLoadRefusal(t *testing.T, a loadAnswer, expensive bool) {
	t.Helper()
	a.want(t, 429)
	if a.header.Get("Retry-After") != "1" || !strings.Contains(a.body, "API concurrent work limit exceeded") {
		t.Fatalf("concurrency refusal: %v %s", a.header, a.body)
	}
	policy := a.header.Get("RateLimit-Policy")
	if expensive {
		if !strings.HasPrefix(policy, `"expensive";`) {
			t.Errorf("expensive policy: %q", policy)
		}
	} else if policy != "" || a.header.Get("RateLimit") != "" {
		t.Errorf("ingress has rate headers: %v", a.header)
	}
}

func (c loadClient) holdDownloads(t *testing.T) func(*testing.T) {
	t.Helper()
	var releases []func() loadAnswer
	for n := 1; n <= 4; n++ {
		releases = append(releases, c.hold(t, fmt.Sprintf("held-%d", n), "admin"))
	}
	return func(t *testing.T) {
		t.Helper()
		for i, release := range releases {
			a := release()
			a.want(t, 200)
			if a.body != fmt.Sprintf("held-%d", i+1) {
				t.Fatalf("download %d: %q", i+1, a.body)
			}
		}
	}
}

func (c loadClient) metrics(t *testing.T) {
	t.Helper()
	for _, path := range []string{metricsPath, distributionMetricsPath} {
		checkLoadClass(t, http.MethodGet, path, costTelemetry)
		a := c.send(t.Context(), http.MethodGet, path, "admin", "")
		a.want(t, 200)
		if len(observetest.Parse(t, a.body).Names()) == 0 {
			t.Fatalf("empty scrape at %s", path)
		}
	}
}

func TestAccOverloadAnswersWhilePermitsAreHeld(t *testing.T) {
	checkLoadClass(t, http.MethodGet, loadRepo+"held-1", costOrdinary)
	probes := exemptProbePaths(t)
	if len(probes) != 11 {
		t.Fatalf("got %d probes", len(probes))
	}
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			c := overloadServer(t, driver, 4)
			idle := map[string]loadAnswer{}
			for _, p := range probes {
				idle[p] = c.send(t.Context(), http.MethodGet, p, "", "")
				idle[p].want(t, 200)
			}
			c.metrics(t)
			recovery := c.send(t.Context(), http.MethodGet, loadRecovery, "admin", "")
			if recovery.err != nil || recovery.status == 429 || recovery.status >= 500 {
				t.Fatalf("idle recovery: %+v", recovery)
			}
			release := c.holdDownloads(t)
			t.Run("refused", func(t *testing.T) {
				for _, user := range []string{"admin", ""} {
					checkLoadRefusal(t, c.send(t.Context(), http.MethodGet, loadVersion, user, ""), false)
				}
			})
			t.Run("probes", func(t *testing.T) {
				for range 3 {
					for _, p := range probes {
						a := c.send(t.Context(), http.MethodGet, p, "", "")
						a.want(t, idle[p].status)
						if a.body != idle[p].body || a.header.Get("RateLimit-Policy") != "" {
							t.Errorf("probe %s under load: %q vs idle %q, policy %q", p, a.body, idle[p].body, a.header.Get("RateLimit-Policy"))
						}
					}
				}
			})
			t.Run("metrics_and_recovery", func(t *testing.T) {
				for range 3 {
					c.metrics(t)
				}
				a := c.send(t.Context(), http.MethodGet, loadRecovery, "admin", "")
				a.want(t, recovery.status)
				if !strings.Contains(a.header.Get("RateLimit"), `"recovery"`) {
					t.Fatalf("recovery headers: %v", a.header)
				}
			})
			t.Run("permits_return", func(t *testing.T) { release(t); c.holdDownloads(t)(t) })
		})
	}
}

func TestAccOverloadExpensiveLane(t *testing.T) {
	checkLoadClass(t, http.MethodPost, loadAQL, costExpensive)
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			c := overloadServer(t, driver, 16)
			query := func(user string) loadAnswer { return c.send(t.Context(), http.MethodPost, loadAQL, user, loadQuery) }
			alice := c.hold(t, loadAQL, "alice")
			checkLoadRefusal(t, query("alice"), true)
			bob := c.hold(t, loadAQL, "bob")
			checkLoadRefusal(t, query("carol"), true)
			for _, user := range []string{"alice", "carol"} {
				c.send(t.Context(), http.MethodGet, loadVersion, user, "").want(t, 200)
			}
			alice().want(t, 200)
			bob().want(t, 200)
			query("carol").want(t, 200)
		})
	}
}

type deadlineStore struct {
	RouterStore
	entered chan struct{}
	ended   chan error
	armed   atomic.Bool
}

type deadlineRepos struct {
	artport.RepoStore
	gate *deadlineStore
}

func (s *deadlineStore) Repos() artport.RepoStore { return deadlineRepos{s.RouterStore.Repos(), s} }

func (s deadlineRepos) Page(ctx context.Context, listing artport.RepoListing) (artport.RepoPage, error) {
	if !s.gate.armed.CompareAndSwap(true, false) {
		return s.RepoStore.Page(ctx, listing)
	}
	close(s.gate.entered)
	<-ctx.Done()
	s.gate.ended <- ctx.Err()
	return artport.RepoPage{}, ctx.Err()
}

func TestAccExpensiveDeadlineFreesItsPermit(t *testing.T) {
	const path = "/artifactory/api/repositories"
	checkLoadClass(t, http.MethodGet, path, costExpensive)
	gate := &deadlineStore{entered: make(chan struct{}), ended: make(chan error, 1)}
	gate.armed.Store(true)
	w := newItemWorld(t, false, func(c *RouterConfig) {
		o := apilimit.Default()
		o.ExpensiveConcurrent, o.ExpensivePrincipalConcurrent, o.ExpensiveTimeout = 1, 1, time.Second
		var err error
		c.RequestLimits, err = apilimit.New(budgets(c), o, nil)
		if err != nil {
			t.Fatal(err)
		}
		gate.RouterStore, c.Store = c.Store, gate
	})
	server := httptest.NewServer(w.h)
	defer server.Close()
	client := loadClient{url: server.URL, password: "pw"}
	read := func() loadAnswer { return client.send(t.Context(), http.MethodGet, path, "admin", "") }
	done := make(chan loadAnswer, 1)
	go func() { done <- read() }()
	select {
	case <-gate.entered:
	case a := <-done:
		t.Fatalf("Page not reached: %+v", a)
	case <-time.After(10 * time.Second):
		t.Fatal("no repository Page call")
	}
	checkLoadRefusal(t, read(), true)
	a := <-done
	a.want(t, 500)
	if err := <-gate.ended; !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("store saw %v", err)
	}
	if !strings.Contains(a.body, `"errors"`) {
		t.Fatalf("missing Artifactory envelope: %s", a.body)
	}
	read().want(t, 200)
}

func loadBudgetStore(t *testing.T, driver string) apilimit.Store {
	t.Helper()
	if driver == "sqlite" {
		return limitStores(t)["sqlite"]
	}
	db, err := postgres.Open(t.Context(), sqltest.ScratchDSN(t, sqltest.PostgresDSN(t)), postgres.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestAccAdmissionCountsExactlyUnderConcurrentClients(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			store := loadBudgetStore(t, driver)
			now := time.Date(2026, 10, 28, 12, 0, 15, 0, time.UTC)
			w := newItemWorld(t, false, func(c *RouterConfig) {
				o := apilimit.Default()
				o.PrincipalPerMinute, o.MaxConcurrent, o.BudgetTimeout = 16, 4096, 5*time.Second
				var err error
				c.RequestLimits, err = apilimit.New(store, o, func() time.Time { return now })
				if err != nil {
					t.Fatal(err)
				}
			})
			server := httptest.NewServer(w.h)
			defer server.Close()
			c := loadClient{url: server.URL, password: "pw"}
			start := make(chan struct{})
			results := make(chan loadAnswer, 64)
			for range 64 {
				go func() { <-start; results <- c.send(t.Context(), http.MethodGet, loadVersion, "admin", "") }()
			}
			close(start)
			counts := map[int]int{}
			for range 64 {
				a := <-results
				counts[a.status]++
				if a.err != nil {
					t.Error(a.err)
				}
				if a.status == 429 &&
					(a.header.Get("Retry-After") == "" || !strings.Contains(a.header.Get("RateLimit"), "r=0") || a.header.Get("RateLimit-Policy") != `"api";q=16;w=60`) {
					t.Errorf("rate refusal: %v", a.header)
				}
			}
			if counts[200] != 16 || counts[429] != 48 || len(counts) != 2 {
				t.Fatalf("HTTP counts: %v", counts)
			}
			t.Logf("HTTP counts: %v", counts)
		})
	}
}
