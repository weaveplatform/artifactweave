package docker_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	"github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	layout "github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/docker"
	"github.com/weaveplatform/artifactweave/test/server/support"
)

// A remote repository serves a caller with Read on one cached tag that tag,
// its digest and its layers, and nothing of another tag, directly and through
// a virtual repository. The cache keeps every layer in one folder, so the
// cached manifest the caller may read says which layers are theirs [I].
func TestAccRegistryRemotePullReadsTheTagFolder(t *testing.T) {
	w := registryWorld(t)
	ctx := t.Context()
	virtual := repo.Defaults(&repo.Config{
		Key: "virtual", Class: repo.Virtual, PackageType: repo.Docker, Repositories: []string{"remote"},
	})
	if err := w.rt.Store.Repos().Create(ctx, *virtual); err != nil {
		t.Fatal(err)
	}
	if err := w.rt.Store.Users().Create(ctx, accesstest.User{Name: "one", PasswordHash: support.CheapHash}); err != nil {
		t.Fatal(err)
	}
	if err := w.rt.Store.Permissions().Create(ctx, accesstest.Permission{
		Name: "one", Resources: map[api.ResourceType]accesstest.Resource{api.ResourceArtifact: {
			Actions: accesstest.Grants{Users: map[string]api.Actions{"one": api.ActionRead}},
			Targets: map[string]accesstest.Target{"remote": {Include: []string{"team/image/1.0/**"}}},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	first, firstLayer := registryImage(t, w, "first")
	second, secondLayer := registryImage(t, w, "second")
	registryPut(w, "manifests", "1.0", layout.MediaTypeOCIManifest, first)
	registryPut(w, "manifests", "2.0", layout.MediaTypeOCIManifest, second)
	registryPut(w, "tags", "list", "application/json", []byte(`{"name":"team/image","tags":["1.0","2.0"]}`))
	absent := "sha256:" + strings.Repeat("0", 64)
	refs := []string{
		"manifests/1.0", "manifests/2.0", "manifests/" + registryDigest(first), "manifests/" + registryDigest(second),
		"blobs/" + registryDigest(firstLayer), "blobs/" + registryDigest(secondLayer), "tags/list",
	}
	for _, ref := range refs {
		remoteStatus(t, w.request(http.MethodGet, "/v2/remote/team/image/"+ref, "reader", ""), http.StatusOK)
	}
	for _, key := range []string{"remote", "virtual"} {
		base := "/v2/" + key + "/team/image/"
		for _, ref := range []string{refs[0], refs[2], refs[4]} {
			for _, method := range []string{http.MethodGet, http.MethodHead} {
				remoteStatus(t, w.request(method, base+ref, "one", ""), http.StatusOK)
			}
		}
		before := len(w.up.Requests())
		for _, ref := range []string{refs[1], refs[3], refs[5], "manifests/" + absent, "blobs/" + absent} {
			rec := w.request(http.MethodGet, base+ref, "one", "")
			status, code := http.StatusForbidden, `"UNAUTHORIZED"`
			switch {
			case strings.HasPrefix(ref, "blobs/"):
				status, code = http.StatusNotFound, `"BLOB_UNKNOWN"`
			case strings.Contains(ref, ":"):
				status, code = http.StatusNotFound, `"MANIFEST_UNKNOWN"`
			}
			if rec.Code != status || !strings.Contains(rec.Body.String(), code) {
				t.Errorf("%s%s: %d %s", base, ref, rec.Code, rec.Body)
			}
		}
		if n := len(w.up.Requests()) - before; n != 0 {
			t.Errorf("%s: %d upstream requests for refused reads", key, n)
		}
		for user, want := range map[string]string{"one": `["1.0"]`, "reader": `["1.0","2.0"]`} {
			rec := w.request(http.MethodGet, base+"tags/list", user, "")
			if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"tags":`+want) {
				t.Errorf("%s %s: %d %s", key, user, rec.Code, rec.Body)
			}
		}
		rec := w.request(http.MethodGet, base+"tags/list", "denied", "")
		if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "NAME_UNKNOWN") {
			t.Errorf("%s denied: %d %s", key, rec.Code, rec.Body)
		}
	}
}
