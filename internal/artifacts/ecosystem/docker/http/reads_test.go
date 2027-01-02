package dockerhttp

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	"github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// tagWorld holds team/app in docker-local with the tags 1.0 and 2.0, each an
// image of its own that shares the config, and returns the manifests. The
// user one may read and delete 1.0 alone, whole the image, files every file of
// it but 2.0's.
func tagWorld(t *testing.T, tune ...func(*Options)) (w *blobWorld, first, second string) {
	t.Helper()
	w = newBlobWorld(t, tune...)
	first = w.pushTags("team/app", "first layer", "1.0")
	second = w.pushTags("team/app", "second layer", "2.0")
	all := api.ActionRead | api.ActionDelete
	for user, target := range map[string]accesstest.Target{
		"one":   {Include: []string{"team/app/1.0/**"}},
		"whole": {Include: []string{"team/app/**"}},
		"files": {Include: []string{"team/app/**"}, Exclude: []string{"team/app/2.0/*"}},
		// A folder of the image that holds no tag.
		"uploads": {Include: []string{"team/app/_uploads/**"}},
	} {
		if err := w.db.Permissions().Create(context.Background(), accesstest.Permission{
			Name: user,
			Resources: map[api.ResourceType]accesstest.Resource{api.ResourceArtifact: {
				Actions: accesstest.Grants{Users: map[string]api.Actions{user: all}},
				Targets: map[string]accesstest.Target{"docker-local": target},
			}},
		}); err != nil {
			t.Fatal(err)
		}
	}
	return w, first, second
}

// answer is rec's status and body with the digest asked for taken out, so
// that the answers for two digests compare.
func answer(rec *httptest.ResponseRecorder, digest string) string {
	return http.StatusText(rec.Code) + strings.ReplaceAll(rec.Body.String(), digest[7:], "")
}

// A pull is decided by the tag's own folder, and by digest by the folders that
// hold it, as 7.184.0 decides both. A digest no readable folder holds answers
// the same as one that does not exist.
func TestAccPullReadsTheTagFolder(t *testing.T) {
	w, first, second := tagWorld(t)
	absent := digestOf("absent")
	for _, key := range []string{"docker-local", "docker-virtual"} {
		base := "/v2/" + key + "/team/app/"
		get := func(who, ref string) *httptest.ResponseRecorder {
			return send(principalAs(t, w.db, w.h, who), http.MethodGet, base+ref, "", nil)
		}
		for _, who := range []string{"one", "files"} {
			for _, ref := range []string{
				"manifests/1.0", "manifests/" + digestOf(first),
				"blobs/" + digestOf("first layer"), "blobs/" + digestOf(imageConfig),
			} {
				expect(t, get(who, ref), http.StatusOK, "")
				if head := send(principalAs(t, w.db, w.h, who), http.MethodHead, base+ref, "", nil); head.Code != http.StatusOK {
					t.Errorf("%s HEAD %s: %d", who, ref, head.Code)
				}
			}
			expect(t, get(who, "manifests/2.0"), http.StatusForbidden, CodeUnauthorized)
			for _, kind := range []string{"manifests/", "blobs/"} {
				held := digestOf(second)
				if kind == "blobs/" {
					// The upload of a layer stays beside the tags, where files
					// may read it.
					if held = digestOf("second layer"); who == "files" {
						continue
					}
				}
				got, missing := get(who, kind+held), get(who, kind+absent)
				if got.Code == http.StatusOK || answer(got, held) != answer(missing, absent) {
					t.Errorf("%s %s%s: %d %s, absent %d %s", key, kind, who, got.Code, got.Body, missing.Code, missing.Body)
				}
				unknown := CodeManifestUnknown
				if kind == "blobs/" {
					unknown = CodeBlobUnknown
				}
				expect(t, got, http.StatusNotFound, unknown)
			}
		}
		for _, ref := range []string{
			"manifests/1.0", "manifests/2.0", "manifests/" + digestOf(second), "blobs/" + digestOf("second layer"),
		} {
			expect(t, get("whole", ref), http.StatusOK, "")
		}
		expect(t, get("whole", "manifests/"+absent), http.StatusNotFound, CodeManifestUnknown)
		expect(t, get("whole", "blobs/"+absent), http.StatusNotFound, CodeBlobUnknown)
		// A tag the caller may read and the image lacks is unknown.
		expect(t, send(principalAs(t, w.db, w.h, "one"), http.MethodDelete, "/v2/docker-local/team/app/manifests/1.0", "", nil),
			http.StatusAccepted, "")
		expect(t, get("one", "manifests/1.0"), http.StatusNotFound, CodeManifestUnknown)
		w.pushTags("team/app", "first layer", "1.0")
	}
}

