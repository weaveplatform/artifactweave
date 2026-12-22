package saml

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"time"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/configdoc"
)

// secretSPKey names the service-provider private key among the general
// document's sealed secrets (research 15, "sp_private_key"). It is the only
// secret SAML stores: the identity providers' certificates are public.
const secretSPKey = "sp_private_key"

// spKeyBits is the size of the generated key, as the infraweave reference
// generates [I].
const spKeyBits = 2048

// spCertificateLife is the derived certificate's validity. The certificate
// is only a container for the public key in the SP metadata, and an IdP
// that checked its dates would otherwise stop trusting the SP on a day no
// administrator chose [I].
const spCertificateLife = 100 * 365 * 24 * time.Hour

// SPKey is the service provider's key pair: the sealed private key and the
// certificate derived from it, which is never stored.
type SPKey struct {
	Key         *rsa.PrivateKey
	Certificate *x509.Certificate
}

// SPKey returns the service-provider key pair, generating and sealing the
// key on first need in its own guarded transaction. The transaction rereads
// the general document inside the guard and returns the key stored there
// when another request stored one first, so two concurrent first requests
// end with one key and an AuthnRequest is never signed with a discarded one.
func (s Service) SPKey(ctx context.Context) (SPKey, error) {
	if s.Tx == nil || s.Guard == nil {
		return SPKey{}, fmt.Errorf("%w: %w", errNoSnapshot, kernel.ErrStore)
	}
	var out SPKey
	err := s.Tx.Tx(ctx, func(ctx context.Context) error {
		if err := s.Guard(ctx); err != nil {
			return fmt.Errorf("saml: guard SP key: %w", err)
		}
		var err error
		out, err = s.ensureSPKey(ctx)
		return err
	})
	return out, err //nolint:wrapcheck // the guard and store errors name themselves
}

// ensureSPKey returns the stored key pair, generating and storing one in
// ctx's transaction when there is none. Storing it keeps the general
// document's revision: the key is not a setting, so its first write must not
// change any provider's revision and end the sign-in that needed it.
func (s Service) ensureSPKey(ctx context.Context) (SPKey, error) {
	g, err := s.readGeneral(ctx)
	if err != nil {
		return SPKey{}, err
	}
	if g.key != "" {
		return parseSPKey(g.key, g.doc.SPKeyCreated)
	}
	key, err := rsa.GenerateKey(s.random(), spKeyBits)
	if err != nil {
		return SPKey{}, fmt.Errorf("saml: generate SP key: %w", err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return SPKey{}, fmt.Errorf("saml: encode SP key: %w", err)
	}
	g.key = base64.StdEncoding.EncodeToString(der)
	// Whole seconds, so the certificate derived after a restart, from the
	// stored time, is the one derived now.
	g.doc.SPKeyCreated = s.now().UTC().Truncate(time.Second).Format(time.RFC3339)
	if err := s.writeGeneral(ctx, g); err != nil {
		return SPKey{}, err
	}
	return parseSPKey(g.key, g.doc.SPKeyCreated)
}

// parseSPKey decodes a stored key and derives its certificate.
func parseSPKey(encoded, created string) (SPKey, error) {
	der, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return SPKey{}, fmt.Errorf("saml: SP key: %w", kernel.ErrStore)
	}
	parsed, err := x509.ParsePKCS8PrivateKey(der)
	if err != nil {
		return SPKey{}, fmt.Errorf("saml: SP key: %w", kernel.ErrStore)
	}
	key, ok := parsed.(*rsa.PrivateKey)
	if !ok {
		return SPKey{}, fmt.Errorf("saml: SP key is not RSA: %w", kernel.ErrStore)
	}
	at, err := time.Parse(time.RFC3339, created)
	if err != nil {
		return SPKey{}, fmt.Errorf("saml: SP key creation time: %w", kernel.ErrStore)
	}
	cert, err := spCertificate(key, at)
	if err != nil {
		return SPKey{}, err
	}
	return SPKey{Key: key, Certificate: cert}, nil
}

// spCertificate derives the SP certificate from its key alone, as the
// infraweave reference's signingKey does: its serial is the SHA-256 of the
// public key, it is valid from the key's creation for spCertificateLife, and
// RSA PKCS #1 v1.5 signatures are deterministic, so every call, in every
// process, derives the same certificate and none is stored.
func spCertificate(key *rsa.PrivateKey, created time.Time) (*x509.Certificate, error) {
	pub, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		return nil, fmt.Errorf("saml: SP certificate: %w", err)
	}
	sum := sha256.Sum256(pub)
	// Bytes 1.. of the digest, so the serial is positive and at most the
	// 20 octets RFC 5280 §4.1.2.2 allows.
	serial := new(big.Int).SetBytes(sum[1:20])
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: "artifactweave SAML service provider"},
		NotBefore:    created,
		NotAfter:     created.Add(spCertificateLife),
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return nil, fmt.Errorf("saml: SP certificate: %w", err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, fmt.Errorf("saml: SP certificate: %w", err)
	}
	return cert, nil
}

// general is the general document as stored, with its sealed key.
type general struct {
	doc generalDocument
	key string
}

// readGeneral reads the general document in ctx's transaction. It is
// enabled until written [I]: platform_saml_settings has no resource for the
// general switch, so a default of false would leave every Terraform-managed
// setting unable to sign in (research 05).
func (s Service) readGeneral(ctx context.Context) (general, error) {
	d, err := s.Configs.Get(ctx, configdoc.ConfigSAMLGeneral, generalKey)
	if errors.Is(err, kernel.ErrNotFound) {
		return general{doc: generalDocument{Enable: true}}, nil
	}
	if err != nil {
		return general{}, fmt.Errorf("saml: read general settings: %w", err)
	}
	var doc generalDocument
	if err := json.Unmarshal(d.Document, &doc); err != nil {
		return general{}, fmt.Errorf("saml: general settings: %w", kernel.ErrStore)
	}
	return general{doc: doc, key: d.Secrets[secretSPKey]}, nil
}

// writeGeneral stores g, its key among the sealed secrets.
func (s Service) writeGeneral(ctx context.Context, g general) error {
	body, err := json.Marshal(g.doc)
	if err != nil {
		return fmt.Errorf("saml: encode general settings: %w", err)
	}
	var secrets map[string]string
	if g.key != "" {
		secrets = map[string]string{secretSPKey: g.key}
	}
	if err := s.Configs.Put(ctx, configdoc.ConfigDocument{
		Kind: configdoc.ConfigSAMLGeneral, Key: generalKey, Enabled: g.doc.Enable,
		Document: body, Secrets: secrets, Updated: s.now(),
	}); err != nil {
		return fmt.Errorf("saml: write general settings: %w", err)
	}
	return nil
}
