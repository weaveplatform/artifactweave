package distribution

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/tx/memtx"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
	relinmem "github.com/weaveplatform/artifactweave/internal/releases/adapters/inmem"
	releasesapi "github.com/weaveplatform/artifactweave/internal/releases/api"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/signing"
)

// The fakes below keep their state in tables of the receiver's own memtx
// store, so a transaction that rolls back rolls their writes back too, as
// the artifacts module's writes roll back with the releases module's.

// fakeKeys trusts the signatures "sig:<digest>" a trusted signer makes:
// signer "trusted" by default, any other name is a key the edge lacks.
type fakeKeys struct{ err error }

func sign(signer string, manifest []byte) string { return signer + ":" + signing.Digest(manifest) }

func (k fakeKeys) Verify(_ context.Context, message, signature []byte) (accessapi.TrustedKey, error) {
	if k.err != nil {
		return accessapi.TrustedKey{}, k.err
	}
	if string(signature) != sign("trusted", message) {
		return accessapi.TrustedKey{}, fmt.Errorf("%w: no trusted key verifies the signature", kernel.ErrInvalid)
	}
	return accessapi.TrustedKey{Alias: "trusted"}, nil
}

// fakeItems holds content by reference count and places files; Put of a
// path in fail answers that error, and content no reference holds is
// refused, as the blob index refuses it.
type fakeItems struct {
	db       *memtx.Store
	fail     map[string]error
	holdErr  error
	released []string
	// pruned lists the folders PruneFolder removed, deepest first.
	pruned []string
}

func (f *fakeItems) refs() *memtx.Table[string, int] {
	return memtx.TableOf[string, int](f.db, "fake_refs")
}

func (f *fakeItems) placed() *memtx.Table[string, artifactsapi.BundlePut] {
	return memtx.TableOf[string, artifactsapi.BundlePut](f.db, "fake_items")
}

func (f *fakeItems) Put(ctx context.Context, p artifactsapi.BundlePut) error {
	return f.db.Do(ctx, func() error {
		if err := f.fail[p.Repository+"/"+p.Path]; err != nil {
			return err
		}
		if n, _ := f.refs().Get(p.SHA256); n == 0 {
			return fmt.Errorf("%w: no content %s", kernel.ErrInvalid, p.SHA256)
		}
		n, _ := f.refs().Get(p.SHA256)
		f.refs().Put(p.SHA256, n+1)
		f.placed().Put(p.Repository+"/"+p.Path, p)
		return nil
	})
}

// Open is not part of receiving: nothing an edge does reads a file back.
func (f *fakeItems) Open(context.Context, string, string) (io.ReadCloser, error) {
	return nil, kernel.ErrNotFound
}

// Properties is not part of receiving either.
func (f *fakeItems) Properties(context.Context, string, string) (map[string][]string, error) {
	return nil, kernel.ErrNotFound
}

// SHA256 and SetProperties are the promotion's, not part of receiving.
func (f *fakeItems) SHA256(context.Context, string, string) (string, error) {
	return "", kernel.ErrNotFound
}

func (f *fakeItems) SetProperties(context.Context, string, string, map[string][]string) error {
	return kernel.ErrNotFound
}

// Delete removes the placed file; a path in fail answers that error.
func (f *fakeItems) Delete(ctx context.Context, repository, path string) error {
	return f.db.Do(ctx, func() error {
		if err := f.fail[repository+"/"+path]; err != nil {
			return err
		}
		f.placed().Del(repository + "/" + path)
		return nil
	})
}

func (f *fakeItems) DeleteFolder(context.Context, string, string) error { return nil }

// PruneFolder removes the folder and each one above it that no placed
// file lies under, as the item service does, recording each folder once
// as an already removed folder is gone; a folder in fail (keyed with a
// trailing slash) answers that error.
func (f *fakeItems) PruneFolder(ctx context.Context, repository, path string) error {
	return f.db.Do(ctx, func() error {
		if err := f.fail[repository+"/"+path+"/"]; err != nil {
			return err
		}
		for dir := repository + "/" + path; strings.Contains(dir, "/"); dir = dir[:strings.LastIndex(dir, "/")] {
			for k := range f.placed().Rows {
				if strings.HasPrefix(k, dir+"/") {
					return nil
				}
			}
			if !slices.Contains(f.pruned, dir) {
				f.pruned = append(f.pruned, dir)
			}
		}
		return nil
	})
}

func (f *fakeItems) Hold(ctx context.Context, c artifactsapi.BundleContent) error {
	if f.holdErr != nil {
		return f.holdErr
	}
	return f.db.Do(ctx, func() error {
		n, _ := f.refs().Get(c.SHA256)
		f.refs().Put(c.SHA256, n+1)
		return nil
	})
}

func (f *fakeItems) Release(ctx context.Context, sha256 string) error {
	return f.db.Do(ctx, func() error {
		n, _ := f.refs().Get(sha256)
		f.refs().Put(sha256, max(n-1, 0))
		f.released = append(f.released, sha256)
		return nil
	})
}

func (f *fakeItems) ref(t *testing.T, sha string) int {
	t.Helper()
	var n int
	_ = f.db.Do(t.Context(), func() error { n, _ = f.refs().Get(sha); return nil })
	return n
}

