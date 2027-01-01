package terraformstate_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/terraformstate"
	tfbe "github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/terraformbackend"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
	"github.com/weaveplatform/artifactweave/internal/platform/crypt"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
)

// openingBlobs runs opened before each content it opens, which puts a write
// between a run's listing of the states and its change of one.
type openingBlobs struct {
	blob.Store
	opened func()
}

//nolint:wrapcheck // test double
func (b openingBlobs) Open(ctx context.Context, sha string) (io.ReadSeekCloser, blob.Info, error) {
	b.opened()
	return b.Store.Open(ctx, sha)
}

// whileConverting has w's services call fn when they open a state, the first
// times times. The service returned is the one from before, which calls
// nothing.
func (w *world) whileConverting(times int, fn func()) *terraformstate.Service {
	before := w.svc
	w.blobs = openingBlobs{w.blobs, func() {
		if times > 0 {
			times--
			fn()
		}
	}}
	w.useKeys(w.keys)
	return before
}

// writeBy writes a state of serial to workspace app of c through svc.
func (w *world) writeBy(svc *terraformstate.Service, c repo.Config, serial int64) terraformstate.State {
	w.t.Helper()
	w.tick()
	body := state(serial, "lin-app")
	st, err := svc.WriteState(w.ctx, c, "app", terraformstate.StateWrite{
		Body: bytes.NewReader(body), MD5: tfbe.MD5(body), Serial: serial, By: "alice",
	})
	if err != nil {
		w.t.Fatal(err)
	}
	return st
}

// form fails unless the earlier state ms and the current one of workspace app
// are both stored sealed, or both plain, and read as serials 1 and 2.
func (w *world) form(c repo.Config, ms, latest int64, sealed bool) {
	w.t.Helper()
	for _, p := range []string{tfbe.StatePath("app", ms), tfbe.LatestPath("app")} {
		if got := crypt.IsSealed(w.stored(c, p)); got != sealed {
			w.t.Errorf("%s: sealed = %v, want %v", p, got, sealed)
		}
	}
	for ms, serial := range map[int64]int64{ms: 1, latest: 2} {
		if plain, _, err := w.svc.ReadState(w.ctx, c, "app", ms); err != nil ||
			!bytes.Equal(plain, state(serial, "lin-app")) {
			w.t.Errorf("ReadState(%d) = %q, %v", ms, plain, err)
		}
	}
}

// A state write during a conversion or a reseal moves the current state to a
// name the run has not listed. The run finds it there, so what it reports as
// done is done.
func TestUnitConversionsFollowAStateThatMoves(t *testing.T) {
	t.Run("encrypt", func(t *testing.T) {
		eachStore(t, func(t *testing.T, w *world) {
			w.workspace(w.c, "app")
			first := w.mustWrite(w.off(w.c), "app", 1)
			if err := w.st.Repos().Update(w.ctx, w.c); err != nil {
				t.Fatal(err)
			}
			var svc *terraformstate.Service
			var second terraformstate.State
			svc = w.whileConverting(1, func() { second = w.writeBy(svc, w.c, 2) })
			rep, err := w.svc.Encrypt(w.ctx, w.c)
			if err != nil || rep.Encrypted != 1 || len(rep.Failed) != 0 {
				t.Fatalf("Encrypt = %+v, %v", rep, err)
			}
			w.form(w.c, first.Ms, second.Ms, true)
		})
	})
	t.Run("decrypt", func(t *testing.T) {
		eachStore(t, func(t *testing.T, w *world) {
			w.workspace(w.c, "app")
			first := w.mustWrite(w.c, "app", 1)
			off := w.off(w.c)
			var svc *terraformstate.Service
			var second terraformstate.State
			svc = w.whileConverting(1, func() { second = w.writeBy(svc, off, 2) })
			rep, err := w.svc.Decrypt(w.ctx, off)
			if err != nil || rep.Decrypted != 1 || len(rep.Failed) != 0 {
				t.Fatalf("Decrypt = %+v, %v", rep, err)
			}
			w.form(off, first.Ms, second.Ms, false)
		})
	})
	t.Run("reseal", func(t *testing.T) {
		eachStore(t, func(t *testing.T, w *world) {
			w.workspace(w.c, "app")
			first := w.mustWrite(w.c, "app", 1)
			w.useKeys(keyring(t, masterKey(1, 'a'), masterKey(2, 'b')))
			var svc *terraformstate.Service
			var second terraformstate.State
			svc = w.whileConverting(1, func() { second = w.writeBy(svc, w.c, 2) })
			rep, err := w.svc.Reseal(w.ctx)
			if err != nil || rep.Resealed != 1 || len(rep.Unreadable) != 0 {
				t.Fatalf("Reseal = %+v, %v", rep, err)
			}
			w.form(w.c, first.Ms, second.Ms, true)
			for _, p := range []string{tfbe.StatePath("app", first.Ms), tfbe.LatestPath("app")} {
				if v, err := crypt.Version(w.stored(w.c, p)); err != nil || v != 2 {
					t.Errorf("%s is sealed under version %d, %v", p, v, err)
				}
			}
		})
	})
}

