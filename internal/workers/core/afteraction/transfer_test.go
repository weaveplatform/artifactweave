package afteraction

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/events"
	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
	"github.com/weaveplatform/artifactweave/internal/workers/core/catalogue"
	"github.com/weaveplatform/artifactweave/internal/workers/core/model"
)

// properties answers each "repo/path"'s properties; an unknown one is gone.
type properties struct {
	byPath map[string]map[string][]string
	err    error
}

func (p properties) Properties(_ context.Context, repoKey string, _ bool, path string) (map[string][]string, error) {
	if p.err != nil {
		return nil, p.err
	}
	props, ok := p.byPath[repoKey+"/"+path]
	if !ok {
		return nil, kernel.ErrNotFound
	}
	return props, nil
}

// transferFixture is the after-action service with one worker each of
// AFTER_COPY, AFTER_MOVE and AFTER_DELETE on libs, by key.
func transferFixture(t *testing.T) *fixture {
	t.Helper()
	f := newFixture(t)
	for _, w := range []model.Worker{
		{Key: "copied", Action: "AFTER_COPY", Enabled: true, Filter: model.WorkerFilter{Present: true, RepoKeys: []string{"libs"}}},
		{Key: "moved", Action: "AFTER_MOVE", Enabled: true, Filter: model.WorkerFilter{Present: true, RepoKeys: []string{"libs"}}},
		{Key: "deleted", Action: "AFTER_DELETE", Enabled: true, Filter: model.WorkerFilter{
			Present: true, RepoKeys: []string{"libs", "gone"}, IncludePatterns: []string{"**/*.jar"},
		}},
		{Key: "cached", Action: "AFTER_DELETE", Enabled: true, Filter: model.WorkerFilter{Present: true, AnyRemote: yes()}},
	} {
		w.SourceCode = "export default async () => ({ message: 'ok' });"
		if err := f.db.Workers().Create(t.Context(), w); err != nil {
			t.Fatal(err)
		}
	}
	f.svc.Properties = properties{byPath: map[string]map[string][]string{
		"copy/org/a.jar": {"build.status": {"release"}},
	}}
	return f
}

// transferDelivery is a committed copy or move of from to to.
func transferDelivery(t *testing.T, topic string, seq int64, to, from artapi.EventArtifact) events.Delivery {
	t.Helper()
	raw, err := json.Marshal(artapi.ArtifactEvent{
		EventMetadata: artapi.EventMetadata{Version: 1, Outcome: "committed", Actor: outbox.Actor{Name: "mover"}},
		Item:          to, Source: &from, Size: 5, SHA256: "abc",
	})
	if err != nil {
		t.Fatal(err)
	}
	ev := outbox.Event{Origin: "o", Seq: seq, Topic: topic, Key: "k", At: time.UnixMilli(1767225600000).UTC(), Payload: raw}
	return events.Delivery{Consumer: Consumer, Key: events.DeliveryKey(Consumer, ev), Event: ev}
}

