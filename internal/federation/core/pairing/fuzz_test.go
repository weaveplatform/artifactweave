package pairing_test

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/internal/federation/core/pairing"
)

func FuzzPairingTokenParse(f *testing.F) {
	key := ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize))
	pub := key.Public().(ed25519.PublicKey) //nolint:forcetypeassert // derived from the fixed Ed25519 seed
	tok := pairing.Token{
		BaseURL: "https://a", InstanceID: "jfrt@x", Fingerprint: pairing.Fingerprint(pub),
		UseCase: model.UseFederatedRepo, Nonce: base64.RawURLEncoding.EncodeToString(make([]byte, 32)),
		IssuedAt: 1, ExpiresAt: 2,
	}
	raw := must(tok.Sign(key))
	parts := strings.Split(raw, ".")
	sig := must(base64.RawURLEncoding.DecodeString(parts[2]))
	sig[0] ^= 1
	flipped := parts[0] + "." + parts[1] + "." + base64.RawURLEncoding.EncodeToString(sig)
	enc := func(v any) string { return base64.RawURLEncoding.EncodeToString(must(json.Marshal(v))) }
	for _, seed := range []string{
		raw, flipped, "a.b", "!." + parts[1] + "." + parts[2],
		enc(map[string]string{"alg": "none"}) + "." + parts[1] + "." + parts[2],
		enc("x") + "." + parts[1] + "." + parts[2],
		parts[0] + ".!." + parts[2], parts[0] + "." + enc("x") + "." + parts[2],
		parts[0] + "." + parts[1] + ".!", parts[0] + "." + parts[1] + ".AAAA",
	} {
		f.Add(seed)
	}
	for _, field := range []string{"base_url", "exp", "key_sha256", "nonce"} {
		claims := map[string]any{}
		if err := json.Unmarshal(must(json.Marshal(tok)), &claims); err != nil {
			f.Fatal(err)
		}
		switch field {
		case "key_sha256":
			claims[field] = "ab"
		case "nonce":
			claims[field] = "AAAA"
		default:
			delete(claims, field)
		}
		f.Add(parts[0] + "." + enc(claims) + "." + parts[2])
	}
	f.Fuzz(func(t *testing.T, input string) {
		if len(input) > 8<<10 {
			return
		}
		parsed, err := pairing.Parse(input)
		if err != nil {
			if input == raw || input == flipped || !errors.Is(err, pairing.ErrMalformedToken) {
				t.Fatal("unexpected pairing-token parse refusal")
			}
			return
		}
		nonce, err := parsed.NonceBytes()
		if err != nil || len(nonce) != 32 || len(parsed.Fingerprint) != 64 ||
			parsed.BaseURL == "" || parsed.InstanceID == "" || parsed.UseCase == "" || parsed.ExpiresAt == 0 {
			t.Fatal("accepted token lacks a required claim")
		}
		err = parsed.Verify(pub)
		if err == nil && parsed.Fingerprint != tok.Fingerprint {
			t.Fatal("verified token names a different fingerprint")
		}
		if err != nil && !errors.Is(err, pairing.ErrKeyMismatch) && !errors.Is(err, pairing.ErrTokenSignature) {
			t.Fatal("unexpected token verification error")
		}
		if input == raw && err != nil || input == flipped && !errors.Is(err, pairing.ErrTokenSignature) {
			t.Fatal("unexpected verification result for the fixed token seeds")
		}
		signed, err := parsed.Token.Sign(key)
		if err != nil {
			t.Fatal("accepted token could not be re-signed")
		}
		if again, err := pairing.Parse(signed); err != nil || again.Token != parsed.Token {
			t.Fatal("re-signed token did not preserve its claims")
		}
	})
}
