package accesstest

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/go-chi/chi/v5"
)

// scimSequence is one provider's sequence with the names it must hold. The
// names are written here, not read from the steps, so a step cannot vanish
// from a sequence unnoticed: the two it lacks are the ones the provider's
// pages do not document (research 45, § "Provisioning clients").
type scimSequence struct {
	provider, kind string
	host           string
	steps          []SCIMStep
	names          []string
}

func scimSequences() []scimSequence {
	return []scimSequence{
		{
			"okta", "user", "developer.okta.com", OktaUserSteps(),
			// Okta sends no DELETE for a user.
			[]string{"lookup", "create", "read", "update", "deactivate", "reactivate"},
		},
		{
			"okta", "group", "developer.okta.com", OktaGroupSteps(),
			[]string{"lookup", "create", "add-member", "remove-member", "replace-members", "rename", "delete"},
		},
		{
			"entra", "user", "learn.microsoft.com", EntraUserSteps(),
			[]string{"lookup", "create", "read", "update", "deactivate", "reactivate", "delete"},
		},
		{
			"entra", "group", "learn.microsoft.com", EntraGroupSteps(),
			// Entra documents no replacement of the member list.
			[]string{"lookup", "create", "add-member", "remove-member", "rename", "delete"},
		},
	}
}

var scimSampleVars = map[string]string{
	"user": "scimq-alice", "group": "scimq-readers", "email": "alice@scimq.example",
	"member": "scimq-bob", "member2": "scimq-carol",
}

// TestUnitSCIMStepsCiteTheirSource: every step of the four sequences names an
// https page on the host its provider's documentation is served from, has a
// method and a path, uses only the five placeholders, and is JSON once they
// are substituted; the names are unique within a sequence and equal the list
// written in this test.
func TestUnitSCIMStepsCiteTheirSource(t *testing.T) {
	placeholder := regexp.MustCompile(`\{\{([^{}]*)\}\}`)
	for _, seq := range scimSequences() {
		t.Run(seq.provider+"/"+seq.kind, func(t *testing.T) {
			if got := SCIMStepNames(seq.steps); !slices.Equal(got, seq.names) {
				t.Errorf("steps %v, want %v", got, seq.names)
			}
			seen := map[string]bool{}
			for _, s := range seq.steps {
				if seen[s.Name] {
					t.Errorf("step %s appears twice", s.Name)
				}
				seen[s.Name] = true
				u, err := url.Parse(s.Source)
				if err != nil || u.Scheme != "https" || u.Host != seq.host {
					t.Errorf("%s: source %q, want an https page on %s", s.Name, s.Source, seq.host)
				}
				if s.Method == "" || !strings.HasPrefix(s.Path, "/") {
					t.Errorf("%s: method %q, path %q", s.Name, s.Method, s.Path)
				}
				all := s.Path + s.Body
				for _, v := range s.Query {
					all += strings.Join(v, "")
				}
				for _, m := range placeholder.FindAllStringSubmatch(all, -1) {
					if !slices.Contains(scimVariables, m[1]) {
						t.Errorf("%s: placeholder {{%s}} is not one of %v", s.Name, m[1], scimVariables)
					}
				}
				if s.Body != "" {
					body := s.Body
					for k, v := range scimSampleVars {
						body = strings.ReplaceAll(body, "{{"+k+"}}", v)
					}
					if !json.Valid([]byte(body)) {
						t.Errorf("%s: the body is not JSON once substituted: %s", s.Name, body)
					}
				}
			}
		})
	}
	if _, ok := SCIMStepNamed(OktaUserSteps(), SCIMDelete); ok {
		t.Error("Okta's user sequence has a delete step, which its documentation does not")
	}
	if _, ok := SCIMStepNamed(EntraGroupSteps(), SCIMReplaceMembers); ok {
		t.Error("Entra's group sequence has a replace-members step, which its documentation does not")
	}
	if s, ok := SCIMStepNamed(OktaGroupSteps(), SCIMRename); !ok || s.Method != http.MethodPatch {
		t.Errorf("Okta's rename: %+v, %v", s, ok)
	}
}

