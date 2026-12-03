package sql

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/dialect"
)

// Outbox returns the federation outbox store: the outbox with its
// sequences, peer cursors, applied markers and failed blob fetches
// (decision 0021).
func (s *Store) Outbox() outbox.OutboxStore { return outboxStore{s} }

type outboxStore struct{ s *Store }

const outboxCols = "origin, stream, seq, hlc_wall, hlc_logical, event_type, payload, blob_sha256, blob_size, created_at"

func scanOutbox(r dialect.PeersScanner) (outbox.OutboxEntry, error) {
	var (
		e       outbox.OutboxEntry
		logical int64
		created sql.NullInt64
	)
	err := r.Scan(&e.Origin, &e.Stream, &e.Seq, &e.Time.Wall, &logical, &e.EventType, &e.Payload,
		&e.BlobSHA256, &e.BlobSize, &created)
	e.Time.Logical = uint32(logical) // #nosec G115 -- written from a uint32
	e.Created = dialect.FromMicros(created)
	if len(e.Payload) == 0 {
		e.Payload = nil
	}
	return e, err //nolint:wrapcheck // wrapped by the caller
}

func (o outboxStore) Append(ctx context.Context, e outbox.OutboxEntry) (outbox.OutboxEntry, error) {
	err := o.s.Tx(ctx, func(ctx context.Context) error {
		// The sequence row serialises appenders: the UPDATE holds its lock
		// until commit, so two transactions never draw the same number and a
		// rolled-back append returns its number with it.
		if _, err := o.s.Exec(ctx, "append outbox", dialect.InsertIgnore("outbox_sequences",
			[]string{"origin", "stream", "last_seq"}, []string{"origin", "stream"}),
			e.Origin, e.Stream, 0); err != nil {
			return err
		}
		if err := o.s.Q(ctx).
			QueryRowContext(ctx, o.s.Dialect().Rebind("UPDATE outbox_sequences SET last_seq = last_seq + 1 "+
				"WHERE origin = ? AND stream = ? RETURNING last_seq"), e.Origin, e.Stream).
			Scan(&e.Seq); err != nil {
			return o.s.Wrap("append outbox", err)
		}
		_, err := o.s.Exec(
			ctx,
			"append outbox",
			dialect.Insert("outbox", strings.Split(outboxCols, ", ")),
			e.Origin,
			e.Stream,
			e.Seq,
			e.Time.Wall,
			int64(e.Time.Logical),
			e.EventType,
			peersBytes(e.Payload),
			e.BlobSHA256,
			e.BlobSize,
			dialect.Micros(e.Created),
		)
		return err
	})
	if err != nil {
		return outbox.OutboxEntry{}, err
	}
	return kernel.Normalise(e), nil
}

// peersBytes stores an empty byte slice as NULL.
func peersBytes(b []byte) any {
	if len(b) == 0 {
		return nil
	}
	return b
}

func (o outboxStore) Read(
	ctx context.Context, origin, stream string, after int64, limit int,
) ([]outbox.OutboxEntry, error) {
	var out []outbox.OutboxEntry
	err := o.s.Rows(ctx, "read outbox", "SELECT "+outboxCols+" FROM outbox "+
		"WHERE origin = ? AND stream = ? AND seq > ? ORDER BY seq LIMIT ?",
		[]any{origin, stream, after, dialect.LimitOr(limit)},
		func(r *sql.Rows) error {
			e, err := scanOutbox(r)
			out = append(out, e)
			return err
		})
	return out, err
}

func (o outboxStore) LastSeq(ctx context.Context, origin, stream string) (int64, error) {
	var seq int64
	err := o.s.Q(ctx).QueryRowContext(ctx, o.s.Dialect().Rebind(
		"SELECT COALESCE(MAX(last_seq), 0) FROM outbox_sequences WHERE origin = ? AND stream = ?"),
		origin, stream).Scan(&seq)
	return seq, o.s.Wrap("outbox last sequence", err)
}

