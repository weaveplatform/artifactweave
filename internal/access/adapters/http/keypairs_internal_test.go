package accesshttp

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/port"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/terraform/terraformtest"
	artgen "github.com/weaveplatform/artifactweave/internal/platform/gen/artifactory"
	"github.com/weaveplatform/artifactweave/test/server/support"
)

// TestAccPublicKeyFile: the file name is the alias, the pair's type and pub,
// and the header quotes an alias that is not a plain token (#473).
func TestAccPublicKeyFile(t *testing.T) {
	for k, want := range map[api.Keypair]string{
		{Alias: "alpine", Type: api.KeypairRSA}: "alpine.rsa.pub",
		{Alias: "debian", Type: api.KeypairGPG}: "debian.gpg.pub",
	} {
		if got := publicKeyFile(k); got != want {
			t.Errorf("publicKeyFile(%+v) = %q, want %q", k, got, want)
		}
	}
	// The pair and the repository that signs with it are stored directly:
	// the partial is called without the router, which the create routes
	// need.
	ctx := asAdmin(context.Background())
	db := inmem.New()
	if err := db.Keys().CreateKeypair(ctx, api.Keypair{
		Name: "kp-spaced", Type: api.KeypairRSA, Alias: "my key",
		PrivateKey: "private", PublicKey: keypairPublicFixture(t),
	}); err != nil {
		t.Fatalf("create: %v", err)
	}
	if err := db.Repos().Create(ctx, *repo.Defaults(&repo.Config{
		Key: "spaced", Class: repo.Local, PackageType: repo.Alpine,
		PrimaryKeyPairRef: "kp-spaced",
	})); err != nil {
		t.Fatalf("repository: %v", err)
	}
	s := New(Deps{Store: db, Repositories: support.Repositories(db)}).Security
	res, err := s.GetKeyPairPublicKeyPerRepository(
		ctx,
		artgen.GetKeyPairPublicKeyPerRepositoryRequestObject{RepoKey: "spaced"},
	)
	if err != nil {
		t.Fatalf("a spaced alias: %v", err)
	}
	rec := httptest.NewRecorder()
	if err := res.VisitGetKeyPairPublicKeyPerRepositoryResponse(rec); err != nil {
		t.Fatal(err)
	}
	if got := rec.Header().Get("Content-Disposition"); rec.Code != http.StatusOK ||
		got != `attachment; filename="my key.rsa.pub"` {
		t.Fatalf("a spaced alias: %d %q", rec.Code, got)
	}
}

// keyCreateFails is a store whose key pair create fails with errBoom.
type keyCreateFails struct{ *inmem.Store }

func (s keyCreateFails) Keys() port.KeyStore { return failingKeyCreate{s.Store.Keys()} }

type failingKeyCreate struct{ port.KeyStore }

func (failingKeyCreate) CreateKeypair(context.Context, api.Keypair) error { return errBoom }

// TestUnitCreateKeyPairStoreFault: a store that cannot create the pair is a
// 500, never the 409 of a taken name, which would tell the caller that the
// pair is there.
func TestUnitCreateKeyPairStoreFault(t *testing.T) {
	key, err := terraformtest.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	s := New(Deps{Store: keyCreateFails{inmem.New()}}).Security
	_, err = s.CreateKeyPair(asAdmin(context.Background()), artgen.CreateKeyPairRequestObject{
		Body: &artgen.KeyPairInput{
			PairName: "kp", PairType: "GPG", Alias: "kp", PublicKey: key.Public, PrivateKey: &key.Private,
		},
	})
	if got := errStatus(err); got != http.StatusInternalServerError {
		t.Fatalf("a failed create: status %d, want 500: %v", got, err)
	}
}

// faultyRepos is the artifacts module's Repositories with the reads and
// writes named in fail failing with errBoom.
type faultyRepos struct {
	artifactsapi.Repositories
	fail map[string]bool
}

// Get fails under "get".
func (f faultyRepos) Get(ctx context.Context, key string) (repo.Config, error) {
	if f.fail["get"] {
		return repo.Config{}, errBoom
	}
	return f.Repositories.Get(ctx, key) //nolint:wrapcheck // test double
}

// Update fails under "update".
func (f faultyRepos) Update(ctx context.Context, c repo.Config) error {
	if f.fail["update"] {
		return errBoom
	}
	return f.Repositories.Update(ctx, c) //nolint:wrapcheck // test double
}

