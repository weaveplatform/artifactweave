package bundlev2

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/armor"
	"github.com/ProtonMail/go-crypto/openpgp/packet"
	"github.com/secure-systems-lab/go-securesystemslib/dsse"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/platform/keymaterial"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/signing"
)

// defaultKeyBits is the size of the RSA key inside the default pair (ruling
// R4), as captured.
const defaultKeyBits = 2048

// errPrepareInTx refuses a Prepare that would create the default pair
// inside its caller's transaction.
var errPrepareInTx = errors.New("bundlev2: Prepare called inside a transaction")

// Signer signs the statement of a version with a key pair of the key pair
// API. Every refusal carries the pair's name alone: no key text, passphrase
// or error of a signing library leaves it.
type Signer struct {
	Keys accessapi.Keys
	// Ensurer creates the default pair on first use; without it the
	// default pair must exist already.
	Ensurer accessapi.KeypairEnsurer
	// InTx is the store's own probe for a transaction in ctx. The ports
	// cannot tell, and Prepare must refuse one; nil means never in one.
	InTx func(context.Context) bool
	// Now is the clock a GPG key's expiry is judged by; nil means time.Now.
	Now func() time.Time
}

// envelope is the DSSE envelope as release-bundle.json.evd holds it.
type envelope struct {
	Payload     string              `json:"payload"`
	PayloadType string              `json:"payloadType"` //nolint:tagliatelle // DSSE's name
	Signatures  []envelopeSignature `json:"signatures"`
}

type envelopeSignature struct {
	KeyID string `json:"keyid"`
	Sig   string `json:"sig"`
}

func keyNotFound(name string) error {
	return apierror.New(http.StatusNotFound, "Key-pair "+name+" not found")
}

func pairName(keyName string) string {
	if keyName == "" {
		return model.DefaultKeyName
	}
	return keyName
}

// Resolve returns the name of the pair that would sign for keyName ("" for
// the default) after checking that it can. It reads only: the default pair
// is not created, and its absence is no error, since Prepare creates it.
func (s Signer) Resolve(ctx context.Context, keyName string) (string, error) {
	name := pairName(keyName)
	k, err := s.Keys.Keypair(ctx, name)
	switch {
	case errors.Is(err, kernel.ErrNotFound) && keyName == "":
		return name, nil
	case errors.Is(err, kernel.ErrNotFound):
		return "", keyNotFound(name)
	case err != nil:
		return "", fmt.Errorf("read the key pair %s: %w", name, err)
	}
	return name, s.usable(k)
}

// Prepare is Resolve, and creates the default pair when keyName is "" and
// none exists. It must be called outside a transaction: the creation is a
// plain insert that joins the one in ctx, and on PostgreSQL the loser of
// two first creations would have its transaction aborted by the unique
// violation, so its re-read would fail. The refusal comes before anything
// is read, so it does not depend on whether the pair exists.
func (s Signer) Prepare(ctx context.Context, keyName string) (string, error) {
	if s.InTx != nil && s.InTx(ctx) {
		return "", fmt.Errorf("%w: %w", errPrepareInTx, kernel.ErrStore)
	}
	if keyName != "" {
		return s.Resolve(ctx, keyName)
	}
	k, err := s.Keys.Keypair(ctx, model.DefaultKeyName)
	if errors.Is(err, kernel.ErrNotFound) {
		k, err = s.createDefault(ctx)
	}
	if err != nil {
		return "", err
	}
	return k.Name, s.usable(k)
}

// createDefault stores a new default pair unless another caller did first,
// and returns the pair that is stored.
func (s Signer) createDefault(ctx context.Context) (accessapi.Keypair, error) {
	if s.Ensurer == nil {
		return accessapi.Keypair{}, keyNotFound(model.DefaultKeyName)
	}
	k, err := newDefaultPair()
	if err != nil {
		return accessapi.Keypair{}, err
	}
	stored, err := s.Ensurer.EnsureKeypair(ctx, k)
	if err != nil {
		return accessapi.Keypair{}, fmt.Errorf("create the key pair %s: %w", model.DefaultKeyName, err)
	}
	return stored, nil
}

// newDefaultPair generates the default pair as JFrog makes its own: an
// OpenPGP key, RSA, that never expires and has no passphrase. The encryption
// subkey the library adds is left out, since the pair only signs.
func newDefaultPair() (accessapi.Keypair, error) {
	e, err := openpgp.NewEntity(model.DefaultKeyName, "", "", &packet.Config{
		Algorithm: packet.PubKeyAlgoRSA, RSABits: defaultKeyBits,
	})
	if err != nil {
		return accessapi.Keypair{}, fmt.Errorf("generate the key pair %s: %w", model.DefaultKeyName, err)
	}
	e.Subkeys = nil
	private, err := armoured(openpgp.PrivateKeyType, func(w io.Writer) error { return e.SerializePrivateWithoutSigning(w, nil) })
	if err != nil {
		return accessapi.Keypair{}, err
	}
	public, err := armoured(openpgp.PublicKeyType, e.Serialize)
	if err != nil {
		return accessapi.Keypair{}, err
	}
	return accessapi.Keypair{
		Name: model.DefaultKeyName, Type: accessapi.KeypairGPG, Alias: model.DefaultKeyName,
		PublicKey: public, PrivateKey: private,
	}, nil
}

