package accesstest

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"html"
	"io"
	"maps"
	"math/big"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/beevik/etree"
	"github.com/crewjam/saml"
	"github.com/crewjam/saml/x/samlidp"
	"github.com/go-chi/chi/v5"
)

// SAMLIdP is a model of a SAML 2.0 identity provider, not any vendor's
// product: two independent providers, Primary and Other, each in process
// on loopback over TLS, on chi over crewjam/saml's x/samlidp. Each has its
// own RSA-2048 signing key, entity ID and TLS CA. A test points its service
// provider at Primary; Other exists so that a second, real entity with its
// own metadata is there for tests that need one, such as aggregate metadata
// or a service provider that trusts both.
type SAMLIdP struct {
	Primary *SAMLProvider
	Other   *SAMLProvider
}

// SAMLProvider is one identity provider of a SAMLIdP. It signs its
// metadata, Responses and assertions with RSA-SHA256, answers AuthnRequests sent with
// the HTTP-Redirect or HTTP-POST binding with the identity a test queues,
// and gets wrong what that identity's Faults say. It never validates what
// a service provider must validate: it only signs and misbehaves.
//
// Routes, as Calls names them: "/metadata" and "/sso".
type SAMLProvider struct {
	*fixtureServer

	key  *rsa.PrivateKey
	cert *x509.Certificate
	cfg  *samlidp.Config
	md   []byte
	// rogue has this provider's entity ID and a key its metadata does not
	// name, for FaultSAMLWrongSignature.
	rogue *samlidp.Config
	// impostor has the other provider's entity ID and this provider's key,
	// for FaultSAMLWrongIssuer: the signature verifies against this
	// provider's metadata, so only the issuer check can refuse it.
	impostor *samlidp.Config

	mu       sync.Mutex
	sps      map[string]*saml.EntityDescriptor
	queue    []SAMLIdentity
	requests []SAMLRequest
	// assertions are the IDs of the assertions answered, oldest first,
	// which FaultSAMLReplay reuses.
	assertions []string
}

// SAMLIdentity is who the provider signs in at its next AuthnRequest: its
// NameID in the format Format, and its attributes by name.
type SAMLIdentity struct {
	NameID     string
	Format     saml.NameIDFormat
	Attributes map[string][]string
	Faults     []SAMLFault
	// ACS, when set, is the assertion consumer service the Response is
	// addressed to (its Destination and the assertion's Recipient) in place
	// of the one the request named: a misdirected Response, signed and
	// otherwise valid, which the service provider's metadata must list.
	ACS string
}

// SAMLFault is a way the provider misbehaves for one sign-in, which a
// service provider must refuse. Each covers one rule of ruling R8.
type SAMLFault string

// The faults a SAML sign-in can choose.
const (
	// FaultSAMLWrongSignature signs the Response and the assertion with a
	// key the provider's metadata does not name, under the provider's own
	// entity ID.
	FaultSAMLWrongSignature SAMLFault = "wrong-signature"
	// FaultSAMLWrappedAssertion is signature wrapping (XSW): the Response
	// loses its signature, and the signed assertion is moved inside an
	// unsigned copy of itself, with another ID and the NameID
	// "mallory", which takes its place. A parser that checks that some
	// assertion is signed and then reads the first one signs mallory in.
	FaultSAMLWrappedAssertion SAMLFault = "wrapped-assertion"
	// FaultSAMLWrongIssuer names the Other provider's entity ID as the
	// issuer of the Response and the assertion, and still signs both with
	// this provider's key, so the signature verifies and only the issuer
	// check refuses it.
	FaultSAMLWrongIssuer SAMLFault = "wrong-issuer"
	// FaultSAMLWrongAudience restricts the assertion to another service
	// provider.
	FaultSAMLWrongAudience SAMLFault = "wrong-audience"
	// FaultSAMLExpired answers an assertion whose NotOnOrAfter was ten
	// minutes ago.
	FaultSAMLExpired SAMLFault = "expired"
	// FaultSAMLReplay answers with the ID of the assertion answered last,
	// in a Response to the new request, signed afresh: valid in every way
	// but that a service provider has seen the assertion before.
	FaultSAMLReplay SAMLFault = "replayed-assertion"
	// FaultSAMLWrongInResponseTo answers another request's ID.
	FaultSAMLWrongInResponseTo SAMLFault = "wrong-in-response-to"
	// FaultSAMLUnsigned answers with neither the Response nor the
	// assertion signed.
	FaultSAMLUnsigned SAMLFault = "unsigned"
	// FaultSAMLSHA1 signs the Response and the assertion with RSA-SHA1 and
	// digests them with SHA-1, a valid signature in an algorithm a service
	// provider must refuse.
	FaultSAMLSHA1 SAMLFault = "sha1"
)