// A mount reads its source as a whole image: a caller who may read one tag of
// it uploads the layer instead.
func TestAccMountReadsTheWholeImage(t *testing.T) {
	w, _, _ := tagWorld(t)
	if err := w.db.Permissions().Create(context.Background(), accesstest.Permission{
		Name: "push", Resources: map[api.ResourceType]accesstest.Resource{api.ResourceArtifact: {
			Actions: accesstest.Grants{Users: map[string]api.Actions{"one": api.ActionWrite, "whole": api.ActionWrite}},
			Targets: map[string]accesstest.Target{"docker-local": {Include: []string{"copy/**"}}},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	for who, status := range map[string]int{"one": http.StatusAccepted, "whole": http.StatusCreated} {
		for _, from := range []string{"docker-local", "docker-virtual"} {
			rec := send(principalAs(t, w.db, w.h, who), http.MethodPost, "/v2/docker-local/copy/"+who+from[6:]+
				"/blobs/uploads/?mount="+digestOf("first layer")+"&from="+from+"/team/app", "", nil)
			if rec.Code != status {
				t.Errorf("%s from %s: %d %s", who, from, rec.Code, rec.Body)
			}
		}
	}
}

// The patterns of a virtual repository judge the copy a digest is served from,
// not the digest's own path: a copy they accept is served, and one they refuse
// is not, though another member or folder would be asked next.
func TestAccVirtualPatternsJudgeTheCopy(t *testing.T) {
	w, first, second := tagWorld(t)
	for _, c := range []struct{ includes, excludes string }{
		{"**", "team/app/2.0/**,team/app/_uploads/**"},
		{"team/app/1.0/**", ""},
	} {
		w.patchRepo("docker-virtual", func(v *repo.Config) { v.IncludesPattern, v.ExcludesPattern = &c.includes, &c.excludes })
		for ref, status := range map[string]int{
			"manifests/1.0":                     http.StatusOK,
			"manifests/2.0":                     http.StatusNotFound,
			"manifests/" + digestOf(first):      http.StatusOK,
			"manifests/" + digestOf(second):     http.StatusNotFound,
			"blobs/" + digestOf("first layer"):  http.StatusOK,
			"blobs/" + digestOf("second layer"): http.StatusNotFound,
			"blobs/" + digestOf(imageConfig):    http.StatusOK,
		} {
			if rec := w.do(http.MethodGet, "/v2/docker-virtual/team/app/"+ref, "", nil); rec.Code != status {
				t.Errorf("%v %s: %d %s, want %d", c, ref, rec.Code, rec.Body, status)
			}
		}
	}
	on := true
	w.patchRepo("docker-virtual", func(v *repo.Config) { v.BlackedOut = &on })
	rec := w.do(http.MethodGet, "/v2/docker-virtual/team/app/manifests/"+digestOf(first), "", nil)
	if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "blacked out") {
		t.Errorf("blacked out: %d %s", rec.Code, rec.Body)
	}
}

// A tags list holds the tags whose folder the caller may read, page by page,
// and answers NAME_UNKNOWN to a caller who may read none, as 7.184.0 does.
func TestAccTagsListHoldsReadableTags(t *testing.T) {
	w, _, _ := tagWorld(t)
	w.pushTags("team/app", "first layer", "0.9", "3.0")
	for _, key := range []string{"docker-local", "docker-virtual"} {
		target := "/v2/" + key + "/team/app/tags/list"
		get := func(who, query string) *httptest.ResponseRecorder {
			return send(principalAs(t, w.db, w.h, who), http.MethodGet, target+query, "", nil)
		}
		for _, c := range []struct {
			who, query string
			tags       []string
			link       bool
		}{
			{"one", "", []string{"1.0"}, false},
			{"one", "?n=1", []string{"1.0"}, false},
			{"one", "?n=0", []string{}, false},
			{"one", "?last=1.0", []string{}, false},
			{"files", "", []string{"0.9", "1.0", "3.0"}, false},
			{"files", "?n=1&last=1.0", []string{"3.0"}, false},
			{"files", "?n=2", []string{"0.9", "1.0"}, true},
			{"whole", "", []string{"0.9", "1.0", "2.0", "3.0"}, false},
			{"whole", "?n=1&last=1.0", []string{"2.0"}, true},
		} {
			rec := get(c.who, c.query)
			if got := list(t, rec).Tags; !slices.Equal(got, c.tags) || (rec.Header().Get("Link") != "") != c.link {
				t.Errorf("%s %s%s: %v, Link %q", c.who, key, c.query, got, rec.Header().Get("Link"))
			}
		}
		for _, query := range []string{"", "?n=0"} {
			expect(t, get("nobody", query), http.StatusNotFound, CodeNameUnknown)
		}
		// Read on a folder of the image that holds no tag lists none.
		if rec := get("uploads", ""); rec.Code != http.StatusNotFound {
			t.Errorf("%s uploads: %d %s", key, rec.Code, rec.Body)
		}
	}
}

// An image that holds manifests and no tag is known to a reader of the image,
// with an empty list, and to no reader of one tag.
func TestAccTagsListOfAnUntaggedImage(t *testing.T) {
	w, first, _ := tagWorld(t)
	for _, ref := range []string{"1.0", "2.0"} {
		expect(t, w.do(http.MethodDelete, "/v2/docker-local/team/app/manifests/"+ref, "", nil), http.StatusAccepted, "")
	}
	w.uploadBlobs("team/app", imageConfig, "first layer")
	expect(t, w.do(http.MethodPut, "/v2/docker-local/team/app/manifests/"+digestOf(first), first, ociManifest), http.StatusCreated, "")
	for _, key := range []string{"docker-local", "docker-virtual"} {
		target := "/v2/" + key + "/team/app/tags/list"
		if got := list(t, send(principalAs(t, w.db, w.h, "whole"), http.MethodGet, target, "", nil)).Tags; len(got) != 0 {
			t.Errorf("%s: %v", key, got)
		}
		expect(t, send(principalAs(t, w.db, w.h, "one"), http.MethodGet, target, "", nil), http.StatusNotFound, CodeNameUnknown)
	}
}

// The referrers list leaves out a manifest whose folder the caller may not
// read, and keeps one that a readable folder holds as well.
func TestAccReferrersHoldReadableManifests(t *testing.T) {
	w, first, _ := tagWorld(t)
	w.uploadBlobs("team/app", imageConfig, "layer")
	signature := func(note, tag string) string {
		body := referrer("application/vnd.example.sig", first, note)
		expect(t, w.do(http.MethodPut, "/v2/docker-local/team/app/manifests/"+tag, body, ociManifest), http.StatusCreated, "")
		return digestOf(body)
	}
	hidden := signature("hidden", "sig")
	shown := signature("shown", "sig2")
	expect(t, w.do(http.MethodPut, "/v2/docker-local/team/app/manifests/1.0", referrer("application/vnd.example.sig", first, "shown"), ociManifest),
		http.StatusCreated, "")
	for _, key := range []string{"docker-local", "docker-virtual"} {
		target := "/v2/" + key + "/team/app/referrers/" + digestOf(first)
		rec := send(principalAs(t, w.db, w.h, "one"), http.MethodGet, target, "", nil)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), shown) || strings.Contains(rec.Body.String(), hidden) {
			t.Errorf("%s one: %d %s", key, rec.Code, rec.Body)
		}
		rec = send(principalAs(t, w.db, w.h, "whole"), http.MethodGet, target, "", nil)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), shown) || !strings.Contains(rec.Body.String(), hidden) {
			t.Errorf("%s whole: %d %s", key, rec.Code, rec.Body)
		}
	}
}

