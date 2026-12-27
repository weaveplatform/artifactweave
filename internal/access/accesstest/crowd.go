package accesstest

import (
	"bytes"
	"crypto/subtle"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
)

// Crowd is a model of Crowd's REST API; not Atlassian Crowd (owner decision
// 3). It answers the usermanagement resources a Crowd client calls, in
// the shapes Atlassian documents ("Crowd REST Resources" and "JSON
// Requests and Responses", read 2026-12-21), on loopback over TLS: user
// authentication, SSO sessions with validation factors, users, nested
// group memberships in pages, and the SSO cookie configuration. Every
// request must carry the application's name and password as HTTP Basic.
//
// Endpoints, as Calls names them, under URL()+"/rest/usermanagement/1/":
// "authentication", "session", "session/{token}", "user",
// "user/group/nested" and "config/cookie".
type Crowd struct {
	*fixtureServer
	opts CrowdOptions

	mu       sync.Mutex
	users    map[string]*crowdUser
	sessions map[string]*crowdSession
	fault    CrowdFault
}

// CrowdOptions are the application the model admits.
type CrowdOptions struct {
	AppName, AppPassword string
}

// CrowdFault is a way the whole model misbehaves until the next Fault.
type CrowdFault string

// The faults a Crowd model can turn on. A wrong application password, an
// inactive user, an expired or unknown token and a validation-factor
// mismatch need no fault: the model answers them as Crowd does.
const (
	// CrowdHealthy turns every fault off.
	CrowdHealthy CrowdFault = ""
	// CrowdDown closes every connection without an answer.
	CrowdDown CrowdFault = "down"
	// CrowdServerError answers every request 500.
	CrowdServerError CrowdFault = "5xx"
	// CrowdSlow withholds every answer for CrowdSlowDelay. A client that
	// goes away first has its connection closed without an answer.
	CrowdSlow CrowdFault = "slow"
	// CrowdRedirect answers every request 302 to another path of the
	// model, which a Crowd client must not follow.
	CrowdRedirect CrowdFault = "redirect"
	// CrowdMalformed answers every request 200 with a body that is not
	// JSON.
	CrowdMalformed CrowdFault = "malformed"
	// CrowdGroupsError answers 500 to the nested group endpoint alone, so a
	// password check succeeds while the user's groups cannot be read.
	CrowdGroupsError CrowdFault = "groups-5xx"
)

// CrowdSlowDelay is how long CrowdSlow withholds an answer: longer than
// any client should wait for Crowd.
const CrowdSlowDelay = time.Minute

// crowdBase is the REST path under the model's URL.
const crowdBase = "/rest/usermanagement/1/"

type crowdUser struct {
	name, password, email string
	active                bool
	groups                []string
}

type crowdSession struct {
	user, remoteAddress string
	expired             bool
}

// StartCrowd starts a Crowd model admitting opts' application until t
// ends.
func StartCrowd(t testing.TB, opts CrowdOptions) *Crowd {
	t.Helper()
	c := &Crowd{opts: opts, users: map[string]*crowdUser{}, sessions: map[string]*crowdSession{}}
	c.fixtureServer = startFixtureServer(t, func(r chi.Router) {
		r.Use(c.faults, c.application)
		r.Route("/crowd"+crowdBase, func(r chi.Router) {
			r.Post("/authentication", c.authentication)
			r.Post("/session", c.createSession)
			r.Get("/session/{token}", c.getSession)
			r.Post("/session/{token}", c.validateSession)
			r.Delete("/session/{token}", c.deleteSession)
			r.Get("/user", c.user)
			r.Get("/user/group/nested", c.nestedGroups)
			r.Get("/config/cookie", c.cookieConfig)
		})
	})
	return c
}

// URL is Crowd's base URL, as a Crowd client is configured with:
// https://127.0.0.1:port/crowd.
func (c *Crowd) URL() string { return c.fixtureServer.URL() + "/crowd" }

// Calls is how many requests endpoint received, named relative to the
// REST base, such as "session/{token}".
func (c *Crowd) Calls(endpoint string) int {
	return c.fixtureServer.Calls("/crowd" + crowdBase + endpoint)
}

// AddUser adds a user with a password, an email, whether the account is
// active, and the groups it is a member of, directly or nested.
func (c *Crowd) AddUser(name, password, email string, active bool, groups ...string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.users[name] = &crowdUser{name: name, password: password, email: email, active: active, groups: groups}
}

