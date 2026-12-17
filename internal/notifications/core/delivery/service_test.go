package delivery_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/notifications/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/notifications/core/delivery"
	"github.com/weaveplatform/artifactweave/internal/notifications/core/model"
	"github.com/weaveplatform/artifactweave/internal/notifications/core/port"
	"github.com/weaveplatform/artifactweave/internal/platform/events"
	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
	"github.com/weaveplatform/artifactweave/internal/platform/revocation"
	"github.com/weaveplatform/artifactweave/internal/platform/tx/memtx"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
)

// receiver is a chi server that answers each request with the next status
// of its script, the last one repeating.
type receiver struct {
	mu       sync.Mutex
	statuses []int
	delay    time.Duration
	got      []*http.Request
	bodies   []string
	srv      *httptest.Server
}

func newReceiver(t *testing.T, statuses ...int) *receiver {
	r := &receiver{statuses: statuses}
	mux := chi.NewRouter()
	mux.HandleFunc("/*", func(w http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(req.Body)
		r.mu.Lock()
		r.got, r.bodies = append(r.got, req), append(r.bodies, string(body))
		status := r.statuses[min(len(r.got), len(r.statuses))-1]
		delay := r.delay
		r.mu.Unlock()
		time.Sleep(delay)
		if status == http.StatusFound {
			w.Header().Set("Location", "/elsewhere")
		}
		w.Header().Set("X-Receiver", "yes")
		w.WriteHeader(status)
		_, _ = w.Write([]byte("answer"))
	})
	r.srv = httptest.NewServer(mux)
	t.Cleanup(r.srv.Close)
	return r
}

func (r *receiver) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.got)
}

type fakeQueue struct{ keys []string }

func (q *fakeQueue) Enqueue(_ context.Context, kind, key string, _ []byte) error {
	if kind != delivery.Kind {
		return errors.New("wrong kind")
	}
	q.keys = append(q.keys, key)
	return nil
}

type fakeBus struct{ handlers map[string]events.Handler }

func (b *fakeBus) Subscribe(topic, consumer string, h events.Handler) error {
	if consumer != delivery.Consumer {
		return errors.New("wrong consumer")
	}
	if b.handlers == nil {
		b.handlers = map[string]events.Handler{}
	}
	b.handlers[topic] = h
	return nil
}

type repos map[string]repo.Class

func (r repos) Get(_ context.Context, key string) (repo.Config, error) {
	class, ok := r[key]
	if !ok {
		return repo.Config{}, kernel.ErrNotFound
	}
	return repo.Config{Key: key, Class: class}, nil
}

type fixture struct {
	t     *testing.T
	store *inmem.Store
	queue *fakeQueue
	bus   *fakeBus
	svc   *delivery.Service
	seq   int64
}

func newFixture(t *testing.T) *fixture {
	f := &fixture{t: t, store: inmem.New(memtx.New()), queue: &fakeQueue{}, bus: &fakeBus{}}
	f.svc = &delivery.Service{
		Store: f.store, Queue: f.queue, Repositories: repos{"libs-local": repo.Local},
		Transport: &delivery.Transport{Revocation: revocation.Off(), AllowPrivateTargets: true, Timeout: 2 * time.Second},
		Origin:    func(context.Context) (delivery.Origin, error) { return origin, nil },
		// The records are what most of these tests read.
		Troubleshooting: true,
	}
	if err := f.svc.Subscribe(f.bus); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *fixture) subscribe(w model.WebhookSubscription) {
	f.t.Helper()
	err := f.store.Tx(f.t.Context(), func(ctx context.Context) error { return f.store.Webhooks().Create(ctx, w) })
	if err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) hook(key, url string, edit ...func(*model.WebhookSubscription)) {
	w := sub(model.WebhookHandler{Type: model.HandlerWebhook, URL: url, Secret: "s3cret", UseSecretForSigning: true})
	w.Key = key
	for _, e := range edit {
		e(&w)
	}
	f.subscribe(w)
}

