package evidencehttp

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/evidence/core/service"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	evidencegen "github.com/weaveplatform/artifactweave/internal/platform/gen/evidence"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

// TestUnitEvidenceVersion: the version read answers the captured 7.x
// Evidence version as text/plain, whoever asks, and VersionRequest marks
// only its GET for the router's authentication to skip. The version is a
// plain major.minor.patch at or above the least versions jf requires for
// the entity routes (7.1269.0) and revocation (7.1695.0): a string of any
// other form would pass jf's check as a development build, and a lower one
// would make jf refuse both features.
func TestUnitEvidenceVersion(t *testing.T) {
	var s EvidenceAPI
	res, err := s.GetEvidenceServiceVersion(t.Context(), evidencegen.GetEvidenceServiceVersionRequestObject{})
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	if err := res.VisitGetEvidenceServiceVersionResponse(rec); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "text/plain" || rec.Body.String() != "7.1791.0" {
		t.Errorf("%d %q %q, want 200 text/plain 7.1791.0", rec.Code, rec.Header().Get("Content-Type"), rec.Body)
	}
	m := regexp.MustCompile(`^7\.(\d+)\.\d+$`).FindStringSubmatch(ServiceVersion)
	if m == nil {
		t.Fatalf("ServiceVersion %q, want 7.<minor>.<patch>", ServiceVersion)
	}
	if minor, err := strconv.Atoi(m[1]); err != nil || minor < 1695 {
		t.Errorf("ServiceVersion %q, want a minor of at least 1695", ServiceVersion)
	}
	for _, c := range []struct {
		method, path string
		want         bool
	}{
		{http.MethodGet, "/evidence/api/v1/system/version", true},
		{http.MethodHead, "/evidence/api/v1/system/version", false},
		{http.MethodPost, "/evidence/api/v1/system/version", false},
		{http.MethodGet, "/evidence/api/v1/system/version/", false},
		{http.MethodGet, "/evidence/api/v1/config", false},
		{http.MethodGet, "/evidence/api/v1/config/", false},
	} {
		if got := VersionRequest(httptest.NewRequest(c.method, c.path, nil)); got != c.want {
			t.Errorf("VersionRequest(%s %s) = %t", c.method, c.path, got)
		}
	}
}

// TestUnitEvidenceConfig: the configuration read refuses a request without
// a user, and the anonymous user as well, with 401, and answers every other
// user the three members: the size limit from FileSizeLimitMB, external
// evidence collection where creates are served and not where they answer
// 501 (R8), and not a hosted service. The trailing-slash spelling maps to
// the route.
func TestUnitEvidenceConfig(t *testing.T) {
	var s EvidenceAPI
	for name, ctx := range map[string]context.Context{
		"no principal": t.Context(),
		"anonymous":    kernel.WithPrincipal(t.Context(), kernel.Anonymous),
	} {
		_, err := s.GetEvidenceServiceConfig(ctx, evidencegen.GetEvidenceServiceConfigRequestObject{})
		var typed *apierror.Error
		if !errors.As(err, &typed) || typed.Status != http.StatusUnauthorized {
			t.Errorf("%s: error %v, want a 401", name, err)
		}
	}
	ctx := kernel.WithPrincipal(t.Context(), kernel.Principal{Name: "reader"})
	for supported, api := range map[string]EvidenceAPI{"false": s, "true": {Service: &service.Service{}}} {
		res, err := api.GetEvidenceServiceConfig(ctx, evidencegen.GetEvidenceServiceConfigRequestObject{})
		if err != nil {
			t.Fatal(err)
		}
		rec := httptest.NewRecorder()
		if err := res.VisitGetEvidenceServiceConfigResponse(rec); err != nil {
			t.Fatal(err)
		}
		want := `{"evidence_file_size_limit_mb":16,"external_evidence_collection_supported":` + supported + `,"is_saas":false}`
		if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != want {
			t.Errorf("%d %s, want 200 %s", rec.Code, rec.Body, want)
		}
	}
	if FileSizeLimitMB != 16 {
		t.Errorf("FileSizeLimitMB = %d, want the 16 of ruling R18", FileSizeLimitMB)
	}
	slashes := SlashCollections()
	if len(slashes) != 1 || slashes["/evidence/api/v1/config/"] != "/evidence/api/v1/config" {
		t.Errorf("SlashCollections() = %v, want config/ routed as config", slashes)
	}
}
