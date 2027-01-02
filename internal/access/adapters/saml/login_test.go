package saml

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/beevik/etree"
	crewsaml "github.com/crewjam/saml"
	"github.com/crewjam/saml/x/samlidp"
	dsig "github.com/russellhaering/goxmldsig"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	"github.com/weaveplatform/artifactweave/internal/access/adapters/http/login"
	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	samlsettings "github.com/weaveplatform/artifactweave/internal/access/core/saml"
	"github.com/weaveplatform/artifactweave/internal/platform/tx"
)

// postForm posts form to name's ACS.
func (w *world) postForm(name string, form url.Values) int {
	w.t.Helper()
	return w.serve(http.MethodPost, acsPrefix+name, "application/x-www-form-urlencoded", form.Encode()).Code
}

// TestUnitSAMLLoginAdapterRefusals covers what the adapter refuses before
// package saml verifies anything, and the replay across a Config rebuild:
// a missing, consumed or expired request record answers 303 to the
// approval page; a plaintext assertion to a setting that requires
// encryption, a Response at another setting's ACS and one started under an
// older revision fail at Complete; a body over MaxResponse is 413, one
// that is no SAML message 400.
func TestUnitSAMLLoginAdapterRefusals(t *testing.T) {
	now := time.Now()
	var clock atomic.Pointer[time.Time]
	clock.Store(&now)
	w := newWorld(t, func(d *Deps, _ *world) { d.Now = func() time.Time { return *clock.Load() } })
	w.create(w.setting("corp"))
	w.create(w.setting("other"))
	w.trust("corp", false)
	refused := func(t *testing.T, want error) {
		t.Helper()
		got, _ := w.last()
		if got.err == nil || !errors.Is(got.err, want) || got.c.Assertion.Username != "" {
			t.Fatalf("got %+v, want %v", got, want)
		}
	}
	t.Run("unknown and consumed records", func(t *testing.T) {
		a, state := w.signIn("corp", user())
		signedIn(t, w, w.post("corp", a).Code, state)
		_, n := w.last()
		for _, form := range []accesstest.SAMLAnswer{a, {SAMLResponse: a.SAMLResponse, RelayState: "never-issued"}, {SAMLResponse: a.SAMLResponse}} {
			rec := w.post("corp", form)
			if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != testOrigin+"/ui/native-login" {
				t.Fatal("resubmitted or unsolicited", rec.Code, rec.Header())
			}
		}
		if _, after := w.last(); after != n {
			t.Fatal("an unsolicited Response reached Complete")
		}
	})
	t.Run("expired record", func(t *testing.T) {
		a, _ := w.signIn("corp", user())
		later := now.Add(recordLifetime)
		clock.Store(&later)
		defer clock.Store(&now)
		if rec := w.post("corp", a); rec.Code != http.StatusSeeOther {
			t.Fatal("expired record", rec.Code)
		}
	})
	t.Run("another setting's ACS", func(t *testing.T) {
		a, _ := w.signIn("corp", user())
		if code := w.post("other", a).Code; code != http.StatusUnauthorized {
			t.Fatal(code)
		}
		refused(t, errOtherACS)
	})
	t.Run("revision changed mid-flow", func(t *testing.T) {
		a, _ := w.signIn("corp", user())
		w.replace(accessapi.SAMLChange{Name: "corp", EmailAttribute: ptr("email")})
		if code := w.post("corp", a).Code; code != http.StatusUnauthorized {
			t.Fatal(code)
		}
		refused(t, errRevision)
	})
	t.Run("plaintext when encryption is required", func(t *testing.T) {
		// The IdP still holds metadata without an encryption key, so it
		// answers in plaintext after the setting starts requiring it.
		w.replace(accessapi.SAMLChange{Name: "corp", UseEncryptedAssertion: ptr(true)})
		a, _ := w.signIn("corp", user())
		if code := w.post("corp", a).Code; code != http.StatusUnauthorized {
			t.Fatal(code)
		}
		refused(t, errPlaintext)
		w.replace(accessapi.SAMLChange{Name: "corp", UseEncryptedAssertion: ptr(false)})
	})
	t.Run("replay after a rebuild", func(t *testing.T) {
		a, state := w.signIn("corp", user())
		signedIn(t, w, w.post("corp", a).Code, state)
		// A settings write rebuilds the Config; the replay record is the
		// process's, so the assertion is still refused.
		w.replace(accessapi.SAMLChange{Name: "corp", GroupAttribute: ptr("memberOf")})
		id := user()
		id.Faults = []accesstest.SAMLFault{accesstest.FaultSAMLReplay}
		b, _ := w.signIn("corp", id)
		if code := w.post("corp", b).Code; code != http.StatusUnauthorized {
			t.Fatal(code)
		}
		refused(t, crewsaml.ErrAssertionReplayed)
	})
	t.Run("body limits", func(t *testing.T) {
		big := "SAMLResponse=" + strings.Repeat("A", MaxResponse)
		if rec := w.serve(http.MethodPost, acsPrefix+"corp", "application/x-www-form-urlencoded", big); rec.Code != http.StatusRequestEntityTooLarge {
			t.Fatal("over the limit", rec.Code)
		}
		for _, body := range []string{"", "RelayState=x", "SAMLResponse=%zz", "SAMLResponse=bm90LXhtbA"} {
			if rec := w.serve(http.MethodPost, acsPrefix+"corp", "application/x-www-form-urlencoded", body); rec.Code != http.StatusBadRequest {
				t.Fatal("malformed", body, rec.Code, rec.Body)
			}
		}
	})
}

