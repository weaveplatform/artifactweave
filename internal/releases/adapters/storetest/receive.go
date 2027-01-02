package storetest

import (
	"context"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/port"
)

func runReceive(t *testing.T, newStore Factory) {
	t.Helper()
	t.Run("Staging", func(t *testing.T) { testStaging(t, newStore(t)) })
	t.Run("StagedArtifacts", func(t *testing.T) { testStagedArtifacts(t, newStore(t)) })
	t.Run("Receipts", func(t *testing.T) { testReceipts(t, newStore(t)) })
	t.Run("Jobs", func(t *testing.T) { testJobs(t, newStore(t)) })
}

// fxStaged is a staged job with every field set.
func fxStaged(origin, stream string) model.StagedBundle {
	return model.StagedBundle{
		Origin: origin, Stream: stream, TrackerID: 7, Name: "app", Version: "1.0",
		Manifest: []byte(`{"artifacts":[],"name":"app","version":"1.0"}`), Signature: []byte("-----sig-----"),
		ManifestJWS: "h.p.s", Description: "the app", Notes: model.ReleaseNotes{Syntax: "markdown", Content: "# 1.0"},
		AutoCreate: true, SourceArtifactoryID: "jfrt@source", Completed: true, ArtifactCount: 2,
		ManifestSHA256: "ab12", Updated: storekit.At(1),
	}
}

// fxStagedArtifact is a staged artifact of origin's job on stream.
func fxStagedArtifact(origin, stream, repo, path, sha string, size int64) model.StagedArtifact {
	return model.StagedArtifact{
		Origin: origin, Stream: stream, Repository: repo, Path: path, PackageType: "generic",
		Props:     []model.PropertyValues{{Key: "k", Values: []string{"a", "b"}}},
		Checksums: kernel.Checksums{SHA256: sha, SHA1: "s1-" + sha, MD5: "m5-" + sha}, Size: size,
	}
}

// testStaging: a staged job reads back whole, inside and outside a
// transaction; a put replaces it; an empty job (an artifact ahead of the
// manifest) reads back empty; clearing removes it and its artifacts, and
// clearing nothing is not an error.
func testStaging(t *testing.T, s port.Store) {
	ctx := context.Background()
	rs := s.Received()
	_, err := rs.Staged(ctx, "jfrt@a", "distribution:1:e")
	storekit.WantErr(t, err, kernel.ErrNotFound)
	b := fxStaged("jfrt@a", "distribution:1:e")
	storekit.Must(t, rs.PutStaged(ctx, b))
	storekit.Same(t, "Staged", storekit.Want(b), storekit.Get[model.StagedBundle](t)(rs.Staged(ctx, b.Origin, b.Stream)))
	storekit.Must(t, s.Tx(ctx, func(ctx context.Context) error {
		storekit.Same(t, "Staged locked", storekit.Want(b), storekit.Get[model.StagedBundle](t)(rs.Staged(ctx, b.Origin, b.Stream)))
		return nil
	}))
	b.Completed, b.ArtifactCount, b.ManifestSHA256, b.Notes = false, 0, "", model.ReleaseNotes{}
	b.Remove = true
	storekit.Must(t, rs.PutStaged(ctx, b))
	storekit.Same(t, "Staged replaced", storekit.Want(b), storekit.Get[model.StagedBundle](t)(rs.Staged(ctx, b.Origin, b.Stream)))
	empty := model.StagedBundle{Origin: "jfrt@b", Stream: "distribution:1:e", Updated: storekit.At(2)}
	storekit.Must(t, rs.PutStaged(ctx, empty))
	storekit.Same(t, "an empty job", storekit.Want(empty),
		storekit.Get[model.StagedBundle](t)(rs.Staged(ctx, empty.Origin, empty.Stream)))
	storekit.Must(t, rs.StageArtifact(ctx, fxStagedArtifact(b.Origin, b.Stream, "libs", "a.bin", "s1", 1)))
	storekit.Must(t, rs.ClearStaging(ctx, b.Origin, b.Stream))
	_, err = rs.Staged(ctx, b.Origin, b.Stream)
	storekit.WantErr(t, err, kernel.ErrNotFound)
	storekit.Same(t, "artifacts after clearing", 0,
		len(storekit.Get[[]model.StagedArtifact](t)(rs.StagedArtifacts(ctx, b.Origin, b.Stream))))
	storekit.Must(t, rs.ClearStaging(ctx, b.Origin, b.Stream))
	// The other origin's job on the same stream is untouched.
	storekit.Same(t, "the other job", storekit.Want(empty),
		storekit.Get[model.StagedBundle](t)(rs.Staged(ctx, empty.Origin, empty.Stream)))
}

