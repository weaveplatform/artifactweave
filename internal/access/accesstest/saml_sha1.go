package accesstest

// The SHA-1 re-signer is the infraweave reference's test/deps/saml_sha1.go at
// 294748e808148690af4cd7d2be3db68a32c07b1f, unchanged but for names.

import (
	"crypto/rsa"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"math/big"
	"math/bits"

	"github.com/beevik/etree"
	dsig "github.com/russellhaering/goxmldsig"
	"github.com/russellhaering/goxmldsig/etreeutils"
)

// sha1Digest is the XML Signature identifier of SHA-1 as a digest method.
const sha1Digest = "http://www.w3.org/2000/09/xmldsig#sha1"

// resignSHA1 signs every enveloped signature of the SAML message raw again
// with RSA-SHA1 and SHA-1 digests, innermost first, so a Response's
// signature covers its assertion's new one. Each digest and signature is
// what a verifier that accepts SHA-1 computes from the element's copy, as
// goxmldsig's validation does. SHA-1 is sha1Sum's and the RSA signature
// rsaSHA1's, since crypto/sha1 and a SHA-1 rsa.SignPKCS1v15 are refused in
// the certified FIPS mode, where a service provider must refuse this
// message without computing SHA-1 at all.
func resignSHA1(raw []byte, key *rsa.PrivateKey) ([]byte, error) {
	doc := etree.NewDocument()
	if err := doc.ReadFromBytes(raw); err != nil {
		return nil, fmt.Errorf("%w: SHA-1: %w", errSAMLIdP, err)
	}
	var signed []*etree.Element
	var walk func(*etree.Element)
	walk = func(el *etree.Element) {
		for _, c := range el.ChildElements() {
			walk(c)
		}
		if signatureOf(el) != nil {
			signed = append(signed, el)
		}
	}
	walk(doc.Root())
	for _, el := range signed {
		if err := resign(el, key); err != nil {
			return nil, err
		}
	}
	out, err := doc.WriteToBytes()
	if err != nil {
		return nil, fmt.Errorf("%w: SHA-1: %w", errSAMLIdP, err)
	}
	return out, nil
}

// signatureOf is el's ds:Signature child, nil for none.
func signatureOf(el *etree.Element) *etree.Element {
	for _, c := range el.ChildElements() {
		if c.Tag == dsig.SignatureTag && c.NamespaceURI() == dsig.Namespace {
			return c
		}
	}
	return nil
}

// resign signs el again in place with RSA-SHA1 over a SHA-1 digest.
func resign(el *etree.Element, key *rsa.PrivateKey) error {
	sig := signatureOf(el)
	si := sig.FindElement("./" + dsig.SignedInfoTag)
	if si == nil {
		return fmt.Errorf("%w: SHA-1: a signature without SignedInfo", errSAMLIdP)
	}
	for _, m := range si.FindElements(".//" + dsig.SignatureMethodTag) {
		m.CreateAttr(dsig.AlgorithmAttr, dsig.RSASHA1SignatureMethod)
	}
	for _, m := range si.FindElements(".//" + dsig.DigestMethodTag) {
		m.CreateAttr(dsig.AlgorithmAttr, sha1Digest)
	}
	prefixes := ""
	if inc := si.FindElement(".//InclusiveNamespaces"); inc != nil {
		prefixes = inc.SelectAttrValue("PrefixList", "")
	}
	// The enveloped-signature transform: the digest is of el without its
	// signature.
	bare := el.Copy()
	bare.RemoveChildAt(sig.Index())
	data, err := dsig.MakeC14N10ExclusiveCanonicalizerWithPrefixList(prefixes).Canonicalize(bare)
	if err != nil {
		return fmt.Errorf("%w: SHA-1: %w", errSAMLIdP, err)
	}
	d := sha1Sum(data)
	si.FindElement(".//" + dsig.DigestValueTag).SetText(base64.StdEncoding.EncodeToString(d[:]))
	canonical, err := canonicalSignedInfo(el.Copy())
	if err != nil {
		return err
	}
	h := sha1Sum(canonical)
	sig.FindElement("./" + dsig.SignatureValueTag).SetText(base64.StdEncoding.EncodeToString(rsaSHA1(key, h)))
	return nil
}

