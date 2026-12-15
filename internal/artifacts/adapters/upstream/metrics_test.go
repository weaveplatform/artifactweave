package upstream

import (
	"context"
	"encoding/pem"
	"errors"
	"net"
	"net/http"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"go.opentelemetry.io/otel/metric"

	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/upstream/fakeupstream"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote/source"
	"github.com/weaveplatform/artifactweave/internal/platform/observe"
	"github.com/weaveplatform/artifactweave/internal/platform/observe/observetest"
	"github.com/weaveplatform/artifactweave/internal/platform/revocation/revocationtest"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
)

func requestMetrics(t *testing.T) (*remote.Recorder, func() observetest.Families) {
	t.Helper()
	tel := storekit.Get[*observe.Telemetry](t)(observe.New(observe.Options{Enabled: true}))
	t.Cleanup(func() { storekit.Must(t, tel.Shutdown(context.Background())) })
	m := tel.Meters().Meter("upstream-test")
	recorder := &remote.Recorder{
		Active:      storekit.Get[metric.Int64UpDownCounter](t)(m.Int64UpDownCounter("artifactweave.upstream.active_requests")),
		Duration:    storekit.Get[metric.Float64Histogram](t)(m.Float64Histogram("artifactweave.upstream.request.duration", metric.WithUnit("s"))),
		Requests:    storekit.Get[metric.Int64Counter](t)(m.Int64Counter("artifactweave.upstream.requests")),
		Transitions: storekit.Get[metric.Int64Counter](t)(m.Int64Counter("artifactweave.remote.offline.transitions")),
	}
	_, err := m.Int64ObservableGauge("artifactweave.remote.offline", metric.WithInt64Callback(recorder.ObserveOffline))
	storekit.Must(t, err)
	return recorder, func() observetest.Families {
		t.Helper()
		var text strings.Builder
		storekit.Must(t, tel.WriteText(t.Context(), &text, nil))
		return observetest.Parse(t, text.String())
	}
}

func TestUnitRequestOutcomes(t *testing.T) {
	recorder, scrape := requestMetrics(t)
	opts := remote.Options{Recorder: recorder}
	s := fakeupstream.New(t, fakeupstream.Options{})
	barrier := new(fakeupstream.Barrier)
	s.Set("/slow", fakeupstream.Resource{Fault: fakeupstream.Fault{BeforeHeaders: barrier}})
	s.Set("/redirect", fakeupstream.Resource{Redirect: "/ok"})
	s.Set("/ok", fakeupstream.Resource{Body: []byte("ok")})
	s.Set("/fail", fakeupstream.Resource{Status: http.StatusBadGateway})
	c := clientFor(t, repo.Config{URL: s.URL}, opts)
	for _, path := range []string{"redirect", "fail", "absent"} {
		res := getFor(t, c, path)
		storekit.Must(t, res.Body.Close())
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	result := make(chan error, 1)
	go func() {
		res, err := c.Do(ctx, remote.Request{Method: http.MethodGet, Path: "slow"})
		if res != nil {
			_ = res.Body.Close()
		}
		result <- err
	}()
	labels := map[string]string{"repo": "remote"}
	select {
	case <-barrier.Reached():
		if v, ok := scrape().Value("artifactweave_upstream_active_requests", labels); !ok || v != 1 {
			t.Fatal("missing active request")
		}
	case err := <-result:
		t.Fatalf("request finished before headers: %v", err)
	}
	cancel()
	storekit.WantErr(t, <-result, context.Canceled)
	slow := clientFor(t, repo.Config{URL: s.URL, SocketTimeoutMillis: ptr(40)}, opts)
	_, err := slow.Do(t.Context(), remote.Request{Method: http.MethodGet, Path: "slow"})
	storekit.WantErr(t, err, context.DeadlineExceeded)
	barrier.Release()
	s.Close()
	refused := clientFor(t, repo.Config{URL: s.URL}, opts)
	_, err = refused.Do(t.Context(), remote.Request{Method: http.MethodGet, Path: "ok"})
	if !errors.Is(err, remote.ErrConnection) {
		t.Fatal(err)
	}
	f := scrape()
	for _, outcome := range []string{"2xx", "3xx", "4xx", "5xx", "cancelled", "timeout", "error"} {
		if v, ok := f.Value("artifactweave_upstream_requests_total", map[string]string{"repo": "remote", "outcome": outcome}); !ok || v != 1 {
			t.Errorf("%s: %v (present %t)", outcome, v, ok)
		}
	}
	if v, ok := f.Value("artifactweave_upstream_active_requests", labels); !ok || v != 0 {
		t.Errorf("active requests: %v (present %t)", v, ok)
	}
	if v, ok := f.Value("artifactweave_upstream_request_duration_seconds_count", labels); !ok || v != 7 {
		t.Errorf("duration samples: %v (present %t)", v, ok)
	}
}

func TestUnitRequestOutcomeOnRevocation(t *testing.T) {
	recorder, scrape := requestMetrics(t)
	f := revocationtest.New(t)
	set := f.Load(t)
	server := f.Server(t, chi.NewRouter())
	st := inmem.New()
	c := repo.Config{Key: "remote", Class: repo.Remote, URL: server.URL}
	saveRepo(t, st, c)
	opts := ResolverOptions{Revocation: set, RootCAsPEM: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: f.Root.Cert.Raw})}
	pool := Pool{Recorder: recorder}
	t.Cleanup(pool.Close)
	client := storekit.Get[*Client](t)(pool.Client(c, resolveFor(t, resolverFor(t, st, opts), c)))
	// An unsent request can move to a new pool before its first write.
	// Only the refused TLS exchange counts, with the original security verdict.
	res, err := client.Do(f.RevokeBeforeSend(t, set), remote.Request{Method: http.MethodGet, Path: "item"})
	if res != nil {
		_ = res.Body.Close()
	}
	storekit.WantErr(t, err, remote.ErrSecurity)
	families := scrape()
	if v, ok := families.Value("artifactweave_upstream_requests_total", map[string]string{"repo": c.Key, "outcome": "error"}); !ok || v != 1 {
		t.Fatalf("refused exchanges: %v (present %t)", v, ok)
	}
	if v, ok := families.Value("artifactweave_upstream_request_duration_seconds_count", map[string]string{"repo": c.Key}); !ok || v != 1 {
		t.Fatalf("duration samples: %v (present %t)", v, ok)
	}
}

