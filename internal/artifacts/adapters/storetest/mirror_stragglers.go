package storetest

import (
	"context"
	"errors"
	"io"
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
	t.Run("MirrorStragglerSessions", func(t *testing.T) {
		rec := mirrorStragglerOn(t, newStore(t), nil, mirror.MemberSessions())
		if rec.State != mirror.ReplicaPresent || rec.LastError != "" {
			t.Fatalf("the late member stored the blob, but its record is %+v", rec)
		}
	})
}

// mirrorSessions keeps the mirror's own sessions in the store's uploads
// table when it has one, as the server does, so they are written in the
// transaction the upload runs in.
func mirrorSessions(s port.Store) session.Store {
	if us, ok := s.(interface{ Uploads() session.UploadStore }); ok {
		return session.InUploads(us.Uploads(), "mirror:blob")
	}
	return session.NewMemory()
}

// mirrorStraggler uploads through a mirror of a "fast" member and a "slow"
// one, with a write quorum of one, inside s.Tx, and lets the slow member
// commit, or fail with fail, only once the transaction has committed. It
// returns the slow member's replica record once the mirror is idle.
func mirrorStraggler(t *testing.T, s port.Store, fail error) mirror.BlobReplica {
	t.Helper()
	return mirrorStragglerOn(t, s, fail, nil)
}

// mirrorStragglerOn is mirrorStraggler with a slow member that keeps an
// upload session in sessions, as the object-store backends do, when
// sessions is not nil. The server gives such a member MemberSessions; with
// the uploads table behind it instead, the slow member's commit failed with
// sql.ErrTxDone (issue 2069).
func mirrorStragglerOn(
	t *testing.T, s port.Store, fail error, sessions session.Store,
) mirror.BlobReplica {
	t.Helper()
	ctx := context.Background()
	member := func() blob.Store {
		st, err := fs.New(t.TempDir())
		storekit.Must(t, err)
		return st
	}
	inner := member()
	if sessions != nil {
		inner = &sessionStore{Store: inner, sessions: sessions}
	}
	slow := &gatedStore{Store: inner, release: make(chan struct{}), fail: fail}
	m, err := mirror.New(mirror.Options{
		Members: []mirror.Member{
			{Name: "fast", Store: member(), WriteEnabled: true},
			{Name: "slow", Store: slow, WriteEnabled: true},
		},
		WriteQuorum: 1,
		Sessions:    mirrorSessions(s),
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

// sessionStore is a member that keeps an upload session the way the s3, gcs
// and azure stores do: saved at begin and after every append, checked live
// at the start of a commit and forgotten once the blob is stored.
type sessionStore struct {
	blob.Store
	sessions session.Store
}

func (s *sessionStore) BeginUpload(ctx context.Context, opts ...blob.UploadOption) (blob.Upload, error) {
	ss, err := session.Begin[struct{}](ctx, s.sessions, opts...)
	if err != nil {
		return nil, err //nolint:wrapcheck // the test reports it
	}
	u, err := s.Store.BeginUpload(ctx, opts...)
	if err != nil {
		return nil, err //nolint:wrapcheck // the test reports it
	}
	return &sessionUpload{Upload: u, ss: ss}, nil
}

type sessionUpload struct {
	blob.Upload
	ss *session.Session[struct{}]
}

func (u *sessionUpload) ID() string { return u.ss.ID }

func (u *sessionUpload) Size() int64 { return u.ss.Size }

func (u *sessionUpload) Append(ctx context.Context, r io.Reader) (int64, error) {
	if err := u.ss.Live(ctx); err != nil {
		return 0, err //nolint:wrapcheck // the test reports it
	}
	n, err := u.Upload.Append(ctx, r)
	u.ss.Size += n
	return n, errors.Join(err, u.ss.Save(ctx))
}

func (u *sessionUpload) Commit(ctx context.Context, want blob.Digests) (blob.Info, error) {
	if err := u.ss.Live(ctx); err != nil {
		return blob.Info{}, err //nolint:wrapcheck // the test reports it
	}
	info, err := u.Upload.Commit(ctx, want)
	if err != nil {
		return blob.Info{}, err //nolint:wrapcheck // the test reports it
	}
	return info, u.ss.Forget(ctx) //nolint:wrapcheck // the test reports it
}

func (u *sessionUpload) Abort(ctx context.Context) error {
	return errors.Join(u.Upload.Abort(ctx), u.ss.Forget(ctx))
}
