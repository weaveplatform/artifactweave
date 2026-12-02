package releaseshttp

import (
	"context"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	distributiongen "github.com/weaveplatform/artifactweave/internal/platform/gen/distribution"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	bundlesigning "github.com/weaveplatform/artifactweave/internal/releases/core/signing"
)

// keys returns the signing key service for an administrator. Every keys/pgp
// operation is an administrator's (baseline rule 10): a key list names the
// aliases that sign what edges trust.
func (s DistributionAPI) keys(ctx context.Context) (*bundlesigning.Keys, error) {
	if s.Keys == nil {
		return nil, apierror.ErrNotImplemented
	}
	if err := adminOnly(ctx); err != nil {
		return nil, err
	}
	return s.Keys, nil
}

// gpgKey is a key's public answer. It is built field by field from the
// alias, the public half and the default flag, so no answer can carry the
// private half or the passphrase.
func gpgKey(k accessapi.BundleSigningKey) distributiongen.GpgKey {
	return distributiongen.GpgKey{Alias: k.Alias, PublicKey: k.PublicKey, Default: httpkit.PtrTo(k.IsDefault)}
}

// GetGpgSigningKey answers the default key; 404 when no key is the default.
func (s DistributionAPI) GetGpgSigningKey(
	ctx context.Context, _ distributiongen.GetGpgSigningKeyRequestObject,
) (distributiongen.GetGpgSigningKeyResponseObject, error) {
	svc, err := s.keys(ctx)
	if err != nil {
		return nil, err
	}
	k, err := svc.Default(ctx)
	if err != nil {
		return nil, apiError(ctx, err)
	}
	return distributiongen.GetGpgSigningKey200JSONResponse(gpgKey(k)), nil
}

// SetGpgSigningKey stores a key sent in the wrapped or the flat form and
// answers the propagation report.
func (s DistributionAPI) SetGpgSigningKey(
	ctx context.Context, req distributiongen.SetGpgSigningKeyRequestObject,
) (distributiongen.SetGpgSigningKeyResponseObject, error) {
	svc, err := s.keys(ctx)
	if err != nil {
		return nil, err
	}
	report, err := svc.Upload(ctx, uploadOf(httpkit.Deref(req.Body)))
	if err != nil {
		return nil, apiError(ctx, err)
	}
	return distributiongen.SetGpgSigningKey200JSONResponse(reportOf(report)), nil
}

// UploadAndPropagateGpgSigningKeysForDistribution pushes the key with
// alias, or every key with all=true, to every edge and answers the
// propagation report (KEY-04). Only public halves leave this instance.
func (s DistributionAPI) UploadAndPropagateGpgSigningKeysForDistribution(
	ctx context.Context, req distributiongen.UploadAndPropagateGpgSigningKeysForDistributionRequestObject,
) (distributiongen.UploadAndPropagateGpgSigningKeysForDistributionResponseObject, error) {
	svc, err := s.keys(ctx)
	if err != nil {
		return nil, err
	}
	report, err := svc.Propagate(ctx, httpkit.Deref(req.Params.Alias), httpkit.Deref(req.Params.All))
	if err != nil {
		return nil, apiError(ctx, err)
	}
	return distributiongen.UploadAndPropagateGpgSigningKeysForDistribution200JSONResponse(reportOf(report)), nil
}

// uploadOf is the service's view of an upload body; bundlesigning.Upload chooses
// between the two forms.
func uploadOf(b distributiongen.GpgKeyUpload) bundlesigning.Upload {
	u := bundlesigning.Upload{
		Flat: bundlesigning.KeyPair{
			Alias: httpkit.Deref(b.Alias), PublicKey: httpkit.Deref(b.PublicKey),
			PrivateKey: httpkit.Deref(b.PrivateKey), Passphrase: httpkit.Deref(b.Passphrase),
		},
		Propagate:                httpkit.Deref(b.PropagateToEdgeNodes),
		FailOnPropagationFailure: httpkit.Deref(b.FailOnPropagationFailure),
		SetAsDefault:             httpkit.Deref(b.SetAsDefault),
	}
	if k := b.Key; k != nil {
		u.Key = &bundlesigning.KeyPair{
			Alias: httpkit.Deref(k.Alias), PublicKey: httpkit.Deref(k.PublicKey),
			PrivateKey: httpkit.Deref(k.PrivateKey), Passphrase: httpkit.Deref(k.Passphrase),
		}
		u.Vault = k.VaultData != nil
	}
	return u
}

