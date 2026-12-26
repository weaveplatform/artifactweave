package access_test

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha1" //nolint:gosec // G505: RFC 6238's default, which every authenticator app uses
	"encoding/base32"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	"github.com/weaveplatform/artifactweave/internal/access/core/authn"
	"github.com/weaveplatform/artifactweave/internal/access/core/token"
	appsql "github.com/weaveplatform/artifactweave/internal/app/adapters/sql"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/fs"
	"github.com/weaveplatform/artifactweave/internal/platform/crypt"
	"github.com/weaveplatform/artifactweave/internal/platform/instance"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/dialect"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
	"github.com/weaveplatform/artifactweave/test/server/support"
)

var (
	mfaSecretText = regexp.MustCompile(`Secret: <code>([A-Z2-7]+)</code>`)
	mfaMessage    = "When multi-factor authentication is enabled only bearer token is accepted"
)

// totpCode is the RFC 6238 code of secret at at, computed here
// independently of the server's implementation, as an authenticator app
// would.
func totpCode(t *testing.T, secret string, at time.Time) string {
	t.Helper()
	key, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(secret)
	if err != nil {
		t.Fatal(err)
	}
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], uint64(at.Unix()/30)) //nolint:gosec // G115: a positive Unix time
	mac := hmac.New(sha1.New, key)
	mac.Write(msg[:])
	sum := mac.Sum(nil)
	off := sum[len(sum)-1] & 0x0f
	return fmt.Sprintf("%06d", binary.BigEndian.Uint32(sum[off:off+4])&0x7fffffff%1_000_000)
}

// mfaServer is the production router over a SQL store with mfa.enabled on
// and native login enabled, and the token service an administrator's bearer
// token comes from: with MFA on, the seeded admin's password is refused on
// the API too.
type mfaServer struct {
	t      *testing.T
	h      http.Handler
	db     *appsql.Store
	admin  map[string]string
	tokens *token.Service
	// held, while set, is the instant the server's clock reads in place of
	// the wall's. Only enrol sets it.
	held atomic.Pointer[time.Time]
}

// now is the server's clock (Config.NativeLoginNow): the wall's, except
// while enrol holds it.
func (s *mfaServer) now() time.Time {
	if at := s.held.Load(); at != nil {
		return *at
	}
	return time.Now()
}

