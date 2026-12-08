package afteraction

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/events"
	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
	"github.com/weaveplatform/artifactweave/internal/workers/core/model"
)

// cacheProperties answers "repo/path" for an item's own content and
// "repo-cache/path" for a remote's cache.
type cacheProperties map[string]map[string][]string

func (p cacheProperties) Properties(_ context.Context, repoKey string, cached bool, path string) (map[string][]string, error) {
	if cached {
		repoKey += "-cache"
	}
	props, ok := p[repoKey+"/"+path]
	if !ok {
		return nil, fmt.Errorf("item %s/%s: %w", repoKey, path, kernel.ErrNotFound)
	}
	return props, nil
}

// propertyFixture is the after-action service with an AFTER_PROPERTY_CREATE
// and an AFTER_PROPERTY_DELETE worker on libs and one AFTER_PROPERTY_CREATE
// worker on remote caches, by key.
func propertyFixture(t *testing.T) *fixture {
	t.Helper()
	f := newFixture(t)
	for _, w := range []model.Worker{
		{Key: "set", Action: "AFTER_PROPERTY_CREATE", Enabled: true, Filter: model.WorkerFilter{Present: true, RepoKeys: []string{"libs"}}},
		{Key: "unset", Action: "AFTER_PROPERTY_DELETE", Enabled: true, Filter: model.WorkerFilter{Present: true, RepoKeys: []string{"libs"}}},
		{Key: "cacheset", Action: "AFTER_PROPERTY_CREATE", Enabled: true, Filter: model.WorkerFilter{Present: true, AnyRemote: yes()}},
	} {
		w.SourceCode = "export default async () => ({ message: 'ok' });"
		if err := f.db.Workers().Create(t.Context(), w); err != nil {
			t.Fatal(err)
		}
	}
	f.svc.Properties = cacheProperties{
		"libs/org/a.jar":    {"release": {"yes", "final"}},
		"cache-cache/x.tgz": {"origin": {"upstream"}},
	}
	return f
}

// propertyDelivery is a committed transition of key on item.
func propertyDelivery(t *testing.T, topic string, seq int64, item artapi.EventArtifact, key string) events.Delivery {
	t.Helper()
	raw, err := json.Marshal(artapi.PropertyEvent{
		EventMetadata: artapi.EventMetadata{Version: 1, Outcome: "committed", Actor: outbox.Actor{Name: "tagger"}},
		Item:          item, Property: key,
	})
	if err != nil {
		t.Fatal(err)
	}
	ev := outbox.Event{Origin: "o", Seq: seq, Topic: topic, Key: "k", At: time.UnixMilli(1767225600000).UTC(), Payload: raw}
	return events.Delivery{Consumer: Consumer, Key: events.DeliveryKey(Consumer, ev), Event: ev}
}

// TestUnitAfterActionPropertyConsumer: property.added queues
// AFTER_PROPERTY_CREATE and property.deleted AFTER_PROPERTY_DELETE for each
// worker whose repository filter matches, a folder's and a remote cache's
// included; a repository outside every filter, a transition without a key
// and an unreadable event queue nothing.
func TestUnitAfterActionPropertyConsumer(t *testing.T) {
	f := propertyFixture(t)
	ctx := t.Context()
	folder := artapi.EventArtifact{Repository: artapi.EventRepository{Key: "libs"}, Path: "org", Folder: true}
	cached := file("cache", "x.tgz")
	cached.Cached = true
	for _, tc := range []struct {
		name  string
		d     events.Delivery
		wants string
	}{
		{"a key set in libs", propertyDelivery(t, artapi.PropertyAdded, 1, file("libs", "org/a.jar"), "release"), "set"},
		{"a key removed in libs", propertyDelivery(t, artapi.PropertyDeleted, 2, file("libs", "org/a.jar"), "release"), "unset"},
		{"a folder's key", propertyDelivery(t, artapi.PropertyAdded, 3, folder, "release"), "set"},
		{"a key elsewhere", propertyDelivery(t, artapi.PropertyAdded, 4, file("other", "a.jar"), "release"), ""},
		{"a cached file's key", propertyDelivery(t, artapi.PropertyAdded, 5, cached, "origin"), "cacheset"},
		{"no key", propertyDelivery(t, artapi.PropertyAdded, 6, file("libs", "a.jar"), ""), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f.queue.reset()
			if err := f.db.Tx(ctx, func(ctx context.Context) error { return f.svc.consume(ctx, tc.d) }); err != nil {
				t.Fatal(err)
			}
			if got := f.queue.workersOf(); got != tc.wants {
				t.Fatalf("queued %q, want %q", got, tc.wants)
			}
		})
	}
	bad := propertyDelivery(t, artapi.PropertyAdded, 7, file("libs", "a"), "k")
	bad.Event.Payload = []byte(`[`)
	f.queue.reset()
	if err := f.svc.consume(ctx, bad); err != nil || f.queue.calls != 0 {
		t.Fatalf("an unreadable event: %v, %d enqueues", err, f.queue.calls)
	}
}

