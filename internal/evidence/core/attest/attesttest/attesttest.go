package attesttest

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/base64"
	"encoding/hex"
	"math/big"
	"net/url"
	"time"

	"github.com/secure-systems-lab/go-securesystemslib/dsse"
	protobundle "github.com/sigstore/protobuf-specs/gen/pb-go/bundle/v1"
	protocommon "github.com/sigstore/protobuf-specs/gen/pb-go/common/v1"
	protodsse "github.com/sigstore/protobuf-specs/gen/pb-go/dsse"
	protorekor "github.com/sigstore/protobuf-specs/gen/pb-go/rekor/v1"
	"github.com/sigstore/sigstore-go/pkg/root"
	"github.com/sigstore/sigstore-go/pkg/testing/ca"
	"github.com/sigstore/sigstore-go/pkg/tlog"
	"golang.org/x/crypto/cryptobyte"
	"google.golang.org/protobuf/encoding/protojson"

	"github.com/weaveplatform/artifactweave/internal/evidence/core/attest"
)

// The fixtures are built here and not taken from the library. The
// library's test helper, pkg/testing/ca, gives a transparency log and a
// timestamp authority, but it returns no bundle JSON and puts no certificate
// timestamp in its certificates, and its certificate authority's keys are
// private. So the certificate authority and the certificate transparency
// log are made here, and the bundle is assembled here.

// must panics on a fixture that cannot be built, which is a fault of the
// test and not of the code under test.
func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// Services is a transparency log and a timestamp authority, shared
// by the authorities of one test.
type Services struct {
	vs *ca.VirtualSigstore
}

// NewServices starts a transparency log and a timestamp authority.
func NewServices() *Services {
	return &Services{vs: must(ca.NewVirtualSigstore())}
}

// Log is the transparency log as a trust root lists it. The helper's own
// listing gives the log id as text; a root holds the bytes.
func (s *Services) Log() map[string]*root.TransparencyLog {
	out := map[string]*root.TransparencyLog{}
	for id, l := range s.vs.RekorLogs() {
		entry := *l
		entry.ID = must(hex.DecodeString(id))
		entry.ValidityPeriodStart = time.Now().Add(-48 * time.Hour)
		entry.ValidityPeriodEnd = time.Now().Add(48 * time.Hour)
		out[id] = &entry
	}
	return out
}

// TSA is the timestamp authority as a trust root lists it.
func (s *Services) TSA() []root.TimestampingAuthority {
	return s.vs.TimestampingAuthorities()
}

// Authority is a certificate authority, with a certificate transparency log
// when ctKey is set.
type Authority struct {
	cert  *x509.Certificate
	key   *ecdsa.PrivateKey
	ctKey *ecdsa.PrivateKey
}

// NewAuthority makes a certificate authority valid for two days either
// side of now.
func NewAuthority(name string, withCT bool) *Authority {
	key := must(ecdsa.GenerateKey(elliptic.P256(), rand.Reader))
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: name, Organization: []string{name}},
		NotBefore:             time.Now().Add(-48 * time.Hour),
		NotAfter:              time.Now().Add(48 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der := must(x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key))
	a := &Authority{cert: must(x509.ParseCertificate(der)), key: key}
	if withCT {
		a.ctKey = must(ecdsa.GenerateKey(elliptic.P256(), rand.Reader))
	}
	return a
}

func logID(pub crypto.PublicKey) [sha256.Size]byte {
	return sha256.Sum256(must(x509.MarshalPKIXPublicKey(pub)))
}

// RootJSON is a trusted root document of this authority with the given
// transparency logs and timestamp authorities, on one line.
func (a *Authority) RootJSON(logs map[string]*root.TransparencyLog, tsas []root.TimestampingAuthority) []byte {
	cas := []root.CertificateAuthority{&root.FulcioCertificateAuthority{
		Root:                a.cert,
		ValidityPeriodStart: a.cert.NotBefore,
		ValidityPeriodEnd:   a.cert.NotAfter,
		URI:                 "https://fulcio.test",
	}}
	ctLogs := map[string]*root.TransparencyLog{}
	if a.ctKey != nil {
		id := logID(a.ctKey.Public())
		ctLogs[hex.EncodeToString(id[:])] = &root.TransparencyLog{
			BaseURL:             "https://ctlog.test",
			ID:                  id[:],
			ValidityPeriodStart: a.cert.NotBefore,
			ValidityPeriodEnd:   a.cert.NotAfter,
			HashFunc:            crypto.SHA256,
			PublicKey:           a.ctKey.Public(),
			SignatureHashFunc:   crypto.SHA256,
		}
	}
	tr := must(root.NewTrustedRoot(root.TrustedRootMediaType01, cas, ctLogs, tsas, logs))
	return must(tr.MarshalJSON())
}

