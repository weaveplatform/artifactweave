package peers_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	gosync "sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/app"
	"github.com/weaveplatform/artifactweave/internal/app/config"
	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
	releasesapi "github.com/weaveplatform/artifactweave/internal/releases/api"
	relmodel "github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/signing"
	"github.com/weaveplatform/artifactweave/test/peers"
)

// distStatus is one status entry a source's sink was handed.
type distStatus struct {
	Edge   string                  `json:"edge"`
	Stream string                  `json:"stream"`
	Status releasesapi.StatusEntry `json:"status"`
}

// statusSink records what it is handed, for the control endpoint to list.
type statusSink struct {
	mu  gosync.Mutex
	got []distStatus
}

func (s *statusSink) Received(_ context.Context, edge, stream string, st releasesapi.StatusEntry) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.got = append(s.got, distStatus{edge, stream, st})
	return nil
}

// distOpen is an /open control call.
type distOpen struct {
	Tracker  int64  `json:"tracker"`
	Edge     string `json:"edge"`
	Priority int    `json:"priority"`
}

// distAppend is an /append control call.
type distAppend struct {
	Stream string            `json:"stream"`
	Entry  releasesapi.Entry `json:"entry"`
}

// distStreams is a /streams answer: the registered distribution streams
// and the distribution streams a peer cursor is kept for.
type distStreams struct {
	Jobs    []model.DistributionJob `json:"jobs"`
	Cursors []string                `json:"cursors"`
}

// distRecords is a /records answer.
type distRecords struct {
	Numbered bool  `json:"numbered"`
	Applied  int64 `json:"applied"`
}

