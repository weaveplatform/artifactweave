package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/gc"
	fedmodel "github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
	releasesapi "github.com/weaveplatform/artifactweave/internal/releases/api"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/signing"
)

// receiveRig is an edge runtime on SQLite with a trusted bundle key, and
// what a source would send it.
type receiveRig struct {
	rt      *Runtime
	applier releasesapi.DistributionApplier
}

func openEdge(t *testing.T) receiveRig {
	t.Helper()
	ctx := t.Context()
	cfg := testConfig(t)
	cfg.Distribution.EdgeRole = true
	rt, err := OpenRuntime(ctx, cfg, slog.New(slog.DiscardHandler), RuntimeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rt.Close(context.WithoutCancel(ctx)) })
	if _, err := rt.modules.access.API().TrustedKeys.Add(ctx, "source", testKeys().gpgPublic); err != nil {
		t.Fatal(err)
	}
	applier := rt.modules.releases.API().Distribution
	if applier == nil {
		t.Fatal("the runtime's releases module cannot receive")
	}
	return receiveRig{rt: rt, applier: applier}
}

// store puts content into the edge's blob store unindexed, as the peer
// engine fetches it, and returns its SHA-256.
func (g receiveRig) store(t *testing.T, content string) string {
	t.Helper()
	ctx := t.Context()
	sum := sha256.Sum256([]byte(content))
	sha := hex.EncodeToString(sum[:])
	up, err := g.rt.Blobs.BeginUpload(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := up.Append(ctx, strings.NewReader(content)); err != nil {
		t.Fatal(err)
	}
	if _, err := up.Commit(ctx, blob.Digests{SHA256: sha}); err != nil {
		t.Fatal(err)
	}
	return sha
}

type sent struct {
	repo, path, content string
}

// job returns the entries of a job for files, its manifest signed with the
// fixture's GPG key; tamper changes the first artifact's checksum in the
// manifest after signing.
func (g receiveRig) job(t *testing.T, version string, files []sent, tamper bool) []releasesapi.Entry {
	t.Helper()
	arts := make([]model.BundleArtifact, len(files))
	entries := make([]releasesapi.Entry, 0, len(files)+2)
	for i, f := range files {
		sha := g.store(t, f.content)
		arts[i] = model.BundleArtifact{
			SourcePath: "src/" + f.path, TargetPath: f.repo + "/" + f.path,
			Checksums: kernel.Checksums{SHA256: sha},
			Props:     []model.PropertyValues{{Key: "release", Values: []string{version}}},
		}
		e, err := releasesapi.NewEntry(releasesapi.EntryArtifact, releasesapi.ArtifactEntry{
			V: 1, Repository: f.repo, Path: f.path, PackageType: "generic", SHA256: sha,
			Size: int64(len(f.content)), Properties: []releasesapi.Property{{Key: "release", Values: []string{version}}},
		})
		if err != nil {
			t.Fatal(err)
		}
		entries = append(entries, e)
	}
	b := model.ReleaseBundle{Name: "app", Version: version}
	canonical := signing.Canonical(b, arts)
	signature, err := signing.Sign(canonical, accessapi.BundleSigningKey{PrivateKey: testKeys().gpgPrivate}, "")
	if err != nil {
		t.Fatal(err)
	}
	if tamper {
		arts[0].Checksums.SHA256 = strings.Repeat("0", 64)
		canonical = signing.Canonical(b, arts)
	}
	m, err := releasesapi.NewEntry(releasesapi.EntryManifest, releasesapi.ManifestEntry{
		V: 1, TrackerID: 1, Name: "app", Version: version, Manifest: canonical, Signature: string(signature),
		SourceArtifactoryID: "jfrt@source",
	})
	if err != nil {
		t.Fatal(err)
	}
	c, err := releasesapi.NewEntry(releasesapi.EntryComplete, releasesapi.CompleteEntry{
		V: 1, ArtifactCount: len(files), ManifestSHA256: signing.Digest(canonical),
	})
	if err != nil {
		t.Fatal(err)
	}
	return append(append([]releasesapi.Entry{m}, entries...), c)
}

// apply hands entries to the applier as the distribution stream kind does,
// after registering the stream as the edge's: the receiver appends its
// status entry through the bound transport, which refuses a stream the
// kind has not registered.
func (g receiveRig) apply(t *testing.T, stream string, entries ...releasesapi.Entry) {
	t.Helper()
	err := g.rt.Store.DistributionStreams().Register(t.Context(), fedmodel.DistributionJob{
		Stream: stream, Peer: "jfrt@source", Role: fedmodel.DistributionEdge, State: fedmodel.DistributionOpen,
		Created: time.Now(),
	})
	if err != nil && !errors.Is(err, kernel.ErrConflict) {
		t.Fatal(err)
	}
	for _, e := range entries {
		if err := g.applier.Apply(t.Context(), "jfrt@source", stream, e, true); err != nil {
			t.Fatalf("apply %s: %v", e.Type, err)
		}
	}
}

func (g receiveRig) outcome(t *testing.T, stream string) releasesapi.StatusEntry {
	t.Helper()
	if err := g.rt.Work.WaitIdle(t.Context()); err != nil {
		t.Fatal(err)
	}
	s, ok, err := g.applier.Outcome(t.Context(), "jfrt@source", stream)
	if err != nil || !ok {
		t.Fatalf("Outcome = %+v %v %v", s, ok, err)
	}
	return s
}

func (g receiveRig) placed(t *testing.T, repoKey, path string) bool {
	t.Helper()
	_, err := g.rt.Store.Items().Get(t.Context(), repoKey, false, path)
	if err != nil && !errors.Is(err, kernel.ErrNotFound) {
		t.Fatal(err)
	}
	return err == nil
}

// An edge on SQLite receives a signed job into an ordinary local
// repository, which a client may not write: the placement carries the
// distribution marker. Staged content survives garbage collection runs
// before complete, while content nothing holds is collected; nothing is
// visible until complete. A manifest altered after signing then fails on
// the edge with nothing placed, and a placement the repository's patterns
// refuse halfway rolls the whole job back.
func TestAccReceiveDistributedBundle(t *testing.T) {
	g := openEdge(t)
	ctx := t.Context()
	if _, err := g.rt.Store.Repos().Get(ctx, artifactsapi.EdgeUploadsRepository); err != nil {
		t.Fatalf("not an edge: %v", err)
	}
	excludes := "refused/**"
	if err := g.rt.Store.Repos().Create(ctx, *repo.Defaults(&repo.Config{
		Key: "libs", Class: repo.Local, PackageType: repo.Generic, ExcludesPattern: &excludes,
	})); err != nil {
		t.Fatal(err)
	}

	const stream = "distribution:1:jfrt@edge"
	entries := g.job(t, "1.0", []sent{{"libs", "a/a.bin", "alpha"}, {"libs", "b.bin", "bravo"}}, false)
	g.apply(t, stream, entries[:len(entries)-1]...)
	stray := g.store(t, "nothing holds this")

	// Two collection passes a grace period apart remove unreferenced and
	// unindexed content; the staged content stays.
	var clock atomic.Int64
	clock.Store(time.Now().Add(time.Hour).UnixNano())
	collector, err := gc.New(g.rt.Store, g.rt.Blobs, gc.Options{
		Grace: time.Minute, Now: func() time.Time { return time.Unix(0, clock.Load()) },
	})
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := collector.Run(ctx); err != nil {
			t.Fatal(err)
		}
		clock.Add(int64(2 * time.Minute))
	}
	if ok, err := g.rt.Blobs.Exists(ctx, stray); err != nil || ok {
		t.Fatalf("the stray content survived the collection: %v %v", ok, err)
	}
	var art releasesapi.ArtifactEntry
	if err := releasesapi.Decode(entries[1], &art); err != nil {
		t.Fatal(err)
	}
	if ok, err := g.rt.Blobs.Exists(ctx, art.SHA256); err != nil || !ok {
		t.Fatalf("staged content collected: %v %v", ok, err)
	}
	if g.placed(t, "libs", "a/a.bin") {
		t.Fatal("placed before complete")
	}
	if _, err := g.rt.Store.Bundles().Get(ctx, "app", "1.0"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("a received version before complete: %v", err)
	}

	g.apply(t, stream, entries[len(entries)-1])
	if s := g.outcome(t, stream); s.Status != releasesapi.StatusCompleted || s.DistributedFiles != 2 {
		t.Fatalf("outcome %+v", s)
	}
	if !g.placed(t, "libs", "a/a.bin") || !g.placed(t, "libs", "b.bin") {
		t.Fatal("not placed")
	}
	rb, err := g.rt.Store.Bundles().Get(ctx, "app", "1.0")
	if err != nil || rb.Origin != model.BundleReceived || rb.SourceArtifactoryID != "jfrt@source" {
		t.Fatalf("received version %+v %v", rb, err)
	}

	const tampered = "distribution:2:jfrt@edge"
	g.apply(t, tampered, g.job(t, "2.0", []sent{{"libs", "c.bin", "charlie"}}, true)...)
	if s := g.outcome(t, tampered); s.Status != releasesapi.StatusFailed || s.GeneralError != releasesapi.GeneralSignature {
		t.Fatalf("tampered outcome %+v", s)
	}
	if g.placed(t, "libs", "c.bin") {
		t.Fatal("a tampered job placed a file")
	}

	const refused = "distribution:3:jfrt@edge"
	g.apply(t, refused, g.job(t, "3.0", []sent{{"libs", "d.bin", "delta"}, {"libs", "refused/e.bin", "echo"}}, false)...)
	s := g.outcome(t, refused)
	if s.Status != releasesapi.StatusFailed || s.GeneralError != releasesapi.GeneralPlacement ||
		len(s.FileErrors) != 1 || !strings.HasPrefix(s.FileErrors[0], "libs/refused/e.bin: ") {
		t.Fatalf("refused outcome %+v", s)
	}
	if g.placed(t, "libs", "d.bin") {
		t.Fatal("the refused job's first file stayed placed")
	}
	if _, err := g.rt.Store.Bundles().Get(ctx, "app", "3.0"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("the refused job recorded a version: %v", err)
	}
}