// deploy commits one artifact.deployed event of path through the bus.
func (f *fixture) deploy(path string) {
	f.t.Helper()
	f.seq++
	e := outbox.Event{Origin: "jfrt@0001", Seq: f.seq, Topic: artapi.ArtifactDeployed, At: at, Payload: raw(f.t, artapi.ArtifactEvent{
		EventMetadata: artapi.EventMetadata{Actor: user}, Item: file(path), Size: 1, SHA256: "aa",
	})}
	d := events.Delivery{Consumer: delivery.Consumer, Key: events.DeliveryKey(delivery.Consumer, e), Event: e}
	err := f.store.Tx(f.t.Context(), func(ctx context.Context) error { return f.bus.handlers[e.Topic](ctx, d) })
	if err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) run(key string) error {
	return f.svc.Run(f.t.Context(), work.WorkItem{Kind: delivery.Kind, Key: key, Generation: 1})
}

func (f *fixture) records() []delivery.Record {
	var (
		out   []delivery.Record
		after int64
	)
	for {
		var page []model.WebhookDelivery
		_ = f.store.Tx(f.t.Context(), func(ctx context.Context) error {
			var err error
			page, err = f.store.Webhooks().Deliveries(ctx, port.DeliveryFilter{Oldest: true, AfterID: after, Limit: 1000})
			return err
		})
		for _, d := range page {
			out, after = append(out, delivery.RecordOf(d)), d.ID
		}
		if len(page) < 1000 {
			return out
		}
	}
}

func (f *fixture) pending(key string) (model.PendingDelivery, bool) {
	var (
		p   model.PendingDelivery
		err error
	)
	_ = f.store.Tx(f.t.Context(), func(ctx context.Context) error {
		p, err = f.store.Webhooks().NextPending(ctx, key)
		return nil
	})
	return p, err == nil
}

func TestUnitDeliverySendsEachSubscriptionsEventsInOrder(t *testing.T) {
	f := newFixture(t)
	r := newReceiver(t, http.StatusOK)
	f.hook("a", r.srv.URL+"/in")
	f.deploy("one.jar")
	f.deploy("two.jar")
	f.deploy("two.jar") // a redelivery of nothing new still owes a new event
	if len(f.queue.keys) != 3 || f.queue.keys[0] != "a" {
		t.Fatalf("queued %v", f.queue.keys)
	}
	if err := f.run("a"); err != nil {
		t.Fatal(err)
	}
	if r.count() != 3 || !strings.Contains(r.bodies[0], `"path":"one.jar"`) || !strings.Contains(r.bodies[1], `"path":"two.jar"`) {
		t.Fatalf("receiver got %v", r.bodies)
	}
	if err := (deliveryVerify(r, 0)); err != nil {
		t.Error(err)
	}
	if got := f.records(); len(got) != 0 {
		t.Errorf("a success without debug kept %d records", len(got))
	}
	if _, owed := f.pending("a"); owed {
		t.Error("a delivered event is still owed")
	}
}

func deliveryVerify(r *receiver, i int) error {
	req := r.got[i]
	if req.Method != http.MethodPost || req.Header.Get("Content-Type") != "application/json" {
		return errors.New("not a JSON POST")
	}
	mac := delivery.Sign("s3cret", []byte(r.bodies[i]))
	if req.Header.Get(delivery.AuthHeader) != mac {
		return errors.New("signature mismatch")
	}
	return nil
}

func TestUnitDeliveryOwesAnEventOnce(t *testing.T) {
	f := newFixture(t)
	f.hook("a", "https://hooks.example/in")
	e := outbox.Event{Origin: "jfrt@0001", Seq: 9, Topic: artapi.ArtifactDeployed, At: at, Payload: raw(t, artapi.ArtifactEvent{Item: file("x.jar")})}
	d := events.Delivery{Key: events.DeliveryKey(delivery.Consumer, e), Event: e}
	for range 2 {
		if err := f.store.Tx(t.Context(), func(ctx context.Context) error { return f.bus.handlers[e.Topic](ctx, d) }); err != nil {
			t.Fatal(err)
		}
	}
	p, owed := f.pending("a")
	if !owed {
		t.Fatal("nothing owed")
	}
	_ = f.store.Tx(t.Context(), func(ctx context.Context) error { return f.store.Webhooks().DeletePending(ctx, p.ID) })
	if _, owed := f.pending("a"); owed {
		t.Error("a redelivered event is owed twice")
	}
	if p.EventID != delivery.EventID(at, d.Key) {
		t.Errorf("event id %s", p.EventID)
	}
}