// testStagedArtifacts: artifacts stage only under a staged job, replace by
// target path, list by repository and path, and WaitingOn selects the
// stream's unheld artifacts of one content across origins.
func testStagedArtifacts(t *testing.T, s port.Store) {
	ctx := context.Background()
	rs := s.Received()
	const stream = "distribution:1:e"
	err := rs.StageArtifact(ctx, fxStagedArtifact("jfrt@a", stream, "libs", "a.bin", "s1", 1))
	storekit.WantErr(t, err, kernel.ErrNotFound)
	for _, origin := range []string{"jfrt@a", "jfrt@b"} {
		storekit.Must(t, rs.PutStaged(ctx, model.StagedBundle{Origin: origin, Stream: stream}))
	}
	storekit.Must(t, rs.PutStaged(ctx, model.StagedBundle{Origin: "jfrt@a", Stream: "distribution:2:e"}))
	b2 := fxStagedArtifact("jfrt@a", stream, "libs", "b/b.bin", "s2", 2)
	a1 := fxStagedArtifact("jfrt@a", stream, "libs", "a.bin", "s1", 1)
	other := fxStagedArtifact("jfrt@a", stream, "apps", "z.bin", "s1", 3)
	other.Props = nil
	fromB := fxStagedArtifact("jfrt@b", stream, "libs", "a.bin", "s1", 1)
	elsewhere := fxStagedArtifact("jfrt@a", "distribution:2:e", "libs", "a.bin", "s1", 1)
	for _, a := range []model.StagedArtifact{b2, a1, other, fromB, elsewhere} {
		storekit.Must(t, rs.StageArtifact(ctx, a))
	}
	want := []model.StagedArtifact{other, a1, b2}
	storekit.Same(t, "StagedArtifacts", storekit.Want(want),
		storekit.Get[[]model.StagedArtifact](t)(rs.StagedArtifacts(ctx, "jfrt@a", stream)))
	storekit.Same(t, "WaitingOn", storekit.Want([]model.StagedArtifact{other, a1, fromB}),
		storekit.Get[[]model.StagedArtifact](t)(rs.WaitingOn(ctx, stream, "s1")))
	// A redelivered entry replaces the staged artifact at its path.
	a1.Held, a1.Size = true, 10
	storekit.Must(t, rs.StageArtifact(ctx, a1))
	storekit.Same(t, "StagedArtifacts after a replace", storekit.Want([]model.StagedArtifact{other, a1, b2}),
		storekit.Get[[]model.StagedArtifact](t)(rs.StagedArtifacts(ctx, "jfrt@a", stream)))
	storekit.Same(t, "WaitingOn after holding", storekit.Want([]model.StagedArtifact{other, fromB}),
		storekit.Get[[]model.StagedArtifact](t)(rs.WaitingOn(ctx, stream, "s1")))
	storekit.Same(t, "WaitingOn other content", 0,
		len(storekit.Get[[]model.StagedArtifact](t)(rs.WaitingOn(ctx, stream, "none"))))
}

