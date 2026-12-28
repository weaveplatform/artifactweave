package npmhttp

import (
	"net/http"

	"github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote/source"
	npmfmt "github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/npm"
)

// remoteAttestations answers a remote repository's version with its
// upstream's attestations document, unchanged, through the shared retrieval
// contract: the remote's credentials, retrieval cache period, offline mode
// and source errors. npm verifies the bundles itself against Sigstore's
// keys, so the bytes are relayed and never judged here.
//
// Read is asked at the tarball's path, and the download policy applies
// there, so a caller who may not read the version gets the tarball's answer
// before the upstream is asked. An upstream without the document answers
// 404, and a failing one the source error the keys document answers
// (remoteKeys), so npm fails the audit rather than skip it.
func (h handler) remoteAttestations(w http.ResponseWriter, r *http.Request, name, version string) {
	if !h.k.Require(w, r, npmfmt.CanonicalPath(name, version), api.ActionRead) {
		return
	}
	result, err := h.k.Read(r, attestationsResource(name, version))
	if err != nil {
		if upstreamMissing(err) {
			err = notFound(r)
		}
		h.k.Error(w, r, err)
		return
	}
	h.serveAttestations(w, r, result)
}

// serveAttestations serves the upstream's document under the registry's own
// label, whatever the upstream sent, as remoteKeys does.
func (h handler) serveAttestations(w http.ResponseWriter, r *http.Request, result source.Result) {
	if result.Stream != nil {
		result.Stream.MediaType = jsonType
	}
	h.k.ServeResult(w, r, result)
}

// attestationsResource is the upstream's attestations document of name at
// version. Its cache entry shares the tarball's path, so both follow one
// permission and one pattern; the variant keeps the two entries apart.
func attestationsResource(name, version string) source.Resource {
	return source.Resource{
		Kind:                source.ResourceKindMetadata,
		Path:                npmfmt.CanonicalPath(name, version),
		UpstreamPath:        attestationsRoute(name, version),
		Method:              http.MethodGet,
		Accept:              jsonType,
		ExpectedContentType: jsonType,
		Variant:             "npm-attestations-v1",
		Validate:            validateObjects("attestations"),
	}
}
