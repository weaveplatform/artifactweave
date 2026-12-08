package afteraction

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/events"
	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
	"github.com/weaveplatform/artifactweave/internal/workers/core/catalogue"
	"github.com/weaveplatform/artifactweave/internal/workers/core/execute"
	"github.com/weaveplatform/artifactweave/internal/workers/core/model"
	"github.com/weaveplatform/artifactweave/internal/workers/core/port"
)

var errBroken = errors.New("broken")

// queue records each Enqueue by key, as the work queue merges a key.
type queue struct {
	mu    sync.Mutex
	items map[string]Item
	calls int
	err   error
}

func (q *queue) Enqueue(_ context.Context, kind, key string, payload []byte) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.err != nil {
		return q.err
	}
	if kind != Kind {
		return errors.New("wrong kind " + kind)
	}
	var it Item
	if err := json.Unmarshal(payload, &it); err != nil {
		return err
	}
	if q.items == nil {
		q.items = map[string]Item{}
	}
	q.items[key] = it
	q.calls++
	return nil
}

// workersOf returns the queued items' workers, sorted.
func (q *queue) workersOf() string {
	q.mu.Lock()
	defer q.mu.Unlock()
	var out []string
	for _, it := range q.items {
		out = append(out, it.Worker)
	}
	slices.Sort(out)
	return strings.Join(out, ",")
}

func (q *queue) reset() {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.items, q.calls = nil, 0
}

// repositories answers each key's class; an unknown key is not found.
type repositories struct {
	classes map[string]repo.Class
	err     error
}

func (r repositories) Get(_ context.Context, key string) (repo.Config, error) {
	if r.err != nil {
		return repo.Config{}, r.err
	}
	c, ok := r.classes[key]
	if !ok {
		return repo.Config{}, kernel.ErrNotFound
	}
	return repo.Config{Key: key, Class: c}, nil
}

// engine is the real engine's pre-check over the store, with a recorded,
// scripted Run.
type engine struct {
	*execute.Engine
	mu   sync.Mutex
	runs []run
	err  error
	out  model.Outcome
}

type run struct {
	worker  string
	trigger model.WorkerTrigger
	payload string
	opts    execute.RunOptions
}

func (e *engine) Run(_ context.Context, w model.Worker, t model.WorkerTrigger, payload json.RawMessage,
	opts execute.RunOptions,
) (model.Outcome, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.runs = append(e.runs, run{worker: w.Key, trigger: t, payload: string(payload), opts: opts})
	return e.out, e.err
}

func (e *engine) count() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.runs)
}

// wantsFails fails the pre-check.
type wantsFails struct{ *engine }

func (wantsFails) Wants(context.Context, model.WorkerAction, string, repo.Class, string) ([]model.Worker, error) {
	return nil, errBroken
}

type fixture struct {
	db     *inmem.Store
	queue  *queue
	engine *engine
	svc    *Service
}

func yes() *bool { return new(true) }