func TestUnitNTLMUploadCountsOriginExchanges(t *testing.T) {
	recorder, scrape := requestMetrics(t)
	origin := fakeupstream.New(t, fakeupstream.Options{})
	const path = "/objects/batch"
	payload := []byte(`{"operation":"download","objects":[]}`)
	// The fixture restricts this path to POST. Its HEAD response is 405,
	// distinct from both the accepted POST and the proxy's two 407s.
	origin.Set(path, fakeupstream.Resource{Method: http.MethodPost, Body: []byte("accepted"), ExpectedBody: payload})
	options := ntlmFixtureOptions()
	options.Forward = true
	options.ForwardOnly = true
	proxy := fakeupstream.NewNTLMProxy(t, options, origin)
	st := inmem.New()
	p := proxyConfig(t, proxy.URL)
	p.Domain, p.NTHost = "CORP", "ARTIFACTWEAVE"
	putProxy(t, st, "ntlm", p, "proxy-secret")
	c := repo.Config{Key: "remote", Class: repo.Remote, PackageType: repo.GitLFS, URL: origin.URL, Proxy: "ntlm"}
	saveRepo(t, st, c)
	opts := resolveFor(t, resolverFor(t, st, ResolverOptions{}), c)
	opts.Recorder = recorder
	client := clientFor(t, c, opts)
	res, err := client.Do(t.Context(), remote.Request{
		Method: http.MethodPost, Path: "objects/batch", Metadata: true, Body: payload,
		Header: http.Header{"Accept": {"application/vnd.git-lfs+json"}},
	})
	storekit.Must(t, err)
	storekit.Same(t, "response", "accepted", body(t, res))
	storekit.Same(t, "origin HEAD", 1, origin.Count(http.MethodHead, path))
	storekit.Same(t, "origin POST", 1, origin.Count(http.MethodPost, path))
	challenges := 0
	for _, n := range proxy.Negotiations() {
		if !n.Authorized {
			challenges++
		}
	}
	storekit.Same(t, "proxy-only exchanges", 2, challenges)
	f := scrape()
	for _, outcome := range []string{"4xx", "2xx"} {
		if v, ok := f.Value("artifactweave_upstream_requests_total", map[string]string{"repo": c.Key, "outcome": outcome}); !ok || v != 1 {
			t.Fatalf("%s: %v (present %t), want 1", outcome, v, ok)
		}
	}
	if v, ok := f.Value("artifactweave_upstream_request_duration_seconds_count", map[string]string{"repo": c.Key}); !ok || v != 2 {
		t.Fatalf("duration samples: %v (present %t)", v, ok)
	}
	if v, ok := f.Value("artifactweave_upstream_active_requests", map[string]string{"repo": c.Key}); !ok || v != 0 {
		t.Fatalf("active: %v (present %t)", v, ok)
	}
	t.Logf("origin HEAD (405) = 1, origin POST (200) = 1, proxy-only 407 responses = %d, counted 407 responses = 0", challenges)
}

