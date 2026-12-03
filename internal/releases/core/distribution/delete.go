package distribution

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
	releasesapi "github.com/weaveplatform/artifactweave/internal/releases/api"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
)

// RemoveSourceKind is the work queue kind that deletes the source's version
// once every job of a remote delete with on_success delete completed, keyed
// by the tracker id. The string is in the queue table, so it never changes.
const RemoveSourceKind = "releases.remove-distributed-version"

// DeleteRequest is a remote delete request's body.
type DeleteRequest struct {
	Rules     []model.DistributionRule
	DryRun    bool
	OnSuccess model.OnSuccess
}

// Delete removes the version name/version from the edges req's rules
// select, as p (decision 0023, "Distribution"; DIST-06). Without rules it
// selects every edge with a completed distribute job of the version [I].
// A dry run answers the selection and writes nothing. Otherwise one
// transaction creates a delete tracker with one In queue job per edge and
// opens each job's stream, appending a delete entry naming the version and
// complete. With OnSuccessDelete the source's version is deleted, through
// RemoveSource, once every job completed; a failed edge keeps it.
//
// p is refused as Distribute refuses it, for ActionDelete. An unknown
// version is a Refusal of kernel.ErrNotFound; an OPEN or received version,
// an on_success other than keep or delete, rules that select no edge, no
// rules with no edge to select, and a selected edge the version is still
// being distributed to are Refusals of kernel.ErrInvalid.
func (d *Distributor) Delete(ctx context.Context, p kernel.Principal, name, version string, req DeleteRequest) (Result, error) {
	if err := d.mayDistribute(ctx, p, ActionDelete); err != nil {
		return Result{}, err
	}
	switch req.OnSuccess {
	case "":
		req.OnSuccess = model.OnSuccessKeep
	case model.OnSuccessKeep, model.OnSuccessDelete:
	default:
		return Result{}, refuse(kernel.ErrInvalid, "on_success %q is not keep or delete", req.OnSuccess)
	}
	if _, err := d.signedVersion(ctx, d.Store.Bundles().Get, name, version); err != nil {
		return Result{}, err
	}
	targets, err := d.deleteTargets(ctx, name, version, req.Rules)
	if err != nil {
		return Result{}, err
	}
	if err := d.Authoriser.Check(ctx, p, targets, ActionDelete); err != nil {
		return Result{}, err //nolint:wrapcheck // the typed refusal carries its status
	}
	// Checked here so a dry run foresees the refusal, and again under the
	// version's lock.
	if err := d.notDistributing(ctx, name, version, targets); err != nil {
		return Result{}, err
	}
	res := Result{Sites: sitesOf(targets)}
	if req.DryRun {
		return res, nil
	}
	var streams []string
	err = d.Store.Tx(ctx, func(ctx context.Context) error {
		cur, err := d.signedVersion(ctx, d.Store.Bundles().GetForUpdate, name, version)
		if err != nil {
			return err
		}
		if err := d.notDistributing(ctx, name, version, targets); err != nil {
			return err
		}
		arts, err := d.Store.Bundles().Artifacts(ctx, name, version)
		if err != nil {
			return fmt.Errorf("artifacts of %s/%s: %w", name, version, err)
		}
		tracker, jobs, err := d.createDelete(ctx, p, cur, req, targets, arts)
		if err != nil {
			return err
		}
		if err := d.started(ctx, p.Name, tracker, jobs); err != nil {
			return err
		}
		res.Tracker = tracker.ID
		streams, err = d.openDelete(ctx, tracker, jobs)
		return err
	})
	if err != nil {
		return Result{}, err //nolint:wrapcheck // the callback names its failures
	}
	for _, s := range streams {
		if err := d.Transport.Wake(ctx, s); err != nil {
			d.log().WarnContext(ctx, "distribution stream not woken", "stream", s, "error", err)
		}
	}
	return res, nil
}