func (f *fakeItems) files(t *testing.T) map[string]artifactsapi.BundlePut {
	t.Helper()
	out := map[string]artifactsapi.BundlePut{}
	_ = f.db.Do(t.Context(), func() error {
		for k, v := range f.placed().Rows {
			out[k] = v
		}
		return nil
	})
	return out
}

// fakeRepos knows the repositories in its table; creating one stores it.
type fakeRepos struct {
	artifactsapi.Repositories
	db        *memtx.Store
	getErr    error
	createErr error
}

func (f *fakeRepos) table() *memtx.Table[string, repo.Config] {
	return memtx.TableOf[string, repo.Config](f.db, "fake_repos")
}

func (f *fakeRepos) Get(ctx context.Context, key string) (repo.Config, error) {
	if f.getErr != nil {
		return repo.Config{}, f.getErr
	}
	var c repo.Config
	err := f.db.Do(ctx, func() error {
		var ok bool
		if c, ok = f.table().Get(key); !ok {
			return memtx.NotFound("repository", key)
		}
		return nil
	})
	return c, err
}

func (f *fakeRepos) List(ctx context.Context, _ artifactsapi.RepoFilter) ([]repo.Config, error) {
	var out []repo.Config
	err := f.db.Do(ctx, func() error {
		out = f.table().Sorted(nil, func(a, b repo.Config) int { return strings.Compare(a.Key, b.Key) })
		return nil
	})
	return out, err
}

func (f *fakeRepos) PrepareCreate(c repo.Config, _ []repo.Config) (repo.Config, error) {
	if c.PackageType == "bogus" {
		return c, errors.New("unknown package type")
	}
	if c.PackageType == "" {
		c.PackageType = repo.Generic
	}
	return c, nil
}

func (f *fakeRepos) Create(ctx context.Context, c repo.Config) error {
	if f.createErr != nil {
		return f.createErr
	}
	return f.db.Do(ctx, func() error { f.table().Put(c.Key, c); return nil })
}

// fakeWork records what was enqueued.
type fakeWork struct{ db *memtx.Store }

func (f fakeWork) table() *memtx.Table[string, []byte] {
	return memtx.TableOf[string, []byte](f.db, "fake_work")
}

func (f fakeWork) Enqueue(ctx context.Context, kind, key string, payload []byte) error {
	if kind != ReceiveKind {
		return errors.New("unexpected kind " + kind)
	}
	return f.db.Do(ctx, func() error { f.table().Put(key, payload); return nil })
}

// take removes and returns the queued items as work items.
func (f fakeWork) take(t *testing.T) []work.WorkItem {
	t.Helper()
	var out []work.WorkItem
	_ = f.db.Tx(t.Context(), func(context.Context) error {
		for k, v := range f.table().Rows {
			out = append(out, work.WorkItem{Kind: ReceiveKind, Key: k, Payload: v})
		}
		f.table().DeleteWhere(func(string, []byte) bool { return true })
		return nil
	})
	return out
}

// fakeTransport records the status entries the edge appends.
type fakeTransport struct {
	releasesapi.DistributionTransport
	db *memtx.Store
}

func (f fakeTransport) table() *memtx.Table[string, []releasesapi.Entry] {
	return memtx.TableOf[string, []releasesapi.Entry](f.db, "fake_appended")
}

func (f fakeTransport) Append(ctx context.Context, stream string, e releasesapi.Entry) error {
	return f.db.Do(ctx, func() error {
		got, _ := f.table().Get(stream)
		f.table().Put(stream, append(got, e))
		return nil
	})
}

// rig is a receiver over an in-memory store with the fakes above.
type rig struct {
	r         *Receiver
	db        *memtx.Store
	items     *fakeItems
	repos     *fakeRepos
	work      fakeWork
	transport fakeTransport
}

const (
	origin = "jfrt@source"
	stream = "distribution:7:jfrt@edge"
)

var receiveNow = time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)

func newRig(t *testing.T, repos ...string) *rig {
	t.Helper()
	db := memtx.New()
	g := &rig{
		db: db, items: &fakeItems{db: db, fail: map[string]error{}}, repos: &fakeRepos{db: db},
		work: fakeWork{db: db}, transport: fakeTransport{db: db},
	}
	g.r = &Receiver{
		Store: relinmem.New(db), Keys: fakeKeys{}, Items: g.items, Repositories: g.repos,
		Work: g.work, Transport: g.transport, Now: func() time.Time { return receiveNow },
	}
	for _, k := range repos {
		if err := g.repos.Create(t.Context(), repo.Config{Key: k, Class: repo.Local, PackageType: repo.Generic}); err != nil {
			t.Fatal(err)
		}
	}
	return g
}

// job is what a source sends for one bundle version: its artifacts and the
// manifest signed by signer.
type job struct {
	name, version string
	arts          []releasesapi.ArtifactEntry
	sources       []string
	signer        string
	autoCreate    bool
}

func newJob(arts ...releasesapi.ArtifactEntry) job {
	sources := make([]string, len(arts))
	for i, a := range arts {
		sources[i] = "src/" + a.Path
	}
	return job{name: "app", version: "1.0", arts: arts, sources: sources, signer: "trusted"}
}

