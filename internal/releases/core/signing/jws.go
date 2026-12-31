package signing

import (
	"crypto"
	"crypto/ed25519"
	"crypto/rsa"
	"encoding/json"
	"fmt"
	"time"

	pgped25519 "github.com/ProtonMail/go-crypto/openpgp/ed25519"
	"github.com/ProtonMail/go-crypto/openpgp/eddsa"
	"github.com/go-jose/go-jose/v4"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
)

// JWSClaims is the payload of a release bundle version's JWS form, the
// fields research 17 (section 5) lists for the Artifactory version's jws
// format. Signature is the version's detached OpenPGP signature.
type JWSClaims struct {
	ID           string             `json:"id"`
	Name         string             `json:"name"`
	Version      string             `json:"version"`
	Created      time.Time          `json:"created"`
	Description  string             `json:"description"`
	ReleaseNotes model.ReleaseNotes `json:"release_notes"`
	Type         string             `json:"type"`
	Signature    string             `json:"signature"`
	Artifacts    []JWSArtifact      `json:"artifacts"`
}

// JWSArtifact is one artifact of the JWS payload; Checksum is its SHA-256.
type JWSArtifact struct {
	RepoPath string `json:"repo_path"`
	Checksum string `json:"checksum"`
}

// SignJWS signs claims as a compact JWS with the private material of key's
// OpenPGP primary key: RS256 for an RSA key, EdDSA for an Ed25519 key, and
// kid set to the key's alias. The algorithm and key choice are
// artifactweave's own [I]. When claims.Signature is empty it is filled with
// a detached signature over canonical, so one call yields the JWS of a newly
// signed manifest. passphrase chooses as Sign's does. A key of any other
// algorithm, or one that does not unlock, matches kernel.ErrInvalid.
//
// The JWS is built at signing time and stored (RB-05): an edge never holds
// the private key, so it cannot rebuild it when the version is read.
func SignJWS(canonical []byte, claims JWSClaims, key accessapi.BundleSigningKey, passphrase string) (string, error) {
	chosen, err := choose(key, passphrase)
	if err != nil {
		return "", err
	}
	signer, err := unlock(key.PrivateKey, chosen)
	if err != nil {
		return "", err
	}
	alg, private, err := jwsKey(signer.PrivateKey.PrivateKey)
	if err != nil {
		return "", err
	}
	if claims.Signature == "" {
		signature, err := Sign(canonical, key, passphrase)
		if err != nil {
			return "", err
		}
		claims.Signature = string(signature)
	}
	if claims.Artifacts == nil {
		claims.Artifacts = []JWSArtifact{}
	}
	payload, err := json.Marshal(claims)
	if err != nil {
		return "", fmt.Errorf("signing: encode the JWS claims: %w", err)
	}
	s, err := jose.NewSigner(jose.SigningKey{
		Algorithm: alg, Key: jose.JSONWebKey{Key: private, KeyID: key.Alias, Algorithm: string(alg)},
	}, nil)
	if err != nil {
		return "", fmt.Errorf("signing: prepare the JWS signer: %w", err)
	}
	obj, err := s.Sign(payload)
	if err != nil {
		return "", fmt.Errorf("signing: sign the JWS: %w", err)
	}
	compact, err := obj.CompactSerialize()
	if err != nil {
		return "", fmt.Errorf("signing: serialise the JWS: %w", err)
	}
	return compact, nil
}

// jwsKey maps an unlocked OpenPGP private key to its JOSE algorithm and Go
// key. Ed25519 comes in two OpenPGP encodings: the legacy EdDSA packet that
// gpg writes, whose D is the RFC 8032 seed, and the v6 Ed25519 packet.
func jwsKey(k crypto.PrivateKey) (jose.SignatureAlgorithm, crypto.Signer, error) {
	switch k := k.(type) {
	case *rsa.PrivateKey:
		return jose.RS256, k, nil
	case *eddsa.PrivateKey:
		if k.GetCurve().GetCurveName() == "ed25519" && len(k.D) == ed25519.SeedSize {
			return jose.EdDSA, ed25519.NewKeyFromSeed(k.D), nil
		}
	case *pgped25519.PrivateKey:
		return jose.EdDSA, ed25519.NewKeyFromSeed(k.Seed()), nil
	}
	return "", nil, invalid(reasonNoJWSAlgorithm)
}