// TestUnitSAMLLoginEncryptedAssertion: with use_encrypted_assertion, the
// metadata publishes an encryption key and an AES-GCM assertion in a
// signed Response signs in; one encrypted to another key is refused, and an
// AES-CBC one in an unsigned Response is refused. Without it, the metadata
// carries no encryption key.
func TestUnitSAMLLoginEncryptedAssertion(t *testing.T) {
	encryptionKeys := func(md []byte) int {
		return bytes.Count(md, []byte(`use="encryption"`))
	}
	t.Run("AES-GCM signed", func(t *testing.T) {
		w := newWorld(t)
		w.create(w.setting("corp"))
		if n := encryptionKeys(w.metadata("corp")); n != 0 {
			t.Fatal("unencrypted setting publishes an encryption key", n)
		}
		w.replace(accessapi.SAMLChange{Name: "corp", UseEncryptedAssertion: ptr(true)})
		if n := encryptionKeys(w.metadata("corp")); n != 1 {
			t.Fatal("encrypted setting publishes no encryption key", n)
		}
		w.trust("corp", false)
		a, state := w.signIn("corp", user())
		raw, _ := base64.StdEncoding.DecodeString(a.SAMLResponse)
		if !bytes.Contains(raw, []byte("EncryptedAssertion")) || !bytes.Contains(raw, []byte("aes256-gcm")) {
			t.Fatal("the IdP did not encrypt with AES-GCM")
		}
		if got := signedIn(t, w, w.post("corp", a).Code, state); got.Username != "alice" {
			t.Fatal(got)
		}
	})
	t.Run("another key", func(t *testing.T) {
		w := newWorld(t)
		w.create(w.setting("corp"))
		w.replace(accessapi.SAMLChange{Name: "corp", UseEncryptedAssertion: ptr(true)})
		other := newOwnIdP(t, time.Now())
		doc := etree.NewDocument()
		if err := doc.ReadFromBytes(w.metadata("corp")); err != nil {
			t.Fatal(err)
		}
		for _, kd := range doc.FindElements("//KeyDescriptor") {
			if kd.SelectAttrValue("use", "") == "encryption" {
				kd.FindElement(".//X509Certificate").SetText(base64.StdEncoding.EncodeToString(other.cert.Raw))
			}
		}
		md, _ := doc.WriteToBytes()
		if err := w.idp.Primary.Trust(md); err != nil {
			t.Fatal(err)
		}
		a, _ := w.signIn("corp", user())
		if code := w.post("corp", a).Code; code != http.StatusUnauthorized {
			t.Fatal(code)
		}
		if got, _ := w.last(); !errors.Is(got.err, crewsaml.ErrDecryptionFailed) {
			t.Fatal(got.err)
		}
	})
	t.Run("AES-CBC unsigned", func(t *testing.T) {
		idp := newOwnIdP(t, time.Time{}, samlidp.EnableInsecureAESCBC)
		w := newWorld(t)
		w.create(idp.setting("own"))
		w.replace(accessapi.SAMLChange{Name: "own", UseEncryptedAssertion: ptr(true)})
		idp.trust(w.metadata("own"), func(sp *etree.Element) {
			for _, kd := range sp.SelectElements("KeyDescriptor") {
				if kd.SelectAttrValue("use", "") == "encryption" {
					for _, m := range kd.SelectElements("EncryptionMethod") {
						kd.RemoveChild(m)
					}
					kd.CreateElement("md:EncryptionMethod").CreateAttr("Algorithm", "http://www.w3.org/2001/04/xmlenc#aes128-cbc")
				}
			}
		})
		target, err := w.provider("own").Redirect(t.Context(), "cbc-state")
		if err != nil {
			t.Fatal(err)
		}
		form := idp.answer(target, nil)
		raw, _ := base64.StdEncoding.DecodeString(form.Get("SAMLResponse"))
		if !bytes.Contains(raw, []byte("aes128-cbc")) {
			t.Fatal("the IdP did not encrypt with AES-CBC")
		}
		if code := w.postForm("own", unsignResponse(t, form)); code != http.StatusUnauthorized {
			t.Fatal(code)
		}
		if got, _ := w.last(); got.err == nil {
			t.Fatal("AES-CBC in an unsigned Response accepted")
		}
	})
}

