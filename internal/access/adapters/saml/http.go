package saml

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/beevik/etree"
	crewsaml "github.com/crewjam/saml"
	"github.com/crewjam/saml/x/samlsp"
	"github.com/go-chi/chi/v5"

	"github.com/weaveplatform/artifactweave/internal/access/adapters/http/login"
	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	samlsettings "github.com/weaveplatform/artifactweave/internal/access/core/saml"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

// baseURLPlaceholder is the 7.x logout_url prefix that stands for this
// server's own base URL; here it is native_login.origin.
const baseURLPlaceholder = "{baseUrl}"

var (
	_ login.Source         = (*Service)(nil).Providers
	_ login.Adapter        = (*Service)(nil)
	_ login.Provider       = provider{}
	_ login.AutoRedirector = provider{}
)

// Providers is the login.Source of every SAML setting in a fresh snapshot,
// one provider per setting, built per call (ruling R15). A snapshot that
// cannot be read lists none.
func (s *Service) Providers(ctx context.Context) []login.Provider {
	snap, err := s.d.Settings.Snapshot(ctx)
	if err != nil {
		s.log().WarnContext(ctx, "saml: settings unreadable; no SAML sign-in offered", "error", err.Error())
		return nil
	}
	s.forget(snap)
	native := nativeOn(s.d.NativeLogin, s.d.Origin)
	out := make([]login.Provider, 0, len(snap.Settings))
	for _, st := range snap.Settings {
		out = append(out, provider{s: s, st: st, snap: snap, native: native})
	}
	return out
}

// provider is one setting as the approval page offers it, under the
// snapshot it was listed from.
type provider struct {
	s      *Service
	st     samlsettings.Setting
	snap   samlsettings.Snapshot
	native bool
}

func (p provider) Ref() accessapi.ExternalProvider {
	return accessapi.ExternalProvider{Kind: accessapi.ExternalSAML, Name: p.st.Name}
}

func (p provider) Label() string { return p.st.Name }

func (p provider) Available(context.Context) bool { return enabled(p.st, p.snap, p.native) }

// AutoRedirect is auto_redirect: the approval page goes straight to this
// setting's IdP when it is the only provider offered (owner decision 31).
func (p provider) AutoRedirect(context.Context) bool { return p.st.AutoRedirect }

// Origins are login_url's origin and an absolute logout_url's. A {baseUrl}
// logout URL is on this server's own origin, which form-action's 'self'
// already admits.
func (p provider) Origins(context.Context) []string {
	out := []string{}
	// A {baseUrl} logout URL is this server's own page. Its origin is listed
	// too: ID-03's Registered.LogoutURL redirects only inside Origins, so
	// without it the sign-out would silently stay on the approval page.
	// form-action already holds 'self', so the listing widens nothing.
	for _, raw := range []string{p.st.LoginURL, logoutURL(p.st.LogoutURL, p.s.d.Origin)} {
		if o := originOf(raw); o != "" && !contains(out, o) {
			out = append(out, o)
		}
	}
	return out
}

func contains(xs []string, x string) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}

// originOf is raw's scheme://host[:port], or "" for a URL that is not
// absolute http(s).
func originOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

// Redirect builds the signed AuthnRequest for the HTTP-Redirect binding,
// with state as its RelayState, and records its ID, the expected issuer and
// the provider revision under the state's digest for the ACS. The SP key is
// generated first, if this is its first need, without changing the
// revision.
func (p provider) Redirect(ctx context.Context, state string) (string, error) {
	st, snap, err := p.s.setting(ctx, p.st.Name)
	if err != nil {
		return "", err
	}
	key, err := p.s.d.Settings.SPKey(ctx)
	if err != nil {
		return "", fmt.Errorf("saml: SP key: %w", err)
	}
	cfg, err := p.s.config(st, snap, key)
	if err != nil {
		return "", err
	}
	msg, err := cfg.AuthnRequest(ctx, state, samlsp.WithBinding(crewsaml.HTTPRedirectBinding))
	if err != nil {
		return "", fmt.Errorf("saml: AuthnRequest for %s: %w", st.Name, err)
	}
	target := msg.RedirectURL()
	if target == nil {
		return "", fmt.Errorf("saml: AuthnRequest for %s has no redirect URL: %w", st.Name, errSetting)
	}
	p.s.remember(state, record{
		name: st.Name, requestID: msg.ID, issuer: msg.IdentityProvider(), revision: revisionOf(st, snap),
		expires: p.s.now().Add(recordLifetime),
	})
	return target.String(), nil
}

// LogoutURL is logout_url with a leading {baseUrl} replaced by the origin, a
// plain redirect: no LogoutRequest is sent (Q-SLO; research 44, XR-12).
func (p provider) LogoutURL(context.Context) string {
	return logoutURL(p.st.LogoutURL, p.s.d.Origin)
}

func logoutURL(raw, origin string) string {
	if rest, ok := strings.CutPrefix(raw, baseURLPlaceholder); ok {
		return origin + rest
	}
	return raw
}