func newFixture(t *testing.T) *fixture {
	t.Helper()
	db := inmem.New()
	q := &queue{}
	e := &engine{Engine: execute.New(execute.Deps{Store: db})}
	f := &fixture{db: db, queue: q, engine: e, svc: &Service{
		Store: db, Queue: q, Engine: e, BaseURL: "https://registry.example/",
		Repositories: repositories{classes: map[string]repo.Class{
			"libs": repo.Local, "other": repo.Local, "cache": repo.Remote, "fed": repo.Federated,
		}},
		Now: func() time.Time { return time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC) },
	}}
	for _, w := range []model.Worker{
		{Key: "local", Action: "AFTER_CREATE", Enabled: true, Filter: model.WorkerFilter{Present: true, RepoKeys: []string{"libs"}}},
		{Key: "jars", Action: "AFTER_CREATE", Enabled: true, Filter: model.WorkerFilter{
			Present: true, AnyLocal: yes(), IncludePatterns: []string{"**/*.jar"},
		}},
		{Key: "saved", Action: "AFTER_SAVE", Enabled: true, Filter: model.WorkerFilter{Present: true, AnyRemote: yes()}},
		{Key: "federated", Action: "AFTER_CREATE", Enabled: true, Filter: model.WorkerFilter{Present: true, AnyFederated: yes()}},
		{Key: "off", Action: "AFTER_CREATE", Filter: model.WorkerFilter{Present: true, RepoKeys: []string{"libs"}}},
		{Key: "download", Action: "BEFORE_DOWNLOAD", Enabled: true, Filter: model.WorkerFilter{Present: true, RepoKeys: []string{"libs"}}},
	} {
		w.SourceCode = "export default async () => ({ message: 'ok' });"
		if err := db.Workers().Create(t.Context(), w); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

// delivery is one committed event of topic for the artifact, with seq
// naming its delivery key.
func delivery(t *testing.T, topic string, seq int64, item artapi.EventArtifact, actor outbox.Actor) events.Delivery {
	t.Helper()
	raw, err := json.Marshal(artapi.ArtifactEvent{
		EventMetadata: artapi.EventMetadata{Version: 1, Outcome: "committed", Actor: actor},
		Item:          item, Size: 5, SHA256: "abc",
	})
	if err != nil {
		t.Fatal(err)
	}
	ev := outbox.Event{Origin: "o", Seq: seq, Topic: topic, Key: "k", At: time.UnixMilli(1767225600000).UTC(), Payload: raw}
	return events.Delivery{Consumer: Consumer, Key: events.DeliveryKey(Consumer, ev), Event: ev}
}

func file(repoKey, path string) artapi.EventArtifact {
	return artapi.EventArtifact{Repository: artapi.EventRepository{Key: repoKey, PackageType: repo.Generic}, ID: 1, Path: path}
}

// bus records subscriptions.
type bus struct {
	topics []string
	err    error
}

func (b *bus) Subscribe(topic, consumer string, h events.Handler) error {
	if consumer != Consumer || h == nil {
		return errors.New("bad subscription")
	}
	b.topics = append(b.topics, topic)
	return b.err
}

// TestUnitAfterActionSubscribe: the consumer subscribes to artifact.cached
// artifact.copied, artifact.deleted, artifact.deployed, artifact.moved,
// build.uploaded,
// property.added, property.deleted and the three repository topics, and a
// refusal is returned.
func TestUnitAfterActionSubscribe(t *testing.T) {
	f := newFixture(t)
	b := &bus{}
	if err := f.svc.Subscribe(b); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(b.topics, ","); got != "artifact.cached,artifact.copied,artifact.deleted,artifact.deployed,artifact.moved,build.uploaded,"+
		"property.added,property.deleted,repository.created,repository.deleted,repository.updated" {
		t.Fatalf("topics = %s", got)
	}
	if err := f.svc.Subscribe(&bus{err: errBroken}); !errors.Is(err, errBroken) {
		t.Fatalf("a refused subscription = %v", err)
	}
}

// TestUnitAfterActionConsumer: one item per enabled matching worker, by
// repository key, class and path, an AFTER_SAVE worker for AFTER_CREATE,
// and nothing for a folder, a raw cache representation, a repository
// outside every filter, a repository that is gone, or another topic.
func TestUnitAfterActionConsumer(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	user := outbox.Actor{Name: "deployer"}
	for _, tc := range []struct {
		name  string
		d     events.Delivery
		wants string
	}{
		{"a deploy matching by key", delivery(t, artapi.ArtifactDeployed, 1, file("libs", "a.txt"), user), "local"},
		{"a deploy matching by key and pattern", delivery(t, artapi.ArtifactDeployed, 2, file("libs", "org/a.jar"), user), "jars,local"},
		{"anyLocal with a pattern", delivery(t, artapi.ArtifactDeployed, 3, file("other", "b.jar"), user), "jars"},
		{"outside every filter", delivery(t, artapi.ArtifactDeployed, 4, file("other", "b.txt"), user), ""},
		{"a cache fill, anyRemote, saved as AFTER_SAVE", delivery(t, artapi.ArtifactCached, 5, file("cache", "x.tgz"), user), "saved"},
		{"a federated repository", delivery(t, artapi.ArtifactDeployed, 6, file("fed", "y.bin"), user), "federated"},
		{"a folder", delivery(t, artapi.ArtifactDeployed, 7, artapi.EventArtifact{
			Repository: artapi.EventRepository{Key: "libs"}, Path: "dir", Folder: true,
		}, user), ""},
		{"a raw cache representation", delivery(t, artapi.ArtifactCached, 8, artapi.EventArtifact{
			Repository: artapi.EventRepository{Key: "cache"}, Path: "pkg", Variant: "npm-metadata",
		}, user), ""},
		{"a repository that is gone", delivery(t, artapi.ArtifactDeployed, 9, file("gone", "a.txt"), user), ""},
		{"another topic", delivery(t, artapi.PropertyAdded, 10, file("libs", "a.txt"), user), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f.queue.reset()
			if err := f.db.Tx(ctx, func(ctx context.Context) error { return f.svc.consume(ctx, tc.d) }); err != nil {
				t.Fatal(err)
			}
			if got := f.queue.workersOf(); got != tc.wants {
				t.Fatalf("queued %q, want %q", got, tc.wants)
			}
			for key := range f.queue.items {
				if !strings.HasSuffix(key, "/"+tc.d.Key) {
					t.Errorf("key %q does not end with the delivery key", key)
				}
			}
		})
	}
}

