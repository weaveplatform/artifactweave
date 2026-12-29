package attest_test

import (
	"bytes"
	"crypto"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/evidence/core/attest"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// marker stands in every test document for content a refusal must not echo.
const marker = "ECHO-MARKER"

const statementJSON = `{"_type":"https://in-toto.io/Statement/v1",` +
	`"subject":[{"name":"` + marker + `.bin","digest":{"sha256":"` +
	`9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08"}}],` +
	`"predicateType":"https://example.test/` + marker + `/v1","predicate":{"note":"` + marker + `"}}`

// signer is one key type and curve Check covers, with a way to sign the
// bytes a signature covers.
type signer struct {
	name string
	pub  crypto.PublicKey
	sign func(t *testing.T, msg []byte) []byte
}

func rsaKey(t *testing.T) *rsa.PrivateKey {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func rsaSigner(name string, key *rsa.PrivateKey, pss bool) signer {
	return signer{name: name, pub: &key.PublicKey, sign: func(t *testing.T, msg []byte) []byte {
		t.Helper()
		sum := sha256.Sum256(msg)
		var (
			sig []byte
			err error
		)
		if pss {
			sig, err = rsa.SignPSS(rand.Reader, key, crypto.SHA256, sum[:], nil)
		} else {
			sig, err = rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
		}
		if err != nil {
			t.Fatal(err)
		}
		return sig
	}}
}

func ecdsaSigner(t *testing.T, name string, curve elliptic.Curve, digest func([]byte) []byte) signer {
	t.Helper()
	key, err := ecdsa.GenerateKey(curve, rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return signer{name: name, pub: &key.PublicKey, sign: func(t *testing.T, msg []byte) []byte {
		t.Helper()
		sig, err := ecdsa.SignASN1(rand.Reader, key, digest(msg))
		if err != nil {
			t.Fatal(err)
		}
		return sig
	}}
}

func ed25519Signer(t *testing.T) signer {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return signer{name: "Ed25519", pub: pub, sign: func(_ *testing.T, msg []byte) []byte {
		return ed25519.Sign(key, msg)
	}}
}

func sum256(msg []byte) []byte { s := sha256.Sum256(msg); return s[:] }
func sum384(msg []byte) []byte { s := sha512.Sum384(msg); return s[:] }
func sum512(msg []byte) []byte { s := sha512.Sum512(msg); return s[:] }

// signers returns one fresh signer of each key type and curve of the
// ticket's change 4.
func signers(t *testing.T) []signer {
	t.Helper()
	return []signer{
		rsaSigner("RSA PKCS1v15", rsaKey(t), false),
		rsaSigner("RSA PSS", rsaKey(t), true),
		ecdsaSigner(t, "ECDSA P-256", elliptic.P256(), sum256),
		ecdsaSigner(t, "ECDSA P-384", elliptic.P384(), sum384),
		ecdsaSigner(t, "ECDSA P-521", elliptic.P521(), sum512),
		ed25519Signer(t),
	}
}

// envelopeJSON is the envelope of payload signed by s, as a client sends it.
func envelopeJSON(t *testing.T, s signer, payload []byte) []byte {
	t.Helper()
	sig := s.sign(t, attest.PAE(attest.PayloadType, payload))
	raw, err := json.Marshal(map[string]any{
		"payloadType": attest.PayloadType,
		"payload":     base64.StdEncoding.EncodeToString(payload),
		"signatures":  []map[string]string{{"keyid": "alias", "sig": base64.StdEncoding.EncodeToString(sig)}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func parse(t *testing.T, raw []byte) attest.Envelope {
	t.Helper()
	env, err := attest.ParseEnvelope(raw)
	if err != nil {
		t.Fatalf("ParseEnvelope: %v", err)
	}
	return env
}

func TestUnitEnvelopeVerifies(t *testing.T) {
	t.Parallel()
	// The DSSE protocol's test vector.
	const want = "DSSEv1 29 http://example.com/HelloWorld 11 hello world"
	if got := attest.PAE("http://example.com/HelloWorld", []byte("hello world")); string(got) != want {
		t.Errorf("PAE = %q, want %q", got, want)
	}
	for _, s := range signers(t) {
		t.Run(s.name, func(t *testing.T) {
			t.Parallel()
			env := parse(t, envelopeJSON(t, s, []byte(statementJSON)))
			if env.PayloadType != attest.PayloadType || string(env.Payload) != statementJSON {
				t.Fatalf("envelope = %q %q", env.PayloadType, env.Payload)
			}
			if len(env.Signatures) != 1 || env.Signatures[0].KeyID != "alias" {
				t.Fatalf("signatures = %+v", env.Signatures)
			}
			if err := env.Check(env.Signatures[0], s.pub); err != nil {
				t.Errorf("Check = %v, want nil", err)
			}
			if _, err := attest.ParseStatement(env.Payload); err != nil {
				t.Errorf("ParseStatement: %v", err)
			}
		})
	}
}

func TestUnitEnvelopeTampered(t *testing.T) {
	t.Parallel()
	all := signers(t)
	others := signers(t)
	for i, s := range all {
		t.Run(s.name, func(t *testing.T) {
			t.Parallel()
			raw := envelopeJSON(t, s, []byte(statementJSON))
			fresh := func() attest.Envelope { return parse(t, raw) }

			env := fresh()
			if err := env.Check(env.Signatures[0], s.pub); err != nil {
				t.Fatalf("untouched: Check = %v", err)
			}

			env = fresh()
			env.Payload[len(env.Payload)/2] ^= 0x01
			if err := env.Check(env.Signatures[0], s.pub); !errors.Is(err, attest.ErrSignature) {
				t.Errorf("changed payload: Check = %v, want ErrSignature", err)
			}

			env = fresh()
			changed := []byte(env.PayloadType)
			changed[0] ^= 0x01
			env.PayloadType = string(changed)
			if err := env.Check(env.Signatures[0], s.pub); !errors.Is(err, attest.ErrSignature) {
				t.Errorf("changed payload type: Check = %v, want ErrSignature", err)
			}

			// Every byte, so that no part of a signature goes unchecked.
			env = fresh()
			for at := range env.Signatures[0].Sig {
				sig := attest.Signature{KeyID: "alias", Sig: bytes.Clone(env.Signatures[0].Sig)}
				sig.Sig[at] ^= 0x01
				if err := env.Check(sig, s.pub); !errors.Is(err, attest.ErrSignature) {
					t.Fatalf("changed signature byte %d: Check = %v, want ErrSignature", at, err)
				}
			}
			if err := env.Check(attest.Signature{}, s.pub); !errors.Is(err, attest.ErrSignature) {
				t.Errorf("empty signature: Check = %v, want ErrSignature", err)
			}

			env = fresh()
			if err := env.Check(env.Signatures[0], others[i].pub); !errors.Is(err, attest.ErrSignature) {
				t.Errorf("another %s key: Check = %v, want ErrSignature", s.name, err)
			}
		})
	}
}

func TestUnitEnvelopeBase64(t *testing.T) {
	t.Parallel()
	// Bytes whose encodings use both of the characters the alphabets
	// differ in, and need padding.
	payload := []byte{0xfb, 0xef, 0xbe, 0xff, 0xff}
	sig := []byte{0xff, 0xfe, 0xfb, 0xef, 0xbe, 0xff, 0x01}
	encodings := map[string]*base64.Encoding{
		"standard padded":    base64.StdEncoding,
		"standard unpadded":  base64.RawStdEncoding,
		"URL-safe padded":    base64.URLEncoding,
		"URL-safe unpadded":  base64.RawURLEncoding,
		"standard, URL sigs": nil, // set below: the two members need not agree
	}
	doc := func(p, s string) []byte {
		return fmt.Appendf(nil, `{"payloadType":%q,"payload":%q,"signatures":[{"keyid":"k","sig":%q}]}`,
			attest.PayloadType, p, s)
	}
	want := attest.Envelope{
		PayloadType: attest.PayloadType,
		Payload:     payload,
		Signatures:  []attest.Signature{{KeyID: "k", Sig: sig}},
	}
	seen := map[string]bool{}
	for name, enc := range encodings {
		p, s := "", ""
		if enc == nil {
			p, s = base64.StdEncoding.EncodeToString(payload), base64.RawURLEncoding.EncodeToString(sig)
		} else {
			p, s = enc.EncodeToString(payload), enc.EncodeToString(sig)
		}
		seen[p] = true
		got, err := attest.ParseEnvelope(doc(p, s))
		if err != nil {
			t.Errorf("%s: ParseEnvelope: %v", name, err)
			continue
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: envelope = %+v, want %+v", name, got, want)
		}
	}
	// The four forms of the payload are four different texts, or the test
	// would prove less than it says.
	if len(seen) != 4 {
		t.Errorf("the encodings gave %d different payload texts, want 4", len(seen))
	}
}

func TestUnitAttestRefusals(t *testing.T) {
	t.Parallel()
	payload := base64.StdEncoding.EncodeToString([]byte(statementJSON))
	sig := base64.StdEncoding.EncodeToString([]byte(marker))
	// env builds an envelope from its three members' JSON and anything
	// written after them.
	env := func(payloadType, payload, signatures, more string) string {
		return `{"payloadType":` + payloadType + `,"payload":` + payload + `,"signatures":` + signatures + more + `}`
	}
	goodType, goodPayload := `"`+attest.PayloadType+`"`, `"`+payload+`"`
	goodSigs := `[{"keyid":"` + marker + `","sig":"` + sig + `"}]`
	envelopes := []struct{ name, doc, fault string }{
		{"not JSON", `{"payloadType":` + marker, "the envelope is not valid JSON"},
		{"empty", ``, "the envelope is not valid JSON"},
		{"a list", `["` + marker + `"]`, "the envelope is not a JSON object"},
		{"a string", `"` + marker + `"`, "the envelope is not a JSON object"},
		{"null", `null`, "the envelope is not a JSON object"},
		{"trailing object", env(goodType, goodPayload, goodSigs, "") + `{"` + marker + `":1}`, "has data after its JSON object"},
		{"trailing text", env(goodType, goodPayload, goodSigs, "") + marker, "has data after its JSON object"},
		{"too deep", strings.Repeat("[", 20000) + strings.Repeat("]", 20000), "the envelope is not valid JSON"},
		{"repeated payload", env(goodType, goodPayload, goodSigs, `,"payload":"`+marker+`"`), "the envelope repeats a member"},
		{"repeated escaped member", env(goodType, goodPayload, goodSigs, `,"p\u0061yload":"`+marker+`"`), "the envelope repeats a member"},
		{"repeated sig", env(goodType, goodPayload, `[{"sig":"`+sig+`","sig":"`+sig+`"}]`, ""), "the envelope repeats a member"},
		{"repeated unknown member", env(goodType, goodPayload, goodSigs, `,"x":{"`+marker+`":1,"`+marker+`":2}`), "the envelope repeats a member"},
		{"Payload", env(goodType, goodPayload, goodSigs, `,"Payload":"`+marker+`"`), `differs from "payload" only in case`},
		{"PAYLOADTYPE alone", `{"PAYLOADTYPE":` + goodType + `,"payload":` + goodPayload + `,"signatures":` + goodSigs + `}`, `differs from "payloadType" only in case`},
		{"Signatures", env(goodType, goodPayload, goodSigs, `,"Signatures":[]`), `differs from "signatures" only in case`},
		{"Attachments", env(goodType, goodPayload, goodSigs, `,"Attachments":[]`), `differs from "attachments" only in case`},
		{"KeyID", env(goodType, goodPayload, `[{"KeyID":"`+marker+`","sig":"`+sig+`"}]`, ""), `differs from "keyid" only in case`},
		{"Sig", env(goodType, goodPayload, `[{"Sig":"`+sig+`"}]`, ""), `differs from "sig" only in case`},
		// U+017F folds to s, which encoding/json would read as "sig".
		{"long s", env(goodType, goodPayload, `[{"ſig":"`+sig+`"}]`, ""), `differs from "sig" only in case`},
		{"no signatures member", `{"payloadType":` + goodType + `,"payload":` + goodPayload + `}`, "the envelope has no signature"},
		{"null signatures", env(goodType, goodPayload, `null`, ""), "the envelope has no signature"},
		{"no signature", env(goodType, goodPayload, `[]`, ""), "the envelope has no signature"},
		{"signatures an object", env(goodType, goodPayload, `{"sig":"`+sig+`"}`, ""), "signatures are not a list of objects"},
		{"a null signature", env(goodType, goodPayload, `[null]`, ""), "signatures are not a list of objects"},
		{"a text signature", env(goodType, goodPayload, `["`+marker+`"]`, ""), "signatures are not a list of objects"},
		{"other payload type", env(`"application/vnd.`+marker+`+json"`, goodPayload, goodSigs, ""), "payloadType is not application/vnd.in-toto+json"},
		{"payload type a number", env(`7`, goodPayload, goodSigs, ""), "payloadType is not application/vnd.in-toto+json"},
		{"no payload type", `{"payload":` + goodPayload + `,"signatures":` + goodSigs + `}`, "payloadType is not application/vnd.in-toto+json"},
		{"payload not base64", env(goodType, `"`+marker+`!"`, goodSigs, ""), "payload is not base64 text"},
		{"payload mixes alphabets", env(goodType, `"ab+/-_"`, goodSigs, ""), "payload is not base64 text"},
		{"payload badly padded", env(goodType, `"QUJD="`, goodSigs, ""), "payload is not base64 text"},
		{"payload a number", env(goodType, `12`, goodSigs, ""), "payload is not base64 text"},
		{"payload null", env(goodType, `null`, goodSigs, ""), "payload is not base64 text"},
		{"no payload", `{"payloadType":` + goodType + `,"signatures":` + goodSigs + `}`, "payload is not base64 text"},
		{"empty payload", env(goodType, `""`, goodSigs, ""), "the envelope's payload is empty"},
		{"sig not base64", env(goodType, goodPayload, `[{"sig":"`+marker+`!"}]`, ""), "a signature's sig is not base64 text"},
		{"sig a number", env(goodType, goodPayload, `[{"sig":5}]`, ""), "a signature's sig is not base64 text"},
		{"no sig", env(goodType, goodPayload, `[{"keyid":"`+marker+`"}]`, ""), "a signature's sig is not base64 text"},
		{"empty sig", env(goodType, goodPayload, `[{"sig":""}]`, ""), "a signature's sig is empty"},
		{"second sig bad", env(goodType, goodPayload, `[{"sig":"`+sig+`"},{"sig":"`+marker+`!"}]`, ""), "a signature's sig is not base64 text"},
		{"keyid a number", env(goodType, goodPayload, `[{"keyid":5,"sig":"`+sig+`"}]`, ""), "a signature's keyid is not text"},
	}
	for _, c := range envelopes {
		t.Run("envelope/"+c.name, func(t *testing.T) {
			t.Parallel()
			got, err := attest.ParseEnvelope([]byte(c.doc))
			refused(t, err, c.fault)
			if !reflect.DeepEqual(got, attest.Envelope{}) {
				t.Errorf("a refusal returned %+v", got)
			}
		})
	}

	// st builds a statement from its four members' JSON and anything
	// written after them.
	st := func(typ, subject, predicateType, predicate, more string) string {
		return `{"_type":` + typ + `,"subject":` + subject + `,"predicateType":` + predicateType +
			`,"predicate":` + predicate + more + `}`
	}
	goodT, goodPT, goodP := `"https://in-toto.io/Statement/v1"`, `"https://example.test/`+marker+`"`, `{"`+marker+`":1}`
	goodS := `[{"name":"` + marker + `","digest":{"sha256":"` + marker + `"}}]`
	statements := []struct{ name, doc, fault string }{
		{"not JSON", `{"_type":` + marker, "the statement is not valid JSON"},
		{"a list", `[` + st(goodT, goodS, goodPT, goodP, "") + `]`, "the statement is not a JSON object"},
		{"trailing data", st(goodT, goodS, goodPT, goodP, "") + ` "` + marker + `"`, "has data after its JSON object"},
		{"repeated subject", st(goodT, goodS, goodPT, goodP, `,"subject":[]`), "the statement repeats a member"},
		{"repeated digest", st(goodT, `[{"digest":{"sha256":"a"},"digest":{"sha256":"`+marker+`"}}]`, goodPT, goodP, ""), "the statement repeats a member"},
		{"repeated algorithm", st(goodT, `[{"digest":{"sha256":"a","sha256":"`+marker+`"}}]`, goodPT, goodP, ""), "the statement repeats a member"},
		{"repeated in predicate", st(goodT, goodS, goodPT, `{"a":[{"b":{"`+marker+`":1,"`+marker+`":2}}]}`, ""), "the statement repeats a member"},
		{"Subject", st(goodT, goodS, goodPT, goodP, `,"Subject":[]`), `differs from "subject" only in case`},
		{"_Type", st(goodT, goodS, goodPT, goodP, `,"_Type":"`+marker+`"`), `differs from "_type" only in case`},
		{"predicatetype", st(goodT, goodS, goodPT, goodP, `,"predicatetype":"`+marker+`"`), `differs from "predicateType" only in case`},
		{"Predicate", st(goodT, goodS, goodPT, goodP, `,"Predicate":{}`), `differs from "predicate" only in case`},
		{"CreatedAt", st(goodT, goodS, goodPT, goodP, `,"CreatedAt":"`+marker+`"`), `differs from "createdAt" only in case`},
		{"Digest", st(goodT, `[{"digest":{"sha256":"a"},"Digest":{"sha256":"`+marker+`"}}]`, goodPT, goodP, ""), `differs from "digest" only in case`},
		{"Name", st(goodT, `[{"Name":"`+marker+`","digest":{"sha256":"a"}}]`, goodPT, goodP, ""), `differs from "name" only in case`},
		{"attachment SHA256", st(goodT, goodS, goodPT, goodP, `,"attachments":[{"name":"a","SHA256":"`+marker+`"}]`), `differs from "sha256" only in case`},
		{"other _type", st(`"https://example.test/`+marker+`"`, goodS, goodPT, goodP, ""), "_type does not start with https://in-toto.io/Statement/"},
		{"_type a number", st(`1`, goodS, goodPT, goodP, ""), "_type does not start with https://in-toto.io/Statement/"},
		{"no _type", `{"subject":` + goodS + `,"predicateType":` + goodPT + `,"predicate":` + goodP + `}`, "_type does not start with https://in-toto.io/Statement/"},
		{"no subject member", `{"_type":` + goodT + `,"predicateType":` + goodPT + `,"predicate":` + goodP + `}`, "does not have exactly one subject"},
		{"null subject", st(goodT, `null`, goodPT, goodP, ""), "does not have exactly one subject"},
		{"no subject", st(goodT, `[]`, goodPT, goodP, ""), "does not have exactly one subject"},
		{"two subjects", st(goodT, `[{"digest":{"sha256":"a"}},{"digest":{"sha256":"`+marker+`"}}]`, goodPT, goodP, ""), "does not have exactly one subject"},
		{"subject an object", st(goodT, `{"digest":{"sha256":"`+marker+`"}}`, goodPT, goodP, ""), "subject is not a list of resource descriptors"},
		{"digest a string", st(goodT, `[{"digest":"`+marker+`"}]`, goodPT, goodP, ""), "subject is not a list of resource descriptors"},
		{"digest value a number", st(goodT, `[{"digest":{"sha256":1e999}}]`, goodPT, goodP, ""), "subject is not a list of resource descriptors"},
		{"no digest", st(goodT, `[{"name":"`+marker+`"}]`, goodPT, goodP, ""), "the statement's subject has no digest"},
		{"empty digest", st(goodT, `[{"name":"`+marker+`","digest":{}}]`, goodPT, goodP, ""), "the statement's subject has no digest"},
		{"null subject entry", st(goodT, `[null]`, goodPT, goodP, ""), "the statement's subject has no digest"},
		{"null digest value", st(goodT, `[{"digest":{"`+marker+`":null}}]`, goodPT, goodP, ""), "the statement's subject has an empty digest"},
		{"empty digest name", st(goodT, `[{"digest":{"":"`+marker+`"}}]`, goodPT, goodP, ""), "the statement's subject has an empty digest"},
		{"empty predicateType", st(goodT, goodS, `""`, goodP, ""), "predicateType is empty or not ASCII"},
		{"predicateType not ASCII", st(goodT, goodS, `"https://example.test/é`+marker+`"`, goodP, ""), "predicateType is empty or not ASCII"},
		{"predicateType a number", st(goodT, goodS, `3`, goodP, ""), "predicateType is empty or not ASCII"},
		{"no predicateType", `{"_type":` + goodT + `,"subject":` + goodS + `,"predicate":` + goodP + `}`, "predicateType is empty or not ASCII"},
		{"predicate a list", st(goodT, goodS, goodPT, `["`+marker+`"]`, ""), "predicate is not a JSON object"},
		{"predicate a string", st(goodT, goodS, goodPT, `"`+marker+`"`, ""), "predicate is not a JSON object"},
		{"predicate null", st(goodT, goodS, goodPT, `null`, ""), "predicate is not a JSON object"},
		{"no predicate", `{"_type":` + goodT + `,"subject":` + goodS + `,"predicateType":` + goodPT + `}`, "predicate is not a JSON object"},
		{"createdAt a number", st(goodT, goodS, goodPT, goodP, `,"createdAt":5`), "the statement's createdAt is not text"},
		{"stage an object", st(goodT, goodS, goodPT, goodP, `,"stage":{"`+marker+`":1}`), "the statement's stage is not text"},
		{"attachments an object", st(goodT, goodS, goodPT, goodP, `,"attachments":{"name":"`+marker+`"}`), "attachments are not a list of attachment references"},
	}
	for _, c := range statements {
		t.Run("statement/"+c.name, func(t *testing.T) {
			t.Parallel()
			got, err := attest.ParseStatement([]byte(c.doc))
			refused(t, err, c.fault)
			if !reflect.DeepEqual(got, attest.Statement{}) {
				t.Errorf("a refusal returned %+v", got)
			}
		})
	}
}

// refused checks that err is a refusal that names fault and echoes nothing
// of the document.
func refused(t *testing.T, err error, fault string) {
	t.Helper()
	if !errors.Is(err, kernel.ErrInvalid) {
		t.Fatalf("error = %v, want one matching kernel.ErrInvalid", err)
	}
	if !strings.Contains(err.Error(), fault) {
		t.Errorf("error = %q, want it to name %q", err, fault)
	}
	if strings.Contains(err.Error(), marker) || strings.Contains(err.Error(), "1e999") {
		t.Errorf("error = %q echoes the document", err)
	}
	// The kernel's own text describes a store record, not this fault.
	if strings.Contains(err.Error(), kernel.ErrInvalid.Error()) {
		t.Errorf("error = %q holds the sentinel's text", err)
	}
}

func TestUnitEnvelopeAlgorithms(t *testing.T) {
	t.Parallel()
	payload := []byte(statementJSON)
	key := rsaKey(t)
	for _, s := range []signer{rsaSigner("PKCS1v15", key, false), rsaSigner("PSS", key, true)} {
		env := parse(t, envelopeJSON(t, s, payload))
		// A key id that names the other scheme changes nothing: the key
		// decides, and both schemes are tried.
		for _, keyID := range []string{"alias", "alias;PS256", "alias;RS256", ""} {
			sig := attest.Signature{KeyID: keyID, Sig: env.Signatures[0].Sig}
			if err := env.Check(sig, &key.PublicKey); err != nil {
				t.Errorf("%s, key id %q: Check = %v, want nil", s.name, keyID, err)
			}
		}
	}

	// No other pairing of curve and hash is tried: a P-256 signature over
	// SHA-512 does not verify.
	p256 := ecdsaSigner(t, "P-256 with SHA-512", elliptic.P256(), sum512)
	env := parse(t, envelopeJSON(t, p256, payload))
	if err := env.Check(env.Signatures[0], p256.pub); !errors.Is(err, attest.ErrSignature) {
		t.Errorf("P-256 with SHA-512: Check = %v, want ErrSignature", err)
	}
	// Nor is a raw r||s signature read: only ASN.1 DER.
	raw := bytes.Repeat([]byte{0x01}, 64)
	if err := env.Check(attest.Signature{Sig: raw}, p256.pub); !errors.Is(err, attest.ErrSignature) {
		t.Errorf("raw ECDSA signature: Check = %v, want ErrSignature", err)
	}

	p224, err := ecdsa.GenerateKey(elliptic.P224(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	p224sig, err := ecdsa.SignASN1(rand.Reader, p224, sum256(attest.PAE(env.PayloadType, env.Payload)))
	if err != nil {
		t.Fatal(err)
	}
	x25519, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	edPub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	unsupported := map[string]crypto.PublicKey{
		"ECDSA P-224":              &p224.PublicKey,
		"ECDSA without a curve":    &ecdsa.PublicKey{},
		"X25519":                   x25519.PublicKey(),
		"short Ed25519":            ed25519.PublicKey(edPub[:16]),
		"Ed25519 by pointer":       &edPub,
		"RSA by value":             key.PublicKey,
		"RSA private key":          key,
		"nil":                      nil,
		"nil RSA pointer":          (*rsa.PublicKey)(nil),
		"nil ECDSA pointer":        (*ecdsa.PublicKey)(nil),
		"PEM text":                 "-----BEGIN PUBLIC KEY-----",
		"empty Ed25519":            ed25519.PublicKey(nil),
		"a key id":                 "alias;PS256",
		"bytes that are not a key": []byte("0123456789abcdef0123456789abcdef"),
	}
	for name, pub := range unsupported {
		if err := env.Check(attest.Signature{Sig: p224sig}, pub); !errors.Is(err, attest.ErrUnsupportedKey) {
			t.Errorf("%s: Check = %v, want ErrUnsupportedKey", name, err)
		}
	}
	// A key of another type, curve or pair never verifies a good signature.
	good := ecdsaSigner(t, "P-256", elliptic.P256(), sum256)
	env = parse(t, envelopeJSON(t, good, payload))
	if err := env.Check(env.Signatures[0], good.pub); err != nil {
		t.Fatalf("P-256: Check = %v, want nil", err)
	}
	for _, s := range signers(t) {
		if err := env.Check(env.Signatures[0], s.pub); !errors.Is(err, attest.ErrSignature) {
			t.Errorf("a P-256 signature under a %s key: Check = %v, want ErrSignature", s.name, err)
		}
	}
	// An RSA key too small for the standard library is a failed check, not
	// a pass.
	small := &rsa.PublicKey{N: key.N, E: 1}
	if err := env.Check(env.Signatures[0], small); !errors.Is(err, attest.ErrSignature) {
		t.Errorf("RSA key with exponent 1: Check = %v, want ErrSignature", err)
	}
	if err := env.Check(env.Signatures[0], &rsa.PublicKey{}); !errors.Is(err, attest.ErrSignature) {
		t.Errorf("RSA key without a modulus: Check = %v, want ErrSignature", err)
	}
}

func TestUnitStatementParses(t *testing.T) {
	t.Parallel()
	const doc = ` {
		"_type": "https://in-toto.io/Statement/v1",
		"subject": [{"name": "app.bin", "digest": {"sha256": "abc"}, "uri": "ignored"}],
		"predicateType": "https://slsa.dev/provenance/v1",
		"predicate": {"n": 1e999, "nested": {"A": 1, "a": 2}},
		"createdAt": "2026-12-27T10:00:00.000Z",
		"createdBy": "builder",
		"markdown": null,
		"stage": "prod",
		"attachments": [{"name": "report.pdf", "sha256": "def", "type": "application/pdf"}],
		"unknown": [1, {"x": null}],
		"SUBJECTS": "an unknown member, not a case variant"
	} `
	got, err := attest.ParseStatement([]byte(doc))
	if err != nil {
		t.Fatalf("ParseStatement: %v", err)
	}
	want := attest.Statement{
		Type:          "https://in-toto.io/Statement/v1",
		Subject:       []attest.ResourceDescriptor{{Name: "app.bin", Digest: map[string]string{"sha256": "abc"}}},
		PredicateType: "https://slsa.dev/provenance/v1",
		// The predicate's bytes as received: its members are not this
		// package's, so names that differ in case are two members.
		Predicate:   json.RawMessage(`{"n": 1e999, "nested": {"A": 1, "a": 2}}`),
		CreatedAt:   "2026-12-27T10:00:00.000Z",
		CreatedBy:   "builder",
		Stage:       "prod",
		Attachments: []attest.AttachmentRef{{Name: "report.pdf", SHA256: "def", Type: "application/pdf"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("statement = %+v\nwant %+v", got, want)
	}

	// The entity form of a digest has no sha256.
	entity := `{"_type":"https://in-toto.io/Statement/v0.1","subject":[{"digest":{"model":"m-1"}}],` +
		`"predicateType":"t","predicate":{}}`
	got, err = attest.ParseStatement([]byte(entity))
	if err != nil {
		t.Fatalf("entity statement: %v", err)
	}
	if got.Subject[0].Digest["model"] != "m-1" || string(got.Predicate) != "{}" || got.Attachments != nil {
		t.Errorf("entity statement = %+v", got)
	}

	// Unknown members beside the envelope's own are ignored, attachments
	// included, and a signature may have no key id.
	raw := `{"payloadType":"` + attest.PayloadType + `","payload":"e30","signatures":[{"sig":"AQ"},{"keyid":null,"sig":"Ag"}],` +
		`"attachments":[{"name":"a"}],"mediaType":"x"}`
	env, err := attest.ParseEnvelope([]byte(raw))
	if err != nil {
		t.Fatalf("ParseEnvelope: %v", err)
	}
	wantEnv := attest.Envelope{
		PayloadType: attest.PayloadType,
		Payload:     []byte("{}"),
		Signatures:  []attest.Signature{{Sig: []byte{1}}, {Sig: []byte{2}}},
	}
	if !reflect.DeepEqual(env, wantEnv) {
		t.Errorf("envelope = %+v, want %+v", env, wantEnv)
	}
}
