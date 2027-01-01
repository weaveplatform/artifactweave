package bundlev2

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/armor"
	"github.com/ProtonMail/go-crypto/openpgp/packet"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/platform/keymaterial"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
)

// fixturePassphrase locks the GPG fixture pairs; no error text or log line
// may hold it.
const fixturePassphrase = "rb-v2-passphrase-91c4"

// secretMarkers are what key material looks like in text: no refusal, log
// line or response body may hold one.
var secretMarkers = []string{
	"-----BEGIN", "PRIVATE KEY", "PGP SIGNATURE", "PGP PRIVATE", fixturePassphrase,
}

func holdsSecret(text string) string {
	for _, m := range secretMarkers {
		if strings.Contains(text, m) {
			return m
		}
	}
	return ""
}

func must(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

var (
	rsaOnce            sync.Once
	rsaFirst, rsaOther *rsa.PrivateKey
)

// rsaKeys returns two RSA 2048 keys, generated once for the package.
func rsaKeys(t testing.TB) (*rsa.PrivateKey, *rsa.PrivateKey) {
	t.Helper()
	rsaOnce.Do(func() {
		var err error
		rsaFirst, err = rsa.GenerateKey(rand.Reader, 2048)
		must(t, err)
		rsaOther, err = rsa.GenerateKey(rand.Reader, 2048)
		must(t, err)
	})
	return rsaFirst, rsaOther
}

func publicPEM(t testing.TB, key *rsa.PrivateKey) string {
	t.Helper()
	der, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	must(t, err)
	return string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))
}

// rsaPair is a key pair as the key pair API stores an uploaded RSA one.
func rsaPair(t testing.TB, name string, key *rsa.PrivateKey) accessapi.Keypair {
	t.Helper()
	der, err := x509.MarshalPKCS8PrivateKey(key)
	must(t, err)
	return accessapi.Keypair{
		Name: name, Type: accessapi.KeypairRSA, Alias: name, PublicKey: publicPEM(t, key),
		PrivateKey: string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})),
	}
}

// gpgPair is a GPG key pair locked with passphrase when it is not empty.
// cfg sets the key's creation time and lifetime; nil means now and forever.
func gpgPair(t testing.TB, name, passphrase string, cfg *packet.Config) accessapi.Keypair {
	t.Helper()
	if cfg == nil {
		cfg = &packet.Config{}
	}
	cfg.Algorithm = packet.PubKeyAlgoEdDSA
	e, err := openpgp.NewEntity("release signer", "", "signer@example.invalid", cfg)
	must(t, err)
	var public bytes.Buffer
	w, err := armor.Encode(&public, openpgp.PublicKeyType, nil)
	must(t, err)
	must(t, e.Serialize(w))
	must(t, w.Close())
	if passphrase != "" {
		must(t, e.EncryptPrivateKeys([]byte(passphrase), nil))
	}
	var private bytes.Buffer
	w, err = armor.Encode(&private, openpgp.PrivateKeyType, nil)
	must(t, err)
	must(t, e.SerializePrivateWithoutSigning(w, nil))
	must(t, w.Close())
	return accessapi.Keypair{
		Name: name, Type: accessapi.KeypairGPG, Alias: name,
		PublicKey: public.String(), PrivateKey: private.String(), Passphrase: passphrase,
	}
}

// world is a Signer over the real access module's key pairs, in memory.
type world struct {
	api    accessapi.API
	kit    *accesstest.Kit
	signer Signer
}

func newWorld(t *testing.T) world {
	t.Helper()
	kit := accesstest.New(t)
	api := kit.API()
	return world{api: api, kit: kit, signer: Signer{Keys: api.Keys, Ensurer: api.KeypairEnsurer}}
}

func (w world) store(t testing.TB, k accessapi.Keypair) accessapi.Keypair {
	t.Helper()
	stored, err := w.api.KeypairEnsurer.EnsureKeypair(t.Context(), k)
	must(t, err)
	return stored
}

