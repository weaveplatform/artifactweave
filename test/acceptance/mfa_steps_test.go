package acceptance

import (
	"context"
	"crypto/hmac"
	"crypto/sha1" //nolint:gosec // G505: RFC 6238's default, which every authenticator app uses
	"encoding/base32"
	binenc "encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/cucumber/godog"
)

// mfaFixture is an MFA scenario's state: the administrator's access token,
// since the admin password is refused on the API once MFA is on, and
// native-user's TOTP secret.
type mfaFixture struct {
	admin  string
	secret string
}

var (
	mfaSecret   = regexp.MustCompile(`Secret: <code>([A-Z2-7]+)</code>`)
	mfaRefusal  = "When multi-factor authentication is enabled only bearer token is accepted"
	errMFAState = errors.New("the scenario has no enrolled MFA user")
)

func (w *world) registerMFA(sc *godog.ScenarioContext) {
	sc.Step(`^the registry supports native browser approval with MFA$`, w.startMFA)
	sc.Step(`^native-user enrols in MFA$`, w.mfaEnrol)
	sc.Step(`^npm completes browser approval with an MFA code and uses its stored credential$`, func() error {
		w.nativeLogin.mfaCode = w.mfaCurrentCode
		return w.nativeNPMLogin("npm")
	})
	sc.Step(`^Terraform completes browser approval with an MFA code and initializes a protected backend$`, func() error {
		w.nativeLogin.mfaCode = w.mfaCurrentCode
		return w.nativeTerraformLogin()
	})
	sc.Step(`^Basic with native-user's password is refused for MFA$`, w.mfaBasicRefused)
	sc.Step(`^an access token for native-user still reads its repository$`, w.mfaTokenWorks)
	sc.Step(`^one code approves one login and is refused for a second$`, w.mfaReplay)
	sc.Step(`^an administrator resets native-user's MFA$`, w.mfaReset)
	sc.Step(`^native-user's mfaStatus is "([^"]*)"$`, w.mfaStatusIs)
	sc.Step(`^native-user is sent to enrol at the next approval$`, w.mfaSentToEnrol)
}

// totpAt is the RFC 6238 code of secret at t, as an authenticator app
// computes it. The test cannot read the server's clock, so codes come from
// the wall clock (issue #2631, Notes).
func totpAt(secret string, t time.Time) (string, error) {
	key, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(secret)
	if err != nil {
		return "", err
	}
	var msg [8]byte
	binenc.BigEndian.PutUint64(msg[:], uint64(t.Unix()/30)) //nolint:gosec // G115: a positive Unix time
	mac := hmac.New(sha1.New, key)
	mac.Write(msg[:])
	sum := mac.Sum(nil)
	off := sum[len(sum)-1] & 0x0f
	return fmt.Sprintf("%06d", binenc.BigEndian.Uint32(sum[off:off+4])&0x7fffffff%1_000_000), nil
}

// startMFA starts the native approval fixture with MFA off, so its setup
// can use the admin password, mints an admin access token, and restarts
// the server on the same data with mfa.enabled on.
func (w *world) startMFA() error {
	if err := w.startNativeLogin(); err != nil {
		return err
	}
	if err := w.backendRequest("POST", "/access/api/v1/tokens", `{"expires_in":3600}`, 200); err != nil {
		return err
	}
	var token struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.Unmarshal(w.body, &token); err != nil || token.AccessToken == "" {
		return fmt.Errorf("admin token: %v %s", err, w.body)
	}
	w.mfa = &mfaFixture{admin: token.AccessToken}
	w.server.Env = append(w.server.Env, "ARTIFACTWEAVE_MFA_ENABLED=true")
	return w.restart()
}

// mfaRequest sends a request through the TLS front the browser uses.
func (w *world) mfaRequest(method, path, body string, headers map[string]string) (int, string, error) {
	f := w.nativeLogin
	r, err := http.NewRequestWithContext(w.t.Context(), method, f.front.URL+path, strings.NewReader(body))
	if err != nil {
		return 0, "", err
	}
	for k, v := range headers {
		r.Header.Set(k, v)
	}
	resp, err := f.client.Do(r)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 65536))
	return resp.StatusCode, string(data), err
}