// SAMLFaults are every SAML fault, in the order ruling R8 lists the rules
// they cover.
var SAMLFaults = []SAMLFault{
	FaultSAMLWrongSignature, FaultSAMLWrappedAssertion, FaultSAMLWrongIssuer, FaultSAMLWrongAudience,
	FaultSAMLExpired, FaultSAMLReplay, FaultSAMLWrongInResponseTo, FaultSAMLUnsigned, FaultSAMLSHA1,
}

// SAMLRequest is an AuthnRequest as the provider received it: its ID, the
// service provider, the binding it came by, whether it was signed and with
// what HTTP-Redirect SigAlg, and the NameID format it asked for.
type SAMLRequest struct {
	ID, ServiceProvider, Binding, SigAlg string
	NameIDFormat                         saml.NameIDFormat
	Signed                               bool
}

// SAMLAnswer is a Response as the provider's form posts it to a service
// provider's assertion consumer service.
type SAMLAnswer struct {
	ACS, SAMLResponse, RelayState string
}

// Form is the answer's form fields, as a browser posts them to ACS.
func (a SAMLAnswer) Form() url.Values {
	v := url.Values{"SAMLResponse": {a.SAMLResponse}}
	if a.RelayState != "" {
		v.Set("RelayState", a.RelayState)
	}
	return v
}

var errSAMLIdP = errors.New("saml identity provider")

// StartSAMLIdP starts Primary and Other, each with fresh keys, until t
// ends.
func StartSAMLIdP(t testing.TB) *SAMLIdP {
	t.Helper()
	p, o := newSAMLProvider(t), newSAMLProvider(t)
	p.impostor = p.config(t, o.cfg.EntityID(), p.key, p.cert)
	o.impostor = o.config(t, p.cfg.EntityID(), o.key, o.cert)
	return &SAMLIdP{Primary: p, Other: o}
}

func newSAMLProvider(t testing.TB) *SAMLProvider {
	t.Helper()
	p := &SAMLProvider{sps: map[string]*saml.EntityDescriptor{}}
	p.fixtureServer = startFixtureServer(t, func(r chi.Router) {
		r.Get("/metadata", p.metadata)
		r.Get("/sso", p.sso)
		r.Post("/sso", p.sso)
	})
	p.key, p.cert = signingKey(t)
	p.cfg = p.config(t, p.MetadataURL(), p.key, p.cert)
	md, err := p.cfg.MetadataXML()
	if err != nil {
		t.Fatal(err)
	}
	p.md = md
	rogueKey, rogueCert := signingKey(t)
	p.rogue = p.config(t, p.MetadataURL(), rogueKey, rogueCert)
	return p
}

// signingKey is a fresh RSA-2048 key and a self-signed certificate for it,
// as an identity provider publishes in its metadata.
func signingKey(t testing.TB) (*rsa.PrivateKey, *x509.Certificate) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "accesstest signing key"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(24 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return key, cert
}