// A delete asks Delete on each folder it removes. One that may not go refuses
// the delete whole, and a digest answers alike whether or not it exists.
func TestAccDeleteAsksEachFolder(t *testing.T) {
	w, first, second := tagWorld(t)
	w.pushTags("team/app", "first layer", "3.0")
	const base = "/v2/docker-local/team/app/manifests/"
	remove := func(who, ref string) *httptest.ResponseRecorder {
		return send(principalAs(t, w.db, w.h, who), http.MethodDelete, base+ref, "", nil)
	}
	for _, who := range []string{"one", "files"} {
		expect(t, remove(who, "2.0"), http.StatusForbidden, CodeUnauthorized)
		expect(t, remove(who, digestOf(second)), http.StatusForbidden, CodeUnauthorized)
	}
	// 3.0 holds the manifest of 1.0 too.
	expect(t, remove("one", digestOf(first)), http.StatusForbidden, CodeUnauthorized)
	expect(t, remove("one", digestOf("absent")), http.StatusForbidden, CodeUnauthorized)
	for _, tag := range []string{"1.0", "2.0", "3.0"} {
		expect(t, w.do(http.MethodGet, base+tag, "", nil), http.StatusOK, "")
	}
	expect(t, remove("whole", "3.0"), http.StatusAccepted, "")
	expect(t, remove("one", digestOf(first)), http.StatusAccepted, "")
	expect(t, remove("one", "1.0"), http.StatusNotFound, CodeManifestUnknown)
	expect(t, remove("whole", digestOf("absent")), http.StatusNotFound, CodeManifestUnknown)
	expect(t, remove("whole", "2.0"), http.StatusAccepted, "")
}

