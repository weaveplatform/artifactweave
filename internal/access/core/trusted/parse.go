package trusted

import (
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

// parse validates key and derives the fields the API reports. Kid and Alias
// are left for the caller. The entity is nil for an RSA key, which never
// verifies a signature.
func parse(key string) (model.TrustedKey, *openpgp.Entity, error) {
	if strings.TrimSpace(key) == "" {
		return model.TrustedKey{}, nil, invalid("A public key is required")
	}
	if strings.Contains(key, openPGPMarker) {
		return parseOpenPGP(key)
	}
	k, err := parseRSA(key)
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

func parseRSA(key string) (model.TrustedKey, error) {
	if err := keymaterial.CheckPublic(keymaterial.RSA, key); err != nil {
		return model.TrustedKey{}, fromKeymaterial(err)
	}
	block, rest := pem.Decode([]byte(key))
	if block == nil || strings.TrimSpace(string(rest)) != "" {
		return model.TrustedKey{}, errOneKey
	}
	var pub *rsa.PublicKey
	switch block.Type {
	case "PUBLIC KEY":
		parsed, err := x509.ParsePKIXPublicKey(block.Bytes)
		if err == nil {
			pub, _ = parsed.(*rsa.PublicKey)
		}
	case "RSA PUBLIC KEY":
		pub, _ = x509.ParsePKCS1PublicKey(block.Bytes)
	}
	if pub == nil {
		return model.TrustedKey{}, invalid("The public key must be an OpenPGP or RSA public key")
	}
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		return model.TrustedKey{}, invalid("The public key must be an OpenPGP or RSA public key")
	}
	// The fingerprint of an RSA key is inferred [I]: 7.x documents none, and
	// the SHA-256 of the DER SubjectPublicKeyInfo is the form PKIX tools
	// print, independent of the PEM wrapping the key arrived in.
	sum := sha256.Sum256(der)
	return model.TrustedKey{PublicKey: key, Fingerprint: hex.EncodeToString(sum[:])}, nil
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
