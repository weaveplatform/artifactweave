package sql

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/weaveplatform/artifactweave/internal/federation/core/replication"
	"github.com/weaveplatform/artifactweave/internal/platform/instance"
)

// cloneDiscards are the federation tables a clone empties, children before
// the rows they name, each with the label the report counts it under. A
// clone holds the original's id in none of them: every row names a peer, a
// pairing, a stream position or federation work that belongs to the
// original's trust (decision 0021).
var cloneDiscards = []struct{ table, label string }{
	{"peer_use_cases", "peer use cases"},
	{"peers", "peers"},
	{"pairing_nonces", "pairing nonces"},
	{"peer_request_nonces", "peer request nonces"},
	{"federation_members", "federated repository members"},
	{"full_sync_runs", "full sync runs"},
	{"stream_resyncs", "full sync flags"},
	{"stream_snapshot_entries", "stream snapshot entries"},
	{"stream_snapshots", "stream snapshots"},
	{"federated_cleanup_intents", "federated cleanup intents"},
	{"access_federation_held", "held Access Federation changes"},
	{"access_federation_sources", "Access Federation sources"},
	{"access_federation_targets", "Access Federation targets"},
	{"platform_federations", "platform federations"},
	{"topology_sites", "topology sites"},
	{"topologies", "topologies"},
	{"distribution_streams", "distribution streams"},
}

// PrepareClone is the federation module's clone hook, in the transaction
// ctx carries: it empties the cloneDiscards tables, and switches off every
// enabled replication with its cron schedule, naming each in the report.
// Repositories, replication run history, federation_item_stamps, the
// local conflict history, and federation_config_stamps stay as they are: a
// clone keeps its repositories, and each one's place in the order of its
// configurations with them.
func (s *Store) PrepareClone(ctx context.Context, _ instance.Clone, r *instance.CloneReport) error {
	for _, d := range cloneDiscards {
		n, err := s.Exec(ctx, "clone: discard "+d.table, "DELETE FROM "+d.table)
		if err != nil {
			return err //nolint:wrapcheck // Exec names the operation
		}
		r.Count(instance.CloneDiscarded, d.label, n)
	}
	var enabled []string
	err := s.Rows(ctx, "clone: list enabled replications",
		"SELECT replication_key, repo_key, url FROM replications WHERE enabled ORDER BY replication_key", nil,
		func(rs *sql.Rows) error {
			var key, repo, url string
			if err := rs.Scan(&key, &repo, &url); err != nil {
				return err //nolint:wrapcheck // Rows names the operation
			}
			enabled = append(enabled, fmt.Sprintf("replication %s of %s to %s", key, repo, url))
			return nil
		})
	if err != nil {
		return err //nolint:wrapcheck // Rows names the operation
	}
	if _, err := s.Exec(ctx, "clone: disable replications",
		"UPDATE replications SET enabled = FALSE WHERE enabled"); err != nil {
		return err //nolint:wrapcheck // Exec names the operation
	}
	// A disabled replication's occurrence is refused when it fires
	// (replication.Coordinator.Scheduled), but only after it was claimed;
	// switching the schedule off, as publishing a disabled replication
	// does, keeps it from firing at all.
	if _, err := s.Exec(ctx, "clone: disable replication schedules",
		"UPDATE schedules SET enabled = FALSE, next_fire = NULL WHERE kind = ?", replication.ScheduleKind); err != nil {
		return err //nolint:wrapcheck // Exec names the operation
	}
	for _, e := range enabled {
		r.Name(instance.CloneDisabled, e)
	}
	return nil
}
