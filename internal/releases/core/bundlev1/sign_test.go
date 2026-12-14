package bundlev1

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/armor"
	"github.com/ProtonMail/go-crypto/openpgp/eddsa"
	"github.com/ProtonMail/go-crypto/openpgp/packet"
	"github.com/go-jose/go-jose/v4"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/signing"
)

const testPassphrase = "sign-passphrase-91c2"

// lockedKey is an Ed25519 OpenPGP pair whose private half testPassphrase
// unlocks, and the entity of its public half.
func lockedKey(t *testing.T) (public, private string, entity *openpgp.Entity) {
	t.Helper()
	e, err := openpgp.NewEntity("rb", "", "rb@example.invalid", &packet.Config{Algorithm: packet.PubKeyAlgoEdDSA})
	if err != nil {
		t.Fatal(err)
	}
	armoured := func(blockType string, serialize func(*bytes.Buffer) error) string {
		var raw, out bytes.Buffer
		if err := serialize(&raw); err != nil {
			t.Fatal(err)
		}
		w, err := armor.Encode(&out, blockType, nil)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write(raw.Bytes())
		_ = w.Close()
		return out.String()
	}
	public = armoured(openpgp.PublicKeyType, func(b *bytes.Buffer) error { return e.Serialize(b) })
	if err := e.EncryptPrivateKeys([]byte(testPassphrase), nil); err != nil {
		t.Fatal(err)
	}
	private = armoured(openpgp.PrivateKeyType, func(b *bytes.Buffer) error { return e.SerializePrivateWithoutSigning(b, nil) })
	ring, err := openpgp.ReadArmoredKeyRing(strings.NewReader(public))
	if err != nil {
		t.Fatal(err)
	}
	return public, private, ring[0]
}

// fakeRepos answers the repositories it holds and kernel.ErrNotFound
// otherwise.
type fakeRepos map[string]repo.Config

func (f fakeRepos) Get(_ context.Context, key string) (repo.Config, error) {
	c, ok := f[key]
	if !ok {
		return repo.Config{}, kernel.ErrNotFound
	}
	return c, nil
}

// enqueued records the work asked for, and fails when err is set.
type enqueued struct {
	keys     []string
	payloads []string
	err      error
}

func (e *enqueued) Enqueue(_ context.Context, kind, key string, payload []byte) error {
	if e.err != nil {
		return e.err
	}
	if kind != StoreKind {
		return errors.New("unexpected kind " + kind)
	}
	e.keys, e.payloads = append(e.keys, key), append(e.payloads, string(payload))
	return nil
}

// signing is a fixture whose service signs with a passphrase-locked
// default key; keys is the key store, empty until addKey.
type signingFixture struct {
	fixture
	keys   accessapi.BundleSigningKeys
	work   *enqueued
	entity *openpgp.Entity
	public string
}

func newSigning(t *testing.T, withKey bool) signingFixture {
	t.Helper()
	f := signingFixture{fixture: newFixture(t), work: &enqueued{}}
	f.keys = accesstest.New(t).API().BundleSigningKeys
	f.svc.Keys, f.svc.Work = signing.Keys{Store: f.keys}, f.work
	f.svc.Repositories = fakeRepos{
		"release-bundles": {Key: "release-bundles", Class: repo.Local, PackageType: repo.ReleaseBundles},
		"rb-federated":    {Key: "rb-federated", Class: repo.Federated, PackageType: repo.ReleaseBundles},
		"rb-remote":       {Key: "rb-remote", Class: repo.Remote, PackageType: repo.ReleaseBundles},
		"libs":            {Key: "libs", Class: repo.Local, PackageType: repo.Generic},
	}
	if withKey {
		public, private, entity := lockedKey(t)
		if _, err := f.keys.Add(t.Context(), accessapi.BundleSigningKey{
			Alias: "rb-key", PublicKey: public, PrivateKey: private, Passphrase: testPassphrase,
		}); err != nil {
			t.Fatal(err)
		}
		f.entity, f.public = entity, public
	}
	return f
}