// TestUnitSAMLLoginConditionsWindow: an assertion valid from T to T+10 s is
// accepted 59 s before T and 59 s after T+10 s, and refused 61 s before and
// after, by the adapter's clock (samlsp.WithClock).
func TestUnitSAMLLoginConditionsWindow(t *testing.T) {
	at := time.Now().UTC().Truncate(time.Second)
	idp := newOwnIdP(t, at)
	sp := newSettableClock(at)
	w := newWorld(t, func(d *Deps, _ *world) { d.Clock = dsig.NewFakeClock(sp) })
	w.create(idp.setting("own"))
	idp.trust(w.metadata("own"), nil)
	edit := func(a *crewsaml.Assertion) {
		a.IssueInstant = at
		a.Conditions.NotBefore, a.Conditions.NotOnOrAfter = at, at.Add(10*time.Second)
		for i := range a.Subject.SubjectConfirmations {
			a.Subject.SubjectConfirmations[i].SubjectConfirmationData.NotOnOrAfter = at.Add(10 * time.Second)
		}
	}
	for i, c := range []struct {
		name   string
		offset time.Duration
		ok     bool
		cause  error
	}{
		{"NotBefore-59s", -59 * time.Second, true, nil},
		{"NotBefore-61s", -61 * time.Second, false, crewsaml.ErrNotYetValid},
		{"NotOnOrAfter+59s", 69 * time.Second, true, nil},
		{"NotOnOrAfter+61s", 71 * time.Second, false, crewsaml.ErrExpired},
	} {
		t.Run(c.name, func(t *testing.T) {
			sp.set(at)
			state := "window-" + string(rune('a'+i))
			target, err := w.provider("own").Redirect(t.Context(), state)
			if err != nil {
				t.Fatal(err)
			}
			form := idp.answer(target, edit)
			sp.set(at.Add(c.offset))
			code := w.postForm("own", form)
			got, _ := w.last()
			if c.ok {
				if code != http.StatusOK || got.err != nil || got.c.State != state {
					t.Fatal("refused inside the window", code, got.err)
				}
				return
			}
			if code != http.StatusUnauthorized || !errors.Is(got.err, c.cause) {
				t.Fatal("accepted outside the window", code, got.err, errorClass(got.err))
			}
		})
	}
}

