package afteraction

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"sync"
	"testing"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/workers/core/model"
	"github.com/weaveplatform/artifactweave/internal/workers/core/port"
)

// storeIndex is Index over the store's enabled workers, filtered as the
// gate's index filters them (a repository class is unknown, so only
// repoKeys select); the gate itself imports this package.
type storeIndex struct{ st port.Store }

func (x storeIndex) workers(action string) []model.Worker {
	all, err := x.st.Workers().List(context.Background(), port.WorkerFilter{EnabledOnly: true, Action: model.WorkerAction(action)})
	if err != nil {
		panic(err)
	}
	return all
}

func (x storeIndex) Has(action string) bool { return len(x.workers(action)) > 0 }

func (x storeIndex) Wants(action, repoKey, path string) bool {
	for _, w := range x.workers(action) {
		if w.Filter.Matches(repoKey, "", path) {
			return true
		}
	}
	return false
}

// downloadsFixture is the fixture with AFTER_DOWNLOAD workers on libs
// (every path, and jars only) and an AFTER_DOWNLOAD_ERROR worker on
// other.
type downloadsFixture struct {
	*fixture
	hook *Downloads
	logs *syncBuffer
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p) //nolint:wrapcheck // a test buffer
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func newDownloadsFixture(t *testing.T) *downloadsFixture {
	t.Helper()
	f := newFixture(t)
	for _, w := range []model.Worker{
		{Key: "dl", Action: "AFTER_DOWNLOAD", Enabled: true, Filter: model.WorkerFilter{Present: true, RepoKeys: []string{"libs"}}},
		{Key: "dljars", Action: "AFTER_DOWNLOAD", Enabled: true, Filter: model.WorkerFilter{
			Present: true, RepoKeys: []string{"libs"}, IncludePatterns: []string{"**/*.jar"},
		}},
		{Key: "dlerr", Action: "AFTER_DOWNLOAD_ERROR", Enabled: true, Filter: model.WorkerFilter{Present: true, RepoKeys: []string{"other"}}},
	} {
		w.SourceCode = "export default async () => ({ message: 'ok' });"
		if err := f.db.Workers().Create(t.Context(), w); err != nil {
			t.Fatal(err)
		}
	}
	ix := storeIndex{st: f.db}
	logs := &syncBuffer{}
	return &downloadsFixture{fixture: f, logs: logs, hook: &Downloads{
		Index: ix, Dispatch: f.svc, Limit: 100 << 10, Log: slog.New(slog.NewTextHandler(logs, nil)),
	}}
}

func downloadRequest(action, repoKey, path string, headers map[string]artapi.GateHeader) artapi.AfterRequest {
	p := artapi.AfterDownloadPayload{
		Metadata:    &artapi.DownloadMetadata{RepoPath: artapi.NewGateRepoPath(repoKey, path, false)},
		UserContext: artapi.GateUserContext{ID: "dave", Realm: "internal"},
	}
	if action == artapi.ActionAfterDownloadError {
		p.RequestHeaders = headers
	} else {
		p.Headers = headers
	}
	return artapi.AfterRequest{
		Action: action, RepoKey: repoKey, Path: path, Class: repo.Local,
		Principal: kernel.Principal{Name: "dave"}, Payload: p,
	}
}

// TestUnitAfterDownloadHookWants: an empty repository asks whether any
// worker of the action exists; otherwise the filter decides, from the
// index alone.
func TestUnitAfterDownloadHookWants(t *testing.T) {
	f := newDownloadsFixture(t)
	for _, tc := range []struct {
		action, key, path string
		want              bool
	}{
		{artapi.ActionAfterDownload, "", "", true},
		{artapi.ActionAfterDownloadError, "", "", true},
		{"AFTER_REMOTE_DOWNLOAD", "", "", false},
		{artapi.ActionAfterDownload, "libs", "a.txt", true},
		{artapi.ActionAfterDownload, "other", "a.txt", false},
		{artapi.ActionAfterDownloadError, "libs", "a.txt", false},
		{artapi.ActionAfterDownloadError, "other", "a.txt", true},
	} {
		if got := f.hook.Wants(tc.action, tc.key, tc.path); got != tc.want {
			t.Errorf("Wants(%s, %q, %q) = %v", tc.action, tc.key, tc.path, got)
		}
	}
}

