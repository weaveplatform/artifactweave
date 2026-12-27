package lifecycle_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/lifecycle"
	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/access/core/port"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/instance"
	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
)

const consumer = "proof"

// world is the composite in-memory store, whose root transactions carry the
// stager as the server's do, with a consumer registered before any write.
type world struct {
	t      *testing.T
	db     *inmem.Store
	origin string
	read   int
}

func newWorld(t *testing.T) *world {
	t.Helper()
	db := inmem.New()
	origin, err := instance.EnsureID(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Events().RegisterConsumer(t.Context(), origin, consumer); err != nil {
		t.Fatal(err)
	}
	return &world{t: t, db: db, origin: origin}
}

type staged struct {
	Topic, Key string
	Facts      api.UserLifecycleEvent
	Raw        string
}

// fresh returns the events staged since the last read, of every topic.
func (w *world) fresh() []outbox.Event {
	w.t.Helper()
	events, _, err := w.db.Events().Next(w.t.Context(), w.origin, consumer, kernel.MaxLimit)
	if err != nil {
		w.t.Fatal(err)
	}
	if len(events) == kernel.MaxLimit {
		w.t.Fatal("the event stream is longer than one read")
	}
	out := events[w.read:]
	w.read = len(events)
	return out
}

// take returns the user lifecycle events staged since the last read. A
// group.changed is passed over: a user in a group stages those too, and
// they are takeGroups' to judge.
func (w *world) take() []staged {
	w.t.Helper()
	var out []staged
	for _, e := range w.fresh() {
		if e.Topic == api.GroupChanged {
			continue
		}
		s := staged{Topic: e.Topic, Key: e.Key, Raw: string(e.Payload)}
		if err := json.Unmarshal(e.Payload, &s.Facts); err != nil {
			w.t.Fatal(err)
		}
		out = append(out, s)
	}
	return out
}

func (w *world) create(name string, status model.UserStatus) {
	w.t.Helper()
	if err := w.db.Users().Create(w.t.Context(), model.User{
		Name: name, Email: name + "@example.com", Status: status, PasswordHash: []byte("$argon2id$private-fixture"),
	}); err != nil {
		w.t.Fatal(err)
	}
}

// set writes name's status with ctx, which may be inside a transaction.
func (w *world) set(ctx context.Context, name string, status model.UserStatus) error {
	u, err := w.db.Users().Get(ctx, name)
	if err != nil {
		return err //nolint:wrapcheck // test
	}
	u.Status = status
	return w.db.Users().Update(ctx, u) //nolint:wrapcheck // test
}

// want requires exactly one event of topic for user since the last take,
// or none when topic is empty.
func (w *world) want(what, topic, user, applied string) {
	w.t.Helper()
	got := w.take()
	if topic == "" {
		if len(got) != 0 {
			w.t.Fatalf("%s staged %+v, want nothing", what, got)
		}
		return
	}
	if len(got) != 1 || got[0].Topic != topic || got[0].Key != user {
		w.t.Fatalf("%s staged %+v, want one %s for %s", what, got, topic, user)
	}
	f := got[0].Facts
	if f.User != user || f.Version != 1 || f.Outcome != "committed" || f.AppliedFrom != applied {
		w.t.Fatalf("%s staged the facts %+v", what, f)
	}
}

func TestUnitUserEventsStagedOncePerTransition(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	w.create("alice", model.UserEnabled)
	w.create("ivy", model.UserInvited)
	w.create("lena", model.UserLocked)
	w.create("dan", model.UserDisabled)
	w.want("creating users, one of them disabled", "", "", "")

	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(w.set(ctx, "alice", model.UserDisabled))
	w.want("a deactivation", api.UserDeactivated, "alice", "")
	must(w.set(ctx, "alice", model.UserDisabled))
	w.want("a repeated deactivation", "", "", "")
	must(w.set(ctx, "alice", model.UserEnabled))
	w.want("a reactivation", api.UserReactivated, "alice", "")
	must(w.set(ctx, "alice", model.UserEnabled))
	w.want("a repeated reactivation", "", "", "")
	must(w.set(ctx, "ivy", model.UserDisabled))
	w.want("deactivating an invited user", api.UserDeactivated, "ivy", "")
	must(w.set(ctx, "lena", model.UserDisabled))
	w.want("deactivating a locked user", api.UserDeactivated, "lena", "")

	// A write that changes something other than the status, and a status
	// change that neither enters nor leaves disabled for enabled.
	u, err := w.db.Users().Get(ctx, "alice")
	must(err)
	u.Email = "other@example.com"
	must(w.db.Users().Update(ctx, u))
	w.want("an update that keeps the status", "", "", "")
	must(w.set(ctx, "alice", model.UserInvited))
	w.want("enabled to invited", "", "", "")
	must(w.set(ctx, "alice", model.UserEnabled))
	w.want("invited to enabled", "", "", "")
	must(w.set(ctx, "ivy", model.UserInvited))
	w.want("disabled to invited", "", "", "")
	// A lock is user.locked's, staged where the failed sign-in is counted.
	if _, err := w.db.Users().RecordFailedLoginResult(ctx, "alice", 1); err != nil {
		t.Fatal(err)
	}
	must(w.db.Users().Unlock(ctx, "alice"))
	w.want("a lock and an unlock", "", "", "")

	// Netting: one event at most per user per root transaction.
	must(w.db.Tx(ctx, func(ctx context.Context) error {
		if err := w.set(ctx, "alice", model.UserDisabled); err != nil {
			return err
		}
		return w.set(ctx, "alice", model.UserEnabled)
	}))
	w.want("disabled and enabled again in one transaction", "", "", "")
	must(w.db.Tx(ctx, func(ctx context.Context) error {
		if err := w.set(ctx, "dan", model.UserEnabled); err != nil {
			return err
		}
		if err := w.set(ctx, "dan", model.UserInvited); err != nil {
			return err
		}
		return w.set(ctx, "dan", model.UserEnabled)
	}))
	w.want("three writes ending enabled", api.UserReactivated, "dan", "")
	must(w.db.Tx(ctx, func(ctx context.Context) error {
		if err := w.set(ctx, "dan", model.UserDisabled); err != nil {
			return err
		}
		return w.db.Users().Delete(ctx, "dan") //nolint:wrapcheck // test
	}))
	w.want("disabled and then deleted in one transaction", api.UserDeleted, "dan", "")
	must(w.db.Tx(ctx, func(ctx context.Context) error {
		if err := w.db.Users().Delete(ctx, "lena"); err != nil {
			return err //nolint:wrapcheck // test
		}
		// A user of the same name made in the same transaction is a new
		// user, and a create stages nothing whatever its status.
		if err := w.db.Users().Create(ctx, model.User{Name: "lena", Status: model.UserEnabled}); err != nil {
			return err //nolint:wrapcheck // test
		}
		return w.set(ctx, "lena", model.UserDisabled)
	}))
	w.want("deleted and created again in one transaction", api.UserDeleted, "lena", "")

	// Two users in one transaction: one event each, in the order reported.
	must(w.db.Tx(ctx, func(ctx context.Context) error {
		if err := w.set(ctx, "alice", model.UserDisabled); err != nil {
			return err
		}
		return w.db.Users().Delete(ctx, "ivy") //nolint:wrapcheck // test
	}))
	if got := w.take(); len(got) != 2 || got[0].Topic != api.UserDeactivated || got[0].Key != "alice" ||
		got[1].Topic != api.UserDeleted || got[1].Key != "ivy" {
		t.Fatalf("two users in one transaction staged %+v", got)
	}

	// A rolled-back transaction stages nothing and keeps the user.
	boom := errors.New("rolled back")
	err = w.db.Tx(ctx, func(ctx context.Context) error {
		if err := w.set(ctx, "alice", model.UserEnabled); err != nil {
			return err
		}
		if err := w.db.Users().Delete(ctx, "lena"); err != nil {
			return err //nolint:wrapcheck // test
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("Tx = %v", err)
	}
	w.want("a rolled-back transaction", "", "", "")
	if u, err := w.db.Users().Get(ctx, "alice"); err != nil || u.Status != model.UserDisabled {
		t.Fatalf("after the rollback alice = %+v, %v", u, err)
	}
	if err := w.db.Users().Delete(ctx, "nobody"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("deleting a missing user = %v", err)
	}
	w.want("deleting a missing user", "", "", "")
}

// failing is a lifecycle.Store whose event append or instance read fails.
type failing struct {
	*inmem.Store
	append, origin error
}

func (s failing) Events() outbox.EventStore {
	return failingEvents{EventStore: s.Store.Events(), err: s.append}
}

func (s failing) Instance() instance.InstanceStore {
	return failingInstance{InstanceStore: s.Store.Instance(), err: s.origin}
}

type failingEvents struct {
	outbox.EventStore
	err error
}

func (s failingEvents) AppendEvent(ctx context.Context, e outbox.Event) (outbox.Event, error) {
	if s.err != nil {
		return outbox.Event{}, s.err
	}
	return s.EventStore.AppendEvent(ctx, e) //nolint:wrapcheck // test double
}

type failingInstance struct {
	instance.InstanceStore
	err error
}

func (s failingInstance) ID(ctx context.Context) (string, error) {
	if s.err != nil {
		return "", s.err
	}
	return s.InstanceStore.ID(ctx) //nolint:wrapcheck // test double
}

// TestUnitUserEventStagingFailureFailsTheWrite: a deactivation that cannot
// stage its event does not commit.
func TestUnitUserEventStagingFailureFailsTheWrite(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	w.create("alice", model.UserEnabled)
	boom := errors.New("staging failed")
	at := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
	for name, store := range map[string]failing{
		"append": {Store: w.db, append: boom},
		"origin": {Store: w.db, origin: boom},
	} {
		// The stager under test runs inside the composite's root
		// transaction, where it binds its own collector over the
		// installed one, as LifecycleReports' does.
		st := lifecycle.Stager{Store: store, Now: func() time.Time { return at }}
		err := w.db.Tx(ctx, func(ctx context.Context) error {
			return st.Middleware(ctx, func(ctx context.Context) error { return w.set(ctx, "alice", model.UserDisabled) })
		})
		if !errors.Is(err, boom) {
			t.Fatalf("%s failure: Tx = %v", name, err)
		}
		if u, err := w.db.Users().Get(ctx, "alice"); err != nil || u.Status != model.UserEnabled {
			t.Fatalf("%s failure left alice %+v, %v", name, u, err)
		}
		w.want("a failed staging", "", "", "")
	}
	// The same stager, healthy: the event carries its clock's time, and
	// the installed stager stages no second one.
	st := lifecycle.Stager{Store: w.db, Now: func() time.Time { return at }}
	if err := w.db.Tx(ctx, func(ctx context.Context) error {
		return st.Middleware(ctx, func(ctx context.Context) error { return w.set(ctx, "alice", model.UserDisabled) })
	}); err != nil {
		t.Fatal(err)
	}
	events, _, err := w.db.Events().Next(ctx, w.origin, consumer, kernel.MaxLimit)
	if err != nil || len(events) != 1 || !events[0].At.Equal(at) || events[0].Topic != api.UserDeactivated {
		t.Fatalf("events = %+v, %v", events, err)
	}
	// A work error returns as it is, with nothing staged.
	if err := st.Middleware(ctx, func(context.Context) error { return boom }); !errors.Is(err, boom) {
		t.Fatalf("Middleware = %v", err)
	}
}

// TestUnitUserEventsCarryNoSecrets: the payload is the user name, the actor
// and the applied origin, whatever the user row holds.
func TestUnitUserEventsCarryNoSecrets(t *testing.T) {
	w := newWorld(t)
	ctx := kernel.WithPrincipal(t.Context(), kernel.Principal{Name: "root", Admin: true, Realm: "internal"})
	if err := w.db.Groups().Create(ctx, model.Group{Name: "private-group-fixture"}); err != nil {
		t.Fatal(err)
	}
	if err := w.db.Users().Create(ctx, model.User{
		Name: "alice", Email: "alice@private-mail.example", Status: model.UserEnabled,
		PasswordHash: []byte("$argon2id$private-hash-fixture"), Groups: []string{"private-group-fixture"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := w.db.Tokens().Create(ctx, model.Token{ID: "private-token-id-fixture", Subject: "jfac@x/users/alice"}); err != nil {
		t.Fatal(err)
	}
	if err := w.set(ctx, "alice", model.UserDisabled); err != nil {
		t.Fatal(err)
	}
	if err := w.set(ctx, "alice", model.UserEnabled); err != nil {
		t.Fatal(err)
	}
	if err := w.db.Users().Delete(ctx, "alice"); err != nil {
		t.Fatal(err)
	}
	got := w.take()
	if len(got) != 3 {
		t.Fatalf("staged %+v", got)
	}
	for _, e := range got {
		for _, private := range []string{"private-mail", "private-hash", "private-group", "private-token", "argon2", "email", "groups", "password"} {
			if strings.Contains(e.Raw, private) {
				t.Errorf("%s payload holds %q: %s", e.Topic, private, e.Raw)
			}
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal([]byte(e.Raw), &fields); err != nil {
			t.Fatal(err)
		}
		for k := range fields {
			switch k {
			case "version", "outcome", "actor", "user", "applied_from":
			default:
				t.Errorf("%s payload has the field %q: %s", e.Topic, k, e.Raw)
			}
		}
		if e.Facts.Actor.Name != "root" || e.Facts.Actor.System {
			t.Errorf("%s actor = %+v, want the caller", e.Topic, e.Facts.Actor)
		}
	}
}

// TestUnitAppliedWriteStagesWithAppliedFrom: the origin is the report's,
// taken from a context derived inside the transaction, which the stager's
// own context never carries.
func TestUnitAppliedWriteStagesWithAppliedFrom(t *testing.T) {
	const peer = "jfrt@peer-a"
	w := newWorld(t)
	ctx := t.Context()
	w.create("alice", model.UserEnabled)
	w.create("bob", model.UserEnabled)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(w.db.Tx(ctx, func(ctx context.Context) error {
		return w.set(port.WithAppliedFrom(ctx, peer), "alice", model.UserDisabled)
	}))
	w.want("an applied deactivation", api.UserDeactivated, "alice", peer)
	// With no caller transaction the store call is the root, and the
	// origin on its context still reaches the report.
	must(w.set(port.WithAppliedFrom(ctx, peer), "alice", model.UserEnabled))
	w.want("an applied reactivation with no caller transaction", api.UserReactivated, "alice", peer)
	must(w.db.Users().Delete(port.WithAppliedFrom(ctx, peer), "alice"))
	w.want("an applied deletion", api.UserDeleted, "alice", peer)

	// A local and an applied report for one user keep the applied origin,
	// whichever came first.
	must(w.db.Tx(ctx, func(ctx context.Context) error {
		if err := w.set(ctx, "bob", model.UserInvited); err != nil {
			return err
		}
		return w.set(port.WithAppliedFrom(ctx, peer), "bob", model.UserDisabled)
	}))
	w.want("a local then an applied report", api.UserDeactivated, "bob", peer)
	must(w.db.Tx(ctx, func(ctx context.Context) error {
		if err := w.set(port.WithAppliedFrom(ctx, peer), "bob", model.UserInvited); err != nil {
			return err
		}
		return w.set(ctx, "bob", model.UserEnabled)
	}))
	w.want("an applied then a local report", api.UserReactivated, "bob", peer)
	// A local write alone names no origin.
	must(w.set(ctx, "bob", model.UserDisabled))
	w.want("a local deactivation", api.UserDeactivated, "bob", "")
}
