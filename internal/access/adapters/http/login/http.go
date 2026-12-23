package login

import (
	"encoding/json"
	"errors"
	"html/template"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
)

const (
	npmLoginBodyLimit  = 4096
	loginFormBodyLimit = 8192
	pagePath           = "/ui/native-login"
	authorizePath      = "/ui/terraform/oauth2/authorize"
	tokenPath          = "/artifactory/api/oauth2/token"
	cookieName         = "aw_native_session"
	// completePath is where an IdP callback sends the browser to finish an
	// external sign-in [I]. It sits under pagePath, so the approval cookie's
	// path covers it.
	completePath = pagePath + "/sso/complete"
	// stateCookieName binds an external sign-in to the browser that started
	// it. It is Lax, not Strict: the SAML HTTP-POST binding and OAuth return
	// through a cross-site navigation, and the completion GET that follows
	// one must still carry it. It guards only that one-use binding.
	stateCookieName = "aw_sso_state"
	stateCookiePath = "/ui/"
	// sessionCookieName is the browser SSO session (research 44, XR-11):
	// Strict, so no cross-site navigation signs a browser in through it.
	sessionCookieName = "aw_sso_session"
	// defaultSessionLifetime must match config.DefaultNativeLoginSessionLifetime;
	// it applies only to a Handler built without one.
	defaultSessionLifetime = 8 * time.Hour
)

// Handler serves only the optional native-client approval surface. Origin is
// validated operator configuration; no request header is used to build URLs.
type Handler struct {
	Service accessapi.NativeLogin
	Origin  string
	// Providers lists the external sign-in providers per request; nil offers
	// none. Adapters serve the providers' callbacks.
	Providers Source
	Adapters  []Adapter
	// SessionLifetime is the aw_sso_session cookie's Max-Age, the session's
	// absolute lifetime; zero means the default.
	SessionLifetime time.Duration
	// MFA is the enrolment page served at /ui/mfa beside the approval page;
	// nil serves none.
	MFA accessapi.MFAPage
}

// Enabled rejects an incomplete embedding as well as unsafe canonical origins
// and adapters CheckAdapters refuses.
func (h Handler) Enabled() bool {
	return h.Service != nil && accessapi.ValidNativeOrigin(h.Origin) && CheckAdapters(h.Adapters) == nil
}

// Public reports only the exact enabled bootstrap routes. In particular it
// does not exempt a repository's ordinary reads, writes or legacy login.
func (h Handler) Public(r *http.Request) bool {
	if !h.Enabled() {
		return false
	}
	p := r.URL.Path
	if p == pagePath || p == mfaPath && h.MFA != nil {
		return r.Method == http.MethodGet || r.Method == http.MethodPost
	}
	if p == completePath {
		return r.Method == http.MethodGet
	}
	for _, a := range h.Adapters {
		for _, rt := range a.Callbacks() {
			if r.Method == rt.Method && matchPattern(rt.Path, p) {
				return true
			}
		}
	}
	if p == authorizePath {
		return r.Method == http.MethodGet
	}
	if p == tokenPath {
		return r.Method == http.MethodPost
	}
	_, start, done := npmPath(p)
	return start && r.Method == http.MethodPost || done && r.Method == http.MethodGet
}

// Mount adds routes only when enabled, preserving the existing disabled npm
// routing and Terraform pasted-token fallback.
func (h Handler) Mount(r chi.Router) {
	if !h.Enabled() {
		return
	}
	r.Get(pagePath, h.page)
	r.Post(pagePath, h.form)
	if h.MFA != nil {
		r.Get(mfaPath, h.mfaPage)
		r.Post(mfaPath, h.mfaForm)
	}
	r.Get(completePath, h.finish)
	for _, a := range h.Adapters {
		if e, ok := a.(Ender); ok {
			e.MountEnding(r, h.complete, h.Service.EndProviderSessions)
			continue
		}
		a.Mount(r, h.complete)
	}
	r.Get(authorizePath, h.authorize)
	r.Post(tokenPath, h.exchange)
	r.Post("/artifactory/api/npm/{repoKey}/-/v1/login", h.start)
	r.Get("/artifactory/api/npm/{repoKey}/-/v1/done", h.poll)
}

