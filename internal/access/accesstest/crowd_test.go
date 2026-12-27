package accesstest

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"
)

// crowdCall is one request to the model as a Crowd client makes it.
type crowdCall struct {
	t      *testing.T
	c      *Crowd
	client *http.Client
	app    [2]string
}

func (cc crowdCall) do(ctx context.Context, method, path, body string) (int, map[string]any, error) {
	cc.t.Helper()
	var r io.Reader
	if body != "" {
		r = strings.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, cc.c.URL()+crowdBase+path, r)
	if err != nil {
		cc.t.Fatal(err)
	}
	req.SetBasicAuth(cc.app[0], cc.app[1])
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, err := cc.client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	var doc map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&doc)
	return resp.StatusCode, doc, nil
}

func (cc crowdCall) must(method, path, body string) (int, map[string]any) {
	cc.t.Helper()
	status, doc, err := cc.do(cc.t.Context(), method, path, body)
	if err != nil {
		cc.t.Fatal(err)
	}
	return status, doc
}

// TestUnitCrowdModel covers every endpoint and every behaviour the model
// answers as Crowd does, and each fault toggle, with call counts.
func TestUnitCrowdModel(t *testing.T) {
	c := StartCrowd(t, CrowdOptions{AppName: "artifactweave", AppPassword: "app-secret"})
	c.AddUser("alice", "alice-pw", "alice@example.test", true, "readers", "deployers", "admins")
	c.AddUser("ivan", "ivan-pw", "ivan@example.test", false)
	cc := crowdCall{t: t, c: c, client: clientFor(c.CertPool()), app: [2]string{"artifactweave", "app-secret"}}

	// The application must authenticate.
	wrong := cc
	wrong.app[1] = "nope"
	if status, _ := wrong.must(http.MethodGet, "config/cookie", ""); status != http.StatusUnauthorized {
		t.Fatalf("a wrong application password: %d", status)
	}

	// Authentication.
	for _, tc := range []struct {
		user, pw string
		status   int
		reason   string
	}{
		{"alice", "alice-pw", http.StatusOK, ""},
		{"alice", "wrong", http.StatusBadRequest, "INVALID_USER_AUTHENTICATION"},
		{"ivan", "ivan-pw", http.StatusBadRequest, "INACTIVE_ACCOUNT"},
		{"nobody", "x", http.StatusBadRequest, "USER_NOT_FOUND"},
	} {
		status, doc := cc.must(http.MethodPost, "authentication?username="+tc.user, `{"value":"`+tc.pw+`"}`)
		if status != tc.status || (tc.reason != "" && doc["reason"] != tc.reason) || (tc.reason == "" && doc["email"] != "alice@example.test") {
			t.Errorf("authenticate %s: %d %v", tc.user, status, doc)
		}
	}
	if status, _ := cc.must(http.MethodPost, "authentication?username=alice", `{`); status != http.StatusBadRequest {
		t.Errorf("a malformed authentication: %d", status)
	}

	// Sessions and validation factors.
	factors := func(addr string) string {
		return `{"validationFactors":[{"name":"remote_address","value":"` + addr + `"}]}`
	}
	status, doc := cc.must(http.MethodPost, "session",
		`{"username":"alice","password":"alice-pw","validation-factors":`+factors("10.0.0.5")+`}`)
	tok, _ := doc["token"].(string)
	if status != http.StatusCreated || tok == "" {
		t.Fatalf("create session: %d %v", status, doc)
	}
	if status, _ := cc.must(http.MethodPost, "session", `{"username":"ivan","password":"ivan-pw"}`); status != http.StatusBadRequest {
		t.Errorf("a session for an inactive user: %d", status)
	}
	if status, _ := cc.must(http.MethodPost, "session", `[`); status != http.StatusBadRequest {
		t.Errorf("a malformed session request: %d", status)
	}
	if status, doc := cc.must(http.MethodGet, "session/"+tok, ""); status != http.StatusOK || doc["token"] != tok {
		t.Errorf("get session: %d %v", status, doc)
	}
	if status, _ := cc.must(http.MethodPost, "session/"+tok, factors("10.0.0.5")); status != http.StatusOK {
		t.Errorf("validate with the same address: %d", status)
	}
	if status, doc := cc.must(http.MethodPost, "session/"+tok, factors("10.0.0.6")); status != http.StatusBadRequest || doc["reason"] != "INVALID_SSO_TOKEN" {
		t.Errorf("a validation-factor mismatch: %d %v", status, doc)
	}
	if status, _ := cc.must(http.MethodPost, "session/"+tok, `{`); status != http.StatusBadRequest {
		t.Errorf("a malformed validation: %d", status)
	}
	issued := c.IssueToken("alice")
	if status, _ := cc.must(http.MethodPost, "session/"+issued, factors("127.0.0.1")); status != http.StatusOK {
		t.Errorf("an issued token: %d", status)
	}
	c.ExpireToken(issued)
	c.ExpireToken("never-issued")
	for _, bad := range []string{issued, "unknown"} {
		if status, doc := cc.must(http.MethodPost, "session/"+bad, factors("127.0.0.1")); status != http.StatusNotFound || doc["reason"] != "INVALID_SSO_TOKEN" {
			t.Errorf("token %s: %d %v", bad, status, doc)
		}
	}
	if status, _ := cc.must(http.MethodDelete, "session/"+tok, ""); status != http.StatusNoContent {
		t.Errorf("delete session: %d", status)
	}
	if status, _ := cc.must(http.MethodGet, "session/"+tok, ""); status != http.StatusNotFound {
		t.Errorf("a deleted session: %d", status)
	}

	// Users and nested groups in pages.
	if status, doc := cc.must(http.MethodGet, "user?username=ivan", ""); status != http.StatusOK || doc["active"] != false {
		t.Errorf("user: %d %v", status, doc)
	}
	if status, doc := cc.must(http.MethodGet, "user?username=nobody", ""); status != http.StatusNotFound || doc["reason"] != "USER_NOT_FOUND" {
		t.Errorf("an unknown user: %d %v", status, doc)
	}
	page := func(q string) []string {
		t.Helper()
		status, doc := cc.must(http.MethodGet, "user/group/nested?username=alice"+q, "")
		if status != http.StatusOK {
			t.Fatalf("groups: %d", status)
		}
		var names []string
		for _, g := range doc["groups"].([]any) {
			names = append(names, g.(map[string]any)["name"].(string))
		}
		return names
	}
	if got := page(""); strings.Join(got, ",") != "admins,deployers,readers" {
		t.Errorf("all groups %v", got)
	}
	if got := page("&start-index=1&max-results=1"); strings.Join(got, ",") != "deployers" {
		t.Errorf("page 2 %v", got)
	}
	if got := page("&start-index=9"); len(got) != 0 {
		t.Errorf("past the end %v", got)
	}
	if status, _ := cc.must(http.MethodGet, "user/group/nested?username=nobody", ""); status != http.StatusNotFound {
		t.Errorf("groups of an unknown user: %d", status)
	}
	if status, doc := cc.must(http.MethodGet, "config/cookie", ""); status != http.StatusOK || doc["name"] != "crowd.token_key" {
		t.Errorf("cookie config: %d %v", status, doc)
	}

	// Faults.
	c.Fault(CrowdServerError)
	if status, _ := cc.must(http.MethodGet, "config/cookie", ""); status != http.StatusInternalServerError {
		t.Errorf("5xx: %d", status)
	}
	c.Fault(CrowdDown)
	if _, _, err := cc.do(t.Context(), http.MethodGet, "config/cookie", ""); err == nil {
		t.Error("down answered")
	}
	c.Fault(CrowdSlow)
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	if _, _, err := cc.do(ctx, http.MethodGet, "config/cookie", ""); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("slow: %v", err)
	}
	c.Fault(CrowdRedirect)
	if status, _ := cc.must(http.MethodGet, "config/cookie", ""); status != http.StatusFound {
		t.Errorf("redirect: %d", status)
	}
	c.Fault(CrowdMalformed)
	if status, doc := cc.must(http.MethodGet, "config/cookie", ""); status != http.StatusOK || doc != nil {
		t.Errorf("malformed: %d %v", status, doc)
	}
	c.Fault(CrowdGroupsError)
	if status, _ := cc.must(http.MethodGet, "user/group/nested?username=alice", ""); status != http.StatusInternalServerError {
		t.Errorf("groups 5xx: %d", status)
	}
	c.Fault(CrowdHealthy)
	if status, _ := cc.must(http.MethodGet, "config/cookie", ""); status != http.StatusOK {
		t.Errorf("healthy again: %d", status)
	}

	for endpoint, want := range map[string]int{
		"authentication": 5, "session": 3, "session/{token}": 9, "user": 2, "user/group/nested": 5,
	} {
		if got := c.Calls(endpoint); got != want {
			t.Errorf("Calls(%q) = %d, want %d", endpoint, got, want)
		}
	}
	// Eight requests, and the transport may send the one CrowdDown dropped
	// again on a fresh connection.
	if got := c.Calls("config/cookie"); got < 8 || got > 9 {
		t.Errorf("Calls(config/cookie) = %d, want 8 or 9", got)
	}
}