// oidSCTList is the X.509 extension of embedded certificate timestamps
// (RFC 6962 section 3.3).
var oidSCTList = asn1.ObjectIdentifier{1, 3, 6, 1, 4, 1, 11129, 2, 4, 2}

// oidOIDCIssuer is the certificate extension that names the OIDC issuer.
var oidOIDCIssuer = asn1.ObjectIdentifier{1, 3, 6, 1, 4, 1, 57264, 1, 1}

// leaf issues a signing certificate valid for ten minutes from notBefore.
// With sct, and an authority that has a certificate transparency log, the
// certificate embeds a certificate timestamp signed as RFC 6962 section 3.2
// has it for a precertificate: over the certificate's own TBSCertificate
// without the timestamp extension.
func (a *Authority) leaf(pub crypto.PublicKey, subject, issuer string, notBefore time.Time, sct bool) *x509.Certificate {
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		NotBefore:    notBefore,
		NotAfter:     notBefore.Add(10 * time.Minute),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageCodeSigning},
		ExtraExtensions: []pkix.Extension{
			{Id: oidOIDCIssuer, Value: []byte(issuer)},
		},
	}
	// A workflow identity is a URI name and a person an e-mail name, as
	// the public certificate authority issues them.
	if u, err := url.Parse(subject); err == nil && u.Scheme != "" {
		tmpl.URIs = []*url.URL{u}
	} else {
		tmpl.EmailAddresses = []string{subject}
	}
	pre := must(x509.ParseCertificate(must(x509.CreateCertificate(rand.Reader, tmpl, a.cert, pub, a.key))))
	if !sct || a.ctKey == nil {
		return pre
	}
	millis := uint64(notBefore.UnixMilli()) //nolint:gosec // a time after 1970
	issuerKeyHash := sha256.Sum256(a.cert.RawSubjectPublicKeyInfo)
	var signed cryptobyte.Builder
	signed.AddUint8(0) // SCT version 1
	signed.AddUint8(0) // certificate_timestamp
	signed.AddUint64(millis)
	signed.AddUint16(1) // precert_entry
	signed.AddBytes(issuerKeyHash[:])
	signed.AddUint24LengthPrefixed(func(b *cryptobyte.Builder) { b.AddBytes(pre.RawTBSCertificate) })
	signed.AddUint16LengthPrefixed(func(*cryptobyte.Builder) {}) // no extensions
	digest := sha256.Sum256(signed.BytesOrPanic())
	sig := must(ecdsa.SignASN1(rand.Reader, a.ctKey, digest[:]))

	id := logID(a.ctKey.Public())
	var list cryptobyte.Builder
	list.AddUint16LengthPrefixed(func(b *cryptobyte.Builder) {
		b.AddUint16LengthPrefixed(func(b *cryptobyte.Builder) {
			b.AddUint8(0)
			b.AddBytes(id[:])
			b.AddUint64(millis)
			b.AddUint16LengthPrefixed(func(*cryptobyte.Builder) {})
			b.AddUint8(4) // SHA-256
			b.AddUint8(3) // ECDSA
			b.AddUint16LengthPrefixed(func(b *cryptobyte.Builder) { b.AddBytes(sig) })
		})
	})
	final := *tmpl
	final.ExtraExtensions = append([]pkix.Extension{}, tmpl.ExtraExtensions...)
	final.ExtraExtensions = append(final.ExtraExtensions,
		pkix.Extension{Id: oidSCTList, Value: must(asn1.Marshal(list.BytesOrPanic()))})
	return must(x509.ParseCertificate(must(x509.CreateCertificate(rand.Reader, &final, a.cert, pub, a.key))))
}

// Spec says what one test bundle holds.
type Spec struct {
	From *Authority
	// Payload is the statement; the default is a small valid one.
	Payload []byte
	// SignedAt is the time of the signature, inside the certificate's ten
	// minutes; the default is now. A time in the past gives a certificate
	// that has expired by the time it is verified.
	SignedAt time.Time
	// NoSCT leaves the certificate timestamp out of the certificate.
	NoSCT bool
	// Logged adds an entry of the services' transparency log, integrated
	// at SignedAt plus LoggedAfter.
	Logged      bool
	LoggedAfter time.Duration
	// Stamped adds a signed timestamp of the services' authority. The
	// helper stamps at the current time only.
	Stamped bool
	// KeyHint makes a bundle signed with a key under that hint, with no
	// certificate.
	KeyHint *string
	// Key signs the envelope; the default is a new P-256 key. A test that
	// stores the public half as a trusted key sets it.
	Key *ecdsa.PrivateKey
	// Sent replaces the envelope's payload once the bundle is signed and
	// logged, which gives a bundle whose signature does not match.
	Sent []byte
	// Signer and OIDCIssuer are the certificate's subject alternative name
	// and OIDC issuer; the defaults are Subject and Issuer.
	Signer, OIDCIssuer string
}