// TestUnitAfterActionItem: the queued item is self-contained: worker,
// canonical action, topic, the committed event, the target with its class,
// the actor and the commit time; the key is <worker>/<delivery key>.
func TestUnitAfterActionItem(t *testing.T) {
	f := newFixture(t)
	d := delivery(t, artapi.ArtifactCached, 42, file("cache", "x.tgz"), outbox.Actor{Name: "reader"})
	if err := f.svc.consume(t.Context(), d); err != nil {
		t.Fatal(err)
	}
	it, ok := f.queue.items["saved/"+d.Key]
	if !ok {
		t.Fatalf("items = %v", slices.Collect(maps.Keys(f.queue.items)))
	}
	want := Item{
		Worker: "saved", Action: "AFTER_CREATE", Topic: artapi.ArtifactCached, Event: d.Event.Payload,
		RepoKey: "cache", Class: repo.Remote, Path: "x.tgz", TriggeredBy: "reader", At: d.Event.At,
	}
	if string(it.Event) != string(want.Event) || !it.At.Equal(want.At) {
		t.Fatalf("item event/at = %s %v", it.Event, it.At)
	}
	it.Event, want.Event, it.At, want.At = nil, nil, time.Time{}, time.Time{}
	if !reflectEqual(it, want) {
		t.Fatalf("item = %+v, want %+v", it, want)
	}
}

func reflectEqual(a, b Item) bool {
	ra, _ := json.Marshal(a)
	rb, _ := json.Marshal(b)
	return string(ra) == string(rb)
}

// TestUnitAfterActionRedelivery: a redelivered event queues the same keys
// again, and two events of one artifact never share a key.
func TestUnitAfterActionRedelivery(t *testing.T) {
	f := newFixture(t)
	first := delivery(t, artapi.ArtifactDeployed, 1, file("libs", "a.txt"), outbox.Actor{Name: "u"})
	second := delivery(t, artapi.ArtifactDeployed, 2, file("libs", "a.txt"), outbox.Actor{Name: "u"})
	for _, d := range []events.Delivery{first, first, second} {
		if err := f.svc.consume(t.Context(), d); err != nil {
			t.Fatal(err)
		}
	}
	if f.queue.calls != 3 || len(f.queue.items) != 2 {
		t.Fatalf("%d enqueues over %d keys, want 3 over 2", f.queue.calls, len(f.queue.items))
	}
	if first.Key == second.Key {
		t.Fatal("two events share a delivery key")
	}
}

// TestUnitAfterActionActors: the run is triggered by the actor's name,
// "anonymous" for an anonymous request, and "system" for unnamed
// maintenance such as a replication apply, which still runs the worker.
func TestUnitAfterActionActors(t *testing.T) {
	f := newFixture(t)
	for i, tc := range []struct {
		actor outbox.Actor
		want  string
	}{
		{outbox.Actor{Name: "alice"}, "alice"},
		{outbox.Actor{Anonymous: true}, "anonymous"},
		{outbox.Actor{System: true}, "system"},
	} {
		f.queue.reset()
		d := delivery(t, artapi.ArtifactDeployed, int64(i+1), file("libs", "a.txt"), tc.actor)
		if err := f.svc.consume(t.Context(), d); err != nil {
			t.Fatal(err)
		}
		if it := f.queue.items["local/"+d.Key]; it.TriggeredBy != tc.want {
			t.Errorf("actor %+v: triggered by %q, want %q", tc.actor, it.TriggeredBy, tc.want)
		}
	}
}

