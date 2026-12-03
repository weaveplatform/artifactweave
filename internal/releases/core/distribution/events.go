package distribution

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	releasesapi "github.com/weaveplatform/artifactweave/internal/releases/api"
	"github.com/weaveplatform/artifactweave/internal/releases/core/events"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
)

// The producer events of distribution (decision 0023, "Events"; DIST-08).
// The source emits distribution events once per tracker, when it is
// created and when its last job becomes final, and destination events once
// per job; the edge emits artifactory_release_bundle events for its own
// record. Each is staged in the transaction of the write it describes, so
// a dry run, a refusal and a redelivered entry or status, which write
// nothing, stage nothing.

// eventBundle is the tracker's version as an event names it, with the
// version's project key while the version exists: a tracker outlives its
// version (DIST-06), and a delete's last status may be read after it went.
func (d *Distributor) eventBundle(ctx context.Context, t model.DistributionTracker) (releasesapi.EventBundle, error) {
	b, err := d.Store.Bundles().Get(ctx, t.BundleName, t.BundleVersion)
	switch {
	case err == nil:
		return events.Bundle(b), nil
	case errors.Is(err, kernel.ErrNotFound):
		return releasesapi.EventBundle{Name: t.BundleName, Version: t.BundleVersion}, nil
	}
	return releasesapi.EventBundle{}, fmt.Errorf("release bundle %s/%s: %w", t.BundleName, t.BundleVersion, err)
}

func eventSites(jobs []model.DistributionJob) []releasesapi.EventSite {
	out := make([]releasesapi.EventSite, 0, len(jobs))
	for _, j := range jobs {
		out = append(out, releasesapi.EventSite{ServiceID: j.PeerInstanceID, Name: j.SiteName})
	}
	return out
}

func eventKind(k model.TrackerKind) string {
	if k == model.TrackerDelete {
		return releasesapi.TrackerDelete
	}
	return releasesapi.TrackerDistribute
}

// started stages the new tracker t's distribute_started or delete_started,
// as by, and for a delete each job's destination delete_started: a delete
// job starts on its edge when it is queued, as a distribution's does.
func (d *Distributor) started(ctx context.Context, by string, t model.DistributionTracker, jobs []model.DistributionJob) error {
	bundle, err := d.eventBundle(ctx, t)
	if err != nil {
		return err
	}
	topic := releasesapi.DistributionDistributeStarted
	if t.Kind == model.TrackerDelete {
		topic = releasesapi.DistributionDeleteStarted
	}
	meta := events.Metadata(ctx, by, t.Created)
	if err := events.Emit(ctx, d.Store, topic, events.TrackerKey(t.ID, ""), t.Created, releasesapi.DistributionEvent{
		EventMetadata: meta, Bundle: bundle, TrackerID: t.ID, Kind: eventKind(t.Kind),
		Status: string(t.Status), Sites: eventSites(jobs),
	}); err != nil {
		return err //nolint:wrapcheck // Emit names the topic
	}
	if t.Kind != model.TrackerDelete {
		return nil
	}
	for _, j := range jobs {
		if err := d.emitDestination(ctx, releasesapi.DestinationDeleteStarted, meta, bundle, j); err != nil {
			return err
		}
	}
	return nil
}

// jobEnded stages the destination event of j, which has just become
// final: received for a completed distribution, delete_completed or
// delete_failed for a remote delete (an aborted delete failed). A
// distribution that failed on its edge has no destination event; its
// tracker's distribute_failed or distribute_aborted reports it. by is
// the user who ended it, empty for an edge's status.
func (d *Distributor) jobEnded(ctx context.Context, j model.DistributionJob, at time.Time, by string) error {
	t, err := d.Store.Distribution().Tracker(ctx, j.TrackerID)
	if err != nil {
		return fmt.Errorf("tracker %d: %w", j.TrackerID, err)
	}
	var topic string
	switch {
	case t.Kind == model.TrackerDelete && j.Status == model.JobCompleted:
		topic = releasesapi.DestinationDeleteCompleted
	case t.Kind == model.TrackerDelete:
		topic = releasesapi.DestinationDeleteFailed
	case j.Status == model.JobCompleted:
		topic = releasesapi.DestinationReceived
	default:
		return nil
	}
	bundle, err := d.eventBundle(ctx, t)
	if err != nil {
		return err
	}
	return d.emitDestination(ctx, topic, events.Metadata(ctx, by, at), bundle, j)
}

func (d *Distributor) emitDestination(
	ctx context.Context, topic string, meta releasesapi.EventMetadata, bundle releasesapi.EventBundle, j model.DistributionJob,
) error {
	_, general := j.Wire()
	if j.Status == model.JobCompleted {
		general = ""
	}
	//nolint:wrapcheck // Emit names the topic
	return events.Emit(ctx, d.Store, topic, events.TrackerKey(j.TrackerID, j.PeerInstanceID), meta.At, releasesapi.DestinationEvent{
		EventMetadata: meta, Bundle: bundle, TrackerID: j.TrackerID,
		Edge: releasesapi.EventSite{ServiceID: j.PeerInstanceID, Name: j.SiteName}, Error: general,
	})
}

// ended stages the final event of t, whose last job has just become final:
// completed when every job completed, aborted when an abort ended a job
// of a distribution, and failed otherwise. A delete has no aborted event,
// so an aborted delete failed.
func (d *Distributor) ended(ctx context.Context, by string, t model.DistributionTracker, jobs []model.DistributionJob) error {
	aborted := slices.ContainsFunc(jobs, func(j model.DistributionJob) bool { return j.Status == model.JobAborted })
	var topic string
	switch {
	case t.Kind == model.TrackerDelete && t.Status == model.JobCompleted:
		topic = releasesapi.DistributionDeleteCompleted
	case t.Kind == model.TrackerDelete:
		topic = releasesapi.DistributionDeleteFailed
	case t.Status == model.JobCompleted:
		topic = releasesapi.DistributionDistributeCompleted
	case aborted:
		topic = releasesapi.DistributionDistributeAborted
	default:
		topic = releasesapi.DistributionDistributeFailed
	}
	bundle, err := d.eventBundle(ctx, t)
	if err != nil {
		return err
	}
	//nolint:wrapcheck // Emit names the topic
	return events.Emit(ctx, d.Store, topic, events.TrackerKey(t.ID, ""), t.Finished, releasesapi.DistributionEvent{
		EventMetadata: events.Metadata(ctx, by, t.Finished), Bundle: bundle, TrackerID: t.ID, Kind: eventKind(t.Kind),
		Status: string(t.Status), Sites: eventSites(jobs),
	})
}
