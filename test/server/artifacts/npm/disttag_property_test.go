package npm_test

import (
	"encoding/json"
	"maps"
	"net/http"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	"github.com/weaveplatform/artifactweave/internal/access/api"
	npmfmt "github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/npm"
)

// TestAccNpmDistTagPropertyNeedsAnnotateAlone: setting npm.disttag through
// the property API needs Annotate and no Deploy, where npm's own dist-tag
// route needs both, and the packument shows the tag, latest included. As
// captured on JFrog 7.184.0.
func TestAccNpmDistTagPropertyNeedsAnnotateAlone(t *testing.T) {
	w := newItemWorld(t, false)
	grants := map[string]api.Actions{
		"tag-annotator": api.ActionRead | api.ActionAnnotate,
		"tag-writer":    api.ActionRead | api.ActionWrite,
	}
	for name := range grants {
		if err := w.db.Users().Create(t.Context(), accesstest.User{Name: name, PasswordHash: cheapHash}); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.db.Permissions().Create(t.Context(), accesstest.Permission{
		Name: "tag-properties",
		Resources: map[api.ResourceType]accesstest.Resource{api.ResourceArtifact: {
			Actions: accesstest.Grants{Users: grants},
			Targets: map[string]accesstest.Target{"npm-local": {Include: []string{"**"}}},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	for _, v := range []string{"1.0.0", "1.1.0"} {
		wantStatus(t, w.do(http.MethodPut, "/artifactory/npm-local/"+npmfmt.CanonicalPath("tagged", v),
			"admin", string(npmTarballOf("tagged", v))), http.StatusCreated)
	}
	tags := func(want map[string]string) {
		t.Helper()
		rec := w.do(http.MethodGet, "/artifactory/api/npm/npm-local/tagged", "tag-annotator", "")
		wantStatus(t, rec, http.StatusOK)
		var doc struct {
			Tags map[string]string `json:"dist-tags"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil || !maps.Equal(doc.Tags, want) {
			t.Fatalf("dist-tags = %v, %v, want %v", doc.Tags, err, want)
		}
	}
	set := func(tag, as string, want int) {
		t.Helper()
		wantStatus(t, w.do(http.MethodPut, "/artifactory/api/storage/npm-local/"+npmfmt.CanonicalPath("tagged", "1.0.0")+
			"?properties=npm.disttag="+tag, as, ""), want)
	}
	tags(map[string]string{"latest": "1.1.0"})
	set("beta", "tag-writer", http.StatusForbidden)
	wantStatus(t, w.do(http.MethodPut, "/artifactory/api/npm/npm-local/-/package/tagged/dist-tags/beta",
		"tag-annotator", `"1.0.0"`), http.StatusForbidden)
	tags(map[string]string{"latest": "1.1.0"})
	set("beta", "tag-annotator", http.StatusNoContent)
	tags(map[string]string{"beta": "1.0.0", "latest": "1.1.0"})
	set("latest", "tag-annotator", http.StatusNoContent)
	tags(map[string]string{"latest": "1.0.0"})
}