// TestUnitAfterActionConsumerFailures: an unreadable event is skipped, so
// it cannot park the stream; a repository, store or queue failure is
// returned, so the event's transaction rolls back and is redelivered.
func TestUnitAfterActionConsumerFailures(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	d := delivery(t, artapi.ArtifactDeployed, 1, file("libs", "a.txt"), outbox.Actor{Name: "u"})
	bad := d
	bad.Event.Payload = []byte(`[`)
	if err := f.svc.consume(ctx, bad); err != nil || f.queue.calls != 0 {
		t.Fatalf("an unreadable event: %v, %d enqueues", err, f.queue.calls)
	}
	svc := *f.svc
	svc.Repositories = repositories{err: errBroken}
	if err := svc.consume(ctx, d); !errors.Is(err, errBroken) {
		t.Fatalf("a repository failure = %v", err)
	}
	svc = *f.svc
	svc.Engine = wantsFails{f.engine}
	if err := svc.consume(ctx, d); !errors.Is(err, errBroken) {
		t.Fatalf("a store failure = %v", err)
	}
	svc = *f.svc
	svc.Queue = &queue{err: errBroken}
	if err := svc.consume(ctx, d); !errors.Is(err, errBroken) {
		t.Fatalf("a queue failure = %v", err)
	}
}

// TestUnitAfterActionNoWorker: with no AFTER_CREATE worker a deploy queues
// nothing.
func TestUnitAfterActionNoWorker(t *testing.T) {
	db := inmem.New()
	q := &queue{}
	svc := &Service{
		Store: db, Queue: q, Engine: &engine{Engine: execute.New(execute.Deps{Store: db})},
		Repositories: repositories{classes: map[string]repo.Class{"libs": repo.Local}},
	}
	if err := svc.consume(t.Context(), delivery(t, artapi.ArtifactDeployed, 1, file("libs", "a.txt"), outbox.Actor{})); err != nil {
		t.Fatal(err)
	}
	if q.calls != 0 {
		t.Fatalf("%d enqueues", q.calls)
	}
}

// TestUnitAfterActionDispatch: Dispatch queues the matching workers with
// the payload as their input, triggered by the caller, under a key of its
// own each call; an unknown action or an oversized payload is refused.
func TestUnitAfterActionDispatch(t *testing.T) {
	f := newFixture(t)
	ctx := kernel.WithPrincipal(t.Context(), kernel.Principal{Name: "carol"})
	payload := json.RawMessage(`{"metadata":{"repoPath":{"key":"libs","path":"a.txt"}}}`)
	for range 2 {
		if err := f.svc.Dispatch(ctx, "AFTER_SAVE", "libs", "local", "a.txt", payload); err != nil {
			t.Fatal(err)
		}
	}
	if len(f.queue.items) != 2 || f.queue.workersOf() != "local,local" {
		t.Fatalf("queued %v", f.queue.workersOf())
	}
	for _, it := range f.queue.items {
		if string(it.Data) != string(payload) || it.TriggeredBy != "carol" || it.Action != "AFTER_CREATE" ||
			it.Topic != "" || it.Class != repo.Local || !it.At.Equal(f.svc.Now()) {
			t.Fatalf("item = %+v", it)
		}
	}
	if err := f.svc.Dispatch(ctx, "NO_SUCH_ACTION", "libs", "local", "a.txt", payload); !errors.Is(err, kernel.ErrInvalid) {
		t.Fatalf("an unknown action = %v", err)
	}
	big := json.RawMessage(`"` + strings.Repeat("x", work.MaxWorkPayload) + `"`)
	if err := f.svc.Dispatch(ctx, "AFTER_CREATE", "libs", "local", "a.txt", big); !errors.Is(err, kernel.ErrInvalid) {
		t.Fatalf("an oversized payload = %v", err)
	}
	svc := *f.svc
	svc.Queue = &queue{err: errBroken}
	if err := svc.Dispatch(ctx, "AFTER_CREATE", "libs", "local", "a.txt", payload); !errors.Is(err, errBroken) {
		t.Fatalf("a queue failure = %v", err)
	}
}

// queued is the item the consumer queues for worker on an upload of
// libs/a.txt by deployer.
func queued(t *testing.T, f *fixture, worker string) work.WorkItem {
	t.Helper()
	f.queue.reset()
	d := delivery(t, artapi.ArtifactDeployed, 1, file("libs", "a.txt"), outbox.Actor{Name: "deployer"})
	if err := f.svc.consume(t.Context(), d); err != nil {
		t.Fatal(err)
	}
	it, ok := f.queue.items[worker+"/"+d.Key]
	if !ok {
		t.Fatalf("no item for %s", worker)
	}
	raw, err := json.Marshal(it)
	if err != nil {
		t.Fatal(err)
	}
	return work.WorkItem{Kind: Kind, Key: worker + "/" + d.Key, Payload: raw}
}

