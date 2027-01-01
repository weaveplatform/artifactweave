package generic_test

import (
	"net/http"
	"strconv"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/upstream/fakeupstream"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/gems"
)

// A Helm or RubyGems client given a remote's storage URL reads its index
// from the upstream when the cache is cold, as captured on JFrog 7.184.0,
// and again once the retrieval cache period is over, so a new version is
// seen. A page that is no index is not served as one.
func TestAccRemoteColdIndexByStoragePath(t *testing.T) {
	specs := func(version string) []byte {
		b, err := gems.Specs([]gems.Package{{Name: "widget", Version: version, Platform: "ruby"}}, false, false)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	chart := func(version string) []byte {
		return []byte("apiVersion: v1\nentries:\n  widget:\n  - name: widget\n    version: " + version +
			"\n    urls: [widget-" + version + ".tgz]\n")
	}
	for _, tc := range []struct {
		pt    repo.PackageType
		path  string
		index func(version string) []byte
	}{
		{repo.Helm, "index.yaml", chart},
		{repo.Gems, "specs.4.8.gz", specs},
	} {
		t.Run(string(tc.pt), func(t *testing.T) {
			w := newRemoteWorld(t)
			remoteOfType(t, w, tc.pt, nil)
			url := "/artifactory/remote/" + tc.path
			w.up.Set("/"+tc.path, declaring(tc.index("1.0.0"), false))
			for range 2 {
				got := w.request(http.MethodGet, url, "reader", "")
				remoteStatus(t, got, http.StatusOK)
				if got.Body.String() != string(tc.index("1.0.0")) {
					t.Fatalf("served %q, want the upstream's index", got.Body)
				}
			}
			if n := w.up.Count(http.MethodGet, "/"+tc.path); n != 1 {
				t.Fatal("upstream GETs within the cache period", n)
			}
			remoteStatus(t, w.request(http.MethodGet, url, "denied", ""), http.StatusForbidden)

			w.c.RetrievalCachePeriodSecs = new(0)
			if err := w.rt.Store.Repos().Update(t.Context(), w.c); err != nil {
				t.Fatal(err)
			}
			w.up.Set("/"+tc.path, declaring(tc.index("2.0.0"), false))
			got := w.request(http.MethodGet, url, "reader", "")
			remoteStatus(t, got, http.StatusOK)
			if got.Body.String() != string(tc.index("2.0.0")) {
				t.Fatalf("served %q after the cache period, want the new index", got.Body)
			}
		})
		t.Run(string(tc.pt)+" damaged", func(t *testing.T) {
			w := newRemoteWorld(t)
			remoteOfType(t, w, tc.pt, nil)
			w.up.Set("/"+tc.path, declaring([]byte("<html>sign in</html>"), false))
			remoteStatus(t, w.request(http.MethodGet, "/artifactory/remote/"+tc.path, "reader", ""),
				http.StatusBadGateway)
		})
	}
}

// A HEAD of a cold index answers its GET's length and fills the cache as on
// any stored remote; an offline remote misses without asking the upstream;
// and an upstream that cannot be reached is hardFail's 500 or a 502.
func TestAccRemoteColdIndexHeadOfflineAndHardFail(t *testing.T) {
	const (
		url   = "/artifactory/remote/index.yaml"
		index = "apiVersion: v1\nentries: {}\n"
	)
	t.Run("head", func(t *testing.T) {
		w := newRemoteWorld(t)
		remoteOfType(t, w, repo.Helm, nil)
		w.up.Set("/index.yaml", declaring([]byte(index), false))
		head := w.request(http.MethodHead, url, "reader", "")
		remoteStatus(t, head, http.StatusOK)
		if head.Body.Len() != 0 || head.Header().Get("Content-Length") != strconv.Itoa(len(index)) {
			t.Fatalf("HEAD: %d bytes, Content-Length %q", head.Body.Len(), head.Header().Get("Content-Length"))
		}
		get := w.request(http.MethodGet, url, "reader", "")
		remoteStatus(t, get, http.StatusOK)
		if get.Body.String() != index || w.up.Count(http.MethodGet, "/index.yaml") != 1 {
			t.Fatalf("GET after the HEAD: %q, upstream %v", get.Body, w.up.Requests())
		}
	})
	t.Run("offline", func(t *testing.T) {
		w := newRemoteWorld(t)
		remoteOfType(t, w, repo.Helm, func(c *repo.Config) { c.Offline = new(true) })
		w.up.Set("/index.yaml", declaring([]byte(index), false))
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			wantError(t, method, w.request(method, url, "reader", ""), http.StatusNotFound,
				"remote: is offline, 'remote:index.yaml' is not found at 'index.yaml'.; Path: 'remote:index.yaml'")
		}
		if n := len(w.up.Requests()); n != 0 {
			t.Fatal("an offline remote asked its upstream", w.up.Requests())
		}
	})
	for hard, want := range map[bool]int{true: http.StatusInternalServerError, false: http.StatusBadGateway} {
		t.Run("hardFail="+strconv.FormatBool(hard), func(t *testing.T) {
			w := newRemoteWorld(t)
			remoteOfType(t, w, repo.Helm, func(c *repo.Config) { c.HardFail = new(hard) })
			w.up.Set("/index.yaml", fakeupstream.Resource{Fault: fakeupstream.Fault{DropConnection: true}})
			remoteStatus(t, w.request(http.MethodGet, url, "reader", ""), want)
		})
	}
}
