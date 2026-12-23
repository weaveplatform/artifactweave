package login

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
)

type fakeMFAPage struct {
	view   accessapi.MFAView
	err    error
	calls  []string
	cookie string
}

func (f *fakeMFAPage) Login(_ context.Context, name, _ string) (accessapi.MFAView, error) {
	f.calls = append(f.calls, "login:"+name)
	return f.view, f.err
}

func (f *fakeMFAPage) Confirm(_ context.Context, cookie, _, code string) (accessapi.MFAView, error) {
	f.calls, f.cookie = append(f.calls, "confirm:"+code), cookie
	return accessapi.MFAView{User: f.view.User, Enrolled: true}, f.err
}

func (f *fakeMFAPage) Logout(cookie, _ string) error {
	f.calls, f.cookie = append(f.calls, "logout"), cookie
	return f.err
}

func serve(h Handler, r *http.Request) *httptest.ResponseRecorder {
	router := chi.NewRouter()
	h.Mount(router)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, r)
	return w
}

// TestUnitMFAPageHTTP: /ui/mfa shows a sign-in form on GET, the secret only
// in the answer that begins an enrolment, sets a Strict cookie scoped to the
// page, and refuses a foreign Origin or an unknown action.
func TestUnitMFAPageHTTP(t *testing.T) {
	f := &fakeMFAPage{view: accessapi.MFAView{Session: "sess", CSRF: "tok", User: "<b>alice</b>", URI: "otpauth://totp/x?secret=SECRET", Secret: "SECRET"}}
	h := Handler{Service: &fakeLogin{}, Origin: "https://login.example", MFA: f}
	t.Run("get_form", func(t *testing.T) {
		w := request(t, h, "GET", mfaPath, "", "")
		if w.Code != 200 || !strings.Contains(w.Body.String(), `name="password"`) || w.Header().Get("Set-Cookie") != "" {
			t.Fatal(w.Code, w.Header(), w.Body)
		}
		if w.Header().Get("Cache-Control") != "no-store" || !strings.Contains(w.Header().Get("Content-Security-Policy"), "default-src 'none'") {
			t.Fatal("unsafe headers", w.Header())
		}
	})
	t.Run("login_shows_secret_once", func(t *testing.T) {
		w := request(t, h, "POST", mfaPath, "action=login&username=alice&password=pw", h.Origin)
		body := w.Body.String()
		if w.Code != 200 || !strings.Contains(body, "SECRET") || !strings.Contains(body, `value="tok"`) || strings.Contains(body, "<b>") {
			t.Fatal(w.Code, body)
		}
		c := w.Header().Get("Set-Cookie")
		for _, want := range []string{"aw_mfa_session=sess", "Path=/ui/mfa", "HttpOnly", "SameSite=Strict", "Max-Age=300"} {
			if !strings.Contains(c, want) {
				t.Fatalf("cookie %q lacks %q", c, want)
			}
		}
		if strings.Contains(body, "<script") {
			t.Fatal("script on the page")
		}
	})
	t.Run("confirm", func(t *testing.T) {
		r := httptest.NewRequestWithContext(t.Context(), "POST", mfaPath, strings.NewReader("action=confirm&csrf=tok&code=123456"))
		r.Header.Set("Origin", h.Origin)
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Cookie", "aw_mfa_session=sess")
		w := serve(h, r)
		if w.Code != 200 || f.cookie != "sess" || strings.Contains(w.Body.String(), "SECRET") || !strings.Contains(w.Header().Get("Set-Cookie"), "Max-Age=0") {
			t.Fatal(w.Code, f.cookie, w.Header(), w.Body)
		}
		if w := request(t, h, "POST", mfaPath, "action=logout&csrf=tok", h.Origin); w.Code != 200 {
			t.Fatal("logout", w.Code)
		}
	})
	t.Run("enrolled_no_session", func(t *testing.T) {
		g := &fakeMFAPage{view: accessapi.MFAView{User: "alice", Enrolled: true}}
		w := request(t, Handler{Service: &fakeLogin{}, Origin: h.Origin, MFA: g}, "POST", mfaPath, "action=login&username=alice&password=pw", h.Origin)
		if w.Code != 200 || !strings.Contains(w.Body.String(), "is enrolled") || strings.Contains(w.Header().Get("Set-Cookie"), "aw_mfa_session=alice") {
			t.Fatal(w.Code, w.Header(), w.Body)
		}
	})
	t.Run("refusals", func(t *testing.T) {
		for _, tc := range []struct{ body, origin string }{
			{"action=login", "https://evil.example"},
			{"action=login", ""},
			{"action=reset", h.Origin},
			{"action=login&padding=" + strings.Repeat("x", loginFormBodyLimit), h.Origin},
		} {
			if w := request(t, h, "POST", mfaPath, tc.body, tc.origin); w.Code != 400 {
				t.Fatal(tc.origin, tc.body[:12], w.Code)
			}
		}
		for err, msg := range map[error]string{
			accessapi.ErrMFAOff: "not enabled", accessapi.ErrMFARealm: "identity provider", accessapi.ErrMFAEnrolled: "already enrolled",
			accessapi.ErrMFACode: "not valid", accessapi.ErrNativeCapacity: "Too many", errors.New("x"): "Sign-in failed",
		} {
			g := &fakeMFAPage{err: err}
			gh := Handler{Service: &fakeLogin{}, Origin: h.Origin, MFA: g}
			for _, action := range []string{"login", "confirm", "logout"} {
				w := request(t, gh, "POST", mfaPath, "action="+action, h.Origin)
				if w.Code != 400 || !strings.Contains(w.Body.String(), msg) {
					t.Fatal(err, action, w.Code, w.Body)
				}
			}
		}
	})
	t.Run("boundary", func(t *testing.T) {
		for _, tc := range []struct {
			h          Handler
			method     string
			want, code int
		}{{h, "GET", 1, 200}, {h, "POST", 1, 400}, {h, "PUT", 0, 405}, {Handler{Service: &fakeLogin{}, Origin: h.Origin}, "GET", 0, 404}} {
			if got := tc.h.Public(httptest.NewRequest(tc.method, mfaPath, nil)); got != (tc.want == 1) {
				t.Fatal("public", tc.method, got)
			}
			if w := request(t, tc.h, tc.method, mfaPath, "", ""); w.Code != tc.code {
				t.Fatal("status", tc.method, w.Code)
			}
		}
	})
}

