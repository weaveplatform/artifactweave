package sql

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/dialect"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/port"
)

// Received returns the store of what an edge receives: staged jobs, their
// artifacts and receipts (DIST-03).
func (s *Store) Received() port.ReceiveStore { return receiveStore{s} }

type receiveStore struct{ s *Store }

var (
	stagedCols = []string{
		"origin", "stream", "tracker_id", "bundle_name", "bundle_version", "manifest", "signature",
		"manifest_jws", "description", "notes", "auto_create_repos", "source_artifactory_id",
		"completed", "artifact_count", "manifest_sha256", "updated_at", "removal",
	}
	stagedArtifactCols = []string{
		"origin", "stream", "repository", "path", "package_type", "props",
		"sha256", "sha1", "md5", "size", "held",
	}
	receiptCols = []string{
		"origin", "stream", "status", "tracker_id", "bundle_name", "bundle_version", "general_error",
		"file_errors", "total_files", "total_bytes", "distributed_files", "distributed_bytes", "finished_at",
	}
	jobKeyCols = []string{"origin", "stream"}
)

func (r receiveStore) Staged(ctx context.Context, origin, stream string) (model.StagedBundle, error) {
	q := "SELECT " + strings.Join(stagedCols, ", ") +
		" FROM bundle_staged_manifests WHERE origin = ? AND stream = ?" + r.s.LockClause(ctx)
	var (
		b       model.StagedBundle
		notes   sql.NullString
		updated sql.NullInt64
	)
	err := r.s.Q(ctx).QueryRowContext(ctx, r.s.Dialect().Rebind(q), origin, stream).Scan(
		&b.Origin, &b.Stream, &b.TrackerID, &b.Name, &b.Version, &b.Manifest, &b.Signature,
		&b.ManifestJWS, &b.Description, &notes, &b.AutoCreate, &b.SourceArtifactoryID,
		&b.Completed, &b.ArtifactCount, &b.ManifestSHA256, &updated, &b.Remove)
	if err == nil {
		b.Updated = dialect.FromMicros(updated)
		err = dialect.FromJSON(notes, &b.Notes)
	}
	return b, r.s.Wrap(fmt.Sprintf("get staged release bundle %s on %s", origin, stream), err)
}

func (r receiveStore) PutStaged(ctx context.Context, b model.StagedBundle) error {
	b = kernel.Normalise(b)
	_, err := r.s.Exec(ctx, "stage release bundle on "+b.Stream,
		dialect.Upsert("bundle_staged_manifests", stagedCols, jobKeyCols),
		b.Origin, b.Stream, b.TrackerID, b.Name, b.Version, dialect.EntBytes(b.Manifest),
		dialect.EntBytes(b.Signature), b.ManifestJWS, b.Description, dialect.MustJSON(b.Notes),
		b.AutoCreate, b.SourceArtifactoryID, b.Completed, b.ArtifactCount, b.ManifestSHA256,
		dialect.Micros(b.Updated), b.Remove)
	return err
}

func (r receiveStore) StageArtifact(ctx context.Context, a model.StagedArtifact) error {
	return r.s.Tx(ctx, func(ctx context.Context) error {
		// The foreign key would refuse a missing job too, but with a
		// driver error rather than kernel.ErrNotFound.
		ok, err := r.s.Exists(ctx, "find staged release bundle on "+a.Stream,
			"SELECT 1 FROM bundle_staged_manifests WHERE origin = ? AND stream = ?", a.Origin, a.Stream)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("staged release bundle %s on %s: %w", a.Origin, a.Stream, kernel.ErrNotFound)
		}
		_, err = r.s.Exec(ctx, "stage release bundle artifact "+a.Repository+"/"+a.Path,
			dialect.Upsert("bundle_staged_artifacts", stagedArtifactCols, stagedArtifactCols[:4]),
			a.Origin, a.Stream, a.Repository, a.Path, a.PackageType, dialect.MustJSON(a.Props),
			a.Checksums.SHA256, a.Checksums.SHA1, a.Checksums.MD5, a.Size, a.Held)
		return err
	})
}

// stagedArtifacts lists the staged artifacts the WHERE clause where
// selects, ordered by origin, repository and path.
func (r receiveStore) stagedArtifacts(ctx context.Context, op, where string, args ...any) ([]model.StagedArtifact, error) {
	var out []model.StagedArtifact
	err := r.s.Rows(ctx, op,
		"SELECT "+strings.Join(stagedArtifactCols, ", ")+" FROM bundle_staged_artifacts WHERE "+where+
			" ORDER BY origin, repository, path",
		args,
		func(rs *sql.Rows) error {
			var (
				a     model.StagedArtifact
				props sql.NullString
			)
			if err := rs.Scan(&a.Origin, &a.Stream, &a.Repository, &a.Path, &a.PackageType, &props,
				&a.Checksums.SHA256, &a.Checksums.SHA1, &a.Checksums.MD5, &a.Size, &a.Held); err != nil {
				return err //nolint:wrapcheck // wrapped by Rows
			}
			if err := dialect.FromJSON(props, &a.Props); err != nil {
				return err
			}
			out = append(out, a)
			return nil
		})
	return out, err
}

