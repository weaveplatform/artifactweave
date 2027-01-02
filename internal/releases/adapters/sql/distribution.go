package sql

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/dialect"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
)

type distributionStore struct{ s *Store }

// trackerCols are the columns UpdateTracker replaces; friendly_id is set
// once, by CreateTracker.
var trackerCols = []string{
	"bundle_name", "bundle_version", "kind", "dry_run", "auto_create_repos",
	"status", "created_at", "created_by", "rules", "priority", "finished_at", "on_success",
}

const trackerSelect = "SELECT id, friendly_id, bundle_name, bundle_version, kind, dry_run, auto_create_repos," +
	" status, created_at, created_by, rules, priority, finished_at, on_success FROM distribution_trackers"

func trackerRow(t model.DistributionTracker) []any {
	return []any{
		t.BundleName, t.BundleVersion, string(t.Kind), t.DryRun, t.AutoCreateMissingRepositories,
		string(t.Status), dialect.Micros(t.Created), t.CreatedBy, dialect.MustJSON(t.Rules),
		t.Priority.Level(), dialect.Micros(t.Finished), string(t.OnSuccess),
	}
}

func scanTracker(r dialect.EntRow) (model.DistributionTracker, error) {
	var (
		t                 model.DistributionTracker
		kind, status      string
		onSuccess         string
		created, finished sql.NullInt64
		rules             sql.NullString
		priority          int
	)
	if err := r.Scan(&t.ID, &t.FriendlyID, &t.BundleName, &t.BundleVersion, &kind, &t.DryRun,
		&t.AutoCreateMissingRepositories, &status, &created, &t.CreatedBy, &rules, &priority, &finished, &onSuccess); err != nil {
		return t, err //nolint:wrapcheck // wrapped by the caller
	}
	t.Kind, t.Status, t.OnSuccess = model.TrackerKind(kind), model.JobStatus(status), model.OnSuccess(onSuccess)
	t.Created, t.Finished = dialect.FromMicros(created), dialect.FromMicros(finished)
	t.Priority = model.PriorityOfLevel(priority)
	return t, dialect.FromJSON(rules, &t.Rules)
}

var jobCols = []string{
	"tracker_id", "peer", "status", "priority", "started_at", "finished_at", "general_error",
	"site_name", "stream", "total_files", "total_bytes", "distributed_files", "distributed_bytes",
	"file_errors", "files_in_progress",
}

func (d distributionStore) putJob(ctx context.Context, j model.DistributionJob, upsert bool) error {
	q := dialect.Insert("distribution_jobs", jobCols)
	if upsert {
		q = dialect.Upsert("distribution_jobs", jobCols, []string{"tracker_id", "peer"})
	}
	_, err := d.s.Exec(ctx, "put distribution job "+j.PeerInstanceID, q,
		j.TrackerID, j.PeerInstanceID, string(j.Status), j.Priority.Level(),
		dialect.Micros(j.Started), dialect.Micros(j.Finished), kernel.StoredErrorText(j.GeneralError),
		j.SiteName, j.Stream, j.TotalFiles, j.TotalBytes, j.DistributedFiles, j.DistributedBytes,
		dialect.MustJSON(j.FileErrors), dialect.MustJSON(j.FilesInProgress))
	return err
}