// IssueToken opens an SSO session for name, bound to the remote address
// 127.0.0.1, as a session made through the API from loopback is, and
// returns its token.
func (c *Crowd) IssueToken(name string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	tok := randomToken()
	c.sessions[tok] = &crowdSession{user: name, remoteAddress: "127.0.0.1"}
	return tok
}

// ExpireToken ends the session of token, which Crowd then answers as
// invalid.
func (c *Crowd) ExpireToken(token string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if s, ok := c.sessions[token]; ok {
		s.expired = true
	}
}

// Fault turns f on, replacing the fault before it; CrowdHealthy turns
// faults off.
func (c *Crowd) Fault(f CrowdFault) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.fault = f
}

func (c *Crowd) faults(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		f := c.fault
		c.mu.Unlock()
		switch f {
		case CrowdDown:
			if hj, ok := w.(http.Hijacker); ok {
				if conn, _, err := hj.Hijack(); err == nil {
					_ = conn.Close()
					return
				}
			}
			http.Error(w, "down", http.StatusServiceUnavailable)
			return
		case CrowdServerError:
			http.Error(w, "Crowd failed", http.StatusInternalServerError)
			return
		case CrowdRedirect:
			// To a model endpoint, so a client that followed it would be counted there.
			http.Redirect(w, r, "/crowd"+crowdBase+"config/cookie", http.StatusFound)
			return
		case CrowdMalformed:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte("{"))
			return
		case CrowdGroupsError:
			if r.URL.Path == "/crowd"+crowdBase+"user/group/nested" {
				http.Error(w, "Crowd failed", http.StatusInternalServerError)
				return
			}
		case CrowdSlow:
			// net/http notices a client that went away only once the
			// request body is read; without this, a POST's handler would
			// hold its connection, and the test server's Close, for the
			// whole delay.
			//
			// A client that went away gets no answer at all. Returning
			// here would have net/http write an empty 200, and a TLS
			// client that gives up sends its close alert before it closes
			// the socket: the server sees the alert, ends the request's
			// context, and that 200 can still reach a client which reads
			// it as Crowd's success (#2729).
			body, err := io.ReadAll(r.Body)
			if err != nil {
				panic(http.ErrAbortHandler)
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
			select {
			case <-r.Context().Done():
				panic(http.ErrAbortHandler)
			case <-time.After(CrowdSlowDelay):
			}
		}
		next.ServeHTTP(w, r)
	})
}

