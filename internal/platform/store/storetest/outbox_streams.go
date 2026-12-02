package storetest

import (
	"context"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
)

// distStream is a distribution stream's name as the federation module
// gives it: one tracker's job for one edge, exchanged with that edge alone.
const distStream = "distribution:1001:jfrt@00000002-0000-4000-8000-000000000002"

// testWithhold withdraws a stream's entries after a position: each keeps
// its place and clock time and carries nothing, and the stream goes on
// numbering after them. Other streams and origins are untouched.
func testWithhold(t *testing.T, s Store) {
	ctx := context.Background()
	ob := s.Outbox()
	self, other := peerID(1), peerID(2)
	var appended []outbox.OutboxEntry
	for i := 1; i <= 3; i++ {
		appended = append(appended, storekit.Get[outbox.OutboxEntry](t)(ob.Append(ctx, entry(self, distStream, i))))
	}
	untouched := []outbox.OutboxEntry{
		storekit.Get[outbox.OutboxEntry](t)(ob.Append(ctx, entry(other, distStream, 4))),
		storekit.Get[outbox.OutboxEntry](t)(ob.Append(ctx, entry(self, repoStream("a"), 5))),
	}

	if n := storekit.Get[int64](t)(ob.Withhold(ctx, self, distStream, 1)); n != 2 {
		t.Fatalf("Withhold = %d, want 2", n)
	}
	want := []outbox.OutboxEntry{appended[0], outbox.Withheld(appended[1]), outbox.Withheld(appended[2])}
	storekit.Same(t, "Read after Withhold", want,
		storekit.Get[[]outbox.OutboxEntry](t)(ob.Read(ctx, self, distStream, 0, 0)))
	if got := storekit.Get[outbox.OutboxEntry](t)(ob.Append(ctx, entry(self, distStream, 6))); got.Seq != 4 {
		t.Fatalf("Append after Withhold seq = %d, want 4", got.Seq)
	}
	storekit.Same(t, "another origin's entry", untouched[:1],
		storekit.Get[[]outbox.OutboxEntry](t)(ob.Read(ctx, other, distStream, 0, 0)))
	storekit.Same(t, "another stream's entry", untouched[1:],
		storekit.Get[[]outbox.OutboxEntry](t)(ob.Read(ctx, self, repoStream("a"), 0, 0)))

	if n := storekit.Get[int64](t)(ob.Withhold(ctx, self, distStream, 4)); n != 0 {
		t.Fatalf("Withhold past the head = %d", n)
	}
	if n := storekit.Get[int64](t)(ob.Withhold(ctx, self, "distribution:none", 0)); n != 0 {
		t.Fatalf("Withhold of an empty stream = %d", n)
	}
	for _, stream := range []string{"", outbox.ModuleEventStream} {
		_, err := ob.Withhold(ctx, self, stream, 0)
		storekit.WantErr(t, err, kernel.ErrInvalid)
	}
	// Withheld in a transaction that rolls back, an entry is as it was.
	err := s.Tx(ctx, func(ctx context.Context) error {
		if _, err := ob.Withhold(ctx, self, distStream, 0); err != nil {
			return err //nolint:wrapcheck // WantErr reports any error but errBoom
		}
		return errBoom
	})
	storekit.WantErr(t, err, errBoom)
	storekit.Same(t, "Read after a rolled-back Withhold", appended[:1],
		storekit.Get[[]outbox.OutboxEntry](t)(ob.Read(ctx, self, distStream, 0, 1)))
	//nolint:wrapcheck // each case checks only that the call fails
	failsCancelled(t, map[string]func(context.Context) error{
		"Withhold": func(ctx context.Context) error { _, err := ob.Withhold(ctx, self, distStream, 0); return err },
	})
}

