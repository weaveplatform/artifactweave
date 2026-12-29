package accesshttp

import (
	"context"
	"errors"
	"net/http"

	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/access/core/trusted"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	artgen "github.com/weaveplatform/artifactweave/internal/platform/gen/artifactory"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

// trustedKeyBody is the wire form of a stored trusted key, which
// artifactory_distribution_public_key reads into state. Times are UTC, so
// the create answer and every later list spell them alike whatever zone the
// store hands them back in; a key that never expires has no valid_until.
// type is the member JFrog's client reads from the list; a stored key that
// no longer parses has none.
func trustedKeyBody(k model.TrustedKey) artgen.TrustedKey {
	out := artgen.TrustedKey{Kid: &k.Kid, Alias: &k.Alias, Fingerprint: &k.Fingerprint, Key: &k.PublicKey}
	if k.Type != "" {
		out.Type = &k.Type
	}
	if k.IssuedBy != "" {
		out.IssuedBy = &k.IssuedBy
	}
	if !k.IssuedOn.IsZero() {
		on := k.IssuedOn.UTC()
		out.IssuedOn = &on
	}
	if !k.ValidUntil.IsZero() {
		until := k.ValidUntil.UTC()
		out.ValidUntil = &until
	}
	return out
}

// trustedKeyText is the key a create sends: in public_key, as the spec and
// JFrog's reference name it, or in key, as the pinned Terraform provider
// posts it. Both may be sent only when they agree, so the stored key is
// never a guess between two.
func trustedKeyText(in *artgen.TrustedKeyInput) (string, error) {
	var documented, provider string
	if in.PublicKey != nil {
		documented = *in.PublicKey
	}
	if in.Key != nil {
		provider = *in.Key
	}
	switch {
	case documented != "" && provider != "" && documented != provider:
		return "", httpkit.BadRequestf("Send the key in one of 'public_key' or 'key', not two different keys")
	case documented != "":
		return documented, nil
	case provider != "":
		return provider, nil
	default:
		return "", httpkit.BadRequestf("'public_key' or 'key' is required")
	}
}

// GetTrustedKeys lists every trusted key, as {"keys":[]} when there are
// none, which the provider reads to refresh and import by alias.
func (s SecurityAPI) GetTrustedKeys(
	ctx context.Context,
	_ artgen.GetTrustedKeysRequestObject,
) (artgen.GetTrustedKeysResponseObject, error) {
	st, err := s.adminStore(ctx)
	if err != nil {
		return nil, err
	}
	keys, err := trusted.New(st.Keys()).List(ctx)
	if err != nil {
		return nil, s.internalError(ctx, "list trusted keys", err)
	}
	out := make([]artgen.TrustedKey, 0, len(keys))
	for _, k := range keys {
		out = append(out, trustedKeyBody(k))
	}
	return artgen.GetTrustedKeys200JSONResponse{Keys: &out}, nil
}

// SetDistributionPublicGpgKey stores a public key to trust: an OpenPGP key
// for release bundles, or an RSA, ECDSA or Ed25519 key that evidence is
// signed with, as jf evd generate-key-pair uploads one. It answers 201
// with the stored key, the only status artifactory_distribution_public_key
// accepts, and the key text exactly as sent, which the provider writes into
// state. Every refusal, a taken alias among them, is a 400 as the spec says;
// none echoes key material.
func (s SecurityAPI) SetDistributionPublicGpgKey(
	ctx context.Context,
	req artgen.SetDistributionPublicGpgKeyRequestObject,
) (artgen.SetDistributionPublicGpgKeyResponseObject, error) {
	st, err := s.adminStore(ctx)
	if err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, httpkit.BadRequestf("A trusted key body is required")
	}
	text, err := trustedKeyText(req.Body)
	if err != nil {
		return nil, err
	}
	k, err := trusted.New(st.Keys()).Add(ctx, req.Body.Alias, text)
	var refused trusted.Invalid
	switch {
	case errors.As(err, &refused):
		return nil, httpkit.BadRequestf("%s", refused.Reason)
	case errors.Is(err, kernel.ErrConflict):
		return nil, httpkit.BadRequestf("A trusted key with alias '%s' already exists", req.Body.Alias)
	case err != nil:
		return nil, s.internalError(ctx, "store trusted key", err)
	}
	return artgen.SetDistributionPublicGpgKey201JSONResponse(trustedKeyBody(k)), nil
}

// DeleteTrustedKey removes a trusted key by its kid and answers 204; the
// provider accepts 204 or 200.
func (s SecurityAPI) DeleteTrustedKey(
	ctx context.Context,
	req artgen.DeleteTrustedKeyRequestObject,
) (artgen.DeleteTrustedKeyResponseObject, error) {
	st, err := s.adminStore(ctx)
	if err != nil {
		return nil, err
	}
	switch err := trusted.New(st.Keys()).Delete(ctx, req.KeyId); {
	case errors.Is(err, kernel.ErrNotFound):
		return nil, apierror.New(http.StatusNotFound, "Trusted key '"+req.KeyId+"' does not exist")
	case err != nil:
		return nil, s.internalError(ctx, "delete trusted key", err)
	}
	return artgen.DeleteTrustedKey204Response{}, nil
}
