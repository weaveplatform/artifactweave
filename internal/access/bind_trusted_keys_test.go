package access_test

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"reflect"
	"testing"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/armor"
	"github.com/ProtonMail/go-crypto/openpgp/packet"

	"github.com/weaveplatform/artifactweave/internal/access"
	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// TestUnitTrustedKeysBinding: API().TrustedKeys and TrustedKeysOf add,
// ensure, list, find by alias, verify and delete over the store, with the
// service's errors matching the contract's sentinels and each key's type.
func TestUnitTrustedKeysBinding(t *testing.T) {
	cfg := &packet.Config{Algorithm: packet.PubKeyAlgoEdDSA}
	e, err := openpgp.NewEntity("edge", "", "edge@example.invalid", cfg)
	if err != nil {
		t.Fatal(err)
	}
	var pub bytes.Buffer
	w, err := armor.Encode(&pub, openpgp.PublicKeyType, nil)
	if err != nil {
		t.Fatal(err)
	}
	must(t, e.Serialize(w))
	must(t, w.Close())
	message := []byte("manifest")
	var sig bytes.Buffer
	must(t, openpgp.ArmoredDetachSign(&sig, e, bytes.NewReader(message), nil))

	ecKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ecDER, err := x509.MarshalPKIXPublicKey(&ecKey.PublicKey)
	if err != nil {
		t.Fatal(err)
	}

	world := newWorld(t)
	ctx := t.Context()
	for name, tk := range map[string]accessapi.TrustedKeys{
		"API": world.api.TrustedKeys, "TrustedKeysOf": access.TrustedKeysOf(world.st),
	} {
		t.Run(name, func(t *testing.T) {
			k, err := tk.Add(ctx, "edge", pub.String())
			if err != nil || k.Alias != "edge" || k.PublicKey != pub.String() || k.Kid == "" || k.Type != "GPG" {
				t.Fatalf("Add = %+v, %v", k, err)
			}
			if _, err := tk.Add(ctx, "edge", pub.String()); !errors.Is(err, kernel.ErrConflict) {
				t.Errorf("Add of a taken alias: %v", err)
			}
			if _, err := tk.Add(ctx, "bad", "nope"); !errors.Is(err, kernel.ErrInvalid) {
				t.Errorf("Add of no key: %v", err)
			}
			same, added, err := tk.Ensure(ctx, "edge", pub.String())
			if err != nil || added || same != k {
				t.Errorf("Ensure of the same key = %+v, %v, %v", same, added, err)
			}
			list, err := tk.List(ctx)
			if err != nil || !reflect.DeepEqual(list, []accessapi.TrustedKey{k}) {
				t.Errorf("List = %+v, %v", list, err)
			}
			found, key, err := tk.ByAlias(ctx, "edge")
			if err != nil || found != k || key != nil {
				t.Errorf("ByAlias = %+v, %v, %v; want the OpenPGP key and no public key", found, key, err)
			}
			if _, _, err := tk.ByAlias(ctx, "Edge"); !errors.Is(err, kernel.ErrNotFound) {
				t.Errorf("ByAlias in another case: %v", err)
			}
			ecText := string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: ecDER}))
			ec, err := tk.Add(ctx, "evidence", ecText)
			if err != nil || ec.Type != "ECDSA" {
				t.Fatalf("Add of an EC key = %+v, %v", ec, err)
			}
			found, key, err = tk.ByAlias(ctx, "evidence")
			if got, ok := key.(*ecdsa.PublicKey); err != nil || found != ec || !ok || !got.Equal(&ecKey.PublicKey) {
				t.Errorf("ByAlias of an EC key = %+v, %T, %v; want the key that was added", found, key, err)
			}
			must(t, tk.Delete(ctx, ec.Kid))
			signer, err := tk.Verify(ctx, message, sig.Bytes())
			if err != nil || signer != k {
				t.Errorf("Verify = %+v, %v", signer, err)
			}
			if _, err := tk.Verify(ctx, []byte("altered"), sig.Bytes()); !errors.Is(err, kernel.ErrInvalid) {
				t.Errorf("Verify of altered bytes: %v", err)
			}
			must(t, tk.Delete(ctx, k.Kid))
			if err := tk.Delete(ctx, k.Kid); !errors.Is(err, kernel.ErrNotFound) {
				t.Errorf("Delete of an unknown kid: %v", err)
			}
		})
	}

	canceled := canceledContext(ctx)
	_, err = access.TrustedKeysOf(world.st).List(canceled)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("List with a canceled context = %v, want the store's context.Canceled", err)
	}
}