// TestAccDistributionStreamInstance is the production runtime with a test
// status sink and the distribution transport reached through the test seam
// (RuntimeOptions.DistributionTransport), driven by a private loopback
// control endpoint as releases' distribution (DIST-05) will drive it.
func TestAccDistributionStreamInstance(t *testing.T) {
	peers.RunInstanceWith(t, func(ctx context.Context, cfg config.Config, log *slog.Logger, opts app.RuntimeOptions) error {
		var transport releasesapi.DistributionTransport
		sink := &statusSink{}
		rt, err := app.OpenRuntime(ctx, cfg, log, app.RuntimeOptions{
			PeerRootCAs:      opts.PeerRootCAs,
			DistributionSink: sink,
			DistributionTransport: func(t releasesapi.DistributionTransport) releasesapi.DistributionTransport {
				transport = t
				return t
			},
		})
		if err != nil {
			return err
		}
		if transport == nil {
			_ = rt.Close(context.WithoutCancel(ctx))
			return fmt.Errorf("the runtime bound no distribution transport: %w", kernel.ErrInvalid)
		}
		r := chi.NewRouter()
		fail := func(w http.ResponseWriter, err error) { http.Error(w, err.Error(), http.StatusInternalServerError) }
		r.Post("/open", func(w http.ResponseWriter, req *http.Request) {
			var o distOpen
			if err := json.NewDecoder(req.Body).Decode(&o); err != nil {
				http.Error(w, "invalid open", http.StatusBadRequest)
				return
			}
			stream, err := transport.Open(req.Context(), o.Tracker, o.Edge, o.Priority)
			if err != nil {
				fail(w, err)
				return
			}
			_ = json.NewEncoder(w).Encode(stream)
		})
		r.Post("/append", func(w http.ResponseWriter, req *http.Request) {
			var a distAppend
			if err := json.NewDecoder(req.Body).Decode(&a); err != nil {
				http.Error(w, "invalid append", http.StatusBadRequest)
				return
			}
			if err := rt.Store.Tx(req.Context(), func(ctx context.Context) error {
				return transport.Append(ctx, a.Stream, a.Entry)
			}); err != nil {
				fail(w, err)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		})
		for path, call := range map[string]func(context.Context, string) error{
			"/cancel": transport.Cancel, "/close": transport.Close,
		} {
			r.Post(path, func(w http.ResponseWriter, req *http.Request) {
				if err := call(req.Context(), req.URL.Query().Get("stream")); err != nil {
					fail(w, err)
					return
				}
				w.WriteHeader(http.StatusNoContent)
			})
		}
		r.Get("/progress", func(w http.ResponseWriter, req *http.Request) {
			sent, acked, err := transport.Progress(req.Context(), req.URL.Query().Get("stream"))
			if err != nil {
				fail(w, err)
				return
			}
			_ = json.NewEncoder(w).Encode([2]int64{sent, acked})
		})
		r.Get("/statuses", func(w http.ResponseWriter, _ *http.Request) {
			sink.mu.Lock()
			defer sink.mu.Unlock()
			_ = json.NewEncoder(w).Encode(sink.got)
		})
		// /records answers whether this instance keeps any outbox record of
		// a stream: its numbering as origin, or its applied position on the
		// peer's entries.
		r.Get("/records", func(w http.ResponseWriter, req *http.Request) {
			q := req.URL.Query()
			var out distRecords
			streams, err := rt.Store.Outbox().Streams(req.Context(), q.Get("self"))
			if err != nil {
				fail(w, err)
				return
			}
			out.Numbered = slices.Contains(streams, q.Get("stream"))
			m, err := rt.Store.Outbox().Applied(req.Context(), q.Get("peer"), q.Get("stream"))
			if err != nil {
				fail(w, err)
				return
			}
			out.Applied = m.LastSeq
			_ = json.NewEncoder(w).Encode(out)
		})
		// /blob answers whether this instance's blob store holds content.
		r.Get("/blob", func(w http.ResponseWriter, req *http.Request) {
			_, err := rt.Blobs.Stat(req.Context(), req.URL.Query().Get("sha256"))
			if err != nil && !errors.Is(err, blob.ErrNotFound) {
				fail(w, err)
				return
			}
			_ = json.NewEncoder(w).Encode(err == nil)
		})
		// /received lists the jobs the edge's releases module still keeps:
		// staged, or finished with a receipt.
		r.Get("/received", func(w http.ResponseWriter, req *http.Request) {
			jobs, err := rt.Store.Received().Jobs(req.Context())
			if err != nil {
				fail(w, err)
				return
			}
			_ = json.NewEncoder(w).Encode(jobs)
		})
		r.Get("/streams", func(w http.ResponseWriter, req *http.Request) {
			var out distStreams
			var err error
			if out.Jobs, err = rt.Store.DistributionStreams().List(req.Context()); err != nil {
				fail(w, err)
				return
			}
			cursors, err := rt.Store.Outbox().Cursors(req.Context(), "")
			if err != nil {
				fail(w, err)
				return
			}
			for _, c := range cursors {
				if strings.HasPrefix(c.Stream, string(model.StreamDistribution)+":") {
					out.Cursors = append(out.Cursors, c.Stream)
				}
			}
			_ = json.NewEncoder(w).Encode(out)
		})
		control := httptest.NewServer(r)
		defer control.Close()
		// Discovery only: the calls use the private loopback API.
		if err := os.WriteFile(filepath.Join(cfg.DataDir, "distribution-control-url"), []byte(control.URL), 0o600); err != nil {
			_ = rt.Close(context.WithoutCancel(ctx))
			return err
		}
		return app.RunRuntime(ctx, cfg, rt)
	})
}

// distControl calls in's distribution control endpoint and decodes its
// answer into out, when out is not nil.
func distControl(t *testing.T, in *peers.Instance, method, path string, input, out any) {
	t.Helper()
	base, err := os.ReadFile(filepath.Join(in.DataDir, "distribution-control-url"))
	if err != nil {
		t.Fatal(err)
	}
	var body bytes.Buffer
	if input != nil {
		if err := json.NewEncoder(&body).Encode(input); err != nil {
			t.Fatal(err)
		}
	}
	req, err := http.NewRequestWithContext(t.Context(), method, string(base)+path, &body)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusNoContent {
		data, _ := io.ReadAll(resp.Body)
		t.Fatalf("distribution control %s on %s: %d %s", path, in.Name, resp.StatusCode, data)
	}
	if out != nil {
		if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
			t.Fatal(err)
		}
	}
}

// distJob is one job the scenario sends: a signed bundle version of files
// the source holds, each placed at dist/<name>/<version>/<file>.
type distJob struct {
	t           *testing.T
	src         *peers.Instance
	key         signingKey
	tracker     int64
	name        string
	version     string
	files       map[string]string
	edge        string
	manifestSHA string
	stream      string
}

