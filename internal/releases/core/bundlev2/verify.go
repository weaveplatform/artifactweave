package bundlev2

import (
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/secure-systems-lab/go-securesystemslib/dsse"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// untrusted is a refusal of Verify. reason is fixed text or names the
// envelope's keyid; it never holds a signature or a payload.
func untrusted(reason string) error {
	return fmt.Errorf("release bundle envelope: %s: %w", reason, kernel.ErrInvalid)
}

// Verify checks the one signature of envelope against the trusted key
// stored under its keyid and returns that name and the decoded statement.
// kernel.ErrInvalid, with a text that names why and echoes no signature, for
// a malformed envelope, an unknown keyid or a signature that does not
// verify.
//
// keyid only finds the key; the key alone decides the algorithm. An RSA key
// verifies RSASSA-PKCS1-v1_5 with SHA-256 over the pre-authentication
// encoding. A GPG key verifies the decoded sig as a detached armoured
// signature over the same bytes, and the key that made it must be the one
// stored under keyid. A key of any other type is refused, the empty type
// included: that is a stored key that no longer parses, whose nil public
// key would otherwise read as an OpenPGP key's.
func Verify(ctx context.Context, envelopeJSON []byte, keys accessapi.TrustedKeys) (string, []byte, error) {
	var env envelope
	if err := json.Unmarshal(envelopeJSON, &env); err != nil {
		return "", nil, untrusted("it is not a DSSE envelope")
	}
	switch {
	case env.PayloadType != PayloadType:
		return "", nil, untrusted("its payloadType is not " + PayloadType)
	case len(env.Signatures) != 1:
		return "", nil, untrusted(fmt.Sprintf("it carries %d signatures, not one", len(env.Signatures)))
	}
	payload, err := base64.StdEncoding.DecodeString(env.Payload)
	if err != nil || len(payload) == 0 {
		return "", nil, untrusted("its payload is not base64 text")
	}
	keyID := env.Signatures[0].KeyID
	signature, err := base64.StdEncoding.DecodeString(env.Signatures[0].Sig)
	if err != nil || len(signature) == 0 {
		return "", nil, untrusted("its signature is not base64 text")
	}
	key, public, err := keys.ByAlias(ctx, keyID)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		return "", nil, untrusted(fmt.Sprintf("no trusted key is stored under %q", keyID))
	case err != nil:
		return "", nil, fmt.Errorf("read the trusted key %q: %w", keyID, err)
	}
	message := dsse.PAE(PayloadType, payload)
	switch key.Type {
	case string(accessapi.KeypairRSA):
		rsaKey, ok := public.(*rsa.PublicKey)
		if !ok {
			return "", nil, untrusted(fmt.Sprintf("the trusted key %q holds no RSA public key", keyID))
		}
		sum := sha256.Sum256(message)
		if rsa.VerifyPKCS1v15(rsaKey, crypto.SHA256, sum[:], signature) != nil {
			return "", nil, untrusted(fmt.Sprintf("the signature does not verify against the trusted key %q", keyID))
		}
	case string(accessapi.KeypairGPG):
		made, err := keys.Verify(ctx, message, signature)
		switch {
		case errors.Is(err, kernel.ErrInvalid):
			return "", nil, untrusted(fmt.Sprintf("the signature does not verify against the trusted key %q", keyID))
		case err != nil:
			return "", nil, fmt.Errorf("verify against the trusted key %q: %w", keyID, err)
		case made.Kid != key.Kid:
			return "", nil, untrusted(fmt.Sprintf("the signature was made by another trusted key than %q", keyID))
		}
	default:
		return "", nil, untrusted(fmt.Sprintf("the trusted key %q of type %q verifies no release bundle", keyID, key.Type))
	}
	return keyID, payload, nil
}
