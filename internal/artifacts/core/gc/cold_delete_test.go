package gc_test

import (
	"context"
	"testing"
	"time"

	"go.opentelemetry.io/otel/metric/noop"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/gc"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/blobtest"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/fs"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/metered"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/mirror"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/session"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
)

func TestUnitColdPurgeUsesDeleteForCollectionThroughMeteredStore(t *testing.T) {
	ctx := t.Context()
	w := newWorld(t)
	member := storekit.Get[*fs.Store](t)(fs.New(t.TempDir()))
	replicas := w.db.ColdReplicas()
	m := storekit.Get[*mirror.Store](t)(mirror.New(mirror.Options{
		Members:  []mirror.Member{{Name: "local", Store: member, WriteEnabled: true}},
		Replicas: replicas, Sessions: session.NewMemory(), Now: w.now,
	}))
	c := gc.Cold{Store: w.db, Blobs: metered.Wrap(m, noop.NewMeterProvider(), "cold"), Grace: time.Minute, Now: w.now}
	info := blobtest.Put(ctx, t, c.Blobs, []byte("retained replica"))
	sha := info.Digests.SHA256
	// Plain Delete would discard the removed member's record and report
	// success. Collection must leave both records and the local copy intact.
	storekit.Must(t, replicas.Put(ctx, mirror.BlobReplica{SHA256: sha, Member: "removed", State: mirror.ReplicaPresent, Size: info.Size, Updated: w.now()}))
	checks := artapi.ArchivePurgeChecks{
		Fence:  func(context.Context) error { return nil },
		Record: func(context.Context, artapi.ArchivePurgeProgress) error { return nil },
	}
	_, err := c.Sweep(ctx, w.now(), 1, checks)
	storekit.Must(t, err)
	w.advance(time.Minute)
	failures, err := c.Sweep(ctx, w.now(), 1, checks)
	storekit.WantErr(t, err, mirror.ErrConfig)
	storekit.Same(t, "failed collections", int64(1), failures.Units)
	storekit.Same(t, "replicas retained", 2, len(storekit.Get[[]mirror.BlobReplica](t)(replicas.ForBlob(ctx, sha))))
	storekit.Same(t, "member preserved", true, storekit.Get[bool](t)(member.Exists(ctx, sha)))
}