func (o outboxStore) Streams(ctx context.Context, origin string) ([]string, error) {
	var out []string
	err := o.s.Rows(ctx, "list outbox streams",
		"SELECT stream FROM outbox_sequences WHERE origin = ? ORDER BY stream", []any{origin},
		func(r *sql.Rows) error {
			var stream string
			err := r.Scan(&stream)
			out = append(out, stream)
			return err //nolint:wrapcheck // wrapped by Rows
		})
	return out, err
}

func (o outboxStore) Prune(ctx context.Context, origin, stream string, upTo int64) (int64, error) {
	if stream == outbox.ModuleEventStream {
		return eventStore(o).PruneAcknowledged(ctx, origin, upTo)
	}
	return o.s.Exec(ctx, "prune outbox",
		"DELETE FROM outbox WHERE origin = ? AND stream = ? AND seq <= ?", origin, stream, upTo)
}

func (o outboxStore) Withhold(ctx context.Context, origin, stream string, after int64) (int64, error) {
	if err := outbox.ValidStream(stream); err != nil {
		return 0, err //nolint:wrapcheck // ValidStream names the stream
	}
	return o.s.Exec(ctx, "withhold outbox entries", "UPDATE outbox SET event_type = ?, payload = NULL, "+
		"blob_sha256 = '', blob_size = 0 WHERE origin = ? AND stream = ? AND seq > ?",
		outbox.EventWithheld, origin, stream, after)
}

func (o outboxStore) DeleteStream(ctx context.Context, stream string) error {
	if err := outbox.ValidStream(stream); err != nil {
		return err //nolint:wrapcheck // ValidStream names the stream
	}
	return o.s.Tx(ctx, func(ctx context.Context) error {
		for _, table := range []string{"outbox", "outbox_sequences", "peer_cursors", "applied_markers", "failed_blob_fetches"} {
			if _, err := o.s.Exec(ctx, "delete stream "+stream, "DELETE FROM "+table+" WHERE stream = ?", stream); err != nil {
				return err
			}
		}
		return nil
	})
}

const peerCursorCols = "peer, stream, acked_seq, sent_seq, last_sent_at, last_error"

func scanPeerCursor(r dialect.PeersScanner) (outbox.PeerCursor, error) {
	var (
		c    outbox.PeerCursor
		sent sql.NullInt64
	)
	err := r.Scan(&c.PeerInstanceID, &c.Stream, &c.AckedSeq, &c.SentSeq, &sent, &c.LastError)
	c.LastSent = dialect.FromMicros(sent)
	return c, err //nolint:wrapcheck // wrapped by the caller
}

func (o outboxStore) PutCursor(ctx context.Context, c outbox.PeerCursor) error {
	_, err := o.s.Exec(
		ctx,
		"put peer cursor",
		dialect.Upsert(
			"peer_cursors",
			strings.Split(peerCursorCols, ", "),
			[]string{"peer", "stream"},
		),
		c.PeerInstanceID,
		c.Stream,
		c.AckedSeq,
		c.SentSeq,
		dialect.Micros(c.LastSent),
		c.LastError,
	)
	return err
}

func (o outboxStore) Cursor(ctx context.Context, peer, stream string) (outbox.PeerCursor, error) {
	c, err := scanPeerCursor(o.s.Q(ctx).QueryRowContext(ctx, o.s.Dialect().Rebind(
		"SELECT "+peerCursorCols+" FROM peer_cursors WHERE peer = ? AND stream = ?"), peer, stream))
	if err != nil {
		return outbox.PeerCursor{}, o.s.Wrap("get peer cursor "+peer+" "+stream, err)
	}
	return c, nil
}

func (o outboxStore) Cursors(ctx context.Context, peer string) ([]outbox.PeerCursor, error) {
	where, args := "", []any(nil)
	if peer != "" {
		where, args = " WHERE peer = ?", []any{peer}
	}
	var out []outbox.PeerCursor
	err := o.s.Rows(ctx, "list peer cursors",
		"SELECT "+peerCursorCols+" FROM peer_cursors"+where+" ORDER BY peer, stream", args,
		func(r *sql.Rows) error {
			c, err := scanPeerCursor(r)
			out = append(out, c)
			return err
		})
	return out, err
}

