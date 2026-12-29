package attest

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/json"
	"errors"

	"github.com/secure-systems-lab/go-securesystemslib/dsse"
)

// PayloadType is the payload type of every envelope evidence accepts: an
// in-toto statement.
const PayloadType = "application/vnd.in-toto+json"

var (
	// ErrSignature reports that a key did not make a signature over an
	// envelope's payload and payload type.
	ErrSignature = errors.New("attest: the signature does not verify")
	// ErrUnsupportedKey reports a public key of a type, curve or size that
	// Check has no algorithm for.
	ErrUnsupportedKey = errors.New("attest: unsupported public key")
)

// Signature is one signature of an envelope.
type Signature struct {
	// KeyID is the signer's name for its key, empty when the envelope gives
	// none. It is a hint for finding the key and is not signed.
	KeyID string
	// Sig is the decoded signature.
	Sig []byte
}

// Envelope is a parsed DSSE envelope. It is for reading: the caller keeps
// the bytes it parsed, and nothing re-encodes an Envelope.
type Envelope struct {
	PayloadType string
	// Payload is the decoded payload, exactly the bytes the signatures
	// cover.
	Payload    []byte
	Signatures []Signature
}

// envelopeShape lists attachments, which this package does not read, so
// that a case variant of it is refused before the upload path reads it.
var envelopeShape = &shape{
	known: []string{"payloadType", "payload", "signatures", "attachments"},
	below: map[string]*shape{
		"signatures":  {known: []string{"keyid", "sig"}},
		"attachments": {known: []string{"name", "sha256", "type"}},
	},
}

// ParseEnvelope parses a DSSE envelope. A malformed one is refused with an
// error that matches kernel.ErrInvalid and names the fault. It verifies
// nothing: Check does.
func ParseEnvelope(raw []byte) (Envelope, error) {
	doc, err := members(raw, "envelope", envelopeShape)
	if err != nil {
		return Envelope{}, err
	}
	if t, ok := text(doc["payloadType"]); !ok || t != PayloadType {
		return Envelope{}, invalidf("the envelope's payloadType is not %s", PayloadType)
	}
	env := Envelope{PayloadType: PayloadType}
	encoded, ok := text(doc["payload"])
	if ok {
		env.Payload, ok = decodeBase64(encoded)
	}
	switch {
	case !ok:
		return Envelope{}, invalidf("the envelope's payload is not base64 text")
	case len(env.Payload) == 0:
		return Envelope{}, invalidf("the envelope's payload is empty")
	}
	if absent(doc["signatures"]) {
		return Envelope{}, invalidf("the envelope has no signature")
	}
	var sigs []map[string]json.RawMessage
	if err := json.Unmarshal(doc["signatures"], &sigs); err != nil {
		return Envelope{}, invalidf("the envelope's signatures are not a list of objects")
	}
	if len(sigs) == 0 {
		return Envelope{}, invalidf("the envelope has no signature")
	}
	for _, s := range sigs {
		sig, err := parseSignature(s)
		if err != nil {
			return Envelope{}, err
		}
		env.Signatures = append(env.Signatures, sig)
	}
	return env, nil
}

func parseSignature(doc map[string]json.RawMessage) (Signature, error) {
	// A null element decodes to a nil map.
	if doc == nil {
		return Signature{}, invalidf("the envelope's signatures are not a list of objects")
	}
	var out Signature
	if !absent(doc["keyid"]) {
		id, ok := text(doc["keyid"])
		if !ok {
			return Signature{}, invalidf("a signature's keyid is not text")
		}
		out.KeyID = id
	}
	encoded, ok := text(doc["sig"])
	if ok {
		out.Sig, ok = decodeBase64(encoded)
	}
	switch {
	case !ok:
		return Signature{}, invalidf("a signature's sig is not base64 text")
	case len(out.Sig) == 0:
		return Signature{}, invalidf("a signature's sig is empty")
	}
	return out, nil
}

// PAE is the DSSE pre-authentication encoding of a payload and its type,
// the bytes a signature covers.
func PAE(payloadType string, payload []byte) []byte { return dsse.PAE(payloadType, payload) }

// Check reports whether key made s over the envelope's payload and payload
// type: nil when it did, ErrSignature when it did not, and ErrUnsupportedKey
// for a key it has no algorithm for.
//
// The key alone decides the algorithm, never s.KeyID, which the signer
// writes and no signature covers. An RSA key is tried with PKCS#1 v1.5 and
// with PSS, both over SHA-256. An ECDSA key takes the hash of its curve
// (P-256 SHA-256, P-384 SHA-384, P-521 SHA-512) and an ASN.1 DER signature.
// No other pairing is tried.
func (e Envelope) Check(s Signature, key crypto.PublicKey) error {
	msg := PAE(e.PayloadType, e.Payload)
	switch k := key.(type) {
	case *rsa.PublicKey:
		if k == nil {
			return ErrUnsupportedKey
		}
		sum := sha256.Sum256(msg)
		if rsa.VerifyPKCS1v15(k, crypto.SHA256, sum[:], s.Sig) == nil {
			return nil
		}
		// The salt length is not fixed: signers use the hash's length or
		// the longest the key allows, and both are sound.
		if rsa.VerifyPSS(k, crypto.SHA256, sum[:], s.Sig, &rsa.PSSOptions{SaltLength: rsa.PSSSaltLengthAuto}) == nil {
			return nil
		}
		return ErrSignature
	case *ecdsa.PublicKey:
		if k == nil {
			return ErrUnsupportedKey
		}
		sum, ok := curveDigest(k.Curve, msg)
		if !ok {
			return ErrUnsupportedKey
		}
		if !ecdsa.VerifyASN1(k, sum, s.Sig) {
			return ErrSignature
		}
		return nil
	case ed25519.PublicKey:
		// ed25519.Verify panics on a key of another length.
		if len(k) != ed25519.PublicKeySize {
			return ErrUnsupportedKey
		}
		if !ed25519.Verify(k, msg, s.Sig) {
			return ErrSignature
		}
		return nil
	default:
		return ErrUnsupportedKey
	}
}

// curveDigest hashes msg with the one hash this package pairs with curve.
func curveDigest(curve elliptic.Curve, msg []byte) ([]byte, bool) {
	switch curve {
	case elliptic.P256():
		sum := sha256.Sum256(msg)
		return sum[:], true
	case elliptic.P384():
		sum := sha512.Sum384(msg)
		return sum[:], true
	case elliptic.P521():
		sum := sha512.Sum512(msg)
		return sum[:], true
	default:
		return nil, false
	}
}
