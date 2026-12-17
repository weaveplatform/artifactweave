package terraformstate_test

import (
	"bytes"
	"errors"
	"log/slog"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/terraformstate"
	tfbe "github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/terraformbackend"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
)

// Each state file records who wrote it and its version's milliseconds, as
// 7.161.26's state view reads them (#2512); the move to the timestamped name
// keeps them, so each state names its own writer.
func TestUnitStateFilesRecordTheirWriting(t *testing.T) {
	eachStore(t, func(t *testing.T, w *world) {
		w.workspace(w.c, "app")
		first, err := w.write(w.c, "app", 1, "alice")
		if err != nil {
			t.Fatal(err)
		}
		second, err := w.write(w.c, "app", 2, "bob")
		if err != nil {
			t.Fatal(err)
		}
		for p, want := range map[string]model.Properties{
			tfbe.LatestPath("app"): {
				tfbe.PropCreator: {"bob"}, tfbe.PropCreated: {strconv.FormatInt(second.Ms, 10)},
			},
			tfbe.StatePath("app", first.Ms): {
				tfbe.PropCreator: {"alice"}, tfbe.PropCreated: {strconv.FormatInt(first.Ms, 10)},
			},
		} {
			if got := w.props(w.c, p); !reflect.DeepEqual(got, want) {
				t.Errorf("%s carries %v, want %v", p, got, want)
			}
		}
		if got := w.props(w.c, tfbe.RecordPath("app")); len(got) != 0 {
			t.Errorf("workspace.json carries %v", got)
		}
	})
}

// off is c as an update turning its encryptStates off stores it.
func (w *world) off(c repo.Config) repo.Config {
	w.t.Helper()
	c.EncryptStates = new(bool)
	if err := w.st.Repos().Update(w.ctx, c); err != nil {
		w.t.Fatal(err)
	}
	return c
}

// Once encryptStates is off, Decrypt stores every sealed state plain in
// place: the same path, times and properties, the plain bytes and their
// checksums, and the index follows (#2513). A second run finds nothing.
func TestUnitDecryptStoresSealedStatesPlain(t *testing.T) {
	eachStore(t, func(t *testing.T, w *world) {
		w.workspace(w.c, "app")
		w.workspace(w.c, "web")
		first := w.mustWrite(w.c, "app", 1)
		second := w.mustWrite(w.c, "app", 2)
		web := w.mustWrite(w.c, "web", 1)
		before := map[string]model.Item{}
		for _, p := range []string{
			tfbe.LatestPath("app"), tfbe.StatePath("app", first.Ms), tfbe.LatestPath("web"),
		} {
			it, err := w.st.Items().Get(w.ctx, tfKey, false, p)
			if err != nil {
				t.Fatal(err)
			}
			before[p] = it
		}
		c := w.off(w.c)
		w.tick()
		rep, err := w.svc.Decrypt(w.ctx, c)
		if err != nil || rep.Decrypted != 3 || len(rep.Failed) != 0 {
			t.Fatalf("Decrypt = %+v, %v", rep, err)
		}
		for p, want := range map[string][]byte{
			tfbe.LatestPath("app"):          state(2, "lin-app"),
			tfbe.StatePath("app", first.Ms): state(1, "lin-app"),
			tfbe.LatestPath("web"):          state(1, "lin-web"),
		} {
			if got := w.stored(c, p); !bytes.Equal(got, want) {
				t.Errorf("%s holds %q after the decryption", p, got)
			}
			it, err := w.st.Items().Get(w.ctx, tfKey, false, p)
			if err != nil {
				t.Fatal(err)
			}
			was := before[p]
			if it.Actual.SHA256 != tfbe.SHA256(want) || it.Size != int64(len(want)) ||
				!it.Created.Equal(was.Created) || it.CreatedBy != was.CreatedBy {
				t.Errorf("%s is %+v, was %+v", p, it, was)
			}
			if got := w.props(c, p); len(got[tfbe.PropCreator]) != 1 {
				t.Errorf("%s lost its properties: %v", p, got)
			}
		}
		for ws, ms := range map[string]int64{"app": second.Ms, "web": web.Ms} {
			st, err := w.svc.CurrentState(w.ctx, c, ws)
			if err != nil || st.Ms != ms || st.Meta.Sealed || st.Meta.Unreadable {
				t.Fatalf("the current state of %s = %+v, %v", ws, st, err)
			}
		}
		w.reindexed(c)
		if rep, err := w.svc.Decrypt(w.ctx, c); err != nil || rep.Decrypted != 0 {
			t.Fatalf("a second Decrypt = %+v, %v", rep, err)
		}
	})
}