func art(repository, path, content string) releasesapi.ArtifactEntry {
	return releasesapi.ArtifactEntry{
		V: releasesapi.PayloadVersion, Repository: repository, Path: path, PackageType: "generic",
		Properties: []releasesapi.Property{{Key: "release", Values: []string{"1.0"}}},
		SHA256:     strings.Repeat(content, 64)[:64], SHA1: "sha1-" + content, MD5: "md5-" + content,
		Size: int64(len(content)),
	}
}

// manifest is the canonical manifest of j's artifacts.
func (j job) manifest() []byte {
	arts := make([]model.BundleArtifact, len(j.arts))
	for i, a := range j.arts {
		ps := make([]model.PropertyValues, len(a.Properties))
		for k, p := range a.Properties {
			ps[k] = model.PropertyValues{Key: p.Key, Values: p.Values}
		}
		arts[i] = model.BundleArtifact{
			SourcePath: j.sources[i], TargetPath: a.Repository + "/" + a.Path,
			Checksums: kernel.Checksums{SHA256: a.SHA256}, Props: ps,
		}
	}
	return signing.Canonical(model.ReleaseBundle{Name: j.name, Version: j.version}, arts)
}

func entry(t *testing.T, typ string, payload any) releasesapi.Entry {
	t.Helper()
	e, err := releasesapi.NewEntry(typ, payload)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func (j job) manifestEntry(t *testing.T, m []byte) releasesapi.Entry {
	t.Helper()
	return entry(t, releasesapi.EntryManifest, releasesapi.ManifestEntry{
		V: releasesapi.PayloadVersion, TrackerID: 7, Name: j.name, Version: j.version, Manifest: m,
		Signature: sign(j.signer, j.manifest()), JWS: "h.p.s", Description: "the app",
		ReleaseNotes:                  &releasesapi.ReleaseNotes{Syntax: "markdown", Content: "# 1.0"},
		AutoCreateMissingRepositories: j.autoCreate, SourceArtifactoryID: origin,
	})
}

func (j job) completeEntry(t *testing.T) releasesapi.Entry {
	t.Helper()
	return entry(t, releasesapi.EntryComplete, releasesapi.CompleteEntry{
		V: releasesapi.PayloadVersion, ArtifactCount: len(j.arts), ManifestSHA256: signing.Digest(j.manifest()),
	})
}

// apply applies e as the engine would, failing the test on an error.
func (g *rig) apply(t *testing.T, e releasesapi.Entry, held bool) {
	t.Helper()
	if err := g.r.Apply(t.Context(), origin, stream, e, held); err != nil {
		t.Fatalf("apply %s: %v", e.Type, err)
	}
}

// send applies j's manifest, artifacts and complete, every content held.
func (g *rig) send(t *testing.T, j job) {
	t.Helper()
	g.apply(t, j.manifestEntry(t, j.manifest()), true)
	for _, a := range j.arts {
		g.apply(t, entry(t, releasesapi.EntryArtifact, a), true)
	}
	g.apply(t, j.completeEntry(t), true)
}

// run runs every queued completion and reports how many ran.
func (g *rig) run(t *testing.T, final bool) int {
	t.Helper()
	items := g.work.take(t)
	for _, it := range items {
		it.FinalAttempt = final
		if err := g.r.Run(t.Context(), it); err != nil {
			t.Fatalf("run %s: %v", it.Key, err)
		}
	}
	return len(items)
}

func (g *rig) outcome(t *testing.T) releasesapi.StatusEntry {
	t.Helper()
	s, ok, err := g.r.Outcome(t.Context(), origin, stream)
	if err != nil || !ok {
		t.Fatalf("Outcome = %+v, %v, %v", s, ok, err)
	}
	return s
}

func (g *rig) appended(t *testing.T) []releasesapi.StatusEntry {
	t.Helper()
	var out []releasesapi.StatusEntry
	_ = g.db.Do(t.Context(), func() error {
		got, _ := g.transport.table().Get(stream)
		for _, e := range got {
			var s releasesapi.StatusEntry
			if e.Type != releasesapi.EntryStatus || releasesapi.Decode(e, &s) != nil {
				t.Fatalf("appended %+v", e)
			}
			out = append(out, s)
		}
		return nil
	})
	return out
}

// staged reports whether anything of the job is still staged.
func (g *rig) staged(t *testing.T) bool {
	t.Helper()
	_, err := g.r.Store.Received().Staged(t.Context(), origin, stream)
	arts, aerr := g.r.Store.Received().StagedArtifacts(t.Context(), origin, stream)
	if aerr != nil {
		t.Fatal(aerr)
	}
	return err == nil || len(arts) > 0
}

// wantFailed checks the job failed with general, placed nothing, released
// every hold and cleared its staging.
func (g *rig) wantFailed(t *testing.T, j job, general string) releasesapi.StatusEntry {
	t.Helper()
	s := g.outcome(t)
	if s.Status != releasesapi.StatusFailed || s.GeneralError != general {
		t.Fatalf("outcome %+v, want Failed with %q", s, general)
	}
	if got := g.items.files(t); len(got) != 0 {
		t.Fatalf("placed %v", got)
	}
	for _, a := range j.arts {
		if n := g.items.ref(t, a.SHA256); n != 0 {
			t.Fatalf("%s still held %d times", a.Path, n)
		}
	}
	if g.staged(t) {
		t.Fatal("staging kept")
	}
	if _, err := g.r.Store.Bundles().Get(t.Context(), j.name, j.version); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("recorded a version: %v", err)
	}
	return s
}

