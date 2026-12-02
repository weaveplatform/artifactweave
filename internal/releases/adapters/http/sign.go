package releaseshttp

import (
	"context"
	"net/http"
	"strings"

	distributiongen "github.com/weaveplatform/artifactweave/internal/platform/gen/distribution"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/releases/core/bundlev1"
)

// errNotSigned is the 404 of a signed form or digest an OPEN version does
// not have.
var errNotSigned = apierror.New(http.StatusNotFound, "The release bundle version is not signed")

// signing reports whether a create or update asks for the version to be
// signed in the same call: sign_immediately, or a passphrase, which the
// spec says signs too.
func signing(sign *bool, passphrase *string) bool {
	return httpkit.Deref(sign) || httpkit.Deref(passphrase) != ""
}

// signer returns the version service when it can sign, and 501 otherwise,
// as a router built without signing answers.
func (s DistributionAPI) signer(ctx context.Context) (*bundlev1.Service, error) {
	svc, err := s.bundles(ctx)
	if err != nil {
		return nil, err
	}
	if !svc.CanSign() {
		return nil, apierror.ErrNotImplemented
	}
	return svc, nil
}

// digestOf is the X-Checksum-Sha256 of a version this call signed, nil
// when it signed nothing.
func digestOf(v bundlev1.Version, signed bool) *string {
	if !signed || v.Bundle.ManifestSHA256 == "" {
		return nil
	}
	return httpkit.PtrTo(v.Bundle.ManifestSHA256)
}

// SignReleaseBundleV1Version signs an OPEN version, 200 with the manifest's
// SHA-256 in X-Checksum-Sha256, which jf ds rbs requires ([S]
// jfrog-client-go distribution/services/sign.go:48). The version is SIGNED
// at once and STORED once the work item has copied it. The passphrase
// reaches the signing alone: it is in no answer, log line or work item.
func (s DistributionAPI) SignReleaseBundleV1Version(
	ctx context.Context,
	req distributiongen.SignReleaseBundleV1VersionRequestObject,
) (distributiongen.SignReleaseBundleV1VersionResponseObject, error) {
	svc, err := s.signer(ctx)
	if err != nil {
		return nil, err
	}
	var storing *string
	if req.Body != nil {
		storing = req.Body.StoringRepository
	}
	v, err := svc.Sign(ctx, req.ReleaseBundleName, req.ReleaseBundleVersion, storing,
		httpkit.Deref(req.Params.XGPGPASSPHRASE))
	if err != nil {
		return nil, apiError(ctx, err)
	}
	return distributiongen.SignReleaseBundleV1Version200JSONResponse{
		Body:    versionBody(v),
		Headers: distributiongen.SignReleaseBundleV1Version200ResponseHeaders{XChecksumSha256: digestOf(v, true)},
	}, nil
}

// signedForm answers a signed version's jose (the stored compact JWS) or
// jws form (its flattened JSON serialisation, research 17's correction of
// the spec's swapped formats).
func signedForm(
	v bundlev1.Version,
	format distributiongen.GetReleaseBundleV1VersionDetailsParamsFormat,
) (distributiongen.GetReleaseBundleV1VersionDetailsResponseObject, error) {
	compact := v.Bundle.ManifestJWS
	if v.Bundle.State.Editable() || compact == "" {
		return nil, errNotSigned
	}
	if format == distributiongen.Jose {
		return distributiongen.GetReleaseBundleV1VersionDetails200ApplicationjoseResponse{
			Body: strings.NewReader(compact), ContentLength: int64(len(compact)),
		}, nil
	}
	parts := strings.Split(compact, ".")
	if len(parts) != 3 {
		// Only signing writes the JWS, always compact; another shape is a
		// damaged row, not the caller's fault.
		return nil, apierror.New(http.StatusInternalServerError, "internal error")
	}
	return distributiongen.GetReleaseBundleV1VersionDetails200ApplicationJosePlusJSONResponse{
		Protected: parts[0], Payload: parts[1], Signature: parts[2],
	}, nil
}
