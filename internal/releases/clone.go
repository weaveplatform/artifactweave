package releases

import (
	"context"
	"fmt"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/instance"
	releasesapi "github.com/weaveplatform/artifactweave/internal/releases/api"
	"github.com/weaveplatform/artifactweave/internal/releases/core/distribution"
)

// PrepareClone is the releases module's clone hook, in the transaction ctx
// carries (decision 0023 for the jobs). Each source job that is not final
// ends Failed with releasesapi.GeneralCloned, recorded as an edge's status
// is (distribution.Distributor.Received), so its tracker settles and its
// final event is staged. Each received job this instance staged and did
// not finish is discarded with what it staged and the content it held
// (distribution.Receiver.Discard, which items releases). Finished trackers,
// receipts, release bundles and the signing keys, which name the publisher
// rather than the instance, stay as history.
func PrepareClone(ctx context.Context, st Store, items artifactsapi.BundleItems, r *instance.CloneReport) error {
	d := &distribution.Distributor{Store: st, Transport: clonedTransport{}}
	trackers, err := st.Distribution().Unfinished(ctx)
	if err != nil {
		return fmt.Errorf("clone: unfinished distributions: %w", err)
	}
	var failed int64
	for _, t := range trackers {
		jobs, err := st.Distribution().Jobs(ctx, t.ID)
		if err != nil {
			return fmt.Errorf("clone: jobs of tracker %d: %w", t.ID, err)
		}
		for _, j := range jobs {
			if j.Status.Final() {
				continue
			}
			if err := d.Received(ctx, j.PeerInstanceID, j.Stream, releasesapi.StatusEntry{
				V: releasesapi.PayloadVersion, Status: releasesapi.StatusFailed, GeneralError: releasesapi.GeneralCloned,
			}); err != nil {
				return fmt.Errorf("clone: fail the job of tracker %d on %s: %w", t.ID, j.PeerInstanceID, err)
			}
			failed++
		}
	}
	r.Count(instance.CloneChanged, "distribution jobs failed as "+releasesapi.GeneralCloned, failed)
	rc := &distribution.Receiver{Store: st, Items: items}
	received, err := rc.Jobs(ctx)
	if err != nil {
		return fmt.Errorf("clone: %w", err)
	}
	var discarded int64
	for _, j := range received {
		_, done, err := rc.Outcome(ctx, j.Origin, j.Stream)
		if err != nil {
			return fmt.Errorf("clone: %w", err)
		}
		if done {
			continue
		}
		if err := rc.Discard(ctx, j.Origin, j.Stream); err != nil {
			return fmt.Errorf("clone: discard the received job of %s: %w", j.Stream, err)
		}
		discarded++
	}
	r.Count(instance.CloneDiscarded, "unfinished received distribution jobs", discarded)
	return nil
}

// clonedTransport is the transport the clone's Distributor records its
// failed jobs through. Received closes the job's stream once its status is
// recorded; the federation hook discards every distribution stream in the
// same transaction, so there is nothing to close. Nothing else is sent: the
// clone has no peer to send to.
type clonedTransport struct{}

func (clonedTransport) Open(context.Context, int64, string, int) (string, error) {
	return "", errClonedTransport
}

func (clonedTransport) Append(context.Context, string, releasesapi.Entry) error {
	return errClonedTransport
}

func (clonedTransport) Wake(context.Context, string) error   { return nil }
func (clonedTransport) Cancel(context.Context, string) error { return nil }
func (clonedTransport) Close(context.Context, string) error  { return nil }

func (clonedTransport) Progress(context.Context, string) (int64, int64, error) {
	return 0, 0, nil
}

// Diverged and Abandon serve only maintenance, which a clone being prepared
// does not run; its streams go with the federation hook's discard.
func (clonedTransport) Diverged(context.Context, string) (bool, error) { return false, nil }
func (clonedTransport) Abandon(context.Context, string) error          { return nil }

var errClonedTransport = fmt.Errorf("a clone being prepared sends no distribution entry: %w", kernel.ErrInvalid)