// deleteTargets is the edges a remote delete selects: those rules select,
// or without rules every edge with a completed distribute job of
// name/version that is still an edge [I]. None is a Refusal.
func (d *Distributor) deleteTargets(
	ctx context.Context, name, version string, rules []model.DistributionRule,
) ([]model.DistributionTarget, error) {
	if len(rules) > 0 {
		return d.selectTargets(ctx, rules)
	}
	edges, err := d.targets(ctx)
	if err != nil {
		return nil, err
	}
	trackers, err := d.Store.Distribution().Trackers(ctx, name, version)
	if err != nil {
		return nil, fmt.Errorf("trackers of %s/%s: %w", name, version, err)
	}
	holds := map[string]bool{}
	for _, t := range trackers {
		if t.Kind != model.TrackerDistribute {
			continue
		}
		jobs, err := d.Store.Distribution().Jobs(ctx, t.ID)
		if err != nil {
			return nil, fmt.Errorf("jobs of tracker %d: %w", t.ID, err)
		}
		for _, j := range jobs {
			if j.Status == model.JobCompleted {
				holds[j.PeerInstanceID] = true
			}
		}
	}
	var out []model.DistributionTarget
	for _, e := range edges {
		if holds[e.PeerInstanceID] {
			out = append(out, e)
		}
	}
	if len(out) == 0 {
		return nil, refuse(kernel.ErrInvalid, "Release bundle %s/%s was distributed to no edge", name, version)
	}
	return out, nil
}

// notDistributing refuses a remote delete while a distribution of the
// version to one of targets is still active [I]. The two jobs travel on
// separate streams, which nothing orders: the edge could apply the delete
// first, complete it as a no-op and then place the version, and with
// on_success delete the source would remove a version the edge still
// serves. The caller holds the version's lock, as Distribute does when it
// creates a tracker, so no distribution starts meanwhile.
func (d *Distributor) notDistributing(ctx context.Context, name, version string, targets []model.DistributionTarget) error {
	active, err := d.active(ctx, name, version)
	if err != nil {
		return err
	}
	for _, j := range active {
		t, err := d.Store.Distribution().Tracker(ctx, j.TrackerID)
		if err != nil {
			return fmt.Errorf("tracker %d: %w", j.TrackerID, err)
		}
		if t.Kind != model.TrackerDistribute {
			continue
		}
		for _, target := range targets {
			if target.PeerInstanceID == j.PeerInstanceID {
				return refuse(kernel.ErrInvalid, "Release bundle %s/%s is still being distributed to %s", name, version, target.SiteName)
			}
		}
	}
	return nil
}

// createDelete stores the delete tracker, under a freshly drawn id, and
// its In queue jobs. A job's totals are the version's files, which the
// edge's status replaces with those it held.
func (d *Distributor) createDelete(
	ctx context.Context, p kernel.Principal, b model.ReleaseBundle, req DeleteRequest,
	targets []model.DistributionTarget, arts []model.BundleArtifact,
) (model.DistributionTracker, []model.DistributionJob, error) {
	id, err := d.drawID(ctx)
	if err != nil {
		return model.DistributionTracker{}, nil, err
	}
	var bytes int64
	for _, a := range arts {
		bytes += a.Size
	}
	now := d.now()
	jobs := make([]model.DistributionJob, 0, len(targets))
	for _, t := range targets {
		jobs = append(jobs, model.DistributionJob{
			PeerInstanceID: t.PeerInstanceID, SiteName: t.SiteName, Status: model.JobInQueue,
			Priority: model.TargetPriority(req.Rules, "", t), Started: now,
			TotalFiles: int64(len(arts)), TotalBytes: bytes,
		})
	}
	tracker, err := d.Store.Distribution().CreateTracker(ctx, model.DistributionTracker{
		ID: id, BundleName: b.Name, BundleVersion: b.Version, Kind: model.TrackerDelete,
		Rules: req.Rules, Priority: model.PriorityMedium, Status: model.JobInQueue, Created: now, CreatedBy: p.Name,
		OnSuccess: req.OnSuccess,
	}, jobs)
	if err != nil {
		return model.DistributionTracker{}, nil, fmt.Errorf("create the delete tracker of %s/%s: %w", b.Name, b.Version, err)
	}
	for i := range jobs {
		jobs[i].TrackerID = tracker.ID
	}
	return tracker, jobs, nil
}