func (w world) pairs(t testing.TB) []accessapi.Keypair {
	t.Helper()
	all, err := w.kit.Store().Keys().Keypairs(t.Context())
	must(t, err)
	return all
}

func fixtureStatement() Statement {
	return NewStatement(fixtureVersion(), fixtureFiles(), []Source{artifactsSource()}, Filters{})
}

// pae is the DSSE pre-authentication encoding, written out here so the
// tests do not check the signer against the library it signs with.
func pae(payload []byte) []byte {
	return fmt.Appendf(nil, "DSSEv1 %d %s %d %s", len(PayloadType), PayloadType, len(payload), payload)
}

// opened is a sealed envelope taken apart.
type opened struct {
	payload []byte
	keyID   string
	sig     []byte
}

func open(t testing.TB, sealed []byte) opened {
	t.Helper()
	var env envelope
	must(t, json.Unmarshal(sealed, &env))
	if env.PayloadType != PayloadType || len(env.Signatures) != 1 {
		t.Fatalf("envelope of type %q with %d signatures", env.PayloadType, len(env.Signatures))
	}
	payload, err := base64.StdEncoding.DecodeString(env.Payload)
	must(t, err)
	sig, err := base64.StdEncoding.DecodeString(env.Signatures[0].Sig)
	must(t, err)
	// The stored bytes are compact, with the members in this order.
	want := `{"payload":"` + env.Payload + `","payloadType":"application/vnd.in-toto+json","signatures":[{"keyid":"` +
		env.Signatures[0].KeyID + `","sig":"` + env.Signatures[0].Sig + `"}]}`
	if string(sealed) != want {
		t.Fatalf("envelope bytes:\n got %s\nwant %s", sealed, want)
	}
	return opened{payload: payload, keyID: env.Signatures[0].KeyID, sig: sig}
}

// TestUnitBundleV2SealRSAVerifies: an envelope signed by an RSA 2048 pair
// carries the statement as its payload and one 256-byte signature that
// verifies with RSASSA-PKCS1-v1_5 and SHA-256 over the pre-authentication
// encoding against the pair's public key; keyid is the pair's name.
func TestUnitBundleV2SealRSAVerifies(t *testing.T) {
	w := newWorld(t)
	key, other := rsaKeys(t)
	w.store(t, rsaPair(t, "release-rsa", key))
	st := fixtureStatement()
	for _, step := range []string{"Resolve", "Prepare"} {
		check := w.signer.Resolve
		if step == "Prepare" {
			check = w.signer.Prepare
		}
		if name, err := check(t.Context(), "release-rsa"); err != nil || name != "release-rsa" {
			t.Fatalf("%s = %q, %v", step, name, err)
		}
	}
	sealed, keyID, err := w.signer.Seal(t.Context(), "release-rsa", st)
	must(t, err)
	env := open(t, sealed)
	if keyID != "release-rsa" || env.keyID != "release-rsa" {
		t.Fatalf("keyid = %q, envelope keyid = %q; want the pair's name", keyID, env.keyID)
	}
	if want := encoded(t, st); string(env.payload) != want {
		t.Fatalf("payload:\n got %s\nwant %s", env.payload, want)
	}
	if len(env.sig) != 256 {
		t.Fatalf("signature of %d bytes, want 256", len(env.sig))
	}
	sum := sha256.Sum256(pae(env.payload))
	if err := rsa.VerifyPKCS1v15(&key.PublicKey, crypto.SHA256, sum[:], env.sig); err != nil {
		t.Fatalf("the signature does not verify against the pair's public key: %v", err)
	}
	if rsa.VerifyPKCS1v15(&other.PublicKey, crypto.SHA256, sum[:], env.sig) == nil {
		t.Fatal("the signature verifies against another key")
	}
	bare := sha256.Sum256(env.payload)
	if rsa.VerifyPKCS1v15(&key.PublicKey, crypto.SHA256, bare[:], env.sig) == nil {
		t.Fatal("the signature covers the bare payload, not its pre-authentication encoding")
	}
}

