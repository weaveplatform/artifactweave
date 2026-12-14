package sync

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
)

// Receive applies a batch caller pushed and returns the highest sequence
// now applied from it on the stream (the peer API's POST
// streams/{stream}/events). ErrNoStream or ErrRefused when caller may not
// send the stream here or b.Origin is not caller; kernel.ErrInvalid for a
// batch whose entries are not consecutive from FromSeq; a *ConflictError
// when FromSeq is not the sequence expected next, a batch already applied
// included, so a retried batch changes nothing; ErrBusy while this
// instance resynchronises the stream from caller. A batch that starts past
// the expected sequence also queues a probe (Resync): the caller pushes
// from past this instance's position when the entries in between are
// pruned, and only a full sync can bring those back.
func (e *Engine) Receive(ctx context.Context, caller model.Peer, b Batch) (outbox.StreamPosition, error) {
	var empty outbox.StreamPosition
	k, err := e.authorize(ctx, caller, b.Stream, Receive)
	if err != nil {
		return empty, err
	}
	if b.Origin != caller.InstanceID {
		return empty, ErrRefused
	}
	if b.FromSeq < 1 || b.DivergenceNotice && len(b.Entries) != 0 {
		return empty, fmt.Errorf("invalid batch start or divergence notice: %w", kernel.ErrInvalid)
	}
	if len(b.Entries) != 0 {
		if err := consecutive(b.FromSeq, b.Entries); err != nil {
			return empty, err
		}
	}
	self, err := e.self(ctx)
	if err != nil {
		return empty, err
	}
	if _, busy, err := e.flagged(ctx, b.Origin, self, b.Stream); err != nil {
		return empty, err
	} else if busy {
		return empty, ErrBusy
	}
	m, err := e.Store.Outbox().Applied(ctx, b.Origin, b.Stream)
	if err != nil {
		return empty, fmt.Errorf("applied position on %s: %w", b.Stream, err)
	}
	if b.DivergenceNotice {
		// A delayed notice from before an authorized snapshot must never
		// mark its new stream identity. A clone may meanwhile have advanced
		// this same identity with entries which followed.
		if m.StreamID == b.StreamID && m.Expect() >= b.FromSeq {
			return empty, e.markReceiver(ctx, k, b.Origin, b.Stream, &DivergedError{At: m.Position()})
		}
		return empty, &ConflictError{Expected: m.Expect(), At: m.Position()}
	}
	if b.FromSeq != m.Expect() {
		if b.FromSeq > m.Expect() {
			if err := e.enqueue(ctx, FullSyncKind, item{Peer: b.Origin, Stream: b.Stream}); err != nil {
				return empty, err
			}
		}
		return empty, &ConflictError{Expected: m.Expect(), At: m.Position()}
	}
	if len(b.Entries) == 0 {
		if !follows(m, b.StreamID, b.PreviousStreamID, b.PreviousID) {
			return empty, e.markReceiver(ctx, k, b.Origin, b.Stream, &DivergedError{At: m.Position()})
		}
		return m.Position(), nil
	}
	page := Page{Entries: b.Entries, StreamID: b.StreamID, PreviousStreamID: b.PreviousStreamID, PreviousID: b.PreviousID}
	if err := e.applyFrom(ctx, caller, k, b.Stream, page, false); err != nil {
		return empty, err
	}
	m, err = e.Store.Outbox().Applied(ctx, b.Origin, b.Stream)
	if err != nil {
		return empty, fmt.Errorf("applied position on %s: %w", b.Stream, err)
	}
	return m.Position(), nil
}

func follows(m outbox.AppliedMarker, streamID, previousStreamID, previousID string) bool {
	return m.LastID == previousID && (m.StreamID == streamID || m.StreamID == "" && m.LastSeq == 0 || m.StreamID == previousStreamID)
}

// consecutive checks a batch or page: at least one entry, at most
// MaxBatch, in sequence from first without a gap, each one the wire can
// carry.
func consecutive(first int64, entries []outbox.OutboxEntry) error {
	if len(entries) == 0 || len(entries) > MaxBatch {
		return fmt.Errorf("a batch holds 1 to %d events: %w", MaxBatch, kernel.ErrInvalid)
	}
	for i, en := range entries {
		if en.Seq != first+int64(i) {
			return fmt.Errorf("event %d has sequence %d, not %d: %w", i, en.Seq, first+int64(i), kernel.ErrInvalid)
		}
		if err := validEntry(en); err != nil {
			return fmt.Errorf("event %d: %w", i, err)
		}
	}
	return nil
}

