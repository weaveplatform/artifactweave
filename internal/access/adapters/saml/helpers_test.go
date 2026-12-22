package saml

import (
	"context"
	"crypto/tls"
	"encoding/pem"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/beevik/etree"
	"github.com/go-chi/chi/v5"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	"github.com/weaveplatform/artifactweave/internal/access/adapters/http/login"
	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	samlsettings "github.com/weaveplatform/artifactweave/internal/access/core/saml"
	platformmem "github.com/weaveplatform/artifactweave/internal/platform/store/inmem"
	"github.com/weaveplatform/artifactweave/internal/platform/tx"
	"github.com/weaveplatform/artifactweave/internal/platform/tx/memtx"
)

// testOrigin is the native_login.origin of every test world.
const testOrigin = "https://aw.example"

func ptr[T any](v T) *T { return &v }

// completion is one call of the router's Complete.
type completion struct {
	c   login.Completion
	err error
}

// world is the adapter over in-memory SAML settings, mounted on a chi
// router whose Complete records what it is given, and QUA-01's in-process
// x/samlidp identity providers.
type world struct {
	t      *testing.T
	runner tx.Runner
	svc    samlsettings.Service
	idp    *accesstest.SAMLIdP
	ad     *Service
	h      chi.Router
	client *http.Client

	mu          sync.Mutex
	completions []completion
	// onComplete, when set, runs inside each Complete.
	onComplete func()
}

func newWorld(t *testing.T, tune ...func(*Deps, *world)) *world {
	t.Helper()
	db := memtx.New()
	w := &world{t: t, runner: db, idp: accesstest.StartSAMLIdP(t)}
	w.svc = samlsettings.Service{
		Configs: platformmem.New(db).Configs(), Tx: db,
		Guard: func(context.Context) error { return nil },
	}
	d := Deps{Origin: testOrigin, NativeLogin: true, Log: slog.New(slog.DiscardHandler)}
	for _, f := range tune {
		f(&d, w)
	}
	if d.Settings == nil {
		d.Settings = w.svc
	}
	w.ad = New(d)
	w.h = chi.NewRouter()
	w.ad.Mount(w.h, w.complete)
	// A second Mount on the same router registers nothing, which chi would
	// otherwise refuse with a panic.
	w.ad.Mount(w.h, w.complete)
	tr := http.DefaultTransport.(*http.Transport).Clone() //nolint:forcetypeassert // the standard library's
	tr.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: w.idp.Primary.CertPool()}
	w.client = &http.Client{Transport: tr}
	return w
}

func (w *world) complete(rw http.ResponseWriter, _ *http.Request, c login.Completion, err error) {
	if w.onComplete != nil {
		w.onComplete()
	}
	w.mu.Lock()
	w.completions = append(w.completions, completion{c: c, err: err})
	w.mu.Unlock()
	if err != nil {
		rw.WriteHeader(http.StatusUnauthorized)
		return
	}
	rw.WriteHeader(http.StatusOK)
}

// last is the last completion, and how many there were.
func (w *world) last() (completion, int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.completions) == 0 {
		return completion{}, 0
	}
	return w.completions[len(w.completions)-1], len(w.completions)
}

// setting is a change for a setting named name on Primary.
func (w *world) setting(name string) accessapi.SAMLChange {
	p := w.idp.Primary
	return accessapi.SAMLChange{
		Name: name, LoginURL: ptr(p.SSOURL()), LogoutURL: ptr(p.URL() + "/logout"), Certificate: ptr(p.Certificate()),
		ServiceProviderName: ptr(p.EntityID()), EmailAttribute: ptr("mail"), GroupAttribute: ptr("groups"),
		SyncGroups: ptr(true),
	}
}

func (w *world) inTx(fn func(ctx context.Context, svc samlsettings.Service) error) {
	w.t.Helper()
	if err := w.runner.Tx(w.t.Context(), func(ctx context.Context) error { return fn(ctx, w.svc) }); err != nil {
		w.t.Fatal(err)
	}
}

func (w *world) create(ch accessapi.SAMLChange) {
	w.t.Helper()
	w.inTx(func(ctx context.Context, svc samlsettings.Service) error { _, err := svc.Create(ctx, ch); return err })
}

func (w *world) replace(ch accessapi.SAMLChange) {
	w.t.Helper()
	w.inTx(func(ctx context.Context, svc samlsettings.Service) error { _, err := svc.Replace(ctx, ch); return err })
}