// A job whose entries arrive in order is placed once complete: each file
// at its target path with the signed manifest's properties, the version
// recorded as received, the staging cleared, its holds handed to the
// placed files, and a Completed status entry recorded and appended.
// Nothing is visible before the completion runs.
func TestUnitReceiveInOrder(t *testing.T) {
	g := newRig(t, "libs")
	j := newJob(art("libs", "a/a.bin", "a"), art("libs", "b.bin", "bb"))
	g.apply(t, j.manifestEntry(t, j.manifest()), true)
	for _, a := range j.arts {
		g.apply(t, entry(t, releasesapi.EntryArtifact, a), true)
	}
	if len(g.work.take(t)) != 0 || len(g.items.files(t)) != 0 {
		t.Fatal("work or files before complete")
	}
	if _, ok, err := g.r.Outcome(t.Context(), origin, stream); ok || err != nil {
		t.Fatalf("an outcome before complete: %v %v", ok, err)
	}
	g.apply(t, j.completeEntry(t), true)
	if _, err := g.r.Store.Bundles().Get(t.Context(), "app", "1.0"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("a version before the completion ran: %v", err)
	}
	if n := g.run(t, false); n != 1 {
		t.Fatalf("%d completions ran", n)
	}
	files := g.items.files(t)
	if len(files) != 2 || !slices.Equal(files["libs/a/a.bin"].Properties["release"], []string{"1.0"}) ||
		files["libs/b.bin"].SHA256 != j.arts[1].SHA256 {
		t.Fatalf("placed %+v", files)
	}
	for _, a := range j.arts {
		if n := g.items.ref(t, a.SHA256); n != 1 {
			t.Fatalf("%s referenced %d times, want the placed file's one", a.Path, n)
		}
	}
	rb, err := g.r.Store.Bundles().Get(t.Context(), "app", "1.0")
	if err != nil {
		t.Fatal(err)
	}
	if rb.Origin != model.BundleReceived || rb.State != model.BundleSigned ||
		rb.ManifestSHA256 != signing.Digest(j.manifest()) || rb.ManifestJWS != "h.p.s" ||
		string(rb.Signature) != sign("trusted", j.manifest()) || rb.SourceArtifactoryID != origin ||
		!rb.Created.Equal(receiveNow) || rb.Description != "the app" || rb.Notes.Content != "# 1.0" {
		t.Fatalf("received version %+v", rb)
	}
	arts, err := g.r.Store.Bundles().Artifacts(t.Context(), "app", "1.0")
	if err != nil || len(arts) != 2 || arts[0].SourcePath != "src/a/a.bin" || arts[0].Checksums.SHA1 != "sha1-a" {
		t.Fatalf("received artifacts %+v %v", arts, err)
	}
	// The record reproduces the signed manifest byte for byte.
	if got := signing.Canonical(rb, arts); string(got) != string(j.manifest()) {
		t.Fatalf("canonical of the record\n%s\nwant\n%s", got, j.manifest())
	}
	want := releasesapi.StatusEntry{
		V: 1, Status: releasesapi.StatusCompleted, TotalFiles: 2, TotalBytes: 3, DistributedFiles: 2, DistributedBytes: 3,
	}
	if s := g.outcome(t); fmt.Sprint(s) != fmt.Sprint(want) {
		t.Fatalf("outcome %+v", s)
	}
	if got := g.appended(t); len(got) != 1 || fmt.Sprint(got[0]) != fmt.Sprint(want) {
		t.Fatalf("appended %+v", got)
	}
	if g.staged(t) {
		t.Fatal("staging kept")
	}
	// Redelivered entries, complete included, place nothing again and keep
	// the recorded status.
	g.send(t, j)
	if g.run(t, false) != 0 || len(g.appended(t)) != 1 || g.items.ref(t, j.arts[0].SHA256) != 1 {
		t.Fatal("a redelivered job was redone")
	}
	// A completion asked for twice runs once.
	if err := g.r.Run(t.Context(), work.WorkItem{
		Key:     ReceiveKey(origin, stream),
		Payload: []byte(`{"origin":"` + origin + `","stream":"` + stream + `"}`),
	}); err != nil {
		t.Fatal(err)
	}
	if len(g.appended(t)) != 1 {
		t.Fatal("a second run recorded again")
	}
}