// newRecorder is a logger and what it logs.
func newRecorder() (*slog.Logger, *bytes.Buffer) {
	var buf bytes.Buffer
	return slog.New(slog.NewTextHandler(&buf, nil)), &buf
}

// A state that does not open stays sealed, is logged and named, and the
// rest are decrypted; the queued work then fails, so the queue retries it,
// and parks it once its attempts run out. The next state write asks for it
// again, and a run that can open the state finishes the work.
func TestUnitDecryptWorkLeavesWhatFailsSealed(t *testing.T) {
	w := newWorld(t, memStore())
	w.workspace(w.c, "app")
	w.workspace(w.c, "web")
	w.mustWrite(w.c, "app", 1)
	other := keyring(t, masterKey(1, 'z'))
	keys := w.keys
	w.useKeys(other)
	web := w.mustWrite(w.c, "web", 1)
	sealedWeb := w.stored(w.c, tfbe.LatestPath("web"))
	w.useKeys(keys)
	c := w.off(w.c)

	log, logged := newRecorder()
	svc := &terraformstate.Service{Items: w.items, Keys: keys, Now: func() time.Time { return w.now }, Log: log}
	q, err := work.New(w.st.(work.Store), work.Options{MaxAttempts: 1, Now: func() time.Time { return w.now }})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.RegisterWork(q); err != nil {
		t.Fatal(err)
	}
	if err := w.st.WorkQueue().Enqueue(w.ctx, tfbe.KindDecrypt, tfKey, nil, w.now); err != nil {
		t.Fatal(err)
	}
	if _, err := q.RunDue(w.ctx, tfbe.KindDecrypt); err != nil {
		t.Fatal(err)
	}
	if got := w.stored(c, tfbe.LatestPath("app")); !bytes.Equal(got, state(1, "lin-app")) {
		t.Fatalf("the state that opens holds %q", got)
	}
	if got := w.stored(c, tfbe.LatestPath("web")); !bytes.Equal(got, sealedWeb) {
		t.Fatalf("the state that does not open changed: %q", got)
	}
	it, err := w.st.WorkQueue().Get(w.ctx, tfbe.KindDecrypt, tfKey)
	if err != nil || it.State != work.WorkParked ||
		!strings.Contains(it.LastError, "tf-local/"+tfbe.LatestPath("web")) ||
		!strings.Contains(it.LastError, "states left sealed") {
		t.Fatalf("the failed decryption's work item = %+v, %v", it, err)
	}
	if !strings.Contains(logged.String(), "terraform state left sealed") ||
		!strings.Contains(logged.String(), "path="+tfbe.LatestPath("web")) {
		t.Fatalf("the log: %s", logged)
	}
	// A state that stays sealed stays readable under the key that sealed it.
	if plain, _, err := (&terraformstate.Service{Items: w.items, Keys: other}).
		ReadState(w.ctx, c, "web", web.Ms); err != nil || !bytes.Equal(plain, state(1, "lin-web")) {
		t.Fatalf("the sealed state under its own key: %q, %v", plain, err)
	}

	// The next write to the repository revives the parked work.
	w.mustWrite(c, "app", 2)
	if it, err := w.st.WorkQueue().Get(w.ctx, tfbe.KindDecrypt, tfKey); err != nil ||
		it.State != work.WorkPending || it.Attempts != 0 {
		t.Fatalf("after a write the work item = %+v, %v", it, err)
	}
	fixed := &terraformstate.Service{Items: w.items, Keys: other}
	q2, err := work.New(w.st.(work.Store), work.Options{Now: func() time.Time { return w.now }})
	if err != nil {
		t.Fatal(err)
	}
	if err := fixed.RegisterWork(q2); err != nil {
		t.Fatal(err)
	}
	if _, err := q2.RunDue(w.ctx, tfbe.KindDecrypt); err != nil {
		t.Fatal(err)
	}
	if got := w.stored(c, tfbe.LatestPath("web")); !bytes.Equal(got, state(1, "lin-web")) {
		t.Fatalf("the revived run left %q", got)
	}
	if _, err := w.st.WorkQueue().Get(w.ctx, tfbe.KindDecrypt, tfKey); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("the finished work is still queued: %v", err)
	}
	if err := fixed.RegisterWork(q2); err == nil {
		t.Fatal("a second registration was accepted")
	}
}

