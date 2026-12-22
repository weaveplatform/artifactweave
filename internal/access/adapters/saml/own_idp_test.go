package saml

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/beevik/etree"
	crewsaml "github.com/crewjam/saml"
	"github.com/crewjam/saml/x/samlidp"
	"github.com/jonboulle/clockwork"
	dsig "github.com/russellhaering/goxmldsig"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
)

// settableClock is a clockwork.Clock whose Now a test sets, and whose
// onNow, when set, runs at every reading: package saml reads the clock
// while it verifies a Response, which is how a test sees that happen.
type settableClock struct {
	clockwork.Clock
	mu    sync.Mutex
	at    time.Time
	onNow func()
}

func newSettableClock(at time.Time) *settableClock {
	return &settableClock{Clock: clockwork.NewRealClock(), at: at}
}

func (c *settableClock) Now() time.Time {
	c.mu.Lock()
	at, on := c.at, c.onNow
	c.mu.Unlock()
	if on != nil {
		on()
	}
	if at.IsZero() {
		return time.Now()
	}
	return at
}

func (c *settableClock) set(at time.Time) { c.mu.Lock(); c.at = at; c.mu.Unlock() }

// ownIdP is an x/samlidp identity provider built by the test itself, for
// what QUA-01's fixture does not vary: the assertion's time limits, AES-CBC
// encryption, and the Response signature alone. It is not served: the test
// hands it the redirect URL a browser would follow.
type ownIdP struct {
	t     *testing.T
	cfg   *samlidp.Config
	cert  *x509.Certificate
	clock *settableClock
	sp    *crewsaml.EntityDescriptor
}

const ownEntity = "https://idp.own.example/metadata"

func newOwnIdP(t *testing.T, at time.Time, opts ...samlidp.Option) *ownIdP {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(7), Subject: pkix.Name{CommonName: "own idp"},
		NotBefore: at.Add(-24 * time.Hour), NotAfter: at.Add(24 * time.Hour), KeyUsage: x509.KeyUsageDigitalSignature,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	o := &ownIdP{t: t, cert: cert, clock: newSettableClock(at)}
	all := append([]samlidp.Option{
		samlidp.WithSigningKey(key, cert), samlidp.WithSSOURL("https://idp.own.example/sso"),
		samlidp.WithClock(dsig.NewFakeClock(o.clock)),
	}, opts...)
	o.cfg, err = samlidp.New(ownEntity, func(_ context.Context, id string) (*crewsaml.EntityDescriptor, error) {
		if o.sp == nil || o.sp.EntityID != id {
			return nil, samlidp.ErrUnknownServiceProvider
		}
		return o.sp, nil
	}, all...)
	if err != nil {
		t.Fatal(err)
	}
	return o
}

// setting is a change for a setting named name on this IdP.
func (o *ownIdP) setting(name string) accessapi.SAMLChange {
	return accessapi.SAMLChange{
		Name: name, LoginURL: ptr("https://idp.own.example/sso"), LogoutURL: ptr("https://idp.own.example/slo"),
		Certificate:         ptr(string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: o.cert.Raw}))),
		ServiceProviderName: ptr(ownEntity),
	}
}

// trust registers SP metadata md, after edit.
func (o *ownIdP) trust(md []byte, edit func(sp *etree.Element)) {
	o.t.Helper()
	doc := etree.NewDocument()
	if err := doc.ReadFromBytes(md); err != nil {
		o.t.Fatal(err)
	}
	if edit != nil {
		edit(doc.FindElement("//SPSSODescriptor"))
	}
	b, err := doc.WriteToBytes()
	if err != nil {
		o.t.Fatal(err)
	}
	if o.sp, err = samlidp.ParseMetadata(b); err != nil {
		o.t.Fatal(err)
	}
}

// answer is the Response to the AuthnRequest in redirectURL, with edit
// applied to the assertion, as the form a browser posts to the ACS.
func (o *ownIdP) answer(redirectURL string, edit func(a *crewsaml.Assertion)) url.Values {
	o.t.Helper()
	r := httptest.NewRequestWithContext(o.t.Context(), http.MethodGet, redirectURL, nil)
	req, err := o.cfg.ParseAuthnRequest(o.t.Context(), r)
	if err != nil {
		o.t.Fatal("AuthnRequest", err)
	}
	var opts []samlidp.ResponseOption
	if edit != nil {
		opts = append(opts, samlidp.WithAssertion(func(a *crewsaml.Assertion) error { edit(a); return nil }))
	}
	msg, err := o.cfg.Response(o.t.Context(), req, samlidp.Subject{
		NameID: "alice", NameIDFormat: crewsaml.UnspecifiedNameIDFormat, AuthnInstant: o.clock.Now(),
	}, opts...)
	if err != nil {
		o.t.Fatal("Response", err)
	}
	v := url.Values{}
	for k, x := range msg.FormValues() {
		v.Set(k, x)
	}
	return v
}

// unsignResponse removes the Response's own signature, leaving the
// assertion's.
func unsignResponse(t *testing.T, form url.Values) url.Values {
	t.Helper()
	raw, err := base64.StdEncoding.DecodeString(form.Get("SAMLResponse"))
	if err != nil {
		t.Fatal(err)
	}
	doc := etree.NewDocument()
	if err := doc.ReadFromBytes(raw); err != nil {
		t.Fatal(err)
	}
	for _, c := range doc.Root().ChildElements() {
		if c.Tag == "Signature" {
			doc.Root().RemoveChild(c)
		}
	}
	b, err := doc.WriteToBytes()
	if err != nil {
		t.Fatal(err)
	}
	out := url.Values{"RelayState": {form.Get("RelayState")}}
	out.Set("SAMLResponse", base64.StdEncoding.EncodeToString(b))
	return out
}