// Callbacks are the ACS, 7.x's legacy ACS and the metadata route, all
// public: the IdP's cross-site POST carries no credential, and an IdP
// administrator fetches the metadata without one.
func (s *Service) Callbacks() []login.Route {
	return []login.Route{
		{Method: http.MethodPost, Path: ACSPattern},
		{Method: http.MethodPost, Path: LegacyACSPattern},
		{Method: http.MethodGet, Path: MetadataPattern},
	}
}

// Mount registers the callbacks once per router; tests build many routers
// in one process, and chi panics on a pattern registered twice.
func (s *Service) Mount(r chi.Router, complete login.Complete) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.mounted[r] {
		return
	}
	s.mounted[r] = true
	r.Post(ACSPattern, func(w http.ResponseWriter, r *http.Request) { s.acs(w, r, complete) })
	r.Post(LegacyACSPattern, s.legacyACS)
	// Under /artifactory, a method chi finds no route for falls through to
	// the repository handlers, which answer 404; 7.x's @POST resource
	// answers a HEAD 405, so this one does too. HEAD is no declared
	// callback, so authentication still runs first.
	r.Head(LegacyACSPattern, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Allow", http.MethodPost)
		w.WriteHeader(http.StatusMethodNotAllowed)
	})
	r.Get(MetadataPattern, s.metadata)
}

// metadata serves the setting's SP metadata: the entity ID, the ACS, the
// signing certificate, and the encryption certificate only for a setting
// with use_encrypted_assertion. It may generate the SP key, once.
func (s *Service) metadata(w http.ResponseWriter, r *http.Request) {
	st, snap, err := s.setting(r.Context(), chi.URLParam(r, "name"))
	if err != nil {
		s.notFound(w, r, err)
		return
	}
	key, err := s.d.Settings.SPKey(r.Context())
	if err != nil {
		s.log().ErrorContext(r.Context(), "saml: SP key unavailable", "setting", st.Name, "error", err.Error())
		refuse(w, http.StatusInternalServerError, "the SAML service provider is unavailable")
		return
	}
	cfg, err := s.config(st, snap, key)
	if err != nil {
		s.log().ErrorContext(r.Context(), "saml: setting unusable", "setting", st.Name, "error", fmt.Sprintf("%T", err))
		refuse(w, http.StatusInternalServerError, "the SAML service provider is unavailable")
		return
	}
	// Without validUntil the document carries cacheDuration instead
	// (saml-metadata-2.0-os §2.3.1): it is then the same for every request,
	// so a HEAD's length is the GET's, and an IdP that imported it does not
	// see it expire while the key it names is still in use.
	body, err := cfg.MetadataXML(r.Context(), func(sp *crewsaml.ServiceProvider) { sp.MetadataOmitValidUntil = true })
	if err != nil {
		s.log().ErrorContext(r.Context(), "saml: metadata unavailable", "setting", st.Name, "error", fmt.Sprintf("%T", err))
		refuse(w, http.StatusInternalServerError, "the SAML service provider is unavailable")
		return
	}
	w.Header().Set("Content-Type", "application/samlmetadata+xml")
	_, _ = w.Write(body) //nolint:gosec // our own metadata, served as application/samlmetadata+xml
}

func (s *Service) notFound(w http.ResponseWriter, r *http.Request, err error) {
	if !errors.Is(err, errSetting) {
		s.log().ErrorContext(r.Context(), "saml: settings unreadable", "error", err.Error())
		refuse(w, http.StatusInternalServerError, "the SAML settings are unavailable")
		return
	}
	refuse(w, http.StatusNotFound, "no enabled SAML setting has that name")
}

// refuse answers in the Artifactory error envelope every /ui/ route uses.
func refuse(w http.ResponseWriter, status int, message string) {
	apierror.Write(w, apierror.ProfileArtifactory, apierror.New(status, message))
}

// Errors of the ACS that end at the provider-failure page.
var (
	errPlaintext  = errors.New("saml: the setting requires an encrypted assertion")
	errRevision   = errors.New("saml: the setting changed since the sign-in started")
	errOtherACS   = errors.New("saml: the Response came to another setting's ACS")
	errSubject    = errors.New("saml: the assertion names no stable username")
	errBadRequest = errors.New("saml: the request is not a SAML Response")
)

