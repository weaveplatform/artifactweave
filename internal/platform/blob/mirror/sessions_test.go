package mirror_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/platform/blob"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/blobtest"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/mirror"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/session"
)

// farFuture lists every upload session as stale.
var farFuture = time.Now().Add(24 * time.Hour)

// sessioned is a member that keeps an upload session as the s3, gcs and
// azure stores do: begun and saved through its session store, checked live
// before every append and commit, and forgotten when the upload ends. The
// fake behind it holds the bytes; the session records which fake upload they
// are in, so a resume can only find them through the session.
type sessioned struct {
	*fake
	sessions session.Store
}

func (s sessioned) BeginUpload(ctx context.Context, opts ...blob.UploadOption) (blob.Upload, error) {
	ss, err := session.Begin[string](ctx, s.sessions, opts...)
	if err != nil {
		return nil, err //nolint:wrapcheck // test fake
	}
	in, err := s.fake.BeginUpload(ctx, opts...)
	if err != nil {
		return nil, err
	}
	ss.Data = in.ID()
	if err := ss.Save(ctx); err != nil {
		return nil, err //nolint:wrapcheck // test fake
	}
	return &sessionedUpload{in: in, ss: ss}, nil
}

func (s sessioned) ResumeUpload(ctx context.Context, id string) (blob.Upload, error) {
	ss, err := session.Resume[string](ctx, s.sessions, id)
	if err != nil {
		return nil, err //nolint:wrapcheck // test fake
	}
	in, err := s.fake.ResumeUpload(ctx, ss.Data)
	if err != nil {
		return nil, err
	}
	return &sessionedUpload{in: in, ss: ss}, nil
}

type sessionedUpload struct {
	in blob.Upload
	ss *session.Session[string]
}

func (u *sessionedUpload) ID() string  { return u.ss.ID }
func (u *sessionedUpload) Size() int64 { return u.in.Size() }

func (u *sessionedUpload) Append(ctx context.Context, r io.Reader) (int64, error) {
	if err := u.ss.Live(ctx); err != nil {
		return 0, err //nolint:wrapcheck // test fake
	}
	n, err := u.in.Append(ctx, r)
	u.ss.Size = u.in.Size()
	return n, errors.Join(err, u.ss.Save(ctx))
}

func (u *sessionedUpload) Commit(ctx context.Context, want blob.Digests) (blob.Info, error) {
	if err := u.ss.Live(ctx); err != nil {
		return blob.Info{}, err //nolint:wrapcheck // test fake
	}
	info, err := u.in.Commit(ctx, want)
	if err != nil {
		return blob.Info{}, err //nolint:wrapcheck // test fake
	}
	return info, u.ss.Forget(ctx) //nolint:wrapcheck // test fake
}

func (u *sessionedUpload) Abort(ctx context.Context) error {
	return errors.Join(u.in.Abort(ctx), u.ss.Forget(ctx))
}

// sessionedFakes is fakes(n, true) with every member keeping its sessions in
// MemberSessions, as the server builds an s3, gcs or azure member.
func sessionedFakes(n int) ([]*fake, []mirror.Member) {
	fs, ms := fakes(n, false)
	for i := range ms {
		ms[i].Store = sessionedPresigner{sessioned{fake: fs[i], sessions: mirror.MemberSessions()}}
	}
	return fs, ms
}

// sessionedPresigner signs like presigner, so the contract's signing checks
// pass through a sessioned member.
type sessionedPresigner struct{ sessioned }

func (p sessionedPresigner) Signs(via blob.Via) bool { return via == blob.ViaStorage }

func (p sessionedPresigner) SignURL(ctx context.Context, sha string, o blob.SignOptions) (string, error) {
	return presigner{p.fake}.SignURL(ctx, sha, o)
}

