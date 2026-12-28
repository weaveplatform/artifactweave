package pypihttp

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/http/pkgroute"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote/source"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/generic"
	pypifmt "github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/pypi"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

const (
	// provenanceType is the media type PyPI's Integrity API serves a
	// provenance document as (PEP 740).
	provenanceType = "application/vnd.pypi.integrity.v1+json"
	// provenanceLimit bounds a provenance document (ruling R18). PyPI's are
	// some kilobytes for each publisher's bundle.
	provenanceLimit = 16 << 20
	// provenanceAPIVersion is the first version of the simple API whose
	// pages may name a file's provenance (PEP 740).
	provenanceAPIVersion = "1.3"
)

// provenanceTarget is the upstream URL of a file's provenance document,
// read from its index entry's link raw, or "" for none. PEP 740 makes the
// link a fully qualified URL, so a relative one names nothing, and a link
// that remoteLink refuses is treated as absent rather than as an error: it
// is optional, and a page that failed over it would stop installs that
// never read it.
func provenanceTarget(base, raw string) string {
	u, err := url.Parse(raw)
	if err != nil || !u.IsAbs() {
		return ""
	}
	target, _, err := remoteLink(base, raw)
	if err != nil {
		return ""
	}
	return target
}

// jsonProvenance is provenanceTarget for the value of a JSON file's
// provenance key, which may be null, absent or, from a faulty upstream, no
// string.
func jsonProvenance(base string, raw json.RawMessage) string {
	var link string
	if json.Unmarshal(raw, &link) != nil {
		return ""
	}
	return provenanceTarget(base, link)
}

// advertiseProvenance gives each file whose upstream names a provenance
// document its link below repoURL, the request's repository's own URL. The
// link is absolute in every form, because PEP 740 asks for that, while a
// virtual repository's file links stay relative.
func advertiseProvenance(files []remoteFile, repoURL string) {
	for i, f := range files {
		if f.provenance != "" {
			files[i].provenanceLink = repoURL + "/integrity/" + escapePath(f.path) + "/provenance"
		}
	}
}

// provenanceVersion is the simple API version a page of files declares
// because one of them carries a provenance link: the upstream's, or 1.3
// when that is lower or not declared. It is "" for a page without a link,
// which keeps the version it always declared.
func provenanceVersion(files []remoteFile, upstream string) string {
	for _, f := range files {
		if f.provenanceLink == "" {
			continue
		}
		_, minor, _ := strings.Cut(upstream, ".")
		// validSimpleAPIVersion admits only digits, so the one error for a
		// declared version is a minor too large for an int, which is higher.
		if n, err := strconv.Atoi(minor); upstream == "" || err == nil && n < 3 {
			return provenanceAPIVersion
		}
		return upstream
	}
	return ""
}

// provenanceFile is the distribution a provenance request names.
type provenanceFile struct{ project, name, path string }

// provenanceRequest reads integrity/<project>/<version>/<file>/provenance,
// the path of PyPI's Integrity API below the repository's URL. The version
// may be written in any form PEP 440 holds equal to the file name's, as
// PyPI's own URLs use the normal form. A path that names no distribution
// this way is not a provenance request.
func provenanceRequest(p pkgroute.Path) (provenanceFile, bool) {
	if len(p.Segments) != 5 || p.Folder || p.Segments[0] != "integrity" ||
		p.Segments[4] != "provenance" || !pypifmt.ValidName(p.Segments[1]) ||
		!pypifmt.IsDistribution(p.Segments[3]) || strings.Contains(p.Segments[3], "/") {
		return provenanceFile{}, false
	}
	project, name := pypifmt.Normalize(p.Segments[1]), p.Segments[3]
	version, err := fileVersion(project, name)
	if err != nil ||
		pypifmt.NormalizeVersion(version) != pypifmt.NormalizeVersion(p.Segments[2]) {
		return provenanceFile{}, false
	}
	return provenanceFile{project, name, pypifmt.CanonicalPath(project, version, name)}, true
}

// provenance answers the provenance document of f. Read is asked at the
// file, and the file's download policy applies, so a caller who may not
// have the file gets the answer the file itself gives. The document is
// relayed and never judged: the client verifies it against Sigstore's keys.
//
// A local or federated repository keeps no attestations until P28, so every
// file there answers 404, PyPI's answer for a file without provenance [I].
func (h handler) provenance(w http.ResponseWriter, r *http.Request, f provenanceFile) {
	class := pkgroute.RequestFrom(r).Repo.Class
	if class == repo.Virtual {
		h.virtualProvenance(w, r, f)
		return
	}
	if !h.k.Require(w, r, f.path, api.ActionRead) {
		return
	}
	if class != repo.Remote {
		if h.allowed(w, r, f.path) {
			h.k.Error(w, r, notFound(r))
		}
		return
	}
	file, ok, err := h.provenanceEntry(r, f)
	switch {
	case err != nil:
		h.k.Error(w, r, err)
	case !ok:
		h.k.Error(w, r, notFound(r))
	default:
		h.serveProvenance(w, r, r, file)
	}
}

// provenanceEntry finds f in the remote's page of its project; ok is false
// when the page lists no such file.
func (h handler) provenanceEntry(r *http.Request, f provenanceFile) (remoteFile, bool, error) {
	index, _, err := h.upstreamIndex(r, f.project, f.path)
	if err != nil {
		return remoteFile{}, false, err
	}
	for _, file := range index.files {
		if file.path == f.path {
			return file, true, nil
		}
	}
	return remoteFile{}, false, nil
}