// TestUnitBundleV2SealGPGVerifies: an envelope signed by a GPG pair, locked
// with the pair's own passphrase, carries the base64 of an ASCII-armoured
// detached signature over the same bytes; keyid is the pair's name.
func TestUnitBundleV2SealGPGVerifies(t *testing.T) {
	w := newWorld(t)
	pair := w.store(t, gpgPair(t, "release-gpg", fixturePassphrase, nil))
	st := fixtureStatement()
	if name, err := w.signer.Resolve(t.Context(), "release-gpg"); err != nil || name != "release-gpg" {
		t.Fatalf("Resolve = %q, %v", name, err)
	}
	sealed, keyID, err := w.signer.Seal(t.Context(), "release-gpg", st)
	must(t, err)
	env := open(t, sealed)
	if keyID != "release-gpg" || env.keyID != "release-gpg" {
		t.Fatalf("keyid = %q, envelope keyid = %q; want the pair's name", keyID, env.keyID)
	}
	if want := encoded(t, st); string(env.payload) != want {
		t.Fatalf("payload:\n got %s\nwant %s", env.payload, want)
	}
	if !bytes.HasPrefix(env.sig, []byte("-----BEGIN PGP SIGNATURE-----")) {
		t.Fatalf("sig is not the base64 of an armoured signature: %.40s", env.sig)
	}
	ring, err := openpgp.ReadArmoredKeyRing(strings.NewReader(pair.PublicKey))
	must(t, err)
	if _, err := openpgp.CheckArmoredDetachedSignature(ring, bytes.NewReader(pae(env.payload)), bytes.NewReader(env.sig), nil); err != nil {
		t.Fatalf("the detached signature does not verify over the pre-authentication encoding: %v", err)
	}
	if _, err := openpgp.CheckArmoredDetachedSignature(ring, bytes.NewReader(env.payload), bytes.NewReader(env.sig), nil); err == nil {
		t.Fatal("the signature covers the bare payload, not its pre-authentication encoding")
	}
}

// recordingKeys counts the reads of a Keys and fails those a test arms.
type recordingKeys struct {
	accessapi.Keys
	reads int
	err   error
}

func (k *recordingKeys) Keypair(ctx context.Context, name string) (accessapi.Keypair, error) {
	k.reads++
	if k.err != nil {
		return accessapi.Keypair{}, k.err
	}
	return k.Keys.Keypair(ctx, name) //nolint:wrapcheck // the fake passes the store's answer on
}

type failingEnsurer struct{ err error }

func (f failingEnsurer) EnsureKeypair(context.Context, accessapi.Keypair) (accessapi.Keypair, error) {
	return accessapi.Keypair{}, f.err
}