func (w *world) mfaForm(values url.Values) (int, string, error) {
	return w.mfaRequest(http.MethodPost, "/ui/mfa", values.Encode(),
		map[string]string{"Content-Type": "application/x-www-form-urlencoded", "Origin": w.nativeLogin.front.URL})
}

// mfaEnrol enrols native-user at /ui/mfa. It confirms with the previous
// step's code, inside the window, so a later approval can use the current
// step's without waiting for the next period.
func (w *world) mfaEnrol() error {
	status, body, err := w.mfaForm(url.Values{"action": {"login"}, "username": {"native-user"}, "password": {"Native-Password-1"}})
	if err != nil {
		return err
	}
	secret, csrf := mfaSecret.FindStringSubmatch(body), approvalCSRF.FindStringSubmatch(body)
	if status != 200 || len(secret) != 2 || len(csrf) != 2 {
		return fmt.Errorf("enrolment sign-in status=%d: %s", status, body)
	}
	if !strings.Contains(body, "otpauth://totp/artifactweave:native-user?secret="+secret[1]+"&amp;issuer=artifactweave&amp;algorithm=SHA1&amp;digits=6&amp;period=30") ||
		strings.Contains(body, "<img") || strings.Contains(body, "<script") {
		return fmt.Errorf("enrolment page: %s", body)
	}
	code, err := totpAt(secret[1], time.Now().Add(-30*time.Second))
	if err != nil {
		return err
	}
	status, body, err = w.mfaForm(url.Values{"action": {"confirm"}, "csrf": {csrf[1]}, "code": {code}})
	if err != nil {
		return err
	}
	if status != 200 || !strings.Contains(body, "is enrolled") || strings.Contains(body, secret[1]) {
		return fmt.Errorf("enrolment confirmation status=%d: %s", status, body)
	}
	w.mfa.secret = secret[1]
	return w.mfaStatusIs("VERIFY")
}

func (w *world) mfaCurrentCode() string {
	code, err := totpAt(w.mfa.secret, time.Now())
	if err != nil {
		w.t.Errorf("TOTP code: %v", err)
	}
	return code
}

func (w *world) mfaBasicRefused() error {
	for _, password := range []string{"Native-Password-1", "wrong"} {
		r, err := http.NewRequestWithContext(w.t.Context(), http.MethodGet, w.nativeLogin.front.URL+"/artifactory/native-login/allowed.txt", nil)
		if err != nil {
			return err
		}
		r.SetBasicAuth("native-user", password)
		resp, err := w.nativeLogin.client.Do(r)
		if err != nil {
			return err
		}
		body, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil {
			return err
		}
		// The right password is refused with the MFA message; a wrong one
		// is still a wrong password.
		if password == "wrong" {
			if resp.StatusCode != 401 {
				return fmt.Errorf("wrong password status=%d", resp.StatusCode)
			}
			continue
		}
		if resp.StatusCode != 403 || !strings.Contains(string(body), mfaRefusal) {
			return fmt.Errorf("Basic with an MFA user's password status=%d: %s", resp.StatusCode, body)
		}
	}
	return nil
}

func (w *world) mfaTokenWorks() error {
	status, body, err := w.mfaRequest(http.MethodPost, "/access/api/v1/tokens",
		`{"username":"native-user","scope":"applied-permissions/user","expires_in":600}`,
		map[string]string{"Authorization": "Bearer " + w.mfa.admin, "Content-Type": "application/json"})
	if err != nil {
		return err
	}
	var token struct {
		AccessToken string `json:"access_token"`
	}
	if status != 200 || json.Unmarshal([]byte(body), &token) != nil || token.AccessToken == "" {
		return fmt.Errorf("token for native-user status=%d: %s", status, body)
	}
	status, body, err = w.mfaRequest(http.MethodGet, "/artifactory/native-login/allowed.txt", "", map[string]string{"Authorization": "Bearer " + token.AccessToken})
	if err != nil {
		return err
	}
	if status != 200 || body != "protected bytes" {
		return fmt.Errorf("access token with MFA on status=%d", status)
	}
	return nil
}

