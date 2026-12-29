package trusted

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"

	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/keymaterial"
)

// Invalid is a refused key or signature. It matches kernel.ErrInvalid, and
// its text is the reason alone, safe to answer a client with: it never holds
// key or signature material.
type Invalid struct{ Reason string }

func (e Invalid) Error() string { return e.Reason }

// Unwrap makes errors.Is(err, kernel.ErrInvalid) hold, which the
// access/api.TrustedKeys contract promises.
func (Invalid) Unwrap() error { return kernel.ErrInvalid }

func invalid(format string, a ...any) error { return Invalid{Reason: fmt.Sprintf(format, a...)} }

// openPGPMarker tells armour from PEM. Any armour, private included, takes
// the OpenPGP path, where CheckPublic refuses what is not public.
const openPGPMarker = "-----BEGIN PGP "

const publicBlock = "-----BEGIN PGP PUBLIC KEY BLOCK-----"

var errOneKey = invalid("The public key must hold exactly one key")

// errKeyType lists every key Add accepts, for a well-formed block that is
// none of them: a certificate, or a key of another algorithm or curve.
var errKeyType = invalid(
	"The public key must be an OpenPGP public key, or one PEM public key that is RSA, " +
		"ECDSA on P-256, P-384 or P-521, or Ed25519")

// parse validates key and derives the fields the API reports, Type among
// them. Kid and Alias are left for the caller. The entity is nil for a PEM
// key, which never verifies a release bundle.
func parse(key string) (model.TrustedKey, *openpgp.Entity, error) {
	if strings.TrimSpace(key) == "" {
		return model.TrustedKey{}, nil, invalid("A public key is required")
	}
	// Armour decides the path, so an armoured key is an OpenPGP key whatever
	// algorithm it holds, and no PEM key can reach Verify's ring.
	if strings.Contains(key, openPGPMarker) {
		return parseOpenPGP(key)
	}
	k, _, err := parsePEM(key)
	return k, nil, err
}

func parseOpenPGP(key string) (model.TrustedKey, *openpgp.Entity, error) {
	if err := keymaterial.CheckPublic(keymaterial.GPG, key); err != nil {
		return model.TrustedKey{}, nil, fromKeymaterial(err)
	}
	// CheckPublic admits several blocks, and ReadArmoredKeyRing reads only
	// the first: a second block would be stored, exported and never parsed.
	if strings.Count(key, publicBlock) != 1 {
		return model.TrustedKey{}, nil, errOneKey
	}
	list, err := openpgp.ReadArmoredKeyRing(strings.NewReader(key))
	if err != nil || len(list) != 1 {
		return model.TrustedKey{}, nil, errOneKey
	}
	e := list[0]
	k := model.TrustedKey{
		PublicKey:   key,
		Fingerprint: hex.EncodeToString(e.PrimaryKey.Fingerprint),
		IssuedOn:    e.PrimaryKey.CreationTime.UTC(),
		Type:        keymaterial.GPG,
	}
	if id := e.PrimaryIdentity(); id != nil && id.UserId != nil {
		k.IssuedBy = id.UserId.Name
		if id.UserId.Email != "" {
			k.IssuedBy += " <" + id.UserId.Email + ">"
		}
		k.IssuedBy = strings.TrimSpace(k.IssuedBy)
	}
	if sig, _ := e.PrimarySelfSignature(); sig != nil && sig.KeyLifetimeSecs != nil && *sig.KeyLifetimeSecs > 0 {
		k.ValidUntil = k.IssuedOn.Add(time.Duration(*sig.KeyLifetimeSecs) * time.Second)
	}
	return k, e, nil
}

// parsePEM reads the one PEM public key in key: RSA, ECDSA on P-256, P-384
// or P-521, or Ed25519. It returns the key itself too, which ByAlias hands
// to the evidence module.
func parsePEM(key string) (model.TrustedKey, crypto.PublicKey, error) {
	// Framing first: pem.Decode skips bytes before a block, and a private
	// key or a second block must be refused by name, not passed over.
	if err := keymaterial.CheckPublicPEM(key); err != nil {
		return model.TrustedKey{}, nil, fromKeymaterial(err)
	}
	block, rest := pem.Decode([]byte(key))
	if block == nil || strings.TrimSpace(string(rest)) != "" {
		return model.TrustedKey{}, nil, errOneKey
	}
	pub, keyType := publicKeyOf(block)
	if keyType == "" {
		return model.TrustedKey{}, nil, errKeyType
	}
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		return model.TrustedKey{}, nil, errKeyType
	}
	// The fingerprint of a PEM key is inferred [I]: 7.x documents none, and
	// the SHA-256 of the DER SubjectPublicKeyInfo is the form PKIX tools
	// print, independent of the PEM wrapping the key arrived in.
	sum := sha256.Sum256(der)
	return model.TrustedKey{PublicKey: key, Fingerprint: hex.EncodeToString(sum[:]), Type: keyType}, pub, nil
}

// publicKeyOf returns the key a PEM block holds and its type, or an empty
// type for anything that is not an accepted key. A certificate is not a
// key: trusting one would trust it past its expiry and without its chain.
func publicKeyOf(block *pem.Block) (crypto.PublicKey, string) {
	var parsed any
	var err error
	switch block.Type {
	case "PUBLIC KEY":
		parsed, err = x509.ParsePKIXPublicKey(block.Bytes)
	case "RSA PUBLIC KEY":
		parsed, err = x509.ParsePKCS1PublicKey(block.Bytes)
	default:
		return nil, ""
	}
	if err != nil {
		return nil, ""
	}
	switch pub := parsed.(type) {
	case *rsa.PublicKey:
		return pub, keymaterial.RSA
	case *ecdsa.PublicKey:
		switch pub.Curve {
		case elliptic.P256(), elliptic.P384(), elliptic.P521():
			return pub, keymaterial.ECDSA
		}
	case ed25519.PublicKey:
		return pub, keymaterial.Ed25519
	}
	return nil, ""
}

// typed returns k with its Type read from its key text: GPG for armour,
// the PEM key's type otherwise, and empty for a stored key that no longer
// parses. Stores never hold the type, so every key the service returns
// passes through here.
func typed(k model.TrustedKey) model.TrustedKey {
	k.Type = ""
	if strings.Contains(k.PublicKey, openPGPMarker) {
		k.Type = keymaterial.GPG
	} else if parsed, _, err := parsePEM(k.PublicKey); err == nil {
		k.Type = parsed.Type
	}
	return k
}

// untyped returns k as a store holds it, without its Type.
func untyped(k model.TrustedKey) model.TrustedKey {
	k.Type = ""
	return k
}

// fromKeymaterial turns CheckPublic's refusal into an Invalid with the
// reason alone; CheckPublic never puts key material in its errors.
func fromKeymaterial(err error) error {
	if !errors.Is(err, keymaterial.ErrInvalid) {
		return invalid("The public key is invalid")
	}
	reason := strings.TrimPrefix(err.Error(), keymaterial.ErrInvalid.Error()+": ")
	return invalid("Invalid public key: %s", reason)
}