// TestUnitBundleV2SealWithDefaultPair: with no key name the pair
// default-lifecycle-key signs. Resolve and Seal create nothing, so a Seal
// without the pair is 404; Prepare creates it once, as a GPG pair the
// key pair API would accept, holding an RSA 2048 key that never expires, and
// reuses it. Prepare refuses a context that carries a transaction before it
// reads anything.
func TestUnitBundleV2SealWithDefaultPair(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	st := fixtureStatement()

	if name, err := w.signer.Resolve(ctx, ""); err != nil || name != model.DefaultKeyName {
		t.Fatalf("Resolve with no name = %q, %v", name, err)
	}
	_, _, err := w.signer.Seal(ctx, "", st)
	wantRefusal(t, "Seal without the default pair", err, http.StatusNotFound, "Key-pair default-lifecycle-key not found")
	if all := w.pairs(t); len(all) != 0 {
		t.Fatalf("Resolve and Seal created %d key pairs", len(all))
	}

	noEnsurer := Signer{Keys: w.api.Keys}
	_, err = noEnsurer.Prepare(ctx, "")
	wantRefusal(t, "Prepare without an ensurer", err, http.StatusNotFound, "Key-pair default-lifecycle-key not found")
	errStore := errors.New("the store is down")
	_, err = Signer{Keys: w.api.Keys, Ensurer: failingEnsurer{err: errStore}}.Prepare(ctx, "")
	var typed *apierror.Error
	if !errors.Is(err, errStore) || errors.As(err, &typed) {
		t.Fatalf("Prepare with a failing ensurer = %v, want the store's error untyped", err)
	}

	reads := &recordingKeys{Keys: w.api.Keys}
	inTx := Signer{Keys: reads, Ensurer: w.api.KeypairEnsurer, InTx: func(context.Context) bool { return true }}
	for _, name := range []string{"", "release-rsa"} {
		if _, err := inTx.Prepare(ctx, name); !errors.Is(err, kernel.ErrStore) || errors.As(err, &typed) {
			t.Fatalf("Prepare(%q) inside a transaction = %v, want an untyped kernel.ErrStore", name, err)
		}
	}
	if reads.reads != 0 || len(w.pairs(t)) != 0 {
		t.Fatalf("Prepare inside a transaction read %d pairs and left %d", reads.reads, len(w.pairs(t)))
	}

	outside := Signer{Keys: w.api.Keys, Ensurer: w.api.KeypairEnsurer, InTx: func(context.Context) bool { return false }}
	name, err := outside.Prepare(ctx, "")
	if err != nil || name != model.DefaultKeyName {
		t.Fatalf("Prepare with no name = %q, %v", name, err)
	}
	all := w.pairs(t)
	if len(all) != 1 {
		t.Fatalf("Prepare left %d key pairs, want one", len(all))
	}
	pair := all[0]
	if pair.Name != model.DefaultKeyName || pair.Alias != model.DefaultKeyName || pair.Type != accessapi.KeypairGPG || pair.Passphrase != "" {
		t.Fatalf("the default pair is %q, alias %q, type %q", pair.Name, pair.Alias, pair.Type)
	}
	must(t, keymaterial.CheckPair(keymaterial.GPG, pair.PrivateKey, pair.PublicKey, ""))
	ring, err := openpgp.ReadArmoredKeyRing(strings.NewReader(pair.PublicKey))
	must(t, err)
	if len(ring) != 1 || ring[0].PrivateKey != nil || len(ring[0].Subkeys) != 0 {
		t.Fatalf("the default public key is not one public key without subkeys: %d keys", len(ring))
	}
	bits, err := ring[0].PrimaryKey.BitLength()
	must(t, err)
	self, _ := ring[0].PrimarySelfSignature()
	if ring[0].PrimaryKey.PubKeyAlgo != packet.PubKeyAlgoRSA || bits != 2048 || self == nil || self.KeyLifetimeSecs != nil {
		t.Fatalf("the default pair has algorithm %d, %d bits, self-signature %+v; want RSA 2048 without expiry",
			ring[0].PrimaryKey.PubKeyAlgo, bits, self)
	}

	if name, err := w.signer.Prepare(ctx, ""); err != nil || name != model.DefaultKeyName {
		t.Fatalf("a second Prepare = %q, %v", name, err)
	}
	if again := w.pairs(t); len(again) != 1 || again[0] != pair {
		t.Fatalf("a second Prepare changed the stored pair: %d pairs", len(again))
	}
	sealed, keyID, err := w.signer.Seal(ctx, "", st)
	must(t, err)
	env := open(t, sealed)
	if keyID != model.DefaultKeyName || env.keyID != model.DefaultKeyName {
		t.Fatalf("keyid = %q, envelope keyid = %q", keyID, env.keyID)
	}
	_, err = openpgp.CheckArmoredDetachedSignature(ring, bytes.NewReader(pae(env.payload)), bytes.NewReader(env.sig), nil)
	must(t, err)
}

