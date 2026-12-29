package attest

import (
	"bytes"
	"crypto"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/sigstore/sigstore-go/pkg/bundle"
	"github.com/sigstore/sigstore-go/pkg/root"
	"github.com/sigstore/sigstore-go/pkg/verify"
)

// bundleMediaType starts the mediaType of every Sigstore bundle, whatever
// its version.
const bundleMediaType = "application/vnd.dev.sigstore.bundle"

var (
	// ErrCertificate reports a bundle whose signature holds but that no
	// trust root vouches for: its certificate, its log entry, its
	// certificate timestamp or its proof of signing time fails under every
	// root, or it is signed with a key and carries no certificate at all.
	ErrCertificate = errors.New("attest: no trust root verifies the bundle")
	// errRoots is the fault of a trust root file. Its text is for the
	// administrator who wrote the file.
	errRoots = errors.New("invalid trust root")
)

// Bundle is a parsed Sigstore bundle that holds a DSSE envelope. It is for
// reading, and one value is not for use by two goroutines at once: the
// library records what it found in the bundle while it verifies.
type Bundle struct {
	inner *bundle.Bundle
	env   Envelope
	// key is the public key of the bundle's certificate, nil for a bundle
	// signed with a key.
	key     crypto.PublicKey
	keyHint string
}

// IsBundle reports whether raw is a JSON object whose mediaType is a
// Sigstore bundle's. It says nothing else about raw: ParseBundle does.
func IsBundle(raw []byte) bool {
	// A map, not a struct: encoding/json would match a struct field to a
	// member of any case, and the member is mediaType exactly.
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(raw, &doc); err != nil {
		return false
	}
	t, ok := text(doc["mediaType"])
	return ok && strings.HasPrefix(t, bundleMediaType)
}

// bundleShape names the top-level members of a bundle. The library refuses
// every member it does not know, at every level, so only these need a
// refusal of their own.
var bundleShape = &shape{known: []string{"mediaType", "verificationMaterial", "dsseEnvelope", "messageSignature"}}

// ParseBundle parses a Sigstore bundle. A malformed one, one without a DSSE
// envelope, and one signed with a key it gives no hint for are refused with
// an error that matches kernel.ErrInvalid. It verifies nothing: Roots.Verify
// does.
//
// The envelope is read from the library's own parse of the bundle, so the
// envelope Check verifies and the one the library verifies cannot differ.
func ParseBundle(raw []byte) (Bundle, error) {
	doc, err := members(raw, "bundle", bundleShape)
	if err != nil {
		return Bundle{}, err
	}
	if t, ok := text(doc["mediaType"]); !ok || !strings.HasPrefix(t, bundleMediaType) {
		return Bundle{}, invalidf("the bundle's mediaType is not a Sigstore bundle's")
	}
	inner := &bundle.Bundle{}
	if err := inner.UnmarshalJSON(raw); err != nil {
		// The library's text quotes names and values from the document,
		// which a refusal here never does.
		if errors.Is(err, bundle.ErrUnsupportedMediaType) {
			return Bundle{}, invalidf("the bundle's version is not supported")
		}
		return Bundle{}, invalidf("the bundle is not a valid Sigstore bundle")
	}
	out := Bundle{inner: inner}
	if out.env, err = bundleEnvelope(inner); err != nil {
		return Bundle{}, err
	}
	content, err := inner.VerificationContent()
	if err != nil {
		return Bundle{}, invalidf("the bundle's certificate does not parse")
	}
	if cert := content.Certificate(); cert != nil {
		out.key = cert.PublicKey
		return out, nil
	}
	// The hint is all a key-signed bundle says of its signer.
	out.keyHint = inner.GetVerificationMaterial().GetPublicKey().GetHint()
	if out.keyHint == "" {
		return Bundle{}, invalidf("the bundle is signed with a key and gives no hint to find it")
	}
	return out, nil
}

// bundleEnvelope reads the bundle's DSSE envelope under ParseEnvelope's
// rules. A bundle's envelope has exactly one signature: the certificate, the
// log entry and the timestamp all speak of one.
func bundleEnvelope(inner *bundle.Bundle) (Envelope, error) {
	env := inner.GetDsseEnvelope()
	if env == nil {
		return Envelope{}, invalidf("the bundle has no DSSE envelope")
	}
	if env.GetPayloadType() != PayloadType {
		return Envelope{}, invalidf("the envelope's payloadType is not %s", PayloadType)
	}
	if len(env.GetPayload()) == 0 {
		return Envelope{}, invalidf("the envelope's payload is empty")
	}
	sigs := env.GetSignatures()
	if len(sigs) != 1 || len(sigs[0].GetSig()) == 0 {
		return Envelope{}, invalidf("the bundle's envelope does not have exactly one signature")
	}
	return Envelope{
		PayloadType: PayloadType,
		Payload:     env.GetPayload(),
		Signatures:  []Signature{{KeyID: sigs[0].GetKeyid(), Sig: sigs[0].GetSig()}},
	}, nil
}

// Envelope is the bundle's DSSE envelope, with its one signature.
func (b Bundle) Envelope() Envelope { return b.env }

// KeyHint is the name the bundle gives the key that signed it. It is set
// when the bundle is signed with a key, and empty when it carries a
// certificate. Like a key id, it is a hint the signer wrote.
func (b Bundle) KeyHint() string { return b.keyHint }