func npmPath(path string) (string, bool, bool) {
	rest, ok := strings.CutPrefix(path, "/artifactory/api/npm/")
	if !ok {
		return "", false, false
	}
	key, tail, ok := strings.Cut(rest, "/")
	if !ok || key == "" {
		return "", false, false
	}
	return key, tail == "-/v1/login", tail == "-/v1/done"
}

// secureHeaders sets the page's headers. formAction adds sources to the CSP
// form-action list: browsers apply it to the redirects that follow a form
// submission, so a page whose form leads to an IdP or its logout URL must
// list that origin. Callers pass only validOrigin values.
func secureHeaders(w http.ResponseWriter, formAction ...string) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	w.Header().Set("Referrer-Policy", "no-referrer")
	extra := ""
	for _, o := range formAction {
		extra += " " + o
	}
	w.Header().
		Set("Content-Security-Policy", "default-src 'none'; form-action 'self' http://localhost:10000 http://localhost:10001 http://localhost:10002 http://localhost:10003 http://localhost:10004 http://localhost:10005 http://localhost:10006 http://localhost:10007 http://localhost:10008 http://localhost:10009 http://localhost:10010"+extra+"; frame-ancestors 'none'; base-uri 'none'")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cross-Origin-Opener-Policy", "same-origin")
}

func answer(w http.ResponseWriter, status int, v any) {
	secureHeaders(w)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func failed(w http.ResponseWriter, err error) {
	if errors.Is(err, accessapi.ErrNativeTransient) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(transientPage))
		return
	}
	if errors.Is(err, accessapi.ErrNativeMFAEnroll) {
		// Research 44, XR-23: an ENROLL user is sent to enrol first. The
		// approval stays; it expires on its own.
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(enrolPage))
		return
	}
	status := http.StatusBadRequest
	if errors.Is(err, accessapi.ErrNativeCapacity) {
		status = http.StatusTooManyRequests
	}
	answer(w, status, map[string]string{"error": "approval_unavailable"})
}

func (h Handler) start(w http.ResponseWriter, r *http.Request) {
	// npm sends an empty JSON object. Bound and validate it rather than retaining
	// arbitrary fields in an unauthenticated session.
	var body map[string]json.RawMessage
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, npmLoginBodyLimit))
	if err := dec.Decode(&body); err != nil || body == nil || len(body) != 0 {
		failed(w, accessapi.ErrNativeLogin)
		return
	}
	if err := dec.Decode(new(any)); !errors.Is(err, io.EOF) {
		failed(w, accessapi.ErrNativeLogin)
		return
	}
	key := chi.URLParam(r, "repoKey")
	s, err := h.Service.Start(r.Context(), accessapi.NativeRequest{Kind: "npm", Repository: key})
	if err != nil {
		failed(w, err)
		return
	}
	answer(
		w,
		http.StatusOK,
		map[string]string{
			"loginUrl": h.Origin + pagePath + "?request=" + url.QueryEscape(s.Browser),
			"doneUrl":  h.Origin + "/artifactory/api/npm/" + url.PathEscape(key) + "/-/v1/done?sessionId=" + url.QueryEscape(s.Poll),
		},
	)
}

func (h Handler) poll(w http.ResponseWriter, r *http.Request) {
	t, err := h.Service.Poll(r.Context(), r.URL.Query().Get("sessionId"), chi.URLParam(r, "repoKey"))
	if errors.Is(err, accessapi.ErrNativePending) {
		w.Header().Set("Retry-After", "5")
		answer(w, http.StatusAccepted, map[string]string{})
		return
	}
	if err != nil {
		failed(w, err)
		return
	}
	answer(w, http.StatusOK, map[string]string{"token": t.AccessToken})
}

func (h Handler) authorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if q.Get("response_type") != "code" {
		failed(w, accessapi.ErrNativeLogin)
		return
	}
	s, err := h.Service.Start(
		r.Context(),
		accessapi.NativeRequest{
			Kind:            "terraform",
			ClientID:        q.Get("client_id"),
			RedirectURI:     q.Get("redirect_uri"),
			State:           q.Get("state"),
			Challenge:       q.Get("code_challenge"),
			ChallengeMethod: q.Get("code_challenge_method"),
		},
	)
	if err != nil {
		failed(w, err)
		return
	}
	secureHeaders(w)
	http.Redirect(w, r, h.Origin+pagePath+"?request="+url.QueryEscape(s.Browser), http.StatusSeeOther)
}

