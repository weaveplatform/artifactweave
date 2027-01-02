package swifthttp_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
)

// strictUpstream points the remote of f at a registry that answers only what
// answer accepts and 400 otherwise. fakeupstream answers by path and hides
// the query values it records, so it cannot tell that the right one was sent.
func (f *remoteFixture) strictUpstream(
	propagate bool, answer func(*http.Request) (contentType, body string, ok bool),
) {
	f.t.Helper()
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		contentType, body, ok := answer(r)
		if !ok {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", contentType)
		_, _ = io.WriteString(w, body)
	}))
	f.t.Cleanup(up.Close)
	f.patch("packages", func(c *repo.Config) {
		c.URL = up.URL + "/swift/?tenant=blue"
		c.QueryParams = "channel=stable"
		c.PropagateQueryParams = &propagate
		c.Username, c.Password = "upstream-user", "upstream-secret"
	})
}

// configured reports whether r carries what the remote's configuration adds
// to every request.
func configured(r *http.Request) bool {
	user, password, ok := r.BasicAuth()
	q := r.URL.Query()
	return ok && user == "upstream-user" && password == "upstream-secret" &&
		slices.Equal(q["tenant"], []string{"blue"}) && slices.Equal(q["channel"], []string{"stable"})
}

func goOffline(c *repo.Config) {
	offline := true
	c.Offline = &offline
}

// The upstream is asked for the caller's repository URL, whole and once,
// whether or not the remote propagates callers' queries (#2885).
func TestAccSwiftIdentifiersRemoteSendsTheURL(t *testing.T) {
	for name, repositoryURL := range map[string]string{
		"plain":    widgetURL,
		"reserved": "https://git.example/acme/a b.git?x=1&url=other+y%20z#part",
	} {
		for mode, propagate := range map[string]bool{"default": false, "propagating": true} {
			t.Run(name+"/"+mode, func(t *testing.T) {
				f := newRemoteFixture(t)
				f.strictUpstream(propagate, func(r *http.Request) (string, string, bool) {
					q := r.URL.Query()
					return "application/json", `{"identifiers":["acme.Widget"]}`,
						r.URL.Path == upstreamIDs && configured(r) && len(q) == 3 &&
							slices.Equal(q["url"], []string{repositoryURL})
				})
				wantIdentifiers(t, f.lookup("packages", repositoryURL, "admin"), "acme.Widget")
				f.patch("packages", goOffline)
				wantIdentifiers(t, f.lookup("packages", repositoryURL, "admin"), "acme.Widget")
			})
		}
	}
}

// A lookup the upstream redirects out of its registry is not followed.
func TestAccSwiftIdentifiersRemoteStaysInTheRegistry(t *testing.T) {
	f := newRemoteFixture(t)
	var asked, outside atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == upstreamIDs {
			asked.Add(1)
			http.Redirect(w, r, "/elsewhere/identifiers", http.StatusFound)
			return
		}
		outside.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"identifiers":["acme.Widget"]}`)
	}))
	t.Cleanup(up.Close)
	f.patch("packages", func(c *repo.Config) { c.URL = up.URL + "/swift" })
	if rec := f.lookup("packages", widgetURL, "admin"); rec.Code == http.StatusOK {
		t.Fatalf("an answer from outside the registry was used: %s", rec.Body)
	}
	if asked.Load() == 0 || outside.Load() != 0 {
		t.Fatalf("the registry was asked %d times, and outside it %d", asked.Load(), outside.Load())
	}
}

// A remote asks for the manifest of the caller's tools version, and keeps it
// apart from the default one (#2885).
func TestAccSwiftRemoteManifestSendsTheToolsVersion(t *testing.T) {
	const (
		path      = "acme/Widget/1.0.0/Package.swift"
		versioned = "// swift-tools-version:5.8\nimport PackageDescription\n"
	)
	for mode, propagate := range map[string]bool{"default": false, "propagating": true} {
		t.Run(mode, func(t *testing.T) {
			f := newRemoteFixture(t)
			f.strictUpstream(propagate, func(r *http.Request) (string, string, bool) {
				ok := r.URL.Path == "/swift/"+path && configured(r)
				q := r.URL.Query()
				switch asked := q["swift-version"]; {
				case len(q) == 2:
					return "text/x-swift", manifest, ok
				case len(q) == 3 && slices.Equal(asked, []string{"5.8"}):
					return "text/x-swift", versioned, ok
				default:
					return "", "", false
				}
			})
			check := func(query, want string) {
				t.Helper()
				rec := f.do(http.MethodGet, base+path+query, nil, "", "admin")
				if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != strings.TrimSpace(want) {
					t.Fatalf("manifest %q: %d %s", query, rec.Code, rec.Body)
				}
			}
			check("?swift-version=5.8", versioned)
			check("", manifest)
			f.patch("packages", goOffline)
			check("?swift-version=5.8", versioned)
			check("", manifest)
		})
	}
}