func TestUnitDeliveryConsumeSkips(t *testing.T) {
	f := newFixture(t)
	f.hook("remote-only", "https://hooks.example/in", func(w *model.WebhookSubscription) {
		w.Criteria = model.WebhookCriteria{AnyRemote: true}
	})
	f.hook("off", "https://hooks.example/in", func(w *model.WebhookSubscription) { w.Enabled = false })
	f.deploy("a.jar")
	bad := events.Delivery{Key: "k", Event: outbox.Event{Topic: artapi.ArtifactDeployed, Payload: []byte("{")}}
	if err := f.bus.handlers[artapi.ArtifactDeployed](t.Context(), bad); err != nil {
		t.Errorf("an unreadable event failed the stream: %v", err)
	}
	if len(f.queue.keys) != 0 {
		t.Errorf("queued %v", f.queue.keys)
	}
}

func TestUnitDeliveryRetriesThenGivesUp(t *testing.T) {
	f := newFixture(t)
	f.svc.RetryCount = 2
	r := newReceiver(t, http.StatusInternalServerError, http.StatusInternalServerError, http.StatusOK)
	f.hook("a", r.srv.URL+"/in")
	f.deploy("one.jar")
	f.deploy("two.jar")
	err := f.run("a")
	if !errors.Is(err, work.ErrUnsettled) {
		t.Fatalf("first try: %v", err)
	}
	if p, _ := f.pending("a"); p.Attempts != 1 || len(p.Errors) != 1 || p.Started.IsZero() {
		t.Fatalf("after one try %+v", p)
	}
	if err := f.run("a"); err != nil {
		t.Fatalf("second run: %v", err)
	}
	// The first event was given up after its two tries; the second went
	// out on the receiver's third answer.
	if r.count() != 3 || !strings.Contains(r.bodies[2], "two.jar") {
		t.Fatalf("receiver got %v", r.bodies)
	}
	recs := f.records()
	if len(recs) != 1 {
		t.Fatalf("records %+v", recs)
	}
	rec := recs[0]
	if rec.Request.RetriesAttempted != 1 || len(rec.Errors) != 2 || rec.Response == nil || rec.Response.Status != 500 ||
		rec.Response.Body != "answer" || rec.Event.SubscriptionKey != "a" || rec.Event.Source != "jfrog/jfrt@0001" ||
		rec.Event.Domain != "artifact" || !strings.Contains(rec.Event.Data, "one.jar") || len(rec.Event.ID) != 26 {
		t.Errorf("record %+v", rec)
	}
	if rec.Errors[0] != "error executing webhook: unexpected HTTP response status" {
		t.Errorf("error %q", rec.Errors[0])
	}
	if strings.Contains(rec.Request.Headers[delivery.AuthHeader], "s3cret") || rec.Request.Headers[delivery.AuthHeader] != "*****" {
		t.Errorf("auth header recorded as %q", rec.Request.Headers[delivery.AuthHeader])
	}
	if rec.Timestamp != rec.Timestamp/1 || rec.Timestamp == 0 {
		t.Errorf("timestamp %d", rec.Timestamp)
	}
}

func TestUnitDeliveryFinalAnswers(t *testing.T) {
	for name, c := range map[string]struct {
		status int
		errs   int
	}{
		"client error is not retried": {http.StatusNotFound, 1},
		"a redirect is not followed":  {http.StatusFound, 1},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			r := newReceiver(t, c.status)
			f.hook("a", r.srv.URL+"/in")
			f.deploy("one.jar")
			if err := f.run("a"); err != nil {
				t.Fatal(err)
			}
			recs := f.records()
			if r.count() != 1 || len(recs) != 1 || recs[0].Response.Status != c.status || len(recs[0].Errors) != c.errs {
				t.Fatalf("requests %d, records %+v", r.count(), recs)
			}
		})
	}
}

func TestUnitDeliveryDebugKeepsSuccesses(t *testing.T) {
	f := newFixture(t)
	r := newReceiver(t, http.StatusAccepted)
	f.hook("a", r.srv.URL+"/in", func(w *model.WebhookSubscription) { w.Debug = true })
	f.deploy("one.jar")
	if err := f.run("a"); err != nil {
		t.Fatal(err)
	}
	recs := f.records()
	if len(recs) != 1 || len(recs[0].Errors) != 0 || recs[0].Response.Status != http.StatusAccepted ||
		recs[0].Response.Headers["X-Receiver"] != "yes" || recs[0].Request.Method != http.MethodPost {
		t.Fatalf("records %+v", recs)
	}
}