// config is an x/samlidp identity provider for entityID, signing with key
// under cert and answering from this provider's SSO URL.
func (p *SAMLProvider) config(t testing.TB, entityID string, key *rsa.PrivateKey, cert *x509.Certificate) *samlidp.Config {
	t.Helper()
	cfg, err := samlidp.New(entityID, p.serviceProvider,
		samlidp.WithSigningKey(key, cert),
		samlidp.WithSSOURL(p.URL()+"/sso"),
		samlidp.SignMetadata,
		samlidp.WithNameIDFormats(saml.UnspecifiedNameIDFormat, saml.TransientNameIDFormat,
			saml.PersistentNameIDFormat, saml.EmailAddressNameIDFormat))
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

// serviceProvider is the samlidp.ServiceProviderFunc over the service
// providers Trust registered.
func (p *SAMLProvider) serviceProvider(_ context.Context, entityID string) (*saml.EntityDescriptor, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	md, ok := p.sps[entityID]
	if !ok {
		return nil, fmt.Errorf("%w: %s", samlidp.ErrUnknownServiceProvider, entityID)
	}
	return md, nil
}

// EntityID is the provider's entity ID, its metadata URL.
func (p *SAMLProvider) EntityID() string { return p.cfg.EntityID() }

// Certificate is the provider's signing certificate as a PEM block, as an
// administrator pastes it into a service provider's settings.
func (p *SAMLProvider) Certificate() string {
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: p.cert.Raw}))
}

// SSOURL is the provider's single sign-on service, for both bindings.
func (p *SAMLProvider) SSOURL() string { return p.URL() + "/sso" }

// MetadataURL is where the provider serves its metadata.
func (p *SAMLProvider) MetadataURL() string { return p.URL() + "/metadata" }

// Metadata is the provider's metadata document, as MetadataURL serves it.
func (p *SAMLProvider) Metadata() []byte { return bytes.Clone(p.md) }

func (p *SAMLProvider) metadata(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/samlmetadata+xml")
	_, _ = w.Write(p.md)
}

// Trust registers a service provider's metadata, so the provider answers
// its AuthnRequests.
func (p *SAMLProvider) Trust(spMetadata []byte) error {
	md, err := samlidp.ParseMetadata(spMetadata)
	if err != nil {
		return fmt.Errorf("%w: service provider metadata: %w", errSAMLIdP, err)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.sps[md.EntityID] = md
	return nil
}

// Queue adds id to who the next AuthnRequests sign in, in order. A request
// with none queued is answered 403.
func (p *SAMLProvider) Queue(id SAMLIdentity) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.queue = append(p.queue, id)
}

// Requests are the AuthnRequests the provider parsed, in order.
func (p *SAMLProvider) Requests() []SAMLRequest {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.requests)
}