// applyFrom applies from's entries of stream in sequence, each in its own
// transaction with its applied position. A content entry's blob is fetched
// first, outside any transaction, since no metadata transaction spans
// network I/O; a failed fetch still applies the entry, recording a failed
// binary and queueing its retry, so the stream moves on. Unless resync, the
// full sync's own catch-up, an entry of a stream flagged for a full sync
// from from is refused with ErrBusy: applied after the snapshot, an entry
// older than it would undo what the snapshot set.
func (e *Engine) applyFrom(ctx context.Context, from model.Peer, k Kind, stream string, page Page, resync bool) error {
	// Each entry commits separately. Check even the last timestamp before
	// fetching the first blob or observing the first entry.
	limit := e.eventTimeLimit()
	for _, en := range page.Entries {
		if en.Time.Wall > limit {
			return e.refuseEventTime(ctx, from.InstanceID, stream)
		}
	}
	self, err := e.self(ctx)
	if err != nil {
		return err
	}
	previousID := page.PreviousID
	for _, en := range page.Entries {
		en.Origin, en.Stream = from.InstanceID, stream
		held, reason, err := e.ensureBlob(ctx, []model.Peer{from}, en.BlobSHA256, en.BlobSize)
		if err != nil {
			return err
		}
		err = e.Store.Tx(ctx, func(ctx context.Context) error {
			if err := lockDelivery(ctx, k, en.Origin, stream, Receive); err != nil {
				return err
			}
			m, err := e.Store.Outbox().LockApplied(ctx, en.Origin, stream)
			switch {
			case err != nil:
				return fmt.Errorf("applied position on %s: %w", stream, err)
			case m.LastSeq >= en.Seq:
				return errApplied
			case m.LastSeq != en.Seq-1:
				return &ConflictError{Expected: m.Expect(), At: m.Position()}
			case !follows(m, page.StreamID, page.PreviousStreamID, previousID):
				return &DivergedError{At: m.Position()}
			}
			if _, err := e.regrant(ctx, from.InstanceID, stream, Receive); err != nil {
				return err
			}
			if !resync {
				if _, busy, err := e.flagged(ctx, from.InstanceID, self, stream); err != nil {
					return err
				} else if busy {
					return ErrBusy
				}
			}
			e.observe(en.Time)
			if err := k.Apply(ctx, en, held); err != nil {
				return fmt.Errorf("apply %s %d: %w", stream, en.Seq, err)
			}
			if !held {
				if err := e.recordFailure(ctx, stream, en.BlobSHA256, reason); err != nil {
					return err
				}
				if err := e.enqueue(ctx, FetchKind, item{Stream: stream, SHA256: en.BlobSHA256}); err != nil {
					return err
				}
			}
			m.LastSeq, m.StreamID, m.LastID, m.Receipt = en.Seq, page.StreamID, en.ID, ""
			if err := e.Store.Outbox().SetApplied(ctx, m); err != nil {
				return fmt.Errorf("record applied position on %s: %w", stream, err)
			}
			return nil
		})
		if err != nil && !errors.Is(err, errApplied) {
			return e.markReceiver(ctx, k, from.InstanceID, stream, err)
		}
		previousID = en.ID
	}
	return nil
}

// recordFailure records a failed binary for FED-06 to list and replay.
func (e *Engine) recordFailure(ctx context.Context, stream, sha256, reason string) error {
	f := outbox.FailedBlobFetch{Stream: stream, SHA256: sha256, FirstFailed: e.now(), LastError: reason}
	if kind, rest, err := model.ParseStream(stream); err == nil && kind == model.StreamRepository {
		f.RepoKey = rest
	}
	if k, ok := e.Kinds.For(stream); ok {
		if details, ok := k.(FailureDetails); ok {
			var err error
			f.SHA1, err = details.FailedSHA1(ctx, stream, sha256)
			if err != nil {
				return fmt.Errorf("failed binary metadata of %s: %w", stream, err)
			}
		}
	}
	if _, err := e.Store.Outbox().RecordFailedFetch(ctx, f); err != nil {
		return fmt.Errorf("record failed fetch of %s: %w", sha256, err)
	}
	return nil
}

// ensureBlob makes sure the blob sha256 of size bytes is in the blob store,
// fetching it from the first of from that serves it. held is false, with
// the last failure as reason, when none did; err is a failure of this
// instance's own store, which stops the apply rather than marking content
// it may well hold as failed. Stored content of another size is not held
// for this reference: valid bytes and other references remain untouched.
// No sha256 needs nothing.
func (e *Engine) ensureBlob(ctx context.Context, from []model.Peer, sha256 string, size int64) (held bool, reason string, err error) {
	if sha256 == "" {
		return true, "", nil
	}
	info, err := e.Blobs.Stat(ctx, sha256)
	if err == nil {
		if info.Size != size {
			return false, sizeMismatch(sha256, info.Size, size).Error(), nil
		}
		return true, "", nil
	}
	if !errors.Is(err, blob.ErrNotFound) {
		return false, "", fmt.Errorf("look up blob %s: %w", sha256, err)
	}
	reason = "no peer to fetch the blob from"
	for _, p := range from {
		err := e.fetch(ctx, p, sha256, size)
		if err == nil {
			return true, "", nil
		}
		reason = err.Error()
	}
	return false, reason, nil
}

// fetch streams one peer's blob into the blob store. The store's commit
// checks the SHA-256 and fetch the size before committing, so content
// that is corrupt, truncated or another size than the entry says is never
// stored.
func (e *Engine) fetch(ctx context.Context, p model.Peer, sha256 string, size int64) error {
	return e.Remote.FetchBlob(ctx, p, sha256, func(r io.Reader) error { //nolint:wrapcheck // the remote names the peer and the blob
		up, err := e.Blobs.BeginUpload(ctx)
		if err != nil {
			return fmt.Errorf("begin blob %s: %w", sha256, err)
		}
		// One byte past the size is enough to tell that it is longer.
		n, err := up.Append(ctx, io.LimitReader(r, size+1))
		if err == nil && n != size {
			err = sizeMismatch(sha256, n, size)
		}
		if err == nil {
			_, err = up.Commit(ctx, blob.Digests{SHA256: sha256})
		}
		if err != nil {
			return errors.Join(err, up.Abort(context.WithoutCancel(ctx)))
		}
		return nil
	})
}

func sizeMismatch(sha256 string, actual, expected int64) error {
	return fmt.Errorf("%w: blob %s has %d bytes, not the %d its entry gives", errSize, sha256, actual, expected)
}
