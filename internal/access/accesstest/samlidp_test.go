package accesstest

import (
	"crypto/fips140"
	"crypto/sha1" //nolint:gosec // the reference sha1Sum is checked against, outside the FIPS mode
	"crypto/x509"
	"encoding/base64"
	"encoding/xml"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/beevik/etree"
	"github.com/crewjam/saml"
	dsig "github.com/russellhaering/goxmldsig"
)

// samlSP is the minimal service provider the SAML self-tests sign in with:
// crewjam/saml's ServiceProvider, trusting Primary's metadata, and two
// checks of the test's own. ParseResponse alone is stateless and accepts
// SHA-1 by default, so it cannot refuse a replayed assertion or a SHA-1
// signature; the replay set and the algorithm check stand in for what
// SAML-02's service provider must add.
type samlSP struct {
	sp     *saml.ServiceProvider
	idp    *SAMLProvider
	client *http.Client
	// seen is the replay set: the IDs of the assertions already accepted.
	seen map[string]bool
}

const (
	testSPEntity = "https://sp.test/saml/metadata"
	testSPACS    = "https://sp.test/saml/acs"
)

var (
	errReplayed = errors.New("the assertion was already accepted")
	errSHA1     = errors.New("the signature uses SHA-1")
)

func newSAMLSP(t *testing.T) (*SAMLIdP, *samlSP) {
	t.Helper()
	idp := StartSAMLIdP(t)
	var md saml.EntityDescriptor
	if err := xml.Unmarshal(idp.Primary.Metadata(), &md); err != nil {
		t.Fatal(err)
	}
	acs, _ := url.Parse(testSPACS)
	mdURL, _ := url.Parse(testSPEntity)
	sp := &saml.ServiceProvider{
		EntityID: testSPEntity, AcsURL: *acs, MetadataURL: *mdURL, IDPMetadata: &md,
		AuthnNameIDFormat: saml.UnspecifiedNameIDFormat,
	}
	spMD, err := xml.Marshal(sp.Metadata())
	if err != nil {
		t.Fatal(err)
	}
	if err := idp.Primary.Trust(spMD); err != nil {
		t.Fatal(err)
	}
	return idp, &samlSP{sp: sp, idp: idp.Primary, client: clientFor(idp.Primary.CertPool()), seen: map[string]bool{}}
}

// signIn sends an AuthnRequest for id through the HTTP-Redirect binding
// and returns the answer and the request's ID.
func (s *samlSP) signIn(t *testing.T, id SAMLIdentity) (SAMLAnswer, string) {
	t.Helper()
	s.idp.Queue(id)
	req, err := s.sp.MakeAuthenticationRequest(s.idp.URL()+"/sso", saml.HTTPRedirectBinding, saml.HTTPPostBinding)
	if err != nil {
		t.Fatal(err)
	}
	to, err := req.Redirect("relay", s.sp)
	if err != nil {
		t.Fatal(err)
	}
	a, err := s.idp.SignIn(t.Context(), s.client, to.String())
	if err != nil {
		t.Fatal(err)
	}
	return a, req.ID
}