// TestUnitAfterActionRun: the work handler runs the worker as an event
// trigger, by the actor, against the artifact, with AFTER_CREATE's input.
func TestUnitAfterActionRun(t *testing.T) {
	f := newFixture(t)
	item := queued(t, f, "local")
	if err := f.svc.Run(t.Context(), item); err != nil {
		t.Fatal(err)
	}
	if f.engine.count() != 1 {
		t.Fatalf("%d runs", f.engine.count())
	}
	r := f.engine.runs[0]
	if r.worker != "local" || r.trigger != model.TriggerEvent || r.opts.TriggeredBy != "deployer" ||
		r.opts.TestRun || *r.opts.Target != (execute.Target{RepoKey: "libs", Class: repo.Local, Path: "a.txt"}) {
		t.Fatalf("run = %+v", r)
	}
	want := `{"metadata":{"repoPath":{"key":"libs","path":"a.txt","id":"libs:a.txt","isRoot":false,"isFolder":false},` +
		`"contentLength":5,"lastModified":1767225600000,"trustServerChecksums":false,` +
		`"servletContextUrl":"https://registry.example/artifactory","skipJarIndexing":false,"disableRedirect":false,` +
		`"repoType":1},"headers":{},"userContext":{"id":"deployer","isToken":false,"realm":"internal"}}`
	if r.payload != want {
		t.Fatalf("payload\n got %s\nwant %s", r.payload, want)
	}
}

// TestUnitAfterActionPayloadShape: AfterCreateRequest has exactly the
// members, at every level, of the catalogue's AFTER_CREATE sample payload,
// which the catalogue renders from its type declarations.
func TestUnitAfterActionPayloadShape(t *testing.T) {
	a, ok := catalogue.Lookup("AFTER_CREATE")
	if !ok || a.RequestType != "AfterCreateRequest" {
		t.Fatalf("catalogue AFTER_CREATE = %+v", a)
	}
	f := newFixture(t)
	if err := f.svc.Run(t.Context(), queued(t, f, "local")); err != nil {
		t.Fatal(err)
	}
	var sample, got map[string]any
	if err := json.Unmarshal([]byte(a.SamplePayload), &sample); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(f.engine.runs[0].payload), &got); err != nil {
		t.Fatal(err)
	}
	// The sample shows a header; a committed event has none.
	sample["headers"] = map[string]any{}
	if s, g := shape(sample), shape(got); s != g {
		t.Fatalf("shape\n got %s\nwant %s", g, s)
	}
	for c, want := range map[repo.Class]int{repo.Local: 1, repo.Remote: 2, repo.Federated: 3, repo.Virtual: 0} {
		if got := repoType(c); got != want {
			t.Errorf("repoType(%s) = %d, want %d", c, got, want)
		}
	}
	if servletContextURL("") != "" || millis(time.Time{}) != 0 {
		t.Error("the empty base URL or zero time is not empty")
	}
}

// shape lists v's member paths with their JSON kinds, sorted.
func shape(v any) string {
	var out []string
	var walk func(prefix string, v any)
	walk = func(prefix string, v any) {
		switch x := v.(type) {
		case map[string]any:
			out = append(out, prefix+":object")
			for k, c := range x {
				walk(prefix+"."+k, c)
			}
		case string:
			out = append(out, prefix+":string")
		case float64:
			out = append(out, prefix+":number")
		case bool:
			out = append(out, prefix+":boolean")
		default:
			out = append(out, prefix+":other")
		}
	}
	walk("", v)
	slices.Sort(out)
	return strings.Join(out, "\n")
}