// TestUnitContractWithMemberSessions runs the blob contract, resumes
// included, over members whose sessions the mirror keeps in its own durable
// session: a resume, which builds a new upload handle, finds each member's
// session only in the mirror's saved record.
func TestUnitContractWithMemberSessions(t *testing.T) {
	blobtest.Run(t, func(t *testing.T) blob.Store {
		_, ms := sessionedFakes(3)
		s, _ := newMirror(t, ms, func(o *mirror.Options) {
			o.Sessions = session.InUploads(newTestDB().Uploads(), "mirror:test")
		})
		return s
	}, contractOptions)
}

// TestUnitMemberSessionsLiveInTheMirrorSession: the uploads table holds the
// mirror's session alone, with each active member's session inside it, and
// a resumed upload continues on every member.
func TestUnitMemberSessionsLiveInTheMirrorSession(t *testing.T) {
	ctx := context.Background()
	db := newTestDB()
	_, ms := sessionedFakes(2)
	s, _ := newMirror(t, ms, func(o *mirror.Options) {
		o.Sessions = session.InUploads(db.Uploads(), "mirror:test")
		o.WriteQuorum = 2
	})
	body := blobtest.Content(3, 3*testChunk+17)
	u, err := s.BeginUpload(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := u.Append(ctx, bytes.NewReader(body[:testChunk+5])); err != nil {
		t.Fatal(err)
	}
	rows, err := db.Uploads().Stale(ctx, farFuture, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Backend != "mirror:test" {
		t.Fatalf("the uploads table should hold the mirror's session alone, got %+v", rows)
	}
	if got := bytes.Count(rows[0].State, []byte(`"session":`)); got != 2 {
		t.Fatalf("the mirror's session should hold both members' sessions, holds %d", got)
	}
	r, err := s.ResumeUpload(ctx, u.ID())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Append(ctx, bytes.NewReader(body[testChunk+5:])); err != nil {
		t.Fatal(err)
	}
	info, err := r.Commit(ctx, blob.Digests{})
	if err != nil {
		t.Fatal(err)
	}
	if info.Size != int64(len(body)) {
		t.Fatalf("committed %d bytes, want %d", info.Size, len(body))
	}
	if err := s.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	if rows, _ := db.Uploads().Stale(ctx, farFuture, 0); len(rows) != 0 {
		t.Fatalf("a committed upload left sessions behind: %+v", rows)
	}
}

// TestUnitMemberSessionsOutsideAnUpload: a member built with MemberSessions
// and used on its own has nowhere to keep a session.
func TestUnitMemberSessionsOutsideAnUpload(t *testing.T) {
	ctx := context.Background()
	st := mirror.MemberSessions()
	if err := st.Put(ctx, "id", nil, 0); !errors.Is(err, mirror.ErrNoUpload) {
		t.Fatalf("Put = %v, want ErrNoUpload", err)
	}
	if _, err := st.Get(ctx, "id"); !errors.Is(err, mirror.ErrNoUpload) {
		t.Fatalf("Get = %v, want ErrNoUpload", err)
	}
	if err := st.Delete(ctx, "id"); !errors.Is(err, mirror.ErrNoUpload) {
		t.Fatalf("Delete = %v, want ErrNoUpload", err)
	}
}

// TestUnitRepairCopiesToAMemberWithMemberSessions: a repair copy is an
// upload of its own on the member, so it has a place for the member's
// session although no mirror upload runs.
func TestUnitRepairCopiesToAMemberWithMemberSessions(t *testing.T) {
	ctx := context.Background()
	f, ms := sessionedFakes(2)
	r := &repairRig{f: f, db: newTestDB(), clk: newClock()}
	r.s = r.mirror(t, ms, nil)
	body := blobtest.Content(9, 2*testChunk+3)
	sha := putSettled(t, r.s, body).Digests.SHA256
	if err := f[1].Delete(ctx, sha); err != nil {
		t.Fatal(err)
	}
	r.setPending(t, sha, "m1")
	if rep := r.repair(t); rep.Copied != 1 || rep.Failed != 0 {
		t.Fatalf("report %+v", rep)
	}
	if !bytes.Equal(contents(t, f[1], sha), body) {
		t.Fatal("the repaired copy differs from the original")
	}
}