// The queued work owes nothing for a repository that is gone, is no
// Terraform backend one, or has encryptStates on again; a write while it
// waits or after it is done does not queue it; and Decrypt stops once
// encryptStates is on.
func TestUnitDecryptWorkOwesNothingWhenNotOff(t *testing.T) {
	w := newWorld(t, memStore())
	w.workspace(w.c, "app")
	w.mustWrite(w.c, "app", 1)
	sealed := w.stored(w.c, tfbe.LatestPath("app"))
	q, err := work.New(w.st.(work.Store), work.Options{Now: func() time.Time { return w.now }})
	if err != nil {
		t.Fatal(err)
	}
	if err := w.svc.RegisterWork(q); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"gone", "libs-local", tfKey} {
		if err := w.st.WorkQueue().Enqueue(w.ctx, tfbe.KindDecrypt, key, nil, w.now); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := q.RunDue(w.ctx, tfbe.KindDecrypt); err != nil || n != 3 {
		t.Fatalf("RunDue = %d, %v", n, err)
	}
	if got := w.stored(w.c, tfbe.LatestPath("app")); !bytes.Equal(got, sealed) {
		t.Fatal("work for a repository with encryptStates on decrypted its state")
	}
	for _, key := range []string{"gone", "libs-local", tfKey} {
		if _, err := w.st.WorkQueue().Get(w.ctx, tfbe.KindDecrypt, key); !errors.Is(err, kernel.ErrNotFound) {
			t.Fatalf("work for %s is still queued: %v", key, err)
		}
	}
	// Decrypt given a configuration that is off, while the stored one is
	// on again, changes nothing.
	off := w.c
	off.EncryptStates = new(bool)
	if rep, err := w.svc.Decrypt(w.ctx, off); err != nil || rep.Decrypted != 0 {
		t.Fatalf("Decrypt while encryptStates is on = %+v, %v", rep, err)
	}
	// A plain write with no decryption parked queues none.
	c := w.off(w.c)
	w.mustWrite(c, "app", 2)
	if _, err := w.st.WorkQueue().Get(w.ctx, tfbe.KindDecrypt, tfKey); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("a plain write queued a decryption: %v", err)
	}
	due := w.now.Add(time.Hour)
	if err := w.st.WorkQueue().Enqueue(w.ctx, tfbe.KindDecrypt, tfKey, nil, due); err != nil {
		t.Fatal(err)
	}
	w.mustWrite(c, "app", 3)
	if it, err := w.st.WorkQueue().Get(w.ctx, tfbe.KindDecrypt, tfKey); err != nil ||
		!it.NotBefore.Equal(due) {
		t.Fatalf("a write moved pending work: %+v, %v", it, err)
	}
}

// A decryption that leaves more states sealed than its error names counts
// the rest.
func TestUnitDecryptWorkNamesTenFailures(t *testing.T) {
	w := newWorld(t, memStore())
	keys := w.keys
	w.useKeys(keyring(t, masterKey(1, 'z')))
	for i := range 12 {
		name := "ws" + strconv.Itoa(i)
		w.workspace(w.c, name)
		w.mustWrite(w.c, name, 1)
	}
	w.useKeys(keys)
	w.off(w.c)
	q, err := work.New(w.st.(work.Store), work.Options{Now: func() time.Time { return w.now }})
	if err != nil {
		t.Fatal(err)
	}
	if err := w.svc.RegisterWork(q); err != nil {
		t.Fatal(err)
	}
	if err := w.st.WorkQueue().Enqueue(w.ctx, tfbe.KindDecrypt, tfKey, nil, w.now); err != nil {
		t.Fatal(err)
	}
	if _, err := q.RunDue(w.ctx, tfbe.KindDecrypt); err != nil {
		t.Fatal(err)
	}
	it, err := w.st.WorkQueue().Get(w.ctx, tfbe.KindDecrypt, tfKey)
	if err != nil || !strings.HasSuffix(it.LastError, "; and 2 more") ||
		strings.Count(it.LastError, "/state.latest.json:") != 10 {
		t.Fatalf("the work item = %+v, %v", it, err)
	}
}
