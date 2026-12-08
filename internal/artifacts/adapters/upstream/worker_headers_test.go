package upstream

import (
	"context"
	"crypto/tls"
	"errors"
	"net/http"
	"slices"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/upstream/fakeupstream"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote"
)

// workerHooks answers each hook with one header, and records which ran.
type workerHooks struct {
	ran          []string
	downloadErr  error
	infoHeader   http.Header
	downloadHead http.Header
}

func (h *workerHooks) exchange() *remote.ExchangeHooks {
	return &remote.ExchangeHooks{
		BeforeInfo: func(context.Context) (http.Header, error) {
			h.ran = append(h.ran, "info")
			return h.infoHeader, nil
		},
		BeforeDownload: func(context.Context) (http.Header, error) {
			h.ran = append(h.ran, "download")
			return h.downloadHead, h.downloadErr
		},
	}
}

// credentialed is a TLS upstream behind a remote with a user, a password
// and a custom header, through the real credential preparation, which
// drops every header a request was not given.
func credentialed(t *testing.T, others ...*fakeupstream.Server) (*fakeupstream.Server, *Client) {
	t.Helper()
	s := fakeupstream.New(t, fakeupstream.Options{TLS: &tls.Config{MinVersion: tls.VersionTLS12}})
	st := inmem.New()
	c := repo.Config{
		Key: "hooked", Class: repo.Remote, URL: s.URL, Username: "repo-user", Password: "repo-password",
		CustomHTTPHeaders: []repo.CustomHTTPHeader{{Name: "X-Custom", Value: "configured"}},
	}
	saveRepo(t, st, c)
	origins := []string{s.URL}
	for _, o := range others {
		origins = append(origins, o.URL)
	}
	r := resolverFor(t, st, ResolverOptions{
		RootCAsPEM: rootsFor(append([]*fakeupstream.Server{s}, others...)...), AllowedPrivateOrigins: origins,
	})
	return s, clientFor(t, c, resolveFor(t, r, c))
}

const basicRepoUser = "Basic cmVwby11c2VyOnJlcG8tcGFzc3dvcmQ="

// The remote Workers' headers (HOOK-10) go out after the credential
// preparation: BeforeInfo's on the HEAD preflight alone, BeforeDownload's
// on the GET alone, and a worker's Authorization or custom header never
// replaces the repository's.
func TestAccWorkerHeadersFollowTheirExchange(t *testing.T) {
	s, c := credentialed(t)
	s.Set("/item", fakeupstream.Resource{Body: []byte("item")})
	h := &workerHooks{
		infoHeader:   http.Header{"X-Info": {"i1"}, "Authorization": {"Bearer worker"}},
		downloadHead: http.Header{"X-Trace": {"w1"}, "Host": {"evil.example"}},
	}
	res, err := c.Fetch(t.Context(), remote.Request{Method: http.MethodGet, Path: "item", Hooks: h.exchange()})
	if err != nil {
		t.Fatal(err)
	}
	if body(t, res) != "item" || !slices.Equal(h.ran, []string{"info", "download"}) {
		t.Fatalf("ran %v", h.ran)
	}
	reqs := s.Requests()
	if len(reqs) != 2 || reqs[0].Method != http.MethodHead || reqs[1].Method != http.MethodGet {
		t.Fatal(reqs)
	}
	head, get := reqs[0], reqs[1]
	if !head.HeaderMatches("X-Info", "i1") || head.HeaderMatches("X-Trace", "w1") ||
		!head.HeaderMatches("Authorization", basicRepoUser) || !head.HeaderMatches("X-Custom", "configured") {
		t.Fatalf("HEAD %v", head.Header)
	}
	if !get.HeaderMatches("X-Trace", "w1") || get.HeaderMatches("X-Info", "i1") ||
		!get.HeaderMatches("Authorization", basicRepoUser) || get.Host == "evil.example" {
		t.Fatalf("GET %v to %s", get.Header, get.Host)
	}
}

// An exchange Info marks runs BeforeInfo even sent as a GET, and a HEAD
// sent as it is runs BeforeInfo alone.
func TestAccWorkerHeadersInfoExchanges(t *testing.T) {
	s, c := credentialed(t)
	s.Set("/item", fakeupstream.Resource{Body: []byte("item")})
	h := &workerHooks{infoHeader: http.Header{"X-Info": {"i1"}}}
	res, err := c.Do(t.Context(), remote.Request{Method: http.MethodGet, Path: "item", Info: true, Hooks: h.exchange()})
	if err != nil {
		t.Fatal(err)
	}
	body(t, res)
	res, err = c.Fetch(t.Context(), remote.Request{Method: http.MethodHead, Path: "item", Hooks: h.exchange()})
	if err != nil {
		t.Fatal(err)
	}
	body(t, res)
	if !slices.Equal(h.ran, []string{"info", "info"}) {
		t.Fatalf("ran %v", h.ran)
	}
	for _, r := range s.Requests() {
		if !r.HeaderMatches("X-Info", "i1") {
			t.Fatalf("%s %v", r.Method, r.Header)
		}
	}
}

// A refusal from BeforeDownload ends the exchange after the HEAD, before
// any GET is sent, and comes back as it is.
func TestAccWorkerHeadersRefusalSendsNoGET(t *testing.T) {
	s, c := credentialed(t)
	s.Set("/item", fakeupstream.Resource{Body: []byte("item")})
	refused := errors.New("refused by worker")
	h := &workerHooks{downloadErr: refused}
	_, err := c.Fetch(t.Context(), remote.Request{Method: http.MethodGet, Path: "item", Hooks: h.exchange()})
	if !errors.Is(err, refused) || s.Count(http.MethodGet, "") != 0 || s.Count(http.MethodHead, "") != 1 {
		t.Fatal(err, s.Requests())
	}
}

// A worker's headers follow a redirect on the first request's origin and
// are never sent across origins.
func TestAccWorkerHeadersStayOnTheOrigin(t *testing.T) {
	other := fakeupstream.New(t, fakeupstream.Options{TLS: &tls.Config{MinVersion: tls.VersionTLS12}})
	other.Set("/item", fakeupstream.Resource{Body: []byte("away")})
	s, c := credentialed(t, other)
	s.Set("/same", fakeupstream.Resource{Redirect: s.URL + "/item"})
	s.Set("/away", fakeupstream.Resource{Redirect: other.URL + "/item"})
	s.Set("/item", fakeupstream.Resource{Body: []byte("item")})
	h := &workerHooks{downloadHead: http.Header{"X-Trace": {"w1"}}}
	for _, p := range []string{"same", "away"} {
		res, err := c.Do(t.Context(), remote.Request{Method: http.MethodGet, Path: p, Hooks: h.exchange()})
		if err != nil {
			t.Fatal(err)
		}
		body(t, res)
	}
	if got := s.Count(http.MethodGet, "/item"); got != 1 {
		t.Fatalf("same-origin GETs %d", got)
	}
	for _, r := range s.Requests() {
		if !r.HeaderMatches("X-Trace", "w1") {
			t.Fatalf("%s %s lost the worker header", r.Method, r.Path)
		}
	}
	for _, r := range other.Requests() {
		if r.HeaderMatches("X-Trace", "w1") {
			t.Fatal("a worker header crossed origins")
		}
	}
}
