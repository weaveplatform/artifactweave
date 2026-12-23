package crowd

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/authn"
	"github.com/weaveplatform/artifactweave/internal/access/core/crowd"
	"github.com/weaveplatform/artifactweave/internal/access/core/federated"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/settings"
)

// loginWorld is core/crowd's Logins over an in-memory store, the federated
// core with the Crowd source registered, and this package's client of the
// Crowd model.
type loginWorld struct {
	model  *accesstest.Crowd
	db     *inmem.Store
	svc    crowd.Service
	logins *crowd.Logins
	server *raceServer
	clock  *fakeClock
	logs   *bytes.Buffer
}

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time      { c.mu.Lock(); defer c.mu.Unlock(); return c.now }
func (c *fakeClock) add(d time.Duration) { c.mu.Lock(); c.now = c.now.Add(d); c.mu.Unlock() }

// raceServer is the real client, with a hook run after Authenticate
// answers: the moment between Crowd's answer and publication.
type raceServer struct {
	*Client
	afterAuthenticate func()
}

func (r *raceServer) Authenticate(ctx context.Context, snap crowd.Snapshot, name, password string) (crowd.User, error) {
	u, err := r.Client.Authenticate(ctx, snap, name, password)
	if r.afterAuthenticate != nil {
		r.afterAuthenticate()
	}
	return u, err //nolint:wrapcheck // the client's sentinels
}

func newLoginWorld(t *testing.T, change accessapi.CrowdChange) *loginWorld {
	t.Helper()
	m, _ := crowdModel(t)
	db := inmem.New()
	svc := crowd.Service{Configs: db.Configs(), Settings: db.Settings(), Tx: db, Guard: db.Projects().Guard}
	reg := federated.NewRegistry()
	if err := reg.AddSource(accessapi.ExternalCrowd, crowd.Source(svc)); err != nil {
		t.Fatal(err)
	}
	logs := &bytes.Buffer{}
	clock := &fakeClock{now: time.Now()}
	server := &raceServer{Client: modelClient(m, logs)}
	w := &loginWorld{model: m, db: db, svc: svc, server: server, clock: clock, logs: logs}
	w.logins = crowd.NewLogins(svc, server, &federated.Logins{Registry: reg, Store: db}, crowd.LoginOptions{
		Now: clock.Now, Log: slog.New(slog.NewJSONHandler(logs, nil)),
	})
	w.put(t, change)
	return w
}