// open opens the job's stream on the source.
func (j *distJob) open(priority int) {
	j.t.Helper()
	distControl(j.t, j.src, http.MethodPost, "/open", distOpen{Tracker: j.tracker, Edge: j.edge, Priority: priority}, &j.stream)
	if j.stream != model.DistributionStream(j.tracker, j.edge) {
		j.t.Fatalf("stream %q", j.stream)
	}
}

func (j *distJob) append(typ string, payload any) {
	j.t.Helper()
	e, err := releasesapi.NewEntry(typ, payload)
	if err != nil {
		j.t.Fatal(err)
	}
	distControl(j.t, j.src, http.MethodPost, "/append", distAppend{Stream: j.stream, Entry: e}, nil)
}

// target is where the edge places file.
func (j *distJob) target(file string) string { return j.name + "/" + j.version + "/" + file }

// manifest appends the signed manifest entry over the job's files, which
// the source must hold under libs/.
func (j *distJob) manifest() []releasesapi.ArtifactEntry {
	j.t.Helper()
	var (
		arts    []relmodel.BundleArtifact
		entries []releasesapi.ArtifactEntry
	)
	for _, file := range slices.Sorted(func(yield func(string) bool) {
		for f := range j.files {
			if !yield(f) {
				return
			}
		}
	}) {
		sha := sha256Of(j.t, j.src, "libs/"+file)
		arts = append(arts, relmodel.BundleArtifact{
			SourcePath: "libs/" + file, TargetPath: "dist/" + j.target(file), Checksums: kernel.Checksums{SHA256: sha},
		})
		entries = append(entries, releasesapi.ArtifactEntry{
			V: 1, Repository: "dist", Path: j.target(file), PackageType: "generic", SHA256: sha,
			Size: int64(len(j.files[file])),
		})
	}
	canonical := signing.Canonical(relmodel.ReleaseBundle{Name: j.name, Version: j.version}, arts)
	sig, err := signing.Sign(canonical, accessapi.BundleSigningKey{
		Alias: "dist", PublicKey: j.key.public, PrivateKey: j.key.private, Passphrase: j.key.passphrase,
	}, j.key.passphrase)
	if err != nil {
		j.t.Fatal(err)
	}
	j.append(releasesapi.EntryManifest, releasesapi.ManifestEntry{
		V: 1, TrackerID: j.tracker, Name: j.name, Version: j.version, Manifest: canonical, Signature: string(sig),
		AutoCreateMissingRepositories: true, SourceArtifactoryID: "jfrt@source",
	})
	j.manifestSHA = signing.Digest(canonical)
	return entries
}

// rest appends the artifact entries and complete.
func (j *distJob) rest(entries []releasesapi.ArtifactEntry) {
	j.t.Helper()
	for _, a := range entries {
		j.append(releasesapi.EntryArtifact, a)
	}
	j.append(releasesapi.EntryComplete, releasesapi.CompleteEntry{
		V: 1, ArtifactCount: len(entries), ManifestSHA256: j.manifestSHA,
	})
}

// progress is the job's sent and acknowledged positions.
func (j *distJob) progress() (int64, int64) {
	j.t.Helper()
	var p [2]int64
	distControl(j.t, j.src, http.MethodGet, "/progress?stream="+j.stream, nil, &p)
	return p[0], p[1]
}

// status awaits the one status the source's sink was handed for the job.
func (j *distJob) status() releasesapi.StatusEntry {
	j.t.Helper()
	var got []distStatus
	eventually(j.t, j.src, "the status of "+j.stream, func() (bool, string) {
		got = statusesOf(j.t, j.src, j.stream)
		return len(got) > 0, fmt.Sprint(got)
	})
	return got[0].Status
}

func statusesOf(t *testing.T, in *peers.Instance, stream string) []distStatus {
	t.Helper()
	var all []distStatus
	distControl(t, in, http.MethodGet, "/statuses", nil, &all)
	return slices.DeleteFunc(all, func(s distStatus) bool { return s.Stream != stream })
}