// mfaApproval starts an npm web login over HTTP, signs native-user in on
// its approval page and submits code, reporting the code step's status. A
// status of 0 means the password step itself was refused, with its page.
func (w *world) mfaApproval(code string) (int, string, error) {
	ctx, cancel := context.WithTimeout(w.t.Context(), 30*time.Second)
	defer cancel()
	f := w.nativeLogin
	status, body, err := w.mfaRequest(http.MethodPost, "/artifactory/api/npm/native-login/-/v1/login", `{}`, map[string]string{"Content-Type": "application/json"})
	if err != nil {
		return 0, "", err
	}
	var urls nativeURLs
	if status != 200 || json.Unmarshal([]byte(body), &urls) != nil {
		return 0, "", fmt.Errorf("web login start status=%d: %s", status, body)
	}
	get, err := http.NewRequestWithContext(ctx, http.MethodGet, urls.LoginURL, nil)
	if err != nil {
		return 0, "", err
	}
	resp, err := f.client.Do(get)
	if err != nil {
		return 0, "", err
	}
	page, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		return 0, "", err
	}
	post := func(values url.Values) (int, string, error) {
		r, err := http.NewRequestWithContext(ctx, http.MethodPost, resp.Request.URL.String(), strings.NewReader(values.Encode()))
		if err != nil {
			return 0, "", err
		}
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Origin", f.front.URL)
		answer, err := f.client.Do(r)
		if err != nil {
			return 0, "", err
		}
		defer answer.Body.Close()
		data, err := io.ReadAll(answer.Body)
		return answer.StatusCode, string(data), err
	}
	csrf := approvalCSRF.FindSubmatch(page)
	if len(csrf) != 2 {
		return 0, "", fmt.Errorf("approval page has no csrf: %s", page)
	}
	status, body, err = post(url.Values{"action": {"login"}, "csrf": {string(csrf[1])}, "username": {"native-user"}, "password": {"Native-Password-1"}})
	if err != nil || status != 200 {
		return 0, body, err
	}
	next := approvalCSRF.FindStringSubmatch(body)
	if len(next) != 2 || !strings.Contains(body, `autocomplete="one-time-code"`) {
		return 0, body, fmt.Errorf("no code step after the password: %s", body)
	}
	return post(url.Values{"action": {"mfa"}, "csrf": {next[1]}, "code": {code}})
}

// mfaReplay submits one code twice within one period: the first approval
// takes it, the second is refused. Crossing a period boundary between them
// keeps the result, as the code's step is then the previous one, already
// used.
func (w *world) mfaReplay() error {
	if w.mfa == nil || w.mfa.secret == "" {
		return errMFAState
	}
	code := w.mfaCurrentCode()
	if status, body, err := w.mfaApproval(code); err != nil || status != 200 {
		return fmt.Errorf("first use status=%d err=%v: %s", status, err, body)
	}
	if status, body, err := w.mfaApproval(code); err != nil || status != 400 {
		return fmt.Errorf("second use status=%d err=%v: %s", status, err, body)
	}
	return nil
}

func (w *world) mfaReset() error {
	status, body, err := w.mfaRequest(http.MethodDelete, "/access/api/v1/auth/mfa/native-user/status", "", map[string]string{"Authorization": "Bearer " + w.mfa.admin})
	if err != nil {
		return err
	}
	if status != 204 {
		return fmt.Errorf("admin reset status=%d: %s", status, body)
	}
	return nil
}

func (w *world) mfaStatusIs(want string) error {
	status, body, err := w.mfaRequest(http.MethodGet, "/artifactory/api/security/users/native-user", "", map[string]string{"Authorization": "Bearer " + w.mfa.admin})
	if err != nil {
		return err
	}
	var user struct {
		MFAStatus string `json:"mfaStatus"`
	}
	if status != 200 || json.Unmarshal([]byte(body), &user) != nil {
		return fmt.Errorf("user details status=%d: %s", status, body)
	}
	if user.MFAStatus != want {
		return fmt.Errorf("mfaStatus=%q, want %q", user.MFAStatus, want)
	}
	return nil
}

func (w *world) mfaSentToEnrol() error {
	status, body, err := w.mfaApproval("")
	if err != nil || status != 0 || !strings.Contains(body, `href="/ui/mfa"`) {
		return fmt.Errorf("an ENROLL user's sign-in status=%d err=%v: %s", status, err, body)
	}
	return nil
}