// TestUnitSAMLLoginLogoutURL: a leading {baseUrl} is the origin and an
// absolute URL is kept, through a stored setting; an empty one, which
// validation refuses to store, stays empty.
func TestUnitSAMLLoginLogoutURL(t *testing.T) {
	for raw, want := range map[string]string{
		"{baseUrl}/ui/logout":        testOrigin + "/ui/logout",
		"https://idp.example/logout": "https://idp.example/logout",
	} {
		w := newWorld(t)
		ch := w.setting("corp")
		ch.LogoutURL = ptr(raw)
		w.create(ch)
		if got := w.provider("corp").LogoutURL(t.Context()); got != want {
			t.Fatalf("%q: %q, want %q", raw, got, want)
		}
	}
	if got := logoutURL("", testOrigin); got != "" {
		t.Fatalf("empty: %q", got)
	}
	if got := (provider{s: New(Deps{Origin: testOrigin})}).LogoutURL(t.Context()); got != "" {
		t.Fatalf("empty: %q", got)
	}
}

// TestUnitSAMLLoginOrigins: for each shape of logout_url, Origins is exactly
// login_url's origin and logout_url's, {baseUrl} being this server's, and
// Redirect's and LogoutURL's answers lie inside it.
func TestUnitSAMLLoginOrigins(t *testing.T) {
	w0 := newWorld(t)
	login := w0.idp.Primary.URL()
	for _, c := range []struct {
		logout string
		want   []string
	}{
		{"https://logout.example:8443/slo", []string{login, "https://logout.example:8443"}},
		{w0.idp.Primary.URL() + "/slo", []string{login}},
		// The server's own origin, which ID-03's LogoutURL requires.
		{"{baseUrl}/ui/logout", []string{login, testOrigin}},
	} {
		w := newWorld(t)
		ch := w.setting("corp")
		ch.LoginURL, ch.Certificate, ch.ServiceProviderName = ptr(w0.idp.Primary.SSOURL()), ptr(w0.idp.Primary.Certificate()), ptr(w0.idp.Primary.EntityID())
		ch.LogoutURL = ptr(c.logout)
		w.create(ch)
		p := w.provider("corp")
		got := p.Origins(t.Context())
		if !slices.Equal(got, c.want) {
			t.Fatalf("%q: origins %v, want %v", c.logout, got, c.want)
		}
		target, err := p.Redirect(t.Context(), "origins-state")
		if err != nil {
			t.Fatal(err)
		}
		for _, u := range []string{target, p.LogoutURL(t.Context())} {
			parsed, err := url.Parse(u)
			if err != nil || !slices.Contains(got, parsed.Scheme+"://"+parsed.Host) {
				t.Fatalf("%q lies outside %v", u, got)
			}
		}
	}
}

// TestUnitSAMLLoginOriginsUnusable: a login_url that is no absolute http(s)
// URL, which validation refuses to store, lists no origin.
func TestUnitSAMLLoginOriginsUnusable(t *testing.T) {
	for _, raw := range []string{"", "relative/sso", "ftp://idp.example/sso", "https://user@idp.example/sso"} {
		p := provider{s: New(Deps{Origin: testOrigin}), st: samlsettings.Setting{SAMLSetting: accessapi.SAMLSetting{LoginURL: raw}}}
		if got := p.Origins(t.Context()); len(got) != 0 {
			t.Fatalf("%q: %v", raw, got)
		}
	}
}

// samlTransactions is what saml.Service.Tx takes.
type samlTransactions interface {
	tx.Runner
	tx.ReadRunner
}

// openTx records whether a transaction of either kind is open.
type openTx struct {
	samlTransactions
	open atomic.Int32
}

func (o *openTx) Tx(ctx context.Context, fn func(context.Context) error) error {
	return o.samlTransactions.Tx(ctx, o.during(fn)) //nolint:wrapcheck // the runner's own
}

func (o *openTx) ReadTx(ctx context.Context, fn func(context.Context) error) error {
	return o.samlTransactions.ReadTx(ctx, o.during(fn)) //nolint:wrapcheck // the runner's own
}

