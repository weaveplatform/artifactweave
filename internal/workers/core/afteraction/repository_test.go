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
	"github.com/weaveplatform/artifactweave/internal/platform/events"
	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
	"github.com/weaveplatform/artifactweave/internal/workers/core/model"
)

// repositoryFixture is the after-action service with workers of the three
// repository after-actions: created on libs, updated on any local
// repository with a path pattern that a repository action ignores, and
// deleted on any federated repository.
func repositoryFixture(t *testing.T) *fixture {
	t.Helper()
	f := newFixture(t)
	for _, w := range []model.Worker{
		{Key: "created", Action: "AFTER_REPO_CREATE", Enabled: true, Filter: model.WorkerFilter{Present: true, RepoKeys: []string{"libs"}}},
		{Key: "updated", Action: "AFTER_REPO_UPDATE", Enabled: true, Filter: model.WorkerFilter{
			Present: true, AnyLocal: yes(), IncludePatterns: []string{"**/*.jar"},
		}},
		{Key: "deleted", Action: "AFTER_REPO_DELETE", Enabled: true, Filter: model.WorkerFilter{Present: true, AnyFederated: yes()}},
		{Key: "unfiltered", Action: "AFTER_REPO_DELETE", Enabled: true},
	} {
		w.SourceCode = "export default async () => ({ message: 'ok' });"
		if err := f.db.Workers().Create(t.Context(), w); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

// repositoryDelivery is one committed repository event of topic.
func repositoryDelivery(t *testing.T, topic string, seq int64, e artapi.RepositoryEvent) events.Delivery {
	t.Helper()
	e.EventMetadata = artapi.EventMetadata{Version: 1, Outcome: "committed", Actor: outbox.Actor{Name: "repo-admin"}}
	raw, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	ev := outbox.Event{Origin: "o", Seq: seq, Topic: topic, Key: "k", At: time.UnixMilli(1767225600000).UTC(), Payload: raw}
	return events.Delivery{Consumer: Consumer, Key: events.DeliveryKey(Consumer, ev), Event: ev}
}

func changed(key string, class repo.Class) artapi.RepositoryEvent {
	return artapi.RepositoryEvent{
		Repository: artapi.EventRepository{Key: key, PackageType: repo.Maven}, Class: class,
	}
}

// TestUnitAfterActionRepositoryConsumer: each repository topic queues its
// action's workers once, matched by the repository's key or by the class
// the event records, even once the repository is gone, and never by a path
// pattern [I]; a worker whose repoKeys leave the repository out is not
// queued; an unreadable event queues nothing.
func TestUnitAfterActionRepositoryConsumer(t *testing.T) {
	f := repositoryFixture(t)
	ctx := t.Context()
	for _, tc := range []struct {
		name  string
		d     events.Delivery
		wants string
	}{
		{"libs created", repositoryDelivery(t, artapi.RepositoryCreated, 1, changed("libs", repo.Local)), "created"},
		{"other created", repositoryDelivery(t, artapi.RepositoryCreated, 2, changed("other", repo.Local)), ""},
		{"a local updated", repositoryDelivery(t, artapi.RepositoryUpdated, 3, changed("other", repo.Local)), "updated"},
		{"a remote updated", repositoryDelivery(t, artapi.RepositoryUpdated, 4, changed("cache", repo.Remote)), ""},
		{"a gone federated deleted", repositoryDelivery(t, artapi.RepositoryDeleted, 5, changed("gone", repo.Federated)), "deleted,unfiltered"},
		{"a gone local deleted", repositoryDelivery(t, artapi.RepositoryDeleted, 6, changed("gone", repo.Local)), "unfiltered"},
		{"an event without a key", repositoryDelivery(t, artapi.RepositoryDeleted, 7, artapi.RepositoryEvent{}), ""},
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
	bad := repositoryDelivery(t, artapi.RepositoryCreated, 8, changed("libs", repo.Local))
	bad.Event.Payload = []byte(`[`)
	f.queue.reset()
	if err := f.svc.consume(ctx, bad); err != nil || f.queue.calls != 0 {
		t.Fatalf("an unreadable repository event: %v, %d enqueues", err, f.queue.calls)
	}
}

// configured answers libs's stored configuration, with a password.
type configured struct {
	err error
}

func (c configured) Get(_ context.Context, key string) (repo.Config, error) {
	if c.err != nil {
		return repo.Config{}, c.err
	}
	if key != "libs" {
		return repositories{}.Get(context.Background(), key)
	}
	return *repo.Defaults(&repo.Config{
		Key: "libs", Class: repo.Remote, PackageType: repo.Maven, URL: "https://upstream.example",
		Username: "u", Password: "secret-password", ProjectKey: "pay",
	}), nil
}

// TestUnitAfterActionRepositoryRun: AFTER_REPO_CREATE's input is the
// catalogue's, with the configuration read when it runs and no password,
// and none once the repository is gone; a read failure goes back to the
// queue. AFTER_REPO_UPDATE's carries the event's changeAttributes, and
// AFTER_REPO_DELETE's statusCode 200 and partial false.
func TestUnitAfterActionRepositoryRun(t *testing.T) {
	ctx := t.Context()
	f := repositoryFixture(t)
	f.svc.Repositories = configured{}
	e := changed("libs", repo.Remote)
	e.Repository.ProjectKey = "pay"
	e.Environments = []string{"PROD"}
	created := queuedFrom(t, f, "created", repositoryDelivery(t, artapi.RepositoryCreated, 1, e))
	if err := f.svc.Run(ctx, created); err != nil {
		t.Fatal(err)
	}
	r := f.engine.runs[0]
	if r.opts.TriggeredBy != "repo-admin" || r.opts.Target.RepoKey != "libs" || r.opts.Target.Path != "" ||
		r.opts.Target.Owner != "pay" {
		t.Fatalf("run = %+v", r)
	}
	if strings.Contains(r.payload, "secret-password") {
		t.Fatalf("a payload carries the password: %s", r.payload)
	}
	var got map[string]json.RawMessage
	if err := json.Unmarshal([]byte(r.payload), &got); err != nil {
		t.Fatal(err)
	}
	wantMeta := `{"repositoryKey":"libs","repositoryType":"remote","packageType":"maven","isFederated":false,` +
		`"project":"pay","hasSharedProjects":false,"hasReplication":false,"environments":["PROD"]}`
	if string(got["metadata"]) != wantMeta || string(got["context"]) != `{"actor":"repo-admin"}` ||
		string(got["userContext"]) != `{"id":"repo-admin","isToken":false,"realm":"internal","triggerSource":"REST_API"}` {
		t.Fatalf("payload = %s", r.payload)
	}
	var config map[string]any
	if err := json.Unmarshal(got["config"], &config); err != nil || config["url"] != "https://upstream.example" {
		t.Fatalf("config = %s (%v)", got["config"], err)
	}

	f.svc.Repositories = repositories{}
	if err := f.svc.Run(ctx, created); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(f.engine.runs[1].payload, `"config"`) {
		t.Fatalf("a repository gone by the run has a config: %s", f.engine.runs[1].payload)
	}
	f.svc.Repositories = configured{err: errBroken}
	if err := f.svc.Run(ctx, created); !errors.Is(err, errBroken) || errors.Is(err, work.ErrPermanent) {
		t.Fatalf("a configuration read failure = %v, want a retry", err)
	}

	old, updated := "Old", "New"
	e = changed("other", repo.Local)
	e.Repository.ProjectKey = "pay"
	e.Changes = []artapi.RepoChangeAttribute{{AttributeName: "description", OldValue: &old, NewValue: &updated}}
	it := queuedFrom(t, f, "updated", repositoryDelivery(t, artapi.RepositoryUpdated, 2, e))
	if err := f.svc.Run(ctx, it); err != nil {
		t.Fatal(err)
	}
	payload := f.engine.runs[len(f.engine.runs)-1].payload
	if !strings.Contains(payload, `"changeAttributes":[{"attributeName":"description","oldValue":"Old","newValue":"New"}]`) {
		t.Fatalf("update payload = %s", payload)
	}
	assertShape(t, "AFTER_REPO_UPDATE", payload)
	it = queuedFrom(t, f, "updated", repositoryDelivery(t, artapi.RepositoryUpdated, 3, changed("other", repo.Local)))
	if err := f.svc.Run(ctx, it); err != nil {
		t.Fatal(err)
	}
	if payload := f.engine.runs[len(f.engine.runs)-1].payload; !strings.Contains(payload, `"changeAttributes":[]`) ||
		!strings.Contains(payload, `"project":null`) {
		t.Fatalf("an update without changes = %s", payload)
	}

	e = changed("gone", repo.Federated)
	e.Repository.ProjectKey = "pay"
	it = queuedFrom(t, f, "deleted", repositoryDelivery(t, artapi.RepositoryDeleted, 4, e))
	if err := f.svc.Run(ctx, it); err != nil {
		t.Fatal(err)
	}
	payload = f.engine.runs[len(f.engine.runs)-1].payload
	if !strings.Contains(payload, `"statusCode":200,"partial":false`) ||
		!strings.Contains(payload, `"repositoryType":"federated","packageType":"maven","isFederated":true,"project":"pay"`) {
		t.Fatalf("delete payload = %s", payload)
	}
	assertShape(t, "AFTER_REPO_DELETE", payload)

	for name, payload := range map[string]string{
		"a bad repository event": `{"worker":"created","action":"AFTER_REPO_CREATE","topic":"repository.created","event":[]}`,
	} {
		if err := f.svc.Run(ctx, work.WorkItem{Kind: Kind, Key: "k", Payload: []byte(payload)}); !errors.Is(err, work.ErrPermanent) {
			t.Errorf("%s: %v, want a permanent refusal", name, err)
		}
	}
}