// testDeleteStream forgets a stream: its entries and numbering on every
// origin, every cursor, applied position and failed fetch on it go, and
// every other stream's records stay.
func testDeleteStream(t *testing.T, s Store) {
	ctx := context.Background()
	ob := s.Outbox()
	self, edge := peerID(1), peerID(2)
	keep := repoStream("a")
	for _, stream := range []string{distStream, keep} {
		for i := 1; i <= 2; i++ {
			storekit.Get[outbox.OutboxEntry](t)(ob.Append(ctx, entry(self, stream, i)))
		}
		storekit.Get[outbox.OutboxEntry](t)(ob.Append(ctx, entry(edge, stream, 3)))
		storekit.Must(t, ob.PutCursor(ctx, outbox.PeerCursor{PeerInstanceID: edge, Stream: stream, AckedSeq: 2, SentSeq: 2}))
		storekit.Must(t, ob.SetApplied(ctx, outbox.AppliedMarker{Origin: edge, Stream: stream, LastSeq: 1}))
		storekit.Get[outbox.FailedBlobFetch](t)(ob.RecordFailedFetch(ctx, outbox.FailedBlobFetch{
			Stream: stream, SHA256: entry(self, stream, 1).BlobSHA256, FirstFailed: storekit.At(1), LastError: "gone",
		}))
	}

	storekit.Must(t, ob.DeleteStream(ctx, distStream))
	for _, origin := range []string{self, edge} {
		if seq := storekit.Get[int64](t)(ob.LastSeq(ctx, origin, distStream)); seq != 0 {
			t.Fatalf("LastSeq of %s after DeleteStream = %d", origin, seq)
		}
		storekit.Same(t, "Read after DeleteStream", []outbox.OutboxEntry(nil),
			storekit.Get[[]outbox.OutboxEntry](t)(ob.Read(ctx, origin, distStream, 0, 0)))
		storekit.Same(t, "Streams after DeleteStream", []string{keep},
			storekit.Get[[]string](t)(ob.Streams(ctx, origin)))
	}
	_, err := ob.Cursor(ctx, edge, distStream)
	storekit.WantErr(t, err, kernel.ErrNotFound)
	storekit.Same(t, "Applied after DeleteStream", outbox.AppliedMarker{Origin: edge, Stream: distStream},
		storekit.Get[outbox.AppliedMarker](t)(ob.Applied(ctx, edge, distStream)))
	storekit.Same(t, "FailedFetches after DeleteStream", []outbox.FailedBlobFetch(nil),
		storekit.Get[[]outbox.FailedBlobFetch](t)(ob.FailedFetches(ctx, distStream)))

	// The other stream keeps every record.
	if seq := storekit.Get[int64](t)(ob.LastSeq(ctx, self, keep)); seq != 2 {
		t.Fatalf("LastSeq of the kept stream = %d", seq)
	}
	if n := len(storekit.Get[[]outbox.OutboxEntry](t)(ob.Read(ctx, edge, keep, 0, 0))); n != 1 {
		t.Fatalf("the kept stream's entries of another origin = %d", n)
	}
	if c := storekit.Get[outbox.PeerCursor](t)(ob.Cursor(ctx, edge, keep)); c.AckedSeq != 2 {
		t.Fatalf("the kept stream's cursor = %+v", c)
	}
	if m := storekit.Get[outbox.AppliedMarker](t)(ob.Applied(ctx, edge, keep)); m.LastSeq != 1 {
		t.Fatalf("the kept stream's applied position = %+v", m)
	}
	if n := len(storekit.Get[[]outbox.FailedBlobFetch](t)(ob.FailedFetches(ctx, keep))); n != 1 {
		t.Fatalf("the kept stream's failed fetches = %d", n)
	}

	// Forgotten, the stream numbers from 1 again; forgetting one with no
	// records is no error.
	if got := storekit.Get[outbox.OutboxEntry](t)(ob.Append(ctx, entry(self, distStream, 7))); got.Seq != 1 {
		t.Fatalf("Append after DeleteStream seq = %d, want 1", got.Seq)
	}
	storekit.Must(t, ob.DeleteStream(ctx, "distribution:none"))
	for _, stream := range []string{"", outbox.ModuleEventStream} {
		storekit.WantErr(t, ob.DeleteStream(ctx, stream), kernel.ErrInvalid)
	}
	err = s.Tx(ctx, func(ctx context.Context) error {
		if err := ob.DeleteStream(ctx, distStream); err != nil {
			return err //nolint:wrapcheck // WantErr reports any error but errBoom
		}
		return errBoom
	})
	storekit.WantErr(t, err, errBoom)
	if seq := storekit.Get[int64](t)(ob.LastSeq(ctx, self, distStream)); seq != 1 {
		t.Fatalf("LastSeq after a rolled-back DeleteStream = %d, want 1", seq)
	}
	failsCancelled(t, map[string]func(context.Context) error{
		"DeleteStream": func(ctx context.Context) error { return ob.DeleteStream(ctx, distStream) },
	})
}
