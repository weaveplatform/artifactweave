package storetest

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	accapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/item"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/fs"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
)

// overlapWait is how long the first of two transfers keeps its transaction
// open for the second to show that it runs beside it. A store that keeps the
// two apart costs a test this long; one that does not ends the wait at once.
const overlapWait = 250 * time.Millisecond

// plannedStore stops a transfer between its plan and its transaction.
type plannedStore struct {
	item.Store
	planned func()
	begin   <-chan struct{}
}

func (s plannedStore) Tx(ctx context.Context, fn func(context.Context) error) error {
	s.planned()
	<-s.begin
	return s.Store.Tx(ctx, fn) //nolint:wrapcheck // the store's own error
}

// transferWorld is two local repositories of a composite store.
type transferWorld struct {
	t           *testing.T
	store       Store
	items       item.Service
	left, right repo.Config
}

func newTransferWorld(t *testing.T, s Store) transferWorld {
	t.Helper()
	w := transferWorld{t: t, store: s, items: item.Service{Store: s, Blobs: storekit.Get[*fs.Store](t)(fs.New(t.TempDir()))}}
	for key, c := range map[string]*repo.Config{"left": &w.left, "right": &w.right} {
		*c = *repo.Defaults(&repo.Config{Key: key, Class: repo.Local})
		storekit.Must(t, s.Repos().Create(t.Context(), *c))
	}
	return w
}

// put deploys a file and returns the SHA-256 of its content.
func (w transferWorld) put(c repo.Config, path, content string) string {
	w.t.Helper()
	it, err := w.items.Deploy(w.t.Context(), item.Deploy{Target: item.Target{Repo: c, Path: path}, Body: strings.NewReader(content)})
	storekit.Must(w.t, err)
	return it.Actual.SHA256
}

// holds fails unless the file at path of c has the content sha256, "" for
// no file.
func (w transferWorld) holds(c repo.Config, path, sha256 string) {
	w.t.Helper()
	it, err := w.store.Items().Get(w.t.Context(), c.Key, false, path)
	if err != nil && !errors.Is(err, kernel.ErrNotFound) {
		w.t.Fatal(err)
	}
	if it.Actual.SHA256 != sha256 {
		w.t.Errorf("%s/%s holds %q, want %q", c.Key, path, it.Actual.SHA256, sha256)
	}
}

// refs fails unless content is referenced want times.
func (w transferWorld) refs(what, sha256 string, want int64) {
	w.t.Helper()
	b, err := w.store.Blobs().Get(w.t.Context(), sha256)
	storekit.Must(w.t, err)
	if b.Refs != want {
		w.t.Errorf("%s has %d references, want %d", what, b.Refs, want)
	}
}

// race runs both transfers at once: each is planned before either writes,
// and the second asks for its transaction while the first, which has read
// its target, still holds its own.
func (w transferWorld) race(first, second item.Transfer) (firstErr, secondErr error) {
	w.t.Helper()
	inside, beside := make(chan struct{}), make(chan struct{})
	var overlapped bool
	first.To.CheckCurrent = observed(first.To.CheckCurrent, sync.OnceFunc(func() {
		close(inside)
		select {
		case <-beside:
			overlapped = true
		case <-time.After(overlapWait):
		}
	}))
	second.To.CheckCurrent = observed(second.To.CheckCurrent, sync.OnceFunc(func() { close(beside) }))

	var running, planned sync.WaitGroup
	planned.Add(2)
	plans, begin := make(chan struct{}), make(chan struct{})
	start := func(transfer item.Transfer, begin <-chan struct{}, err *error) {
		running.Go(func() {
			ready := sync.OnceFunc(planned.Done)
			// A transfer that ends before its transaction must not leave
			// the other waiting for it.
			defer ready()
			svc := w.items
			svc.Store = plannedStore{Store: w.store, planned: ready, begin: begin}
			_, *err = svc.Transfer(w.t.Context(), transfer)
		})
	}
	start(first, plans, &firstErr)
	start(second, begin, &secondErr)
	planned.Wait()
	close(plans)
	select {
	case <-inside:
	case <-time.After(time.Minute):
		w.t.Error("the first transfer did not reach its target")
	}
	close(begin)
	running.Wait()
	if overlapped {
		w.t.Error("the second transfer read its target while the first was still writing")
	}
	return firstErr, secondErr
}