func TestUnitDeliveryPrivateTargetsAreRefusedByDefault(t *testing.T) {
	f := newFixture(t)
	f.svc.Transport = &delivery.Transport{Revocation: revocation.Off()}
	r := newReceiver(t, http.StatusOK)
	f.hook("a", r.srv.URL+"/in")
	f.deploy("one.jar")
	if err := f.run("a"); err != nil {
		t.Fatal(err)
	}
	recs := f.records()
	if r.count() != 0 || len(recs) != 1 || recs[0].Response != nil ||
		recs[0].Errors[0] != "error executing webhook: target address refused" {
		t.Fatalf("requests %d, records %+v", r.count(), recs)
	}
}

func TestUnitDeliveryTimeoutIsRetried(t *testing.T) {
	f := newFixture(t)
	f.svc.Transport = &delivery.Transport{Revocation: revocation.Off(), AllowPrivateTargets: true, Timeout: 50 * time.Millisecond}
	r := newReceiver(t, http.StatusOK)
	r.delay = 300 * time.Millisecond
	f.hook("a", r.srv.URL+"/in")
	f.deploy("one.jar")
	if err := f.run("a"); !errors.Is(err, work.ErrUnsettled) {
		t.Fatalf("timed out try: %v", err)
	}
	if p, _ := f.pending("a"); len(p.Errors) != 1 || p.Errors[0] != "error executing webhook: request timed out" {
		t.Fatalf("pending %+v", p)
	}
}

func TestUnitDeliveryContentErrorIsFinalAndSendsNothing(t *testing.T) {
	f := newFixture(t)
	r := newReceiver(t, http.StatusOK)
	w := sub(model.WebhookHandler{Type: model.HandlerCustomWebhook, URL: r.srv.URL + "/{{ index .data 1 }}"})
	w.Key = "a"
	f.subscribe(w)
	f.deploy("one.jar")
	if err := f.run("a"); err != nil {
		t.Fatal(err)
	}
	recs := f.records()
	if r.count() != 0 || len(recs) != 1 || !strings.HasPrefix(recs[0].Errors[0], "error executing webhook: webhook content refused") {
		t.Fatalf("requests %d, records %+v", r.count(), recs)
	}
}