// Sign records SIGNED with the digest of the canonical manifest, a
// detached signature and JWS that verify with the key's public half, the
// default storing repository, and one store work item naming the version.
func TestUnitServiceSign(t *testing.T) {
	f := newSigning(t, true)
	ctx := admin(t)
	if _, err := f.svc.Create(ctx, "app", "1", "", content("both")); err != nil {
		t.Fatal(err)
	}
	open, err := f.svc.Get(ctx, "app", "1")
	if err != nil {
		t.Fatal(err)
	}
	v, err := f.svc.Sign(ctx, "app", "1", nil, testPassphrase)
	if err != nil {
		t.Fatal(err)
	}
	canonical := signing.Canonical(open.Bundle, open.Artifacts)
	b := v.Bundle
	if b.State != model.BundleSigned || b.ManifestSHA256 != signing.Digest(canonical) ||
		b.SigningKeyAlias != "rb-key" || b.StoringRepository != DefaultStoringRepository || b.SignedAt.IsZero() {
		t.Fatalf("signed = %+v", b)
	}
	stored, err := f.store.Bundles().Get(ctx, "app", "1")
	if err != nil || stored.ManifestJWS != b.ManifestJWS || string(stored.Signature) != string(b.Signature) ||
		stored.State != model.BundleSigned || stored.Description != "d" {
		t.Fatalf("stored = %+v, %v", stored, err)
	}
	if _, err := openpgp.CheckArmoredDetachedSignature(openpgp.EntityList{f.entity},
		bytes.NewReader(canonical), bytes.NewReader(b.Signature), nil); err != nil {
		t.Fatalf("the signature does not verify: %v", err)
	}
	obj, err := jose.ParseSigned(b.ManifestJWS, []jose.SignatureAlgorithm{jose.EdDSA})
	if err != nil {
		t.Fatal(err)
	}
	payload, err := obj.Verify(ed25519.PublicKey(f.entity.PrimaryKey.PublicKey.(*eddsa.PublicKey).X))
	if err != nil {
		t.Fatalf("the JWS does not verify: %v", err)
	}
	if kid := obj.Signatures[0].Header.KeyID; kid != "rb-key" {
		t.Fatalf("kid = %q", kid)
	}
	var claims signing.JWSClaims
	if err := json.Unmarshal(payload, &claims); err != nil {
		t.Fatal(err)
	}
	if claims.ID != "app/1" || claims.Type != "SOURCE" || claims.Signature != string(b.Signature) ||
		len(claims.Artifacts) != 2 || claims.Artifacts[0].RepoPath != "libs/a.jar" || claims.Description != "d" {
		t.Fatalf("claims = %+v", claims)
	}
	if len(f.work.keys) != 1 || f.work.keys[0] != "app/1" || f.work.payloads[0] != `{"name":"app","version":"1"}` {
		t.Fatalf("work = %+v", f.work)
	}
	for _, p := range f.work.payloads {
		if strings.Contains(p, testPassphrase) {
			t.Fatal("a work item carries the passphrase")
		}
	}

	// Signing a signed version, and updating it, is refused.
	if _, err := f.svc.Sign(ctx, "app", "1", nil, ""); !errors.Is(err, ErrSigned) {
		t.Fatalf("second sign = %v", err)
	}
	if _, err := f.svc.Update(ctx, "app", "1", content("a")); !errors.Is(err, ErrSigned) {
		t.Fatalf("update of a signed version = %v", err)
	}
	if _, err := f.svc.Sign(ctx, "app", "9", nil, ""); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("unknown version = %v", err)
	}
}

