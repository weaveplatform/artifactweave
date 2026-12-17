package artifacts_test

import (
	"net"
	"net/http"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/upstream/fakeupstream"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
)

// closedURL is an http URL on a loopback port nothing listens on, so a
// remote over it fails to connect.
func closedURL(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	return "http://" + addr
}

// TestAccVirtualStopsOnHardFailRemote: a remote member with hardFail that
// cannot reach its upstream for a file it holds no copy of stops the
// walk with 7.x's 500 rather than passing over to the next member
// (#2515). 7.161.26's RemoteRepoBase.handleGenericException throws
// "<remote>: Error in getting information for '<path>'.", which
// processStandard does not catch and RepoFilter.doDownload answers 500
// "Could not process download request: " and the message. Without
// hardFail the member is passed over as before; local members are still
// searched before any remote upstream (R1), so one that holds the file
// answers it; and a direct read of the remote answers the same 500.
func TestAccVirtualStopsOnHardFailRemote(t *testing.T) {
	for _, backend := range []string{"sqlite", "postgres"} {
		t.Run(backend, func(t *testing.T) {
			w := newVirtualRemoteWorld(t, backend)
			dead := closedURL(t)
			w.upB.Set("/f.bin", fakeupstream.Resource{Body: []byte("b bytes")})
			if rec := w.do(http.MethodPut, "/artifactory/libs/f.bin", "admin", "local bytes"); rec.Code != 201 {
				t.Fatalf("deploy: %d %s", rec.Code, rec.Body)
			}
			// Each case names a remote of its own: the failure leaves the
			// remote assumed offline, and an assumed-offline remote is not
			// asked again, so a later read passes over it, as 7.x's does.
			for _, tc := range []struct {
				name, virtual string
				hard, first   bool
				members       func(remote string) []string
				status        int
				body          string
			}{
				{
					name: "hard-before-remote", hard: true,
					members: func(r string) []string { return []string{r, "remote-b"} },
					status:  500,
				},
				{
					name:    "soft-before-remote",
					members: func(r string) []string { return []string{r, "remote-b"} },
					status:  200, body: "b bytes",
				},
				{
					name: "hard-before-local", hard: true,
					members: func(r string) []string { return []string{r, "libs"} },
					status:  200, body: "local bytes",
				},
				{
					name: "hard-priority-before-local", hard: true, first: true,
					members: func(r string) []string { return []string{"libs", r} },
					status:  500,
				},
			} {
				remote := "dead-" + tc.name
				c := repo.Config{
					Key: remote, Class: repo.Remote, PackageType: repo.Generic, URL: dead,
					HardFail: ptr(tc.hard),
				}
				if tc.first {
					c.PriorityResolution = repo.Flex(true)
				}
				v := repo.Config{
					Key: "v-" + tc.name, Class: repo.Virtual, PackageType: repo.Generic,
					Repositories: tc.members(remote),
				}
				for _, cfg := range []repo.Config{c, v} {
					if err := w.rt.Store.Repos().Create(t.Context(), *repo.Defaults(&cfg)); err != nil {
						t.Fatal(err)
					}
				}
				body := tc.body
				if tc.status == 500 {
					body = errorBody(t, 500, "Could not process download request: "+remote+
						": Error in getting information for 'f.bin'.")
				}
				asked := len(requestsFor(w.upB, "/f.bin"))
				wantFetched(t, tc.name, w.do(http.MethodGet, "/artifactory/"+v.Key+"/f.bin", "admin", ""),
					tc.status, body)
				if tc.status == 500 && len(requestsFor(w.upB, "/f.bin")) != asked {
					t.Fatalf("%s: the walk went on to remote-b", tc.name)
				}
			}
			// A direct read of a hardFail remote answers the same 500.
			c := repo.Config{
				Key: "dead-direct", Class: repo.Remote, PackageType: repo.Generic, URL: dead, HardFail: ptr(true),
			}
			if err := w.rt.Store.Repos().Create(t.Context(), *repo.Defaults(&c)); err != nil {
				t.Fatal(err)
			}
			wantFetched(t, "direct", w.do(http.MethodGet, "/artifactory/dead-direct/f.bin", "admin", ""),
				500, errorBody(t, 500, "Could not process download request: dead-direct: Error in getting information for 'f.bin'."))
		})
	}
}