func TestUnitApprovedAddressAttemptsAreCounted(t *testing.T) {
	recorder, scrape := requestMetrics(t)
	s := fakeupstream.New(t, fakeupstream.Options{})
	s.Set("/ok", fakeupstream.Resource{Body: []byte("ok")})
	st := inmem.New()
	c := repo.Config{Key: "remote", Class: repo.Remote, PackageType: repo.Generic, URL: strings.Replace(s.URL, "127.0.0.1", "remote.example", 1)}
	saveRepo(t, st, c)
	resolver := resolverFor(t, st, ResolverOptions{LookupIP: func(context.Context, string) ([]net.IPAddr, error) {
		return []net.IPAddr{{IP: net.ParseIP("::1")}, {IP: net.ParseIP("127.0.0.1")}}, nil
	}})
	p := Pool{Recorder: recorder}
	t.Cleanup(p.Close)
	client := storekit.Get[*Client](t)(p.Client(c, resolveFor(t, resolver, c)))
	res := getFor(t, client, "ok")
	storekit.Same(t, "second address", "ok", body(t, res))
	f := scrape()
	for _, outcome := range []string{"error", "2xx"} {
		if v, ok := f.Value("artifactweave_upstream_requests_total", map[string]string{"repo": c.Key, "outcome": outcome}); !ok || v != 1 {
			t.Errorf("%s: %v (present %t)", outcome, v, ok)
		}
	}
}

func TestUnitRemovedRepositoryStopsReporting(t *testing.T) {
	recorder, scrape := requestMetrics(t)
	st := inmem.New()
	p := remote.Policy{Store: st, Recorder: recorder}
	ordinary := Pool{Recorder: recorder}
	registry := RegistryPool{Recorder: recorder}
	t.Cleanup(ordinary.Close)
	t.Cleanup(registry.Close)
	fixture := newRegistryFixture(t, "")
	cfg := repo.Config{Key: "ordinary", Class: repo.Remote, PackageType: repo.Generic, URL: fixture.server.URL}
	saveRepo(t, st, cfg)
	saveRepo(t, st, fixture.config)
	_, err := ordinary.Client(cfg, remote.Options{})
	storekit.Must(t, err)
	id := storekit.Get[model.SourceIdentity](t)(st.RemoteCache().Source(t.Context(), fixture.config.Key))
	client := storekit.Get[*Registry](t)(registry.Client(fixture.config, id, fixture.options))
	storekit.Must(t, registryGet(t.Context(), client, "image"))
	for _, q := range []repo.Config{cfg, fixture.config} {
		_, err = p.State(t.Context(), source.Request{Repo: q}, "one")
		storekit.Must(t, err)
	}
	check := func(a, b bool) {
		t.Helper()
		f := scrape()
		for key, want := range map[string]bool{cfg.Key: a, fixture.config.Key: b} {
			if _, ok := f.Value("artifactweave_remote_offline", map[string]string{"repo": key}); ok != want {
				t.Fatalf("offline gauge for %s present %t, want %t", key, ok, want)
			}
		}
		if v, ok := f.Value("artifactweave_upstream_requests_total", map[string]string{"repo": fixture.config.Key, "outcome": "2xx"}); !ok || v != 2 {
			t.Fatalf("registry and token requests: %v (present %t)", v, ok)
		}
	}
	check(true, true)
	ordinary.Remove(cfg.Key)
	check(false, true)
	registry.Remove(fixture.config.Key)
	check(false, false)
}