// sso parses an AuthnRequest from either binding and answers it with the
// next identity's Response, as a form that posts itself to the service
// provider's assertion consumer service.
func (p *SAMLProvider) sso(w http.ResponseWriter, r *http.Request) {
	req, err := p.cfg.ParseAuthnRequest(r.Context(), r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	binding := saml.HTTPRedirectBinding
	if r.Method == http.MethodPost {
		binding = saml.HTTPPostBinding
	}
	p.mu.Lock()
	p.requests = append(p.requests, SAMLRequest{
		ID: req.ID, ServiceProvider: req.ServiceProvider, Binding: binding,
		SigAlg: r.URL.Query().Get("SigAlg"), NameIDFormat: req.NameIDFormat, Signed: req.Signed,
	})
	if len(p.queue) == 0 {
		p.mu.Unlock()
		http.Error(w, "no identity is queued", http.StatusForbidden)
		return
	}
	id := p.queue[0]
	p.queue = p.queue[1:]
	p.mu.Unlock()
	a, err := p.answer(r.Context(), req, id)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writePostForm(w, a)
}

// Unsolicited is an IdP-initiated Response to the trusted service provider
// spEntityID for id, which answers no request. It is a sign-in a service
// provider must refuse unless it allows IdP-initiated logins, not a fault.
func (p *SAMLProvider) Unsolicited(ctx context.Context, spEntityID string, id SAMLIdentity) (SAMLAnswer, error) {
	req, err := p.cfg.IDPInitiated(ctx, spEntityID, "")
	if err != nil {
		return SAMLAnswer{}, fmt.Errorf("%w: IdP-initiated: %w", errSAMLIdP, err)
	}
	return p.answer(ctx, req, id)
}

// answer is the Response to req signing id in, with id's faults.
func (p *SAMLProvider) answer(ctx context.Context, req *samlidp.AuthnRequest, id SAMLIdentity) (SAMLAnswer, error) {
	has := func(f SAMLFault) bool { return slices.Contains(id.Faults, f) }
	cfg := p.cfg
	switch {
	case has(FaultSAMLWrongSignature):
		cfg = p.rogue
	case has(FaultSAMLWrongIssuer):
		cfg = p.impostor
	}
	p.mu.Lock()
	var last string
	if n := len(p.assertions); n > 0 {
		last = p.assertions[n-1]
	}
	p.mu.Unlock()
	if has(FaultSAMLReplay) && last == "" {
		return SAMLAnswer{}, fmt.Errorf("%w: no assertion to replay", errSAMLIdP)
	}
	now := time.Now()
	var issued string
	edit := func(a *saml.Assertion) error {
		if has(FaultSAMLReplay) {
			a.ID = last
		}
		if has(FaultSAMLExpired) {
			expire(a, now.Add(-10*time.Minute))
		}
		if has(FaultSAMLWrongAudience) && a.Conditions != nil {
			for i := range a.Conditions.AudienceRestrictions {
				a.Conditions.AudienceRestrictions[i].Audience.Value = "https://another-sp.invalid/metadata"
			}
		}
		issued = a.ID
		return nil
	}
	if has(FaultSAMLWrongInResponseTo) {
		other := *req
		other.ID = "id-" + randomToken()
		req = &other
	}
	if id.ACS != "" {
		other := *req
		other.ACSURL = id.ACS
		req = &other
	}
	subject := samlidp.Subject{
		NameID: id.NameID, NameIDFormat: id.Format, AuthnInstant: now, SessionIndex: "session-" + randomToken(),
	}
	for _, name := range slices.Sorted(maps.Keys(id.Attributes)) {
		subject.Attributes = append(subject.Attributes, samlidp.Attribute{Name: name, Values: id.Attributes[name]})
	}
	msg, err := cfg.Response(ctx, req, subject, samlidp.WithAssertion(edit))
	if err != nil {
		return SAMLAnswer{}, fmt.Errorf("%w: response: %w", errSAMLIdP, err)
	}
	p.mu.Lock()
	p.assertions = append(p.assertions, issued)
	p.mu.Unlock()
	v := msg.FormValues()
	out := SAMLAnswer{ACS: msg.Destination, SAMLResponse: v["SAMLResponse"], RelayState: v["RelayState"]}
	if !has(FaultSAMLSHA1) && !has(FaultSAMLUnsigned) && !has(FaultSAMLWrappedAssertion) {
		return out, nil
	}
	raw, err := base64.StdEncoding.DecodeString(out.SAMLResponse)
	if err != nil {
		return SAMLAnswer{}, fmt.Errorf("%w: response: %w", errSAMLIdP, err)
	}
	for _, step := range []struct {
		fault SAMLFault
		apply func([]byte) ([]byte, error)
	}{
		{FaultSAMLSHA1, func(b []byte) ([]byte, error) { return resignSHA1(b, p.key) }},
		{FaultSAMLUnsigned, unsign},
		{FaultSAMLWrappedAssertion, wrapAssertion},
	} {
		if has(step.fault) {
			if raw, err = step.apply(raw); err != nil {
				return SAMLAnswer{}, err
			}
		}
	}
	out.SAMLResponse = base64.StdEncoding.EncodeToString(raw)
	return out, nil
}

// expire moves every time limit of a so that it ended at past.
func expire(a *saml.Assertion, past time.Time) {
	a.IssueInstant = past.Add(-5 * time.Minute)
	if a.Conditions != nil {
		a.Conditions.NotBefore, a.Conditions.NotOnOrAfter = past.Add(-5*time.Minute), past
	}
	if a.Subject != nil {
		for i := range a.Subject.SubjectConfirmations {
			if d := a.Subject.SubjectConfirmations[i].SubjectConfirmationData; d != nil {
				d.NotOnOrAfter = past
			}
		}
	}
}

// unsign removes every XML signature from the Response raw.
func unsign(raw []byte) ([]byte, error) {
	doc := etree.NewDocument()
	if err := doc.ReadFromBytes(raw); err != nil {
		return nil, fmt.Errorf("%w: unsign: %w", errSAMLIdP, err)
	}
	for _, sig := range doc.FindElements("//Signature") {
		sig.Parent().RemoveChild(sig)
	}
	return writeDoc(doc)
}

// wrapAssertion is signature wrapping, as the published XSW attacks build
// it: the Response's own signature is removed, and its signed assertion is
// put inside an Advice of an unsigned copy, the evil assertion, which has
// another ID and the NameID "mallory" and takes the original's place.
func wrapAssertion(raw []byte) ([]byte, error) {
	doc := etree.NewDocument()
	if err := doc.ReadFromBytes(raw); err != nil {
		return nil, fmt.Errorf("%w: wrap: %w", errSAMLIdP, err)
	}
	root := doc.Root()
	if sig := signatureOf(root); sig != nil {
		root.RemoveChild(sig)
	}
	signed := root.FindElement("./Assertion")
	if signed == nil {
		return nil, fmt.Errorf("%w: wrap: the Response has no assertion", errSAMLIdP)
	}
	evil := signed.Copy()
	if sig := signatureOf(evil); sig != nil {
		evil.RemoveChild(sig)
	}
	evil.CreateAttr("ID", "id-evil-"+randomToken())
	if nameID := evil.FindElement(".//NameID"); nameID != nil {
		nameID.SetText("mallory")
	}
	advice := evil.CreateElement(signed.Space + ":Advice")
	at := signed.Index()
	root.RemoveChildAt(at)
	advice.AddChild(signed)
	root.InsertChildAt(at, evil)
	return writeDoc(doc)
}

func writeDoc(doc *etree.Document) ([]byte, error) {
	b, err := doc.WriteToBytes()
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errSAMLIdP, err)
	}
	return b, nil
}