func (o *openTx) during(fn func(context.Context) error) func(context.Context) error {
	return func(ctx context.Context) error {
		o.open.Add(1)
		defer o.open.Add(-1)
		return fn(ctx)
	}
}

// TestUnitSAMLLoginNoTransactionDuringIO: the snapshot and the SP key are
// read in their own transactions, and none is open while package saml
// verifies the Response (it reads the adapter's clock), while the
// ldap_group_settings search asks the directory, or while Complete runs.
func TestUnitSAMLLoginNoTransactionDuringIO(t *testing.T) {
	var runner *openTx
	clock := newSettableClock(time.Time{})
	var reads, inTx atomic.Int32
	dir := &fakeDirectory{}
	w := newWorld(t, func(d *Deps, w *world) {
		runner = &openTx{samlTransactions: w.runner}
		w.svc.Tx = runner
		w.svc.LDAPGroups = func(context.Context, string) (bool, error) { return true, nil }
		d.Settings = w.svc
		d.Clock = dsig.NewFakeClock(clock)
		d.LDAP = dir.groups()
	})
	dir.during = func() {
		if runner.open.Load() != 0 {
			t.Error("the LDAP group search ran inside a transaction")
		}
	}
	ch := w.setting("corp")
	ch.LDAPGroupSettings = &[]string{"teams"}
	w.create(ch)
	w.trust("corp", false)
	a, state := w.signIn("corp", user())
	clock.onNow = func() {
		reads.Add(1)
		if runner.open.Load() != 0 {
			inTx.Add(1)
		}
	}
	w.onComplete = func() {
		if runner.open.Load() != 0 {
			t.Error("Complete ran inside a transaction")
		}
	}
	signedIn(t, w, w.post("corp", a).Code, state)
	if len(dir.searched) != 1 {
		t.Fatalf("searched %v", dir.searched)
	}
	if reads.Load() == 0 || inTx.Load() != 0 {
		t.Fatalf("clock read %d times, %d inside a transaction", reads.Load(), inTx.Load())
	}
}

// TestUnitSAMLLoginEnableDisable: whether a setting is offered and its
// routes answer follows enable_integration, the general switch and native
// login at the next request, with no restart.
func TestUnitSAMLLoginEnableDisable(t *testing.T) {
	w := newWorld(t)
	if got := w.ad.Providers(t.Context()); len(got) != 0 {
		t.Fatal("providers before any setting", got)
	}
	ch := w.setting("corp")
	ch.EnableIntegration = ptr(false)
	w.create(ch)
	routes := func(want int) {
		t.Helper()
		if rec := w.serve(http.MethodGet, metadataPrefix+"corp", "", ""); rec.Code != want {
			t.Fatal("metadata", rec.Code, want)
		}
		if rec := w.serve(http.MethodPost, acsPrefix+"corp", "application/x-www-form-urlencoded", "SAMLResponse=x"); want == http.StatusNotFound && rec.Code != want {
			t.Fatal("ACS", rec.Code, want)
		}
	}
	available := func(want bool) {
		t.Helper()
		if got := w.provider("corp").Available(t.Context()); got != want {
			t.Fatal("available", got, want)
		}
	}
	available(false)
	routes(http.StatusNotFound)
	if _, err := w.provider("corp").Redirect(t.Context(), "s"); !errors.Is(err, errSetting) {
		t.Fatal("redirect through a disabled setting", err)
	}
	w.replace(accessapi.SAMLChange{Name: "corp", EnableIntegration: ptr(true)})
	available(true)
	routes(http.StatusOK)
	w.trust("corp", false)
	a, state := w.signIn("corp", user())
	signedIn(t, w, w.post("corp", a).Code, state)

	w.inTx(func(ctx context.Context, svc samlsettings.Service) error { return svc.SetGeneral(ctx, false) })
	available(false)
	routes(http.StatusNotFound)
	w.inTx(func(ctx context.Context, svc samlsettings.Service) error { return svc.SetGeneral(ctx, true) })
	available(true)
	w.inTx(func(ctx context.Context, svc samlsettings.Service) error { return svc.Delete(ctx, "corp") })
	if got := w.ad.Providers(t.Context()); len(got) != 0 {
		t.Fatal("a deleted setting is offered", got)
	}
	routes(http.StatusNotFound)

	off := newWorld(t, func(d *Deps, _ *world) { d.NativeLogin = false })
	off.create(off.setting("corp"))
	if off.provider("corp").Available(t.Context()) {
		t.Fatal("offered while native login is off")
	}
	if rec := off.serve(http.MethodGet, metadataPrefix+"corp", "", ""); rec.Code != http.StatusNotFound {
		t.Fatal("metadata while native login is off", rec.Code)
	}
}