// Entries out of order and redelivered, with content fetched later, still
// complete once complete and every content are there; Pending and Publish
// follow sync.Applier's rules.
func TestUnitReceiveOutOfOrder(t *testing.T) {
	g := newRig(t, "libs")
	a, b := art("libs", "a.bin", "a"), art("libs", "b.bin", "bb")
	j := newJob(a, b)
	ctx := t.Context()
	// The complete and an artifact arrive ahead of the manifest; one
	// artifact's content failed to fetch.
	g.apply(t, entry(t, releasesapi.EntryArtifact, b), false)
	g.apply(t, entry(t, releasesapi.EntryArtifact, a), true)
	g.apply(t, entry(t, releasesapi.EntryArtifact, a), true)
	g.apply(t, j.completeEntry(t), true)
	g.apply(t, j.manifestEntry(t, j.manifest()), true)
	g.apply(t, entry(t, releasesapi.EntryArtifact, b), false)
	if g.items.ref(t, a.SHA256) != 1 {
		t.Fatalf("a redelivered held artifact holds %d times", g.items.ref(t, a.SHA256))
	}
	if n := g.run(t, false); n != 0 {
		t.Fatal("completed while content is missing")
	}
	sizes, err := g.r.Pending(ctx, stream, b.SHA256)
	if err != nil || !slices.Equal(sizes, []int64{2}) {
		t.Fatalf("Pending = %v, %v", sizes, err)
	}
	// Content of another size publishes nothing.
	if err := g.r.Publish(ctx, stream, b.SHA256, 5); err != nil {
		t.Fatal(err)
	}
	if g.run(t, false) != 0 {
		t.Fatal("published on a size mismatch")
	}
	if err := g.r.Publish(ctx, stream, b.SHA256, 2); err != nil {
		t.Fatal(err)
	}
	if sizes, err := g.r.Pending(ctx, stream, b.SHA256); err != nil || len(sizes) != 0 {
		t.Fatalf("Pending after Publish = %v, %v", sizes, err)
	}
	if g.run(t, false) != 1 {
		t.Fatal("no completion after the last content")
	}
	if s := g.outcome(t); s.Status != releasesapi.StatusCompleted || len(g.items.files(t)) != 2 {
		t.Fatalf("outcome %+v, files %v", s, g.items.files(t))
	}
	// A held artifact redelivered with other content swaps its hold.
	g2 := newRig(t, "libs")
	g2.apply(t, entry(t, releasesapi.EntryArtifact, a), true)
	changed := a
	changed.SHA256 = strings.Repeat("c", 64)
	g2.apply(t, entry(t, releasesapi.EntryArtifact, changed), true)
	if g2.items.ref(t, a.SHA256) != 0 || g2.items.ref(t, changed.SHA256) != 1 {
		t.Fatal("the replaced content kept its hold")
	}
}

// A manifest whose artifact SHA-256 changed after signing, the signature
// kept, fails verification: nothing placed, staging cleared, holds dropped.
// So does a signature by a key the edge does not trust, and a source
// without trusted keys.
func TestUnitReceiveVerification(t *testing.T) {
	for name, tc := range map[string]struct {
		alter   func(*job) []byte
		keys    func(*Receiver)
		general string
	}{
		"tampered checksum": {alter: func(j *job) []byte {
			tampered := *j
			tampered.arts = slices.Clone(j.arts)
			tampered.arts[0].SHA256 = strings.Repeat("f", 64)
			return tampered.manifest()
		}, general: releasesapi.GeneralSignature},
		"untrusted key": {
			alter:   func(j *job) []byte { j.signer = "stranger"; return j.manifest() },
			general: releasesapi.GeneralSignature,
		},
		"no trusted keys": {keys: func(r *Receiver) { r.Keys = nil }, general: releasesapi.GeneralSignature},
	} {
		t.Run(name, func(t *testing.T) {
			g := newRig(t, "libs")
			j := newJob(art("libs", "a.bin", "a"))
			m := j.manifest()
			if tc.alter != nil {
				m = tc.alter(&j)
			}
			if tc.keys != nil {
				tc.keys(g.r)
			}
			g.apply(t, j.manifestEntry(t, m), true)
			g.apply(t, entry(t, releasesapi.EntryArtifact, j.arts[0]), true)
			g.apply(t, entry(t, releasesapi.EntryComplete, releasesapi.CompleteEntry{
				V: 1, ArtifactCount: 1, ManifestSHA256: signing.Digest(m),
			}), true)
			g.run(t, false)
			g.wantFailed(t, j, tc.general)
			if got := g.appended(t); len(got) != 1 || got[0].Status != releasesapi.StatusFailed {
				t.Fatalf("appended %+v", got)
			}
		})
	}
}