// UsingKeypair fails under "usingKeypair".
func (f faultyRepos) UsingKeypair(ctx context.Context, name string) ([]string, error) {
	if f.fail["usingKeypair"] {
		return nil, errBoom
	}
	return f.Repositories.UsingKeypair(ctx, name) //nolint:wrapcheck // test double
}

// TestAccDropKeypairRefs clears a pair from the primary, secondary and
// virtual references that name it, leaves other pairs alone, and passes on a
// failure at any step, which the delete answers 500 and undoes (#473).
func TestAccDropKeypairRefs(t *testing.T) {
	ctx := context.Background()
	db := inmem.New()
	for _, c := range []repo.Config{
		{Key: "both", Class: repo.Local, PrimaryKeyPairRef: "kp", SecondaryKeyPairRef: "kp"},
		{Key: "second", Class: repo.Local, PrimaryKeyPairRef: "other", SecondaryKeyPairRef: "kp"},
		{Key: "view", Class: repo.Virtual, PackageType: repo.Debian, KeyPair: "kp"},
		{Key: "other-view", Class: repo.Virtual, PackageType: repo.Debian, KeyPair: "other"},
	} {
		if err := db.Repos().Create(ctx, *repo.Defaults(&c)); err != nil {
			t.Fatal(err)
		}
	}
	for _, fail := range []string{"usingKeypair", "get", "update"} {
		broken := faultyRepos{
			Repositories: support.Repositories(db),
			fail:         map[string]bool{fail: true},
		}
		if err := dropKeypairRefs(ctx, broken, "kp"); !errors.Is(err, errBoom) {
			t.Errorf("%s fails: %v", fail, err)
		}
	}
	used := usedKeypair(t)
	s := New(Deps{Store: used, Repositories: faultyRepos{
		Repositories: support.Repositories(used), fail: map[string]bool{"update": true},
	}}).Security
	admin := asAdmin(ctx)
	_, err := s.DeleteKeyPair(admin, artgen.DeleteKeyPairRequestObject{KeyPairName: "kp-used"})
	if got := errStatus(err); got != http.StatusInternalServerError {
		t.Fatalf("a failed repository update: status %d, want 500: %v", got, err)
	}
	if _, err := s.GetKeyPair(
		admin,
		artgen.GetKeyPairRequestObject{KeyPairName: "kp-used"},
	); err != nil {
		t.Fatalf("the pair after the failed delete: status %d, want 200: %v", errStatus(err), err)
	}
	if err := dropKeypairRefs(ctx, support.Repositories(db), "kp"); err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string][3]string{
		"both": {"", "", ""}, "second": {"other", "", ""}, "view": {"", "", ""}, "other-view": {"", "", "other"},
	} {
		c, err := db.Repos().Get(ctx, key)
		if got := [3]string{c.PrimaryKeyPairRef, c.SecondaryKeyPairRef, c.KeyPair}; err != nil || got != want {
			t.Errorf("%s: %q, %v, want %q", key, got, err, want)
		}
	}
}

