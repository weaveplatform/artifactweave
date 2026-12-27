package federated_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/federation/core/federated"
	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
)

// adoption is instance A holding "fed" with members B and C, a change of
// its own queued to both and delivered to neither.
type adoption struct {
	s     store
	ms    federated.Membership
	repos *repositories
	rem   *remote
	rcv   federated.Receiver
	send  federated.Sender
}

func newAdoption(t *testing.T) adoption {
	t.Helper()
	s := newStore(t)
	ms := membership(s)
	c := fed("fed", bBase+"/fedb", cBase+"/fedc")
	c.Description = "from a"
	if err := ms.Admit(t.Context(), &c); err != nil {
		t.Fatal(err)
	}
	if err := ms.Reconcile(t.Context(), c, true); err != nil {
		t.Fatal(err)
	}
	repos, rem := newRepositories(c), &remote{}
	return adoption{
		s: s, ms: ms, repos: repos, rem: rem,
		rcv:  federated.Receiver{Membership: ms, Repositories: repos},
		send: federated.Sender{Membership: ms, Repositories: repos, Remote: rem},
	}
}

// adopt applies the configuration B sends, as the peer API does. B's is a
// change made after the one A holds, so it arrives one counter above it.
func (a adoption) adopt(t *testing.T) {
	t.Helper()
	held, err := a.s.Federation().ConfigStamp(t.Context(), "fed")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.rcv.Apply(t.Context(), caller(model.UseFederatedRepo), "fed", sent(t, nil), held.Next("b"), false); err != nil {
		t.Fatal(err)
	}
	if got := a.repos.values["fed"].Description; got != "from b" {
		t.Fatalf("adopted description = %q", got)
	}
}

func (a adoption) lease(t *testing.T, key string) work.WorkItem {
	t.Helper()
	it, ok, err := a.s.WorkQueue().LeaseKey(t.Context(), federated.ConfigSyncKind, key,
		work.WorkLease{Holder: "test", Now: t0, Until: t0.Add(time.Minute)})
	if err != nil || !ok {
		t.Fatalf("lease %s: %v %v", key, ok, err)
	}
	return it
}

// TestUnitAdoptedConfigurationIsNotSentBack is the lost update behind the
// TestAccFederatedMonitoring failure: a member whose own change could not
// be delivered adopted another member's configuration, and its item, due
// again seconds later, sent that configuration back over a change the
// other member had made and acknowledged in between.
func TestUnitAdoptedConfigurationIsNotSentBack(t *testing.T) {
	a := newAdoption(t)
	ctx := t.Context()
	// c/fed is mid-run when the adoption lands; b/fed waits for its retry.
	running := a.lease(t, "c/fed")
	a.adopt(t)

	if err := a.send.Send(ctx, running); err != nil {
		t.Fatal(err)
	}
	waiting := a.lease(t, "b/fed")
	if err := a.send.Send(ctx, waiting); err != nil {
		t.Fatal(err)
	}
	if len(a.rem.sent) != 0 {
		t.Fatalf("an adopted configuration was sent on: %v, description %v", a.rem.sent, a.rem.cfg["description"])
	}
	// The run in flight is asked to run once more, so the mark outlives it
	// instead of being deleted with a run that began before the adoption.
	if it, err := a.s.WorkQueue().Get(ctx, federated.ConfigSyncKind, "c/fed"); err != nil || it.DirtySince.IsZero() {
		t.Fatalf("running item = %+v, %v", it, err)
	}

	// A change made here is this instance's to send again.
	c := a.repos.values["fed"]
	c.Description = "from a again"
	a.repos.values["fed"] = c
	if err := a.ms.Reconcile(ctx, c, true); err != nil {
		t.Fatal(err)
	}
	if err := a.send.Send(ctx, waiting); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(a.rem.sent, []string{"b fedb repo:fed"}) || a.rem.cfg["description"] != "from a again" {
		t.Fatalf("own change sent = %v, description %v", a.rem.sent, a.rem.cfg["description"])
	}
}

// A parked item is a member's refusal on record; adoption must not return
// it to the queue as a run that sends nothing.
func TestUnitAdoptionLeavesParkedConfigSyncParked(t *testing.T) {
	a := newAdoption(t)
	ctx := t.Context()
	it := a.lease(t, "b/fed")
	if err := a.s.WorkQueue().Fail(ctx, it.Kind, it.Key, it.Generation, work.WorkFailure{Park: true, Error: "refused", Now: t0}); err != nil {
		t.Fatal(err)
	}
	a.adopt(t)
	// A second adoption finds c/fed already marked and leaves it as it is.
	a.adopt(t)
	if got, err := a.s.WorkQueue().Get(ctx, federated.ConfigSyncKind, "b/fed"); err != nil || got.State != work.WorkParked || len(got.Payload) != 0 {
		t.Fatalf("parked item = %+v, %v", got, err)
	}
	if got, err := a.s.WorkQueue().Get(ctx, federated.ConfigSyncKind, "c/fed"); err != nil || got.State != work.WorkPending || len(got.Payload) == 0 {
		t.Fatalf("waiting item = %+v, %v", got, err)
	}
}

// unreadableQueue fails Get, and Enqueue when asked to.
type unreadableQueue struct {
	work.WorkQueue
	get, enqueue error
}

func (q unreadableQueue) Get(ctx context.Context, kind, key string) (work.WorkItem, error) {
	if q.get != nil {
		return work.WorkItem{}, q.get
	}
	return q.WorkQueue.Get(ctx, kind, key) //nolint:wrapcheck // a test double passes the store's error on
}

func (q unreadableQueue) Enqueue(ctx context.Context, kind, key string, payload []byte, now time.Time) error {
	if q.enqueue != nil {
		return q.enqueue
	}
	return q.WorkQueue.Enqueue(ctx, kind, key, payload, now) //nolint:wrapcheck // as Get
}

type queueStore struct {
	store
	queue work.WorkQueue
}

func (s queueStore) WorkQueue() work.WorkQueue { return s.queue }

func TestUnitAdoptionQueueFailures(t *testing.T) {
	for name, q := range map[string]unreadableQueue{
		"read":  {get: kernel.ErrStore},
		"write": {enqueue: kernel.ErrStore},
	} {
		t.Run(name, func(t *testing.T) {
			a := newAdoption(t)
			q.WorkQueue = a.s.WorkQueue()
			ms := a.ms
			ms.Store = queueStore{store: a.s, queue: q}
			if err := ms.Reconcile(t.Context(), a.repos.values["fed"], false); !errors.Is(err, kernel.ErrStore) {
				t.Fatalf("reconcile: %v", err)
			}
			if q.get == nil {
				return
			}
			send := federated.Sender{Membership: ms, Repositories: a.repos, Remote: a.rem}
			err := send.Send(t.Context(), work.WorkItem{Kind: federated.ConfigSyncKind, Key: "b/fed"})
			if !errors.Is(err, kernel.ErrStore) || len(a.rem.sent) != 0 {
				t.Fatalf("send: %v, sent %v", err, a.rem.sent)
			}
		})
	}
}