// Without a default key, with a passphrase that does not unlock it, and
// with a storing repository that is missing, remote or of another type,
// Sign is refused, the version stays OPEN and no work is asked for. A
// federated releasebundles repository is accepted, and the body's choice
// wins over the version's.
func TestUnitServiceSignRefusals(t *testing.T) {
	ctx := admin(t)
	none := newSigning(t, false)
	if _, err := none.svc.Create(ctx, "app", "1", "", content("a")); err != nil {
		t.Fatal(err)
	}
	if _, err := none.svc.Sign(ctx, "app", "1", nil, ""); !errors.Is(err, ErrNoSigningKey) ||
		err.Error() != "no signing key is configured" {
		t.Fatalf("no key = %v", err)
	}

	f := newSigning(t, true)
	c := content("a")
	c.StoringRepository = "libs"
	if _, err := f.svc.Create(ctx, "app", "1", "", c); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		storing    *string
		passphrase string
		want       string
	}{
		"wrong passphrase": {new("release-bundles"), "wrong", "the passphrase does not unlock the signing key"},
		"version's repo":   {nil, testPassphrase, `storing repository "libs" is not a release bundles repository`},
		"missing":          {new("absent"), testPassphrase, `storing repository "absent" is not a release bundles repository`},
		"remote":           {new("rb-remote"), testPassphrase, `storing repository "rb-remote" is not a release bundles repository`},
	} {
		_, err := f.svc.Sign(ctx, "app", "1", tc.storing, tc.passphrase)
		if !errors.Is(err, kernel.ErrInvalid) || err.Error() != tc.want || strings.Contains(err.Error(), tc.passphrase+" ") {
			t.Errorf("%s = %v", name, err)
		}
	}
	for _, s := range []signingFixture{none, f} {
		if b, err := s.store.Bundles().Get(ctx, "app", "1"); err != nil || b.State != model.BundleOpen || b.ManifestSHA256 != "" {
			t.Fatalf("after refusals = %+v, %v", b, err)
		}
		if len(s.work.keys) != 0 {
			t.Fatalf("a refused sign asked for work: %v", s.work.keys)
		}
	}
	// A wrong header wins over the stored passphrase, which unlocks the
	// key; without the header the stored one signs.
	v, err := f.svc.Sign(ctx, "app", "1", new("rb-federated"), "")
	if err != nil || v.Bundle.StoringRepository != "rb-federated" {
		t.Fatalf("federated with the stored passphrase = %+v, %v", v.Bundle, err)
	}

	// A failing enqueue rolls the signing back.
	g := newSigning(t, true)
	if _, err := g.svc.Create(ctx, "app", "1", "", content("a")); err != nil {
		t.Fatal(err)
	}
	g.work.err = errors.New("queue down")
	if _, err := g.svc.Sign(ctx, "app", "1", nil, testPassphrase); !errors.Is(err, g.work.err) {
		t.Fatalf("enqueue failure = %v", err)
	}
	if b, _ := g.store.Bundles().Get(ctx, "app", "1"); b.State != model.BundleOpen {
		t.Fatalf("a failed enqueue left %s", b.State)
	}

	// Without what signing needs, the service cannot sign.
	plain := newFixture(t)
	if plain.svc.CanSign() {
		t.Fatal("a plain service can sign")
	}
	if _, err := plain.svc.Create(ctx, "app", "1", "", content("a")); err != nil {
		t.Fatal(err)
	}
	if _, err := plain.svc.Sign(ctx, "app", "1", nil, ""); !errors.Is(err, errCannotSign) {
		t.Fatalf("sign without keys = %v", err)
	}
}

// An update that lands between the read Sign signs and its write is
// found under the lock: nothing is signed, and the answer is a conflict.
func TestUnitServiceSignChanged(t *testing.T) {
	ctx := admin(t)
	f := newSigning(t, true)
	if _, err := f.svc.Create(ctx, "app", "1", "", content("both")); err != nil {
		t.Fatal(err)
	}
	keys := f.svc.Keys
	f.svc.Keys = keysThen{BundleSigner: keys, then: func() {
		if _, err := (Service{Store: f.store, Queries: f.queries}).Update(ctx, "app", "1", content("a")); err != nil {
			t.Fatal(err)
		}
	}}
	if _, err := f.svc.Sign(ctx, "app", "1", nil, testPassphrase); !errors.Is(err, ErrChanged) || !errors.Is(err, kernel.ErrConflict) {
		t.Fatalf("changed = %v", err)
	}
	f.svc.Keys = keysThen{BundleSigner: keys, then: func() {
		c := content("a")
		c.Description = "other"
		if _, err := (Service{Store: f.store, Queries: f.queries}).Update(ctx, "app", "1", c); err != nil {
			t.Fatal(err)
		}
	}}
	if _, err := f.svc.Sign(ctx, "app", "1", nil, testPassphrase); !errors.Is(err, ErrChanged) {
		t.Fatalf("changed description = %v", err)
	}
	if b, _ := f.store.Bundles().Get(ctx, "app", "1"); b.State != model.BundleOpen || len(f.work.keys) != 0 {
		t.Fatalf("a changed version was signed: %s, %v", b.State, f.work.keys)
	}
}

