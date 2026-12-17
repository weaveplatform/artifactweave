package pypi_test

import (
	"net"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
)

// TestAccPypiVirtualStopsOnHardFailRemote: a package route's virtual walk
// stops on a hardFail remote member that cannot reach its upstream, as
// the item route's does (#2515), and answers RepoFilter.doDownload's 500
// [I: 7.x's PyPI handler is closed code]; without hardFail it passes over
// the member, so the virtual answers the miss.
func TestAccPypiVirtualStopsOnHardFailRemote(t *testing.T) {
	w := virtualPythonWorld(t)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	dead := "http://" + l.Addr().String()
	if err = l.Close(); err != nil {
		t.Fatal(err)
	}
	const file = "/artifactory/api/pypi/inner/demo/1.0/demo-1.0-py3-none-any.whl"
	for _, tc := range []struct {
		key    string
		hard   bool
		status int
	}{
		{"soft-remote", false, 404},
		{"hard-remote", true, 500},
	} {
		for _, c := range []repo.Config{
			{Key: tc.key, Class: repo.Remote, PackageType: repo.PyPI, URL: dead, PyPIRegistryURL: dead, HardFail: &tc.hard},
		} {
			if err = w.Runtime.Store.Repos().Create(t.Context(), *repo.Defaults(&c)); err != nil {
				t.Fatal(err)
			}
		}
		pythonConfig(t, w, "inner", func(c *repo.Config) { c.Repositories = []string{"first", tc.key} })
		r := w.Request("GET", file, "admin", "")
		if r.Code != tc.status || tc.hard &&
			!strings.Contains(r.Body.String(), "Could not process download request: "+tc.key+": Error in getting information for '") {
			t.Fatalf("%s: %d %s, want %d", tc.key, r.Code, r.Body, tc.status)
		}
	}
}