// armoured is what write writes, as an armoured block of blockType.
func armoured(blockType string, write func(io.Writer) error) (string, error) {
	var out bytes.Buffer
	w, err := armor.Encode(&out, blockType, nil)
	if err == nil {
		err = errors.Join(write(w), w.Close())
	}
	if err != nil {
		return "", fmt.Errorf("write the key pair %s: %w", model.DefaultKeyName, err)
	}
	return out.String(), nil
}

// usable refuses a pair that cannot sign a release bundle: one that is
// neither RSA nor GPG, as JFrog's pairs are, and a GPG key that has expired.
func (s Signer) usable(k accessapi.Keypair) error {
	switch k.Type {
	case accessapi.KeypairRSA:
		return nil
	case accessapi.KeypairGPG:
		if s.expired(k) {
			return apierror.New(http.StatusBadRequest, "Key-pair "+k.Name+" has expired")
		}
		return nil
	default:
		return apierror.New(http.StatusBadRequest,
			"Key-pair "+k.Name+" of type "+string(k.Type)+" cannot sign a Release Bundle")
	}
}

// expired reports whether the GPG pair's key is past the lifetime its
// self-signature gives it. A key that does not parse is not expired here:
// Seal refuses it when it fails to sign.
func (s Signer) expired(k accessapi.Keypair) bool {
	ring, err := openpgp.ReadArmoredKeyRing(strings.NewReader(k.PrivateKey))
	if err != nil || len(ring) == 0 {
		return false
	}
	sig, _ := ring[0].PrimarySelfSignature()
	if sig == nil {
		return false
	}
	now := time.Now
	if s.Now != nil {
		now = s.Now
	}
	return ring[0].PrimaryKey.KeyExpired(sig, now())
}

// cannotSign is the refusal of a pair whose stored key did not sign. It
// names the pair and nothing else: the cause may quote key text.
func cannotSign(name string) error {
	return apierror.New(http.StatusBadRequest, "Key-pair "+name+" cannot sign a Release Bundle")
}

// Seal signs st as SealPayload does: the envelope is the content of
// release-bundle.json.evd.
func (s Signer) Seal(ctx context.Context, keyName string, st Statement) ([]byte, string, error) {
	payload, err := st.Encode()
	if err != nil {
		return nil, "", err
	}
	return s.SealPayload(ctx, keyName, payload)
}

// SealPayload signs payload, an encoded in-toto statement, with the pair
// keyName ("" for the default) and returns the bytes of the DSSE envelope
// and its keyid, the pair's name. It reads the pair and creates none, so it
// may run inside a transaction; a pair that is not stored is 404, the
// default one included.
//
// The signed bytes are the DSSE pre-authentication encoding of payload. An
// RSA pair signs them with RSASSA-PKCS1-v1_5 and SHA-256, sig being the
// base64 of the raw signature; a GPG pair makes an ASCII-armoured detached
// signature, sig being the base64 of the armour.
func (s Signer) SealPayload(ctx context.Context, keyName string, payload []byte) ([]byte, string, error) {
	name := pairName(keyName)
	k, err := s.Keys.Keypair(ctx, name)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		return nil, "", keyNotFound(name)
	case err != nil:
		return nil, "", fmt.Errorf("read the key pair %s: %w", name, err)
	}
	if err := s.usable(k); err != nil {
		return nil, "", err
	}
	message := dsse.PAE(PayloadType, payload)
	var signature []byte
	if k.Type == accessapi.KeypairGPG {
		signature, err = signing.SignArmoured(message, k.PrivateKey, k.Passphrase)
	} else {
		signature, err = signRSA(message, k)
	}
	if err != nil {
		return nil, "", cannotSign(k.Name)
	}
	// Marshal cannot fail: the envelope holds strings alone.
	out, _ := json.Marshal(envelope{
		Payload:     base64.StdEncoding.EncodeToString(payload),
		PayloadType: PayloadType,
		Signatures:  []envelopeSignature{{KeyID: k.Name, Sig: base64.StdEncoding.EncodeToString(signature)}},
	})
	return out, k.Name, nil
}

func signRSA(message []byte, k accessapi.Keypair) ([]byte, error) {
	key, err := keymaterial.RSAPrivateKey(k.PrivateKey, k.Passphrase)
	if err != nil {
		return nil, err //nolint:wrapcheck // SealPayload replaces it with a text that names the pair alone
	}
	sum := sha256.Sum256(message)
	//nolint:wrapcheck // as above
	return rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
}
