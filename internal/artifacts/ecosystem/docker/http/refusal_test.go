package dockerhttp

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote/source"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
)

// refusalBody is the OCI envelope of 7.x's refusal with message.
func refusalBody(message string) string {
	return `{"errors":[{"code":"UNAUTHORIZED","message":"` + message + `"}]}` + "\n"
}

// pullRefusal is 7.x's refused pull of what, at repo:path, by user
// (RTFACT-27228).
func pullRefusal(what, repoPath, user string) string {
	return "The client does not have permission for " + what +
		": Download request for repo:path '" + repoPath + "' is forbidden for user: '" + user + "'."
}

// TestUnitRefusalMessages: a caller the permissions refuse gets 403 with
// UNAUTHORIZED and 7.x's message (#1276): a pull names what it reads, the
// repository (a remote's cache) and the user; a push and a delete name
// neither. No refusal carries a challenge.
func TestUnitRefusalMessages(t *testing.T) {
	hex := strings.Repeat("a", 64)
	local := repo.Config{Key: "docker-local", Class: repo.Local}
	remote := repo.Config{Key: "hub", Class: repo.Remote}
	user := kernel.Principal{Name: "reader"}
	push := "The client does not have permission to push to the repository."
	for _, c := range []struct {
		name      string
		kind      Kind
		repo      repo.Config
		reference string
		method    string
		p         kernel.Principal
		message   string
	}{
		{
			"manifest by tag", KindManifest, local, "v1", http.MethodGet, user,
			pullRefusal("manifest", "docker-local:team/app/v1/manifest.json", "reader"),
		},
		{
			"manifest HEAD", KindManifest, local, "v1", http.MethodHead, user,
			pullRefusal("manifest", "docker-local:team/app/v1/manifest.json", "reader"),
		},
		{
			"manifest by digest in a local repository", KindManifest, local, "sha256:" + hex,
			http.MethodGet, kernel.Anonymous,
			pullRefusal("manifest", "docker-local:team/app/sha256:"+hex+"/manifest.json", "anonymous"),
		},
		{
			"manifest by digest in a remote's cache", KindManifest, remote, "sha256:" + hex,
			http.MethodGet, kernel.Anonymous,
			pullRefusal("manifest", "hub-cache:team/app/sha256__"+hex+"/manifest.json", "anonymous"),
		},
		{
			"manifest by tag in a remote's cache", KindManifest, remote, "latest", http.MethodGet,
			user, pullRefusal("manifest", "hub-cache:team/app/latest/manifest.json", "reader"),
		},
		{
			"blob", KindBlob, local, "sha256:" + hex, http.MethodGet, kernel.Anonymous,
			pullRefusal("blob", "docker-local:team/app/sha256__"+hex, "anonymous"),
		},
		{
			"blob under another algorithm", KindBlob, local, "sha512:" + hex, http.MethodGet, kernel.Anonymous,
			pullRefusal("blob", "docker-local:team/app", "anonymous"),
		},
		{
			"tags list", KindTags, local, "", http.MethodGet, user,
			pullRefusal("tags", "docker-local:team/app", "reader"),
		},
		{
			"referrers", KindReferrers, local, "sha256:" + hex, http.MethodGet, user,
			pullRefusal("referrers", "docker-local:team/app", "reader"),
		},
		{
			"anonymous", KindManifest, local, "v1", http.MethodGet, kernel.Anonymous,
			pullRefusal("manifest", "docker-local:team/app/v1/manifest.json", "anonymous"),
		},
		{
			"no name", KindManifest, local, "v1", http.MethodGet,
			kernel.Principal{},
			pullRefusal("manifest", "docker-local:team/app/v1/manifest.json", "anonymous"),
		},
		{
			"transient token", KindManifest, local, "v1", http.MethodGet,
			kernel.Principal{Name: "ci", Identity: kernel.IdentityTransient},
			pullRefusal("manifest", "docker-local:team/app/v1/manifest.json", "token:ci"),
		},
		{
			"synthetic token", KindManifest, local, "v1", http.MethodGet,
			kernel.Principal{Name: "ci", Identity: kernel.IdentitySynthetic},
			pullRefusal("manifest", "docker-local:team/app/v1/manifest.json", "token:ci"),
		},
		{"manifest push", KindManifest, local, "v1", http.MethodPut, user, push},
		{"upload start", KindUploads, local, "", http.MethodPost, user, push},
		{"upload chunk", KindUpload, local, "id", http.MethodPatch, user, push},
		{"upload finish", KindUpload, local, "id", http.MethodPut, user, push},
		{"upload status", KindUpload, local, "id", http.MethodGet, user, push},
		{"upload cancel", KindUpload, local, "id", http.MethodDelete, user, push},
		{
			"manifest delete", KindManifest, local, "v1", http.MethodDelete, user,
			"The client does not have permission to delete from the repository.",
		},
		{
			"blob delete", KindBlob, local, "sha256:" + hex, http.MethodDelete, user,
			"The client does not have permission to delete from the repository.",
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			q := Request{Kind: c.kind, Repo: c.repo, Name: "team/app", Reference: c.reference}
			rec := httptest.NewRecorder()
			Write(rec, q.refuse(c.method, c.p))
			if rec.Code != http.StatusForbidden || rec.Body.String() != refusalBody(c.message) ||
				rec.Header().Get("WWW-Authenticate") != "" {
				t.Fatalf("%d %v %s, want 403 %s", rec.Code, rec.Header(), rec.Body, c.message)
			}
		})
	}
}

