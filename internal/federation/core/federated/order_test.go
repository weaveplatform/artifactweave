package federated_test

import (
	"context"
	"errors"
	"maps"
	"slices"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/federation/core/federated"
	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/internal/federation/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/instance"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
)

// These tests hold the order of a federated repository's configurations
// (#2711, decision 0022 "Configuration order"). They start from adoption:
// instance A holding "fed" with members B and C under its own first change.

func stamp(counter int64, origin string) model.ConfigStamp {
	return model.ConfigStamp{Counter: counter, Origin: origin}
}

// described is the configuration B sends with description d.
func described(t *testing.T, d string) map[string]any {
	t.Helper()
	return sent(t, func(m map[string]any) { m["description"] = d })
}

// deliver applies B's configuration described d under s, and returns the
// stamp A answers.
func (a adoption) deliver(t *testing.T, d string, s model.ConfigStamp, forced bool) model.ConfigStamp {
	t.Helper()
	held, err := a.rcv.Apply(t.Context(), caller(model.UseFederatedRepo), "fed", described(t, d), s, forced)
	if err != nil {
		t.Fatalf("deliver %q under %+v: %v", d, s, err)
	}
	return held
}

func (a adoption) held(t *testing.T) model.ConfigStamp {
	t.Helper()
	s, err := a.s.Federation().ConfigStamp(t.Context(), "fed")
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func (a adoption) self(t *testing.T) string {
	t.Helper()
	id, err := instance.EnsureID(t.Context(), a.s)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// holds fails unless A holds the configuration described d under s.
func (a adoption) holds(t *testing.T, d string, s model.ConfigStamp) {
	t.Helper()
	if got, held := a.repos.values["fed"].Description, a.held(t); got != d || held != s {
		t.Fatalf("holds %q under %+v, want %q under %+v", got, held, d, s)
	}
}

func (a adoption) item(t *testing.T, key string) work.WorkItem {
	t.Helper()
	it, err := a.s.WorkQueue().Get(t.Context(), federated.ConfigSyncKind, key)
	if err != nil {
		t.Fatalf("configSync item %s: %v", key, err)
	}
	return it
}

// TestUnitReceiverKeepsTheNewerConfiguration is the comparison: a
// configuration replaces the one held only when its stamp is newer. Without
// the comparison every row below stores what it delivers, which is the lost
// update of #2711.
func TestUnitReceiverKeepsTheNewerConfiguration(t *testing.T) {
	for _, tc := range []struct {
		name   string
		stamp  model.ConfigStamp
		stored bool
	}{
		{"a lower counter", stamp(4, "z"), false},
		{"the same counter from an origin that sorts lower", stamp(5, "a"), false},
		{"the stamp held, with another configuration", stamp(5, "m"), false},
		{"no stamp", model.ConfigStamp{}, false},
		{"the same counter from an origin that sorts higher", stamp(5, "n"), true},
		{"a higher counter", stamp(6, "a"), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newAdoption(t)
			a.deliver(t, "held", stamp(5, "m"), false)
			a.holds(t, "held", stamp(5, "m"))
			if answered := a.deliver(t, "delivered", tc.stamp, false); answered != (model.ConfigStamp{}) {
				t.Fatalf("an unforced delivery was answered %+v", answered)
			}
			if tc.stored {
				a.holds(t, "delivered", tc.stamp)
			} else {
				a.holds(t, "held", stamp(5, "m"))
			}
		})
	}
}

// Two members that change the configuration without hearing of each other
// leave every member holding the same one, whichever arrives first.
func TestUnitConfigurationsConvergeInEitherOrder(t *testing.T) {
	type change struct {
		description string
		stamp       model.ConfigStamp
	}
	for _, tc := range []struct {
		name string
		x, y change
		wins string
	}{
		{"the same counter", change{"by b", stamp(2, "b")}, change{"by c", stamp(2, "c")}, "by c"},
		{"one member changed twice", change{"by b twice", stamp(3, "b")}, change{"by c", stamp(2, "c")}, "by b twice"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var ends []model.ConfigStamp
			for _, order := range [][]change{{tc.x, tc.y}, {tc.y, tc.x}} {
				a := newAdoption(t)
				for _, c := range order {
					a.deliver(t, c.description, c.stamp, false)
				}
				if got := a.repos.values["fed"].Description; got != tc.wins {
					t.Fatalf("delivered %q then %q: holds %q, want %q", order[0].description, order[1].description, got, tc.wins)
				}
				ends = append(ends, a.held(t))
			}
			if ends[0] != ends[1] {
				t.Fatalf("the two orders end on different stamps: %+v", ends)
			}
		})
	}
}

