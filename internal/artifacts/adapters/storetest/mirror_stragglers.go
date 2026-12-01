package storetest

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/blobtest"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/fs"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/mirror"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/session"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
)

var errLateMember = errors.New("late member refused")

// runMirrorStragglers commits a mirrored upload inside a transaction of the
// store whose replica index the mirror records in, with one member that
// finishes only after the transaction has committed. The late member's
// outcome must reach the index, which the transaction can no longer carry
// (issue 2068): present when it stored the blob, pending with its error when
// it failed.
func runMirrorStragglers(t *testing.T, newStore Factory) {
	t.Run("MirrorStragglerPresent", func(t *testing.T) {
		rec := mirrorStraggler(t, newStore(t), nil)
		if rec.State != mirror.ReplicaPresent || rec.LastError != "" {
			t.Fatalf("the late member stored the blob, but its record is %+v", rec)
		}
	})
	t.Run("MirrorStragglerFailed", func(t *testing.T) {
		rec := mirrorStraggler(t, newStore(t), errLateMember)
		if rec.State != mirror.ReplicaPending ||
			!strings.Contains(rec.LastError, "late member refused") {
			t.Fatalf("the late member failed, but its record is %+v", rec)
		}
	})
}

// mirrorStraggler uploads through a mirror of a "fast" member and a "slow"
// one, with a write quorum of one, inside s.Tx, and lets the slow member
// commit, or fail with fail, only once the transaction has committed. It
// returns the slow member's replica record once the mirror is idle.
func mirrorStraggler(t *testing.T, s port.Store, fail error) mirror.BlobReplica {
	t.Helper()
	ctx := context.Background()
	member := func() blob.Store {
		st, err := fs.New(t.TempDir())
		storekit.Must(t, err)
		return st
	}
	slow := &gatedStore{Store: member(), release: make(chan struct{}), fail: fail}
	m, err := mirror.New(mirror.Options{
		Members: []mirror.Member{
			{Name: "fast", Store: member(), WriteEnabled: true},
			{Name: "slow", Store: slow, WriteEnabled: true},
		},
		WriteQuorum: 1,
		Sessions:    session.NewMemory(),
		Replicas:    s.Replicas(),
	})
	storekit.Must(t, err)
	var info blob.Info
	storekit.Must(t, s.Tx(ctx, func(ctx context.Context) error {
		info = blobtest.Put(ctx, t, m, blobtest.Content(7, 1024))
		return nil
	}))
	r := s.Replicas()
	rec, err := r.Get(ctx, info.Digests.SHA256, "slow")
	storekit.Must(t, err)
	if rec.State != mirror.ReplicaPending {
		t.Fatalf("the slow member is still committing, but its record is %+v", rec)
	}
	close(slow.release)
	storekit.Must(t, m.WaitIdle(ctx))
	rec, err = r.Get(ctx, info.Digests.SHA256, "slow")
	storekit.Must(t, err)
	return rec
}

// gatedStore is a member whose commits wait for release, then fail with fail
// when it is set.
type gatedStore struct {
	blob.Store
	release chan struct{}
	fail    error
}

func (g *gatedStore) BeginUpload(ctx context.Context, opts ...blob.UploadOption) (blob.Upload, error) {
	u, err := g.Store.BeginUpload(ctx, opts...)
	if err != nil {
		return nil, err //nolint:wrapcheck // the test reports it
	}
	return gatedUpload{Upload: u, g: g}, nil
}

type gatedUpload struct {
	blob.Upload
	g *gatedStore
}

func (u gatedUpload) Commit(ctx context.Context, want blob.Digests) (blob.Info, error) {
	select {
	case <-u.g.release:
	case <-ctx.Done():
		return blob.Info{}, ctx.Err() //nolint:wrapcheck // the test reports it
	}
	if u.g.fail != nil {
		_ = u.Abort(ctx)
		return blob.Info{}, u.g.fail
	}
	return u.Upload.Commit(ctx, want) //nolint:wrapcheck // the test reports it
}
