package accesshttp

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/armor"
	"github.com/ProtonMail/go-crypto/openpgp/packet"

	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/access/core/port"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	artgen "github.com/weaveplatform/artifactweave/internal/platform/gen/artifactory"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

var keyCreated = time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)

// trustedKeyFixture is an armoured OpenPGP public key, expiring after
// lifetime when it is not zero, and its private key armoured.
func trustedKeyFixture(t *testing.T, name string, lifetime time.Duration) (public, private string) {
	t.Helper()
	cfg := &packet.Config{
		Algorithm: packet.PubKeyAlgoEdDSA, Time: func() time.Time { return keyCreated },
		KeyLifetimeSecs: uint32(lifetime / time.Second),
	}
	e, err := openpgp.NewEntity(name, "", name+"@example.invalid", cfg)
	if err != nil {
		t.Fatal(err)
	}
	encode := func(blockType string, serialize func(io.Writer) error) string {
		var out bytes.Buffer
		w, err := armor.Encode(&out, blockType, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := serialize(w); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	public = encode(openpgp.PublicKeyType, e.Serialize)
	private = encode(openpgp.PrivateKeyType, func(w io.Writer) error { return e.SerializePrivate(w, nil) })
	return public, private
}

// visit is the status and body the strict server writes for res, or for err
// the status its error handler answers with.
func visit[R any](t *testing.T, res R, err error, write func(R, http.ResponseWriter) error) (int, string) {
	t.Helper()
	if err != nil {
		var ae *apierror.Error
		if errors.As(err, &ae) {
			return ae.Status, ae.Error()
		}
		return errStatus(err), err.Error()
	}
	rec := httptest.NewRecorder()
	if err := write(res, rec); err != nil {
		t.Fatal(err)
	}
	return rec.Code, rec.Body.String()
}

func postTrusted(t *testing.T, ctx context.Context, s *SecurityAPI, body *artgen.TrustedKeyInput) (int, string) {
	t.Helper()
	res, err := s.SetDistributionPublicGpgKey(ctx, artgen.SetDistributionPublicGpgKeyRequestObject{Body: body})
	return visit(t, res, err, func(r artgen.SetDistributionPublicGpgKeyResponseObject, w http.ResponseWriter) error {
		return r.VisitSetDistributionPublicGpgKeyResponse(w)
	})
}

func listTrusted(t *testing.T, ctx context.Context, s *SecurityAPI) (int, string) {
	t.Helper()
	res, err := s.GetTrustedKeys(ctx, artgen.GetTrustedKeysRequestObject{})
	return visit(t, res, err, func(r artgen.GetTrustedKeysResponseObject, w http.ResponseWriter) error {
		return r.VisitGetTrustedKeysResponse(w)
	})
}

func deleteTrusted(t *testing.T, ctx context.Context, s *SecurityAPI, kid string) (int, string) {
	t.Helper()
	res, err := s.DeleteTrustedKey(ctx, artgen.DeleteTrustedKeyRequestObject{KeyId: kid})
	return visit(t, res, err, func(r artgen.DeleteTrustedKeyResponseObject, w http.ResponseWriter) error {
		return r.VisitDeleteTrustedKeyResponse(w)
	})
}

func ptr(s string) *string { return &s }

// TestUnitTrustedKeys: both body forms answer 201 with the derived fields and
// the key byte for byte; the list holds every key; delete answers 204 and
// then 404.
func TestUnitTrustedKeys(t *testing.T) {
	ctx := asAdmin(context.Background())
	s := New(Deps{Store: inmem.New()}).Security

	if code, body := listTrusted(t, ctx, s); code != http.StatusOK || strings.TrimSpace(body) != `{"keys":[]}` {
		t.Fatalf("empty list = %d %s", code, body)
	}

	provider, _ := trustedKeyFixture(t, "provider", 0)
	documented, _ := trustedKeyFixture(t, "documented", 24*time.Hour)
	var created []map[string]any
	for name, in := range map[string]*artgen.TrustedKeyInput{
		"key":        {Alias: "provider", Key: &provider},
		"public_key": {Alias: "documented", PublicKey: &documented},
	} {
		code, body := postTrusted(t, ctx, s, in)
		if code != http.StatusCreated {
			t.Fatalf("%s form: %d %s", name, code, body)
		}
		var got map[string]any
		if err := json.Unmarshal([]byte(body), &got); err != nil {
			t.Fatal(err)
		}
		want := provider
		if in.PublicKey != nil {
			want = documented
		}
		if got["key"] != want || got["alias"] != in.Alias || len(got["kid"].(string)) != 32 || got["type"] != "GPG" ||
			len(got["fingerprint"].(string)) != 40 || got["issued_on"] != "2026-03-04T05:06:07Z" ||
			got["issued_by"] != in.Alias+" <"+in.Alias+"@example.invalid>" {
			t.Fatalf("%s form: %s", name, body)
		}
		_, expires := got["valid_until"]
		if expires != (in.PublicKey != nil) {
			t.Fatalf("%s form: valid_until present %v: %s", name, expires, body)
		}
		if expires && got["valid_until"] != "2026-03-05T05:06:07Z" {
			t.Fatalf("%s form: valid_until %v", name, got["valid_until"])
		}
		created = append(created, got)
	}

	// Both fields may be sent when they agree.
	same, _ := trustedKeyFixture(t, "same", 0)
	if code, body := postTrusted(t, ctx, s, &artgen.TrustedKeyInput{Alias: "same", Key: &same, PublicKey: &same}); code != http.StatusCreated {
		t.Fatalf("equal key and public_key: %d %s", code, body)
	}

	code, body := listTrusted(t, ctx, s)
	var listed struct{ Keys []map[string]any }
	if err := json.Unmarshal([]byte(body), &listed); err != nil || code != http.StatusOK || len(listed.Keys) != 3 {
		t.Fatalf("list = %d %s", code, body)
	}
	for _, c := range created {
		found := false
		for _, l := range listed.Keys {
			if l["kid"] == c["kid"] {
				found = true
				if l["key"] != c["key"] || l["issued_on"] != c["issued_on"] || l["valid_until"] != c["valid_until"] ||
					l["type"] != "GPG" || len(l) != len(c) {
					t.Errorf("listed %v, created %v", l, c)
				}
			}
		}
		if !found {
			t.Errorf("%v is not listed", c["alias"])
		}
	}

	kid := created[0]["kid"].(string)
	if code, body := deleteTrusted(t, ctx, s, kid); code != http.StatusNoContent || body != "" {
		t.Fatalf("delete = %d %q", code, body)
	}
	if code, body := deleteTrusted(t, ctx, s, kid); code != http.StatusNotFound {
		t.Fatalf("second delete = %d %s", code, body)
	}
}

// TestUnitTrustedKeyRefusals: every refusal answers 400, and none echoes the
// key material it was sent.
func TestUnitTrustedKeyRefusals(t *testing.T) {
	ctx := asAdmin(context.Background())
	s := New(Deps{Store: inmem.New()}).Security
	public, private := trustedKeyFixture(t, "taken", 0)
	other, _ := trustedKeyFixture(t, "other", 0)
	if code, body := postTrusted(t, ctx, s, &artgen.TrustedKeyInput{Alias: "taken", Key: &public}); code != http.StatusCreated {
		t.Fatalf("seed: %d %s", code, body)
	}
	lines := strings.Split(strings.TrimSpace(public), "\n")
	truncated := strings.Join(lines[:len(lines)-3], "\n") + "\n" + lines[len(lines)-1]
	privateLine := strings.Split(private, "\n")[2]
	for name, tc := range map[string]struct {
		in   *artgen.TrustedKeyInput
		want string
	}{
		"no body":        {nil, "body is required"},
		"taken alias":    {&artgen.TrustedKeyInput{Alias: "taken", Key: &other}, "alias 'taken' already exists"},
		"missing alias":  {&artgen.TrustedKeyInput{Key: &other}, "alias is required"},
		"missing key":    {&artgen.TrustedKeyInput{Alias: "a"}, "'public_key' or 'key' is required"},
		"empty key":      {&artgen.TrustedKeyInput{Alias: "a", Key: ptr(""), PublicKey: ptr("")}, "'public_key' or 'key' is required"},
		"two keys":       {&artgen.TrustedKeyInput{Alias: "a", Key: &other, PublicKey: &public}, "not two different keys"},
		"private key":    {&artgen.TrustedKeyInput{Alias: "a", Key: &private}, "Invalid public key"},
		"truncated":      {&artgen.TrustedKeyInput{Alias: "a", PublicKey: &truncated}, "Invalid public key"},
		"two key blocks": {&artgen.TrustedKeyInput{Alias: "a", Key: ptr(other + "\n" + public)}, "exactly one key"},
	} {
		t.Run(name, func(t *testing.T) {
			code, body := postTrusted(t, ctx, s, tc.in)
			if code != http.StatusBadRequest || !strings.Contains(body, tc.want) {
				t.Fatalf("%d %s, want 400 with %q", code, body, tc.want)
			}
			for _, secret := range []string{lines[2], privateLine} {
				if strings.Contains(body, secret) {
					t.Fatalf("answer echoes key material: %s", body)
				}
			}
		})
	}
	code, body := listTrusted(t, ctx, s)
	if code != http.StatusOK || strings.Count(body, `"kid"`) != 1 {
		t.Fatalf("refusals stored keys: %s", body)
	}
}

// keysUntouched is a store whose key store must not be reached.
type keysUntouched struct {
	*inmem.Store
	t *testing.T
}

func (k keysUntouched) Keys() port.KeyStore {
	k.t.Error("the key store was reached before the caller was authorised")
	return k.Store.Keys()
}

// TestUnitTrustedKeysAdminOnly: anonymous answers 401 and a user who is not
// an administrator 403 on all three operations, before the store is read.
func TestUnitTrustedKeysAdminOnly(t *testing.T) {
	s := New(Deps{Store: keysUntouched{Store: inmem.New(), t: t}}).Security
	key, _ := trustedKeyFixture(t, "gate", 0)
	for name, tc := range map[string]struct {
		ctx  context.Context
		want int
	}{
		"anonymous": {context.Background(), http.StatusUnauthorized},
		"user":      {kernel.WithPrincipal(context.Background(), kernel.Principal{Name: "ann"}), http.StatusForbidden},
	} {
		t.Run(name, func(t *testing.T) {
			if code, _ := listTrusted(t, tc.ctx, s); code != tc.want {
				t.Errorf("list = %d, want %d", code, tc.want)
			}
			if code, _ := postTrusted(t, tc.ctx, s, &artgen.TrustedKeyInput{Alias: "a", Key: &key}); code != tc.want {
				t.Errorf("create = %d, want %d", code, tc.want)
			}
			if code, _ := deleteTrusted(t, tc.ctx, s, "kid"); code != tc.want {
				t.Errorf("delete = %d, want %d", code, tc.want)
			}
		})
	}
}

// failingTrustedKeys fails every trusted key call with errBoom.
type failingTrustedKeys struct{ port.KeyStore }

func (failingTrustedKeys) CreateTrustedKey(context.Context, model.TrustedKey) error { return errBoom }

func (failingTrustedKeys) TrustedKeys(context.Context) ([]model.TrustedKey, error) {
	return nil, errBoom
}
func (failingTrustedKeys) DeleteTrustedKey(context.Context, string) error { return errBoom }

type failingKeysStore struct{ *inmem.Store }

func (f failingKeysStore) Keys() port.KeyStore { return failingTrustedKeys{f.Store.Keys()} }

// TestUnitTrustedKeysStoreFailure: a store failure is a 500 that names
// nothing internal.
func TestUnitTrustedKeysStoreFailure(t *testing.T) {
	ctx := asAdmin(context.Background())
	s := New(Deps{Store: failingKeysStore{inmem.New()}}).Security
	key, _ := trustedKeyFixture(t, "fail", 0)
	if code, body := listTrusted(t, ctx, s); code != http.StatusInternalServerError || strings.Contains(body, "boom") {
		t.Errorf("list = %d %s", code, body)
	}
	if code, body := postTrusted(t, ctx, s, &artgen.TrustedKeyInput{Alias: "a", Key: &key}); code != http.StatusInternalServerError || strings.Contains(body, "boom") {
		t.Errorf("create = %d %s", code, body)
	}
	if code, body := deleteTrusted(t, ctx, s, "kid"); code != http.StatusInternalServerError || strings.Contains(body, "boom") {
		t.Errorf("delete = %d %s", code, body)
	}
}

// pemPublic is pub as one PEM "PUBLIC KEY" block, and the SHA-256 of its
// DER, its fingerprint.
func pemPublic(t *testing.T, pub crypto.PublicKey) (text, fingerprint string) {
	t.Helper()
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(der)
	return string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})), hex.EncodeToString(sum[:])
}

