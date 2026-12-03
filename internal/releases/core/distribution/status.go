package distribution

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
)

// TrackerView is a tracker as the status reads answer it: its jobs with
// their progress as of the read, the tracker's status over them, and the
// user who created its version.
type TrackerView struct {
	Tracker model.DistributionTracker
	Jobs    []model.DistributionJob
	Status  model.JobStatus
	// VersionCreatedBy is empty once the version is gone.
	VersionCreatedBy string
	// At is when the view was read, which a running tracker's duration
	// runs to.
	At time.Time
}

// unknownTracker is the refusal of a tracker this instance does not hold
// for name/version, or that the caller may not read.
func unknownTracker(id int64, name, version string) error {
	return refuse(kernel.ErrNotFound, "Distribution tracker %d of release bundle %s/%s does not exist", id, name, version)
}

// visible reports whether p may read t: an administrator any tracker, and
// anyone else the trackers they started [I]. Every release bundle version
// operation is an administrator's, so a distributor learns of a version
// only through what they distributed.
func visible(p kernel.Principal, t model.DistributionTracker) bool {
	return p.Admin || t.CreatedBy == p.Name
}

// Trackers lists the trackers p may read, newest first: every bundle's
// when name is empty, name's every version's when version is empty, else
// name/version's. A version read answers a Refusal of kernel.ErrNotFound
// for a version that does not exist, though its trackers outlive it, which
// a remote delete's --sync waits for (DIST-06), and for a caller who is
// not an administrator and started none of its trackers, so neither learns
// more than the other (baseline rule 10).
func (d *Distributor) Trackers(ctx context.Context, p kernel.Principal, name, version string) ([]TrackerView, error) {
	if p.Anonymous || p.Name == "" {
		return nil, kernel.ErrUnauthenticated
	}
	if version != "" {
		if _, err := d.Store.Bundles().Get(ctx, name, version); errors.Is(err, kernel.ErrNotFound) {
			return nil, unknownVersion(name, version)
		} else if err != nil {
			return nil, fmt.Errorf("read release bundle %s/%s: %w", name, version, err)
		}
	}
	trackers, err := d.Store.Distribution().Trackers(ctx, name, version)
	if err != nil {
		return nil, fmt.Errorf("list distribution trackers: %w", err)
	}
	r := d.reader()
	out := make([]TrackerView, 0, len(trackers))
	for _, t := range trackers {
		if !visible(p, t) {
			continue
		}
		v, err := r.view(ctx, t)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	if version != "" && !p.Admin && len(out) == 0 {
		return nil, unknownVersion(name, version)
	}
	return out, nil
}

// Tracker reads tracker id of name/version; a Refusal of
// kernel.ErrNotFound when there is none, it belongs to another version, or
// p may not read it.
func (d *Distributor) Tracker(ctx context.Context, p kernel.Principal, name, version string, id int64) (TrackerView, error) {
	if p.Anonymous || p.Name == "" {
		return TrackerView{}, kernel.ErrUnauthenticated
	}
	t, err := d.Store.Distribution().Tracker(ctx, id)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		return TrackerView{}, unknownTracker(id, name, version)
	case err != nil:
		return TrackerView{}, fmt.Errorf("read distribution tracker %d: %w", id, err)
	case t.BundleName != name || t.BundleVersion != version || !visible(p, t):
		return TrackerView{}, unknownTracker(id, name, version)
	}
	return d.reader().view(ctx, t)
}

// reader builds views, reading each version's creator and artifacts once.
type reader struct {
	d         *Distributor
	at        time.Time
	creators  map[[2]string]string
	artifacts map[[2]string][]model.BundleArtifact
}

func (d *Distributor) reader() *reader {
	return &reader{d: d, at: d.now(), creators: map[[2]string]string{}, artifacts: map[[2]string][]model.BundleArtifact{}}
}

func (r *reader) view(ctx context.Context, t model.DistributionTracker) (TrackerView, error) {
	jobs, err := r.d.Store.Distribution().Jobs(ctx, t.ID)
	if err != nil {
		return TrackerView{}, fmt.Errorf("jobs of tracker %d: %w", t.ID, err)
	}
	key := [2]string{t.BundleName, t.BundleVersion}
	creator, ok := r.creators[key]
	if !ok {
		b, err := r.d.Store.Bundles().Get(ctx, t.BundleName, t.BundleVersion)
		if err != nil && !errors.Is(err, kernel.ErrNotFound) {
			return TrackerView{}, fmt.Errorf("read release bundle %s/%s: %w", t.BundleName, t.BundleVersion, err)
		}
		creator = b.CreatedBy
		r.creators[key] = creator
	}
	for i := range jobs {
		if err := r.progress(ctx, t, &jobs[i]); err != nil {
			return TrackerView{}, err
		}
	}
	return TrackerView{Tracker: t, Jobs: jobs, Status: model.TrackerStatus(jobs), VersionCreatedBy: creator, At: r.at}, nil
}

// progress sets a queued job's progress from its stream: once the edge
// acknowledged the manifest entry (the stream's first), the job is In
// progress, its distributed files and bytes those of the artifact entries
// acknowledged and its files in progress those sent and not yet
// acknowledged. The entries follow the version's artifacts in order, as
// Distribute appends them. A delete job's counters stay as recorded until
// the edge reports. A stream the transport no longer knows leaves the job
// as recorded.
func (r *reader) progress(ctx context.Context, t model.DistributionTracker, j *model.DistributionJob) error {
	if j.Status != model.JobInQueue || j.Stream == "" || r.d.Transport == nil {
		return nil
	}
	sent, acked, err := r.d.Transport.Progress(ctx, j.Stream)
	if errors.Is(err, kernel.ErrNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("progress of %s: %w", j.Stream, err)
	}
	if acked < 1 {
		return nil
	}
	if t.Kind == model.TrackerDelete {
		j.Status = model.JobInProgress
		return nil
	}
	arts, err := r.versionArtifacts(ctx, t)
	if err != nil {
		return err
	}
	n := int64(len(arts))
	done, out := min(max(acked-1, 0), n), min(max(sent-1, 0), n)
	j.Status, j.DistributedFiles, j.DistributedBytes = model.JobInProgress, done, 0
	for _, a := range arts[:done] {
		j.DistributedBytes += a.Size
	}
	j.FilesInProgress = nil
	for _, a := range arts[done:max(out, done)] {
		j.FilesInProgress = append(j.FilesInProgress, a.TargetPath)
	}
	return nil
}

func (r *reader) versionArtifacts(ctx context.Context, t model.DistributionTracker) ([]model.BundleArtifact, error) {
	key := [2]string{t.BundleName, t.BundleVersion}
	if arts, ok := r.artifacts[key]; ok {
		return arts, nil
	}
	arts, err := r.d.Store.Bundles().Artifacts(ctx, t.BundleName, t.BundleVersion)
	if err != nil && !errors.Is(err, kernel.ErrNotFound) {
		return nil, fmt.Errorf("artifacts of %s/%s: %w", t.BundleName, t.BundleVersion, err)
	}
	r.artifacts[key] = arts
	return arts, nil
}