type scimRecorded struct {
	method, path, rawQuery, body string
	header                       http.Header
}

// scimRecorder is a chi server that records each request it gets and answers
// 204.
type scimRecorder struct {
	srv *httptest.Server
	mu  sync.Mutex
	got []scimRecorded
}

func startSCIMRecorder(t *testing.T, secure bool) *scimRecorder {
	t.Helper()
	rec := &scimRecorder{}
	r := chi.NewRouter()
	r.HandleFunc(SCIMBasePath+"/*", func(w http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(req.Body)
		rec.mu.Lock()
		rec.got = append(rec.got, scimRecorded{req.Method, req.URL.Path, req.URL.RawQuery, string(body), req.Header.Clone()})
		rec.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})
	if secure {
		rec.srv = httptest.NewTLSServer(r)
	} else {
		rec.srv = httptest.NewServer(r)
	}
	t.Cleanup(rec.srv.Close)
	return rec
}

func (r *scimRecorder) recorded() []scimRecorded {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.got)
}

// TestUnitSCIMClientSendsTheSteps: each client runs its sequences against a
// recording chi server over TLS, and what the server received equals the step
// after substitution, byte for byte: the method, the query as it is encoded,
// the body, and the path under SCIMBasePath. Okta's headers are its bearer
// credential and its user agent and no content type; Entra's are the bearer
// credential and a SCIM content type on a request with a body.
func TestUnitSCIMClientSendsTheSteps(t *testing.T) {
	const token = "scimq-test-token"
	replace := func(s string) string {
		var pairs []string
		for k, v := range scimSampleVars {
			pairs = append(pairs, "{{"+k+"}}", v)
		}
		return strings.NewReplacer(pairs...).Replace(s)
	}
	for _, provider := range []string{"okta", "entra"} {
		t.Run(provider, func(t *testing.T) {
			rec := startSCIMRecorder(t, true)
			c := NewOktaSCIM(t, rec.srv.URL, token, rec.srv.Client())
			if provider == "entra" {
				c = NewEntraSCIM(t, rec.srv.URL, token, rec.srv.Client())
			}
			var want []SCIMStep
			for _, seq := range scimSequences() {
				if seq.provider != provider {
					continue
				}
				answers := c.Run(seq.steps, scimSampleVars)
				for i, a := range answers {
					if a.Status != http.StatusNoContent {
						t.Errorf("%s %s: status %d", seq.kind, seq.steps[i].Name, a.Status)
					}
				}
				want = append(want, seq.steps...)
			}
			got := rec.recorded()
			if len(got) != len(want) {
				t.Fatalf("%d requests received, want %d", len(got), len(want))
			}
			sent := c.Requests()
			for i, step := range want {
				g := got[i]
				if g.method != step.Method || g.path != SCIMBasePath+replace(step.Path) || g.body != replace(step.Body) {
					t.Errorf("%s: received %s %s %q, want %s %s %q", step.Name, g.method, g.path, g.body,
						step.Method, SCIMBasePath+replace(step.Path), replace(step.Body))
				}
				wantQuery := url.Values{}
				for k, values := range step.Query {
					for _, v := range values {
						wantQuery.Add(k, replace(v))
					}
				}
				if g.rawQuery != wantQuery.Encode() {
					t.Errorf("%s: query %q, want %q", step.Name, g.rawQuery, wantQuery.Encode())
				}
				if sent[i].Name != step.Name || sent[i].Path != replace(step.Path) || sent[i].Body != replace(step.Body) {
					t.Errorf("%s: Requests holds %+v", step.Name, sent[i])
				}
				if auth := g.header.Get("Authorization"); auth != "Bearer "+token {
					t.Errorf("%s: Authorization %q", step.Name, auth)
				}
				if accept := g.header.Get("Accept"); accept != "" {
					t.Errorf("%s: Accept %q: no page records one", step.Name, accept)
				}
				contentType, userAgent := g.header.Get("Content-Type"), g.header.Get("User-Agent")
				switch {
				case provider == "okta" && (contentType != "" || userAgent != "Okta SCIM Client 1.0.0"):
					t.Errorf("%s: Okta sent Content-Type %q and User-Agent %q", step.Name, contentType, userAgent)
				case provider == "entra" && step.Body != "" && contentType != "application/scim+json":
					t.Errorf("%s: Entra sent Content-Type %q with a body", step.Name, contentType)
				case provider == "entra" && step.Body == "" && contentType != "":
					t.Errorf("%s: Entra sent Content-Type %q without a body", step.Name, contentType)
				case provider == "entra" && strings.Contains(userAgent, "Okta"):
					t.Errorf("%s: Entra sent User-Agent %q", step.Name, userAgent)
				}
			}
		})
	}
}

