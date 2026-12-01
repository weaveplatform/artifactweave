package sync

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
)

// Backlog is a peer's position in one of this instance's streams as the
// monitoring reads derive it from the cursor alone: the federated
// repositories' member status (FED-05) and Grid's per-entity status
// (TOPO-05).
type Backlog struct {
	// Cursor is the peer's cursor, zero but for the peer and stream when
	// the peer has none yet.
	Cursor outbox.PeerCursor
	// Head is the stream's last sequence.
	Head int64
	// Oldest is the first entry the peer has not acknowledged, zero when it
	// is not held: the peer is current, or the entry was pruned (Gap).
	Oldest outbox.OutboxEntry
	// Gap is set when the peer is behind and the entry after its position
	// is no longer held, which only a full sync can close.
	Gap bool
}

// ReadBacklog reads peer's backlog on self's stream.
func ReadBacklog(ctx context.Context, ob outbox.OutboxStore, self, peer, stream string) (Backlog, error) {
	b := Backlog{Cursor: outbox.PeerCursor{PeerInstanceID: peer, Stream: stream}}
	c, err := ob.Cursor(ctx, peer, stream)
	switch {
	case err == nil:
		b.Cursor = c
	case !errors.Is(err, kernel.ErrNotFound):
		return b, fmt.Errorf("peer %s cursor on %s: %w", peer, stream, err)
	}
	if b.Head, err = ob.LastSeq(ctx, self, stream); err != nil {
		return b, fmt.Errorf("stream %s head: %w", stream, err)
	}
	if b.Queued() == 0 {
		return b, nil
	}
	entries, err := ob.Read(ctx, self, stream, b.Cursor.AckedSeq, 1)
	if err != nil {
		return b, fmt.Errorf("read %s after %d: %w", stream, b.Cursor.AckedSeq, err)
	}
	b.Gap = len(entries) == 0 || entries[0].Seq > b.Cursor.AckedSeq+1
	if len(entries) > 0 {
		b.Oldest = entries[0]
	}
	return b, nil
}

// Queued is how many entries the peer has not acknowledged.
func (b Backlog) Queued() int64 { return b.Cursor.Behind(b.Head) }

// Lag is how long the oldest held entry the peer has not acknowledged has
// waited at now, zero when none is held.
func (b Backlog) Lag(now time.Time) time.Duration {
	if b.Oldest.Seq == 0 {
		return 0
	}
	return max(0, now.Sub(b.Oldest.Created))
}

// Failed reports whether the last attempt to deliver the stream failed.
func (b Backlog) Failed() bool { return b.Cursor.LastError != "" }