// A pull by digest whose second search fails is a fault, not a missing digest.
func TestAccReadableCopyStoreFault(t *testing.T) {
	w, _, second := tagWorld(t)
	for _, ref := range []string{"manifests/" + digestOf(second), "blobs/" + digestOf("second layer")} {
		var noted error
		g := New(Options{
			Store: itemsFault{Store: w.db, items: failingCopies{w.db.Items()}}, Blobs: w.blobs,
			Fault: func(_ *http.Request, err error) { noted = err },
		})
		rec := send(principalAs(t, w.db, router(g), "one"), http.MethodGet, "/v2/docker-local/team/app/"+ref, "", nil)
		if rec.Code != http.StatusInternalServerError || !errors.Is(noted, errBoom) {
			t.Errorf("%s: %d %s, noted %v", ref, rec.Code, rec.Body, noted)
		}
	}
}

// A virtual repository's token scope grants pull to a caller who may read one
// tag of the image in a member, as a local repository's does.
func TestAccTokenScopeOfATagReader(t *testing.T) {
	w, _, _ := tagWorld(t)
	g := New(Options{Store: w.db})
	for who, want := range map[string][]string{"one": {actionPull}, "nobody": nil} {
		_, d, err := accesstest.Over(t, w.db).API().Authorizer.Authorize(t.Context(), kernel.Principal{Name: who}, true)
		if err != nil {
			t.Fatal(err)
		}
		got, err := g.allowedOn(api.WithCaller(t.Context(), kernel.Principal{Name: who}, d), "", "docker-virtual/team/app")
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("%s: %v, %v", who, got, err)
		}
	}
}

// A push that replaces a tag asks Delete where deleting the tag does: at its
// folder and at the manifest in it, which a pattern such as app/2.0/* covers.
func TestAccOverwriteAsksTheTagFolder(t *testing.T) {
	w, first, second := tagWorld(t)
	if err := w.db.Permissions().Create(context.Background(), accesstest.Permission{
		Name: "push", Resources: map[api.ResourceType]accesstest.Resource{api.ResourceArtifact: {
			Actions: accesstest.Grants{Users: map[string]api.Actions{"files": api.ActionWrite, "whole": api.ActionWrite}},
			Targets: map[string]accesstest.Target{"docker-local": {Include: []string{"team/app/**"}}},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	const base = "/v2/docker-local/team/app/manifests/"
	push := func(who, tag, body string) *httptest.ResponseRecorder {
		return send(principalAs(t, w.db, w.h, who), http.MethodPut, base+tag, body, ociManifest)
	}
	expect(t, push("files", "2.0", first), http.StatusForbidden, CodeUnauthorized)
	if got := w.do(http.MethodGet, base+"2.0", "", nil); got.Body.String() != second {
		t.Fatalf("the refused push replaced the tag: %s", got.Body)
	}
	// The manifest the tag already holds asks it too, as 7.184.0 does.
	expect(t, push("files", "2.0", second), http.StatusForbidden, CodeUnauthorized)
	expect(t, push("files", "1.0", second), http.StatusCreated, "")
	expect(t, push("whole", "2.0", first), http.StatusCreated, "")
}
