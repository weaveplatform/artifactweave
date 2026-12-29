package evidencehttp

import (
	"context"
	"net/http"

	"github.com/weaveplatform/artifactweave/internal/evidence/core/service"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	evidencegen "github.com/weaveplatform/artifactweave/internal/platform/gen/evidence"
)

// ServiceVersion is what GET /evidence/api/v1/system/version answers: the
// Evidence service version captured from 7.x (research 46, "REST reads"),
// never artifactweave's own. jf compares any major.minor.patch answer with
// the least Evidence version a feature needs, 7.1269.0 for entities and
// 7.1695.0 for revocation (jfrog-cli-evidence evidence/utils/
// evidence_version.go), so artifactweave's 0.x would make it refuse both
// (P23 ruling R9). It moves only when the contract this server follows does.
const ServiceVersion = "7.1791.0"

// FileSizeLimitMB is the largest evidence request body, in mebibytes
// (P23 ruling R18 [I]; 7.x reports the same 16). It is the one number
// behind both the configuration read's evidence_file_size_limit_mb and
// the limit the create operations enforce, so the two cannot disagree.
const FileSizeLimitMB = 16

const (
	versionPath = "/evidence/api/v1/system/version"
	configPath  = "/evidence/api/v1/config"
)

// EvidenceAPI is the evidence module's part of the Evidence API: the
// service version and the configuration, which are constants of the build,
// so the zero value serves them, and the operations Service carries out.
type EvidenceAPI struct {
	// Service creates and reads evidence. Nil leaves those operations to
	// the router's 501 stubs, as a module built without evidence files does.
	Service *service.Service
}

// VersionRequest reports whether r is a GET of the service version, which
// the router's authentication skips: 7.x answers it without credentials
// (research 46), and jf asks before it has decided whether a feature is
// supported. Skipping, rather than a public route, also keeps bad
// credentials from turning the version into a 401.
func VersionRequest(r *http.Request) bool {
	return r.Method == http.MethodGet && r.URL.Path == versionPath
}

// SlashCollections returns the path clients call with a trailing slash that
// chi would not route: 7.x serves the configuration at config/ (research
// 46), the spelling jf and setup-jfrog-cli send.
func SlashCollections() map[string]string {
	return map[string]string{configPath + "/": configPath}
}

// GetEvidenceServiceVersion answers ServiceVersion as plain text.
func (EvidenceAPI) GetEvidenceServiceVersion(
	context.Context, evidencegen.GetEvidenceServiceVersionRequestObject,
) (evidencegen.GetEvidenceServiceVersionResponseObject, error) {
	return evidencegen.GetEvidenceServiceVersion200TextResponse(ServiceVersion), nil
}

// GetEvidenceServiceConfig answers the limits and capabilities to any
// authenticated user. The anonymous user is refused with 401 even while
// anonymous access is on [I]: 7.x's answer with it on was not captured,
// and a 401 is what it gave without credentials.
//
// external_evidence_collection_supported is true where creates are served
// (P23 ruling R8): setup-jfrog-cli reads it to decide whether to upload
// GitHub attestations, which would only fail against the 501 of a module
// without a service. The captured false came from the trial's licence.
// is_saas is false because this is not the hosted service.
func (a EvidenceAPI) GetEvidenceServiceConfig(
	ctx context.Context, _ evidencegen.GetEvidenceServiceConfigRequestObject,
) (evidencegen.GetEvidenceServiceConfigResponseObject, error) {
	if _, err := kernel.RequireAuthenticated(ctx); err != nil {
		return nil, err //nolint:wrapcheck // the typed refusal carries its status
	}
	return evidencegen.GetEvidenceServiceConfig200JSONResponse{
		EvidenceFileSizeLimitMb:             FileSizeLimitMB,
		ExternalEvidenceCollectionSupported: a.Service != nil,
		IsSaas:                              false,
	}, nil
}
