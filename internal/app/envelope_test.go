package app

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/test/server/support"
)

// rendered is what apierror.Write answers under profile for e.
func rendered(profile apierror.Profile, e *apierror.Error) (string, []byte) {
	rec := httptest.NewRecorder()
	apierror.Write(rec, profile, e)
	return rec.Header().Get("Content-Type"), rec.Body.Bytes()
}

// TestAccEnvelopeCheckKnowsEveryProfile holds support.CheckEnvelope to
// apierror.Write: it accepts each profile's own 404 and 501, and rejects an
// empty body, a status other than the one answered, another service's
// envelope and an HTML page. Profiles that render the same document (Xray
// and npm, platform federation and Grid, APM and Swift) cannot tell each
// other apart, so the cross-profile cases are the pairs the status table
// can confuse: Access under Artifactory, Artifactory under every other JSON
// profile.
func TestAccEnvelopeCheckKnowsEveryProfile(t *testing.T) {
	const html = "<html><body>Not Found</body></html>"
	// carriesStatus are the profiles whose document repeats the status.
	carriesStatus := map[apierror.Profile]bool{
		apierror.ProfileArtifactory:       true,
		apierror.ProfileTerraformBackend:  true,
		apierror.ProfileJFrogDistribution: true,
		apierror.ProfileArtifactoryLegacy: true,
		apierror.ProfileImportExport:      true,
		apierror.ProfileAPM:               true,
		apierror.ProfileSwiftRegistry:     true,
		apierror.ProfileSCIM:              true,
		apierror.ProfileOneModel:          true,
	}
	_, artifactoryBody := rendered(apierror.ProfileArtifactory, apierror.New(http.StatusNotFound, "missing"))
	profiles := 0
	for profile := apierror.ProfileArtifactory; profile <= apierror.ProfileOneModel; profile++ {
		profiles++
		for _, e := range []*apierror.Error{
			apierror.New(http.StatusNotFound, "missing"),
			apierror.ErrNotImplemented,
		} {
			contentType, body := rendered(profile, e)
			if err := support.CheckEnvelope(profile, e.Status, contentType, body); err != nil {
				t.Errorf("profile %d, its own %d: %v", profile, e.Status, err)
			}
			if err := support.CheckEnvelope(profile, e.Status, contentType, nil); err == nil {
				t.Errorf("profile %d: an empty body passes", profile)
			}
			if carriesStatus[profile] {
				if err := support.CheckEnvelope(profile, http.StatusConflict, contentType, body); err == nil {
					t.Errorf("profile %d: a %d body passes as a 409", profile, e.Status)
				}
			}
		}
		if profile == apierror.ProfileText {
			_, body := rendered(profile, apierror.New(http.StatusNotFound, "missing"))
			if err := support.CheckEnvelope(profile, http.StatusNotFound, "application/json", body); err == nil {
				t.Error("ProfileText: a JSON content type passes")
			}
			continue
		}
		if err := support.CheckEnvelope(profile, http.StatusNotFound, "text/html", []byte(html)); err == nil {
			t.Errorf("profile %d: an HTML page passes", profile)
		}
		if profile != apierror.ProfileArtifactory &&
			bytes.Equal(artifactoryBody, mustRender(profile)) {
			t.Fatalf("profile %d renders Artifactory's document; the cross check proves nothing", profile)
		}
		if profile != apierror.ProfileArtifactory {
			if err := support.CheckEnvelope(profile, http.StatusNotFound, "application/json", artifactoryBody); err == nil {
				t.Errorf("profile %d: Artifactory's envelope passes", profile)
			}
		}
	}
	_, accessBody := rendered(apierror.ProfileAccess, apierror.New(http.StatusNotFound, "missing"))
	if err := support.CheckEnvelope(apierror.ProfileArtifactory, http.StatusNotFound, "application/json", accessBody); err == nil {
		t.Error("ProfileArtifactory: Access's envelope passes")
	}
	if profiles != 19 {
		t.Errorf("checked %d profiles, want the 19 apierror declares", profiles)
	}
}

func mustRender(profile apierror.Profile) []byte {
	_, body := rendered(profile, apierror.New(http.StatusNotFound, "missing"))
	return body
}