// TestUnitAfterDownloadHookQueues: After queues one item per worker whose
// filter selects the file, with the payload as committed, triggered by
// the caller; the queue write happens off the caller and Close waits for
// it. A queue failure is logged with the action and the repository.
func TestUnitAfterDownloadHookQueues(t *testing.T) {
	f := newDownloadsFixture(t)
	ctx, cancel := context.WithCancel(kernel.WithPrincipal(t.Context(), kernel.Principal{Name: "dave"}))
	headers := map[string]artapi.GateHeader{"Accept": {Value: []string{"*/*"}}}
	f.hook.After(ctx, downloadRequest(artapi.ActionAfterDownload, "libs", "a/b.jar", headers))
	f.hook.After(ctx, downloadRequest(artapi.ActionAfterDownload, "libs", "a/b.txt", headers))
	// The request ends at once: the queue write does not depend on it.
	cancel()
	f.hook.Close()
	if got := f.queue.workersOf(); got != "dl,dl,dljars" {
		t.Fatalf("queued %s", got)
	}
	for _, it := range f.queue.items {
		var p map[string]any
		if err := json.Unmarshal(it.Data, &p); err != nil {
			t.Fatal(err)
		}
		if it.TriggeredBy != "dave" || it.Action != "AFTER_DOWNLOAD" || p["headers"] == nil || p["requestHeaders"] != nil {
			t.Fatalf("item %+v %s", it, it.Data)
		}
	}

	f = newDownloadsFixture(t)
	f.hook.After(t.Context(), downloadRequest(artapi.ActionAfterDownloadError, "other", "x.bin", headers))
	f.hook.Close()
	for _, it := range f.queue.items {
		if !strings.Contains(string(it.Data), `"requestHeaders":{"Accept"`) || strings.Contains(string(it.Data), `"headers"`) {
			t.Fatalf("error item %s", it.Data)
		}
	}
	if f.queue.workersOf() != "dlerr" {
		t.Fatalf("queued %s", f.queue.workersOf())
	}

	f = newDownloadsFixture(t)
	f.queue.err = errBroken
	f.hook.After(t.Context(), downloadRequest(artapi.ActionAfterDownload, "libs", "a.txt", headers))
	f.hook.Close()
	if logs := f.logs.String(); !strings.Contains(logs, "after-action not queued") ||
		!strings.Contains(logs, "action=AFTER_DOWNLOAD") || !strings.Contains(logs, "repo=libs") {
		t.Fatalf("logs %q", logs)
	}
	// Once closed, nothing more is queued.
	f.queue.err = nil
	f.hook.After(t.Context(), downloadRequest(artapi.ActionAfterDownload, "libs", "a.txt", headers))
	if f.queue.calls != 0 {
		t.Fatal("queued after Close")
	}
}

// TestUnitAfterDownloadHookPayloadLimit: a payload over the limit loses
// its largest headers first until it fits; one that still cannot be
// queued is logged as WORKER_PAYLOAD_TOO_LARGE, never dropped silently.
func TestUnitAfterDownloadHookPayloadLimit(t *testing.T) {
	f := newDownloadsFixture(t)
	f.hook.Limit = 2 << 10
	headers := map[string]artapi.GateHeader{
		"X-Big":    {Value: []string{strings.Repeat("b", 3<<10)}},
		"X-Medium": {Value: []string{strings.Repeat("m", 1<<10)}},
		"X-Small":  {Value: []string{"s"}},
	}
	f.hook.After(t.Context(), downloadRequest(artapi.ActionAfterDownload, "libs", "a.txt", headers))
	f.hook.Close()
	if len(f.queue.items) != 1 {
		t.Fatalf("queued %d", len(f.queue.items))
	}
	for _, it := range f.queue.items {
		var p artapi.AfterDownloadPayload
		if err := json.Unmarshal(it.Data, &p); err != nil {
			t.Fatal(err)
		}
		if len(it.Data) > 2<<10 || p.Headers["X-Big"].Value != nil || p.Headers["X-Medium"].Value == nil ||
			p.Headers["X-Small"].Value == nil {
			t.Fatalf("trimmed to %d bytes: %v", len(it.Data), p.Headers)
		}
	}
	if len(headers) != 3 {
		t.Fatal("the caller's headers were changed")
	}

	f = newDownloadsFixture(t)
	huge := downloadRequest(artapi.ActionAfterDownload, "libs", "a.txt", nil)
	huge.Payload.(artapi.AfterDownloadPayload).Metadata.URI = strings.Repeat("u", MaxDispatchPayload)
	f.hook.After(t.Context(), huge)
	f.hook.Close()
	if f.queue.calls != 0 || !strings.Contains(f.logs.String(), "error_code="+model.CodePayloadTooLarge) {
		t.Fatalf("%d queued, logs %q", f.queue.calls, f.logs.String())
	}
	if _, err := f.hook.encode(artapi.AfterRequest{Action: "X", Payload: func() {}}); err == nil {
		t.Fatal("an unencodable payload was encoded")
	}
}
