package login

import (
	"errors"
	"html/template"
	"net/http"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
)

const (
	// mfaPath is the enrolment page [I]: 7.x enrols in its own UI, which
	// artifactweave does not serve, so the path is artifactweave's.
	mfaPath = "/ui/mfa"
	// mfaCookieName carries the enrolment page session. Strict and scoped to
	// the page; its Max-Age matches the session's five-minute lifetime.
	mfaCookieName = "aw_mfa_session"
	mfaCookieAge  = 300
)

// mfaPage answers GET /ui/mfa: the sign-in form. It reads no session, so a
// GET never shows a secret again and sets no cookie.
func (h Handler) mfaPage(w http.ResponseWriter, _ *http.Request) {
	h.mfaRender(w, http.StatusOK, accessapi.MFAView{})
}

func (h Handler) mfaRender(w http.ResponseWriter, status int, v accessapi.MFAView) {
	secureHeaders(w)
	if v.Session != "" {
		h.cookie(w, mfaCookieName, v.Session, mfaPath, http.SameSiteStrictMode, mfaCookieAge)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_ = mfaTemplate.Execute(w, v)
}

// mfaRefused renders a refusal as the page's single 400, with a message
// only for the refusals that tell the user what to do next; every other
// refusal reads alike, so the page tells an attacker nothing.
func (h Handler) mfaRefused(w http.ResponseWriter, err error) {
	msg := "Sign-in failed."
	switch {
	case errors.Is(err, accessapi.ErrMFAOff):
		msg = "Multi-factor authentication is not enabled."
	case errors.Is(err, accessapi.ErrMFARealm):
		msg = "Your account signs in through its identity provider, which applies its own multi-factor authentication."
	case errors.Is(err, accessapi.ErrMFAEnrolled):
		msg = "Your account is already enrolled. An administrator can reset it."
	case errors.Is(err, accessapi.ErrMFACode):
		msg = "The code is not valid. Sign in again to start over."
	case errors.Is(err, accessapi.ErrNativeCapacity):
		msg = "Too many enrolments are in progress. Try again shortly."
	}
	h.cookie(w, mfaCookieName, "", mfaPath, http.SameSiteStrictMode, -1)
	h.mfaRender(w, http.StatusBadRequest, accessapi.MFAView{Message: msg})
}

// mfaForm answers POST /ui/mfa: login, confirm and logout. Every POST needs
// the exact Origin; confirm and logout also the session's CSRF value.
func (h Handler) mfaForm(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Origin") != h.Origin {
		h.mfaRefused(w, accessapi.ErrNativeLogin)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, loginFormBodyLimit)
	if r.ParseForm() != nil {
		h.mfaRefused(w, accessapi.ErrNativeLogin)
		return
	}
	cookie, csrf := readCookie(r, mfaCookieName), r.PostForm.Get("csrf")
	switch r.PostForm.Get("action") {
	case "login":
		v, err := h.MFA.Login(r.Context(), r.PostForm.Get("username"), r.PostForm.Get("password"))
		if err != nil {
			h.mfaRefused(w, err)
			return
		}
		if v.Session == "" {
			h.cookie(w, mfaCookieName, "", mfaPath, http.SameSiteStrictMode, -1)
		}
		h.mfaRender(w, http.StatusOK, v)
	case "confirm":
		v, err := h.MFA.Confirm(r.Context(), cookie, csrf, r.PostForm.Get("code"))
		if err != nil {
			h.mfaRefused(w, err)
			return
		}
		h.cookie(w, mfaCookieName, "", mfaPath, http.SameSiteStrictMode, -1)
		h.mfaRender(w, http.StatusOK, v)
	case "logout":
		if err := h.MFA.Logout(cookie, csrf); err != nil {
			h.mfaRefused(w, err)
			return
		}
		h.cookie(w, mfaCookieName, "", mfaPath, http.SameSiteStrictMode, -1)
		h.mfaRender(w, http.StatusOK, accessapi.MFAView{Message: "Signed out."})
	default:
		h.mfaRefused(w, accessapi.ErrNativeLogin)
	}
}

// mfaTemplate is the enrolment page: escaped HTML with no script, and no QR
// image (owner decision 8). The secret is shown only in the answer that
// begins an enrolment. An administrator resets an enrolment with DELETE
// /access/api/v1/auth/mfa/{username}/status (decision 18); an administrator
// of an external realm signs in to neither page, so the internal
// administrator performs resets (ADR 0019, Constraints).
var mfaTemplate = template.Must(template.New("mfa").Parse(
	`<!doctype html><html lang="en"><meta charset="utf-8"><meta name="viewport" content="width=device-width"><title>Multi-factor authentication</title><h1>Multi-factor authentication</h1>` +
		`{{if .Message}}<p>{{.Message}}</p>{{end}}` +
		`{{if .Enrolled}}<p>{{.User}} is enrolled. Use a code from your authenticator app when you approve a client sign-in. An administrator can reset the enrolment.</p>` +
		`{{else if .Secret}}<p>Add this account to your authenticator app, then enter the code it shows. The secret is shown only once.</p><p>Key URI: <code>{{.URI}}</code></p><p>Secret: <code>{{.Secret}}</code></p>` +
		`<form method="post" action="/ui/mfa"><input type="hidden" name="csrf" value="{{.CSRF}}"><label>Code <input name="code" inputmode="numeric" autocomplete="one-time-code" required maxlength="10"></label><button name="action" value="confirm">Confirm</button><button name="action" value="logout">Cancel</button></form>` +
		`{{else}}<p>Sign in with your username and password to enrol an authenticator app. Accounts that sign in through SAML, OAuth or HTTP SSO use their identity provider's multi-factor authentication.</p>` +
		`<form method="post" action="/ui/mfa"><label>Username <input name="username" autocomplete="username" required maxlength="255"></label><label>Password <input name="password" type="password" autocomplete="current-password" required maxlength="4096"></label><button name="action" value="login">Sign in</button></form>{{end}}</html>`),
)