func TestUnitDeliveryDropsWhatTheSubscriptionNoLongerWants(t *testing.T) {
	f := newFixture(t)
	r := newReceiver(t, http.StatusOK)
	f.hook("a", r.srv.URL+"/in")
	f.deploy("one.jar")
	err := f.store.Tx(t.Context(), func(ctx context.Context) error {
		w, err := f.store.Webhooks().Get(ctx, "a")
		if err != nil {
			return err
		}
		w.Enabled = false
		return f.store.Webhooks().Update(ctx, w)
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.run("a"); err != nil || r.count() != 0 {
		t.Fatalf("run %v, requests %d", err, r.count())
	}
	if _, owed := f.pending("a"); owed {
		t.Error("a disabled subscription still owes its event")
	}
	if err := f.run("gone"); err != nil {
		t.Errorf("a deleted subscription's run: %v", err)
	}
}

type expiredLease struct{}

func (expiredLease) GuardLease(context.Context, string, string, int64) (time.Time, error) {
	return at, nil
}

func TestUnitDeliveryLostLeaseWritesNothing(t *testing.T) {
	f := newFixture(t)
	f.svc.Leases = expiredLease{}
	f.svc.Now = func() time.Time { return at.Add(time.Hour) }
	f.hook("a", "https://hooks.example/in")
	f.deploy("one.jar")
	if err := f.run("a"); !errors.Is(err, kernel.ErrConflict) {
		t.Fatalf("run with a lost lease: %v", err)
	}
	if p, _ := f.pending("a"); p.Attempts != 0 {
		t.Errorf("a lost run counted a try: %+v", p)
	}
}

func TestUnitDeliveryTest(t *testing.T) {
	f := newFixture(t)
	ok := newReceiver(t, http.StatusNoContent)
	w := sub(model.WebhookHandler{Type: model.HandlerWebhook, URL: ok.srv.URL + "/t", Secret: "s3cret"})
	if err := f.svc.Test(t.Context(), w, outbox.Actor{Name: "alice"}); err != nil {
		t.Fatal(err)
	}
	var sent map[string]any
	if err := json.Unmarshal([]byte(ok.bodies[0]), &sent); err != nil || sent["event_type"] != "deployed" ||
		ok.got[0].Header.Get(delivery.AuthHeader) != "s3cret" {
		t.Fatalf("sample %v, %v", sent, err)
	}
	bad := newReceiver(t, http.StatusInternalServerError)
	w.Handlers[0].URL = bad.srv.URL + "/t"
	var failure *delivery.TestFailure
	if err := f.svc.Test(t.Context(), w, outbox.Actor{}); !errors.As(err, &failure) || failure.Error() != "test delivery failed: the receiver answered 500" {
		t.Fatalf("failing receiver: %v", err)
	}
	if bad.count() != 1 || len(f.records()) != 0 {
		t.Errorf("a test retried or kept a record: %d, %d", bad.count(), len(f.records()))
	}
	w.Handlers[0].URL = "ftp://x"
	if err := f.svc.Test(t.Context(), w, outbox.Actor{}); !errors.As(err, &failure) {
		t.Errorf("unsendable test: %v", err)
	}
	f.svc.Transport = &delivery.Transport{Revocation: revocation.Off()}
	w.Handlers[0].URL = ok.srv.URL + "/t"
	if err := f.svc.Test(t.Context(), w, outbox.Actor{}); !errors.As(err, &failure) || !strings.Contains(err.Error(), "refused") {
		t.Errorf("private test target: %v", err)
	}
}

func TestUnitDeliverySampleCoversEveryDomain(t *testing.T) {
	for _, d := range []model.WebhookDomain{
		model.DomainArtifact, model.DomainArtifactProperty, model.DomainDocker, model.DomainBuild, model.DomainUser,
		model.DomainReleaseBundle, model.DomainDistribution, model.DomainArtifactoryReleaseBundle, model.DomainDestination,
		model.DomainCuration,
	} {
		f := delivery.Sample(model.WebhookSubscription{Domain: d, EventTypes: []string{"x"}}, outbox.Actor{})
		if f.EventType != "x" || len(f.Data) < 2 {
			t.Errorf("%s: %+v", d, f)
		}
	}
}

func TestUnitDeliveryTrimKeepsTheNewest(t *testing.T) {
	f := newFixture(t)
	f.hook("a", "https://hooks.example/in")
	_ = f.store.Tx(t.Context(), func(ctx context.Context) error {
		for range delivery.MaxRecords + 3 {
			if _, err := f.store.Webhooks().AddDelivery(ctx, model.WebhookDelivery{WebhookKey: "a", AttemptedAt: at}); err != nil {
				return err
			}
		}
		return nil
	})
	if err := f.svc.Trim(t.Context()); err != nil {
		t.Fatal(err)
	}
	if n := len(f.records()); n != delivery.MaxRecords {
		t.Errorf("%d records kept", n)
	}
}

func TestUnitDeliveryRetryable(t *testing.T) {
	for _, c := range []struct {
		r    *delivery.Response
		err  error
		want bool
	}{
		{&delivery.Response{Status: 500}, nil, true},
		{&delivery.Response{Status: 503}, nil, true},
		{&delivery.Response{Status: 429}, nil, false},
		{nil, errors.New("reset"), true},
		{nil, delivery.ErrContent, false},
		{nil, delivery.ErrProxy, false},
	} {
		if got := delivery.Retryable(c.r, c.err); got != c.want {
			t.Errorf("%+v %v: %v", c.r, c.err, got)
		}
	}
}

// With troubleshooting off (webhooks.troubleshooting_enabled, JFrog's
// self-managed default) a failed handling and a debug subscription's
// success are delivered and settled as before, and leave no record.
func TestUnitDeliveryTroubleshootingOffKeepsNoRecord(t *testing.T) {
	f := newFixture(t)
	f.svc.Troubleshooting = false
	failing, ok := newReceiver(t, http.StatusNotFound), newReceiver(t, http.StatusOK)
	f.hook("a", failing.srv.URL+"/in")
	f.hook("b", ok.srv.URL+"/in", func(w *model.WebhookSubscription) { w.Debug = true })
	f.deploy("one.jar")
	for _, key := range []string{"a", "b"} {
		if err := f.run(key); err != nil {
			t.Fatal(err)
		}
		if _, owed := f.pending(key); owed {
			t.Errorf("%s still owes the event", key)
		}
	}
	if failing.count() != 1 || ok.count() != 1 || len(f.records()) != 0 {
		t.Fatalf("requests %d and %d, records %+v", failing.count(), ok.count(), f.records())
	}
}