// TestUnitSAMLLoginFederatedSource: the federated source lists every setting
// per call, maps its settings, and carries the revision Redirect records;
// any write, the general switch, a deletion or native login off changes
// what publication sees.
func TestUnitSAMLLoginFederatedSource(t *testing.T) {
	w := newWorld(t)
	src := FederatedSource(w.svc, true, testOrigin)
	if ps, err := src(t.Context()); err != nil || len(ps) != 0 {
		t.Fatal(ps, err)
	}
	w.create(w.setting("corp"))
	ps, err := src(t.Context())
	if err != nil || len(ps) != 1 || ps[0].Ref().String() != "saml:corp" {
		t.Fatal(ps, err)
	}
	first, err := ps[0].Settings(t.Context())
	if err != nil || !first.Enabled || !first.AutoCreate || !first.ProfileUpdatable || !first.SyncGroups ||
		first.ReplaceGroups || !first.InternalEmail || first.Realm != "" || first.Revision == "" {
		t.Fatalf("%+v %v", first, err)
	}
	w.trust("corp", false)
	a, state := w.signIn("corp", user())
	if got := signedIn(t, w, w.post("corp", a).Code, state); got.Revision != first.Revision {
		t.Fatalf("assertion revision %q, provider %q", got.Revision, first.Revision)
	}
	w.replace(accessapi.SAMLChange{Name: "corp", AutoUserCreation: ptr(false)})
	second, _ := ps[0].Settings(t.Context())
	if second.Revision == first.Revision || second.AutoCreate {
		t.Fatalf("a write kept the revision: %+v", second)
	}
	w.inTx(func(ctx context.Context, svc samlsettings.Service) error { return svc.SetGeneral(ctx, false) })
	third, _ := ps[0].Settings(t.Context())
	if third.Enabled || third.Revision == second.Revision {
		t.Fatalf("general off: %+v", third)
	}
	w.inTx(func(ctx context.Context, svc samlsettings.Service) error { return svc.Delete(ctx, "corp") })
	if gone, _ := ps[0].Settings(t.Context()); gone.Enabled {
		t.Fatal("a deleted setting is enabled")
	}
	off := FederatedSource(w.svc, true, "not an origin")
	w.create(w.setting("again"))
	ps, _ = off(t.Context())
	if s, _ := ps[0].Settings(t.Context()); s.Enabled {
		t.Fatal("enabled without a valid native login origin")
	}
}

// TestUnitSAMLLoginRecords: the request records stay bounded and evict the
// record that expires first.
func TestUnitSAMLLoginRecords(t *testing.T) {
	now := time.Now()
	s := New(Deps{Now: func() time.Time { return now }})
	for i := range maxRecords + 10 {
		s.remember(strings.Repeat("s", 1)+time.Duration(i).String(), record{name: "corp", expires: now.Add(time.Duration(i+1) * time.Second)})
	}
	if len(s.records) != maxRecords {
		t.Fatal(len(s.records))
	}
	if _, ok := s.take("s" + time.Duration(0).String()); ok {
		t.Fatal("the oldest record was kept")
	}
	if _, ok := s.take("s" + time.Duration(maxRecords+9).String()); !ok {
		t.Fatal("the newest record was evicted")
	}
}

// brokenSettings fails whatever is not set to succeed.
type brokenSettings struct {
	Settings
	snapshot, current, key bool
}

var errBroken = errors.New("settings store down")