// parse is ParseResponse alone: the library's verdict, without the test's
// own checks.
func (s *samlSP) parse(a SAMLAnswer, requestIDs ...string) (*saml.Assertion, error) {
	r := httptest.NewRequest(http.MethodPost, a.ACS, strings.NewReader(a.Form().Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if err := r.ParseForm(); err != nil {
		return nil, err
	}
	return s.sp.ParseResponse(r, requestIDs)
}

// accept is the whole self-test client: the algorithm check, then
// ParseResponse, then the replay set.
func (s *samlSP) accept(a SAMLAnswer, requestIDs ...string) (*saml.Assertion, error) {
	raw, err := base64.StdEncoding.DecodeString(a.SAMLResponse)
	if err != nil {
		return nil, err
	}
	doc := etree.NewDocument()
	if err := doc.ReadFromBytes(raw); err != nil {
		return nil, err
	}
	for _, m := range append(doc.FindElements("//SignatureMethod"), doc.FindElements("//DigestMethod")...) {
		if alg := m.SelectAttrValue("Algorithm", ""); strings.HasSuffix(alg, "sha1") {
			return nil, errSHA1
		}
	}
	assertion, err := s.parse(a, requestIDs...)
	if err != nil {
		return nil, err
	}
	if s.seen[assertion.ID] {
		return nil, errReplayed
	}
	s.seen[assertion.ID] = true
	return assertion, nil
}

func privateErr(err error) error {
	var ire *saml.InvalidResponseError
	if errors.As(err, &ire) {
		return ire.PrivateErr
	}
	return err
}

// TestUnitSAMLIdPFaults proves each fault real: the clean answer is
// accepted, and each fault is refused for its own reason. ParseResponse
// refuses wrong-signature, wrapped-assertion, wrong-issuer, wrong-audience,
// expired, wrong-in-response-to and unsigned; the test's replay set refuses
// replayed-assertion and its algorithm check refuses sha1, each of which
// ParseResponse alone accepts, which the test also shows, so the fault is
// otherwise a valid sign-in. The library's own opt-in checks,
// ReplayCache and RejectSHA1Signatures, refuse the same two.
func TestUnitSAMLIdPFaults(t *testing.T) {
	alice := SAMLIdentity{
		NameID: "alice", Format: saml.PersistentNameIDFormat,
		Attributes: map[string][]string{"groups": {"readers", "deployers"}},
	}
	t.Run("clean", func(t *testing.T) {
		_, sp := newSAMLSP(t)
		a, id := sp.signIn(t, alice)
		got, err := sp.accept(a, id)
		if err != nil {
			t.Fatalf("the clean answer was refused: %v", privateErr(err))
		}
		if got.Subject.NameID.Value != "alice" || len(got.AttributeStatements) != 1 {
			t.Fatalf("assertion %+v", got.Subject.NameID)
		}
		if a.RelayState != "relay" || a.ACS != testSPACS {
			t.Fatalf("answer %+v", a)
		}
	})
	for _, tc := range []struct {
		fault SAMLFault
		want  []error // any of
		// text is the refusal's message, for crewjam/saml's unexported
		// errSignatureElementNotPresent: the top-level assertion carries
		// no signature and neither does the Response.
		text string
	}{
		{FaultSAMLWrongSignature, []error{saml.ErrInvalidSignature, saml.ErrUntrustedCertificate}, ""},
		{FaultSAMLWrappedAssertion, nil, "signature element not present"},
		{FaultSAMLWrongIssuer, []error{saml.ErrIssuerMismatch}, ""},
		{FaultSAMLWrongAudience, []error{saml.ErrAudienceMismatch}, ""},
		{FaultSAMLExpired, []error{saml.ErrExpired}, ""},
		{FaultSAMLWrongInResponseTo, []error{saml.ErrRequestIDMismatch}, ""},
		{FaultSAMLUnsigned, nil, "signature element not present"},
	} {
		t.Run(string(tc.fault), func(t *testing.T) {
			_, sp := newSAMLSP(t)
			a, id := sp.signIn(t, SAMLIdentity{NameID: "alice", Faults: []SAMLFault{tc.fault}})
			got, err := sp.parse(a, id)
			if err == nil {
				t.Fatalf("ParseResponse accepted %s for %s", tc.fault, got.Subject.NameID.Value)
			}
			why := privateErr(err)
			for _, want := range tc.want {
				if errors.Is(why, want) {
					return
				}
			}
			if tc.text != "" && why.Error() == tc.text {
				return
			}
			t.Fatalf("refused for another reason: %v, want one of %v %q", why, tc.want, tc.text)
		})
	}
	t.Run(string(FaultSAMLReplay), func(t *testing.T) {
		_, sp := newSAMLSP(t)
		first, id := sp.signIn(t, alice)
		if _, err := sp.accept(first, id); err != nil {
			t.Fatal(privateErr(err))
		}
		again, id := sp.signIn(t, SAMLIdentity{NameID: "alice", Faults: []SAMLFault{FaultSAMLReplay}})
		if _, err := sp.parse(again, id); err != nil {
			t.Fatalf("ParseResponse alone refused the replay, so the fault is broken: %v", privateErr(err))
		}
		if _, err := sp.accept(again, id); !errors.Is(err, errReplayed) {
			t.Fatalf("the replay set did not refuse it: %v", err)
		}
		sp.sp.ReplayCache = newReplayCache()
		if _, err := sp.parse(first, sp.idp.Requests()[0].ID); err != nil {
			t.Fatal(privateErr(err))
		}
		if _, err := sp.parse(again, id); err == nil {
			t.Fatal("the library's ReplayCache accepted the replay")
		}
	})
	t.Run(string(FaultSAMLSHA1), func(t *testing.T) {
		if fips140.Enforced() {
			t.Skip("a SHA-1 signature cannot be verified in the certified FIPS mode")
		}
		_, sp := newSAMLSP(t)
		a, id := sp.signIn(t, SAMLIdentity{NameID: "alice", Faults: []SAMLFault{FaultSAMLSHA1}})
		if _, err := sp.parse(a, id); err != nil {
			t.Fatalf("ParseResponse alone refused the SHA-1 signature, so it is not valid: %v", privateErr(err))
		}
		if _, err := sp.accept(a, id); !errors.Is(err, errSHA1) {
			t.Fatalf("the algorithm check did not refuse it: %v", err)
		}
		sp.sp.RejectSHA1Signatures = true
		if _, err := sp.parse(a, id); !errors.Is(privateErr(err), saml.ErrUnsupported) {
			t.Fatalf("RejectSHA1Signatures: %v", privateErr(err))
		}
	})
}

// replayCache is a minimal saml.AssertionReplayCache.
type replayCache map[string]bool

func newReplayCache() replayCache { return replayCache{} }

func (c replayCache) Consume(id string, _ time.Time) error {
	if c[id] {
		return saml.ErrAssertionReplayed
	}
	c[id] = true
	return nil
}

// TestUnitSAMLIdPWrappedAssertionShape: the XSW fault carries the signed
// assertion inside the evil one, which names mallory, and the Response is
// unsigned, as the published attacks build it.
func TestUnitSAMLIdPWrappedAssertionShape(t *testing.T) {
	_, sp := newSAMLSP(t)
	a, _ := sp.signIn(t, SAMLIdentity{NameID: "alice", Faults: []SAMLFault{FaultSAMLWrappedAssertion}})
	raw, _ := base64.StdEncoding.DecodeString(a.SAMLResponse)
	doc := etree.NewDocument()
	if err := doc.ReadFromBytes(raw); err != nil {
		t.Fatal(err)
	}
	evil := doc.Root().FindElement("./Assertion")
	if evil == nil || signatureOf(doc.Root()) != nil || signatureOf(evil) != nil {
		t.Fatal("the Response or the evil assertion is signed")
	}
	if evil.FindElement("./Subject/NameID").Text() != "mallory" {
		t.Fatal("the evil assertion does not name mallory")
	}
	inner := evil.FindElement("./Advice/Assertion")
	if inner == nil || signatureOf(inner) == nil || inner.FindElement("./Subject/NameID").Text() != "alice" {
		t.Fatal("the signed assertion is not wrapped")
	}
}

// TestUnitSAMLIdPBindingsAndRequests: the provider serves its metadata,
// takes an AuthnRequest by HTTP-POST too, records each request, refuses
// one with no identity queued or from a service provider it does not
// trust, and answers an unsolicited Response that a service provider
// refuses unless it allows IdP-initiated logins.
func TestUnitSAMLIdPBindingsAndRequests(t *testing.T) {
	idp, sp := newSAMLSP(t)
	p := idp.Primary
	resp, err := sp.client.Get(p.MetadataURL())
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || p.Calls("/metadata") != 1 {
		t.Fatalf("metadata answered %d after %d calls", resp.StatusCode, p.Calls("/metadata"))
	}
	if p.EntityID() != p.MetadataURL() || idp.Other.EntityID() == p.EntityID() {
		t.Fatal("entity IDs")
	}
	mdDoc := etree.NewDocument()
	if err := mdDoc.ReadFromBytes(p.Metadata()); err != nil {
		t.Fatal(err)
	}
	v := dsig.NewDefaultValidationContext(&dsig.MemoryX509CertificateStore{Roots: []*x509.Certificate{p.cert}})
	if _, err := v.Validate(mdDoc.Root()); err != nil {
		t.Fatalf("the metadata signature: %v", err)
	}

	// HTTP-POST binding.
	p.Queue(SAMLIdentity{NameID: "bob"})
	req, err := sp.sp.MakeAuthenticationRequest(p.URL()+"/sso", saml.HTTPPostBinding, saml.HTTPPostBinding)
	if err != nil {
		t.Fatal(err)
	}
	doc := etree.NewDocument()
	doc.SetRoot(req.Element())
	xmlReq, _ := doc.WriteToBytes()
	form := url.Values{"SAMLRequest": {base64.StdEncoding.EncodeToString(xmlReq)}}
	resp, err = sp.client.PostForm(p.URL()+"/sso", form)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	got := p.Requests()
	if resp.StatusCode != http.StatusOK || len(got) != 1 || got[0].Binding != saml.HTTPPostBinding || got[0].ID != req.ID {
		t.Fatalf("POST binding: %d, %+v", resp.StatusCode, got)
	}

	// Nothing queued.
	r2, _ := sp.sp.MakeAuthenticationRequest(p.URL()+"/sso", saml.HTTPRedirectBinding, saml.HTTPPostBinding)
	to, _ := r2.Redirect("", sp.sp)
	if _, err := p.SignIn(t.Context(), sp.client, to.String()); err == nil || !strings.Contains(err.Error(), "403") {
		t.Fatalf("no identity queued: %v", err)
	}
	if rs := p.Requests(); rs[1].Binding != saml.HTTPRedirectBinding {
		t.Fatalf("redirect binding: %+v", rs[1])
	}
	// A malformed request, an unreachable provider and a page with no form.
	if _, err := p.SignIn(t.Context(), sp.client, p.URL()+"/sso?SAMLRequest=x"); err == nil {
		t.Fatal("a malformed request was answered")
	}
	if _, err := p.SignIn(t.Context(), sp.client, "https://127.0.0.1:1/"); err == nil {
		t.Fatal("an unreachable provider answered")
	}
	if _, err := p.SignIn(t.Context(), sp.client, p.MetadataURL()); err == nil {
		t.Fatal("a page with no form was read as an answer")
	}
	if _, err := p.SignIn(t.Context(), sp.client, "://"); err == nil {
		t.Fatal("a bad URL was followed")
	}

	// Unsolicited.
	u, err := p.Unsolicited(t.Context(), testSPEntity, SAMLIdentity{NameID: "carol"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sp.parse(u); err == nil {
		t.Fatal("an unsolicited Response was accepted by an SP that does not allow them")
	}
	sp.sp.AllowIDPInitiated = true
	if a, err := sp.parse(u); err != nil || a.Subject.NameID.Value != "carol" {
		t.Fatalf("unsolicited: %v", privateErr(err))
	}
	if _, err := p.Unsolicited(t.Context(), "https://unknown.test/metadata", SAMLIdentity{NameID: "x"}); err == nil {
		t.Fatal("an unknown service provider was answered")
	}
	// A replay with nothing to replay, and a Response the provider cannot
	// make (an identity without a NameID).
	fresh := StartSAMLIdP(t)
	if err := fresh.Primary.Trust(mustSPMetadata(t, sp.sp)); err != nil {
		t.Fatal(err)
	}
	if _, err := fresh.Primary.Unsolicited(t.Context(), testSPEntity, SAMLIdentity{NameID: "x", Faults: []SAMLFault{FaultSAMLReplay}}); err == nil {
		t.Fatal("a replay with nothing answered before")
	}
	if _, err := fresh.Primary.Unsolicited(t.Context(), testSPEntity, SAMLIdentity{}); err == nil {
		t.Fatal("an identity without a NameID was answered")
	}
	if err := p.Trust([]byte("<nope")); err == nil {
		t.Fatal("unparseable service provider metadata was trusted")
	}
	if _, err := unsign([]byte("<nope")); err == nil {
		t.Fatal("unparseable XML unsigned")
	}
	if _, err := wrapAssertion([]byte("<nope")); err == nil {
		t.Fatal("unparseable XML wrapped")
	}
	if _, err := wrapAssertion([]byte("<Response/>")); err == nil {
		t.Fatal("a Response without an assertion wrapped")
	}
	if _, err := resignSHA1([]byte("<nope"), p.key); err == nil {
		t.Fatal("unparseable XML re-signed")
	}
}

func mustSPMetadata(t *testing.T, sp *saml.ServiceProvider) []byte {
	t.Helper()
	b, err := xml.Marshal(sp.Metadata())
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestUnitSAMLIdPSHA1Sum(t *testing.T) {
	if fips140.Enforced() {
		t.Skip("crypto/sha1 is refused in the certified FIPS mode")
	}
	for _, s := range []string{"", "abc", strings.Repeat("x", 55), strings.Repeat("y", 64), strings.Repeat("z", 1000)} {
		if got, want := sha1Sum([]byte(s)), sha1.Sum([]byte(s)); got != want {
			t.Fatalf("sha1Sum(%d bytes) = %x, want %x", len(s), got, want)
		}
	}
	if !strings.Contains(dsig.RSASHA1SignatureMethod, "sha1") {
		t.Fatal("the algorithm check reads the wrong identifier")
	}
}