// serveProvenance answers r with the document f's upstream names, read as
// member, the request of the repository that holds f: r itself unless r is
// a virtual repository's.
func (h handler) serveProvenance(w http.ResponseWriter, r, member *http.Request, f remoteFile) {
	if f.provenance == "" {
		h.k.Error(w, r, notFound(r))
		return
	}
	result, err := h.k.Read(member, provenanceResource(member, f))
	if err != nil {
		if provenanceMissing(err) {
			err = notFound(r)
		}
		h.k.Error(w, r, err)
		return
	}
	if result.Stream != nil {
		// Under PyPI's own label, though an upstream may send
		// application/json.
		result.Stream.MediaType = provenanceType
	}
	fenceRemote(&result, []string{f.path})
	h.k.ServeResult(w, member, result)
}

// provenanceResource is the read of f's provenance document, cached beside
// f. Its URL is the one the upstream's page names, which may be on another
// host than the remote's: the credentials stay on the remote's own origin.
func provenanceResource(r *http.Request, f remoteFile) source.Resource {
	resource := pkgroute.Resource(r, f.path+".provenance", "")
	resource.Kind = source.ResourceKindMetadata
	resource.Method = http.MethodGet
	resource.Query = ""
	resource.ExternalURL = f.provenance
	resource.NoCrossOriginAuth = true
	resource.Accept = provenanceType
	resource.ExpectedContentTypes = []string{provenanceType, "application/json"}
	resource.Variant = "pypi-provenance-v1"
	resource.Validate = validateProvenance
	resource.PermissionFolder = true
	resource.PermissionPath, _, _ = strings.Cut(f.path, "/")
	resource.PolicyPath = filePolicyPath(f)
	if resource.PolicyPath == "" {
		resource.PolicyPath = f.path
	}
	return resource
}

// provenanceMissing reports whether err is the upstream's 404 for a
// document its page names. The download policy's refusal is a 404 too, and
// keeps its own message.
func provenanceMissing(err error) bool {
	var answer *apierror.Error
	return errors.As(err, &answer) && answer.Status == http.StatusNotFound &&
		!pkgroute.IsRefusal(err)
}

// validateProvenance admits to the cache a JSON object with an
// attestation_bundles array, which PEP 740 requires of a provenance
// document. An error page sent with status 200 would otherwise be kept and
// served as the file's provenance. The bundles are the client's to read.
func validateProvenance(_ context.Context, r io.ReadSeeker, size int64) error {
	if size > provenanceLimit {
		return remoteError()
	}
	b, err := io.ReadAll(io.LimitReader(r, provenanceLimit+1))
	if err != nil || len(b) > provenanceLimit {
		return remoteError()
	}
	var doc struct {
		Bundles []json.RawMessage `json:"attestation_bundles"`
	}
	if json.Unmarshal(b, &doc) != nil || doc.Bundles == nil {
		return remoteError()
	}
	return nil
}

// virtualProvenance answers with the document of the first member that has
// the file, walking the members as virtualDownload does. Two members may
// hold different content under one file name, so only the member that
// supplies the file can supply its document: once it is found, a member
// without provenance answers 404 and one whose upstream fails answers that
// failure, and no later member is asked.
func (h handler) virtualProvenance(w http.ResponseWriter, r *http.Request, f provenanceFile) {
	members, err := h.k.DownloadMembers(r, f.path)
	if err != nil {
		h.k.Error(w, r, err)
		return
	}
	for _, mr := range members {
		file, found, err := h.memberProvenance(mr, f)
		if pypiPassedOver(err) {
			h.k.WarnPassedOver(mr, err)
			continue
		}
		if err != nil {
			h.k.Error(w, r, err)
			return
		}
		if found {
			h.serveProvenance(w, r, mr, file)
			return
		}
	}
	h.k.Error(w, r, notFound(r))
}

// memberProvenance reports whether the member r names supplies f to this
// caller, and, for a remote, f's entry there. A stored file's entry is
// empty, as it has no provenance.
func (h handler) memberProvenance(r *http.Request, f provenanceFile) (remoteFile, bool, error) {
	c := pkgroute.RequestFrom(r).Repo
	if c.Class != repo.Remote {
		found, err := h.storesFile(r, f)
		return remoteFile{}, found, err
	}
	if !h.k.Can(r, f.path, api.ActionRead) {
		return remoteFile{}, false, nil
	}
	file, found, err := h.provenanceEntry(r, f)
	if err != nil || !found {
		return remoteFile{}, false, err
	}
	// The remote's own policy refuses the file's download, which then comes
	// from a later member. Its document must come from there too.
	if generic.CheckDownload(c, provenanceResource(r, file).PolicyPath, false) != nil {
		return remoteFile{}, false, nil
	}
	return file, true, nil
}

// storesFile reports whether a local or federated member supplies f: at the
// path a download asks for, or under f's name anywhere in the package
// index, which the merged page lists the file from.
func (h handler) storesFile(r *http.Request, f provenanceFile) (bool, error) {
	if h.k.Can(r, f.path, api.ActionRead) {
		found, err := h.k.ResolveDownloadItem(r, f.path)
		if err == nil && !found.Item.Folder {
			return true, nil
		}
		if err != nil && !errors.Is(err, kernel.ErrNotFound) {
			return false, err //nolint:wrapcheck // the kit names the protocol
		}
	}
	p, _, err := load(r.Context(), h.k.DB(), pkgroute.RequestFrom(r).Repo.Key, f.project, h.reads(r))
	if err != nil {
		return false, err
	}
	for _, rel := range p.releases {
		for _, file := range rel.files {
			if file.Name == f.name && h.k.CheckDownload(r, file.Path) == nil {
				return true, nil
			}
		}
	}
	return false, nil
}