// TestUnitNativeLoginMFAForm: the approval page asks for a code when the
// sign-in waits for one, posts it as action=mfa, and sends an ENROLL user to
// /ui/mfa.
func TestUnitNativeLoginMFAForm(t *testing.T) {
	f := &fakeLogin{page: accessapi.NativePage{Session: "cookie", CSRF: "csrf", Client: "npm", MFARequired: true}}
	h := Handler{Service: f, Origin: "https://login.example"}
	w := request(t, h, "POST", pagePath+"?request=b", "action=login&csrf=csrf", h.Origin)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `autocomplete="one-time-code"`) || strings.Contains(w.Body.String(), `name="password"`) {
		t.Fatal(w.Code, w.Body)
	}
	if w := request(t, h, "POST", pagePath+"?request=b", "action=mfa&csrf=csrf&code=123456", h.Origin); w.Code != 200 || f.code != "123456" {
		t.Fatal(w.Code, f.code)
	}
	f.err = accessapi.ErrNativeMFAEnroll
	if w := request(t, h, "POST", pagePath+"?request=b", "action=login&csrf=csrf", h.Origin); w.Code != 400 || !strings.Contains(w.Body.String(), `href="/ui/mfa"`) {
		t.Fatal(w.Code, w.Body)
	}
	if w := request(t, h, "POST", pagePath+"?request=b", "action=mfa&csrf=csrf&code=1", h.Origin); w.Code != 400 {
		t.Fatal(w.Code)
	}
}