// An update may finish signing after the original version was deleted and its
// name reused. The final write still belongs to the project read at admission.
func TestUnitBundleUpdateRechecksProject(t *testing.T) {
	ctx := admin(t)
	f := newSigning(t, true)
	if _, err := f.svc.Create(ctx, "app", "1", "original", content("both")); err != nil {
		t.Fatal(err)
	}
	f.svc.Keys = keysThen{BundleSigner: f.svc.Keys, then: func() {
		if err := f.svc.Delete(ctx, "app", "1", false); err != nil {
			t.Fatal(err)
		}
		if _, err := f.svc.Create(ctx, "app", "1", "replacement", content("both")); err != nil {
			t.Fatal(err)
		}
	}}
	update := content("a")
	update.Sign = true
	if _, err := f.svc.Update(ctx, "app", "1", update); !errors.Is(err, kernel.ErrConflict) {
		t.Fatalf("expected project replacement conflict, got %v", err)
	}
	v, err := f.svc.Get(ctx, "app", "1")
	if err != nil || v.Bundle.State != model.BundleOpen || v.Bundle.ProjectKey != "replacement" || len(v.Artifacts) != 2 || len(f.work.keys) != 0 {
		t.Fatalf("replacement project %q state %q artifacts %d work %v err=%v", v.Bundle.ProjectKey, v.Bundle.State, len(v.Artifacts), f.work.keys, err)
	}
}

// keysThen runs then once the key is read, between Sign's read of the
// version and its transaction.
type keysThen struct {
	BundleSigner
	then func()
}

func (k keysThen) Sign(ctx context.Context, alias, passphrase string, canonical []byte) ([]byte, accessapi.BundleSigningKey, error) {
	sig, key, err := k.BundleSigner.Sign(ctx, alias, passphrase, canonical)
	k.then()
	return sig, key, err
}

// sign_immediately signs a create and an update in the transaction that
// stores them; a dry run signs nothing and asks for no work; a create
// whose signing is refused stores nothing.
func TestUnitServiceSignImmediately(t *testing.T) {
	ctx := admin(t)
	f := newSigning(t, true)
	c := content("both")
	c.Sign, c.Passphrase, c.DryRun = true, testPassphrase, true
	v, err := f.svc.Create(ctx, "app", "1", "", c)
	if err != nil || v.Bundle.State != model.BundleOpen || v.Bundle.ManifestSHA256 != "" || len(f.work.keys) != 0 {
		t.Fatalf("dry run = %+v, %v", v.Bundle, err)
	}
	c.DryRun, c.Passphrase = false, "wrong"
	if _, err := f.svc.Create(ctx, "app", "1", "", c); !errors.Is(err, kernel.ErrInvalid) {
		t.Fatalf("wrong passphrase = %v", err)
	}
	if _, err := f.store.Bundles().Get(ctx, "app", "1"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("a refused signed create stored the version: %v", err)
	}
	c.Passphrase = testPassphrase
	v, err = f.svc.Create(ctx, "app", "1", "", c)
	if err != nil || v.Bundle.State != model.BundleSigned ||
		v.Bundle.ManifestSHA256 != signing.Digest(signing.Canonical(v.Bundle, v.Artifacts)) {
		t.Fatalf("signed create = %+v, %v", v.Bundle, err)
	}
	if b, _ := f.store.Bundles().Get(ctx, "app", "1"); b.State != model.BundleSigned || b.ManifestJWS == "" {
		t.Fatalf("stored = %+v", b)
	}

	if _, err := f.svc.Create(ctx, "app", "2", "", content("both")); err != nil {
		t.Fatal(err)
	}
	u := content("a")
	u.Sign, u.Passphrase, u.Description = true, testPassphrase, "updated"
	v, err = f.svc.Update(ctx, "app", "2", u)
	if err != nil || v.Bundle.State != model.BundleSigned || targets(v) != "libs/a.jar" ||
		v.Bundle.ManifestSHA256 != signing.Digest(signing.Canonical(v.Bundle, v.Artifacts)) {
		t.Fatalf("signed update = %+v, %v", v.Bundle, err)
	}
	stored, err := f.svc.Get(ctx, "app", "2")
	if err != nil || stored.Bundle.State != model.BundleSigned || stored.Bundle.Description != "updated" || targets(stored) != "libs/a.jar" {
		t.Fatalf("stored update = %+v, %v", stored, err)
	}
	if strings.Join(f.work.keys, ",") != "app/1,app/2" {
		t.Fatalf("work = %v", f.work.keys)
	}
	u.Passphrase = "wrong"
	if _, err := f.svc.Create(ctx, "app", "3", "", content("a")); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Update(ctx, "app", "3", u); !errors.Is(err, kernel.ErrInvalid) {
		t.Fatalf("wrong passphrase on update = %v", err)
	}
	if b, _ := f.store.Bundles().Get(ctx, "app", "3"); b.State != model.BundleOpen || b.Description != "d" {
		t.Fatalf("a refused signed update changed the version: %+v", b)
	}
}