// TestUnitCrowdSlowNeverAnswersAClientThatLeft: a client that gives up on
// a slow Crowd is answered nothing. The client here ends its side of the
// TLS connection and keeps reading, which is the moment between a real
// client's close alert and its socket close, held open: an empty 200
// written then would be read as Crowd's success by a call that needs no
// body, such as a session validation (#2729).
func TestUnitCrowdSlowNeverAnswersAClientThatLeft(t *testing.T) {
	c := StartCrowd(t, CrowdOptions{AppName: "artifactweave", AppPassword: "app-secret"})
	c.Fault(CrowdSlow)
	u, err := url.Parse(c.URL())
	if err != nil {
		t.Fatal(err)
	}
	for _, request := range []string{
		"DELETE /crowd" + crowdBase + "session/any HTTP/1.1\r\nHost: " + u.Host + "\r\n\r\n",
		"POST /crowd" + crowdBase + "session/any HTTP/1.1\r\nHost: " + u.Host + "\r\nContent-Length: 2\r\n\r\n{}",
	} {
		dialer := tls.Dialer{Config: &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: c.CertPool()}}
		conn, err := dialer.DialContext(t.Context(), "tcp", u.Host)
		if err != nil {
			t.Fatal(err)
		}
		secure := conn.(*tls.Conn) //nolint:forcetypeassert // tls.Dialer's documented type
		if _, err := io.WriteString(secure, request); err != nil {
			t.Fatal(err)
		}
		if err := secure.CloseWrite(); err != nil {
			t.Fatal(err)
		}
		// Far below CrowdSlowDelay: a model that still held the request
		// would fail here and not after a minute.
		if err := secure.SetReadDeadline(time.Now().Add(20 * time.Second)); err != nil {
			t.Fatal(err)
		}
		answer, err := io.ReadAll(secure)
		_ = secure.Close()
		if len(answer) != 0 {
			t.Fatalf("a client that left was answered %q", answer)
		}
		if errors.Is(err, os.ErrDeadlineExceeded) {
			t.Fatal("the model held the connection of a client that left")
		}
	}
	if got := c.Calls("session/{token}"); got != 2 {
		t.Fatalf("Calls(session/{token}) = %d, want 2", got)
	}
}
