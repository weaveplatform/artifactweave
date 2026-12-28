package npmhttp

import (
	"net/http"

	"github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/http/pkgroute"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote/source"
	npmfmt "github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/npm"
)

// virtualAttestations answers with the attestations of the member that
// supplies the version in the merged packument, after the checks a tarball's
// read makes. Two members may hold different content under one version, so
// only that member's document is about the tarball the packument advertises:
// a member without one answers 404, and no other member is asked. A tarball
// falls through to a later member with the same bytes (virtualTarball),
// because its checksum shows it is the same; an attestation has no such
// check here.
func (h handler) virtualAttestations(w http.ResponseWriter, r *http.Request, name, version string) {
	path := npmfmt.CanonicalPath(name, version)
	if !h.virtualFolder(w, r, name) {
		return
	}
	if err := h.k.CheckDownload(r, path); err != nil {
		h.k.Error(w, r, err)
		return
	}
	model, supplied, member, err := h.virtualSupplier(r, name, version)
	switch {
	case err != nil:
		h.k.Error(w, r, err)
		return
	case member == nil:
		h.k.Error(w, r, notFound(r))
		return
	}
	c := pkgroute.RequestFrom(member).Repo
	if c.Class == repo.Remote {
		result, err := h.k.Read(member, attestationsResource(name, version))
		if err != nil {
			h.k.Error(w, r, memberAttestationsError(r, err))
			return
		}
		h.fenceVirtualDelivery(r, name, c.Key, model, &result)
		h.serveAttestations(w, member, result)
		return
	}
	found, err := h.k.DownloadItem(member, path)
	if err != nil {
		h.k.Error(w, r, memberAttestationsError(r, err))
		return
	}
	// The merged packument may be older than the member's tarball. An
	// attestation of the new content would not be about the one advertised.
	matches, err := h.matchesVirtual(r, &supplied, c.Key, source.Result{Item: &found.Item})
	switch {
	case err != nil:
		h.k.Error(w, r, err)
	case !matches:
		h.k.Error(w, r, notFound(r))
	default:
		h.storedAttestations(w, r, found.Item, name)
	}
}

// virtualSupplier finds the member that supplies name at version in the
// merged packument, as a request the caller may read the tarball through;
// member is nil when there is none. A packument the download policy refuses
// advertises no version.
func (h handler) virtualSupplier(r *http.Request, name, version string) (
	model npmfmt.VirtualPackage, supplied npmfmt.VirtualVersion, member *http.Request, err error,
) {
	if err = h.k.CheckDocument(r, documentPath(name)); err == nil {
		model, err = h.virtualModel(r, name)
	}
	if err != nil {
		if pkgroute.IsRefusal(err) || member404(err) {
			err = nil
		}
		return model, supplied, nil, err
	}
	supplied, ok := model.Versions[version]
	if !ok {
		return model, supplied, nil, nil
	}
	path := npmfmt.CanonicalPath(name, version)
	members, err := h.k.DownloadMembers(r, path)
	if err != nil {
		return model, supplied, nil, err //nolint:wrapcheck // the kit's own answer
	}
	for _, mr := range members {
		if pkgroute.RequestFrom(mr).Repo.Key == supplied.Member && h.k.Can(mr, path, api.ActionRead) {
			return model, supplied, mr, nil
		}
	}
	return model, supplied, nil, nil
}

// memberAttestationsError answers a member that has no document, or that
// this caller or the member's policy may not read, with the virtual
// repository's own 404. An upstream's outage or refusal keeps its source
// answer, as the keys union's does (keysMemberMiss), so npm fails the audit
// rather than take the version for one without attestations.
func memberAttestationsError(r *http.Request, err error) error {
	if keysMemberMiss(err) {
		return notFound(r)
	}
	return err
}
