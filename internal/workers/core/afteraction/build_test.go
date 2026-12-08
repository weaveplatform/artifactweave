package afteraction

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/events"
	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
	"github.com/weaveplatform/artifactweave/internal/workers/core/model"
)

// buildFixture is the after-action service with AFTER_BUILD_INFO_SAVE
// workers: one without a filter, one disabled, and one whose stored filter
// (saved before API-03 refused one) names another repository, which a
// build-info action ignores [I].
func buildFixture(t *testing.T) *fixture {
	t.Helper()
	f := newFixture(t)
	for _, w := range []model.Worker{
		{Key: "saved-a", Action: "AFTER_BUILD_INFO_SAVE", Enabled: true},
		{Key: "saved-b", Action: "AFTER_BUILD_INFO_SAVE", Enabled: true, Filter: model.WorkerFilter{Present: true, RepoKeys: []string{"elsewhere"}}},
		{Key: "saved-off", Action: "AFTER_BUILD_INFO_SAVE"},
	} {
		w.SourceCode = "export default async () => ({ message: 'ok' });"
		if err := f.db.Workers().Create(t.Context(), w); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

var buildStarted = time.Date(2026, 12, 1, 9, 30, 0, 0, time.UTC)

// buildDelivery is one committed build.uploaded event of the run.
func buildDelivery(t *testing.T, seq int64, b artapi.EventBuild) events.Delivery {
	t.Helper()
	raw, err := json.Marshal(artapi.BuildEvent{
		EventMetadata: artapi.EventMetadata{Version: 1, Outcome: "committed", Actor: outbox.Actor{Name: "ci"}},
		Build:         b,
	})
	if err != nil {
		t.Fatal(err)
	}
	ev := outbox.Event{Origin: "o", Seq: seq, Topic: artapi.BuildUploaded, Key: "k", At: buildStarted, Payload: raw}
	return events.Delivery{Consumer: Consumer, Key: events.DeliveryKey(Consumer, ev), Event: ev}
}

// documents answers one stored document, or err.
type documents struct {
	doc  string
	err  error
	asks []string
}

func (d *documents) Document(_ context.Context, projectKey, name, number string, started time.Time) ([]byte, string, error) {
	d.asks = append(d.asks, projectKey+"/"+name+"/"+number+"/"+started.Format(time.RFC3339))
	if d.err != nil {
		return nil, "", d.err
	}
	return []byte(d.doc), "pay-build-info", nil
}

// TestUnitAfterActionBuildConsumer: build.uploaded queues every enabled
// AFTER_BUILD_INFO_SAVE worker once, whatever filter it holds, without
// reading a repository; an event without a build queues nothing.
func TestUnitAfterActionBuildConsumer(t *testing.T) {
	f := buildFixture(t)
	f.svc.Repositories = nil // a read would panic: the action needs no class
	ctx := t.Context()
	run := artapi.EventBuild{ID: 7, ProjectKey: "pay", Name: "app", Number: "1", Started: buildStarted}
	for _, tc := range []struct {
		name  string
		d     events.Delivery
		wants string
	}{
		{"a publish", buildDelivery(t, 1, run), "saved-a,saved-b"},
		{"an event without a build", buildDelivery(t, 2, artapi.EventBuild{}), ""},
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
	bad := buildDelivery(t, 3, run)
	bad.Event.Payload = []byte(`[`)
	f.queue.reset()
	if err := f.svc.consume(ctx, bad); err != nil || f.queue.calls != 0 {
		t.Fatalf("an unreadable build event: %v, %d enqueues", err, f.queue.calls)
	}
}

// TestUnitAfterActionBuildRun: AFTER_BUILD_INFO_SAVE's input is the
// stored document's DetailedBuildRun, read by the event's identity when it
// runs; a run gone by then sends no build; a read failure goes back to the
// queue; without a reader the input carries no build.
func TestUnitAfterActionBuildRun(t *testing.T) {
	ctx := t.Context()
	f := buildFixture(t)
	docs := &documents{doc: `{"name":"app","number":"1","started":"2026-12-01T09:30:00.000+0000",` +
		`"agent":{"name":"jfrog-cli-go","version":"2.131.0"},"url":"https://ci.example/1","vcs":[{"revision":"abc"}],` +
		`"modules":[{"id":"m","artifacts":[{"name":"a.txt","path":"x/a.txt","originalDeploymentRepo":"libs","sha1":"s1"}]}]}`}
	f.svc.Builds = docs
	it := queuedFrom(t, f, "saved-a", buildDelivery(t, 1,
		artapi.EventBuild{ID: 7, ProjectKey: "pay", Name: "app", Number: "1", Started: buildStarted}))
	if err := f.svc.Run(ctx, it); err != nil {
		t.Fatal(err)
	}
	if want := "pay/app/1/2026-12-01T09:30:00Z"; len(docs.asks) != 1 || docs.asks[0] != want {
		t.Fatalf("read %v, want %s", docs.asks, want)
	}
	r := f.engine.runs[0]
	if r.opts.TriggeredBy != "ci" {
		t.Fatalf("run = %+v", r)
	}
	for _, want := range []string{
		`"name":"app"`, `"agent":"jfrog-cli-go/2.131.0"`, `"url":"https://ci.example/1"`,
		`"buildRepo":"pay-build-info"`, `"remotePath":"libs/x/a.txt"`, `"sha1":"s1"`,
	} {
		if !strings.Contains(r.payload, want) {
			t.Fatalf("payload lacks %s: %s", want, r.payload)
		}
	}
	if strings.Contains(r.payload, "vcs") || strings.Contains(r.payload, "userContext") {
		t.Fatalf("the payload has members JFrog's type lacks: %s", r.payload)
	}
	assertShape(t, "AFTER_BUILD_INFO_SAVE", r.payload)

	docs.err = kernel.ErrNotFound
	if err := f.svc.Run(ctx, it); err != nil {
		t.Fatal(err)
	}
	if got := f.engine.runs[1].payload; got != `{}` {
		t.Fatalf("a deleted run's payload = %s", got)
	}
	docs.err = errBroken
	if err := f.svc.Run(ctx, it); !errors.Is(err, errBroken) || errors.Is(err, work.ErrPermanent) {
		t.Fatalf("a document read failure = %v, want a retry", err)
	}
	docs.err = nil
	docs.doc = `[`
	if err := f.svc.Run(ctx, it); !errors.Is(err, work.ErrPermanent) {
		t.Fatalf("an unreadable stored document = %v, want a permanent refusal", err)
	}
	f.svc.Builds = nil
	if err := f.svc.Run(ctx, it); err != nil || f.engine.runs[len(f.engine.runs)-1].payload != `{}` {
		t.Fatalf("without a reader: %v %s", err, f.engine.runs[len(f.engine.runs)-1].payload)
	}
	bad := work.WorkItem{Kind: Kind, Key: "k", Payload: []byte(
		`{"worker":"saved-a","action":"AFTER_BUILD_INFO_SAVE","topic":"build.uploaded","event":[]}`)}
	if err := f.svc.Run(ctx, bad); !errors.Is(err, work.ErrPermanent) {
		t.Fatalf("a bad build event: %v, want a permanent refusal", err)
	}
}