// TestUnitAfterActionRunSkips: a worker deleted, disabled or saved under
// another action since its item was queued completes without running; an
// AFTER_SAVE worker runs for AFTER_CREATE; a blocked or no longer runnable
// worker completes; a script failure completes, unretried.
func TestUnitAfterActionRunSkips(t *testing.T) {
	ctx := t.Context()
	f := newFixture(t)
	gone, off, moved := queued(t, f, "local"), queued(t, f, "local"), queued(t, f, "local")
	if err := f.db.Workers().Delete(ctx, "local"); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.Run(ctx, gone); err != nil {
		t.Fatalf("a deleted worker: %v", err)
	}
	for _, tc := range []struct {
		item   work.WorkItem
		change func(*model.Worker)
	}{
		{off, func(w *model.Worker) { w.Enabled = false }},
		{moved, func(w *model.Worker) { w.Action = "AFTER_DOWNLOAD" }},
	} {
		w := model.Worker{Key: "local", Action: "AFTER_CREATE", Enabled: true, SourceCode: "x"}
		tc.change(&w)
		_ = f.db.Workers().Delete(ctx, "local")
		if err := f.db.Workers().Create(ctx, w); err != nil {
			t.Fatal(err)
		}
		if err := f.svc.Run(ctx, tc.item); err != nil {
			t.Fatalf("%+v: %v", w, err)
		}
	}
	if f.engine.count() != 0 {
		t.Fatalf("%d runs of skipped workers", f.engine.count())
	}

	f = newFixture(t)
	f.svc.Repositories = repositories{classes: map[string]repo.Class{"libs": repo.Remote}}
	saved := queued(t, f, "saved")
	for _, tc := range []struct {
		name string
		out  model.Outcome
		err  error
	}{
		{"success", model.Outcome{Ran: true}, nil},
		{"a script failure", model.Outcome{Ran: true, ErrorCode: model.CodeScriptError}, nil},
		{"a CPU limit", model.Outcome{Ran: true, ErrorCode: "WORKER_CPU_LIMIT"}, nil},
		{"blocked", model.Outcome{}, execute.ErrBlocked},
		{"not runnable", model.Outcome{}, execute.ErrNotRunnable},
	} {
		f.engine.out, f.engine.err = tc.out, tc.err
		if err := f.svc.Run(ctx, saved); err != nil {
			t.Errorf("%s: %v, want completion", tc.name, err)
		}
	}
	if f.engine.count() != 5 || f.engine.runs[0].worker != "saved" {
		t.Fatalf("%d runs", f.engine.count())
	}
}

// TestUnitAfterActionRunRetries: an ErrRetry failure, or a store failure
// reading the worker, goes back to the queue; an item that can never run
// is parked at once.
func TestUnitAfterActionRunRetries(t *testing.T) {
	ctx := t.Context()
	f := newFixture(t)
	item := queued(t, f, "local")
	f.engine.err = errors.Join(execute.ErrRetry, errors.New("pool closing"))
	if err := f.svc.Run(ctx, item); !errors.Is(err, execute.ErrRetry) || errors.Is(err, work.ErrPermanent) {
		t.Fatalf("a retryable failure = %v", err)
	}
	svc := *f.svc
	svc.Store = brokenStore{f.db}
	if err := svc.Run(ctx, item); !errors.Is(err, errBroken) || errors.Is(err, work.ErrPermanent) {
		t.Fatalf("a store failure = %v", err)
	}
	for name, payload := range map[string]string{
		"unreadable":    `[`,
		"unknown topic": `{"worker":"local","action":"AFTER_CREATE","topic":"no.such","event":{}}`,
		"bad event":     `{"worker":"local","action":"AFTER_CREATE","topic":"artifact.deployed","event":[]}`,
	} {
		if err := f.svc.Run(ctx, work.WorkItem{Kind: Kind, Key: "k", Payload: []byte(payload)}); !errors.Is(err, work.ErrPermanent) {
			t.Errorf("%s: %v, want a permanent refusal", name, err)
		}
	}
	// A Dispatch item runs with its prepared input.
	f.engine.err = nil
	data := `{"worker":"local","action":"AFTER_CREATE","data":{"a":1},"repo_key":"libs","class":"local","path":"a.txt"}`
	if err := f.svc.Run(ctx, work.WorkItem{Kind: Kind, Key: "k", Payload: []byte(data)}); err != nil {
		t.Fatal(err)
	}
	if last := f.engine.runs[len(f.engine.runs)-1]; last.payload != `{"a":1}` {
		t.Fatalf("dispatched payload = %s", last.payload)
	}
}

// brokenStore fails every worker read.
type brokenStore struct{ *inmem.Store }

func (b brokenStore) Workers() port.WorkerStore { return brokenWorkers{b.Store.Workers()} }

type brokenWorkers struct{ port.WorkerStore }

func (brokenWorkers) Get(context.Context, string) (model.Worker, error) {
	return model.Worker{}, errBroken
}