// TestUnitAfterActionPropertyRun: AFTER_PROPERTY_CREATE's input carries the
// key's values read when it runs, none once the key or the item is gone,
// a cache's read from the cache; a read failure goes back to the queue;
// AFTER_PROPERTY_DELETE's input carries the key alone. Both have the
// catalogue's shape.
func TestUnitAfterActionPropertyRun(t *testing.T) {
	ctx := t.Context()
	f := propertyFixture(t)
	set := queuedFrom(t, f, "set", propertyDelivery(t, artapi.PropertyAdded, 1, file("libs", "org/a.jar"), "release"))
	if err := f.svc.Run(ctx, set); err != nil {
		t.Fatal(err)
	}
	r := f.engine.runs[0]
	if r.opts.TriggeredBy != "tagger" || r.opts.Target.RepoKey != "libs" || r.opts.Target.Path != "org/a.jar" {
		t.Fatalf("run = %+v", r)
	}
	want := `{"metadata":{"repoPath":{"key":"libs","path":"org/a.jar","id":"libs:org/a.jar","isRoot":false,"isFolder":false},` +
		`"contentLength":0,"lastModified":1767225600000,"trustServerChecksums":false,` +
		`"servletContextUrl":"https://registry.example/artifactory","skipJarIndexing":false,"disableRedirect":false,` +
		`"repoType":1},"userContext":{"id":"tagger","isToken":false,"realm":"internal"},` +
		`"itemInfo":{"repoPath":{"key":"libs","path":"org/a.jar","id":"libs:org/a.jar","isRoot":false,"isFolder":false},` +
		`"name":"a.jar","created":0,"lastModified":1767225600000},"name":"release","values":["yes","final"]}`
	if r.payload != want {
		t.Fatalf("payload\n got %s\nwant %s", r.payload, want)
	}
	assertShape(t, "AFTER_PROPERTY_CREATE", r.payload)

	var in struct{ Values []string }
	for name, props := range map[string]cacheProperties{
		"the key is gone":  {"libs/org/a.jar": {"other": {"1"}}},
		"the item is gone": {},
	} {
		f.svc.Properties = props
		if err := f.svc.Run(ctx, set); err != nil {
			t.Fatal(err)
		}
		last := f.engine.runs[len(f.engine.runs)-1].payload
		if err := json.Unmarshal([]byte(last), &in); err != nil || in.Values == nil || len(in.Values) != 0 {
			t.Fatalf("%s: %s", name, last)
		}
	}
	f.svc.Properties = properties{err: errBroken}
	if err := f.svc.Run(ctx, set); !errors.Is(err, errBroken) || errors.Is(err, work.ErrPermanent) {
		t.Fatalf("a property read failure = %v, want a retry", err)
	}

	f.svc.Properties = propertyFixture(t).svc.Properties
	cached := file("cache", "x.tgz")
	cached.Cached = true
	if err := f.svc.Run(ctx, queuedFrom(t, f, "cacheset", propertyDelivery(t, artapi.PropertyAdded, 2, cached, "origin"))); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(f.engine.runs[len(f.engine.runs)-1].payload), &in); err != nil ||
		len(in.Values) != 1 || in.Values[0] != "upstream" {
		t.Fatalf("a cached file's values %v, %v", in.Values, err)
	}

	unset := queuedFrom(t, f, "unset", propertyDelivery(t, artapi.PropertyDeleted, 3, file("libs", "org/a.jar"), "release"))
	if err := f.svc.Run(ctx, unset); err != nil {
		t.Fatal(err)
	}
	got := f.engine.runs[len(f.engine.runs)-1].payload
	assertShape(t, "AFTER_PROPERTY_DELETE", got)
	var del map[string]any
	if err := json.Unmarshal([]byte(got), &del); err != nil || del["name"] != "release" {
		t.Fatalf("delete payload %s", got)
	}
	if _, ok := del["values"]; ok {
		t.Fatalf("a delete's input has values: %s", got)
	}
	if err := f.svc.Run(ctx, work.WorkItem{Kind: Kind, Key: "k", Payload: []byte(
		`{"worker":"set","action":"AFTER_PROPERTY_CREATE","topic":"property.added","event":[]}`,
	)}); !errors.Is(err, work.ErrPermanent) {
		t.Fatalf("a bad property event: %v, want a permanent refusal", err)
	}
}