func sha256Of(t *testing.T, in *peers.Instance, path string) string {
	t.Helper()
	body := expect(t, in, http.MethodGet, "/artifactory/api/storage/"+path, "", http.StatusOK)
	var info struct {
		Checksums struct{ Sha256 string } `json:"checksums"`
	}
	if err := json.Unmarshal([]byte(body), &info); err != nil || info.Checksums.Sha256 == "" {
		t.Fatalf("storage info of %s: %s", path, body)
	}
	return info.Checksums.Sha256
}

func TestAccDistributionStreamSQLite(t *testing.T) {
	t.Parallel()
	testDistributionStream(t, peers.SQLite)
}

func TestAccDistributionStreamPostgres(t *testing.T) {
	t.Parallel()
	testDistributionStream(t, peers.Postgres)
}

// testDistributionStream carries jobs from a source to an edge on the
// distribution stream (DIST-04, #2097), with the releases module's applier
// on the edge. A job delivers, its content fetched by SHA-256, and the edge
// places it and returns Completed to the source's sink, once. A second job
// naming the same content completes on the edge while the edge cannot reach
// the source, so nothing is fetched again. A job whose edge is partitioned
// midway completes after healing, and one cancelled while the edge is
// partitioned is discarded there once healed, the edge reporting it
// aborted. One cancelled before the edge acknowledged any of it is
// withdrawn: the edge holds nothing of it and reports it aborted (#2144).
// Closed, every stream is acknowledged, pruned and forgotten on both sides:
// no registration, cursor, numbering or applied position remains (#2137).
func testDistributionStream(t *testing.T, driver peers.Driver) {
	c := peers.Start(t, peers.Options{
		Instances: 2, Driver: driver, Retention: time.Minute, InstanceTest: "TestAccDistributionStreamInstance",
		Distribution: func(i int) map[string]any {
			if i == 1 {
				return edgeSettings("Lisbon")
			}
			return nil
		},
	})
	src, edge := c.Instances[0], c.Instances[1]
	edgeID := edge.Identity(t).InstanceID
	c.PairDistribution(0, 1)
	key := newSigningKey(t, "dist secret")
	trust, err := json.Marshal(map[string]string{"alias": "dist", "public_key": key.public})
	if err != nil {
		t.Fatal(err)
	}
	do(t, edge, http.MethodPost, trustedKeys, string(trust), http.StatusCreated)
	do(t, src, http.MethodPut, "/artifactory/api/repositories/libs", `{"rclass":"local","packageType":"generic"}`, http.StatusOK)
	files := map[string]string{
		"a.bin": "first content", "b.bin": "second content", "c.bin": "after the partition", "d.bin": "never distributed",
	}
	for f, content := range files {
		do(t, src, http.MethodPut, "/artifactory/libs/"+f, content, http.StatusCreated)
	}
	newJob := func(tracker int64, version string, names ...string) *distJob {
		j := &distJob{t: t, src: src, key: key, tracker: tracker, name: "app", version: version, files: map[string]string{}, edge: edgeID}
		for _, n := range names {
			j.files[n] = files[n]
		}
		return j
	}
	completed := func(j *distJob) {
		t.Helper()
		if s := j.status(); s.Status != releasesapi.StatusCompleted || s.DistributedFiles != int64(len(j.files)) {
			t.Fatalf("status of %s: %+v", j.stream, s)
		}
		for f, content := range j.files {
			awaitFile(t, []*peers.Instance{edge}, "dist/"+j.target(f), content)
		}
	}

	// A job delivers and completes.
	first := newJob(1001, "1", "a.bin", "b.bin")
	first.open(releasesapi.PriorityMedium)
	if sent, acked := first.progress(); sent != 0 || acked != 0 {
		t.Fatalf("a job in queue: %d %d", sent, acked)
	}
	first.rest(first.manifest())
	completed(first)

	// The second shares the first's content: the edge holds it, so the
	// job completes on the edge while the edge cannot reach the source to
	// fetch anything; its status waits for the cut to end.
	c.Cut(1, 0)
	second := newJob(1002, "2", "a.bin")
	second.open(releasesapi.PriorityLow)
	second.rest(second.manifest())
	awaitFile(t, []*peers.Instance{edge}, "dist/"+second.target("a.bin"), files["a.bin"])
	c.Restore(1, 0)
	completed(second)

	// The edge is partitioned midway, then healed.
	third := newJob(1003, "3", "c.bin")
	third.open(releasesapi.PriorityHigh)
	entries := third.manifest()
	eventually(t, src, "the third manifest acknowledged", func() (bool, string) {
		_, acked := third.progress()
		return acked >= 1, fmt.Sprint(acked)
	})
	c.Partition(0, 1)
	third.rest(entries)
	time.Sleep(2 * time.Second)
	c.Heal(0, 1)
	completed(third)

	// Cancelled while the edge is partitioned: the edge discards once
	// healed and reports the job aborted.
	fourth := newJob(1004, "4", "c.bin")
	fourth.open(releasesapi.PriorityMedium)
	fourth.manifest()
	eventually(t, src, "the fourth manifest acknowledged", func() (bool, string) {
		_, acked := fourth.progress()
		return acked >= 1, fmt.Sprint(acked)
	})
	c.Partition(0, 1)
	distControl(t, src, http.MethodPost, "/cancel?stream="+fourth.stream, nil, nil)
	c.Heal(0, 1)
	if s := fourth.status(); s.Status != releasesapi.StatusFailed || s.GeneralError != releasesapi.GeneralAborted {
		t.Fatalf("status of the cancelled job: %+v", s)
	}
	awaitFile(t, []*peers.Instance{edge}, "dist/"+fourth.target("c.bin"), "")

	// Cancelled before the edge acknowledged any entry: every entry is
	// withdrawn, so once healed the edge receives the abort in their place
	// and the content they named is no longer served. It fetches and
	// places nothing and reports the job aborted; before #2144 it fetched
	// the content, staged it and could place it before the abort. The pause lets a push the source attempted
	// before the cancel fail while the edge is still cut off: one that
	// read the entries before the cancel and reached the edge after the
	// heal would deliver them, as a push in flight at any abort does, and
	// the abort that follows discards them.
	c.Partition(0, 1)
	fifth := newJob(1005, "5", "d.bin")
	fifth.open(releasesapi.PriorityMedium)
	fifth.rest(fifth.manifest())
	distControl(t, src, http.MethodPost, "/cancel?stream="+fifth.stream, nil, nil)
	time.Sleep(2 * time.Second)
	c.Heal(0, 1)
	if s := fifth.status(); s.Status != releasesapi.StatusFailed || s.GeneralError != releasesapi.GeneralAborted {
		t.Fatalf("status of the job cancelled before it started: %+v", s)
	}
	absent(t, []*peers.Instance{edge}, "dist/"+fifth.target("d.bin"))
	var held bool
	distControl(t, edge, http.MethodGet, "/blob?sha256="+sha256Of(t, src, "libs/d.bin"), nil, &held)
	if held {
		t.Fatal("the edge fetched the content of a job withdrawn before it started")
	}

	// Each job's status reached the sink once.
	for _, j := range []*distJob{first, second, third, fourth, fifth} {
		if got := statusesOf(t, src, j.stream); len(got) != 1 {
			t.Fatalf("statuses of %s: %+v", j.stream, got)
		}
	}

	// Closed, every stream is pruned and forgotten on both sides.
	for _, j := range []*distJob{first, second, third} {
		distControl(t, src, http.MethodPost, "/close?stream="+j.stream, nil, nil)
	}
	for _, in := range []*peers.Instance{src, edge} {
		eventually(t, in, "no distribution stream", func() (bool, string) {
			var got distStreams
			distControl(t, in, http.MethodGet, "/streams", nil, &got)
			return len(got.Jobs) == 0 && len(got.Cursors) == 0, fmt.Sprintf("%+v", got)
		})
	}
	srcID := src.Identity(t).InstanceID
	for _, j := range []*distJob{first, second, third, fourth, fifth} {
		for _, side := range []struct {
			in         *peers.Instance
			self, peer string
		}{{src, srcID, edgeID}, {edge, edgeID, srcID}} {
			var got distRecords
			distControl(t, side.in, http.MethodGet,
				"/records?self="+side.self+"&peer="+side.peer+"&stream="+j.stream, nil, &got)
			if got.Numbered || got.Applied != 0 {
				t.Errorf("%s keeps records of %s: %+v", side.in.Name, j.stream, got)
			}
		}
	}
}