func (w *world) serve(method, target, contentType, body string) *httptest.ResponseRecorder {
	w.t.Helper()
	r := httptest.NewRequestWithContext(w.t.Context(), method, target, strings.NewReader(body))
	if contentType != "" {
		r.Header.Set("Content-Type", contentType)
	}
	rec := httptest.NewRecorder()
	w.h.ServeHTTP(rec, r)
	return rec
}

// metadata is the SP metadata the adapter serves for name.
func (w *world) metadata(name string) []byte {
	w.t.Helper()
	rec := w.serve(http.MethodGet, metadataPrefix+name, "", "")
	if rec.Code != http.StatusOK {
		w.t.Fatal("metadata", rec.Code, rec.Body)
	}
	return rec.Body.Bytes()
}

// trust registers name's SP metadata with Primary, with extra ACS URLs
// listed beside the adapter's own and, when strip is set, without the
// encryption key, so the IdP answers in plaintext.
func (w *world) trust(name string, strip bool, extraACS ...string) {
	w.t.Helper()
	doc := etree.NewDocument()
	if err := doc.ReadFromBytes(w.metadata(name)); err != nil {
		w.t.Fatal(err)
	}
	sp := doc.FindElement("//SPSSODescriptor")
	if sp == nil {
		w.t.Fatal("no SPSSODescriptor")
	}
	if strip {
		for _, kd := range sp.SelectElements("KeyDescriptor") {
			if kd.SelectAttrValue("use", "") == "encryption" {
				sp.RemoveChild(kd)
			}
		}
	}
	for i, acs := range extraACS {
		el := sp.CreateElement("md:AssertionConsumerService")
		el.CreateAttr("Binding", "urn:oasis:names:tc:SAML:2.0:bindings:HTTP-POST")
		el.CreateAttr("Location", acs)
		el.CreateAttr("index", string(rune('5'+i)))
	}
	// The SP metadata is signed only if SignMetadata says so, which the
	// adapter does not, so editing it invalidates nothing.
	b, err := doc.WriteToBytes()
	if err != nil {
		w.t.Fatal(err)
	}
	if err := w.idp.Primary.Trust(b); err != nil {
		w.t.Fatal(err)
	}
}

// provider is name's login provider in a fresh listing.
func (w *world) provider(name string) login.Provider {
	w.t.Helper()
	for _, p := range w.ad.Providers(w.t.Context()) {
		if p.Ref().Name == name {
			return p
		}
	}
	w.t.Fatal("no provider", name)
	return nil
}

// signIn starts a sign-in through name with a fresh state and follows the
// redirect to Primary, which answers for id.
func (w *world) signIn(name string, id accesstest.SAMLIdentity) (accesstest.SAMLAnswer, string) {
	w.t.Helper()
	state := "state-" + strings.ReplaceAll(time.Now().Format("150405.000000000"), ".", "")
	target, err := w.provider(name).Redirect(w.t.Context(), state)
	if err != nil {
		w.t.Fatal("redirect", err)
	}
	w.idp.Primary.Queue(id)
	a, err := w.idp.Primary.SignIn(w.t.Context(), w.client, target)
	if err != nil {
		w.t.Fatal("IdP", err)
	}
	if a.RelayState != state {
		w.t.Fatalf("RelayState %q, want %q", a.RelayState, state)
	}
	return a, state
}

// post is the browser's POST of a to name's ACS.
func (w *world) post(name string, a accesstest.SAMLAnswer) *httptest.ResponseRecorder {
	w.t.Helper()
	return w.serve(http.MethodPost, acsPrefix+url.PathEscape(name), "application/x-www-form-urlencoded", a.Form().Encode())
}

// user is an identity Primary signs in: alice, unspecified NameID, with an
// email and two groups.
func user() accesstest.SAMLIdentity {
	return accesstest.SAMLIdentity{
		NameID: "alice", Format: "urn:oasis:names:tc:SAML:1.1:nameid-format:unspecified",
		Attributes: map[string][]string{"mail": {"alice@example.test"}, "groups": {"Ops", "Ghost"}},
	}
}

func pemDecode(s string) ([]byte, bool) {
	block, _ := pem.Decode([]byte(s))
	if block == nil {
		return nil, false
	}
	return block.Bytes, true
}