// reportOf is a propagation report's answer.
func reportOf(r bundlesigning.Report) distributiongen.PropagationReport {
	var out distributiongen.PropagationReport
	out.Report.Status = distributiongen.PropagationReportReportStatus(r.Status)
	if r.Message != "" {
		out.Report.Message = httpkit.PtrTo(r.Message)
	}
	if len(r.Details) == 0 {
		return out
	}
	details := make([]struct {
		JpdId    *string                                               `json:"jpd_id,omitempty"`
		KeyAlias *string                                               `json:"key_alias,omitempty"`
		Name     *string                                               `json:"name,omitempty"`
		Status   *distributiongen.PropagationReportReportDetailsStatus `json:"status,omitempty"`
	}, len(r.Details))
	for i, d := range r.Details {
		details[i].JpdId, details[i].KeyAlias, details[i].Name = httpkit.PtrTo(d.JPDID), httpkit.PtrTo(d.KeyAlias), httpkit.PtrTo(d.Name)
		details[i].Status = httpkit.PtrTo(distributiongen.PropagationReportReportDetailsStatus(d.Status))
	}
	out.Report.Details = &details
	return out
}

// GetAllGpgKeyAliases lists every key as {alias, default, passphrase},
// passphrase saying only whether one is stored.
func (s DistributionAPI) GetAllGpgKeyAliases(
	ctx context.Context, _ distributiongen.GetAllGpgKeyAliasesRequestObject,
) (distributiongen.GetAllGpgKeyAliasesResponseObject, error) {
	svc, err := s.keys(ctx)
	if err != nil {
		return nil, err
	}
	keys, err := svc.List(ctx)
	if err != nil {
		return nil, apiError(ctx, err)
	}
	out := make(distributiongen.GetAllGpgKeyAliases200JSONResponse, len(keys))
	for i, k := range keys {
		out[i] = distributiongen.GpgKeyAlias{
			Alias: k.Alias, Default: httpkit.PtrTo(k.IsDefault), Passphrase: httpkit.PtrTo(k.HasPassphrase()),
		}
	}
	return out, nil
}

// GetGpgPublicKeyByAlias answers one key; 404 for an unknown alias.
func (s DistributionAPI) GetGpgPublicKeyByAlias(
	ctx context.Context, req distributiongen.GetGpgPublicKeyByAliasRequestObject,
) (distributiongen.GetGpgPublicKeyByAliasResponseObject, error) {
	svc, err := s.keys(ctx)
	if err != nil {
		return nil, err
	}
	k, err := svc.Get(ctx, req.Alias)
	if err != nil {
		return nil, apiError(ctx, err)
	}
	return distributiongen.GetGpgPublicKeyByAlias200JSONResponse(gpgKey(k)), nil
}

// UpdateGpgKeyAlias renames a key to the body's alias, or its new_alias
// when alias is absent, and answers the key under its new alias.
func (s DistributionAPI) UpdateGpgKeyAlias(
	ctx context.Context, req distributiongen.UpdateGpgKeyAliasRequestObject,
) (distributiongen.UpdateGpgKeyAliasResponseObject, error) {
	svc, err := s.keys(ctx)
	if err != nil {
		return nil, err
	}
	body := httpkit.Deref(req.Body)
	newAlias := httpkit.Deref(body.Alias)
	if newAlias == "" {
		newAlias = httpkit.Deref(body.NewAlias)
	}
	k, err := svc.Rename(ctx, req.Alias, newAlias)
	if err != nil {
		return nil, apiError(ctx, err)
	}
	return distributiongen.UpdateGpgKeyAlias200JSONResponse(gpgKey(k)), nil
}

// DeleteGpgKeyByAlias removes a key; 404 for an unknown alias.
func (s DistributionAPI) DeleteGpgKeyByAlias(
	ctx context.Context, req distributiongen.DeleteGpgKeyByAliasRequestObject,
) (distributiongen.DeleteGpgKeyByAliasResponseObject, error) {
	svc, err := s.keys(ctx)
	if err != nil {
		return nil, err
	}
	if err := svc.Delete(ctx, req.Alias); err != nil {
		return nil, apiError(ctx, err)
	}
	return distributiongen.DeleteGpgKeyByAlias200Response{}, nil
}