// TestUnitAfterActionTransferConsumer: a copy queues AFTER_COPY and a move
// AFTER_MOVE, by the source's repository and path [I], for folders too; a
// delete queues AFTER_DELETE for a file, by key and pattern, including a
// repository's removal, whose repository is gone, and a remote cache's
// file by anyRemote; a folder, a raw cache representation and a transfer
// event without a source queue nothing.
func TestUnitAfterActionTransferConsumer(t *testing.T) {
	f := transferFixture(t)
	ctx := t.Context()
	user := outbox.Actor{Name: "u"}
	folder := artapi.EventArtifact{Repository: artapi.EventRepository{Key: "libs"}, Path: "org", Folder: true}
	for _, tc := range []struct {
		name  string
		d     events.Delivery
		wants string
	}{
		{"a copy out of libs", transferDelivery(t, artapi.ArtifactCopied, 1, file("copy", "org/a.jar"), file("libs", "org/a.jar")), "copied"},
		{"a move out of libs", transferDelivery(t, artapi.ArtifactMoved, 2, file("copy", "org/a.jar"), file("libs", "org/a.jar")), "moved"},
		{"a copy into libs", transferDelivery(t, artapi.ArtifactCopied, 3, file("libs", "a.jar"), file("other", "a.jar")), ""},
		{"a folder's copy", transferDelivery(t, artapi.ArtifactCopied, 4, artapi.EventArtifact{
			Repository: artapi.EventRepository{Key: "copy"}, Path: "org", Folder: true,
		}, folder), "copied"},
		{"a copy without a source", delivery(t, artapi.ArtifactCopied, 5, file("copy", "a.jar"), user), ""},
		{"a deleted jar", delivery(t, artapi.ArtifactDeleted, 6, file("libs", "org/a.jar"), user), "deleted"},
		{"a deleted text file", delivery(t, artapi.ArtifactDeleted, 7, file("libs", "a.txt"), user), ""},
		{"a removed repository's jar", delivery(t, artapi.ArtifactDeleted, 8, file("gone", "a.jar"), user), "deleted"},
		{"a cached file", delivery(t, artapi.ArtifactDeleted, 9, file("cache", "x.tgz"), user), "cached"},
		{"a deleted folder", delivery(t, artapi.ArtifactDeleted, 10, folder, user), ""},
		{"a raw cache representation", delivery(t, artapi.ArtifactDeleted, 11, artapi.EventArtifact{
			Repository: artapi.EventRepository{Key: "cache"}, Path: "pkg", Variant: "npm-metadata",
		}, user), ""},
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
	bad := delivery(t, artapi.ArtifactMoved, 12, file("libs", "a"), user)
	bad.Event.Payload = []byte(`[`)
	f.queue.reset()
	if err := f.svc.consume(ctx, bad); err != nil || f.queue.calls != 0 {
		t.Fatalf("an unreadable move: %v, %d enqueues", err, f.queue.calls)
	}
	bad.Event.Topic = artapi.ArtifactDeleted
	if err := f.svc.consume(ctx, bad); err != nil || f.queue.calls != 0 {
		t.Fatalf("an unreadable delete: %v, %d enqueues", err, f.queue.calls)
	}
}

// queuedFrom is the item the consumer queues for worker on d.
func queuedFrom(t *testing.T, f *fixture, worker string, d events.Delivery) work.WorkItem {
	t.Helper()
	f.queue.reset()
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

// TestUnitAfterActionTransferRun: AFTER_COPY's input names the source in
// its metadata and the landed item as targetRepoPath, with the landed
// item's properties read when it runs, absent once it is gone; a property
// read failure goes back to the queue; AFTER_DELETE's input is the deleted
// file's DeleteMetadata.
func TestUnitAfterActionTransferRun(t *testing.T) {
	ctx := t.Context()
	f := transferFixture(t)
	copied := queuedFrom(t, f, "copied",
		transferDelivery(t, artapi.ArtifactCopied, 1, file("copy", "org/a.jar"), file("libs", "org/a.jar")))
	if err := f.svc.Run(ctx, copied); err != nil {
		t.Fatal(err)
	}
	r := f.engine.runs[0]
	if r.opts.TriggeredBy != "mover" || r.opts.Target.RepoKey != "libs" || r.opts.Target.Path != "org/a.jar" {
		t.Fatalf("run = %+v", r)
	}
	want := `{"metadata":{"repoPath":{"key":"libs","path":"org/a.jar","id":"libs:org/a.jar","isRoot":false,"isFolder":false},` +
		`"contentLength":5,"lastModified":1767225600000,"trustServerChecksums":false,` +
		`"servletContextUrl":"https://registry.example/artifactory","skipJarIndexing":false,"disableRedirect":false,` +
		`"repoType":1},"targetRepoPath":{"key":"copy","path":"org/a.jar","id":"copy:org/a.jar","isRoot":false,"isFolder":false},` +
		`"artifactProperties":{"build.status":{"value":["release"]}},` +
		`"userContext":{"id":"mover","isToken":false,"realm":"internal"}}`
	if r.payload != want {
		t.Fatalf("payload\n got %s\nwant %s", r.payload, want)
	}
	assertShape(t, "AFTER_COPY", r.payload)

	f.svc.Properties = properties{}
	if err := f.svc.Run(ctx, copied); err != nil {
		t.Fatal(err)
	}
	var gone map[string]any
	if err := json.Unmarshal([]byte(f.engine.runs[1].payload), &gone); err != nil {
		t.Fatal(err)
	}
	if _, ok := gone["artifactProperties"]; ok {
		t.Fatalf("a landed item that is gone has properties: %s", f.engine.runs[1].payload)
	}
	// A landed item without properties sends the member empty, as the
	// catalogue's sample has it (QUA-04).
	f.svc.Properties = properties{byPath: map[string]map[string][]string{"copy/org/a.jar": {}}}
	if err := f.svc.Run(ctx, copied); err != nil {
		t.Fatal(err)
	}
	if p := f.engine.runs[2].payload; !strings.Contains(p, `"artifactProperties":{}`) {
		t.Fatalf("a landed item without properties: %s", p)
	}
	f.svc.Properties = properties{err: errBroken}
	if err := f.svc.Run(ctx, copied); !errors.Is(err, errBroken) || errors.Is(err, work.ErrPermanent) {
		t.Fatalf("a property read failure = %v, want a retry", err)
	}
	f.svc.Properties = properties{byPath: map[string]map[string][]string{"copy/org/a.jar": {"build.status": {"staged"}}}}
	moved := queuedFrom(t, f, "moved",
		transferDelivery(t, artapi.ArtifactMoved, 2, file("copy", "org/a.jar"), file("libs", "org/a.jar")))
	if err := f.svc.Run(ctx, moved); err != nil {
		t.Fatal(err)
	}
	assertShape(t, "AFTER_MOVE", f.engine.runs[len(f.engine.runs)-1].payload)

	deleted := queuedFrom(t, f, "deleted", delivery(t, artapi.ArtifactDeleted, 3, file("libs", "org/a.jar"), outbox.Actor{Name: "u"}))
	if err := f.svc.Run(ctx, deleted); err != nil {
		t.Fatal(err)
	}
	got := f.engine.runs[len(f.engine.runs)-1].payload
	want = `{"metadata":{"repoPath":{"key":"libs","path":"org/a.jar","id":"libs:org/a.jar","isRoot":false,"isFolder":false},` +
		`"repoType":1,"triggerMetadataCalculation":true,"allowAsyncDelete":false,"skipTrashcan":false,` +
		`"isTriggeredByGc":false,"triggeredByMove":false},"userContext":{"id":"u","isToken":false,"realm":"internal"}}`
	if got != want {
		t.Fatalf("payload\n got %s\nwant %s", got, want)
	}
	assertShape(t, "AFTER_DELETE", got)

	for name, payload := range map[string]string{
		"a bad copy event":      `{"worker":"copied","action":"AFTER_COPY","topic":"artifact.copied","event":[]}`,
		"a copy with no source": `{"worker":"copied","action":"AFTER_COPY","topic":"artifact.copied","event":{}}`,
		"a bad delete event":    `{"worker":"deleted","action":"AFTER_DELETE","topic":"artifact.deleted","event":[]}`,
	} {
		if err := f.svc.Run(ctx, work.WorkItem{Kind: Kind, Key: "k", Payload: []byte(payload)}); !errors.Is(err, work.ErrPermanent) {
			t.Errorf("%s: %v, want a permanent refusal", name, err)
		}
	}
}

// assertShape checks that payload has exactly the members, at every
// level, of the catalogue's sample payload of action.
func assertShape(t *testing.T, action, payload string) {
	t.Helper()
	a, ok := catalogue.Lookup(action)
	if !ok {
		t.Fatalf("catalogue has no %s", action)
	}
	var sample, got map[string]any
	if err := json.Unmarshal([]byte(a.SamplePayload), &sample); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(payload), &got); err != nil {
		t.Fatal(err)
	}
	if s, g := shape(sample), shape(got); s != g {
		t.Fatalf("%s shape\n got %s\nwant %s", action, g, s)
	}
}

// TestUnitAfterActionTransferClasses: the source's class is the one the
// run is matched by, and a removed repository's file runs with none, but
// with the project its event recorded, which a project worker's reach
// falls back on (#2331).
func TestUnitAfterActionTransferClasses(t *testing.T) {
	f := transferFixture(t)
	gone := file("gone", "a.jar")
	gone.Repository.ProjectKey = "p1"
	it := queuedFrom(t, f, "deleted", delivery(t, artapi.ArtifactDeleted, 1, gone, outbox.Actor{}))
	var queuedItem Item
	if err := json.Unmarshal(it.Payload, &queuedItem); err != nil {
		t.Fatal(err)
	}
	if queuedItem.Class != "" || queuedItem.RepoKey != "gone" || queuedItem.TriggeredBy != "system" || queuedItem.Owner != "p1" {
		t.Fatalf("item = %+v", queuedItem)
	}
	it = queuedFrom(t, f, "cached", delivery(t, artapi.ArtifactDeleted, 2, file("cache", "x.tgz"), outbox.Actor{}))
	if err := json.Unmarshal(it.Payload, &queuedItem); err != nil {
		t.Fatal(err)
	}
	if queuedItem.Class != repo.Remote {
		t.Fatalf("a cached file's class = %q", queuedItem.Class)
	}
}