func (r receiveStore) StagedArtifacts(ctx context.Context, origin, stream string) ([]model.StagedArtifact, error) {
	return r.stagedArtifacts(ctx, "list staged release bundle artifacts on "+stream,
		"origin = ? AND stream = ?", origin, stream)
}

func (r receiveStore) WaitingOn(ctx context.Context, stream, sha256 string) ([]model.StagedArtifact, error) {
	return r.stagedArtifacts(ctx, "list staged artifacts of "+stream+" waiting for "+sha256,
		"stream = ? AND sha256 = ? AND held = ?", stream, sha256, false)
}

func (r receiveStore) ClearStaging(ctx context.Context, origin, stream string) error {
	return r.s.Tx(ctx, func(ctx context.Context) error {
		// The artifacts go first rather than by the cascade, which SQLite
		// applies only while foreign keys are enforced.
		if _, err := r.s.Exec(ctx, "clear staged release bundle artifacts on "+stream,
			"DELETE FROM bundle_staged_artifacts WHERE origin = ? AND stream = ?", origin, stream); err != nil {
			return err
		}
		_, err := r.s.Exec(ctx, "clear staged release bundle on "+stream,
			"DELETE FROM bundle_staged_manifests WHERE origin = ? AND stream = ?", origin, stream)
		return err
	})
}

func (r receiveStore) Receipt(ctx context.Context, origin, stream string) (model.BundleReceipt, error) {
	q := "SELECT " + strings.Join(receiptCols, ", ") + " FROM bundle_receipts WHERE origin = ? AND stream = ?"
	var (
		rc       model.BundleReceipt
		status   string
		errs     sql.NullString
		finished sql.NullInt64
	)
	err := r.s.Q(ctx).QueryRowContext(ctx, r.s.Dialect().Rebind(q), origin, stream).Scan(
		&rc.Origin, &rc.Stream, &status, &rc.TrackerID, &rc.BundleName, &rc.BundleVersion,
		&rc.GeneralError, &errs, &rc.TotalFiles, &rc.TotalBytes, &rc.DistributedFiles,
		&rc.DistributedBytes, &finished)
	if err == nil {
		rc.Status, rc.Finished = model.ImportStatus(status), dialect.FromMicros(finished)
		err = dialect.FromJSON(errs, &rc.FileErrors)
	}
	return rc, r.s.Wrap(fmt.Sprintf("get release bundle receipt %s on %s", origin, stream), err)
}

func (r receiveStore) PutReceipt(ctx context.Context, rc model.BundleReceipt) error {
	if !rc.Status.Valid() {
		return fmt.Errorf("release bundle receipt status %q: %w", rc.Status, kernel.ErrInvalid)
	}
	rc = kernel.Normalise(rc)
	_, err := r.s.Exec(ctx, "record release bundle receipt on "+rc.Stream,
		dialect.Upsert("bundle_receipts", receiptCols, jobKeyCols),
		rc.Origin, rc.Stream, string(rc.Status), rc.TrackerID, rc.BundleName, rc.BundleVersion,
		kernel.StoredErrorText(rc.GeneralError), dialect.MustJSON(rc.FileErrors), rc.TotalFiles, rc.TotalBytes,
		rc.DistributedFiles, rc.DistributedBytes, dialect.Micros(rc.Finished))
	return err
}

func (r receiveStore) Jobs(ctx context.Context) ([]model.ReceivedJob, error) {
	var out []model.ReceivedJob
	err := r.s.Rows(ctx, "list received release bundle jobs",
		"SELECT origin, stream FROM bundle_staged_manifests UNION SELECT origin, stream FROM bundle_receipts", nil,
		func(rs *sql.Rows) error {
			var j model.ReceivedJob
			if err := rs.Scan(&j.Origin, &j.Stream); err != nil {
				return err //nolint:wrapcheck // wrapped by Rows
			}
			out = append(out, j)
			return nil
		})
	// Sorted here rather than by ORDER BY, whose text order is each
	// dialect's collation.
	slices.SortFunc(out, model.CompareReceivedJobs)
	return out, err
}

func (r receiveStore) DeleteReceipt(ctx context.Context, origin, stream string) error {
	_, err := r.s.Exec(ctx, "delete release bundle receipt on "+stream,
		"DELETE FROM bundle_receipts WHERE origin = ? AND stream = ?", origin, stream)
	return err
}
