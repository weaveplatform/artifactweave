package accesstest

import (
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
)

// SCIMClient is a scripted client: it replays documented requests and is
// neither Okta nor Microsoft Entra ID (owner decision 38). It sends each step
// to baseURL + SCIMBasePath + Path with the headers research 45 SR-25 records
// for its provider, and hands back each answer unjudged: it never validates
// the server's answer and never retries on its own, so a retry is a test
// sending a step twice.
type SCIMClient struct {
	t        testing.TB
	base     string
	token    string
	hc       *http.Client
	provider string
	// header is what the provider sends on every request, and bodyHeader what
	// it adds to a request that has a body.
	header, bodyHeader http.Header

	mu   sync.Mutex
	sent []SCIMStep
}

// SCIMAnswer is what the server answered a step.
type SCIMAnswer struct {
	Status int
	Header http.Header
	Body   []byte
}

// NewOktaSCIM is a scripted client of Okta's requests. Okta documents its
// credential only as "configured" (the JFrog recipe sets the token as an HTTP
// header), so it sends the bearer form, and it documents the user agent "Okta
// SCIM Client 1.0.0" and no Content-Type or Accept (research 45 SR-25).
// baseURL is the server's root, such as an httptest server's URL; hc must
// trust it.
func NewOktaSCIM(t testing.TB, baseURL, token string, hc *http.Client) *SCIMClient {
	t.Helper()
	c := newSCIMClient(t, "Okta", baseURL, token, hc)
	c.header.Set("User-Agent", "Okta SCIM Client 1.0.0")
	return c
}

// NewEntraSCIM is a scripted client of Microsoft Entra ID's requests. Entra
// sends Authorization: Bearer, and Content-Type: application/scim+json on a
// request with a body; the pages read show no Accept and no user agent
// (research 45 SR-25).
func NewEntraSCIM(t testing.TB, baseURL, token string, hc *http.Client) *SCIMClient {
	t.Helper()
	c := newSCIMClient(t, "Entra", baseURL, token, hc)
	c.bodyHeader.Set("Content-Type", "application/scim+json")
	return c
}

func newSCIMClient(t testing.TB, provider, baseURL, token string, hc *http.Client) *SCIMClient {
	t.Helper()
	if hc == nil {
		hc = http.DefaultClient
	}
	c := &SCIMClient{
		t: t, base: strings.TrimSuffix(baseURL, "/"), token: token, hc: hc, provider: provider,
		header: http.Header{}, bodyHeader: http.Header{},
	}
	c.header.Set("Authorization", "Bearer "+token)
	return c
}

// scimVariables are the only names a step may hold between {{ and }}.
var scimVariables = []string{"user", "group", "email", "member", "member2"}

// scimLeftover finds a placeholder that was not substituted.
var scimLeftover = regexp.MustCompile(`\{\{[^{}]*\}\}`)

// Do substitutes vars into step, sends it and returns the answer. It fails the
// test only on a transport error, on a variable it does not know, on a value
// that would change the request's shape, or on a placeholder left
// unsubstituted; a status is the caller's to assert.
func (c *SCIMClient) Do(step SCIMStep, vars map[string]string) SCIMAnswer {
	c.t.Helper()
	sent := c.expand(step, vars)
	target := c.base + SCIMBasePath + sent.Path
	if len(sent.Query) > 0 {
		target += "?" + sent.Query.Encode()
	}
	var body io.Reader
	if sent.Body != "" {
		body = strings.NewReader(sent.Body)
	}
	req, err := http.NewRequestWithContext(c.t.Context(), sent.Method, target, body)
	if err != nil {
		c.t.Fatalf("%s %s: %v", c.provider, step.Name, err)
	}
	for k, v := range c.header {
		req.Header[k] = append([]string(nil), v...)
	}
	if sent.Body != "" {
		for k, v := range c.bodyHeader {
			req.Header[k] = append([]string(nil), v...)
		}
	}
	c.mu.Lock()
	c.sent = append(c.sent, sent)
	c.mu.Unlock()
	resp, err := c.hc.Do(req)
	if err != nil {
		c.t.Fatalf("%s %s: %v", c.provider, step.Name, err)
	}
	defer func() { _ = resp.Body.Close() }()
	answer, err := io.ReadAll(resp.Body)
	if err != nil {
		c.t.Fatalf("%s %s: reading the answer: %v", c.provider, step.Name, err)
	}
	return SCIMAnswer{Status: resp.StatusCode, Header: resp.Header.Clone(), Body: answer}
}

// Run sends steps in order with the same vars and returns each answer. It
// does not stop at a status it did not expect.
func (c *SCIMClient) Run(steps []SCIMStep, vars map[string]string) []SCIMAnswer {
	c.t.Helper()
	answers := make([]SCIMAnswer, 0, len(steps))
	for _, s := range steps {
		answers = append(answers, c.Do(s, vars))
	}
	return answers
}

// Requests are the steps sent so far, in order, with their placeholders
// substituted: the requests as they went on the wire.
func (c *SCIMClient) Requests() []SCIMStep {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]SCIMStep, len(c.sent))
	for i, s := range c.sent {
		s.Query = cloneValues(s.Query)
		out[i] = s
	}
	return out
}

// expand is step with each of vars substituted. A value is inserted as it is,
// into a path, a query value and a JSON body alike, so one that holds a
// character any of them would have to escape is a test's mistake and fails it.
func (c *SCIMClient) expand(step SCIMStep, vars map[string]string) SCIMStep {
	c.t.Helper()
	known := map[string]bool{}
	for _, name := range scimVariables {
		known[name] = true
	}
	for name, value := range vars {
		if !known[name] {
			c.t.Fatalf("%s %s: no placeholder {{%s}}", c.provider, step.Name, name)
		}
		if strings.ContainsAny(value, "\"\\/?#%{} \r\n\t") {
			c.t.Fatalf("%s %s: the value %q of {{%s}} needs escaping", c.provider, step.Name, value, name)
		}
	}
	sub := func(s string) string {
		for _, name := range scimVariables {
			if value, ok := vars[name]; ok {
				s = strings.ReplaceAll(s, "{{"+name+"}}", value)
			}
		}
		if m := scimLeftover.FindString(s); m != "" {
			c.t.Fatalf("%s %s: %s was not substituted", c.provider, step.Name, m)
		}
		return s
	}
	step.Path, step.Body = sub(step.Path), sub(step.Body)
	query := cloneValues(step.Query)
	for _, values := range query {
		for i := range values {
			values[i] = sub(values[i])
		}
	}
	step.Query = query
	return step
}

func cloneValues(v url.Values) url.Values {
	if v == nil {
		return nil
	}
	out := make(url.Values, len(v))
	for k, values := range v {
		out[k] = append([]string(nil), values...)
	}
	return out
}