func (h Handler) exchange(w http.ResponseWriter, r *http.Request) {
	secureHeaders(w)
	r.Body = http.MaxBytesReader(w, r.Body, loginFormBodyLimit)
	if r.Header.Get("Content-Type") != "application/x-www-form-urlencoded" || r.ParseForm() != nil || r.PostForm.Get("grant_type") != "authorization_code" ||
		r.PostForm.Has("client_secret") {
		answer(w, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
		return
	}
	t, err := h.Service.Exchange(
		r.Context(),
		accessapi.NativeExchange{
			Code:        r.PostForm.Get("code"),
			ClientID:    r.PostForm.Get("client_id"),
			RedirectURI: r.PostForm.Get("redirect_uri"),
			Verifier:    r.PostForm.Get("code_verifier"),
		},
	)
	if err != nil {
		answer(w, http.StatusBadRequest, map[string]string{"error": "invalid_grant"})
		return
	}
	answer(w, http.StatusOK, map[string]any{"access_token": t.AccessToken, "token_type": "Bearer", "expires_in": t.ExpiresIn})
}

func readCookie(r *http.Request, name string) string {
	c, err := r.Cookie(name)
	if err != nil {
		return ""
	}
	return c.Value
}

func browserCookie(r *http.Request) string { return readCookie(r, cookieName) }

func (h Handler) setCookie(w http.ResponseWriter, value string) {
	h.cookie(w, cookieName, value, pagePath, http.SameSiteStrictMode, 300)
}

func (h Handler) cookie(w http.ResponseWriter, name, value, path string, site http.SameSite, maxAge int) {
	if value == "" {
		maxAge = -1
	}
	http.SetCookie(
		w,
		&http.Cookie{ //nolint:gosec // G124: Enabled permits HTTP only on loopback; all HTTPS origins set Secure.
			Name:     name,
			Value:    value,
			Path:     path,
			HttpOnly: true,
			Secure:   strings.HasPrefix(h.Origin, "https://"),
			SameSite: site,
			MaxAge:   maxAge,
		},
	)
}

func (h Handler) sessionLifetime() time.Duration {
	if h.SessionLifetime > 0 {
		return h.SessionLifetime
	}
	return defaultSessionLifetime
}

func (h Handler) page(w http.ResponseWriter, r *http.Request) {
	secureHeaders(w)
	p, err := h.Service.Open(r.Context(), r.URL.Query().Get("request"), browserCookie(r), readCookie(r, sessionCookieName))
	if err != nil {
		failed(w, err)
		return
	}
	if pr, ok := h.autoRedirect(r, p); ok {
		h.setCookie(w, p.Session)
		h.begin(w, r, pr, p.Browser, p.Session, p.CSRF)
		return
	}
	h.render(w, r, p)
}

// autoRedirect is the provider a sign-in page goes straight to: the only
// usable one, when it asks to (AutoRedirector). A page with a user, an
// approved page, or one with any other choice is rendered.
func (h Handler) autoRedirect(r *http.Request, p accessapi.NativePage) (Provider, bool) {
	if p.Approved || p.User != "" {
		return nil, false
	}
	ps := usable(r.Context(), h.Providers)
	if len(ps) != 1 {
		return nil, false
	}
	a, ok := ps[0].(AutoRedirector)
	return ps[0], ok && a.AutoRedirect(r.Context())
}

// view is the approval template's data: the page and its provider labels.
type view struct {
	accessapi.NativePage
	ProviderLabel string
}

// render serves the approval page. A page that offers providers lists their
// origins in form-action, for the redirect after action=sso; an SSO-bound
// page lists its provider's, for the redirect to its logout URL. Every other
// page keeps the password page's exact policy.
func (h Handler) render(w http.ResponseWriter, r *http.Request, p accessapi.NativePage) {
	v := view{NativePage: p}
	var allowed []string
	if !p.Approved {
		for _, pr := range usable(r.Context(), h.Providers) {
			switch {
			case p.User == "" && !p.MFARequired:
				v.Providers = append(v.Providers, accessapi.SignInOption{Provider: pr.Ref(), Label: pr.Label()})
				for _, o := range origins(r.Context(), pr) {
					if !slices.Contains(allowed, o) {
						allowed = append(allowed, o)
					}
				}
			case pr.Ref() == p.Provider:
				v.ProviderLabel = pr.Label()
				allowed = origins(r.Context(), pr)
			}
		}
	}
	secureHeaders(w, allowed...)
	h.setCookie(w, p.Session)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = approvalTemplate.Execute(w, v)
}

// parseProvider reads the provider form value, kind and name joined by a colon.
func parseProvider(v string) (accessapi.ExternalProvider, bool) {
	kind, name, ok := strings.Cut(v, ":")
	return accessapi.ExternalProvider{Kind: kind, Name: name}, ok && kind != "" && name != ""
}

// sso sends the browser to the chosen provider with a fresh single-use state.
func (h Handler) sso(w http.ResponseWriter, r *http.Request, b, c, csrf string) {
	ref, ok := parseProvider(r.PostForm.Get("provider"))
	if !ok {
		failed(w, accessapi.ErrNativeLogin)
		return
	}
	p, ok := find(r.Context(), h.Providers, ref)
	if !ok {
		failed(w, accessapi.ErrNativeLogin)
		return
	}
	h.begin(w, r, p, b, c, csrf)
}

// begin starts a sign-in through p for the approval b, under the browser
// cookie c and the page's csrf, and sends the browser to it.
func (h Handler) begin(w http.ResponseWriter, r *http.Request, p Provider, b, c, csrf string) {
	ref := p.Ref()
	state, stateCookie, err := h.Service.BeginSSO(b, c, csrf, ref)
	if err != nil {
		failed(w, err)
		return
	}
	target, err := p.Redirect(r.Context(), state)
	if err != nil || !within(target, origins(r.Context(), p)) {
		h.Service.CancelSSO(state)
		failed(w, accessapi.ErrNativeLogin)
		return
	}
	h.cookie(w, stateCookieName, stateCookie, stateCookiePath, http.SameSiteLaxMode, int(5*time.Minute/time.Second))
	http.Redirect(w, r, target, http.StatusSeeOther) //nolint:gosec // G710: within checked target against the provider's declared origins above.
}

// complete is the adapters' Complete: it publishes the verified assertion and
// sends the browser on to the completion page, on this server's origin only.
func (h Handler) complete(w http.ResponseWriter, r *http.Request, c Completion, err error) {
	secureHeaders(w)
	if err != nil {
		// The provider refused the answer (research 44, XR-10): one page with
		// no detail of the cause. The state is spent.
		h.Service.CancelSSO(c.State)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(providerFailedPage))
		return
	}
	completion, err := h.Service.CompleteSSO(r.Context(), c.State, c.Assertion, c.ProviderState)
	if err != nil {
		failed(w, err)
		return
	}
	http.Redirect(w, r, h.Origin+completePath+"?c="+url.QueryEscape(completion), http.StatusSeeOther)
}