func (d distributionStore) CreateTracker(
	ctx context.Context, t model.DistributionTracker, jobs []model.DistributionJob,
) (model.DistributionTracker, error) {
	t = kernel.Normalise(t)
	err := d.s.Tx(ctx, func(ctx context.Context) error {
		// The caller holds the version's lock (GetForUpdate), so no other
		// tracker of the version can take the same number meanwhile.
		var friendly int64
		if err := d.s.Q(ctx).QueryRowContext(ctx, d.s.Dialect().Rebind(
			"SELECT COALESCE(MAX(friendly_id), 0) FROM distribution_trackers WHERE bundle_name = ? AND bundle_version = ?",
		), t.BundleName, t.BundleVersion).Scan(&friendly); err != nil {
			return d.s.Wrap("number distribution tracker", err)
		}
		t.FriendlyID = friendly + 1
		cols := append([]string{"friendly_id"}, trackerCols...)
		args := append([]any{t.FriendlyID}, trackerRow(t)...)
		if t.ID != 0 {
			_, err := d.s.Exec(ctx, fmt.Sprintf("create distribution tracker %d", t.ID),
				dialect.Insert("distribution_trackers", append([]string{"id"}, cols...)), append([]any{t.ID}, args...)...)
			if err != nil {
				return err
			}
		} else {
			id, err := d.s.InsertID(ctx, "create distribution tracker", dialect.Insert("distribution_trackers", cols), args...)
			if err != nil {
				return err
			}
			t.ID = id
		}
		for _, j := range jobs {
			j.TrackerID = t.ID
			if err := d.putJob(ctx, j, false); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return model.DistributionTracker{}, err
	}
	return t, nil
}

func (d distributionStore) Tracker(ctx context.Context, id int64) (model.DistributionTracker, error) {
	out, err := scanTracker(d.s.Q(ctx).QueryRowContext(ctx, d.s.Dialect().Rebind(trackerSelect+" WHERE id = ?"), id))
	return out, d.s.Wrap(fmt.Sprintf("get distribution tracker %d", id), err)
}

func (d distributionStore) UpdateTracker(ctx context.Context, t model.DistributionTracker) error {
	row := trackerRow(kernel.Normalise(t))
	sets := make([]string, 0, len(trackerCols))
	for _, c := range trackerCols {
		sets = append(sets, c+" = ?")
	}
	return d.s.ExecOne(ctx, fmt.Sprintf("update distribution tracker %d", t.ID),
		"UPDATE distribution_trackers SET "+strings.Join(sets, ", ")+" WHERE id = ?", append(row, t.ID)...)
}

func (d distributionStore) Trackers(ctx context.Context, name, version string) ([]model.DistributionTracker, error) {
	q := trackerSelect + " WHERE 1 = 1"
	var args []any
	if name != "" {
		q += " AND bundle_name = ?"
		args = append(args, name)
	}
	if version != "" {
		q += " AND bundle_version = ?"
		args = append(args, version)
	}
	var out []model.DistributionTracker
	err := d.s.Rows(ctx, "list distribution trackers", q+" ORDER BY created_at DESC, friendly_id DESC, id DESC", args,
		func(r *sql.Rows) error {
			v, err := scanTracker(r)
			out = append(out, v)
			return err
		})
	return out, err
}

func (d distributionStore) PutJob(ctx context.Context, j model.DistributionJob) error {
	return d.s.Tx(ctx, func(ctx context.Context) error {
		if err := d.requireTracker(ctx, j.TrackerID); err != nil {
			return err
		}
		return d.putJob(ctx, j, true)
	})
}

// requireTracker fails with ErrNotFound when the tracker is absent.
func (d distributionStore) requireTracker(ctx context.Context, id int64) error {
	ok, err := d.s.Exists(ctx, "find distribution tracker", "SELECT 1 FROM distribution_trackers WHERE id = ?", id)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("distribution tracker %d: %w", id, kernel.ErrNotFound)
	}
	return nil
}

// jobs runs a job query.
func (d distributionStore) jobs(ctx context.Context, where string, args ...any) ([]model.DistributionJob, error) {
	var out []model.DistributionJob
	err := d.s.Rows(ctx, "list distribution jobs",
		"SELECT "+strings.Join(jobCols, ", ")+" FROM distribution_jobs WHERE "+where+" ORDER BY tracker_id, peer",
		args,
		func(r *sql.Rows) error {
			var (
				j                      model.DistributionJob
				status                 string
				priority               int
				started, finished      sql.NullInt64
				fileErrors, inProgress sql.NullString
			)
			if err := r.Scan(&j.TrackerID, &j.PeerInstanceID, &status, &priority, &started, &finished,
				&j.GeneralError, &j.SiteName, &j.Stream, &j.TotalFiles, &j.TotalBytes,
				&j.DistributedFiles, &j.DistributedBytes, &fileErrors, &inProgress); err != nil {
				return err //nolint:wrapcheck // wrapped by Rows
			}
			j.Status, j.Priority = model.JobStatus(status), model.PriorityOfLevel(priority)
			j.Started, j.Finished = dialect.FromMicros(started), dialect.FromMicros(finished)
			if err := dialect.FromJSON(fileErrors, &j.FileErrors); err != nil {
				return err //nolint:wrapcheck // wrapped by Rows
			}
			if err := dialect.FromJSON(inProgress, &j.FilesInProgress); err != nil {
				return err //nolint:wrapcheck // wrapped by Rows
			}
			out = append(out, j)
			return nil
		},
	)
	return out, err
}

func (d distributionStore) Jobs(ctx context.Context, trackerID int64) ([]model.DistributionJob, error) {
	if err := d.requireTracker(ctx, trackerID); err != nil {
		return nil, err
	}
	return d.jobs(ctx, "tracker_id = ?", trackerID)
}

func (d distributionStore) JobsForPeer(
	ctx context.Context, peer string, statuses []model.JobStatus,
) ([]model.DistributionJob, error) {
	where := "peer = ?"
	args := []any{peer}
	if len(statuses) > 0 {
		where += " AND status IN (" + dialect.Placeholders(len(statuses)) + ")"
		for _, st := range statuses {
			args = append(args, string(st))
		}
	}
	return d.jobs(ctx, where, args...)
}

func (d distributionStore) JobByStream(ctx context.Context, stream string) (model.DistributionJob, error) {
	if stream == "" {
		return model.DistributionJob{}, fmt.Errorf("distribution job of an empty stream: %w", kernel.ErrNotFound)
	}
	jobs, err := d.jobs(ctx, "stream = ?", stream)
	if err != nil {
		return model.DistributionJob{}, err
	}
	if len(jobs) == 0 {
		return model.DistributionJob{}, fmt.Errorf("distribution job of stream %s: %w", stream, kernel.ErrNotFound)
	}
	return jobs[0], nil
}