func (o outboxStore) DeleteCursors(ctx context.Context, peer string) error {
	_, err := o.s.Exec(ctx, "delete peer cursors", "DELETE FROM peer_cursors WHERE peer = ?", peer)
	return err
}

func (o outboxStore) DeleteCursor(ctx context.Context, peer, stream string) error {
	_, err := o.s.Exec(ctx, "delete peer cursor", "DELETE FROM peer_cursors WHERE peer = ? AND stream = ?", peer, stream)
	return err
}

func (o outboxStore) Applied(
	ctx context.Context,
	origin, stream string,
) (outbox.AppliedMarker, error) {
	m := outbox.AppliedMarker{Origin: origin, Stream: stream}
	err := o.s.Q(ctx).QueryRowContext(ctx, o.s.Dialect().Rebind(
		"SELECT COALESCE(MAX(last_seq), 0) FROM applied_markers WHERE origin = ? AND stream = ?"),
		origin, stream).Scan(&m.LastSeq)
	return m, o.s.Wrap("get applied marker", err)
}

func (o outboxStore) LockApplied(
	ctx context.Context,
	origin, stream string,
) (outbox.AppliedMarker, error) {
	m := outbox.AppliedMarker{Origin: origin, Stream: stream}
	err := o.s.Tx(ctx, func(ctx context.Context) error {
		// A position not yet recorded has no row to lock, so one is inserted
		// at zero first: a second inserter of the same key waits for the
		// first one's transaction, and the locking read then serialises
		// every later applier on the row.
		if _, err := o.s.Exec(ctx, "lock applied marker", dialect.InsertIgnore("applied_markers",
			[]string{"origin", "stream", "last_seq"}, []string{"origin", "stream"}),
			origin, stream, 0); err != nil {
			return err
		}
		return o.s.Wrap("lock applied marker", o.s.Q(ctx).QueryRowContext(ctx, o.s.Dialect().Rebind(
			"SELECT last_seq FROM applied_markers WHERE origin = ? AND stream = ?"+o.s.LockClause(ctx)),
			origin, stream).Scan(&m.LastSeq))
	})
	if err != nil {
		return outbox.AppliedMarker{}, err
	}
	return m, nil
}

func (o outboxStore) SetApplied(ctx context.Context, m outbox.AppliedMarker) error {
	_, err := o.s.Exec(
		ctx,
		"set applied marker",
		dialect.Upsert(
			"applied_markers",
			[]string{"origin", "stream", "last_seq"},
			[]string{"origin", "stream"},
		),
		m.Origin,
		m.Stream,
		m.LastSeq,
	)
	return err
}

const failedFetchCols = "stream, sha256, sha1, repo_key, first_failed_at, failures, last_error"

func scanFailedFetch(r dialect.PeersScanner) (outbox.FailedBlobFetch, error) {
	var (
		f     outbox.FailedBlobFetch
		first sql.NullInt64
	)
	err := r.Scan(&f.Stream, &f.SHA256, &f.SHA1, &f.RepoKey, &first, &f.Failures, &f.LastError)
	f.FirstFailed = dialect.FromMicros(first)
	return f, err //nolint:wrapcheck // wrapped by the caller
}

