package terraformstate_test

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/artifacts/core/terraformstate"
	tfbe "github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/terraformbackend"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/crypt"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
)

// Once encryptStates is turned on, Encrypt seals every plain state in
// place, as captured on JFrog 7.184.0: the same path, times and properties,
// and each state still reads. A second run finds nothing, and a run while
// encryptStates is off changes nothing.
func TestUnitEncryptSealsPlainStates(t *testing.T) {
	eachStore(t, func(t *testing.T, w *world) {
		w.workspace(w.c, "app")
		off := w.off(w.c)
		first := w.mustWrite(off, "app", 1)
		second := w.mustWrite(off, "app", 2)
		paths := []string{tfbe.LatestPath("app"), tfbe.StatePath("app", first.Ms)}

		if rep, err := w.svc.Encrypt(w.ctx, off); err != nil || rep.Encrypted != 0 || len(rep.Failed) != 0 {
			t.Fatalf("Encrypt while encryptStates is off = %+v, %v", rep, err)
		}
		for _, p := range paths {
			if crypt.IsSealed(w.stored(off, p)) {
				t.Fatalf("%s was sealed while encryptStates is off", p)
			}
		}

		if err := w.st.Repos().Update(w.ctx, w.c); err != nil {
			t.Fatal(err)
		}
		before := map[string]time.Time{}
		for _, p := range paths {
			it, err := w.st.Items().Get(w.ctx, tfKey, false, p)
			if err != nil {
				t.Fatal(err)
			}
			before[p] = it.Created
		}
		w.tick()
		rep, err := w.svc.Encrypt(w.ctx, w.c)
		if err != nil || rep.Encrypted != 2 || len(rep.Failed) != 0 {
			t.Fatalf("Encrypt = %+v, %v", rep, err)
		}
		for _, p := range paths {
			stored := w.stored(w.c, p)
			if !crypt.IsSealed(stored) {
				t.Errorf("%s holds %q after the encryption", p, stored)
			}
			it, err := w.st.Items().Get(w.ctx, tfKey, false, p)
			if err != nil {
				t.Fatal(err)
			}
			if it.Actual.SHA256 != tfbe.SHA256(stored) || it.Size != int64(len(stored)) || !it.Created.Equal(before[p]) {
				t.Errorf("%s is %+v", p, it)
			}
			if got := w.props(w.c, p); len(got[tfbe.PropCreator]) != 1 {
				t.Errorf("%s lost its properties: %v", p, got)
			}
		}
		for ms, want := range map[int64][]byte{first.Ms: state(1, "lin-app"), second.Ms: state(2, "lin-app")} {
			if plain, _, err := w.svc.ReadState(w.ctx, w.c, "app", ms); err != nil || !bytes.Equal(plain, want) {
				t.Errorf("ReadState(%d) = %q, %v", ms, plain, err)
			}
		}
		w.reindexed(w.c)
		if rep, err := w.svc.Encrypt(w.ctx, w.c); err != nil || rep.Encrypted != 0 {
			t.Fatalf("a second Encrypt = %+v, %v", rep, err)
		}
	})
}

// A state that cannot be sealed stays plain, is logged and named, and
// parks the queued work; the next state write asks for it again, and a run
// that can seal finishes it. Work for a repository whose encryptStates is
// off again owes nothing.
func TestUnitEncryptWorkLeavesWhatFailsPlain(t *testing.T) {
	w := newWorld(t, memStore())
	w.workspace(w.c, "app")
	off := w.off(w.c)
	first := w.mustWrite(off, "app", 1)
	latest := tfbe.LatestPath("app")
	now := func() time.Time { return w.now }
	log, logged := newRecorder()
	runWith := func(svc *terraformstate.Service) {
		t.Helper()
		q, err := work.New(w.st.(work.Store), work.Options{MaxAttempts: 1, Now: now})
		if err != nil {
			t.Fatal(err)
		}
		if err := svc.RegisterWork(q); err != nil {
			t.Fatal(err)
		}
		if _, err := q.RunDue(w.ctx, tfbe.KindEncrypt); err != nil {
			t.Fatal(err)
		}
	}
	enqueue := func() {
		t.Helper()
		if err := w.st.WorkQueue().Enqueue(w.ctx, tfbe.KindEncrypt, tfKey, nil, w.now); err != nil {
			t.Fatal(err)
		}
	}
	gone := func() {
		t.Helper()
		if _, err := w.st.WorkQueue().Get(w.ctx, tfbe.KindEncrypt, tfKey); !errors.Is(err, kernel.ErrNotFound) {
			t.Fatalf("the work is still queued: %v", err)
		}
	}

	enqueue()
	runWith(w.svc)
	gone()
	if got := w.stored(off, latest); !bytes.Equal(got, state(1, "lin-app")) {
		t.Fatalf("work for a repository with encryptStates off left %q", got)
	}

	if err := w.st.Repos().Update(w.ctx, w.c); err != nil {
		t.Fatal(err)
	}
	enqueue()
	runWith(&terraformstate.Service{Items: w.items, Now: now, Log: log})
	if got := w.stored(w.c, latest); !bytes.Equal(got, state(1, "lin-app")) {
		t.Fatalf("the state that could not be sealed holds %q", got)
	}
	it, err := w.st.WorkQueue().Get(w.ctx, tfbe.KindEncrypt, tfKey)
	if err != nil || it.State != work.WorkParked ||
		!strings.Contains(it.LastError, terraformstate.ErrUnencrypted.Error()) ||
		!strings.Contains(it.LastError, tfKey+"/"+latest) {
		t.Fatalf("the failed encryption's work item = %+v, %v", it, err)
	}
	if !strings.Contains(logged.String(), "terraform state left plain") {
		t.Fatalf("the log: %s", logged)
	}

	w.mustWrite(w.c, "app", 2)
	if it, err := w.st.WorkQueue().Get(w.ctx, tfbe.KindEncrypt, tfKey); err != nil || it.State != work.WorkPending {
		t.Fatalf("after a write the work item = %+v, %v", it, err)
	}
	runWith(w.svc)
	gone()
	if !crypt.IsSealed(w.stored(w.c, tfbe.StatePath("app", first.Ms))) {
		t.Fatal("the revived work left the earlier state plain")
	}
}