// A member that sends no stamp (one on a version before stamps) never
// replaces a stamped configuration, and is stored where nothing is stamped,
// where two such members settle by arrival as they always did.
func TestUnitUnstampedConfiguration(t *testing.T) {
	s := newStore(t)
	repos := newRepositories()
	rcv := federated.Receiver{Membership: membership(s), Repositories: repos}
	put := func(d string, st model.ConfigStamp) {
		t.Helper()
		if _, err := rcv.Apply(t.Context(), caller(model.UseFederatedRepo), "fed", described(t, d), st, false); err != nil {
			t.Fatalf("%q under %+v: %v", d, st, err)
		}
	}
	holds := func(d string, want model.ConfigStamp) {
		t.Helper()
		held, err := s.Federation().ConfigStamp(t.Context(), "fed")
		if got := repos.values["fed"].Description; err != nil || got != d || held != want {
			t.Fatalf("holds %q under %+v (%v), want %q under %+v", got, held, err, d, want)
		}
	}
	var none model.ConfigStamp
	put("created unstamped", none)
	holds("created unstamped", none)
	put("replaced unstamped", none)
	holds("replaced unstamped", none)
	put("stamped", stamp(1, "b"))
	holds("stamped", stamp(1, "b"))
	put("unstamped again", none)
	holds("stamped", stamp(1, "b"))

	// A repository deleted here leaves its stamp, and there is then no
	// configuration for it to protect: whatever arrives creates the
	// repository under the stamp it came with, a lower one or none.
	for _, st := range []model.ConfigStamp{none, stamp(3, "b")} {
		s, repos := newStore(t), newRepositories()
		if ok, err := s.Federation().ReplaceConfigStamp(t.Context(), "fed", none, stamp(7, "x")); err != nil || !ok {
			t.Fatal(ok, err)
		}
		rcv := federated.Receiver{Membership: membership(s), Repositories: repos}
		if _, err := rcv.Apply(t.Context(), caller(model.UseFederatedRepo), "fed", described(t, "created"), st, false); err != nil {
			t.Fatal(err)
		}
		held, err := s.Federation().ConfigStamp(t.Context(), "fed")
		if got := repos.values["fed"].Description; err != nil || got != "created" || held != st {
			t.Fatalf("created under %+v: holds %q under %+v (%v)", st, got, held, err)
		}
	}
}

func TestUnitReceiverRefusesAMalformedStamp(t *testing.T) {
	a := newAdoption(t)
	for name, st := range map[string]model.ConfigStamp{
		"a counter with no origin": {Counter: 9},
		"an origin with no change": {Origin: "b"},
		"a counter past the bound": {Counter: model.MaxConfigCounter + 1, Origin: "b"},
	} {
		_, err := a.rcv.Apply(t.Context(), caller(model.UseFederatedRepo), "fed", described(t, "malformed"), st, false)
		if err == nil {
			t.Fatalf("%s was accepted", name)
		}
		refusal(t, err, "The configuration's change counter and origin are not a configuration stamp")
	}
	a.holds(t, "from a", stamp(1, a.self(t)))
}