// finish serves the completion page. It renders consent directly rather than
// redirecting: a redirect chain that began cross-site stays cross-site, so a
// Strict cookie set here would not be sent on a redirect that followed.
func (h Handler) finish(w http.ResponseWriter, r *http.Request) {
	secureHeaders(w)
	p, err := h.Service.FinishSSO(r.Context(), r.URL.Query().Get("c"), readCookie(r, stateCookieName))
	h.cookie(w, stateCookieName, "", stateCookiePath, http.SameSiteLaxMode, -1)
	if err != nil {
		failed(w, err)
		return
	}
	h.cookie(w, sessionCookieName, p.SSOCookie, pagePath, http.SameSiteStrictMode, int(h.sessionLifetime()/time.Second))
	h.render(w, r, p)
}

func (h Handler) form(w http.ResponseWriter, r *http.Request) {
	secureHeaders(w)
	// CSRF protects capability binding; exact Origin additionally prevents
	// cross-origin login and consent submissions, including login CSRF.
	if r.Header.Get("Origin") != h.Origin {
		failed(w, accessapi.ErrNativeLogin)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, loginFormBodyLimit)
	if r.ParseForm() != nil {
		failed(w, accessapi.ErrNativeLogin)
		return
	}
	b, c, csrf := r.URL.Query().Get("request"), browserCookie(r), r.PostForm.Get("csrf")
	switch r.PostForm.Get("action") {
	case "login":
		p, err := h.Service.Login(r.Context(), b, c, csrf, r.PostForm.Get("username"), r.PostForm.Get("password"))
		if err != nil {
			failed(w, err)
			return
		}
		h.render(w, r, p)
	case "mfa":
		p, err := h.Service.VerifyMFA(r.Context(), b, c, csrf, r.PostForm.Get("code"))
		if err != nil {
			failed(w, err)
			return
		}
		h.render(w, r, p)
	case "sso":
		h.sso(w, r, b, c, csrf)
	case "approve", "deny":
		redirect, err := h.Service.Consent(r.Context(), b, c, csrf, r.PostForm.Get("action") == "approve")
		if err != nil {
			failed(w, err)
			return
		}
		if redirect != "" {
			http.Redirect(w, r, redirect, http.StatusSeeOther) //nolint:gosec // G710: access binds this to its exact validated localhost callback; code/state are query-escaped.
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte("<!doctype html><title>Approval complete</title><p>Return to your client. If you denied access, cancel the waiting login.</p>"))
	case "logout":
		logout, ended, err := h.Service.EndSession(r.Context(), b, c, csrf, readCookie(r, sessionCookieName))
		if err != nil {
			failed(w, err)
			return
		}
		h.setCookie(w, "")
		// A password-bound sign-out leaves an unrelated SSO session alone.
		if ended {
			h.cookie(w, sessionCookieName, "", pagePath, http.SameSiteStrictMode, -1)
		}
		if logout != "" {
			http.Redirect(w, r, logout, http.StatusSeeOther) //nolint:gosec // G710: Registered returns only a URL inside the provider's declared origins.
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte("<!doctype html><title>Signed out</title><p>This approval was cancelled.</p>"))
	default:
		failed(w, accessapi.ErrNativeLogin)
	}
}