// newMFAServer builds the router over db, seeding db on first use; a
// second call over the same db is a restart.
func newMFAServer(t *testing.T, db *appsql.Store, on bool, log ...*slog.Logger) *mfaServer {
	t.Helper()
	if _, err := db.Users().Get(t.Context(), "browser-user"); err != nil {
		seedMFA(t, db)
	}
	tokens, err := token.New(t.Context(), db, token.Options{KeyBits: 1024})
	if err != nil {
		t.Fatal(err)
	}
	a, err := authn.NewAuthenticator(db.Users(), db.Settings(), authn.Options{
		Hash: testHash, Tokens: tokens, APIRestrictions: db.APIRestrictions(), MFA: on,
	})
	if err != nil {
		t.Fatal(err)
	}
	blobs, err := fs.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	issued, err := tokens.Issue(t.Context(), token.Request{Username: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	var logger *slog.Logger
	if len(log) > 0 {
		logger = log[0]
	}
	s := &mfaServer{t: t, db: db, tokens: tokens, admin: map[string]string{"Authorization": "Bearer " + issued.AccessToken}}
	s.h = New(Config{
		Store: db, Blobs: blobs, Auth: a, Tokens: tokens, PasswordHash: testHash,
		NativeLoginEnabled: true, NativeLoginOrigin: nativeOrigin, NPMLoginTokenExpiry: time.Hour, Logger: logger,
		NativeLoginNow: s.now,
	})
	return s
}

func seedMFA(t *testing.T, db *appsql.Store) {
	t.Helper()
	support.Seed(t, db)
	if err := db.Instance().Init(t.Context(), instance.InstanceIdentity{InstanceID: "jfrt@01234567-89ab-4cde-8f01-23456789abcd", ProtocolVersion: 1}); err != nil {
		t.Fatal(err)
	}
	for _, u := range []accesstest.User{
		{Name: "browser-user", PasswordHash: cheapHash, Groups: []string{"readers"}},
		{Name: "other-user", PasswordHash: cheapHash},
	} {
		if err := db.Users().Create(t.Context(), u); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Repos().Create(t.Context(), *repo.Defaults(&repo.Config{Key: "npm-login", Class: repo.Local, PackageType: repo.NPM})); err != nil {
		t.Fatal(err)
	}
}

func (s *mfaServer) do(method, target, body string, headers map[string]string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	s.t.Helper()
	r := httptest.NewRequestWithContext(s.t.Context(), method, target, strings.NewReader(body))
	for k, v := range headers {
		r.Header.Set(k, v)
	}
	for _, c := range cookies {
		r.AddCookie(c)
	}
	w := httptest.NewRecorder()
	s.h.ServeHTTP(w, r)
	return w
}

func mfaForm(values url.Values) (string, map[string]string) {
	return values.Encode(), map[string]string{"Content-Type": "application/x-www-form-urlencoded", "Origin": nativeOrigin}
}

// enrol enrols user at /ui/mfa and returns the secret the page showed once
// and the instant whose code confirmed it: the one steps 30-second steps
// from the enrolment's, so -1 is the previous step, which leaves the
// current one unused for an approval.
//
// The server's clock is held at one instant from before the code is
// computed until the server has checked it. Taking the code from the wall
// clock and letting the server read it again later made the result depend
// on the two readings falling in one step: a previous step's code is the
// edge of the accepted window, so a step boundary between them put it two
// steps back and the confirmation answered "The code is not valid" (#2732).
func (s *mfaServer) enrol(user string, steps int) (string, time.Time) {
	s.t.Helper()
	now := time.Now()
	s.held.Store(&now)
	defer s.held.Store(nil)
	at := now.Add(time.Duration(steps) * 30 * time.Second)
	body, headers := mfaForm(url.Values{"action": {"login"}, "username": {user}, "password": {"pw"}})
	w := s.do(http.MethodPost, "/ui/mfa", body, headers)
	match := mfaSecretText.FindStringSubmatch(w.Body.String())
	if w.Code != 200 || len(match) != 2 {
		s.t.Fatal("enrolment sign-in", w.Code, w.Body)
	}
	var cookie *http.Cookie
	for _, c := range w.Result().Cookies() {
		if c.Name == "aw_mfa_session" {
			cookie = c
		}
	}
	if cookie == nil || !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode || cookie.Path != "/ui/mfa" || !cookie.Secure {
		s.t.Fatal("enrolment cookie", cookie)
	}
	csrf := nativeCSRF.FindStringSubmatch(w.Body.String())
	if len(csrf) != 2 {
		s.t.Fatal("enrolment form has no csrf", w.Body)
	}
	body, headers = mfaForm(url.Values{"action": {"confirm"}, "csrf": {csrf[1]}, "code": {totpCode(s.t, match[1], at)}})
	if w := s.do(http.MethodPost, "/ui/mfa", body, headers, cookie); w.Code != 200 || !strings.Contains(w.Body.String(), "is enrolled") ||
		strings.Contains(w.Body.String(), match[1]) {
		s.t.Fatal("confirmation", w.Code, w.Body)
	}
	return match[1], at
}

// approve signs user in on a new npm approval and submits code: it reports
// the code step's status, and on success approves and redeems the token.
func (s *mfaServer) approve(code string) int {
	s.t.Helper()
	return s.approveWith("pw", code)
}

// approveWith is approve with browser-user's password.
func (s *mfaServer) approveWith(password, code string) int {
	s.t.Helper()
	b := newNativeBrowser(s.t, s.h)
	b.open()
	w := b.request(http.MethodPost, b.page, url.Values{"csrf": {b.csrf}, "action": {"login"}, "username": {"browser-user"}, "password": {password}}.Encode(),
		map[string]string{"Content-Type": "application/x-www-form-urlencoded", "Origin": nativeOrigin})
	if w.Code != 200 {
		s.t.Fatal("sign in", w.Code, w.Body)
	}
	b.capture(w)
	w = b.request(http.MethodPost, b.page, url.Values{"csrf": {b.csrf}, "action": {"mfa"}, "code": {code}}.Encode(),
		map[string]string{"Content-Type": "application/x-www-form-urlencoded", "Origin": nativeOrigin})
	if w.Code != 200 {
		return w.Code
	}
	b.capture(w)
	b.approve()
	if w := b.request(http.MethodGet, b.poll, "", nil); w.Code != 200 {
		s.t.Fatal("poll after approval", w.Code, w.Body)
	}
	return 200
}

func (s *mfaServer) status(user string) string {
	s.t.Helper()
	w := s.do(http.MethodGet, "/artifactory/api/security/users/"+user, "", s.admin)
	var doc struct {
		MFAStatus string `json:"mfaStatus"`
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &doc) != nil {
		s.t.Fatal("user details", w.Code, w.Body)
	}
	return doc.MFAStatus
}

// TestAccMFAEnrolmentSQL drives MFA through the production router over each
// SQL store: enrolment at /ui/mfa, the password refusal on the API, the
// admin reset, and the derived mfaStatus (research 44, XR-17 to XR-23).
func TestAccMFAEnrolmentSQL(t *testing.T) {
	keys, err := crypt.New(bytes.Repeat([]byte{8}, 32))
	if err != nil {
		t.Fatal(err)
	}
	sqltest.RunModule(
		t,
		appsql.Modules(),
		func(s *dialect.Store) *appsql.Store { return appsql.New(s.DB(), s.Dialect(), keys) },
		func(t *testing.T, newStore func(*testing.T) *appsql.Store) {
			t.Run("enrol", func(t *testing.T) {
				s := newMFAServer(t, newStore(t), true)
				if got := s.status("browser-user"); got != "ENROLL" {
					t.Fatalf("mfaStatus before enrolment = %q", got)
				}
				if w := s.do(http.MethodGet, "/ui/mfa", "", nil); w.Code != 200 || !strings.Contains(w.Body.String(), `name="password"`) ||
					w.Header().Get("Cache-Control") != "no-store" {
					t.Fatal("GET /ui/mfa", w.Code, w.Header(), w.Body)
				}
				secret, _ := s.enrol("browser-user", 0)
				if got := s.status("browser-user"); got != "VERIFY" {
					t.Fatalf("mfaStatus after enrolment = %q", got)
				}
				// A second sign-in on the page shows no secret again.
				body, headers := mfaForm(url.Values{"action": {"login"}, "username": {"browser-user"}, "password": {"pw"}})
				if w := s.do(http.MethodGet, "/ui/mfa", "", nil); strings.Contains(w.Body.String(), secret) {
					t.Fatal("GET shows the secret")
				}
				if w := s.do(http.MethodPost, "/ui/mfa", body, headers); w.Code != 200 || strings.Contains(w.Body.String(), secret) {
					t.Fatal("an enrolled sign-in showed the secret", w.Code)
				}
				// The secret is sealed at rest under its column's purpose.
				var raw []byte
				if err := s.db.DB().QueryRowContext(t.Context(), "SELECT secret FROM user_mfa WHERE user_name = 'browser-user'").Scan(&raw); err != nil {
					t.Fatal(err)
				}
				if !crypt.IsSealed(raw) || bytes.Contains(raw, []byte(secret)) {
					t.Fatal("TOTP secret stored in plain text")
				}
			})
			t.Run("basic_refused_token_works", func(t *testing.T) {
				s := newMFAServer(t, newStore(t), true)
				for _, who := range []string{"browser-user", "admin"} {
					w := s.do(http.MethodGet, "/artifactory/api/system/ping", "", basic(who, "pw"))
					if w.Code != 403 || !strings.Contains(w.Body.String(), mfaMessage) {
						t.Fatal("Basic with MFA on", who, w.Code, w.Body)
					}
				}
				// A wrong password is still a 401.
				if w := s.do(http.MethodGet, "/artifactory/api/system/ping", "", basic("browser-user", "wrong")); w.Code != 401 {
					t.Fatal("wrong password", w.Code, w.Body)
				}
				// npm's legacy login takes a password too: refused, not a 500.
				npm := basic("browser-user", "pw")
				npm["Content-Type"] = "application/json"
				if w := s.do(http.MethodPut, "/artifactory/api/npm/npm-login/-/user/org.couchdb.user:browser-user",
					`{"_id":"org.couchdb.user:browser-user","name":"browser-user","password":"pw","type":"user"}`, npm); w.Code != 403 ||
					!strings.Contains(w.Body.String(), mfaMessage) {
					t.Fatal("npm legacy login", w.Code, w.Body)
				}
				// Password token creation, the legacy one included.
				if w := s.do(http.MethodPost, "/artifactory/api/security/token", "username=browser-user", basic("browser-user", "pw")); w.Code != 403 {
					t.Fatal("legacy token with a password", w.Code, w.Body)
				}
				issued, err := s.tokens.Issue(t.Context(), token.Request{Username: "browser-user"})
				if err != nil {
					t.Fatal(err)
				}
				if w := s.do(http.MethodGet, "/artifactory/api/system/ping", "", map[string]string{"Authorization": "Bearer " + issued.AccessToken}); w.Code != 200 {
					t.Fatal("bearer token with MFA on", w.Code, w.Body)
				}
			})
			t.Run("admin_reset", func(t *testing.T) {
				s := newMFAServer(t, newStore(t), true)
				s.enrol("browser-user", 0)
				issued, err := s.tokens.Issue(t.Context(), token.Request{Username: "other-user"})
				if err != nil {
					t.Fatal(err)
				}
				const reset = "/access/api/v1/auth/mfa/browser-user/status"
				if w := s.do(http.MethodDelete, reset, "", map[string]string{"Authorization": "Bearer " + issued.AccessToken}); w.Code != 403 {
					t.Fatal("non-admin reset", w.Code, w.Body)
				}
				if got := s.status("browser-user"); got != "VERIFY" {
					t.Fatalf("a refused reset changed mfaStatus to %q", got)
				}
				// admin never enrolled, and resets with a token (XR-21).
				if w := s.do(http.MethodDelete, reset, "", s.admin); w.Code != 204 {
					t.Fatal("admin reset", w.Code, w.Body)
				}
				if got := s.status("browser-user"); got != "ENROLL" {
					t.Fatalf("mfaStatus after reset = %q", got)
				}
				if w := s.do(http.MethodDelete, "/access/api/v1/auth/mfa/nobody/status", "", s.admin); w.Code != 404 {
					t.Fatal("reset of an unknown user", w.Code, w.Body)
				}
				// The user enrols again with a new secret.
				s.enrol("browser-user", 0)
			})
			t.Run("restart_keeps_enrolment", func(t *testing.T) {
				db := newStore(t)
				s := newMFAServer(t, db, true)
				s.enrol("browser-user", 0)
				again := newMFAServer(t, db, true)
				if got := again.status("browser-user"); got != "VERIFY" {
					t.Fatalf("mfaStatus after a restart = %q", got)
				}
				// With MFA off the status reads NONE and passwords work
				// again; the start-up sweep that then deletes the enrolment
				// is TestUnitModuleMFABinding/off.
				off := newMFAServer(t, db, false)
				if got := off.status("browser-user"); got != "NONE" {
					t.Fatalf("mfaStatus with MFA off = %q", got)
				}
				// Unmounted, the path is no public route: authentication
				// answers before routing does.
				if w := off.do(http.MethodGet, "/ui/mfa", "", nil); w.Code != 401 {
					t.Fatal("/ui/mfa served with MFA off", w.Code)
				}
				if w := off.do(http.MethodGet, "/artifactory/api/system/ping", "", basic("browser-user", "pw")); w.Code != 200 {
					t.Fatal("Basic with MFA off", w.Code, w.Body)
				}
			})
			t.Run("ui_header_cannot_skip_mfa", func(t *testing.T) {
				s := newMFAServer(t, newStore(t), true)
				ui := basic("browser-user", "pw")
				ui["Request-Agent"] = "artifactoryUI"
				if w := s.do(http.MethodGet, "/artifactory/api/security/users/browser-user", "", ui); w.Code != 403 ||
					!strings.Contains(w.Body.String(), mfaMessage) {
					t.Fatal("UI-marked Basic", w.Code, w.Body)
				}
				// No route is served under /artifactory/ui/, so an accepted
				// credential would reach routing and answer 404: the refusal
				// comes from authentication first.
				if w := s.do(http.MethodGet, "/artifactory/ui/aw-mfa-probe", "", basic("browser-user", "pw")); w.Code != 403 ||
					!strings.Contains(w.Body.String(), mfaMessage) {
					t.Fatal("Basic under /artifactory/ui/", w.Code, w.Body)
				}
			})
			t.Run("restart_keeps_step", func(t *testing.T) {
				// The enrolment uses the previous step, an approval the
				// current one, and after a rebuild over the same store the
				// current step's code is refused and the next step's,
				// inside the window, accepted. The approvals read the wall
				// clock, and crossing one step boundary keeps both results.
				db := newStore(t)
				s := newMFAServer(t, db, true)
				secret, enrolled := s.enrol("browser-user", -1)
				now := enrolled.Add(30 * time.Second)
				if got := s.approve(totpCode(t, secret, now)); got != 200 {
					t.Fatal("current step", got)
				}
				again := newMFAServer(t, db, true)
				if got := again.approve(totpCode(t, secret, now)); got != 400 {
					t.Fatal("a used step after a restart", got)
				}
				if got := again.approve(totpCode(t, secret, now.Add(30*time.Second))); got != 200 {
					t.Fatal("the next step after a restart", got)
				}
			})
			t.Run("secret_not_returned", func(t *testing.T) {
				s := newMFAServer(t, newStore(t), true)
				secret, _ := s.enrol("browser-user", 0)
				for name, w := range map[string]*httptest.ResponseRecorder{
					"user view":    s.do(http.MethodGet, "/artifactory/api/security/users/browser-user", "", s.admin),
					"access user":  s.do(http.MethodGet, "/access/api/v2/users/browser-user", "", s.admin),
					"GET /ui/mfa":  s.do(http.MethodGet, "/ui/mfa", "", nil),
					"second login": s.do(http.MethodPost, "/ui/mfa", url.Values{"action": {"login"}, "username": {"browser-user"}, "password": {"pw"}}.Encode(), map[string]string{"Content-Type": "application/x-www-form-urlencoded", "Origin": nativeOrigin}),
				} {
					if strings.Contains(w.Body.String(), secret) {
						t.Fatalf("%s returned the secret", name)
					}
				}
			})
			t.Run("no_secret_logged", func(t *testing.T) {
				var buf syncBuffer
				log := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
				s := newMFAServer(t, newStore(t), true, log)
				secret, _ := s.enrol("browser-user", 0)
				if buf.String() == "" {
					t.Fatal("the logger saw no request: the check would prove nothing")
				}
				if strings.Contains(buf.String(), secret) {
					t.Fatal("the TOTP secret was logged")
				}
			})
			t.Run("page_statuses", func(t *testing.T) {
				s := newMFAServer(t, newStore(t), true)
				if w := s.do(http.MethodGet, "/ui/mfa", "", nil); w.Code != 200 {
					t.Fatal("GET with no cookie", w.Code)
				}
				body := url.Values{"action": {"login"}, "username": {"browser-user"}, "password": {"pw"}}.Encode()
				if w := s.do(
					http.MethodPost,
					"/ui/mfa",
					body,
					map[string]string{"Content-Type": "application/x-www-form-urlencoded", "Origin": "https://evil.example"},
				); w.Code != 400 {
					t.Fatal("POST with a foreign Origin", w.Code)
				}
			})
			t.Run("put_keeps_mfa", func(t *testing.T) {
				s := newMFAServer(t, newStore(t), true)
				secret, _ := s.enrol("browser-user", -1)
				// A replacing PUT that names mfaStatus NONE changes nothing.
				w := s.do(http.MethodPut, "/artifactory/api/security/users/browser-user",
					`{"name":"browser-user","email":"b@example.com","password":"Passw0rd!x","groups":["readers"],"mfaStatus":"NONE"}`,
					map[string]string{"Authorization": s.admin["Authorization"], "Content-Type": "application/json"})
				if w.Code/100 != 2 {
					t.Fatal("replace user", w.Code, w.Body)
				}
				if got := s.status("browser-user"); got != "VERIFY" {
					t.Fatalf("mfaStatus after a replacing PUT = %q", got)
				}
				// The enrolment survived: a fresh code still verifies.
				if got := s.approveWith("Passw0rd!x", totpCode(t, secret, time.Now())); got != 200 {
					t.Fatal("a fresh code after the PUT", got)
				}
			})
		},
		sqltest.WithPostgres(),
		sqltest.WithKeyring(keys),
	)
}

// TestAccNativeLoginMFASQL: an enrolled user approves an npm and a Terraform
// login with a code after the password; a wrong code is refused and the
// code of the enrolment step cannot be used again (research 44, XR-20, XR-23).
func TestAccNativeLoginMFASQL(t *testing.T) {
	keys, err := crypt.New(bytes.Repeat([]byte{8}, 32))
	if err != nil {
		t.Fatal(err)
	}
	sqltest.RunModule(
		t,
		appsql.Modules(),
		func(s *dialect.Store) *appsql.Store { return appsql.New(s.DB(), s.Dialect(), keys) },
		func(t *testing.T, newStore func(*testing.T) *appsql.Store) {
			s := newMFAServer(t, newStore(t), true)
			// The enrolment uses the previous step's code, so the approvals
			// below can use the current step's without waiting 30 seconds.
			secret, enrolled := s.enrol("browser-user", -1)
			// The npm approval's step, which terraform replays. Recomputing
			// time.Now there would cross a 30-second boundary now and then
			// and hand terraform a fresh, valid step.
			var approved time.Time

			t.Run("npm", func(t *testing.T) {
				b := newNativeBrowser(t, s.h)
				b.open()
				b.login()
				if w := b.request(http.MethodGet, b.page, "", nil); !strings.Contains(w.Body.String(), `autocomplete="one-time-code"`) {
					t.Fatal("no code field after the password", w.Body)
				}
				if w := b.form("approve"); w.Code != 400 {
					t.Fatal("consent without the code", w.Code, w.Body)
				}
				if w := b.request(http.MethodGet, b.poll, "", nil); w.Code != 202 {
					t.Fatal("poll before the code", w.Code, w.Body)
				}
				code := func(c string) *httptest.ResponseRecorder {
					return b.request(http.MethodPost, b.page, url.Values{"csrf": {b.csrf}, "action": {"mfa"}, "code": {c}}.Encode(),
						map[string]string{"Content-Type": "application/x-www-form-urlencoded", "Origin": nativeOrigin})
				}
				if w := code(totpCode(t, secret, enrolled)); w.Code != 400 {
					t.Fatal("the enrolment step's code was used again", w.Code, w.Body)
				}
				if w := code("000000"); w.Code != 400 {
					t.Fatal("wrong code", w.Code, w.Body)
				}
				approved = time.Now()
				w := code(totpCode(t, secret, approved))
				if w.Code != 200 || !strings.Contains(w.Body.String(), "browser-user") {
					t.Fatal("right code", w.Code, w.Body)
				}
				b.capture(w)
				b.approve()
				if w := b.request(http.MethodGet, b.poll, "", nil); w.Code != 200 {
					t.Fatal("poll after approval", w.Code, w.Body)
				}
			})
			t.Run("reset_after_code", func(t *testing.T) {
				// An administrator's reset between the code and consent, or
				// between consent and redemption, is seen by the recheck:
				// the user must enrol again, and nothing is issued.
				for _, stage := range []string{"consent", "redemption"} {
					db := newStore(t)
					m := newMFAServer(t, db, true)
					secret, _ := m.enrol("browser-user", -1)
					b := newNativeBrowser(t, m.h)
					b.open()
					b.login()
					w := b.request(http.MethodPost, b.page, url.Values{"csrf": {b.csrf}, "action": {"mfa"}, "code": {totpCode(t, secret, time.Now())}}.Encode(),
						map[string]string{"Content-Type": "application/x-www-form-urlencoded", "Origin": nativeOrigin})
					if w.Code != 200 {
						t.Fatal(stage, "code", w.Code, w.Body)
					}
					b.capture(w)
					if stage == "redemption" {
						b.approve()
					}
					if w := m.do(http.MethodDelete, "/access/api/v1/auth/mfa/browser-user/status", "", m.admin); w.Code != 204 {
						t.Fatal(stage, "reset", w.Code, w.Body)
					}
					var result *httptest.ResponseRecorder
					if stage == "consent" {
						result = b.form("approve")
					} else {
						result = b.request(http.MethodGet, b.poll, "", nil)
					}
					if result.Code != 400 {
						t.Fatal(stage, "admitted after a reset", result.Code, result.Body)
					}
				}
			})
			t.Run("terraform", func(t *testing.T) {
				b := &nativeBrowser{t: t, h: s.h}
				query := url.Values{
					"response_type": {"code"}, "client_id": {"terraform-cli"}, "redirect_uri": {"http://localhost:10000/login"},
					"state": {"st"}, "code_challenge": {"E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM"}, "code_challenge_method": {"S256"},
				}
				w := b.request(http.MethodGet, "/ui/terraform/oauth2/authorize?"+query.Encode(), "", nil)
				if w.Code != 303 {
					t.Fatal(w.Code, w.Body)
				}
				b.page = w.Header().Get("Location")
				b.open()
				b.login()
				// The npm approval's step is refused, even inside the window.
				if approved.IsZero() {
					t.Fatal("npm did not approve")
				}
				w = b.request(http.MethodPost, b.page, url.Values{"csrf": {b.csrf}, "action": {"mfa"}, "code": {totpCode(t, secret, approved)}}.Encode(),
					map[string]string{"Content-Type": "application/x-www-form-urlencoded", "Origin": nativeOrigin})
				if w.Code != 400 {
					t.Fatal("a used step's code was accepted", w.Code, w.Body)
				}
			})
		},
		sqltest.WithPostgres(),
		sqltest.WithKeyring(keys),
	)
}

// TestAccNativeLoginMFASSOExemptSQL: with mfa.enabled on, a SAML sign-in
// approves a login with no code, since the IdP applies its own MFA, while a
// password sign-in on the same page is asked for one (research 44, XR-23).
func TestAccNativeLoginMFASSOExemptSQL(t *testing.T) {
	keys, err := crypt.New(bytes.Repeat([]byte{8}, 32))
	if err != nil {
		t.Fatal(err)
	}
	sqltest.RunModule(
		t,
		appsql.Modules(),
		func(s *dialect.Store) *appsql.Store { return appsql.New(s.DB(), s.Dialect(), keys) },
		func(t *testing.T, newStore func(*testing.T) *appsql.Store) {
			w := nativeSSOWorld(t, newStore(t), func(o *authn.Options) { o.MFA = true })
			b := w.npm()
			b.open()
			if page := b.signIn(w.corp); strings.Contains(page.Body.String(), `autocomplete="one-time-code"`) {
				t.Fatal("an SSO sign-in asked for a code", page.Body)
			}
			if rec := b.approve(); rec.Code != 200 {
				t.Fatal("consent", rec.Code, rec.Body)
			}
			code, raw := b.redeem()
			if code != 200 || raw == "" {
				t.Fatal("redeem", code)
			}
			w.actsAs(raw, "sso-user")
			// The seeded admin signs in with a password: a code is asked
			// for, and admin has not enrolled, so enrolment comes first.
			p := w.npm()
			p.open()
			rec := p.post(p.page, url.Values{"csrf": {p.csrf}, "action": {"login"}, "username": {"admin"}, "password": {"pw"}})
			if rec.Code != 400 || !strings.Contains(rec.Body.String(), `href="/ui/mfa"`) {
				t.Fatal("password sign-in of an unenrolled user", rec.Code, rec.Body)
			}
		},
		sqltest.WithPostgres(),
		sqltest.WithKeyring(keys),
	)
}

// TestAccCrowdLoginMFA runs against the Crowd model, through the runtime as
// serve opens it with mfa.enabled on: a correct Crowd password over Basic
// publishes the user and answers 403 with XR-22's message, since the Crowd password check passes
// the same authn policy point as internal and LDAP passwords (decision 21);
// a wrong one still answers 401 and counts toward the lock policy; and an
// access token is unaffected.
func TestAccCrowdLoginMFA(t *testing.T) {
	forBackends(t, func(t *testing.T, backend string) {
		cfg := ldapWorldConfig(t, backend)
		cfg.MFA.Enabled = true
		w := openCrowdLoginConfig(t, cfg, backend, false)
		w.crowdSettings(nil)
		body := w.call(http.MethodGet, crowdFile, w.crowdUser("alice"), "", http.StatusForbidden)
		if !strings.Contains(body, "only bearer token is accepted") {
			t.Fatalf("Crowd Basic refusal: %s", body)
		}
		if w.model.Calls("authentication") == 0 {
			t.Fatal("Crowd was never asked: the 403 proves nothing about its path")
		}
		// The verified sign-in is published before the refusal, as an LDAP
		// one is, so the user exists to enrol.
		if u := w.user("alice"); u.Realm != "crowd" {
			t.Fatalf("alice: %+v", u)
		}
		w.call(http.MethodGet, crowdFile, w.crowdUser("bob"), "", http.StatusForbidden)
		w.call(http.MethodGet, crowdFile, basic("bob", "wrong"), "", http.StatusUnauthorized)
		if n := w.user("bob").FailedLogins; n != 1 {
			t.Fatalf("a refused Crowd password counted %d failures, want 1", n)
		}
		w.call(http.MethodGet, crowdFile, w.token, "", http.StatusOK)
		w.noSecrets()
	})
}
