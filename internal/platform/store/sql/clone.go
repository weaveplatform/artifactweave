package sql

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/weaveplatform/artifactweave/internal/platform/events"
	"github.com/weaveplatform/artifactweave/internal/platform/instance"
	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
)

// LeasedWork returns, for `artifactweave instance clone`, one line per work
// item a process still holds at now: kind, key, holder and lease end. A
// running instance holds one while a handler runs, so the clone refuses to
// change a database that is still in use.
func (s *Store) LeasedWork(ctx context.Context, now time.Time) ([]string, error) {
	var out []string
	err := s.Rows(ctx, "list leased work",
		"SELECT kind, key, leased_by, lease_until FROM work_items "+
			"WHERE state = 'leased' AND lease_until > ? ORDER BY kind, key",
		[]any{now.UnixMicro()},
		func(rs *sql.Rows) error {
			var kind, key, holder string
			var until int64
			if err := rs.Scan(&kind, &key, &holder, &until); err != nil {
				return err //nolint:wrapcheck // Rows names the operation
			}
			out = append(out, fmt.Sprintf("work item %s %s is leased by %s until %s",
				kind, key, holder, time.UnixMicro(until).UTC().Format(time.RFC3339)))
			return nil
		})
	return out, err //nolint:wrapcheck // Rows names the operation
}

// PrepareClone is the platform's clone hook, in the transaction ctx
// carries. The module event stream moves from c.Old's origin to c.New's,
// so every local consumer keeps its position and loses no event. Every peer
// stream goes on every origin: entries, sequences, peer cursors, applied
// positions and failed blob fetches. The clone's own streams then start
// again with new stream ids, and nothing on it holds a position in the
// original's streams. Work items whose kind starts with one of dropWork
// go too: they would reach the original's peers and targets.
func (s *Store) PrepareClone(ctx context.Context, c instance.Clone, dropWork []string, r *instance.CloneReport) error {
	if err := s.moveEventOrigin(ctx, c.Old.InstanceID, c.New.InstanceID); err != nil {
		return err
	}
	for _, d := range []struct{ label, q string }{
		{"peer stream entries", "DELETE FROM outbox WHERE stream <> ?"},
		{"peer stream sequences", "DELETE FROM outbox_sequences WHERE stream <> ?"},
		{"peer cursors", "DELETE FROM peer_cursors WHERE stream <> ?"},
		{"applied peer positions", "DELETE FROM applied_markers WHERE stream <> ?"},
		{"failed blob fetches", "DELETE FROM failed_blob_fetches WHERE stream <> ?"},
	} {
		n, err := s.Exec(ctx, "clone: discard "+d.label, d.q, outbox.ModuleEventStream)
		if err != nil {
			return err //nolint:wrapcheck // Exec names the operation
		}
		r.Count(instance.CloneDiscarded, d.label, n)
	}
	n, err := s.dropWork(ctx, dropWork)
	if err != nil {
		return err
	}
	r.Count(instance.CloneDiscarded, "queued peer, replication and distribution work", n)
	return nil
}

// moveEventOrigin renames the origin of the module event stream. The
// consumers' foreign key names the sequence row, so the new row is written
// before the consumers move and the old one deleted after.
func (s *Store) moveEventOrigin(ctx context.Context, from, to string) error {
	stream := outbox.ModuleEventStream
	if _, err := s.Exec(ctx, "clone: copy the module event sequence",
		"INSERT INTO outbox_sequences (origin, stream, last_seq, pruned_through, stream_id, previous_stream_id, last_id) "+
			"SELECT ?, stream, last_seq, pruned_through, stream_id, previous_stream_id, last_id "+
			"FROM outbox_sequences WHERE origin = ? AND stream = ?",
		to, from, stream); err != nil {
		return err //nolint:wrapcheck // Exec names the operation
	}
	for _, q := range []struct{ op, q string }{
		{"move the module event consumers", "UPDATE outbox_consumers SET origin = ? WHERE origin = ? AND stream = ?"},
		{"move the module events", "UPDATE outbox SET origin = ? WHERE origin = ? AND stream = ?"},
	} {
		if _, err := s.Exec(ctx, "clone: "+q.op, q.q, to, from, stream); err != nil {
			return err //nolint:wrapcheck // Exec names the operation
		}
	}
	if _, err := s.Exec(ctx, "clone: drop the old module event sequence",
		"DELETE FROM outbox_sequences WHERE origin = ? AND stream = ?", from, stream); err != nil {
		return err //nolint:wrapcheck // Exec names the operation
	}
	// Each consumer's dispatch work is keyed by the origin. Left under the
	// old one, the clone's bus refuses it on every retry until it parks,
	// beside the item its start enqueues under the new one.
	kinds, err := s.workKinds(ctx)
	if err != nil {
		return err
	}
	for _, k := range kinds {
		if !strings.HasPrefix(k, events.WorkKind("")) {
			continue
		}
		if _, err := s.Exec(ctx, "clone: move the event dispatch work",
			"UPDATE work_items SET key = ? WHERE kind = ? AND key = ?", to, k, from); err != nil {
			return err //nolint:wrapcheck // Exec names the operation
		}
	}
	return nil
}

func (s *Store) workKinds(ctx context.Context) ([]string, error) {
	var kinds []string
	err := s.Rows(ctx, "clone: list work kinds", "SELECT DISTINCT kind FROM work_items ORDER BY kind", nil,
		func(rs *sql.Rows) error {
			var k string
			if err := rs.Scan(&k); err != nil {
				return err //nolint:wrapcheck // Rows names the operation
			}
			kinds = append(kinds, k)
			return nil
		})
	return kinds, err //nolint:wrapcheck // Rows names the operation
}

// dropWork deletes the work items whose kind starts with one of prefixes
// and returns how many. The kinds are read first and matched here rather
// than with LIKE, whose _ would match any character in a kind.
func (s *Store) dropWork(ctx context.Context, prefixes []string) (int64, error) {
	kinds, err := s.workKinds(ctx)
	if err != nil {
		return 0, err
	}
	var dropped int64
	for _, k := range kinds {
		for _, p := range prefixes {
			if !strings.HasPrefix(k, p) {
				continue
			}
			n, err := s.Exec(ctx, "clone: drop work", "DELETE FROM work_items WHERE kind = ?", k)
			if err != nil {
				return dropped, err //nolint:wrapcheck // Exec names the operation
			}
			dropped += n
			break
		}
	}
	return dropped, nil
}