// acs is the assertion consumer service. It reads at most MaxResponse
// bytes, consumes the request record by RelayState before it verifies
// anything, sends an unsolicited Response to the SP-initiated sign-in
// (Q-UNSOLICITED), and verifies a solicited one with its request ID and
// expected issuer, outside any transaction, before complete is called
// exactly once.
func (s *Service) acs(w http.ResponseWriter, r *http.Request, complete login.Complete) {
	ctx := r.Context()
	name := chi.URLParam(r, "name")
	st, snap, err := s.setting(ctx, name)
	if err != nil {
		s.notFound(w, r, err)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, MaxResponse)
	if err := r.ParseForm(); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			refuse(w, http.StatusRequestEntityTooLarge, "the SAML Response is too large")
			return
		}
		refuse(w, http.StatusBadRequest, "the request is not a SAML Response")
		return
	}
	if r.PostForm.Get("SAMLResponse") == "" {
		refuse(w, http.StatusBadRequest, "the request is not a SAML Response")
		return
	}
	// Read only to tell a SAML message from garbage: an unverified issuer
	// chooses nothing here.
	if _, err := samlsp.PeekUnverifiedIssuer(r); err != nil {
		refuse(w, http.StatusBadRequest, "the request is not a SAML Response")
		return
	}
	relay := r.PostForm.Get("RelayState")
	rec, ok := s.take(relay)
	if !ok {
		// IdP-initiated, or a state this process never issued or already
		// consumed: the approval page, which without a request tells the
		// user to start from their client (ruling R8).
		s.log().InfoContext(ctx, "saml: unsolicited Response sent to SP-initiated sign-in", "setting", st.Name)
		http.Redirect(w, r, s.d.Origin+nativePage, http.StatusSeeOther)
		return
	}
	fail := func(err error) {
		s.log().InfoContext(ctx, "saml: Response refused", "setting", st.Name, "error", errorClass(err))
		complete(w, r, login.Completion{State: relay}, err)
	}
	switch {
	case rec.name != st.Name:
		fail(errOtherACS)
		return
	case rec.revision != revisionOf(st, snap):
		fail(errRevision)
		return
	}
	if st.UseEncryptedAssertion {
		if err := refusePlaintext(r.PostForm.Get("SAMLResponse")); err != nil {
			fail(err)
			return
		}
	}
	key, err := s.d.Settings.SPKey(ctx)
	if err != nil {
		fail(err)
		return
	}
	cfg, err := s.config(st, snap, key)
	if err != nil {
		fail(err)
		return
	}
	a, err := cfg.ParseResponse(ctx, r, samlsp.WithRequestID(rec.requestID), samlsp.WithExpectedIssuer(rec.issuer))
	if err != nil {
		fail(err)
		return
	}
	asserted, err := identity(st, a, rec.revision)
	if err != nil {
		fail(err)
		return
	}
	s.ldapGroups(ctx, st, &asserted)
	complete(w, r, login.Completion{State: relay, Assertion: asserted}, nil)
}

// legacyACS answers 7.x's legacy ACS with 307 to the ACS of the setting
// whose sign-in the RelayState names, as 7.x's
// SamlLoginLogoutResource.loginResponse redirects (XR-15); a 307 has the
// browser post the same form again. Only the request record, which this
// process made at Redirect, chooses the setting: nothing in the unverified
// Response does. A state with no record is the unsolicited case, sent to
// the SP-initiated sign-in as the ACS sends it.
func (s *Service) legacyACS(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, MaxResponse)
	if err := r.ParseForm(); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			refuse(w, http.StatusRequestEntityTooLarge, "the SAML Response is too large")
			return
		}
		refuse(w, http.StatusBadRequest, "the request is not a SAML Response")
		return
	}
	if r.PostForm.Get("SAMLResponse") == "" {
		refuse(w, http.StatusBadRequest, "the request is not a SAML Response")
		return
	}
	rec, ok := s.peek(r.PostForm.Get("RelayState"))
	if !ok {
		s.log().InfoContext(r.Context(), "saml: unsolicited Response at the legacy ACS sent to SP-initiated sign-in")
		http.Redirect(w, r, s.d.Origin+nativePage, http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, s.d.Origin+acsPrefix+url.PathEscape(rec.name), http.StatusTemporaryRedirect)
}

// refusePlaintext refuses a Response with an Assertion child, which a
// setting that requires encryption must not accept even when it is signed:
// the IdP was asked, through the metadata, to encrypt.
func refusePlaintext(encoded string) error {
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return fmt.Errorf("%w: %w", errBadRequest, err)
	}
	doc := etree.NewDocument()
	if err := doc.ReadFromBytes(raw); err != nil || doc.Root() == nil {
		return errBadRequest
	}
	for _, c := range doc.Root().ChildElements() {
		if c.Tag == "Assertion" {
			return errPlaintext
		}
	}
	return nil
}

// errorClass names what was wrong without the assertion's content: package
// saml's InvalidResponseError wraps a private error whose text may quote
// the Response, so only the sentinel it matches is logged.
func errorClass(err error) string {
	for _, known := range []error{
		errPlaintext, errRevision, errOtherACS, errSubject, errBadRequest,
		crewsaml.ErrAssertionReplayed, crewsaml.ErrInvalidSignature, crewsaml.ErrUntrustedCertificate,
		crewsaml.ErrCertificateNotValidNow, crewsaml.ErrExpired, crewsaml.ErrNotYetValid,
		crewsaml.ErrIssuerMismatch, crewsaml.ErrDestinationMismatch, crewsaml.ErrRequestIDMismatch,
		crewsaml.ErrAudienceMismatch, crewsaml.ErrDecryptionFailed, crewsaml.ErrMalformedMessage,
		crewsaml.ErrMissingElement, crewsaml.ErrUnsupported, samlsp.ErrUnexpectedIssuer,
	} {
		if errors.Is(err, known) {
			return known.Error()
		}
	}
	return "unclassified"
}
