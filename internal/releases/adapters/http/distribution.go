package releaseshttp

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	distributiongen "github.com/weaveplatform/artifactweave/internal/platform/gen/distribution"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/platform/observe"
	"github.com/weaveplatform/artifactweave/internal/releases/core/bundlev1"
	"github.com/weaveplatform/artifactweave/internal/releases/core/distribution"
	bundlesigning "github.com/weaveplatform/artifactweave/internal/releases/core/signing"
)

// settingsPath is the Distribution settings route, whose body
// KeepsSettingsBody keeps so that an unknown field can be refused.
const settingsPath = "/distribution/api/v1/system/settings"

// DistributionAPI is the releases module's part of the Distribution spec's
// strict server. A missing service answers 501 for the operations it owns;
// an authorized scrape with collection disabled returns empty exposition.
type DistributionAPI struct {
	Telemetry  *observe.Telemetry
	Authorizer accessapi.Authorizer
	System     *distribution.System
	Security   Security
	// Bundles serves the release bundle v1 versions.
	Bundles *bundlev1.Service
	// Keys serves the bundle signing keys (keys/pgp).
	Keys *bundlesigning.Keys
	// Distributor serves distribution to edges: distribute, abort, the
	// edge list and the tracker status reads.
	Distributor *distribution.Distributor
	// Exports and Imports serve export to an archive and import from the
	// import directory (export.go).
	Exports *bundlev1.Exporter
	Imports *bundlev1.Importer
}

func (s DistributionAPI) system() (distribution.System, error) {
	if s.System == nil {
		return distribution.System{}, apierror.ErrNotImplemented
	}
	return *s.System, nil
}

// GetDistributionSystemInfo answers the version, service id and health that
// jfrog-client-go reads as the Distribution version. An unavailable store is
// reported in the body, not the status, as Distribution reports it.
func (s DistributionAPI) GetDistributionSystemInfo(
	ctx context.Context,
	_ distributiongen.GetDistributionSystemInfoRequestObject,
) (distributiongen.GetDistributionSystemInfoResponseObject, error) {
	sys, err := s.system()
	if err != nil {
		return nil, err
	}
	if _, err := kernel.RequireAuthenticated(ctx); err != nil {
		return nil, err //nolint:wrapcheck // the typed refusal carries its status
	}
	status := distributiongen.STABLE
	info := distributiongen.GetDistributionSystemInfo200JSONResponse{
		Version: httpkit.PtrTo(distribution.Version), ServiceId: httpkit.PtrTo(sys.ServiceID()),
	}
	if failed := sys.Probe(ctx); failed != nil {
		httpkit.NoteCause(ctx, failed)
		status, info.Message = distributiongen.UNSTABLE, httpkit.PtrTo(failed.Reason)
	}
	info.Status = &status
	return info, nil
}

// DistributionPing answers OK while the metadata store answers, and 500
// naming the dependency otherwise, as Distribution's ping does. Anonymous
// may ping while anonymous access is on.
func (s DistributionAPI) DistributionPing(
	ctx context.Context,
	_ distributiongen.DistributionPingRequestObject,
) (distributiongen.DistributionPingResponseObject, error) {
	sys, err := s.system()
	if err != nil {
		return nil, err
	}
	if _, err := httpkit.Principal(ctx); err != nil {
		return nil, err //nolint:wrapcheck // the typed refusal carries its status
	}
	if failed := sys.Probe(ctx); failed != nil {
		httpkit.NoteCause(ctx, failed)
		return nil, apierror.New(http.StatusInternalServerError, failed.Reason)
	}
	return distributiongen.DistributionPing200JSONResponse{
		Message: httpkit.PtrTo("OK"), StatusCode: httpkit.PtrTo(http.StatusOK),
	}, nil
}

// GetDistributionSystemSettings answers the stored settings to an
// administrator.
func (s DistributionAPI) GetDistributionSystemSettings(
	ctx context.Context,
	_ distributiongen.GetDistributionSystemSettingsRequestObject,
) (distributiongen.GetDistributionSystemSettingsResponseObject, error) {
	sys, err := s.system()
	if err != nil {
		return nil, err
	}
	if err := adminOnly(ctx); err != nil {
		return nil, err
	}
	on, err := sys.CallHome(ctx)
	if err != nil {
		return nil, apiError(ctx, err)
	}
	return distributiongen.GetDistributionSystemSettings200JSONResponse{CallHomeEnabled: &on}, nil
}

// UpdateDistributionSystemSettings replaces the settings for an
// administrator. A field it does not know is refused rather than dropped,
// so a client is never told a setting took effect that was never stored.
func (s DistributionAPI) UpdateDistributionSystemSettings(
	ctx context.Context,
	req distributiongen.UpdateDistributionSystemSettingsRequestObject,
) (distributiongen.UpdateDistributionSystemSettingsResponseObject, error) {
	sys, err := s.system()
	if err != nil {
		return nil, err
	}
	if err := adminOnly(ctx); err != nil {
		return nil, err
	}
	body := httpkit.Deref(req.Body)
	if raw := httpkit.RawBody(ctx); raw != nil {
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		body = distributiongen.SystemSettings{}
		if err := dec.Decode(&body); err != nil {
			return nil, httpkit.BadRequestf("invalid distribution settings: %v", err)
		}
	}
	if err := sys.SetCallHome(ctx, httpkit.Deref(body.CallHomeEnabled)); err != nil {
		return nil, apiError(ctx, err)
	}
	return distributiongen.UpdateDistributionSystemSettings200Response{}, nil
}

// KeepsSettingsBody reports whether r is a settings update, whose raw body
// the router keeps (httpkit.WithRawBody): the Distribution settings, whose
// unknown fields the generated binder drops and the handler must refuse,
// and the retention enable state, whose missing enable it reads as false.
func KeepsSettingsBody(r *http.Request) bool {
	return r.Method == http.MethodPost && (r.URL.Path == settingsPath || r.URL.Path == retentionEnablePath)
}