// Signer is the identity in the certificate of a verified bundle. Verify
// returns it without judging it: whether that identity is trusted is the
// caller's rule.
type Signer struct {
	// Issuer is the OIDC issuer that authenticated the signer, from the
	// certificate's issuer extension. It is not the certificate authority.
	Issuer string
	// Subject is the certificate's subject alternative name.
	Subject string
	// RootDigest is the SHA-256, in hexadecimal, of the trust root document
	// that verified the bundle, without surrounding white space.
	RootDigest string
}

// trustRoot is one root document and the verifier built from it alone.
type trustRoot struct {
	digest   string
	verifier *verify.Verifier
}

// Roots holds the trust roots of one file, in the file's order. It is safe
// for concurrent use.
type Roots struct {
	roots []trustRoot
}

// LoadRoots reads a trust root file: one Sigstore trusted root JSON
// document, or several one after another, each on its own line. It makes no
// network call, and neither does Verify: a root is only ever the bytes
// given here.
//
// An error names the line on which the faulty document starts. An empty
// file is an error, and so is a root that could verify nothing or could not
// prove when a signature was made.
func LoadRoots(file []byte) (*Roots, error) {
	dec := json.NewDecoder(bytes.NewReader(file))
	out := &Roots{}
	for {
		line := lineAfter(file, dec.InputOffset())
		var doc json.RawMessage
		err := dec.Decode(&doc)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("line %d: %w: not a JSON document", line, errRoots)
		}
		tr, err := loadRoot(bytes.TrimSpace(doc))
		if err != nil {
			return nil, fmt.Errorf("line %d: %w", line, err)
		}
		out.roots = append(out.roots, tr)
	}
	if len(out.roots) == 0 {
		return nil, fmt.Errorf("line 1: %w: the file holds no trust root", errRoots)
	}
	return out, nil
}

// lineAfter is the number, from 1, of the line that holds the first byte of
// file at or after offset that is not white space.
func lineAfter(file []byte, offset int64) int {
	end := int(min(offset, int64(len(file))))
	for end < len(file) && strings.IndexByte(" \t\r\n", file[end]) >= 0 {
		end++
	}
	return 1 + bytes.Count(file[:end], []byte("\n"))
}

// loadRoot builds the verifier of one root document. What the root lists is
// what the verifier demands of every bundle: an entry in one of its
// transparency logs, a certificate timestamp from one of its certificate
// transparency logs, and always a proof of when the signature was made.
func loadRoot(doc []byte) (trustRoot, error) {
	tr, err := root.NewTrustedRootFromJSON(doc)
	if err != nil {
		return trustRoot{}, fmt.Errorf("%w: not a Sigstore trusted root: %w", errRoots, err)
	}
	if len(tr.FulcioCertificateAuthorities()) == 0 {
		return trustRoot{}, fmt.Errorf("%w: the root names no certificate authority", errRoots)
	}
	// A certificate lives for minutes. Only a log's integrated time or a
	// signed timestamp shows the signature was made within them, so a root
	// with neither would have every certificate judged at the current time
	// or not at all.
	if len(tr.RekorLogs()) == 0 && len(tr.TimestampingAuthorities()) == 0 {
		return trustRoot{}, fmt.Errorf(
			"%w: the root names neither a transparency log nor a timestamp authority", errRoots)
	}
	opts := []verify.VerifierOption{
		verify.WithObserverTimestamps(1),
		// The library's statement type refuses the members JFrog adds to a
		// statement. ParseStatement reads the statement instead.
		verify.WithoutStatementPredicate(),
	}
	if len(tr.RekorLogs()) > 0 {
		opts = append(opts, verify.WithTransparencyLog(1))
	}
	if len(tr.CTLogs()) > 0 {
		opts = append(opts, verify.WithSignedCertificateTimestamps(1))
	}
	v, err := verify.NewVerifier(tr, opts...)
	if err != nil {
		return trustRoot{}, fmt.Errorf("%w: %w", errRoots, err)
	}
	sum := sha256.Sum256(doc)
	return trustRoot{digest: hex.EncodeToString(sum[:]), verifier: v}, nil
}

// Verify checks a bundle against the roots and returns who signed it.
//
// It first checks the envelope's signature against the key of the bundle's
// certificate with Check; a failure there is ErrSignature. The library
// cannot tell that failure from the others: its errors have no type, and it
// checks the log before the signature. Then each root is tried alone, in
// the file's order, and the first that verifies the certificate chain, the
// proofs the root demands and the signing time wins. The roots are never
// merged: a merged set would let a certificate of one root pass with the
// weaker proof of another. The certificate's validity is judged at the
// proven signing time, never at the current time.
//
// Every other outcome is ErrCertificate, including a bundle signed with a
// key, a nil Roots and a zero Bundle. No identity policy is applied: the
// Signer is returned for the caller to judge.
func (r *Roots) Verify(b Bundle) (Signer, error) {
	if r == nil || b.inner == nil || b.key == nil || len(b.env.Signatures) != 1 {
		return Signer{}, ErrCertificate
	}
	if err := b.env.Check(b.env.Signatures[0], b.key); err != nil {
		return Signer{}, ErrSignature
	}
	// Neither an artifact nor an identity is given to the library: the
	// caller binds the statement's subject and judges the signer.
	policy := verify.NewPolicy(verify.WithoutArtifactUnsafe(), verify.WithoutIdentitiesUnsafe())
	for _, tr := range r.roots {
		res, err := tr.verifier.Verify(b.inner, policy)
		if err != nil || res == nil || res.Signature == nil || res.Signature.Certificate == nil {
			continue
		}
		cert := res.Signature.Certificate
		return Signer{Issuer: cert.Issuer, Subject: cert.SubjectAlternativeName, RootDigest: tr.digest}, nil
	}
	return Signer{}, ErrCertificate
}