// The checks after the signature: the complete entry's digest, the
// manifest's name, and the artifact list against what was staged.
func TestUnitReceiveManifestChecks(t *testing.T) {
	a, b := art("libs", "a.bin", "a"), art("libs", "b.bin", "bb")
	for name, tc := range map[string]struct {
		send    func(t *testing.T, g *rig, j job)
		general string
		files   []string
	}{
		"digest": {send: func(t *testing.T, g *rig, j job) {
			g.apply(t, j.manifestEntry(t, j.manifest()), true)
			g.apply(t, entry(t, releasesapi.EntryArtifact, a), true)
			g.apply(t, entry(t, releasesapi.EntryComplete, releasesapi.CompleteEntry{
				V: 1, ArtifactCount: 1,
				ManifestSHA256: "00",
			}), true)
		}, general: releasesapi.GeneralManifestChecksum},
		"name": {send: func(t *testing.T, g *rig, j job) {
			var m releasesapi.ManifestEntry
			if err := releasesapi.Decode(j.manifestEntry(t, j.manifest()), &m); err != nil {
				t.Fatal(err)
			}
			m.Name = "other"
			g.apply(t, entry(t, releasesapi.EntryManifest, m), true)
			g.apply(t, entry(t, releasesapi.EntryArtifact, a), true)
			g.apply(t, j.completeEntry(t), true)
		}, general: releasesapi.GeneralManifestMismatch, files: []string{"the manifest does not name other/1.0"}},
		"extra artifact": {send: func(t *testing.T, g *rig, j job) {
			g.apply(t, j.manifestEntry(t, j.manifest()), true)
			g.apply(t, entry(t, releasesapi.EntryArtifact, a), true)
			g.apply(t, entry(t, releasesapi.EntryArtifact, b), true)
			g.apply(t, j.completeEntry(t), true)
		}, general: releasesapi.GeneralManifestMismatch, files: []string{"libs/b.bin: not in the manifest"}},
		"checksum": {send: func(t *testing.T, g *rig, j job) {
			changed := a
			changed.SHA256 = strings.Repeat("e", 64)
			g.apply(t, j.manifestEntry(t, j.manifest()), true)
			g.apply(t, entry(t, releasesapi.EntryArtifact, changed), true)
			g.apply(t, j.completeEntry(t), true)
		}, general: releasesapi.GeneralManifestMismatch, files: []string{"libs/a.bin: checksum differs from the manifest"}},
		"properties": {send: func(t *testing.T, g *rig, j job) {
			changed := a
			changed.Properties = []releasesapi.Property{{Key: "release", Values: []string{"2.0"}}}
			g.apply(t, j.manifestEntry(t, j.manifest()), true)
			g.apply(t, entry(t, releasesapi.EntryArtifact, changed), true)
			g.apply(t, j.completeEntry(t), true)
		}, general: releasesapi.GeneralManifestMismatch, files: []string{"libs/a.bin: properties differ from the manifest"}},
		"missing artifact": {
			send: func(t *testing.T, g *rig, j job) {
				g.apply(t, j.manifestEntry(t, j.manifest()), true)
				g.apply(t, entry(t, releasesapi.EntryArtifact, b), true)
				g.apply(t, j.completeEntry(t), true)
			}, general: releasesapi.GeneralManifestMismatch,
			files: []string{"libs/a.bin: not received", "libs/b.bin: not in the manifest"},
		},
		"count": {send: func(t *testing.T, g *rig, j job) {
			g.apply(t, j.manifestEntry(t, j.manifest()), true)
			g.apply(t, entry(t, releasesapi.EntryArtifact, a), true)
			g.apply(t, entry(t, releasesapi.EntryComplete, releasesapi.CompleteEntry{
				V: 1, ArtifactCount: 0,
				ManifestSHA256: signing.Digest(j.manifest()),
			}), true)
		}, general: releasesapi.GeneralManifestMismatch, files: []string{"1 artifacts received, 1 listed and 0 sent"}},
	} {
		t.Run(name, func(t *testing.T) {
			g := newRig(t, "libs")
			j := newJob(a)
			tc.send(t, g, j)
			g.run(t, false)
			s := g.wantFailed(t, newJob(a, b), tc.general)
			if !slices.Equal(s.FileErrors, tc.files) {
				t.Fatalf("file errors %q, want %q", s.FileErrors, tc.files)
			}
		})
	}
}

// A missing target repository is created as a local repository of the
// entry's package type when the job asks, and fails the job otherwise.
func TestUnitReceiveMissingRepository(t *testing.T) {
	g := newRig(t)
	j := newJob(art("npm-local", "a.tgz", "a"))
	g.send(t, j)
	g.run(t, false)
	g.wantFailed(t, j, fmt.Sprintf(releasesapi.GeneralMissingRepo, "npm-local"))

	g = newRig(t)
	j.autoCreate = true
	j.arts[0].PackageType = "npm"
	g.send(t, j)
	g.run(t, false)
	if s := g.outcome(t); s.Status != releasesapi.StatusCompleted {
		t.Fatalf("outcome %+v", s)
	}
	c, err := g.repos.Get(t.Context(), "npm-local")
	if err != nil || c.Class != repo.Local || c.PackageType != repo.NPM {
		t.Fatalf("created %+v %v", c, err)
	}

	// A repository that cannot be created fails the job with the reason.
	g = newRig(t)
	j.arts[0].PackageType = "bogus"
	g.send(t, j)
	g.run(t, false)
	s := g.wantFailed(t, j, fmt.Sprintf(releasesapi.GeneralMissingRepo, "npm-local"))
	if len(s.FileErrors) != 1 || !strings.Contains(s.FileErrors[0], "unknown package type") {
		t.Fatalf("file errors %q", s.FileErrors)
	}
}

// abort discards the staging and records Failed with Distribution aborted;
// an abort after the job finished changes nothing.
func TestUnitReceiveAbort(t *testing.T) {
	g := newRig(t, "libs")
	j := newJob(art("libs", "a.bin", "a"))
	g.apply(t, j.manifestEntry(t, j.manifest()), true)
	g.apply(t, entry(t, releasesapi.EntryArtifact, j.arts[0]), true)
	g.apply(t, entry(t, releasesapi.EntryAbort, releasesapi.AbortEntry{V: 1}), true)
	g.wantFailed(t, j, releasesapi.GeneralAborted)
	// The complete that was already on its way finds the job finished.
	g.apply(t, j.completeEntry(t), true)
	if g.run(t, false) != 0 || g.staged(t) {
		t.Fatal("a complete after the abort staged or completed")
	}

	g = newRig(t, "libs")
	g.send(t, j)
	g.run(t, false)
	g.apply(t, entry(t, releasesapi.EntryAbort, releasesapi.AbortEntry{V: 1}), true)
	if s := g.outcome(t); s.Status != releasesapi.StatusCompleted {
		t.Fatalf("an abort after completion: %+v", s)
	}
}