func ecKey(t *testing.T, curve elliptic.Curve) *ecdsa.PrivateKey {
	t.Helper()
	key, err := ecdsa.GenerateKey(curve, rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

// TestUnitTrustedKeyTypeServed: a key of every accepted kind answers 201
// with its type and fingerprint and the key as sent, and the list serves
// the same type; an RSA or OpenPGP key keeps the members it had. A key of
// another curve, a private key, a certificate and several blocks answer 400
// without echoing the key.
func TestUnitTrustedKeyTypeServed(t *testing.T) {
	ctx := asAdmin(context.Background())
	s := New(Deps{Store: inmem.New()}).Security
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	edPub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	p256 := ecKey(t, elliptic.P256())
	wantType := map[string]string{}
	for _, c := range []struct {
		alias, keyType string
		pub            crypto.PublicKey
	}{
		{"rsa", "RSA", &rsaKey.PublicKey},
		{"p256", "ECDSA", &p256.PublicKey},
		{"p384", "ECDSA", &ecKey(t, elliptic.P384()).PublicKey},
		{"p521", "ECDSA", &ecKey(t, elliptic.P521()).PublicKey},
		{"ed25519", "Ed25519", edPub},
	} {
		text, fingerprint := pemPublic(t, c.pub)
		code, body := postTrusted(t, ctx, s, &artgen.TrustedKeyInput{Alias: c.alias, Key: &text})
		if code != http.StatusCreated {
			t.Fatalf("%s: %d %s", c.alias, code, body)
		}
		var got map[string]any
		if err := json.Unmarshal([]byte(body), &got); err != nil {
			t.Fatal(err)
		}
		// A PEM key has no owner, creation time or expiry to report.
		if got["type"] != c.keyType || got["fingerprint"] != fingerprint || got["key"] != text ||
			got["alias"] != c.alias || len(got["kid"].(string)) != 32 || len(got) != 5 {
			t.Errorf("%s: %s, want type %s and fingerprint %s", c.alias, body, c.keyType, fingerprint)
		}
		wantType[c.alias] = c.keyType
	}
	gpg, _ := trustedKeyFixture(t, "gpg", 0)
	if code, body := postTrusted(t, ctx, s, &artgen.TrustedKeyInput{Alias: "gpg", PublicKey: &gpg}); code != http.StatusCreated ||
		!strings.Contains(body, `"type":"GPG"`) {
		t.Fatalf("OpenPGP: %d %s", code, body)
	}
	wantType["gpg"] = "GPG"

	code, body := listTrusted(t, ctx, s)
	var listed struct{ Keys []map[string]any }
	if err := json.Unmarshal([]byte(body), &listed); err != nil || code != http.StatusOK || len(listed.Keys) != len(wantType) {
		t.Fatalf("list = %d %s", code, body)
	}
	for _, k := range listed.Keys {
		alias, _ := k["alias"].(string)
		if k["type"] != wantType[alias] {
			t.Errorf("listed %s with type %v, want %s", alias, k["type"], wantType[alias])
		}
	}

	// A stored key that no longer parses is listed without a type.
	if out := trustedKeyBody(model.TrustedKey{Kid: "k", PublicKey: "broken"}); out.Type != nil {
		t.Errorf("a key without a type is served with %q", *out.Type)
	}

	p256Text, _ := pemPublic(t, &p256.PublicKey)
	p224Text, _ := pemPublic(t, &ecKey(t, elliptic.P224()).PublicKey)
	pkcs8, err := x509.MarshalPKCS8PrivateKey(p256)
	if err != nil {
		t.Fatal(err)
	}
	privateText := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8}))
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: keyCreated, NotAfter: keyCreated.Add(time.Hour)}
	certDER, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &p256.PublicKey, p256)
	if err != nil {
		t.Fatal(err)
	}
	certText := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certDER}))
	const accepted = "RSA, ECDSA on P-256, P-384 or P-521, or Ed25519"
	for name, tc := range map[string]struct{ text, want string }{
		"another curve": {p224Text, accepted},
		"private key":   {privateText, "Invalid public key"},
		"certificate":   {certText, accepted},
		"two blocks":    {p256Text + p224Text, "exactly one key"},
	} {
		t.Run(name, func(t *testing.T) {
			code, body := postTrusted(t, ctx, s, &artgen.TrustedKeyInput{Alias: "refused", Key: &tc.text})
			if code != http.StatusBadRequest || !strings.Contains(body, tc.want) {
				t.Fatalf("%d %s, want 400 with %q", code, body, tc.want)
			}
			// The first line of a block's body is key material.
			if material := strings.Split(tc.text, "\n")[1]; strings.Contains(body, material) {
				t.Fatalf("answer echoes key material: %s", body)
			}
		})
	}
	if _, body := listTrusted(t, ctx, s); strings.Count(body, `"kid"`) != len(wantType) {
		t.Fatalf("refusals stored keys: %s", body)
	}
}
