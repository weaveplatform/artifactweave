package acceptance

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/netip"
	"runtime"
	"strings"
	"time"

	"github.com/cucumber/godog"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
)

// registerHTTPSSO binds http-sso.feature's steps: a trusted proxy in front
// of the running binary, dialing from a chosen loopback address, and the
// access log's user for a request.
func (w *world) registerHTTPSSO(sc *godog.ScenarioContext) {
	sc.Step(`^a trusted proxy dialing from "([^"]*)" asserts "([^"]*)" in front of the registry$`, w.proxyRegistry)
	sc.Step(`^I GET "([^"]*)" through the proxy$`, w.getThroughProxy)
	sc.Step(`^the access log names "([^"]*)" for GET "([^"]*)"$`, w.loggedUserIs)
	sc.Step(`^the access log never names "([^"]*)"$`, w.loggedUserNever)
}

// proxyRegistry starts accesstest's trusted proxy in front of the binary,
// asserting user in REMOTE_USER, names its base URL {proxy}, and creates
// the scenario's files directory, {dir}. A source
// other than 127.0.0.1 needs all of 127.0.0.0/8 on loopback, which only
// Linux has without setup, so elsewhere the scenario is skipped: a peer
// address the server does not trust is what the feature proves, and macOS
// and Windows cannot dial from one.
func (w *world) proxyRegistry(source, user string) error {
	src, err := netip.ParseAddr(source)
	if err != nil {
		return err
	}
	if src != netip.MustParseAddr("127.0.0.1") && runtime.GOOS != "linux" {
		w.t.Logf("skipped: dialing from %s needs Linux, where all of 127.0.0.0/8 is on loopback", src)
		return godog.ErrSkip
	}
	w.idp.proxy = accesstest.StartTrustedProxy(w.fixtureTB(), w.url, accesstest.ProxyOptions{
		Header: "REMOTE_USER", Value: func(*http.Request) string { return user }, SourceAddr: src,
	})
	if w.vars == nil {
		w.vars = map[string]string{}
	}
	w.vars["proxy"] = w.idp.proxy.URL()
	// {dir} expands to the scenario's files directory, which nothing else
	// in this feature creates before jf downloads into it.
	_, err = w.filesDir()
	return err
}

func (w *world) getThroughProxy(path string) error {
	if w.idp.proxy == nil {
		return fmt.Errorf("no trusted proxy is running")
	}
	saved := w.url
	w.url = w.idp.proxy.URL()
	defer func() { w.url = saved }()
	return w.get(path)
}

// loggedUsers are the users the access log names for method path, "" for
// a request it names none for.
func (w *world) loggedUsers(method, path string) []string {
	var out []string
	for _, line := range strings.Split(w.stderr.String(), "\n") {
		var rec struct{ Msg, Method, Path, User string }
		if json.Unmarshal([]byte(line), &rec) == nil && rec.Msg == "request" && rec.Method == method && rec.Path == path {
			out = append(out, rec.User)
		}
	}
	return out
}

// loggedUserIs waits, as serverAnswered does, for the access log line of
// the last GET of path, and fails unless it names user.
func (w *world) loggedUserIs(user, path string) error {
	deadline := time.Now().Add(auditLogWait)
	for {
		got := w.loggedUsers(http.MethodGet, path)
		if len(got) > 0 && got[len(got)-1] == user {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("the access log names %q for GET %s, want %q last", got, path, user)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func (w *world) loggedUserNever(user string) error {
	if err := w.awaitLoggedSoFar(); err != nil {
		return err
	}
	for _, line := range strings.Split(w.stderr.String(), "\n") {
		var rec struct{ Msg, User string }
		if json.Unmarshal([]byte(line), &rec) == nil && rec.Msg == "request" && rec.User == user {
			return fmt.Errorf("the access log names %q: %s", user, line)
		}
	}
	return nil
}