// A job the stream kind expires (#2136) fails with GeneralLost, releases
// every hold and clears its staging, appending its status once; its
// queued completion then does nothing. Expiring a finished job keeps its
// outcome. Jobs names each staged or finished job, and none once
// discarded.
func TestUnitReceiveExpire(t *testing.T) {
	g := newRig(t, "libs")
	j := newJob(art("libs", "a.bin", "a"), art("libs", "b.bin", "b"))
	g.apply(t, j.manifestEntry(t, j.manifest()), true)
	g.apply(t, entry(t, releasesapi.EntryArtifact, j.arts[0]), true)
	g.apply(t, entry(t, releasesapi.EntryArtifact, j.arts[1]), true)
	g.apply(t, j.completeEntry(t), true)
	jobs, err := g.r.Jobs(t.Context())
	if err != nil || !slices.Equal(jobs, []releasesapi.ReceivedJob{{Origin: origin, Stream: stream}}) {
		t.Fatalf("Jobs = %+v, %v", jobs, err)
	}
	if err := g.r.Expire(t.Context(), origin, stream); err != nil {
		t.Fatal(err)
	}
	g.wantFailed(t, j, releasesapi.GeneralLost)
	if g.run(t, false) != 1 || len(g.appended(t)) != 1 {
		t.Fatalf("appended %+v", g.appended(t))
	}
	if err := g.r.Expire(t.Context(), origin, stream); err != nil || len(g.appended(t)) != 1 {
		t.Fatalf("a second expiry: %v, %+v", err, g.appended(t))
	}
	jobs, err = g.r.Jobs(t.Context())
	if err != nil || len(jobs) != 1 {
		t.Fatalf("Jobs of a finished job = %+v, %v", jobs, err)
	}
	if err := g.r.Discard(t.Context(), origin, stream); err != nil {
		t.Fatal(err)
	}
	if jobs, err = g.r.Jobs(t.Context()); err != nil || len(jobs) != 0 {
		t.Fatalf("Jobs once discarded = %+v, %v", jobs, err)
	}

	g = newRig(t, "libs")
	g.send(t, j)
	g.run(t, false)
	if err := g.r.Expire(t.Context(), origin, stream); err != nil {
		t.Fatal(err)
	}
	if s := g.outcome(t); s.Status != releasesapi.StatusCompleted {
		t.Fatalf("an expiry after completion: %+v", s)
	}
}

// A placement the artifacts module refuses halfway rolls every placement
// of the job back and fails it with the file's reason; a store failure is
// returned for the queue to retry, and recorded as the failure on the
// item's final attempt.
func TestUnitReceivePlacementFault(t *testing.T) {
	g := newRig(t, "libs")
	j := newJob(art("libs", "a.bin", "a"), art("libs", "b.bin", "bb"))
	g.items.fail["libs/b.bin"] = fmt.Errorf("%w: a folder is in the way", kernel.ErrConflict)
	g.send(t, j)
	g.run(t, false)
	s := g.wantFailed(t, j, releasesapi.GeneralPlacement)
	if len(s.FileErrors) != 1 || !strings.HasPrefix(s.FileErrors[0], "libs/b.bin: ") {
		t.Fatalf("file errors %q", s.FileErrors)
	}

	g = newRig(t, "libs")
	g.items.fail["libs/b.bin"] = fmt.Errorf("%w: database gone", kernel.ErrStore)
	g.send(t, j)
	items := g.work.take(t)
	if len(items) != 1 {
		t.Fatalf("%d items", len(items))
	}
	if err := g.r.Run(t.Context(), items[0]); !errors.Is(err, kernel.ErrStore) {
		t.Fatalf("a store failure = %v", err)
	}
	if _, ok, _ := g.r.Outcome(t.Context(), origin, stream); ok || !g.staged(t) || len(g.items.files(t)) != 0 {
		t.Fatal("a retryable failure ended the job or placed a file")
	}
	items[0].FinalAttempt = true
	if err := g.r.Run(t.Context(), items[0]); err != nil {
		t.Fatal(err)
	}
	g.wantFailed(t, j, releasesapi.GeneralPlacement)

	// Repository lookups and creation fail the same two ways.
	g = newRig(t)
	g.repos.getErr = fmt.Errorf("%w: lookup", kernel.ErrStore)
	g.send(t, j)
	if err := g.r.Run(t.Context(), g.work.take(t)[0]); !errors.Is(err, kernel.ErrStore) {
		t.Fatalf("a failed lookup = %v", err)
	}
	g = newRig(t)
	j.autoCreate = true
	g.repos.createErr = fmt.Errorf("%w: create", kernel.ErrStore)
	g.send(t, j)
	if err := g.r.Run(t.Context(), g.work.take(t)[0]); !errors.Is(err, kernel.ErrStore) {
		t.Fatalf("a failed create = %v", err)
	}
	g.repos.createErr = fmt.Errorf("%w: taken", kernel.ErrConflict)
	g.send(t, j)
	g.run(t, false)
	g.wantFailed(t, j, fmt.Sprintf(releasesapi.GeneralMissingRepo, "libs"))
	// A verifier that cannot read the trusted keys is retried too.
	g = newRig(t, "libs")
	g.r.Keys = fakeKeys{err: fmt.Errorf("%w: keys", kernel.ErrStore)}
	g.send(t, j)
	if err := g.r.Run(t.Context(), g.work.take(t)[0]); !errors.Is(err, kernel.ErrStore) {
		t.Fatalf("a failed verifier = %v", err)
	}
}

