package docker_test

import (
	"bytes"
	"net"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	layout "github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/docker"
)

// TestAccRegistryVirtualStopsOnHardFailRemote: a registry virtual's walk
// stops on a hardFail remote member that cannot reach its upstream, as
// the item route's does (#2515), and answers RepoFilter.doDownload's 500
// [I: 7.x's Docker handler is closed code], rather than going on to the
// next remote; without hardFail it passes over the member.
func TestAccRegistryVirtualStopsOnHardFailRemote(t *testing.T) {
	w := virtualRegistryWorld(t, repo.Docker)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	dead := "http://" + l.Addr().String()
	if err = l.Close(); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		key  string
		hard bool
	}{
		{"soft-dead", false},
		{"hard-dead", true},
		{"hard-dead-ts", true},
	} {
		// An image of the case's own, so remote's cache holds nothing an
		// earlier case read.
		manifest, layer := registryImage(t, w, tc.key)
		registryPut(w, "manifests", tc.key, layout.MediaTypeOCIManifest, manifest)
		for _, c := range []repo.Config{
			{Key: tc.key, Class: repo.Remote, PackageType: repo.Docker, URL: dead, HardFail: &tc.hard},
			{
				Key: "v-" + tc.key, Class: repo.Virtual, PackageType: repo.Docker, Repositories: []string{tc.key, "remote"},
				ResolveDockerTagsByTimestamp: new(strings.HasSuffix(tc.key, "-ts")),
			},
		} {
			if err = w.rt.Store.Repos().Create(t.Context(), *repo.Defaults(&c)); err != nil {
				t.Fatal(err)
			}
		}
		// A tag listing stops on the member too, answering what its own
		// listing would.
		r := w.request("GET", "/v2/v-"+tc.key+"/team/image/tags/list", "admin", "")
		if tc.hard != (r.Code == 500 && strings.Contains(r.Body.String(),
			"Could not process download request: "+tc.key+": Error in getting information for '")) {
			t.Fatalf("%s tags: %d %s", tc.key, r.Code, r.Body)
		}
		for ref, body := range map[string][]byte{"manifests/" + tc.key: manifest, "blobs/" + registryDigest(layer): layer} {
			r = w.request("GET", "/v2/v-"+tc.key+"/team/image/"+ref, "admin", "")
			if tc.hard {
				if r.Code != 500 || !strings.Contains(r.Body.String(),
					"Could not process download request: "+tc.key+": Error in getting information for 'team/image/") {
					t.Fatalf("%s %s: %d %s, want the hard failure", tc.key, ref, r.Code, r.Body)
				}
			} else if r.Code != 200 || !bytes.Equal(r.Body.Bytes(), body) {
				t.Fatalf("%s %s: %d %s, want remote's copy", tc.key, ref, r.Code, r.Body)
			}
		}
	}
}