func (b brokenSettings) Snapshot(ctx context.Context) (samlsettings.Snapshot, error) {
	if b.snapshot {
		return b.Settings.Snapshot(ctx) //nolint:wrapcheck // passed through
	}
	return samlsettings.Snapshot{}, errBroken
}

func (b brokenSettings) Current(ctx context.Context) (samlsettings.Snapshot, error) {
	if b.current {
		return b.Settings.Current(ctx) //nolint:wrapcheck // passed through
	}
	return samlsettings.Snapshot{}, errBroken
}

func (b brokenSettings) SPKey(ctx context.Context) (samlsettings.SPKey, error) {
	if b.key {
		return b.Settings.SPKey(ctx) //nolint:wrapcheck // passed through
	}
	return samlsettings.SPKey{}, errBroken
}

// TestUnitSAMLLoginUnreadableSettings: a settings store that fails offers no
// provider, answers 500 at both routes, fails a redirect, and fails
// publication's reads; a key that cannot be read fails the sign-in.
func TestUnitSAMLLoginUnreadableSettings(t *testing.T) {
	var broken brokenSettings
	w := newWorld(t, func(d *Deps, w *world) {
		broken.Settings = w.svc
		d.Settings = &broken
	})
	if got := w.ad.Providers(t.Context()); got != nil {
		t.Fatal(got)
	}
	if rec := w.serve(http.MethodGet, metadataPrefix+"corp", "", ""); rec.Code != http.StatusInternalServerError {
		t.Fatal(rec.Code)
	}
	if rec := w.serve(http.MethodPost, acsPrefix+"corp", "", ""); rec.Code != http.StatusInternalServerError {
		t.Fatal(rec.Code)
	}
	if ps, err := FederatedSource(&broken, true, testOrigin)(t.Context()); !errors.Is(err, errBroken) {
		t.Fatal(ps, err)
	}
	broken.snapshot, broken.current = true, true
	w.create(w.setting("corp"))
	ps, _ := FederatedSource(&broken, true, testOrigin)(t.Context())
	p := w.provider("corp")
	broken.current = false
	if _, err := ps[0].Settings(t.Context()); !errors.Is(err, errBroken) {
		t.Fatal(err)
	}
	if rec := w.serve(http.MethodGet, metadataPrefix+"corp", "", ""); rec.Code != http.StatusInternalServerError {
		t.Fatal("metadata without a key", rec.Code)
	}
	if _, err := p.Redirect(t.Context(), "no-key"); !errors.Is(err, errBroken) {
		t.Fatal(err)
	}
	broken.key = true
	w.trust("corp", false)
	a, _ := w.signIn("corp", user())
	broken.key = false
	if code := w.post("corp", a).Code; code != http.StatusUnauthorized {
		t.Fatal(code)
	}
	if got, _ := w.last(); !errors.Is(got.err, errBroken) || errorClass(got.err) != "unclassified" {
		t.Fatal(got.err)
	}
	broken.snapshot = false
	if _, err := p.Redirect(t.Context(), "no-snapshot"); !errors.Is(err, errBroken) {
		t.Fatal(err)
	}
}