// A version received before with the same manifest completes again; any
// other version of that name and version fails the job.
func TestUnitReceiveExistingVersion(t *testing.T) {
	g := newRig(t, "libs")
	j := newJob(art("libs", "a.bin", "a"))
	g.send(t, j)
	g.run(t, false)
	if err := g.r.Discard(t.Context(), origin, stream); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := g.r.Outcome(t.Context(), origin, stream); ok || err != nil {
		t.Fatalf("Outcome after Discard = %v %v", ok, err)
	}
	g.send(t, j)
	g.run(t, false)
	if s := g.outcome(t); s.Status != releasesapi.StatusCompleted {
		t.Fatalf("the same version again: %+v", s)
	}

	g = newRig(t, "libs")
	if err := g.r.Store.Bundles().Create(t.Context(), model.ReleaseBundle{
		Name: "app", Version: "1.0", State: model.BundleOpen, Origin: model.BundleSource,
	}, nil); err != nil {
		t.Fatal(err)
	}
	g.send(t, j)
	g.run(t, false)
	if s := g.outcome(t); s.Status != releasesapi.StatusFailed ||
		s.GeneralError != fmt.Sprintf(releasesapi.GeneralExists, "app", "1.0") || len(g.items.files(t)) != 0 {
		t.Fatalf("a source version of that name: %+v", s)
	}
}

// Entries Apply refuses or skips, Discard of a staged job, and the
// queue's payloads Run cannot read.
func TestUnitReceiveEntries(t *testing.T) {
	g := newRig(t, "libs")
	ctx := t.Context()
	a := art("libs", "a.bin", "a")
	for name, e := range map[string]releasesapi.Entry{
		"status": entry(t, releasesapi.EntryStatus, releasesapi.StatusEntry{V: 1}),
		"later":  {Type: "distribution.later", Payload: []byte(`{"v":2}`)},
	} {
		if err := g.r.Apply(ctx, origin, stream, e, true); err != nil || g.staged(t) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	bad := entry(t, releasesapi.EntryArtifact, a)
	bad.BlobSHA256 = strings.Repeat("0", 64)
	noPath := a
	noPath.Path = "/"
	for name, e := range map[string]releasesapi.Entry{
		"not JSON":       {Type: releasesapi.EntryManifest, Payload: []byte("{")},
		"version 2":      {Type: releasesapi.EntryComplete, Payload: []byte(`{"v":2}`)},
		"version 0":      {Type: releasesapi.EntryAbort, Payload: []byte(`{}`)},
		"other content":  bad,
		"no path":        entry(t, releasesapi.EntryArtifact, noPath),
		"artifact bytes": {Type: releasesapi.EntryArtifact, Payload: []byte(`{"v":1,"size":"x"}`)},
	} {
		if err := g.r.Apply(ctx, origin, stream, e, true); !errors.Is(err, kernel.ErrInvalid) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	// A hold the artifacts module refuses stops the entry, for the engine
	// to retry.
	g.items.holdErr = fmt.Errorf("%w: gone", kernel.ErrInvalid)
	if err := g.r.Apply(ctx, origin, stream, entry(t, releasesapi.EntryArtifact, a), true); !errors.Is(err, kernel.ErrInvalid) {
		t.Fatalf("refused hold: %v", err)
	}
	g.items.holdErr = nil
	// Discard drops a staged job's holds and staging.
	g.apply(t, entry(t, releasesapi.EntryArtifact, a), true)
	if err := g.r.Discard(ctx, origin, stream); err != nil {
		t.Fatal(err)
	}
	if g.staged(t) || g.items.ref(t, a.SHA256) != 0 {
		t.Fatal("Discard kept the job")
	}
	for _, payload := range []string{"{", `{"origin":"","stream":"s"}`} {
		if err := g.r.Run(ctx, work.WorkItem{Key: "k", Payload: []byte(payload)}); err != nil {
			t.Fatalf("Run(%s) = %v", payload, err)
		}
	}
	if ReceiveKey("o", "s") != "o s" {
		t.Fatal(ReceiveKey("o", "s"))
	}
	// NewEntry carries an artifact's content in either form.
	if e := entry(t, releasesapi.EntryArtifact, &a); e.BlobSHA256 != a.SHA256 || e.BlobSize != a.Size {
		t.Fatalf("entry %+v", e)
	}
	if _, err := releasesapi.NewEntry("x", func() {}); err == nil {
		t.Fatal("NewEntry encoded a func")
	}
}