// writePostForm answers a's form, which posts its fields to its assertion
// consumer service, as x/samlidp's own form does.
func writePostForm(w http.ResponseWriter, a SAMLAnswer) {
	var b bytes.Buffer
	fmt.Fprintf(&b, `<!DOCTYPE html><html><body><form method="post" action="%s" id="SAMLForm">`, html.EscapeString(a.ACS))
	fmt.Fprintf(&b, `<input type="hidden" name="SAMLResponse" value="%s" />`, html.EscapeString(a.SAMLResponse))
	if a.RelayState != "" {
		fmt.Fprintf(&b, `<input type="hidden" name="RelayState" value="%s" />`, html.EscapeString(a.RelayState))
	}
	b.WriteString(`<input id="SAMLSubmitButton" type="submit" value="Continue" /></form></body></html>`)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(b.Bytes())
}

var (
	formAction = regexp.MustCompile(`<form method="post" action="([^"]*)"`)
	formInput  = regexp.MustCompile(`<input type="hidden" name="([^"]*)" value="([^"]*)"`)
)

// SignIn plays the browser at the provider: it follows redirectURL, the
// service provider's AuthnRequest in an HTTP-Redirect query, with client,
// which must trust the provider's CertPool, and reads the form the
// provider answers, which a browser would post to the service provider.
func (p *SAMLProvider) SignIn(ctx context.Context, client *http.Client, redirectURL string) (SAMLAnswer, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, redirectURL, nil)
	if err != nil {
		return SAMLAnswer{}, fmt.Errorf("%w: %w", errSAMLIdP, err)
	}
	resp, err := client.Do(req)
	if err != nil {
		return SAMLAnswer{}, fmt.Errorf("%w: %w", errSAMLIdP, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return SAMLAnswer{}, fmt.Errorf("%w: %w", errSAMLIdP, err)
	}
	if resp.StatusCode != http.StatusOK {
		return SAMLAnswer{}, fmt.Errorf("%w: the SSO service answered %d: %s", errSAMLIdP, resp.StatusCode, body)
	}
	action := formAction.FindSubmatch(body)
	if action == nil {
		return SAMLAnswer{}, fmt.Errorf("%w: the SSO service answered no form: %.200s", errSAMLIdP, body)
	}
	out := SAMLAnswer{ACS: html.UnescapeString(string(action[1]))}
	for _, m := range formInput.FindAllSubmatch(body, -1) {
		switch v := html.UnescapeString(string(m[2])); string(m[1]) {
		case "SAMLResponse":
			out.SAMLResponse = v
		case "RelayState":
			out.RelayState = v
		}
	}
	return out, nil
}
