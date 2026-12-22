package httpsso

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/configdoc"
	platformmem "github.com/weaveplatform/artifactweave/internal/platform/store/inmem"
	"github.com/weaveplatform/artifactweave/internal/platform/tx/memtx"
)

func ptr[T any](v T) *T { return &v }

func newService(t *testing.T) (Service, configdoc.ConfigStore) {
	t.Helper()
	db := memtx.New()
	configs := platformmem.New(db).Configs()
	return Service{
		Configs: configs, Tx: db, Guard: func(context.Context) error { return nil },
		Now: func() time.Time { return time.Unix(1, 0) }, TrustedProxies: func() int { return 1 },
	}, configs
}

func second[T any](_ T, err error) error { return err }

// spellings returns a header name as written canonically, in lower case and
// with "_" for "-", which must all be judged alike.
func spellings(name string) []string {
	return []string{
		name, strings.ToLower(name), strings.ToUpper(name),
		strings.ReplaceAll(name, "-", "_"), strings.ReplaceAll(strings.ToLower(name), "-", "_"),
	}
}

func TestUnitHTTPSSOHeaderNames(t *testing.T) {
	refused := []string{
		"Authorization", "Proxy-Authorization", "Cookie", "Host", "X-JFrog-Art-Api", "X-Api-Key", "X-NuGet-ApiKey",
		"Forwarded", "X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto", "X-Forwarded-Anything",
		"Connection", "Upgrade", "Te", "Trailer", "Transfer-Encoding", "Keep-Alive", "Content-Length",
	}
	for _, name := range refused {
		for _, spelled := range spellings(name) {
			err := Validate(accessapi.HTTPSSOConfig{RemoteUserRequestVariable: spelled})
			var invalid *accessapi.HTTPSSOInvalid
			if !errors.As(err, &invalid) || invalid.Field != FieldVariable || !strings.HasPrefix(err.Error(), FieldVariable+":") ||
				!errors.Is(err, kernel.ErrInvalid) {
				t.Errorf("%q: %v, want a refusal naming %s", spelled, err, FieldVariable)
			}
		}
	}
	accepted := []string{
		"REMOTE_USER", "Remote-User", "remote_user", "X-Remote-User", "X-Auth-Request-User", "X-Forwarded", "X-Forwarded2",
		"A", "!#$%&'*+-.^_`|~", strings.Repeat("a", 128),
	}
	for _, name := range accepted {
		if err := Validate(accessapi.HTTPSSOConfig{RemoteUserRequestVariable: name}); err != nil {
			t.Errorf("%q: %v, want accepted", name, err)
		}
	}
	for _, name := range []string{"", "Remote User", "Remote:User", "Remote\tUser", "Remote\x00User", "Rémote", "a(b)", strings.Repeat("a", 129)} {
		if err := Validate(accessapi.HTTPSSOConfig{RemoteUserRequestVariable: name}); err == nil {
			t.Errorf("%q: accepted", name)
		}
	}
}

func TestUnitDefaultsAndReplace(t *testing.T) {
	svc, configs := newService(t)
	ctx := t.Context()
	want := accessapi.HTTPSSOConfig{AutoCreateUser: true, RemoteUserRequestVariable: "REMOTE_USER"}
	if got, err := svc.Get(ctx); err != nil || got != want {
		t.Fatalf("read before any write: %+v, %v", got, err)
	}
	if _, err := configs.Get(ctx, configdoc.ConfigHTTPSSO, Key); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatal("a read wrote a document:", err)
	}
	put, err := svc.Put(ctx, accessapi.HTTPSSOChange{Proxied: ptr(true), RemoteUserRequestVariable: ptr("X-Remote-User")})
	if err != nil {
		t.Fatal(err)
	}
	// A PUT replaces: fields the change leaves out take their defaults.
	if want := (accessapi.HTTPSSOConfig{Proxied: true, AutoCreateUser: true, RemoteUserRequestVariable: "X-Remote-User"}); put != want {
		t.Fatalf("put %+v, want %+v", put, want)
	}
	if got, _ := svc.Get(ctx); got != put {
		t.Fatalf("read %+v, want %+v", got, put)
	}
	d, err := configs.Get(ctx, configdoc.ConfigHTTPSSO, Key)
	if err != nil || !d.Enabled || !d.Updated.Equal(time.Unix(1, 0)) {
		t.Fatalf("stored enabled=%v updated=%v, %v: Enabled must mirror http_sso_proxied and Updated the clock", d.Enabled, d.Updated, err)
	}
	again, err := svc.Put(ctx, accessapi.HTTPSSOChange{})
	if err != nil || again != Defaults() {
		t.Fatalf("a PUT of nothing must restore the defaults: %+v, %v", again, err)
	}
	if d, _ = configs.Get(ctx, configdoc.ConfigHTTPSSO, Key); d.Enabled {
		t.Fatal("Enabled stayed on")
	}
	if _, err := svc.Put(ctx, accessapi.HTTPSSOChange{RemoteUserRequestVariable: ptr("Authorization")}); err == nil {
		t.Fatal("a refused name was stored")
	}
	if got, _ := svc.Get(ctx); got != Defaults() {
		t.Fatalf("a refused PUT changed the settings: %+v", got)
	}
}