// application answers 401 to a request without the application's name and
// password.
func (c *Crowd) application(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name, password, ok := r.BasicAuth()
		if !ok || name != c.opts.AppName || subtle.ConstantTimeCompare([]byte(password), []byte(c.opts.AppPassword)) != 1 {
			w.Header().Set("WWW-Authenticate", `Basic realm="Crowd REST Service"`)
			http.Error(w, "Application failed to authenticate", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// crowdError is Crowd's error entity.
func crowdError(w http.ResponseWriter, status int, reason, message string) {
	writeJSON(w, status, map[string]string{"reason": reason, "message": message})
}

func (u *crowdUser) entity() map[string]any {
	return map[string]any{
		"name": u.name, "first-name": u.name, "last-name": u.name, "display-name": u.name,
		"email": u.email, "active": u.active,
	}
}

// check is the user name and password's verdict: the user, or the reason
// Crowd refuses them.
func (c *Crowd) check(name, password string) (*crowdUser, string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	u, ok := c.users[name]
	switch {
	case !ok:
		return nil, "USER_NOT_FOUND"
	case subtle.ConstantTimeCompare([]byte(password), []byte(u.password)) != 1:
		return nil, "INVALID_USER_AUTHENTICATION"
	case !u.active:
		return nil, "INACTIVE_ACCOUNT"
	}
	return u, ""
}

// authentication answers POST /authentication?username=…, {"value": password}.
func (c *Crowd) authentication(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Value string `json:"value"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		crowdError(w, http.StatusBadRequest, "ILLEGAL_ARGUMENT", err.Error())
		return
	}
	u, reason := c.check(r.URL.Query().Get("username"), body.Value)
	if u == nil {
		crowdError(w, http.StatusBadRequest, reason, "authentication failed")
		return
	}
	writeJSON(w, http.StatusOK, u.entity())
}

type validationFactors struct {
	ValidationFactors []struct {
		Name  string `json:"name"`
		Value string `json:"value"`
	} `json:"validationFactors"` //nolint:tagliatelle // Crowd's wire name
}

func (v validationFactors) remoteAddress() string {
	for _, f := range v.ValidationFactors {
		if f.Name == "remote_address" {
			return f.Value
		}
	}
	return ""
}

// createSession answers POST /session: an authentication context with the
// user name, password and validation factors opens a session, 201 with
// its token.
func (c *Crowd) createSession(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Username          string            `json:"username"`
		Password          string            `json:"password"`
		ValidationFactors validationFactors `json:"validation-factors"` //nolint:tagliatelle // Crowd's wire name
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		crowdError(w, http.StatusBadRequest, "ILLEGAL_ARGUMENT", err.Error())
		return
	}
	u, reason := c.check(body.Username, body.Password)
	if u == nil {
		crowdError(w, http.StatusBadRequest, reason, "authentication failed")
		return
	}
	tok := randomToken()
	c.mu.Lock()
	c.sessions[tok] = &crowdSession{user: u.name, remoteAddress: body.ValidationFactors.remoteAddress()}
	c.mu.Unlock()
	w.Header().Set("Location", c.URL()+crowdBase+"session/"+tok)
	writeJSON(w, http.StatusCreated, map[string]any{"token": tok, "user": map[string]string{"name": u.name}})
}

// session is the live session of the request's token, or nil once Crowd
// has answered that it is invalid.
func (c *Crowd) session(w http.ResponseWriter, r *http.Request) (string, *crowdSession) {
	tok := chi.URLParam(r, "token")
	c.mu.Lock()
	s, ok := c.sessions[tok]
	c.mu.Unlock()
	if !ok || s.expired {
		crowdError(w, http.StatusNotFound, "INVALID_SSO_TOKEN", "token does not exist or has expired")
		return "", nil
	}
	return tok, s
}

func (c *Crowd) getSession(w http.ResponseWriter, r *http.Request) {
	if tok, s := c.session(w, r); s != nil {
		writeJSON(w, http.StatusOK, map[string]any{"token": tok, "user": map[string]string{"name": s.user}})
	}
}

// validateSession answers POST /session/{token}: the session is valid only
// for the validation factors it was opened with.
func (c *Crowd) validateSession(w http.ResponseWriter, r *http.Request) {
	tok, s := c.session(w, r)
	if s == nil {
		return
	}
	var body validationFactors
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		crowdError(w, http.StatusBadRequest, "ILLEGAL_ARGUMENT", err.Error())
		return
	}
	if body.remoteAddress() != s.remoteAddress {
		crowdError(w, http.StatusBadRequest, "INVALID_SSO_TOKEN", "validation factors do not match")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"token": tok, "user": map[string]string{"name": s.user}})
}

func (c *Crowd) deleteSession(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	delete(c.sessions, chi.URLParam(r, "token"))
	c.mu.Unlock()
	w.WriteHeader(http.StatusNoContent)
}

func (c *Crowd) lookup(w http.ResponseWriter, r *http.Request) *crowdUser {
	name := r.URL.Query().Get("username")
	c.mu.Lock()
	u, ok := c.users[name]
	c.mu.Unlock()
	if !ok {
		crowdError(w, http.StatusNotFound, "USER_NOT_FOUND", "user <"+name+"> does not exist")
		return nil
	}
	return u
}

func (c *Crowd) user(w http.ResponseWriter, r *http.Request) {
	if u := c.lookup(w, r); u != nil {
		writeJSON(w, http.StatusOK, u.entity())
	}
}

// nestedGroups answers a page of the user's groups, by start-index and
// max-results (default 0 and 1000).
func (c *Crowd) nestedGroups(w http.ResponseWriter, r *http.Request) {
	u := c.lookup(w, r)
	if u == nil {
		return
	}
	start, limit := 0, 1000
	if v, err := strconv.Atoi(r.URL.Query().Get("start-index")); err == nil && v >= 0 {
		start = v
	}
	if v, err := strconv.Atoi(r.URL.Query().Get("max-results")); err == nil && v > 0 {
		limit = v
	}
	groups := slices.Sorted(slices.Values(u.groups))
	page := []map[string]string{}
	for _, g := range groups[min(start, len(groups)):min(start+limit, len(groups))] {
		page = append(page, map[string]string{"name": g})
	}
	writeJSON(w, http.StatusOK, map[string]any{"expand": "group", "groups": page})
}

func (c *Crowd) cookieConfig(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"domain": "", "name": "crowd.token_key", "secure": true})
}