// put writes the settings pointing at the model, with change's fields on
// top.
func (w *loginWorld) put(t *testing.T, change accessapi.CrowdChange) {
	t.Helper()
	on, url, name, password := true, w.model.URL(), appName, appPassword
	ch := change
	if ch.EnableIntegration == nil {
		ch.EnableIntegration = &on
	}
	ch.ServerURL, ch.ApplicationName, ch.Password = &url, &name, &password
	if err := w.db.Tx(t.Context(), func(ctx context.Context) error {
		_, err := w.svc.Put(ctx, ch)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// TestUnitCrowdLoginRevisionRace runs against the Crowd model: the settings
// change between Crowd's acceptance and publication, so the login is
// refused with kernel.ErrBadCredentials and nothing is published.
func TestUnitCrowdLoginRevisionRace(t *testing.T) {
	w := newLoginWorld(t, accessapi.CrowdChange{})
	w.server.afterAuthenticate = func() {
		w.server.afterAuthenticate = nil
		w.put(t, accessapi.CrowdChange{})
	}
	if _, err := w.logins.Login(t.Context(), "alice", alicePW); !errors.Is(err, kernel.ErrBadCredentials) {
		t.Fatal("a login racing a settings change:", err)
	}
	if _, err := w.db.Users().Get(t.Context(), "alice"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatal("the raced login stored a user", err)
	}
	// The next login is under the new revision and stands.
	if _, err := w.logins.Login(t.Context(), "alice", alicePW); err != nil {
		t.Fatal(err)
	}
}

// TestUnitCrowdLoginOutcomes runs against the Crowd model: a disabled
// Crowd is no directory, a refusal is a wrong password, an unavailable
// Crowd is neither, the name is folded, and a failed group read keeps the
// password's acceptance without groups.
func TestUnitCrowdLoginOutcomes(t *testing.T) {
	ctx := t.Context()
	off := false
	w := newLoginWorld(t, accessapi.CrowdChange{EnableIntegration: &off})
	if _, err := w.logins.Login(ctx, "alice", alicePW); !errors.Is(err, authn.ErrNoDirectory) {
		t.Fatal("disabled:", err)
	}
	if w.model.Calls("authentication") != 0 {
		t.Fatal("a disabled Crowd was asked")
	}
	w.put(t, accessapi.CrowdChange{})
	for name, pw := range map[string]string{"alice": "wrong", "ivan": "ivan-pw", "nobody": "x", "bob": ""} {
		if _, err := w.logins.Login(ctx, name, pw); !errors.Is(err, kernel.ErrBadCredentials) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	login, err := w.logins.Login(ctx, "ALICE", alicePW)
	if err != nil || login.Provider != crowd.Ref || login.Email != "alice@example.test" || login.Groups == nil ||
		strings.Join(login.Groups.Names, ",") != "Ops,developers" {
		t.Fatalf("ALICE: %+v %v", login, err)
	}
	if login.Proof != federated.Proof(crowd.Ref, w.revision(t), "alice") {
		t.Fatal("ALICE was not checked as alice")
	}
	w.model.Fault(accesstest.CrowdGroupsError)
	w.model.AddUser("carol", "carol-pw", "carol@example.test", true, "developers")
	if login, err := w.logins.Login(ctx, "carol", "carol-pw"); err != nil || login.Groups != nil {
		t.Fatalf("a failed group read: %+v %v", login, err)
	}
	w.model.AddUser("dave", "dave-pw", "", true)
	for _, f := range []accesstest.CrowdFault{accesstest.CrowdDown, accesstest.CrowdServerError} {
		w.model.Fault(f)
		_, err := w.logins.Login(ctx, "dave", "dave-pw")
		var se *crowd.ServerError
		if !errors.As(err, &se) || errors.Is(err, kernel.ErrBadCredentials) {
			t.Fatalf("%s: %v", f, err)
		}
	}
	w.model.Fault(accesstest.CrowdHealthy)
	secretFree(t, "the log", w.logs.String(), "carol-pw", "dave-pw")
}

func (w *loginWorld) revision(t *testing.T) string {
	t.Helper()
	snap, err := w.svc.Snapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return snap.Revision
}

// TestUnitCrowdLoginRemembered runs against the Crowd model: an accepted
// password is answered without Crowd, and without groups, for
// session_validation_interval minutes, or 5 minutes at 0, and only under
// the revision that accepted it.
func TestUnitCrowdLoginRemembered(t *testing.T) {
	ctx := t.Context()
	w := newLoginWorld(t, accessapi.CrowdChange{})
	calls := func() int { return w.model.Calls("authentication") }
	if _, err := w.logins.Login(ctx, "alice", alicePW); err != nil || calls() != 1 {
		t.Fatal(err, calls())
	}
	hit, err := w.logins.Login(ctx, "Alice", alicePW)
	if err != nil || calls() != 1 || hit.Groups != nil || hit.Email != "alice@example.test" {
		t.Fatalf("remembered: %+v %v %d", hit, err, calls())
	}
	if _, err := w.logins.Login(ctx, "alice", "wrong"); !errors.Is(err, kernel.ErrBadCredentials) || calls() != 2 {
		t.Fatal("another password was answered from memory", err)
	}
	w.clock.add(crowd.DefaultLoginTTL)
	if _, err := w.logins.Login(ctx, "alice", alicePW); err != nil || calls() != 3 {
		t.Fatal("past DefaultLoginTTL:", err, calls())
	}
	interval := int64(30)
	w.put(t, accessapi.CrowdChange{SessionValidationInterval: &interval})
	if _, err := w.logins.Login(ctx, "alice", alicePW); err != nil || calls() != 4 {
		t.Fatal("a new revision was answered from memory:", err, calls())
	}
	w.clock.add(29 * time.Minute)
	if _, err := w.logins.Login(ctx, "alice", alicePW); err != nil || calls() != 4 {
		t.Fatal("within the interval:", err, calls())
	}
	w.clock.add(time.Minute)
	if _, err := w.logins.Login(ctx, "alice", alicePW); err != nil || calls() != 5 {
		t.Fatal("past the interval:", err, calls())
	}
	if crowd.LoginTTL(accessapi.CrowdConfig{}) != 5*time.Minute {
		t.Fatal("LoginTTL at 0")
	}
}

// TestUnitCrowdLoginSettings runs against the Crowd model's settings as the
// federated provider reads them, and the internal password default an
// enabling write sets: the switch written off once, never over a written
// one, and nothing written by a disabling write.
func TestUnitCrowdLoginSettings(t *testing.T) {
	ctx := t.Context()
	override, profile, auto := true, true, false
	w := newLoginWorld(t, accessapi.CrowdChange{
		OverrideAllGroupsUponLogin: &override, AllowUserToAccessProfile: &profile, AutoUserCreation: &auto,
	})
	s, err := crowd.Provider{Service: w.svc}.Settings(ctx)
	if err != nil || s != (federated.Settings{
		Enabled: true, Revision: w.revision(t), AutoCreate: false, ProfileUpdatable: true, SyncGroups: true,
		ReplaceGroups: true, Realm: "crowd",
	}) {
		t.Fatalf("%+v %v", s, err)
	}
	var on bool
	if err := w.db.Settings().Get(ctx, settings.SettingBasicAuthEnabled, &on); err != nil || on {
		t.Fatal("enabling did not write the switch off", on, err)
	}
	if err := w.db.Settings().Put(ctx, settings.SettingBasicAuthEnabled, true); err != nil {
		t.Fatal(err)
	}
	w.put(t, accessapi.CrowdChange{})
	off := false
	w.put(t, accessapi.CrowdChange{EnableIntegration: &off})
	if err := w.db.Settings().Get(ctx, settings.SettingBasicAuthEnabled, &on); err != nil || !on {
		t.Fatal("a written switch was overwritten", on, err)
	}
	if ps, err := crowd.Source(crowd.Service{Configs: inmem.New().Configs()})(ctx); err != nil || len(ps) != 0 {
		t.Fatal("a provider before any write", ps, err)
	}
	broken := crowd.Service{Configs: w.db.Configs(), Tx: w.db, Guard: func(context.Context) error { return errors.New("guard") }}
	if _, err := broken.Snapshot(ctx); err == nil {
		t.Fatal("a failed guard read a snapshot")
	}
}