// TestUnitDigestRefusalIsUnknown: a signed-in caller whose permissions refuse
// a manifest or blob by digest is told that it is unknown, as 7.184.0 answers
// a digest that exists and one that does not.
func TestUnitDigestRefusalIsUnknown(t *testing.T) {
	digest := "sha256:" + strings.Repeat("a", 64)
	for _, class := range []repo.Class{repo.Local, repo.Remote} {
		for kind, want := range map[Kind]string{KindManifest: CodeManifestUnknown, KindBlob: CodeBlobUnknown} {
			for _, method := range []string{http.MethodGet, http.MethodHead} {
				q := Request{Kind: kind, Repo: repo.Config{Key: "images", Class: class}, Name: "team/app", Reference: digest}
				rec := httptest.NewRecorder()
				Write(rec, q.refuse(method, kernel.Principal{Name: "reader"}))
				if rec.Code != http.StatusNotFound || code(t, rec) != want || !strings.Contains(rec.Body.String(), digest) {
					t.Errorf("%s %s %s: %d %s", class, method, want, rec.Code, rec.Body)
				}
			}
		}
	}
}

// TestAccRequireAsksPermissionsFirst: a registry token holder whose
// permissions refuse the image gets 7.x's 403, not the token's 401, which
// the token endpoint's dropped scope would otherwise give a docker pull by
// a user without Read; a holder the permissions allow whose token lacks
// the action still gets the insufficient scope's 401. A server that
// authenticates every request refuses a request without a decider: 401
// with no principal, 7.x's 403 with one.
func TestAccRequireAsksPermissionsFirst(t *testing.T) {
	ctx := context.Background()
	db := fixture(t)
	if err := db.Permissions().Create(ctx, accesstest.Permission{
		Name: "writers",
		Resources: map[accessapi.ResourceType]accesstest.Resource{accessapi.ResourceArtifact: {
			Actions: accesstest.Grants{Users: map[string]accessapi.Actions{
				"writer": accessapi.ActionRead | accessapi.ActionWrite,
			}},
			Targets: map[string]accesstest.Target{"docker-local": {}},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	c, err := db.Repos().Get(ctx, "docker-local")
	if err != nil {
		t.Fatal(err)
	}
	q := Request{
		Kind: KindManifest, RepoKey: "docker-local", Repo: c, Name: "priv", Reference: "v1",
		base: "/v2/docker-local",
	}
	kit := accesstest.Over(t, db)
	none := &kernel.RegistryAccess{}
	pull := &kernel.RegistryAccess{Grants: []kernel.RegistryGrant{
		{Type: scopeRepository, Name: "docker-local/priv", Actions: []string{actionPull}},
	}}
	refused := pullRefusal("manifest", "docker-local:priv/v1/manifest.json", "reader")
	for _, tc := range []struct {
		name    string
		p       kernel.Principal
		status  int
		message string
	}{
		{
			"reader's token, image refused",
			kernel.Principal{Name: "reader", Registry: none},
			http.StatusForbidden, refused,
		},
		{
			"anonymous token, image refused",
			kernel.Principal{Name: kernel.AnonymousUser, Anonymous: true, Registry: none},
			http.StatusForbidden,
			pullRefusal("manifest", "docker-local:priv/v1/manifest.json", "anonymous"),
		},
		{
			"writer's token without pull",
			kernel.Principal{Name: "writer", Registry: none},
			http.StatusUnauthorized, "the token does not grant this access to docker-local/priv",
		},
		{"writer's token with pull", kernel.Principal{Name: "writer", Registry: pull}, 0, ""},
	} {
		authorized, err := kit.Authorize(ctx, tc.p, tc.p.Anonymous)
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest(http.MethodGet, "/", nil).WithContext(authorized)
		err = q.Require(r, "priv/v1/manifest.json", accessapi.ActionRead)
		if tc.status == 0 {
			if err != nil {
				t.Errorf("%s: %v", tc.name, err)
			}
			continue
		}
		rec := httptest.NewRecorder()
		Write(rec, err)
		if rec.Code != tc.status || rec.Body.String() != refusalBody(tc.message) {
			t.Errorf("%s: %d %s", tc.name, rec.Code, rec.Body)
		}
	}
	authenticated := q
	authenticated.authenticated = true
	reader := kernel.Principal{Name: "reader"}
	for name, tc := range map[string]struct {
		p       *kernel.Principal
		status  int
		message string
	}{
		"no principal":             {nil, http.StatusUnauthorized, "authentication required"},
		"stored without a decider": {&reader, http.StatusForbidden, refused},
	} {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		if tc.p != nil {
			r = r.WithContext(kernel.WithPrincipal(r.Context(), *tc.p))
		}
		rec := httptest.NewRecorder()
		Write(rec, authenticated.Require(r, "priv/v1/manifest.json", accessapi.ActionRead))
		if rec.Code != tc.status || rec.Body.String() != refusalBody(tc.message) {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
	}
}

// TestAccHiddenPullRefusal: while hideUnauthorizedResources is on, a pull
// the permissions refuse answers the registry's 404 for what it does not
// hold, MANIFEST_UNKNOWN or BLOB_UNKNOWN, in place of the 403 (#2498): the
// global setting hides it on every repository, and a virtual's own flag
// hides it through that virtual with the global setting off. Referrers and a
// push keep the 403, and so does a pull with hiding off; a tags list answers
// NAME_UNKNOWN whatever the setting.
func TestAccHiddenPullRefusal(t *testing.T) {
	// A remote is served once the registry has sources; the refusal comes
	// before any is read.
	w := newBlobWorld(t, func(o *Options) { o.Sources = &source.Service{} })
	d := digestOf("p")
	w.deploy("docker-local", "app/v1/sha256__"+d[7:], "p")
	w.patchRepo("docker-virtual", func(c *repo.Config) {
		on := true
		c.HideUnauthorizedResources = &on
	})
	hiding := func(on bool, name string) http.Handler {
		return httpkit.HideUnauthorized(func(context.Context) (bool, error) { return on, nil })(
			principalAs(t, w.db, w.h, name))
	}
	manifest, blob := "/v2/docker-local/app/manifests/v1", "/v2/docker-local/app/blobs/"+d
	for _, c := range []struct {
		name, who, method, target string
		global                    bool
		status                    int
		code                      string
	}{
		{"manifest GET", "nobody", http.MethodGet, manifest, true, http.StatusNotFound, CodeManifestUnknown},
		{"manifest HEAD", "nobody", http.MethodHead, manifest, true, http.StatusNotFound, CodeManifestUnknown},
		{"anonymous manifest", kernel.AnonymousUser, http.MethodGet, manifest, true, http.StatusNotFound, CodeManifestUnknown},
		{"blob GET", "nobody", http.MethodGet, blob, true, http.StatusNotFound, CodeBlobUnknown},
		{"anonymous blob", kernel.AnonymousUser, http.MethodGet, blob, true, http.StatusNotFound, CodeBlobUnknown},
		{
			"remote manifest", "nobody", http.MethodGet, "/v2/docker-remote/app/manifests/v1", true,
			http.StatusNotFound, CodeManifestUnknown,
		},
		{"tags list", "nobody", http.MethodGet, "/v2/docker-local/app/tags/list", true, http.StatusNotFound, CodeNameUnknown},
		{"tags list, hiding off", "nobody", http.MethodGet, "/v2/docker-local/app/tags/list", false, http.StatusNotFound, CodeNameUnknown},
		{
			"push", "nobody", http.MethodPost, "/v2/docker-local/app/blobs/uploads/", true,
			http.StatusForbidden, CodeUnauthorized,
		},
		{"manifest, hiding off", "nobody", http.MethodGet, manifest, false, http.StatusForbidden, CodeUnauthorized},
		{"blob, hiding off", "nobody", http.MethodGet, blob, false, http.StatusNotFound, CodeBlobUnknown},
		{"anonymous blob, hiding off", kernel.AnonymousUser, http.MethodGet, blob, false, http.StatusForbidden, CodeUnauthorized},
		{
			"virtual's own flag", "nobody", http.MethodGet, "/v2/docker-virtual/app/manifests/v1", false,
			http.StatusNotFound, CodeManifestUnknown,
		},
		{
			"virtual's own flag, blob", "nobody", http.MethodGet, "/v2/docker-virtual/app/blobs/" + d, false,
			http.StatusNotFound, CodeBlobUnknown,
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			rec := send(hiding(c.global, c.who), c.method, c.target, "", nil)
			if rec.Code != c.status || code(t, rec) != c.code {
				t.Fatalf("%d %s, want %d %s", rec.Code, rec.Body, c.status, c.code)
			}
		})
	}
}