func TestUnitPlanAndApply(t *testing.T) {
	svc, _ := newService(t)
	ctx := t.Context()
	ch := accessapi.HTTPSSOChange{SyncLDAPGroups: ptr(true)}
	if out, err := svc.Plan(ctx, ch); err != nil || out != accessapi.HTTPSSOCreated {
		t.Fatalf("plan on nothing: %v, %v", out, err)
	}
	if got, _ := svc.Get(ctx); got != Defaults() {
		t.Fatal("a plan wrote")
	}
	if out, err := svc.Apply(ctx, ch); err != nil || out != accessapi.HTTPSSOCreated {
		t.Fatalf("apply on nothing: %v, %v", out, err)
	}
	first, err := svc.Snapshot(ctx)
	if err != nil || !first.Stored || !first.SyncGroups || !first.AutoCreate || first.Variable != "REMOTE_USER" || first.Revision == "" {
		t.Fatalf("snapshot %+v, %v", first, err)
	}
	// A second apply of the same change keeps the revision.
	if out, err := svc.Apply(ctx, ch); err != nil || out != accessapi.HTTPSSOUnchanged {
		t.Fatalf("second apply: %v, %v", out, err)
	}
	if again, _ := svc.Snapshot(ctx); again != first {
		t.Fatalf("an unchanged apply moved the snapshot: %+v vs %+v", again, first)
	}
	// A change keeps what it omits.
	out, err := svc.Apply(ctx, accessapi.HTTPSSOChange{AutoCreateUser: ptr(false), Proxied: ptr(true)})
	if err != nil || out != accessapi.HTTPSSOUpdated {
		t.Fatalf("update: %v, %v", out, err)
	}
	got, _ := svc.Snapshot(ctx)
	if !got.Enabled || got.AutoCreate || !got.SyncGroups || got.ProfileUpdatable || got.Revision == first.Revision {
		t.Fatalf("snapshot after update %+v", got)
	}
	if _, err := svc.Apply(ctx, accessapi.HTTPSSOChange{RemoteUserRequestVariable: ptr("Cookie")}); err == nil {
		t.Fatal("a refused name was applied")
	}
	if _, err := svc.Plan(ctx, accessapi.HTTPSSOChange{RemoteUserRequestVariable: ptr("")}); err == nil {
		t.Fatal("an empty name was planned")
	}
	if after, _ := svc.Snapshot(ctx); after != got {
		t.Fatal("a refused change moved the snapshot")
	}
}

func TestUnitSnapshotDefaultsAndRefusals(t *testing.T) {
	svc, _ := newService(t)
	empty, err := svc.Snapshot(t.Context())
	if err != nil || empty != (Snapshot{AutoCreate: true, Variable: "REMOTE_USER"}) {
		t.Fatalf("snapshot before any write: %+v, %v", empty, err)
	}
	if _, err := (Service{Configs: svc.Configs}).Snapshot(t.Context()); !errors.Is(err, kernel.ErrStore) {
		t.Fatal("a snapshot without a transaction:", err)
	}
	failure := errors.New("guard failure")
	svc.Guard = func(context.Context) error { return failure }
	if _, err := svc.Snapshot(t.Context()); !errors.Is(err, failure) {
		t.Fatal(err)
	}
}

var errStore = errors.New("store failure")

type failingConfigs struct {
	configdoc.ConfigStore
	op string
}

func (f failingConfigs) Get(ctx context.Context, k configdoc.ConfigKind, key string) (configdoc.ConfigDocument, error) {
	if f.op == "get" {
		return configdoc.ConfigDocument{}, errStore
	}
	return f.ConfigStore.Get(ctx, k, key) //nolint:wrapcheck // test double
}

func (f failingConfigs) Put(ctx context.Context, d configdoc.ConfigDocument) error {
	if f.op == "put" {
		return errStore
	}
	return f.ConfigStore.Put(ctx, d) //nolint:wrapcheck // test double
}

type failingReader struct{}

func (failingReader) Read([]byte) (int, error) { return 0, errStore }

func TestUnitStoreFailures(t *testing.T) {
	ctx := t.Context()
	for _, op := range []string{"get", "put", "random"} {
		t.Run(op, func(t *testing.T) {
			svc, configs := newService(t)
			if _, err := svc.Put(ctx, accessapi.HTTPSSOChange{}); err != nil {
				t.Fatal(err)
			}
			svc.Configs = failingConfigs{ConfigStore: configs, op: op}
			if op == "random" {
				svc.Random = failingReader{}
			}
			ch := accessapi.HTTPSSOChange{Proxied: ptr(true)}
			errs := []error{
				second(svc.Get(ctx)), second(svc.Snapshot(ctx)), second(svc.Put(ctx, ch)),
				second(svc.Plan(ctx, ch)), second(svc.Apply(ctx, ch)),
			}
			if !errors.Is(errors.Join(errs...), errStore) {
				t.Fatalf("no operation reported the failure: %v", errs)
			}
		})
	}
}

func TestUnitCorruptDocuments(t *testing.T) {
	ctx := t.Context()
	svc, configs := newService(t)
	if err := configs.Put(ctx, configdoc.ConfigDocument{
		Kind: configdoc.ConfigHTTPSSO, Key: Key, Document: []byte("{"),
	}); err != nil {
		t.Fatal(err)
	}
	for _, err := range []error{second(svc.Get(ctx)), second(svc.Snapshot(ctx)), second(svc.Plan(ctx, accessapi.HTTPSSOChange{}))} {
		if !errors.Is(err, kernel.ErrStore) {
			t.Fatal(err)
		}
	}
	// A document under any key but "default" is not the singleton.
	good, err := json.Marshal(document{RemoteUserRequestVariable: "REMOTE_USER"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := decode(configdoc.ConfigDocument{Key: "other", Document: good}); !errors.Is(err, kernel.ErrStore) {
		t.Fatal(err)
	}
}
