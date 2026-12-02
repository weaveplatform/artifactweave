package signing

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/ProtonMail/go-crypto/openpgp/packet"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// TestUnitUploadNormalise: the wrapped key wins over the flat fields, the
// flat fields serve without one, and vault_data or a missing alias, public
// key or private key is refused as kernel.ErrInvalid.
func TestUnitUploadNormalise(t *testing.T) {
	full := KeyPair{Alias: "a", PublicKey: "pub", PrivateKey: "priv", Passphrase: "p"}
	flat := KeyPair{Alias: "flat", PublicKey: "fpub", PrivateKey: "fpriv"}
	if k, err := (Upload{Key: &full, Flat: flat}).Normalise(); err != nil || k != full {
		t.Fatalf("wrapped = %+v, %v", k, err)
	}
	if k, err := (Upload{Flat: flat}).Normalise(); err != nil || k != flat {
		t.Fatalf("flat = %+v, %v", k, err)
	}
	for name, u := range map[string]Upload{
		"vault":          {Key: &KeyPair{Alias: "v"}, Vault: true},
		"no alias":       {Flat: KeyPair{PublicKey: "pub", PrivateKey: "priv"}},
		"no public key":  {Key: &KeyPair{Alias: "a", PrivateKey: "priv"}},
		"no private key": {Flat: KeyPair{Alias: "a", PublicKey: "pub"}},
		"empty":          {},
	} {
		if _, err := u.Normalise(); !errors.Is(err, kernel.ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// scriptedPropagator answers a scripted report or error and records the
// aliases it was asked for.
type scriptedPropagator struct {
	report  Report
	err     error
	aliases []string
}

func (p *scriptedPropagator) Propagate(_ context.Context, aliases []string) (Report, error) {
	p.aliases = append(p.aliases, aliases...)
	return p.report, p.err
}

func pairOf(k pgpKey, alias string) KeyPair {
	return KeyPair{Alias: alias, PublicKey: k.public, PrivateKey: k.private, Passphrase: k.passphrase}
}

// TestUnitKeysUpload: both forms store the key and answer
// PROPAGATION_NOT_REQUESTED; the first key becomes the default and
// set_as_default moves it. A taken alias and a pair that does not match are
// refused with the reason alone. Propagation with no edge reports FAILURE,
// and with fail_on_propagation_failure stores nothing and is refused with
// the report's message.
func TestUnitKeysUpload(t *testing.T) {
	locked, unlocked := rsaKeys(t)
	ctx := t.Context()
	store := accesstest.New(t).API().BundleSigningKeys
	s := Keys{Store: store}

	r, err := s.Upload(ctx, Upload{Key: new(pairOf(locked, "wrapped"))})
	if err != nil || r.Status != StatusNotRequested || r.Message != "" {
		t.Fatalf("wrapped upload = %+v, %v", r, err)
	}
	r, err = s.Upload(ctx, Upload{Flat: pairOf(unlocked, "flat")})
	if err != nil || r.Status != StatusNotRequested {
		t.Fatalf("flat upload = %+v, %v", r, err)
	}
	defaultIs(t, s, "wrapped")
	k, err := s.Get(ctx, "wrapped")
	if err != nil || k.PrivateKey != locked.private || k.Passphrase != "correct horse" {
		t.Fatalf("stored key = %q, %v", k.Alias, err)
	}

	edKey := newPGPKey(t, packet.PubKeyAlgoEdDSA, "")
	_, err = s.Upload(ctx, Upload{Flat: pairOf(edKey, "ed"), SetAsDefault: true})
	must(t, err)
	defaultIs(t, s, "ed")

	_, err = s.Upload(ctx, Upload{Flat: pairOf(edKey, "flat")})
	if !errors.Is(err, kernel.ErrInvalid) || err.Error() != `the alias "flat" is already taken` {
		t.Fatalf("taken alias = %v", err)
	}
	mismatched := pairOf(locked, "mismatched")
	mismatched.PublicKey = unlocked.public
	_, err = s.Upload(ctx, Upload{Key: &mismatched})
	if !errors.Is(err, kernel.ErrInvalid) || strings.HasPrefix(err.Error(), kernel.ErrInvalid.Error()) ||
		strings.Contains(err.Error(), "correct horse") {
		t.Fatalf("mismatched pair = %v", err)
	}
	wrong := pairOf(locked, "wrong-pass")
	wrong.Passphrase = "not it"
	if _, err = s.Upload(ctx, Upload{Key: &wrong}); !errors.Is(err, kernel.ErrInvalid) ||
		strings.Contains(err.Error(), "not it") {
		t.Fatalf("wrong passphrase = %v", err)
	}

	r, err = s.Upload(ctx, Upload{Flat: pairOf(edKey, "propagated"), Propagate: true})
	if err != nil || r.Status != StatusFailure || r.Message != MessageNoEdge || len(r.Details) != 0 {
		t.Fatalf("propagation with no edge = %+v, %v", r, err)
	}
	if _, err := s.Get(ctx, "propagated"); err != nil {
		t.Fatalf("key not stored: %v", err)
	}
	_, err = s.Upload(ctx, Upload{Flat: pairOf(edKey, "required"), Propagate: true, FailOnPropagationFailure: true})
	if !errors.Is(err, kernel.ErrInvalid) || err.Error() != "the key was not stored: "+MessageNoEdge {
		t.Fatalf("required propagation = %v", err)
	}
	if _, err := s.Get(ctx, "required"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("key stored after failed propagation: %v", err)
	}
	keys, err := s.List(ctx)
	if err != nil || len(keys) != 4 {
		t.Fatalf("List = %d keys, %v", len(keys), err)
	}
}

func defaultIs(t *testing.T, s Keys, alias string) {
	t.Helper()
	k, err := s.Default(t.Context())
	if err != nil || k.Alias != alias || !k.IsDefault {
		t.Fatalf("default = %q, %v; want %q", k.Alias, err, alias)
	}
}

// TestUnitKeysUploadPropagator: a bound propagator is asked for the new
// key and its report answered. When it fails and the upload requires
// propagation, the key is taken back out and the upload refused; an error
// without that requirement keeps the key and passes through.
func TestUnitKeysUploadPropagator(t *testing.T) {
	ctx := t.Context()
	edKey := newPGPKey(t, packet.PubKeyAlgoEdDSA, "")
	store := accesstest.New(t).API().BundleSigningKeys
	ok := &scriptedPropagator{report: Report{Status: StatusSuccess, Details: []ReportDetail{{JPDID: "e1", Status: StatusSuccess}}}}
	r, err := Keys{Store: store, Propagator: ok}.Upload(ctx, Upload{Flat: pairOf(edKey, "a"), Propagate: true})
	if err != nil || r.Status != StatusSuccess || len(r.Details) != 1 || len(ok.aliases) != 1 || ok.aliases[0] != "a" {
		t.Fatalf("propagated = %+v, %v, asked %v", r, err, ok.aliases)
	}
	failing := &scriptedPropagator{report: Report{Status: StatusPartialSuccess}}
	r, err = Keys{Store: store, Propagator: failing}.Upload(ctx, Upload{Flat: pairOf(edKey, "b"), Propagate: true})
	if err != nil || r.Status != StatusPartialSuccess {
		t.Fatalf("partial without the requirement = %+v, %v", r, err)
	}
	_, err = Keys{Store: store, Propagator: failing}.Upload(ctx,
		Upload{Flat: pairOf(edKey, "c"), Propagate: true, FailOnPropagationFailure: true})
	if !errors.Is(err, kernel.ErrInvalid) {
		t.Fatalf("partial with the requirement = %v", err)
	}
	if _, err := store.Get(ctx, "c"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("refused key kept: %v", err)
	}
	cause := errors.New("edge unreachable")
	broken := &scriptedPropagator{err: cause}
	if _, err = (Keys{Store: store, Propagator: broken}).Upload(ctx,
		Upload{Flat: pairOf(edKey, "d"), Propagate: true}); !errors.Is(err, cause) {
		t.Fatalf("propagator error = %v", err)
	}
	if _, err := store.Get(ctx, "d"); err != nil {
		t.Fatalf("key without the requirement removed: %v", err)
	}
	if _, err = (Keys{Store: store, Propagator: broken}).Upload(ctx,
		Upload{Flat: pairOf(edKey, "e"), Propagate: true, FailOnPropagationFailure: true}); !errors.Is(err, cause) {
		t.Fatalf("propagator error with the requirement = %v", err)
	}
	if _, err := store.Get(ctx, "e"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("refused key kept: %v", err)
	}
	failDelete := &deleteFails{BundleSigningKeys: store}
	if _, err = (Keys{Store: failDelete, Propagator: failing}).Upload(ctx,
		Upload{Flat: pairOf(edKey, "f"), Propagate: true, FailOnPropagationFailure: true}); !errors.Is(err, errDelete) {
		t.Fatalf("failed removal = %v", err)
	}
}

var errDelete = errors.New("store down")

// deleteFails is a key store whose Delete fails.
type deleteFails struct{ accessapi.BundleSigningKeys }

func (deleteFails) Delete(context.Context, string) error { return errDelete }

// TestUnitKeysRenameDeleteSign: rename keeps the material and the default
// flag and answers the key under its new alias; a blank or taken alias is
// refused and an unknown one is not found. Delete removes the key. Sign
// uses the default key without an alias and the named key with one.
func TestUnitKeysRenameDeleteSign(t *testing.T) {
	locked, unlocked := rsaKeys(t)
	ctx := t.Context()
	s := Keys{Store: accesstest.New(t).API().BundleSigningKeys}
	if _, _, err := s.Sign(ctx, "", "", []byte("m")); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("Sign without keys = %v", err)
	}
	_, err := s.Upload(ctx, Upload{Flat: pairOf(locked, "one")})
	must(t, err)
	_, err = s.Upload(ctx, Upload{Flat: pairOf(unlocked, "two")})
	must(t, err)

	k, err := s.Rename(ctx, "one", "renamed")
	if err != nil || k.Alias != "renamed" || !k.IsDefault || k.PrivateKey != locked.private ||
		k.Passphrase != "correct horse" {
		t.Fatalf("Rename = %q default %v, %v", k.Alias, k.IsDefault, err)
	}
	if _, err := s.Rename(ctx, "renamed", " "); !errors.Is(err, kernel.ErrInvalid) {
		t.Fatalf("blank alias = %v", err)
	}
	if _, err := s.Rename(ctx, "renamed", "two"); !errors.Is(err, kernel.ErrInvalid) ||
		err.Error() != `the alias "two" is already taken` {
		t.Fatalf("taken alias = %v", err)
	}
	if _, err := s.Rename(ctx, "missing", "x"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("unknown alias = %v", err)
	}

	sig, used, err := s.Sign(ctx, "", "", []byte("m"))
	if err != nil || used.Alias != "renamed" || len(sig) == 0 {
		t.Fatalf("Sign with the default = %q, %v", used.Alias, err)
	}
	if _, used, err = s.Sign(ctx, "two", "", []byte("m")); err != nil || used.Alias != "two" {
		t.Fatalf("Sign with an alias = %q, %v", used.Alias, err)
	}
	if _, _, err = s.Sign(ctx, "renamed", "wrong", []byte("m")); !errors.Is(err, kernel.ErrInvalid) {
		t.Fatalf("Sign with a wrong passphrase = %v", err)
	}

	must(t, s.Delete(ctx, "two"))
	if err := s.Delete(ctx, "two"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("second Delete = %v", err)
	}
}