func wantRefusal(t *testing.T, what string, err error, status int, text string) {
	t.Helper()
	var typed *apierror.Error
	if !errors.As(err, &typed) || typed.Status != status || typed.Message != text {
		t.Fatalf("%s = %v, want %d %q", what, err, status, text)
	}
	if m := holdsSecret(err.Error()); m != "" {
		t.Fatalf("%s: the refusal holds %q: %v", what, m, err)
	}
}

// TestUnitBundleV2SealRefusals: an unknown pair is 404, a pair that is
// neither RSA nor GPG and an expired GPG key are 400, from Resolve, Prepare
// and Seal alike, each with a text that names the pair alone. A pair whose
// stored key does not sign is refused by Seal the same way. Resolve with no
// name creates no pair, and neither a refusal nor the log holds key
// material or the passphrase.
func TestUnitBundleV2SealRefusals(t *testing.T) {
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(previous) })

	w := newWorld(t)
	ctx := t.Context()
	st := fixtureStatement()
	if _, err := w.signer.Resolve(ctx, ""); err != nil {
		t.Fatal(err)
	}
	if all := w.pairs(t); len(all) != 0 {
		t.Fatalf("Resolve with no name left %d key pairs", len(all))
	}

	const pemKey = "-----BEGIN PRIVATE KEY-----\nc2VjcmV0\n-----END PRIVATE KEY-----\n"
	past := time.Now().Add(-48 * time.Hour)
	w.store(t, accessapi.Keypair{Name: "edwards", Type: accessapi.KeypairEd25519, Alias: "edwards", PublicKey: "public", PrivateKey: pemKey})
	w.store(t, accessapi.Keypair{Name: "curve", Type: accessapi.KeypairECDSA, Alias: "curve", PublicKey: "public", PrivateKey: pemKey})
	w.store(t, gpgPair(t, "stale", fixturePassphrase, &packet.Config{
		Time: func() time.Time { return past }, KeyLifetimeSecs: 3600,
	}))
	for _, tc := range []struct {
		name, key string
		status    int
		text      string
	}{
		{"an unknown pair", "missing", http.StatusNotFound, "Key-pair missing not found"},
		{"an Ed25519 pair", "edwards", http.StatusBadRequest, "Key-pair edwards of type Ed25519 cannot sign a Release Bundle"},
		{"an ECDSA pair", "curve", http.StatusBadRequest, "Key-pair curve of type ECDSA cannot sign a Release Bundle"},
		{"an expired GPG key", "stale", http.StatusBadRequest, "Key-pair stale has expired"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := w.signer.Resolve(ctx, tc.key)
			wantRefusal(t, "Resolve", err, tc.status, tc.text)
			_, err = w.signer.Prepare(ctx, tc.key)
			wantRefusal(t, "Prepare", err, tc.status, tc.text)
			sealed, keyID, err := w.signer.Seal(ctx, tc.key, st)
			wantRefusal(t, "Seal", err, tc.status, tc.text)
			if sealed != nil || keyID != "" {
				t.Fatalf("a refused Seal returned %q, %q", sealed, keyID)
			}
		})
	}

	// A key that is still in its lifetime expires by the signer's clock.
	w.store(t, gpgPair(t, "limited", fixturePassphrase, &packet.Config{KeyLifetimeSecs: 3600}))
	if _, err := w.signer.Resolve(ctx, "limited"); err != nil {
		t.Fatalf("Resolve of a key within its lifetime: %v", err)
	}
	later := w.signer
	later.Now = func() time.Time { return time.Now().Add(2 * time.Hour) }
	_, err := later.Resolve(ctx, "limited")
	wantRefusal(t, "Resolve past the key's lifetime", err, http.StatusBadRequest, "Key-pair limited has expired")

	// Pairs whose stored key cannot sign: Resolve and Prepare read no key,
	// and Seal names the pair, never the library's reason.
	locked := gpgPair(t, "locked", fixturePassphrase, nil)
	locked.Passphrase = "not-" + fixturePassphrase
	w.store(t, locked)
	w.store(t, accessapi.Keypair{Name: "torn-gpg", Type: accessapi.KeypairGPG, Alias: "torn-gpg", PublicKey: "public", PrivateKey: pemKey})
	w.store(t, accessapi.Keypair{Name: "torn-rsa", Type: accessapi.KeypairRSA, Alias: "torn-rsa", PublicKey: "public", PrivateKey: pemKey})
	for _, name := range []string{"locked", "torn-gpg", "torn-rsa"} {
		if _, err := w.signer.Resolve(ctx, name); err != nil {
			t.Fatalf("Resolve(%s): %v", name, err)
		}
		if _, err := w.signer.Prepare(ctx, name); err != nil {
			t.Fatalf("Prepare(%s): %v", name, err)
		}
		_, _, err := w.signer.Seal(ctx, name, st)
		wantRefusal(t, "Seal("+name+")", err, http.StatusBadRequest, "Key-pair "+name+" cannot sign a Release Bundle")
	}

	// A fault of the store is no refusal: it is not typed, so it answers 500.
	errStore := errors.New("the store is down")
	down := Signer{Keys: &recordingKeys{Keys: w.api.Keys, err: errStore}, Ensurer: w.api.KeypairEnsurer}
	var typed *apierror.Error
	for name, err := range map[string]error{
		"Resolve":         second(down.Resolve(ctx, "missing")),
		"Resolve default": second(down.Resolve(ctx, "")),
		"Prepare":         second(down.Prepare(ctx, "missing")),
		"Prepare default": second(down.Prepare(ctx, "")),
		"Seal":            third(down.Seal(ctx, "missing", st)),
	} {
		if !errors.Is(err, errStore) || errors.As(err, &typed) {
			t.Errorf("%s with a failing store = %v, want the store's error untyped", name, err)
		}
	}

	// A statement that cannot be written is not signed.
	key, _ := rsaKeys(t)
	w.store(t, rsaPair(t, "release-rsa", key))
	bad := NewStatement(fixtureVersion(), nil, []Source{{ID: 1, Type: "FILES"}}, Filters{})
	if sealed, _, err := w.signer.Seal(ctx, "release-rsa", bad); !errors.Is(err, kernel.ErrInvalid) || sealed != nil {
		t.Fatalf("Seal of a statement with an unknown source type = %q, %v", sealed, err)
	}

	if m := holdsSecret(logs.String()); m != "" {
		t.Fatalf("the log holds %q:\n%s", m, logs.String())
	}
}

func second[T any](_ T, err error) error { return err }

func third[A, B any](_ A, _ B, err error) error { return err }

// entry is one entry of a refusal's errors list.
type entry struct {
	status int
	text   string
}

// wantFailures checks that err is a source failure answered with entries,
// under the first one's status, and that a failed version would keep
// message alone.
func wantFailures(t *testing.T, what string, err error, message string, entries ...entry) {
	t.Helper()
	var (
		failure *SourceFailure
		typed   *apierror.Error
	)
	if !errors.As(err, &failure) || !errors.As(err, &typed) {
		t.Fatalf("%s = %v, want a source failure", what, err)
	}
	got := []entry{{typed.Status, typed.Message}}
	for _, more := range typed.More {
		got = append(got, entry{more.Status, more.Message})
	}
	if !slices.Equal(got, entries) {
		t.Fatalf("%s answers %+v, want %+v", what, got, entries)
	}
	if !slices.Equal(failure.Messages, []string{message}) {
		t.Fatalf("%s keeps the messages %q, want %q", what, failure.Messages, message)
	}
}