const (
	transientPage      = `<!doctype html><title>Approval unavailable</title><p>Your account is not stored in artifactweave, so it cannot approve a client sign-in; ask an administrator to create it.</p>`
	providerFailedPage = `<!doctype html><title>Sign-in failed</title><p>Sign-in through the identity provider failed. Return to your client and start the login again.</p>`
	enrolPage          = `<!doctype html><title>Enrol in multi-factor authentication</title><p>Your account must enrol in multi-factor authentication before it can approve a client sign-in. <a href="/ui/mfa">Enrol now</a>, then return to your client and start the login again.</p>`
)

var approvalTemplate = template.Must(
	template.New("approval").
		Parse(`<!doctype html><html lang="en"><meta charset="utf-8"><meta name="viewport" content="width=device-width"><title>Approve native login</title><h1>Approve native login</h1><p>Client: {{.Client}}{{if .Repository}}. Repository: {{.Repository}}{{end}}</p>{{if .Approved}}<p>Approval granted. Return to your client.</p>{{else}}<form method="post" action="/ui/native-login?request={{.Browser}}"><input type="hidden" name="csrf" value="{{.CSRF}}">{{if .User}}<p>Signed in as {{.User}}{{if .ProviderLabel}} via {{.ProviderLabel}}{{end}}. Approve a client access token with your current permissions?</p><button name="action" value="approve">Approve</button><button name="action" value="deny">Deny</button><button name="action" value="logout">Sign out and cancel</button>{{else if .MFARequired}}<label>Code from your authenticator app <input name="code" inputmode="numeric" autocomplete="one-time-code" required maxlength="10"></label><button name="action" value="mfa">Verify</button><button name="action" value="logout">Sign out and cancel</button>{{else}}<label>Username <input name="username" autocomplete="username" required maxlength="255"></label><label>Password <input name="password" type="password" autocomplete="current-password" required maxlength="4096"></label><button name="action" value="login">Sign in</button>{{end}}</form>{{if not (or .User .MFARequired)}}{{range .Providers}}<form method="post" action="/ui/native-login?request={{$.Browser}}"><input type="hidden" name="csrf" value="{{$.CSRF}}"><input type="hidden" name="action" value="sso"><button name="provider" value="{{.Provider.Kind}}:{{.Provider.Name}}">Sign in with {{.Label}}</button></form>{{end}}{{end}}{{end}}</html>`),
)
