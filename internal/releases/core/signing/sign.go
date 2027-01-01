package signing

import (
	"bytes"
	"context"
	"crypto"
	"errors"
	"fmt"
	"strings"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/packet"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// Refusal reasons. They are fixed text: no error of this package quotes key
// material, a passphrase or a signature.
const (
	reasonNoPrivateKey   = "the signing key has no private key"
	reasonKeyUnreadable  = "the signing key is not an ASCII-armoured OpenPGP private key"
	reasonWrongPassword  = "the passphrase does not unlock the signing key"
	reasonNotSigned      = "the manifest carries no signature"
	reasonNoTrustedKeys  = "no trusted keys are available to verify the signature"
	reasonNoJWSAlgorithm = "the signing key's algorithm has no JWS form; use an RSA or Ed25519 key"
)

// invalidError is a refusal whose text is the client's whole message,
// without kernel.ErrInvalid's own text, which the handlers would otherwise
// send before it; it still matches kernel.ErrInvalid.
type invalidError struct{ msg string }

func (e *invalidError) Error() string { return e.msg }

func (e *invalidError) Unwrap() error { return kernel.ErrInvalid }

func invalid(reason string) error { return &invalidError{msg: reason} }

// fromAccess turns an access refusal, whose text starts with
// kernel.ErrInvalid's, into one carrying the reason alone. The access
// contract keeps key material out of its error text.
func fromAccess(err error) error {
	if !errors.Is(err, kernel.ErrInvalid) {
		return err
	}
	return invalid(strings.TrimPrefix(err.Error(), kernel.ErrInvalid.Error()+": "))
}

// Sign writes a detached, armoured OpenPGP signature over canonical with
// key's private half. passphrase is the request's X-GPG-PASSPHRASE: when it
// is non-empty it wins over the stored one, which is used when the header is
// absent (decision 0023). A passphrase that does not unlock the key matches
// kernel.ErrInvalid and nothing is signed; that a wrong passphrase is a 400
// is artifactweave's own [I].
func Sign(canonical []byte, key accessapi.BundleSigningKey, passphrase string) ([]byte, error) {
	passphrase, err := choose(key, passphrase)
	if err != nil {
		return nil, err
	}
	return SignArmoured(canonical, key.PrivateKey, passphrase)
}

// choose returns the passphrase that unlocks key for a request that sent
// passphrase: the request's when it sent one, else the stored one. A key
// without a private half signs nothing.
func choose(key accessapi.BundleSigningKey, passphrase string) (string, error) {
	if key.PrivateKey == "" {
		return "", invalid(reasonNoPrivateKey)
	}
	if passphrase == "" {
		passphrase = key.Passphrase
	}
	return passphrase, nil
}

// SignArmoured writes a detached, armoured OpenPGP signature over message
// with the armoured private key privateKey, unlocked with passphrase when it
// is encrypted. It is the signing both release bundle versions share: v1's
// Sign chooses the passphrase first, and v2 passes a key pair's own. A key
// that does not parse and a passphrase that does not unlock it match
// kernel.ErrInvalid, with a fixed text.
func SignArmoured(message []byte, privateKey, passphrase string) ([]byte, error) {
	signer, err := unlock(privateKey, passphrase)
	if err != nil {
		return nil, err
	}
	var signature bytes.Buffer
	// SHA-256 named rather than left to the library's default, which a
	// later go-crypto may change under signatures edges already verify.
	if err := openpgp.ArmoredDetachSign(&signature, signer, bytes.NewReader(message),
		&packet.Config{DefaultHash: crypto.SHA256}); err != nil {
		// The library's text names the algorithm or the hash, never the key.
		return nil, fmt.Errorf("signing: sign the manifest: %w", err)
	}
	return signature.Bytes(), nil
}

// unlock reads the private half of an armoured key and decrypts it with
// passphrase. The library's parse and decrypt errors are dropped rather than
// wrapped: they are not secrets, but nothing about the key's packets helps a
// caller, and a fixed reason is easy to keep free of key material.
func unlock(privateKey, passphrase string) (*openpgp.Entity, error) {
	ring, err := openpgp.ReadArmoredKeyRing(strings.NewReader(privateKey))
	if err != nil || len(ring) == 0 || ring[0].PrivateKey == nil {
		return nil, invalid(reasonKeyUnreadable)
	}
	signer := ring[0]
	if signer.PrivateKey.Encrypted {
		if err := signer.DecryptPrivateKeys([]byte(passphrase)); err != nil {
			return nil, invalid(reasonWrongPassword)
		}
	}
	return signer, nil
}

// Verifier checks a detached signature over message against a set of keys
// and returns the key that made it. access/api.TrustedKeys satisfies it.
type Verifier interface {
	Verify(ctx context.Context, message, signature []byte) (accessapi.TrustedKey, error)
}

var _ Verifier = accessapi.TrustedKeys(nil)

// Check verifies signature over canonical through v, the one path an edge's
// distribution (DIST-03) and an import (RB-07) share. Every refusal, an
// absent signature, no verifier or a signature that does not verify, matches
// kernel.ErrInvalid.
func Check(ctx context.Context, v Verifier, canonical, signature []byte) (accessapi.TrustedKey, error) {
	if len(bytes.TrimSpace(signature)) == 0 {
		return accessapi.TrustedKey{}, invalid(reasonNotSigned)
	}
	if v == nil {
		return accessapi.TrustedKey{}, invalid(reasonNoTrustedKeys)
	}
	k, err := v.Verify(ctx, canonical, signature)
	if err != nil {
		return accessapi.TrustedKey{}, fromAccess(err)
	}
	return k, nil
}