// A repository whose states change during every pass is left over, and never
// reported as done.
func TestUnitConversionsGiveUpOnBusyStates(t *testing.T) {
	const every = 1 << 20
	t.Run("encrypt", func(t *testing.T) {
		w := newWorld(t, memStore())
		w.workspace(w.c, "app")
		off := w.off(w.c)
		w.mustWrite(off, "app", 1)
		if err := w.st.Repos().Update(w.ctx, w.c); err != nil {
			t.Fatal(err)
		}
		serial := int64(1)
		var svc *terraformstate.Service
		svc = w.whileConverting(every, func() { serial++; w.writeBy(svc, off, serial) })
		rep, err := w.svc.Encrypt(w.ctx, w.c)
		if err != nil || len(rep.Failed) != 1 || !strings.Contains(rep.Failed[0], "changed during every pass") {
			t.Fatalf("Encrypt = %+v, %v", rep, err)
		}
	})
	t.Run("reseal", func(t *testing.T) {
		w := newWorld(t, memStore())
		w.workspace(w.c, "app")
		w.mustWrite(w.c, "app", 1)
		old := w.svc
		w.useKeys(keyring(t, masterKey(1, 'a'), masterKey(2, 'b')))
		serial := int64(1)
		w.whileConverting(every, func() { serial++; w.writeBy(old, w.c, serial) })
		if rep, err := w.svc.Reseal(w.ctx); err == nil || !strings.Contains(err.Error(), "changed during every pass") {
			t.Fatalf("Reseal = %+v, %v", rep, err)
		}
	})
}

// slowBody is a request body during whose reading something else happens.
type slowBody struct {
	io.Reader
	during func()
}

func (b *slowBody) Read(p []byte) (int, error) {
	if b.during != nil {
		b.during()
		b.during = nil
	}
	return b.Reader.Read(p) //nolint:wrapcheck // test double
}

// A state whose upload began before encryptStates changed is stored in the
// old form. When the conversion the change queued is over by then, the write
// queues another, so the state does not stay as it is.
func TestUnitStateWrittenAcrossASettingChange(t *testing.T) {
	for name, tc := range map[string]struct {
		kind   string
		sealed bool
	}{
		"turned on":  {tfbe.KindEncrypt, true},
		"turned off": {tfbe.KindDecrypt, false},
	} {
		t.Run(name, func(t *testing.T) {
			eachStore(t, func(t *testing.T, w *world) {
				w.workspace(w.c, "app")
				on, off := w.c, w.off(w.c)
				before, after := on, off
				if tc.sealed {
					before, after = off, on
				}
				if err := w.st.Repos().Update(w.ctx, before); err != nil {
					t.Fatal(err)
				}
				q, err := work.New(w.st.(work.Store), work.Options{Now: func() time.Time { return w.now }})
				if err != nil {
					t.Fatal(err)
				}
				if err := w.svc.RegisterWork(q); err != nil {
					t.Fatal(err)
				}
				run := func() {
					t.Helper()
					if _, err := q.RunDue(w.ctx, tc.kind); err != nil {
						t.Fatal(err)
					}
					if it, err := w.st.WorkQueue().Get(w.ctx, tc.kind, tfKey); !errors.Is(err, kernel.ErrNotFound) {
						t.Fatalf("the work is still queued: %+v, %v", it, err)
					}
				}
				body := state(1, "lin-app")
				if _, err := w.svc.WriteState(w.ctx, before, "app", terraformstate.StateWrite{
					Body: &slowBody{bytes.NewReader(body), func() {
						if err := w.st.Repos().Update(w.ctx, after); err != nil {
							t.Fatal(err)
						}
						if err := q.Enqueue(w.ctx, tc.kind, tfKey, nil); err != nil {
							t.Fatal(err)
						}
						run()
					}},
					MD5: tfbe.MD5(body), Serial: 1, By: "alice",
				}); err != nil {
					t.Fatal(err)
				}
				if it, err := w.st.WorkQueue().Get(w.ctx, tc.kind, tfKey); err != nil || it.State != work.WorkPending {
					t.Fatalf("after the write the work item = %+v, %v", it, err)
				}
				run()
				if got := crypt.IsSealed(w.stored(after, tfbe.LatestPath("app"))); got != tc.sealed {
					t.Errorf("sealed = %v, want %v", got, tc.sealed)
				}
			})
		})
	}
}