// canonicalSignedInfo is the exclusive canonical form of el's own
// signature's SignedInfo, detached with the namespaces in scope within el,
// as a verifier given el reads it.
func canonicalSignedInfo(el *etree.Element) ([]byte, error) {
	var out []byte
	err := etreeutils.NSFindIterate(el, dsig.Namespace, dsig.SignatureTag, func(ctx etreeutils.NSContext, sigEl *etree.Element) error {
		if sigEl.Parent() != el {
			return nil
		}
		return etreeutils.NSFindChildrenIterateCtx(ctx, sigEl, dsig.Namespace, dsig.SignedInfoTag,
			func(ctx etreeutils.NSContext, si *etree.Element) error {
				detached, err := etreeutils.NSDetatch(ctx, si)
				if err != nil {
					return err //nolint:wrapcheck // wrapped below
				}
				out, err = dsig.MakeC14N10ExclusiveCanonicalizerWithPrefixList("").Canonicalize(detached)
				if err != nil {
					return err //nolint:wrapcheck // wrapped below
				}
				return etreeutils.ErrTraversalHalted
			})
	})
	if err != nil && out == nil {
		return nil, fmt.Errorf("%w: SHA-1: %w", errSAMLIdP, err)
	}
	if out == nil {
		return nil, fmt.Errorf("%w: SHA-1: no SignedInfo", errSAMLIdP)
	}
	return out, nil
}

// sha1DigestInfo is the DER prefix of a SHA-1 DigestInfo, which PKCS #1
// v1.5 signs before the digest.
//
// ref: RFC 8017, section 9.2
var sha1DigestInfo = []byte{0x30, 0x21, 0x30, 0x09, 0x06, 0x05, 0x2b, 0x0e, 0x03, 0x02, 0x1a, 0x05, 0x00, 0x04, 0x14}

// rsaSHA1 is the RSASSA-PKCS1-v1_5 signature of the SHA-1 digest h under
// key, computed with math/big.
func rsaSHA1(key *rsa.PrivateKey, h [20]byte) []byte {
	k := key.Size()
	em := make([]byte, k)
	em[1] = 0x01
	t := append(append([]byte{}, sha1DigestInfo...), h[:]...)
	for i := 2; i < k-len(t)-1; i++ {
		em[i] = 0xff
	}
	copy(em[k-len(t):], t)
	s := new(big.Int).Exp(new(big.Int).SetBytes(em), key.D, key.N)
	return s.FillBytes(make([]byte, k))
}

// sha1Sum is the SHA-1 digest of data.
//
// ref: FIPS 180-4, section 6.1
func sha1Sum(data []byte) [20]byte {
	h := [5]uint32{0x67452301, 0xEFCDAB89, 0x98BADCFE, 0x10325476, 0xC3D2E1F0}
	msg := append(append([]byte{}, data...), 0x80)
	for len(msg)%64 != 56 {
		msg = append(msg, 0)
	}
	msg = binary.BigEndian.AppendUint64(msg, uint64(len(data))*8)
	var w [80]uint32
	for off := 0; off < len(msg); off += 64 {
		for i := range 16 {
			w[i] = binary.BigEndian.Uint32(msg[off+4*i:])
		}
		for i := 16; i < 80; i++ {
			w[i] = bits.RotateLeft32(w[i-3]^w[i-8]^w[i-14]^w[i-16], 1)
		}
		a, b, c, d, e := h[0], h[1], h[2], h[3], h[4]
		for i := range 80 {
			var f, k uint32
			switch {
			case i < 20:
				f, k = (b&c)|(^b&d), 0x5A827999
			case i < 40:
				f, k = b^c^d, 0x6ED9EBA1
			case i < 60:
				f, k = (b&c)|(b&d)|(c&d), 0x8F1BBCDC
			default:
				f, k = b^c^d, 0xCA62C1D6
			}
			a, b, c, d, e = bits.RotateLeft32(a, 5)+f+e+k+w[i], a, bits.RotateLeft32(b, 30), c, d
		}
		h[0], h[1], h[2], h[3], h[4] = h[0]+a, h[1]+b, h[2]+c, h[3]+d, h[4]+e
	}
	var out [20]byte
	for i, v := range h {
		binary.BigEndian.PutUint32(out[4*i:], v)
	}
	return out
}