func (o outboxStore) RecordFailedFetch(
	ctx context.Context,
	f outbox.FailedBlobFetch,
) (outbox.FailedBlobFetch, error) {
	var out outbox.FailedBlobFetch
	err := o.s.Tx(ctx, func(ctx context.Context) error {
		// Insert-if-absent with no failures, then count this one, so two
		// first failures racing on PostgreSQL both land on one row.
		if _, err := o.s.Exec(
			ctx,
			"record failed fetch",
			dialect.InsertIgnore(
				"failed_blob_fetches",
				strings.Split(failedFetchCols, ", "),
				[]string{"stream", "sha256"},
			),
			f.Stream,
			f.SHA256,
			f.SHA1,
			f.RepoKey,
			dialect.Micros(f.FirstFailed),
			0,
			f.LastError,
		); err != nil {
			return err
		}
		if err := o.s.ExecOne(ctx, "record failed fetch", "UPDATE failed_blob_fetches "+
			"SET failures = failures + 1, last_error = ? WHERE stream = ? AND sha256 = ?",
			f.LastError, f.Stream, f.SHA256); err != nil {
			return err
		}
		var err error
		out, err = scanFailedFetch(o.s.Q(ctx).QueryRowContext(ctx, o.s.Dialect().Rebind(
			"SELECT "+failedFetchCols+" FROM failed_blob_fetches WHERE stream = ? AND sha256 = ?",
		), f.Stream, f.SHA256))
		return o.s.Wrap("record failed fetch", err)
	})
	if err != nil {
		return outbox.FailedBlobFetch{}, err
	}
	return out, nil
}

func (o outboxStore) FailedFetches(
	ctx context.Context,
	stream string,
) ([]outbox.FailedBlobFetch, error) {
	where, args := "", []any(nil)
	if stream != "" {
		where, args = " WHERE stream = ?", []any{stream}
	}
	var out []outbox.FailedBlobFetch
	err := o.s.Rows(
		ctx,
		"list failed fetches",
		"SELECT "+failedFetchCols+" FROM failed_blob_fetches"+where+" ORDER BY stream, sha256",
		args,
		func(r *sql.Rows) error {
			f, err := scanFailedFetch(r)
			out = append(out, f)
			return err
		},
	)
	return out, err
}

func (o outboxStore) ClearFailedFetch(ctx context.Context, stream, sha256 string) error {
	return o.s.ExecOne(ctx, "clear failed fetch "+stream+" "+sha256,
		"DELETE FROM failed_blob_fetches WHERE stream = ? AND sha256 = ?", stream, sha256)
}

func (o outboxStore) FailedFetchPage(ctx context.Context, stream string, limit, offset int) ([]outbox.FailedBlobFetch, bool, error) {
	if limit < 1 || offset < 0 {
		return nil, false, fmt.Errorf("invalid failed fetch page: %w", kernel.ErrInvalid)
	}
	where, args := "", make([]any, 0, 3)
	if stream != "" {
		where, args = " WHERE stream = ?", append(args, stream)
	}
	window := limit
	if window < int(^uint(0)>>1) {
		window++
	}
	args = append(args, window, offset)
	var out []outbox.FailedBlobFetch
	err := o.s.Rows(ctx, "page failed fetches",
		"SELECT "+failedFetchCols+" FROM failed_blob_fetches"+where+" ORDER BY stream, sha256 LIMIT ? OFFSET ?", args,
		func(r *sql.Rows) error {
			f, err := scanFailedFetch(r)
			out = append(out, f)
			return err
		})
	more := len(out) > limit
	if more {
		out = out[:limit]
	}
	return out, more, err
}

func (o outboxStore) ClearFailedFetches(ctx context.Context, stream string) error {
	if stream == "" {
		return fmt.Errorf("failed fetch stream is required: %w", kernel.ErrInvalid)
	}
	_, err := o.s.Exec(ctx, "clear failed fetches of "+stream, "DELETE FROM failed_blob_fetches WHERE stream = ?", stream)
	return err
}

func (o outboxStore) RetryFailedFetch(ctx context.Context, stream, sha256, reason string) error {
	return o.s.ExecOne(ctx, "retry failed fetch", "UPDATE failed_blob_fetches "+
		"SET failures = failures + 1, last_error = ? WHERE stream = ? AND sha256 = ?",
		reason, stream, sha256)
}

func (o outboxStore) ResetFailedFetch(ctx context.Context, stream, sha256 string) error {
	return o.s.ExecOne(ctx, "reset failed fetch", "UPDATE failed_blob_fetches "+
		"SET failures = 0, last_error = '' WHERE stream = ? AND sha256 = ?", stream, sha256)
}