// Subject and Issuer are the identity in a bundle's certificate unless its
// Spec names another.
const (
	Subject = "builder@evidence.test"
	Issuer  = "https://issuer.evidence.test"
)

// Statement is the payload of a bundle whose Spec gives none.
var Statement = []byte(`{"_type":"https://in-toto.io/Statement/v1",` +
	`"subject":[{"name":"app.tar","digest":{"sha256":"` +
	`2c26b46b68ffc68ff99b453c1d30413413422d706483bfa0f98a5e886266e7ae"}}],` +
	`"predicateType":"https://evidence.test/approval/v1","predicate":{"approved":true}}`)

// Build assembles the protobuf form of a bundle; BundleJSON is its JSON.
func (s *Services) Build(spec Spec) *protobundle.Bundle {
	out := s.signed(spec)
	if spec.Sent != nil {
		out.GetDsseEnvelope().Payload = spec.Sent
	}
	return out
}

// signed is the bundle of spec as its signer made it.
func (s *Services) signed(spec Spec) *protobundle.Bundle {
	if spec.Payload == nil {
		spec.Payload = Statement
	}
	if spec.SignedAt.IsZero() {
		spec.SignedAt = time.Now()
	}
	key := spec.Key
	if key == nil {
		key = must(ecdsa.GenerateKey(elliptic.P256(), rand.Reader))
	}
	if spec.Signer == "" {
		spec.Signer = Subject
	}
	if spec.OIDCIssuer == "" {
		spec.OIDCIssuer = Issuer
	}
	digest := sha256.Sum256(attest.PAE(attest.PayloadType, spec.Payload))
	sig := must(ecdsa.SignASN1(rand.Reader, key, digest[:]))
	out := &protobundle.Bundle{
		MediaType: "application/vnd.dev.sigstore.bundle.v0.3+json",
		Content: &protobundle.Bundle_DsseEnvelope{DsseEnvelope: &protodsse.Envelope{
			Payload:     spec.Payload,
			PayloadType: attest.PayloadType,
			Signatures:  []*protodsse.Signature{{Sig: sig}},
		}},
		VerificationMaterial: &protobundle.VerificationMaterial{},
	}
	if spec.KeyHint != nil {
		out.VerificationMaterial.Content = &protobundle.VerificationMaterial_PublicKey{
			PublicKey: &protocommon.PublicKeyIdentifier{Hint: *spec.KeyHint},
		}
		return out
	}
	cert := spec.From.leaf(&key.PublicKey, spec.Signer, spec.OIDCIssuer, spec.SignedAt.Add(-5*time.Minute), !spec.NoSCT)
	out.VerificationMaterial.Content = &protobundle.VerificationMaterial_Certificate{
		Certificate: &protocommon.X509Certificate{RawBytes: cert.Raw},
	}
	if spec.Logged {
		envelope := &dsse.Envelope{
			PayloadType: attest.PayloadType,
			Payload:     base64.StdEncoding.EncodeToString(spec.Payload),
			Signatures:  []dsse.Signature{{Sig: base64.StdEncoding.EncodeToString(sig)}},
		}
		entry := must(s.vs.GenerateTlogEntry(cert, envelope, sig, spec.SignedAt.Add(spec.LoggedAfter).Unix(), true)).TransparencyLogEntry()
		// The helper keeps the entry's kind and its signed entry timestamp
		// out of the protobuf form, which a bundle must hold. The log signs
		// the same payload again: any signature of it is a valid promise.
		entry.KindVersion = &protorekor.KindVersion{Kind: "dsse", Version: "0.0.1"}
		entry.InclusionPromise = &protorekor.InclusionPromise{
			SignedEntryTimestamp: must(s.vs.RekorSignPayload(tlog.RekorPayload{
				Body:           base64.StdEncoding.EncodeToString(entry.GetCanonicalizedBody()),
				IntegratedTime: entry.GetIntegratedTime(),
				LogIndex:       entry.GetLogIndex(),
				LogID:          hex.EncodeToString(entry.GetLogId().GetKeyId()),
			})),
		}
		out.VerificationMaterial.TlogEntries = []*protorekor.TransparencyLogEntry{entry}
	}
	if spec.Stamped {
		out.VerificationMaterial.TimestampVerificationData = &protobundle.TimestampVerificationData{
			Rfc3161Timestamps: []*protocommon.RFC3161SignedTimestamp{
				{SignedTimestamp: must(s.vs.TimestampResponse(sig))},
			},
		}
	}
	return out
}

// BundleJSON is the bundle of spec as a client uploads it.
func (s *Services) BundleJSON(spec Spec) []byte {
	return must(protojson.Marshal(s.Build(spec)))
}