// testReceipts: a receipt reads back whole, a put replaces it, a status
// outside research 17's four is refused, and a delete forgets it.
func testReceipts(t *testing.T, s port.Store) {
	ctx := context.Background()
	rs := s.Received()
	_, err := rs.Receipt(ctx, "jfrt@a", "distribution:1:e")
	storekit.WantErr(t, err, kernel.ErrNotFound)
	rc := model.BundleReceipt{
		Origin: "jfrt@a", Stream: "distribution:1:e", Status: model.ImportFailed, TrackerID: 7,
		BundleName: "app", BundleVersion: "1.0", GeneralError: "Signature verification failed",
		FileErrors: []string{"libs/a.bin: not received"}, TotalFiles: 2, TotalBytes: 30,
		Finished: storekit.At(3),
	}
	storekit.Must(t, rs.PutReceipt(ctx, rc))
	storekit.Same(t, "Receipt", storekit.Want(rc), storekit.Get[model.BundleReceipt](t)(rs.Receipt(ctx, rc.Origin, rc.Stream)))
	// PostgreSQL refuses the text as it is, and the record with it (#2898).
	rc.GeneralError = storekit.ErrorText
	storekit.Must(t, rs.PutReceipt(ctx, rc))
	rc.GeneralError = storekit.StoredErrorText
	storekit.Same(t, "Receipt with the stored error text", storekit.Want(rc),
		storekit.Get[model.BundleReceipt](t)(rs.Receipt(ctx, rc.Origin, rc.Stream)))
	rc.Status, rc.GeneralError, rc.FileErrors = model.ImportCompleted, "", nil
	rc.DistributedFiles, rc.DistributedBytes = 2, 30
	storekit.Must(t, rs.PutReceipt(ctx, rc))
	storekit.Same(t, "Receipt replaced", storekit.Want(rc), storekit.Get[model.BundleReceipt](t)(rs.Receipt(ctx, rc.Origin, rc.Stream)))
	for _, st := range []model.ImportStatus{model.ImportInProgress, model.ImportNotExported} {
		other := model.BundleReceipt{Origin: "jfrt@b", Stream: rc.Stream, Status: st}
		storekit.Must(t, rs.PutReceipt(ctx, other))
		storekit.Same(t, "Receipt "+string(st), storekit.Want(other),
			storekit.Get[model.BundleReceipt](t)(rs.Receipt(ctx, other.Origin, other.Stream)))
	}
	storekit.WantErr(t, rs.PutReceipt(ctx, model.BundleReceipt{Origin: "x", Stream: "y", Status: "DONE"}), kernel.ErrInvalid)
	storekit.Must(t, rs.DeleteReceipt(ctx, rc.Origin, rc.Stream))
	_, err = rs.Receipt(ctx, rc.Origin, rc.Stream)
	storekit.WantErr(t, err, kernel.ErrNotFound)
	storekit.Must(t, rs.DeleteReceipt(ctx, rc.Origin, rc.Stream))
}

// testJobs: the jobs list names each staged job and each receipt once,
// a job with both once, ordered by stream and then origin byte-wise (#2136).
func testJobs(t *testing.T, s port.Store) {
	ctx := context.Background()
	rs := s.Received()
	storekit.Same(t, "Jobs of none", 0, len(storekit.Get[[]model.ReceivedJob](t)(rs.Jobs(ctx))))
	storekit.Must(t, rs.PutStaged(ctx, fxStaged("jfrt@b", "distribution:2:e")))
	storekit.Must(t, rs.PutStaged(ctx, fxStaged("jfrt@a", "distribution:1:e")))
	// "Z" sorts before "d" byte-wise, as every dialect must list it.
	storekit.Must(t, rs.PutReceipt(ctx, model.BundleReceipt{Origin: "jfrt@a", Stream: "Zdistribution:3:e", Status: model.ImportCompleted}))
	storekit.Must(t, rs.PutReceipt(ctx, model.BundleReceipt{Origin: "jfrt@a", Stream: "distribution:1:e", Status: model.ImportFailed}))
	storekit.Must(t, rs.PutReceipt(ctx, model.BundleReceipt{Origin: "jfrt@0", Stream: "distribution:1:e", Status: model.ImportFailed}))
	storekit.Same(t, "Jobs", []model.ReceivedJob{
		{Origin: "jfrt@a", Stream: "Zdistribution:3:e"},
		{Origin: "jfrt@0", Stream: "distribution:1:e"},
		{Origin: "jfrt@a", Stream: "distribution:1:e"},
		{Origin: "jfrt@b", Stream: "distribution:2:e"},
	}, storekit.Get[[]model.ReceivedJob](t)(rs.Jobs(ctx)))
}
