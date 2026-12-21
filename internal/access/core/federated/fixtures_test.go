package federated

import (
	"context"
	"errors"
	"sync"
	"testing"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/authn"
	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/settings"
	"github.com/weaveplatform/artifactweave/internal/platform/tx"
)

var (
	cheap   = authn.HashParams{MemoryKiB: 64, Time: 1, Threads: 1}
	errRead = errors.New("settings unreadable")
	corp    = accessapi.ExternalProvider{Kind: accessapi.ExternalSAML, Name: "corp"}
)

// txKey marks a context inside recordingTx's transaction.
type txKey struct{}

func inTx(ctx context.Context) bool { on, _ := ctx.Value(txKey{}).(bool); return on }

// recordingTx is the authenticator's transaction runner, counting the
// transactions it runs and any it was asked to nest.
type recordingTx struct {
	inner  tx.Runner
	mu     sync.Mutex
	runs   int
	nested int
}

func (r *recordingTx) Tx(ctx context.Context, fn func(context.Context) error) error {
	r.mu.Lock()
	r.runs++
	if inTx(ctx) {
		r.nested++
	}
	r.mu.Unlock()
	return r.inner.Tx(ctx, func(ctx context.Context) error { //nolint:wrapcheck // the test's own runner
		return fn(context.WithValue(ctx, txKey{}, true))
	})
}

func (r *recordingTx) AfterCommit(ctx context.Context, fn func()) { r.inner.AfterCommit(ctx, fn) }

// fakeProvider is a provider whose settings a test changes at will.
type fakeProvider struct {
	ref accessapi.ExternalProvider
	mu  sync.Mutex
	s   Settings
	err error
	// reads records, for each Settings call, whether it ran in a
	// transaction; onRead runs after each, with its index.
	reads  []bool
	onRead func(i int)
}

func (p *fakeProvider) Ref() accessapi.ExternalProvider { return p.ref }

func (p *fakeProvider) Settings(ctx context.Context) (Settings, error) {
	p.mu.Lock()
	s, err := p.s, p.err
	p.reads = append(p.reads, inTx(ctx))
	i, hook := len(p.reads)-1, p.onRead
	p.mu.Unlock()
	if hook != nil {
		hook(i)
	}
	return s, err
}

func (p *fakeProvider) set(fn func(*Settings)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	fn(&p.s)
}

// mutableSource is a Source whose providers a test adds and removes after
// everything was built.
type mutableSource struct {
	mu        sync.Mutex
	providers []Provider
	err       error
}

func (m *mutableSource) source(context.Context) ([]Provider, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]Provider(nil), m.providers...), m.err
}

func (m *mutableSource) put(ps ...Provider) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.providers = ps
}

func (m *mutableSource) fail(err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.err = err
}

type world struct {
	db     *inmem.Store
	src    *mutableSource
	tx     *recordingTx
	logins *Logins
	auth   *authn.Authenticator
	pub    Publisher
}

// newWorld builds the registry, Logins, a real authenticator and the
// publisher over an empty in-memory store, as internal/app does, with an
// auto-join group everyone and a SAML source that has no provider yet.
func newWorld(t *testing.T) world {
	t.Helper()
	db := inmem.New()
	if err := db.Groups().Create(t.Context(), model.Group{Name: "everyone", AutoJoin: true}); err != nil {
		t.Fatal(err)
	}
	src := &mutableSource{}
	reg := NewRegistry()
	if err := reg.AddSource(accessapi.ExternalSAML, src.source); err != nil {
		t.Fatal(err)
	}
	logins := &Logins{Registry: reg, Store: db}
	rtx := &recordingTx{inner: db}
	auth, err := authn.NewAuthenticator(db.Users(), db.Settings(), authn.Options{
		Hash: cheap, Groups: db.Groups(), External: logins, Tx: rtx, Guard: db.Projects().Guard,
	})
	if err != nil {
		t.Fatal(err)
	}
	return world{db: db, src: src, tx: rtx, logins: logins, auth: auth, pub: Publisher{Logins: logins, Auth: auth}}
}

// provider returns an enabled auto-create provider of corp at revision r1.
func provider() *fakeProvider {
	return &fakeProvider{ref: corp, s: Settings{
		Enabled: true, Revision: "r1", AutoCreate: true, SyncGroups: true,
	}}
}

func assertion(name string) accessapi.ExternalAssertion {
	return accessapi.ExternalAssertion{
		Provider: corp, Username: name, Subject: "subject-" + name, Email: name + "@idp.example", Revision: "r1",
	}
}

func (w world) user(t *testing.T, name string) (model.User, bool) {
	t.Helper()
	u, err := w.db.Users().Get(t.Context(), name)
	if errors.Is(err, kernel.ErrNotFound) {
		return model.User{}, false
	}
	if err != nil {
		t.Fatal(err)
	}
	return u, true
}

func (w world) switchOff(t *testing.T) {
	t.Helper()
	if err := w.db.Settings().Put(t.Context(), settings.SettingBasicAuthEnabled, false); err != nil {
		t.Fatal(err)
	}
	w.auth.ForgetPolicies()
}

func (w world) switchOn(t *testing.T) bool {
	t.Helper()
	on, err := authn.BasicAuthEnabled(t.Context(), w.db.Settings())
	if err != nil {
		t.Fatal(err)
	}
	return on
}

func (w world) addUser(t *testing.T, u model.User, password string) {
	t.Helper()
	if password != "" {
		h, err := authn.HashPasswordWith(cheap, password)
		if err != nil {
			t.Fatal(err)
		}
		u.PasswordHash = h
	}
	if err := w.db.Users().Create(t.Context(), u); err != nil {
		t.Fatal(err)
	}
}
