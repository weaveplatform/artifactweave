package npm_test

import (
	"encoding/json"
	"net/http"
	"testing"

	npmfmt "github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/npm"
	"github.com/weaveplatform/artifactweave/test/server/support/harness"
)

// A local npm repository keeps and returns handleReleases and
// handleSnapshots, and takes every version with either of them off, by npm
// publish and by a PUT of the tarball, as captured on JFrog 7.184.0.
func TestAccNPMTakesEveryVersionWhateverTheRepositoryHandles(t *testing.T) {
	w := virtualNPMWorld(t, npmfmt.Settings{})
	for key, setting := range map[string]string{
		"no-releases": "handleReleases", "no-snapshots": "handleSnapshots",
	} {
		t.Run(key, func(t *testing.T) {
			config := "/artifactory/api/repositories/" + key
			harness.WantStatus(t, w.Request(http.MethodPut, config, "admin",
				`{"rclass":"local","packageType":"npm","`+setting+`":false}`,
				"Content-Type", "application/json"), http.StatusOK)
			for _, version := range []string{"1.0.1", "1.0.2-beta.1", "1.0.3-SNAPSHOT"} {
				harness.WantStatus(t, w.Request(http.MethodPut, npmBase+key+"/published", "admin",
					npmPublishBody("published", version)), http.StatusCreated)
				harness.WantStatus(t, w.Request(http.MethodPut,
					"/artifactory/"+key+"/"+npmfmt.CanonicalPath("uploaded", version), "admin",
					string(npmTarballOf("uploaded", version))), http.StatusCreated)
				for _, name := range []string{"published", "uploaded"} {
					harness.WantStatus(t, w.Request(http.MethodGet, npmBase+key+"/"+name+"/"+version,
						"admin", ""), http.StatusOK)
				}
			}
			rec := w.Request(http.MethodGet, config, "admin", "")
			harness.WantStatus(t, rec, http.StatusOK)
			var got map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || got[setting] != false {
				t.Fatalf("%s reads back as %v (%v)", setting, got[setting], err)
			}
		})
	}
}