// TestUnitDeclinedConfigurationIsSentBack is item 9 of #2711. A delivery
// that completes is never sent again, so a member that sends something
// older than A holds (one restored from a backup, one that sends no stamps)
// would stay on it, told only that its delivery succeeded. A queues the
// configuration it kept to that member, and to no other.
func TestUnitDeclinedConfigurationIsSentBack(t *testing.T) {
	a := newAdoption(t)
	ctx := t.Context()
	// A took B's change, so both of its items are marked as carrying
	// nothing of its own (#2710).
	a.adopt(t)
	newer := a.held(t)
	for _, key := range []string{"b/fed", "c/fed"} {
		if len(a.item(t, key).Payload) == 0 {
			t.Fatalf("%s is not marked adopted", key)
		}
	}

	a.deliver(t, "restored from a backup", stamp(1, "b"), false)
	a.holds(t, "from b", newer)
	if got := a.item(t, "b/fed"); len(got.Payload) != 0 || got.State != work.WorkPending {
		t.Fatalf("the configuration kept was not queued to the sender: %+v", got)
	}
	if got := a.item(t, "c/fed"); len(got.Payload) == 0 {
		t.Fatalf("the configuration kept was queued to a member that sent nothing: %+v", got)
	}

	for _, key := range []string{"b/fed", "c/fed"} {
		if err := a.send.Send(ctx, a.lease(t, key)); err != nil {
			t.Fatal(err)
		}
	}
	if !slices.Equal(a.rem.sent, []string{"b fedb repo:fed"}) || a.rem.cfg["description"] != "from b" || a.rem.stamp != newer || a.rem.forced {
		t.Fatalf("sent back %v, description %v, under %+v forced %t", a.rem.sent, a.rem.cfg["description"], a.rem.stamp, a.rem.forced)
	}

	// The sender that sends no stamp is told the same way.
	a.rem.sent = nil
	a.deliver(t, "from a version before stamps", model.ConfigStamp{}, false)
	if err := a.send.Send(ctx, work.WorkItem{Kind: federated.ConfigSyncKind, Key: "b/fed"}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(a.rem.sent, []string{"b fedb repo:fed"}) || a.rem.stamp != newer {
		t.Fatalf("sent back to an unstamped sender %v under %+v", a.rem.sent, a.rem.stamp)
	}

	// The same change arriving again is neither stored nor answered.
	before := a.item(t, "b/fed")
	a.deliver(t, "the same change", newer, false)
	a.holds(t, "from b", newer)
	if got := a.item(t, "b/fed"); !got.DirtySince.Equal(before.DirtySince) || got.Generation != before.Generation {
		t.Fatalf("the same change queued a send: %+v, before %+v", got, before)
	}
}

// TestUnitLocalChangeAdvancesTheStamp names what counts as a change made
// here: every Reconcile that sends. A change that did not advance the
// counter would be declined by the members that hold the one before it.
func TestUnitLocalChangeAdvancesTheStamp(t *testing.T) {
	a := newAdoption(t)
	ctx := t.Context()
	self := a.self(t)
	c := a.repos.values["fed"]
	if a.held(t) != stamp(1, self) {
		t.Fatalf("first change = %+v", a.held(t))
	}
	// A save that changes nothing is still sent to every member, so it
	// advances too.
	if err := a.ms.Reconcile(ctx, c, true); err != nil {
		t.Fatal(err)
	}
	if a.held(t) != stamp(2, self) {
		t.Fatalf("second change = %+v", a.held(t))
	}
	// A configuration taken from a member keeps the member's stamp, and
	// the next change here counts from it.
	a.deliver(t, "from b", stamp(7, "b"), false)
	a.holds(t, "from b", stamp(7, "b"))
	c = a.repos.values["fed"]
	if err := a.ms.Reconcile(ctx, c, true); err != nil {
		t.Fatal(err)
	}
	if a.held(t) != stamp(8, self) {
		t.Fatalf("change over an adopted configuration = %+v", a.held(t))
	}
	// The sender sends the stamp the configuration is stored under.
	if err := a.send.Send(ctx, a.lease(t, "b/fed")); err != nil {
		t.Fatal(err)
	}
	if a.rem.stamp != stamp(8, self) || a.rem.forced {
		t.Fatalf("sent under %+v forced %t", a.rem.stamp, a.rem.forced)
	}

	// A receiving-only member sends nothing, so its own edits take no
	// place in the order; nor does a repository of another class.
	c.Members[0].Mode = repo.ModeReceiver
	for i := range c.Members {
		if c.Members[i].URL == repo.SelfMemberURL("fed") {
			c.Members[i].Mode = repo.ModeReceiver
		}
	}
	if err := a.ms.Reconcile(ctx, c, true); err != nil {
		t.Fatal(err)
	}
	if a.held(t) != stamp(8, self) {
		t.Fatalf("a receiving-only member's edit advanced the stamp to %+v", a.held(t))
	}
	local := repo.Config{Key: "local", Class: repo.Local, PackageType: repo.Generic}
	if err := a.ms.Reconcile(ctx, local, true); err != nil {
		t.Fatal(err)
	}
	if got, err := a.s.Federation().ConfigStamp(ctx, "local"); err != nil || got != (model.ConfigStamp{}) {
		t.Fatalf("a local repository was stamped %+v, %v", got, err)
	}

	// Each operation that writes a federated repository is such a change.
	a.repos.values["local"] = local
	ops := operations(a.s, a.repos, nil)
	if err := ops.Migrate(ctx, "local"); err != nil {
		t.Fatal(err)
	}
	if got, err := a.s.Federation().ConfigStamp(ctx, "local"); err != nil || got != stamp(1, self) {
		t.Fatalf("migrate stamped %+v, %v", got, err)
	}
}

// stamps is the federation store with its stamp calls scripted: read
// returns what ConfigStamp answers given the stamp really held, and replace
// what ReplaceConfigStamp does.
type stamps struct {
	port.FederationStore
	read    func(model.ConfigStamp) (model.ConfigStamp, error)
	replace error
}

func (s stamps) ConfigStamp(ctx context.Context, key string) (model.ConfigStamp, error) {
	held, err := s.FederationStore.ConfigStamp(ctx, key)
	if err != nil || s.read == nil {
		return held, err //nolint:wrapcheck // a test double passes the store's error on
	}
	return s.read(held)
}

func (s stamps) ReplaceConfigStamp(ctx context.Context, key string, prev, next model.ConfigStamp) (bool, error) {
	if s.replace != nil {
		return false, s.replace
	}
	return s.FederationStore.ReplaceConfigStamp(ctx, key, prev, next) //nolint:wrapcheck // as ConfigStamp
}

// racing is A's store as a transaction at read committed sees it: a stamp
// read may be one another transaction has replaced since. Its Tx undoes the
// repository double's writes when the transaction fails, as the store does
// its own.
type racing struct {
	store
	fed   stamps
	repos *repositories
}

func (r racing) Federation() port.FederationStore { return r.fed }

func (r racing) Tx(ctx context.Context, fn func(context.Context) error) error {
	saved := maps.Clone(r.repos.values)
	err := r.store.Tx(ctx, fn)
	if err != nil {
		r.repos.values = saved
	}
	return err //nolint:wrapcheck // a test double passes the store's error on
}

func (a adoption) racing(read func(model.ConfigStamp) (model.ConfigStamp, error), replace error) (racing, federated.Membership) {
	st := racing{store: a.s, repos: a.repos, fed: stamps{FederationStore: a.s.Federation(), read: read, replace: replace}}
	ms := a.ms
	ms.Store = st
	return st, ms
}

// TestUnitReceiverStoresOnlyOverTheStampItCompared is the compare-and-set.
// PostgreSQL's transactions run at read committed, so the stamp a delivery
// compared against can be replaced before it stores; storing then would put
// an older configuration over a newer one inside one transaction.
func TestUnitReceiverStoresOnlyOverTheStampItCompared(t *testing.T) {
	a := newAdoption(t)
	a.deliver(t, "newest", stamp(5, "m"), false)
	// The first read is the stamp from before "newest" was stored.
	reads := 0
	_, ms := a.racing(func(held model.ConfigStamp) (model.ConfigStamp, error) {
		if reads++; reads == 1 {
			return stamp(1, "a"), nil
		}
		return held, nil
	}, nil)
	rcv := federated.Receiver{Membership: ms, Repositories: a.repos}
	if _, err := rcv.Apply(t.Context(), caller(model.UseFederatedRepo), "fed", described(t, "older"), stamp(4, "z"), false); err != nil {
		t.Fatal(err)
	}
	a.holds(t, "newest", stamp(5, "m"))
	if reads < 2 {
		t.Fatalf("the delivery was not compared again: %d reads", reads)
	}

	// A stamp that keeps moving ends in an error the sender retries, with
	// nothing stored.
	_, ms = a.racing(func(model.ConfigStamp) (model.ConfigStamp, error) { return stamp(1, "a"), nil }, nil)
	rcv = federated.Receiver{Membership: ms, Repositories: a.repos}
	_, err := rcv.Apply(t.Context(), caller(model.UseFederatedRepo), "fed", described(t, "older"), stamp(4, "z"), false)
	if !errors.Is(err, federated.ErrStampMoved) || !errors.Is(err, kernel.ErrConflict) {
		t.Fatalf("a stamp that keeps moving: %v", err)
	}
	a.holds(t, "newest", stamp(5, "m"))

	// A change made here is held to the same rule.
	if err := ms.Reconcile(t.Context(), a.repos.values["fed"], true); !errors.Is(err, federated.ErrStampMoved) {
		t.Fatalf("local change over a moved stamp: %v", err)
	}
	if a.held(t) != stamp(5, "m") {
		t.Fatalf("stamp = %+v", a.held(t))
	}
}

func TestUnitStampStoreFailures(t *testing.T) {
	a := newAdoption(t)
	ctx := t.Context()
	unreadable := func(model.ConfigStamp) (model.ConfigStamp, error) { return model.ConfigStamp{}, kernel.ErrStore }
	for name, ms := range map[string]federated.Membership{
		"read":  second(a.racing(unreadable, nil)),
		"write": second(a.racing(nil, kernel.ErrStore)),
	} {
		rcv := federated.Receiver{Membership: ms, Repositories: a.repos}
		if _, err := rcv.Apply(ctx, caller(model.UseFederatedRepo), "fed", described(t, "newer"), stamp(9, "b"), false); !errors.Is(err, kernel.ErrStore) {
			t.Errorf("%s: apply: %v", name, err)
		}
		if err := ms.Reconcile(ctx, a.repos.values["fed"], true); !errors.Is(err, kernel.ErrStore) {
			t.Errorf("%s: local change: %v", name, err)
		}
		a.holds(t, "from a", stamp(1, a.self(t)))
	}
	_, ms := a.racing(unreadable, nil)
	send := federated.Sender{Membership: ms, Repositories: a.repos, Remote: a.rem}
	if err := send.Send(ctx, a.lease(t, "b/fed")); !errors.Is(err, kernel.ErrStore) || len(a.rem.sent) != 0 {
		t.Fatalf("send: %v, sent %v", err, a.rem.sent)
	}
	// The stamp read after the configuration fails on its own.
	reads := 0
	_, ms = a.racing(func(held model.ConfigStamp) (model.ConfigStamp, error) {
		if reads++; reads == 2 {
			return held, kernel.ErrStore
		}
		return held, nil
	}, nil)
	send.Membership = ms
	if err := send.Send(ctx, work.WorkItem{Kind: federated.ConfigSyncKind, Key: "b/fed"}); !errors.Is(err, kernel.ErrStore) || len(a.rem.sent) != 0 {
		t.Fatalf("send, second read: %v, sent %v", err, a.rem.sent)
	}
	// A sender that cannot be listed is not queued the configuration kept.
	members := a.ms
	members.Store = faulty{store: a.s, members: kernel.ErrStore}
	rcv := federated.Receiver{Membership: members, Repositories: a.repos}
	if _, err := rcv.Apply(ctx, caller(model.UseFederatedRepo), "fed", described(t, "older"), model.ConfigStamp{}, false); !errors.Is(err, kernel.ErrStore) {
		t.Fatalf("decline: %v", err)
	}
}

func second(_ racing, ms federated.Membership) federated.Membership { return ms }

// TestUnitSenderSendsTheStampOfTheConfigurationItRead: the configuration
// and its stamp are two rows read by two statements, and a change can
// commit between them. Sent under the stamp of the change before, the
// configuration would be declined by a member that needs it.
func TestUnitSenderSendsTheStampOfTheConfigurationItRead(t *testing.T) {
	a := newAdoption(t)
	ctx := t.Context()
	self := a.self(t)
	// A change commits after the first stamp read: the stamp is read again
	// with the configuration, and that pair is what is sent.
	reads := 0
	_, ms := a.racing(func(held model.ConfigStamp) (model.ConfigStamp, error) {
		if reads++; reads == 1 {
			return stamp(0, ""), nil
		}
		return held, nil
	}, nil)
	send := federated.Sender{Membership: ms, Repositories: a.repos, Remote: a.rem}
	if err := send.Send(ctx, a.lease(t, "b/fed")); err != nil {
		t.Fatal(err)
	}
	if a.rem.stamp != stamp(1, self) || reads != 3 {
		t.Fatalf("sent under %+v after %d stamp reads", a.rem.stamp, reads)
	}

	// A configuration that changes on every read is not sent under a guess;
	// the item is retried.
	a.rem.sent = nil
	n := int64(0)
	_, ms = a.racing(func(model.ConfigStamp) (model.ConfigStamp, error) {
		n++
		return stamp(n, self), nil
	}, nil)
	send.Membership = ms
	err := send.Send(ctx, work.WorkItem{Kind: federated.ConfigSyncKind, Key: "b/fed"})
	if !errors.Is(err, work.ErrUnsettled) || errors.Is(err, work.ErrPermanent) || len(a.rem.sent) != 0 {
		t.Fatalf("send while changing: %v, sent %v", err, a.rem.sent)
	}
}

// forcedItem reports whether a configSync item is waiting forced.
func (a adoption) forcedItem(t *testing.T, key string) bool {
	t.Helper()
	return string(a.item(t, key).Payload) == `{"force":true}`
}

// TestUnitConfigSyncForces: the configSync operation asks for this
// instance's configuration on every member. A member holding a newer stamp
// declines it and answers that stamp; the sender stamps its configuration
// above it, once, and sends it to every member again.
func TestUnitConfigSyncForces(t *testing.T) {
	a := newAdoption(t)
	ctx := t.Context()
	self := a.self(t)
	ops := operations(a.s, a.repos, nil)
	if err := ops.ConfigSync(ctx, "fed"); err != nil {
		t.Fatal(err)
	}
	if !a.forcedItem(t, "b/fed") || !a.forcedItem(t, "c/fed") {
		t.Fatal("configSync queued an item that is not forced")
	}
	// A change made here before the member is reached does not withdraw
	// the force.
	if err := a.ms.Reconcile(ctx, a.repos.values["fed"], true); err != nil {
		t.Fatal(err)
	}
	if !a.forcedItem(t, "b/fed") || !a.forcedItem(t, "c/fed") || a.held(t) != stamp(2, self) {
		t.Fatalf("after a local change: forced %t %t, stamp %+v", a.forcedItem(t, "b/fed"), a.forcedItem(t, "c/fed"), a.held(t))
	}

	// B holds a newer configuration and answers its stamp.
	a.rem.held = stamp(6, "b")
	if err := a.send.Send(ctx, a.lease(t, "b/fed")); err != nil {
		t.Fatal(err)
	}
	if !a.rem.forced || a.rem.stamp != stamp(2, self) {
		t.Fatalf("first send: forced %t under %+v", a.rem.forced, a.rem.stamp)
	}
	a.holds(t, "from a", stamp(7, self))
	// The item for B runs once more, unforced; C's has not run and keeps
	// its force.
	if got := a.item(t, "b/fed"); len(got.Payload) != 0 || got.DirtySince.IsZero() {
		t.Fatalf("the declining member's item = %+v", got)
	}
	if !a.forcedItem(t, "c/fed") {
		t.Fatal("the other member's item lost its force")
	}

	// The raise is bounded: B answering a newer stamp again, as it would
	// if its own administrator forced too, raises nothing. From here the
	// two configurations are ordered like any two changes.
	a.rem.held = stamp(9, "b")
	if err := a.send.Send(ctx, work.WorkItem{Kind: federated.ConfigSyncKind, Key: "b/fed"}); err != nil {
		t.Fatal(err)
	}
	if a.rem.forced || a.rem.stamp != stamp(7, self) || a.held(t) != stamp(7, self) {
		t.Fatalf("second send: forced %t under %+v, stamp %+v", a.rem.forced, a.rem.stamp, a.held(t))
	}

	// C's own force is good for one raise of its own.
	a.rem.held = stamp(20, "c")
	if err := a.send.Send(ctx, a.lease(t, "c/fed")); err != nil {
		t.Fatal(err)
	}
	if a.held(t) != stamp(21, self) || a.forcedItem(t, "c/fed") || a.forcedItem(t, "b/fed") {
		t.Fatalf("after C declined: stamp %+v, forced %t %t", a.held(t), a.forcedItem(t, "c/fed"), a.forcedItem(t, "b/fed"))
	}

	// Taking a member's configuration replaces the force: what the
	// administrator asked to keep is no longer what this instance holds.
	if err := ops.ConfigSync(ctx, "fed"); err != nil {
		t.Fatal(err)
	}
	a.deliver(t, "from b", stamp(30, "b"), false)
	if a.forcedItem(t, "b/fed") || len(a.item(t, "b/fed").Payload) == 0 {
		t.Fatalf("after adoption the item = %+v", a.item(t, "b/fed"))
	}
}

// during runs a step while a configuration is on its way to a member.
type during struct {
	*remote
	step func()
}

func (d during) PutConfiguration(
	ctx context.Context, p model.Peer, key, stream string, cfg map[string]any, st model.ConfigStamp, forced bool,
) (model.ConfigStamp, error) {
	d.step()
	return d.remote.PutConfiguration(ctx, p, key, stream, cfg, st, forced)
}

func TestUnitForcedConfigurationIsNotRaised(t *testing.T) {
	ctx := t.Context()
	forcing := func(t *testing.T) (adoption, string) {
		a := newAdoption(t)
		if err := operations(a.s, a.repos, nil).ConfigSync(ctx, "fed"); err != nil {
			t.Fatal(err)
		}
		return a, a.self(t)
	}

	t.Run("an unforced send", func(t *testing.T) {
		a := newAdoption(t)
		a.rem.held = stamp(6, "b")
		if err := a.send.Send(ctx, a.lease(t, "b/fed")); err != nil {
			t.Fatal(err)
		}
		a.holds(t, "from a", stamp(1, a.self(t)))
	})
	t.Run("a stamp that is not newer", func(t *testing.T) {
		a, self := forcing(t)
		a.rem.held = stamp(1, "a")
		if err := a.send.Send(ctx, a.lease(t, "b/fed")); err != nil {
			t.Fatal(err)
		}
		a.holds(t, "from a", stamp(1, self))
	})
	t.Run("a configuration changed here since it was sent", func(t *testing.T) {
		a, self := forcing(t)
		a.rem.held = stamp(6, "b")
		a.send.Remote = during{remote: a.rem, step: func() {
			if err := a.ms.Reconcile(ctx, a.repos.values["fed"], true); err != nil {
				t.Fatal(err)
			}
		}}
		if err := a.send.Send(ctx, a.lease(t, "b/fed")); err != nil {
			t.Fatal(err)
		}
		// The change has its own stamp and its own sends, still forced.
		if a.held(t) != stamp(2, self) || !a.forcedItem(t, "b/fed") {
			t.Fatalf("stamp %+v, forced %t", a.held(t), a.forcedItem(t, "b/fed"))
		}
	})
	t.Run("a counter with no room above it", func(t *testing.T) {
		a, self := forcing(t)
		a.rem.held = stamp(model.MaxConfigCounter, "b")
		if err := a.send.Send(ctx, a.lease(t, "b/fed")); !errors.Is(err, work.ErrPermanent) {
			t.Fatalf("send: %v", err)
		}
		a.holds(t, "from a", stamp(1, self))
	})
	t.Run("store failures", func(t *testing.T) {
		a, self := forcing(t)
		a.rem.held = stamp(6, "b")
		// The stamp cannot be read once the member has answered.
		reads := 0
		_, ms := a.racing(func(held model.ConfigStamp) (model.ConfigStamp, error) {
			if reads++; reads == 3 {
				return held, kernel.ErrStore
			}
			return held, nil
		}, nil)
		send := federated.Sender{Membership: ms, Repositories: a.repos, Remote: a.rem}
		if err := send.Send(ctx, a.lease(t, "b/fed")); !errors.Is(err, kernel.ErrStore) {
			t.Fatalf("stamp read: %v", err)
		}
		_, ms = a.racing(nil, kernel.ErrStore)
		send.Membership = ms
		if err := send.Send(ctx, work.WorkItem{Kind: federated.ConfigSyncKind, Key: "b/fed"}); !errors.Is(err, kernel.ErrStore) {
			t.Fatalf("stamp write: %v", err)
		}
		// The raise and its sends commit together: a queue that fails
		// leaves the stamp where it was.
		ms = a.ms
		ms.Store = faulty{store: a.s, queue: kernel.ErrStore}
		send.Membership = ms
		if err := send.Send(ctx, work.WorkItem{Kind: federated.ConfigSyncKind, Key: "b/fed"}); !errors.Is(err, kernel.ErrStore) {
			t.Fatalf("queue: %v", err)
		}
		a.holds(t, "from a", stamp(1, self))
		if err := operations(a.s, a.repos, nil).ConfigSync(ctx, "fed"); err != nil {
			t.Fatal(err)
		}
		ops := federated.Operations{Membership: ms, Repositories: a.repos, Authorize: func(context.Context) error { return nil }}
		if err := ops.ConfigSync(ctx, "fed"); !errors.Is(err, kernel.ErrStore) {
			t.Fatalf("configSync on a failing queue: %v", err)
		}
	})
}

// TestUnitReceiverAnswersAForcedConfiguration is the receiving side of a
// forced send: the same stamp is stored again, a newer one is stored, and
// an older one is declined with the stamp held as the answer and nothing
// queued back, so this instance's configuration cannot reach the sender
// before the sender has stamped its own above it.
func TestUnitReceiverAnswersAForcedConfiguration(t *testing.T) {
	a := newAdoption(t)
	a.deliver(t, "held", stamp(5, "m"), false)
	queued := a.item(t, "b/fed")

	if answered := a.deliver(t, "forced, older", stamp(4, "z"), true); answered != stamp(5, "m") {
		t.Fatalf("answered %+v, want the stamp held", answered)
	}
	a.holds(t, "held", stamp(5, "m"))
	if got := a.item(t, "b/fed"); string(got.Payload) != string(queued.Payload) || !got.DirtySince.Equal(queued.DirtySince) {
		t.Fatalf("a forced delivery was answered with a send: %+v, before %+v", got, queued)
	}

	// The same stamp, stored again: this is how configSync repairs a copy
	// edited without a stamp, a receiving-only member's.
	if answered := a.deliver(t, "forced, the same change", stamp(5, "m"), true); answered != (model.ConfigStamp{}) {
		t.Fatalf("answered %+v", answered)
	}
	a.holds(t, "forced, the same change", stamp(5, "m"))

	if answered := a.deliver(t, "forced, newer", stamp(6, "a"), true); answered != (model.ConfigStamp{}) {
		t.Fatalf("answered %+v", answered)
	}
	a.holds(t, "forced, newer", stamp(6, "a"))
}