type currentCheck = func(ctx context.Context, path string, folder bool, want accapi.Actions) error

// observed is check, which may be nil, after seen.
func observed(check currentCheck, seen func()) currentCheck {
	return func(ctx context.Context, path string, folder bool, want accapi.Actions) error {
		seen()
		if check == nil {
			return nil
		}
		return check(ctx, path, folder, want)
	}
}

// testTransfersToOneTarget proves that of two copies to one path the second
// finds what the first put there: it needs Delete on it, and releases it.
// Nothing but the composite store's root transactions keeps the two apart
// here, which is what the item service relies on when it reads a target
// without a lock of its own.
func testTransfersToOneTarget(t *testing.T, newStore Factory) {
	always := func(string) bool { return true }
	for _, present := range []bool{false, true} {
		for _, may := range []bool{true, false} {
			t.Run(fmt.Sprintf("target present=%v, second may delete=%v", present, may), func(t *testing.T) {
				w := newTransferWorld(t, newStore(t))
				one, two := w.put(w.left, "one.bin", "first"), w.put(w.left, "two.bin", "second")
				var old string
				if present {
					old = w.put(w.right, "a/shared.bin", "old")
				}
				to := item.Target{Repo: w.right, Path: "a/shared.bin"}
				asked := false
				toSecond := to
				toSecond.CheckCurrent = func(_ context.Context, _ string, _ bool, want accapi.Actions) error {
					if !want.Has(accapi.ActionDelete) {
						return nil
					}
					asked = true
					if !may {
						return item.ErrPermissionDenied
					}
					return nil
				}
				firstErr, secondErr := w.race(
					item.Transfer{From: item.Target{Repo: w.left, Path: "one.bin"}, To: to, CanOverwritePath: always},
					item.Transfer{From: item.Target{Repo: w.left, Path: "two.bin"}, To: toSecond, CanOverwritePath: always},
				)
				storekit.Must(t, firstErr)
				if !asked {
					t.Error("the second copy replaced the first's file without asking for Delete")
				}
				landed, refsOne, refsTwo := two, int64(1), int64(2)
				if may {
					storekit.Must(t, secondErr)
				} else {
					storekit.WantErr(t, secondErr, item.ErrPermissionDenied)
					landed, refsOne, refsTwo = one, 2, 1
				}
				w.holds(w.right, "a/shared.bin", landed)
				w.refs("the first content", one, refsOne)
				w.refs("the second content", two, refsTwo)
				if present {
					w.refs("the replaced content", old, 0)
				}
			})
		}
	}
}

// testTransfersCrossed proves that two moves between the same repositories
// in opposite directions both finish.
func testTransfersCrossed(t *testing.T, s Store) {
	w := newTransferWorld(t, s)
	x, y := w.put(w.left, "a/x.bin", "x"), w.put(w.right, "a/y.bin", "y")
	move := func(from, to repo.Config, path string) item.Transfer {
		return item.Transfer{
			From: item.Target{Repo: from, Path: path}, To: item.Target{Repo: to, Path: path},
			Move: true, CanOverwritePath: func(string) bool { return true },
		}
	}
	firstErr, secondErr := w.race(move(w.left, w.right, "a/x.bin"), move(w.right, w.left, "a/y.bin"))
	storekit.Must(t, firstErr)
	storekit.Must(t, secondErr)
	w.holds(w.left, "a/x.bin", "")
	w.holds(w.right, "a/x.bin", x)
	w.holds(w.left, "a/y.bin", y)
	w.holds(w.right, "a/y.bin", "")
	w.refs("the file moved right", x, 1)
	w.refs("the file moved left", y, 1)
}