// scimFailing is a testing.TB whose Fatalf records the message and ends the
// goroutine instead of failing the test, so a test can see the client fail.
type scimFailing struct {
	testing.TB
	mu  sync.Mutex
	msg string
}

func (f *scimFailing) Fatalf(format string, args ...any) {
	f.mu.Lock()
	f.msg = format
	f.mu.Unlock()
	runtime.Goexit()
}

// scimFailure runs fn, which fails its test through the testing.TB it is
// given, on a goroutine of its own and returns what it failed with, or "".
func scimFailure(t *testing.T, fn func(tb testing.TB)) string {
	t.Helper()
	f := &scimFailing{TB: t}
	done := make(chan struct{})
	go func() {
		defer close(done)
		fn(f)
	}()
	<-done
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.msg
}

// TestUnitSCIMClientFailsOnMisuse: the client fails the test, and sends
// nothing, for a placeholder left unsubstituted, a variable no step has and a
// value that would change the request's shape; it fails on a transport error;
// and a status is never its failure.
func TestUnitSCIMClientFailsOnMisuse(t *testing.T) {
	rec := startSCIMRecorder(t, false)
	step, _ := SCIMStepNamed(OktaGroupSteps(), SCIMAddMember)
	for name, c := range map[string]struct {
		vars map[string]string
		want string
	}{
		"a placeholder left unsubstituted": {map[string]string{"group": "scimq-g"}, "was not substituted"},
		"an unknown variable":              {map[string]string{"group": "scimq-g", "member": "m", "owner": "o"}, "no placeholder"},
		"a value that needs escaping":      {map[string]string{"group": "scimq-g", "member": `m"x`}, "needs escaping"},
	} {
		msg := scimFailure(t, func(tb testing.TB) {
			NewOktaSCIM(tb, rec.srv.URL, "tok", nil).Do(step, c.vars)
		})
		if !strings.Contains(msg, c.want) {
			t.Errorf("%s: failed with %q, want it to say %q", name, msg, c.want)
		}
	}
	if n := len(rec.recorded()); n != 0 {
		t.Errorf("%d requests were sent by a misused client", n)
	}

	// A status is the caller's: a client with no http.Client of its own sends
	// through the default one and reports the answer.
	c := NewEntraSCIM(t, rec.srv.URL+"/", "tok", nil)
	if a := c.Do(step, map[string]string{"group": "scimq-g", "member": "scimq-m"}); a.Status != http.StatusNoContent || len(a.Body) != 0 {
		t.Errorf("answer %+v", a)
	}
	if got := rec.recorded(); len(got) != 1 || got[0].path != SCIMBasePath+"/Groups/scimq-g" {
		t.Errorf("recorded %+v", got)
	}

	rec.srv.Close()
	msg := scimFailure(t, func(tb testing.TB) {
		NewOktaSCIM(tb, rec.srv.URL, "tok", nil).Do(step, map[string]string{"group": "scimq-g", "member": "scimq-m"})
	})
	if msg == "" {
		t.Error("a transport error did not fail the test")
	}
	if _, ok := SCIMStepNamed(nil, SCIMCreate); ok {
		t.Error("a step was found in no sequence")
	}
}