// TestUnitSAMLLoginNameIDAttribute: name_id_attribute names the user, even
// for a transient NameID, and its value is the subject; without a value the
// NameID is used. A certificate stored as base64 DER verifies as a PEM one
// does. The provider's label is the setting name, and the adapter serves
// exactly the ACS and metadata routes.
func TestUnitSAMLLoginNameIDAttribute(t *testing.T) {
	w := newWorld(t)
	ch := w.setting("corp")
	ch.NameIDAttribute = ptr("uid")
	ch.SyncGroups = ptr(false)
	block, _ := pemDecode(w.idp.Primary.Certificate())
	ch.Certificate = ptr(base64.StdEncoding.EncodeToString(block))
	w.create(ch)
	w.trust("corp", false)
	id := user()
	id.Format = "urn:oasis:names:tc:SAML:2.0:nameid-format:transient"
	id.Attributes["uid"] = []string{"bob"}
	a, state := w.signIn("corp", id)
	got := signedIn(t, w, w.post("corp", a).Code, state)
	if got.Username != "bob" || got.Subject != "attribute:uid:bob" || got.GroupsRead || got.Groups != nil {
		t.Fatalf("%+v", got)
	}
	b, state := w.signIn("corp", user())
	if got := signedIn(t, w, w.post("corp", b).Code, state); got.Username != "alice" {
		t.Fatalf("%+v", got)
	}
	if p := w.provider("corp"); p.Label() != "corp" {
		t.Fatal(p.Label())
	}
	want := []login.Route{
		{Method: http.MethodPost, Path: ACSPattern},
		{Method: http.MethodPost, Path: LegacyACSPattern},
		{Method: http.MethodGet, Path: MetadataPattern},
	}
	if got := w.ad.Callbacks(); !slices.Equal(got, want) {
		t.Fatal(got)
	}
	if New(Deps{}).log() == nil {
		t.Fatal("no default logger")
	}
}

// TestUnitSAMLLoginLegacyACS: 7.x's legacy ACS answers 307 to the ACS of
// the setting the RelayState's sign-in went through, leaving the request
// record for it, so the browser's repeated POST signs in. A state with no
// record goes to the SP-initiated sign-in; a body that is not a Response,
// or is too large, is refused as at the ACS.
func TestUnitSAMLLoginLegacyACS(t *testing.T) {
	w := newWorld(t)
	w.create(w.setting("corp"))
	w.create(w.setting("other"))
	w.trust("corp", false)
	a, state := w.signIn("corp", user())
	form := a.Form().Encode()
	rec := w.serve(http.MethodPost, LegacyACSPattern, "application/x-www-form-urlencoded", form)
	if rec.Code != http.StatusTemporaryRedirect || rec.Header().Get("Location") != testOrigin+acsPrefix+"corp" {
		t.Fatal("legacy ACS", rec.Code, rec.Header())
	}
	if _, n := w.last(); n != 0 {
		t.Fatal("the legacy ACS completed a sign-in itself")
	}
	if rec := w.serve(http.MethodHead, LegacyACSPattern, "", ""); rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != http.MethodPost {
		t.Fatal("HEAD", rec.Code, rec.Header())
	}
	signedIn(t, w, w.post("corp", a).Code, state)

	unknown := url.Values{"SAMLResponse": {a.Form().Get("SAMLResponse")}, "RelayState": {"never-issued"}}
	if rec := w.serve(http.MethodPost, LegacyACSPattern, "application/x-www-form-urlencoded", unknown.Encode()); rec.Code != http.StatusSeeOther ||
		rec.Header().Get("Location") != testOrigin+nativePage {
		t.Fatal("unsolicited", rec.Code, rec.Header())
	}
	for _, tc := range []struct {
		name, body string
		want       int
	}{
		{"no Response", "RelayState=" + state, http.StatusBadRequest},
		{"not a form", "%zz", http.StatusBadRequest},
		{"too large", "SAMLResponse=" + strings.Repeat("a", MaxResponse+1), http.StatusRequestEntityTooLarge},
	} {
		if rec := w.serve(http.MethodPost, LegacyACSPattern, "application/x-www-form-urlencoded", tc.body); rec.Code != tc.want {
			t.Errorf("%s: %d, want %d", tc.name, rec.Code, tc.want)
		}
	}
}

// TestUnitSAMLLoginAutoRedirect: each provider asks the approval page to
// auto-redirect exactly when its setting's auto_redirect is on.
func TestUnitSAMLLoginAutoRedirect(t *testing.T) {
	w := newWorld(t)
	on := w.setting("on")
	on.AutoRedirect = ptr(true)
	w.create(on)
	w.create(w.setting("off"))
	for name, want := range map[string]bool{"on": true, "off": false} {
		a, ok := w.provider(name).(login.AutoRedirector)
		if !ok || a.AutoRedirect(t.Context()) != want {
			t.Errorf("%s: auto-redirect %v, want %v", name, ok && a.AutoRedirect(t.Context()), want)
		}
	}
}