// openDelete opens each job's stream and appends the delete entry and
// complete.
func (d *Distributor) openDelete(ctx context.Context, tracker model.DistributionTracker, jobs []model.DistributionJob) ([]string, error) {
	del, err := releasesapi.NewEntry(releasesapi.EntryDelete, releasesapi.DeleteEntry{
		V: releasesapi.PayloadVersion, TrackerID: tracker.ID, Name: tracker.BundleName, Version: tracker.BundleVersion,
	})
	if err != nil {
		return nil, err //nolint:wrapcheck // NewEntry names the entry
	}
	complete, err := releasesapi.NewEntry(releasesapi.EntryComplete, releasesapi.CompleteEntry{V: releasesapi.PayloadVersion})
	if err != nil {
		return nil, err //nolint:wrapcheck // NewEntry names the entry
	}
	return d.open(ctx, tracker, jobs, []releasesapi.Entry{del, complete})
}

// removeItem is the RemoveSourceKind work item's payload.
type removeItem struct {
	Tracker int64 `json:"tracker"`
}

// removeSource asks for the deletion of tracker t's version once t, a
// remote delete with OnSuccessDelete, has every job Completed: through the
// work queue, in the transaction that records the last status, so the
// version's delete path runs in a transaction of its own and its refusal
// (a kept version) does not stop the stream. Without a queue it runs here.
func (d *Distributor) removeSource(ctx context.Context, t model.DistributionTracker) error {
	if t.Kind != model.TrackerDelete || t.OnSuccess != model.OnSuccessDelete || t.Status != model.JobCompleted {
		return nil
	}
	if d.Work == nil {
		return d.remove(ctx, t)
	}
	payload, err := json.Marshal(removeItem{Tracker: t.ID})
	if err != nil {
		return fmt.Errorf("encode the removal of %s/%s: %w", t.BundleName, t.BundleVersion, err)
	}
	if err := d.Work.Enqueue(ctx, RemoveSourceKind, strconv.FormatInt(t.ID, 10), payload); err != nil {
		return fmt.Errorf("ask for the removal of %s/%s: %w", t.BundleName, t.BundleVersion, err)
	}
	return nil
}

// RunRemoveSource deletes the version of the remote delete its
// RemoveSourceKind item names, through RemoveSource, the version delete
// path: a version kept from retention, or already gone, stays as it is and
// is logged. A store failure is returned, and the queue runs the item again.
func (d *Distributor) RunRemoveSource(ctx context.Context, it work.WorkItem) error {
	var p removeItem
	if err := json.Unmarshal(it.Payload, &p); err != nil || p.Tracker == 0 {
		d.log().WarnContext(ctx, "distributed version removal item unreadable", "key", it.Key)
		return nil
	}
	t, err := d.Store.Distribution().Tracker(ctx, p.Tracker)
	if errors.Is(err, kernel.ErrNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read distribution tracker %d: %w", p.Tracker, err)
	}
	return d.remove(ctx, t)
}

func (d *Distributor) remove(ctx context.Context, t model.DistributionTracker) error {
	if d.RemoveSource == nil {
		d.log().WarnContext(ctx, "distributed version kept: no delete path", "bundle", t.BundleName, "version", t.BundleVersion)
		return nil
	}
	err := d.RemoveSource(ctx, t.BundleName, t.BundleVersion)
	switch {
	case err == nil, errors.Is(err, kernel.ErrNotFound):
		return nil
	case !transient(err):
		// The delete path's refusal, a kept version's among them: the
		// version stays, as a direct delete would leave it.
		d.log().WarnContext(ctx, "distributed version kept after its remote delete",
			"bundle", t.BundleName, "version", t.BundleVersion, "tracker", t.ID, "error", err)
		return nil
	}
	return fmt.Errorf("delete %s/%s after its remote delete: %w", t.BundleName, t.BundleVersion, err)
}