// usedKeypair is a store holding the pair kp-used and signed-local, a
// repository that signs with it, as the root's status fixture seeds them.
func usedKeypair(t *testing.T) *inmem.Store {
	t.Helper()
	ctx := context.Background()
	db := inmem.New()
	if err := db.Keys().CreateKeypair(ctx, api.Keypair{
		Name: "kp-used", Type: api.KeypairRSA, Alias: "used",
		PrivateKey: "private", PublicKey: keypairPublicFixture(t),
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Repos().Create(ctx, *repo.Defaults(&repo.Config{
		Key: "signed-local", Class: repo.Local, PrimaryKeyPairRef: "kp-used",
	})); err != nil {
		t.Fatal(err)
	}
	return db
}

// keyDeleteFails is a store whose key pair delete fails with errBoom.
type keyDeleteFails struct{ *inmem.Store }

func (s keyDeleteFails) Keys() port.KeyStore { return failingKeyDelete{s.Store.Keys()} }

type failingKeyDelete struct{ port.KeyStore }

func (failingKeyDelete) DeleteKeypair(context.Context, string) error { return errBoom }

// TestUnitDeleteKeyPairIsOneTransaction makes the delete of the pair fail
// after the artifacts module's binding cleared the repository's reference
// to it, and finds both as they were: the binding takes part in the
// delete's transaction through its context, so the cleared reference rolls
// back with it.
func TestUnitDeleteKeyPairIsOneTransaction(t *testing.T) {
	ctx := context.Background()
	db := usedKeypair(t)
	st := keyDeleteFails{db}
	s := New(Deps{Store: st, Repositories: support.Repositories(st)}).Security
	_, err := s.DeleteKeyPair(
		asAdmin(ctx),
		artgen.DeleteKeyPairRequestObject{KeyPairName: "kp-used"},
	)
	if got := errStatus(err); got != http.StatusInternalServerError {
		t.Fatalf("a failed delete: status %d, want 500: %v", got, err)
	}
	if c, err := db.Repos().
		Get(ctx, "signed-local"); err != nil ||
		c.PrimaryKeyPairRef != "kp-used" {
		t.Errorf("the reference after the failed delete: %q, %v", c.PrimaryKeyPairRef, err)
	}
	if _, err := db.Keys().Keypair(ctx, "kp-used"); err != nil {
		t.Errorf("the pair after the failed delete: %v", err)
	}
}

// updatedBeforeGuard is a store on which a repository update commits just
// before the first Guard returns, as one that held the lock would.
type updatedBeforeGuard struct {
	*inmem.Store
	update func(context.Context) error
}

func (s updatedBeforeGuard) Projects() port.ProjectStore {
	return guardAfterUpdate{s.Store.Projects(), s.update}
}

type guardAfterUpdate struct {
	port.ProjectStore
	update func(context.Context) error
}

func (p guardAfterUpdate) Guard(ctx context.Context) error { return p.update(ctx) }

// TestUnitDeleteKeyPairTakesTheRepositoryLock: the delete reads the
// references under the lock repository updates take, so it keeps an update
// it waited for and clears a reference that update made, and it changes
// nothing when it cannot take the lock (#2803).
func TestUnitDeleteKeyPairTakesTheRepositoryLock(t *testing.T) {
	ctx := context.Background()
	req := artgen.DeleteKeyPairRequestObject{KeyPairName: "kp-used"}
	db := usedKeypair(t)
	st := updatedBeforeGuard{db, func(ctx context.Context) error {
		c, err := db.Repos().Get(ctx, "signed-local")
		if err != nil {
			return err
		}
		c.Description, c.SecondaryKeyPairRef = "updated", "kp-used"
		return db.Repos().Update(ctx, c)
	}}
	s := New(Deps{Store: st, Repositories: support.Repositories(db)}).Security
	if _, err := s.DeleteKeyPair(asAdmin(ctx), req); err != nil {
		t.Fatal(err)
	}
	c, err := db.Repos().Get(ctx, "signed-local")
	if err != nil || c.Description != "updated" || c.PrimaryKeyPairRef != "" || c.SecondaryKeyPairRef != "" {
		t.Errorf("after the delete: %q %q %q, %v", c.Description, c.PrimaryKeyPairRef, c.SecondaryKeyPairRef, err)
	}

	db = usedKeypair(t)
	st = updatedBeforeGuard{db, func(context.Context) error { return errBoom }}
	s = New(Deps{Store: st, Repositories: support.Repositories(db)}).Security
	if _, err := s.DeleteKeyPair(asAdmin(ctx), req); errStatus(err) != http.StatusInternalServerError {
		t.Errorf("without the lock: status %d, want 500: %v", errStatus(err), err)
	}
	if c, err := db.Repos().Get(ctx, "signed-local"); err != nil || c.PrimaryKeyPairRef != "kp-used" {
		t.Errorf("the reference without the lock: %q, %v", c.PrimaryKeyPairRef, err)
	}
	if _, err := db.Keys().Keypair(ctx, "kp-used"); err != nil {
		t.Errorf("the pair without the lock: %v", err)
	}
}

func keypairPublicFixture(t *testing.T) string {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 1024)
	if err != nil {
		t.Fatal(err)
	}
	public, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: public}))
}

// TestAccKeyPairPublicKeyFaults: the by-name public half answers 500 when
// the key store cannot be read, never the 404 jf reports as no signing key
// configured, and 501 without a store (#2514).
func TestAccKeyPairPublicKeyFaults(t *testing.T) {
	ctx := asAdmin(context.Background())
	req := artgen.GetKeyPairPublicKeyRequestObject{KeyPairName: "kp-used"}
	st := keysFaultStore{Store: usedKeypair(t), read: true}
	s := New(Deps{Store: st, Repositories: support.Repositories(st.Store)}).Security
	if _, err := s.GetKeyPairPublicKey(ctx, req); errStatus(err) != http.StatusInternalServerError {
		t.Errorf("an unreadable key store: status %d: %v", errStatus(err), err)
	}
	if _, err := New(Deps{}).Security.GetKeyPairPublicKey(ctx, req); errStatus(err) != http.StatusNotImplemented {
		t.Errorf("no store: status %d: %v", errStatus(err), err)
	}
}
