package access_test

import (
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
	"math/big"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/access"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/terraform/terraformtest"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

const trustedKeysRoute = "/artifactory/api/security/keys/trusted"

// trustedPEM is pub as one PEM "PUBLIC KEY" block, and the SHA-256 of its
// DER, the fingerprint the server reports for it.
func trustedPEM(t *testing.T, pub crypto.PublicKey) (text, fingerprint string) {
	t.Helper()
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(der)
	return string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})), hex.EncodeToString(sum[:])
}

func trustedBody(t *testing.T, alias, key string) string {
	t.Helper()
	body, err := json.Marshal(map[string]string{"alias": alias, "key": key})
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

// TestAccTrustedKeyTypes walks the trusted key API with every kind of key on
// SQLite and PostgreSQL (#2765): an EC key on each of the three curves, an
// Ed25519 key, an RSA key and an OpenPGP key are stored and listed with
// their type and fingerprint; the evidence module's lookup finds each by its
// exact alias only; another curve, a private key, a certificate and several
// blocks answer 400 without echoing the key; and only an administrator adds,
// lists or deletes.
func TestAccTrustedKeyTypes(t *testing.T) {
	gpg, err := terraformtest.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	edPub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ec := func(curve elliptic.Curve) *ecdsa.PrivateKey {
		key, err := ecdsa.GenerateKey(curve, rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		return key
	}
	p256 := ec(elliptic.P256())
	type accepted struct {
		alias, keyType string
		pub            crypto.PublicKey // nil for the OpenPGP key
		text           string
		fingerprint    string
	}
	keys := []accepted{
		{alias: "Evidence-P256", keyType: "ECDSA", pub: &p256.PublicKey},
		{alias: "evidence-p384", keyType: "ECDSA", pub: &ec(elliptic.P384()).PublicKey},
		{alias: "evidence-p521", keyType: "ECDSA", pub: &ec(elliptic.P521()).PublicKey},
		{alias: "evidence-ed25519", keyType: "Ed25519", pub: edPub},
		{alias: "evidence-rsa", keyType: "RSA", pub: &rsaKey.PublicKey},
		{alias: "release", keyType: "GPG", text: gpg.Public},
	}
	for i := range keys {
		if keys[i].pub != nil {
			keys[i].text, keys[i].fingerprint = trustedPEM(t, keys[i].pub)
		}
	}

	p256Text, _ := trustedPEM(t, &p256.PublicKey)
	p224Text, _ := trustedPEM(t, &ec(elliptic.P224()).PublicKey)
	pkcs8, err := x509.MarshalPKCS8PrivateKey(p256)
	if err != nil {
		t.Fatal(err)
	}
	privateText := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8}))
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: time.Now(), NotAfter: time.Now().Add(time.Hour)}
	certDER, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &p256.PublicKey, p256)
	if err != nil {
		t.Fatal(err)
	}
	certText := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certDER}))
	const listed = "RSA, ECDSA on P-256, P-384 or P-521, or Ed25519"
	refused := []struct{ name, text, want string }{
		{"another curve", p224Text, listed},
		{"private key", privateText, "Invalid public key"},
		{"certificate", certText, listed},
		{"several blocks", p256Text + p224Text, "exactly one key"},
	}

	for _, backend := range []string{"sqlite", "postgres"} {
		t.Run(backend, func(t *testing.T) {
			w := newPrivacyWorld(t, backend)

			// Only an administrator adds, lists or deletes.
			for user, want := range map[string]int{"": http.StatusUnauthorized, "reader": http.StatusForbidden} {
				if rec := w.call(t, "GET", trustedKeysRoute, user, ""); rec.Code != want {
					t.Errorf("list as %q = %d, want %d", user, rec.Code, want)
				}
				if rec := w.call(t, "POST", trustedKeysRoute, user, trustedBody(t, "gate", p256Text)); rec.Code != want {
					t.Errorf("create as %q = %d, want %d", user, rec.Code, want)
				}
				if rec := w.call(t, "DELETE", trustedKeysRoute+"/kid", user, ""); rec.Code != want {
					t.Errorf("delete as %q = %d, want %d", user, rec.Code, want)
				}
			}

			kids := map[string]string{}
			for _, k := range keys {
				rec := w.call(t, "POST", trustedKeysRoute, "admin", trustedBody(t, k.alias, k.text))
				if rec.Code != http.StatusCreated {
					t.Fatalf("create %s: %d %s", k.alias, rec.Code, rec.Body)
				}
				got := decodeJSON[map[string]any](t, rec.Body.String())
				if got["type"] != k.keyType || got["alias"] != k.alias || got["key"] != k.text {
					t.Errorf("create %s answered type %v, alias %v; want %s", k.alias, got["type"], got["alias"], k.keyType)
				}
				if k.fingerprint != "" && got["fingerprint"] != k.fingerprint {
					t.Errorf("create %s answered fingerprint %v, want %s", k.alias, got["fingerprint"], k.fingerprint)
				}
				kid, _ := got["kid"].(string)
				if len(kid) != 32 {
					t.Fatalf("create %s answered kid %q", k.alias, kid)
				}
				kids[k.alias] = kid
			}

			rec := w.call(t, "GET", trustedKeysRoute, "admin", "")
			list := decodeJSON[struct {
				Keys []map[string]any `json:"keys"`
			}](t, rec.Body.String())
			if rec.Code != http.StatusOK || len(list.Keys) != len(keys) {
				t.Fatalf("list: %d with %d keys, want %d", rec.Code, len(list.Keys), len(keys))
			}
			byAlias := map[string]map[string]any{}
			for _, k := range list.Keys {
				alias, _ := k["alias"].(string)
				byAlias[alias] = k
			}
			lookup := access.TrustedKeysOf(w.rt.Store)
			for _, k := range keys {
				got := byAlias[k.alias]
				if got["type"] != k.keyType || got["kid"] != kids[k.alias] || got["key"] != k.text ||
					(k.fingerprint != "" && got["fingerprint"] != k.fingerprint) {
					t.Errorf("list holds %s with type %v and kid %v; want %s and %s", k.alias, got["type"], got["kid"], k.keyType, kids[k.alias])
				}
				// The OpenPGP key keeps the members the Terraform provider
				// reads; a PEM key has no owner or dates to report.
				_, issued := got["issued_on"]
				if issued != (k.pub == nil) {
					t.Errorf("list holds %s with issued_on present %v", k.alias, issued)
				}

				found, pub, err := lookup.ByAlias(t.Context(), k.alias)
				if err != nil || found.Kid != kids[k.alias] || found.Type != k.keyType || found.PublicKey != k.text {
					t.Errorf("ByAlias(%q) = kid %q, type %q, %v", k.alias, found.Kid, found.Type, err)
				}
				if k.pub == nil {
					if pub != nil {
						t.Errorf("ByAlias(%q) returned a public key for an OpenPGP key", k.alias)
					}
				} else if eq, ok := k.pub.(interface{ Equal(crypto.PublicKey) bool }); !ok || pub == nil || !eq.Equal(pub) {
					t.Errorf("ByAlias(%q) returned %T, want the uploaded key", k.alias, pub)
				}
			}
			for _, alias := range []string{"evidence-p256", "EVIDENCE-P256", "Evidence-P256 ", "absent", ""} {
				if _, pub, err := lookup.ByAlias(t.Context(), alias); !errors.Is(err, kernel.ErrNotFound) || pub != nil {
					t.Errorf("ByAlias(%q) = %v, %v; want kernel.ErrNotFound", alias, pub, err)
				}
			}

			for _, r := range refused {
				rec := w.call(t, "POST", trustedKeysRoute, "admin", trustedBody(t, "refused", r.text))
				if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), r.want) {
					t.Errorf("%s: %d %s, want 400 with %q", r.name, rec.Code, rec.Body, r.want)
				}
				// The first line of a block's body is key material, which
				// JSON would carry unchanged.
				material := strings.Split(r.text, "\n")[1]
				if strings.Contains(rec.Body.String(), material) || strings.Contains(w.logs.String(), material) {
					t.Errorf("%s: the answer or the log echoes the key", r.name)
				}
			}
			if _, _, err := lookup.ByAlias(t.Context(), "refused"); !errors.Is(err, kernel.ErrNotFound) {
				t.Errorf("a refused key was stored: %v", err)
			}
			// A taken alias is refused whatever the key's type.
			if rec := w.call(t, "POST", trustedKeysRoute, "admin", trustedBody(t, "release", p256Text)); rec.Code != http.StatusBadRequest {
				t.Errorf("a taken alias: %d %s", rec.Code, rec.Body)
			}

			if rec := w.call(t, "DELETE", trustedKeysRoute+"/"+kids["Evidence-P256"], "admin", ""); rec.Code != http.StatusNoContent {
				t.Fatalf("delete: %d %s", rec.Code, rec.Body)
			}
			if _, _, err := lookup.ByAlias(t.Context(), "Evidence-P256"); !errors.Is(err, kernel.ErrNotFound) {
				t.Errorf("ByAlias of a deleted key: %v", err)
			}
			rec = w.call(t, "GET", trustedKeysRoute, "admin", "")
			if got := strings.Count(rec.Body.String(), `"kid"`); got != len(keys)-1 {
				t.Errorf("list after the delete holds %d keys, want %d", got, len(keys)-1)
			}
		})
	}
}
