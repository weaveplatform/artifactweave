package npmhttp

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/http/pkgroute"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/pkgindex"
	npmfmt "github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/npm"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// attestationsPath is the route a version's attestations are read at, before
// <name>@<version>. It is npm's own registry's; npm takes the path from
// dist.attestations.url and joins it to the registry it installs from.
var attestationsPath = []string{"-", "npm", "v1", "attestations"}

// isAttestations reports whether p is under the attestations route, whatever
// follows it.
func isAttestations(p pkgroute.Path) bool {
	n := len(attestationsPath)
	return len(p.Segments) >= n && slices.Equal(p.Segments[:n], attestationsPath)
}

// attestationsOf reads the package and version p names on the attestations
// route; ok is false for one that names none. A scoped name's slash may
// arrive encoded or not, and its version starts at the last "@", since the
// first is the scope's.
func attestationsOf(p pkgroute.Path) (name, version string, ok bool) {
	if !isAttestations(p) || p.Folder || len(p.Props) > 0 {
		return "", "", false
	}
	spec := strings.Join(p.Segments[len(attestationsPath):], "/")
	at := strings.LastIndexByte(spec, '@')
	if at < 0 {
		return "", "", false
	}
	name, version = spec[:at], spec[at+1:]
	_, valid := npmfmt.CleanVersion(version)
	return name, version, valid && npmfmt.ValidName(name)
}

// attestationsRoute is the path, below a registry, of the attestations of
// name at version, escaped as npm's registry writes it in a packument, with
// a scope's @ kept and its slash encoded in lower case.
func attestationsRoute(name, version string) string {
	escaped := strings.Replace(url.PathEscape(name), "%2F", "%2f", 1)
	return strings.Join(attestationsPath, "/") + "/" + escaped + "@" + url.PathEscape(version)
}

// rewriteAttestations makes dist.attestations.url name the attestations
// route under base, as dist.tarball names the tarball's, and keeps every
// other field. The upstream's own URL would send a client past this
// repository and its permissions. An attestations field that is no object
// with a string url is the upstream's to explain, and stays as it is.
func rewriteAttestations(dist remoteDocument, base, name, version string) {
	var fields remoteDocument
	var target *string
	if json.Unmarshal(dist["attestations"], &fields) != nil ||
		json.Unmarshal(fields["url"], &target) != nil || target == nil {
		return
	}
	fields["url"] = jsonString(base + "/" + attestationsRoute(name, version))
	dist["attestations"] = encode(fields)
}

// distAttestations is dist.attestations as npm's registry gives it.
type distAttestations struct {
	URL        string                     `json:"url"`
	Provenance distAttestationsProvenance `json:"provenance"`
}

type distAttestationsProvenance struct {
	PredicateType string `json:"predicateType"` //nolint:tagliatelle // npm's registry name
}

// attestationsFor is v's dist.attestations under base, nil when the index
// records no bundle for it.
func (p pkg) attestationsFor(v version, base string) *distAttestations {
	if v.meta.Dist.Attestation == "" {
		return nil
	}
	return &distAttestations{
		URL:        base + "/" + attestationsRoute(p.name, v.number),
		Provenance: distAttestationsProvenance{PredicateType: v.meta.Dist.Attestation},
	}
}

// attestationsDocument is the answer npm reads: each attestation's bundle
// with the predicate type of its statement.
type attestationsDocument struct {
	Attestations []attestation `json:"attestations"`
}

type attestation struct {
	PredicateType string          `json:"predicateType"` //nolint:tagliatelle // npm's registry name
	Bundle        json.RawMessage `json:"bundle"`
}

// attestations answers a local or federated repository's version with the
// bundle npm publish stored beside its tarball. Read is asked at the
// tarball's path and the download policy applies there, as for the tarball,
// so a refusal says nothing about whether a bundle exists. [I] 7.x stores
// the bundle too, but answers that the repository does not support npm
// attestations (research 46; deviation listed on #216).
func (h handler) attestations(w http.ResponseWriter, r *http.Request, name, version string) {
	path := npmfmt.CanonicalPath(name, version)
	if !h.k.Require(w, r, path, api.ActionRead) {
		return
	}
	found, err := h.k.DownloadItem(r, path)
	if err != nil {
		if !pkgroute.IsRefusal(err) && errors.Is(err, kernel.ErrNotFound) {
			err = notFound(r)
		}
		h.k.Error(w, r, err)
		return
	}
	h.storedAttestations(w, r, found.Item, name)
}

// storedAttestations answers with the bundle the index records for the
// tarball it, a version of name. The index alone decides that there is one:
// it records none for a bundle left beside an overwritten tarball, which a
// packument then does not advertise either.
func (h handler) storedAttestations(
	w http.ResponseWriter, r *http.Request, it model.Item, name string,
) {
	a, err := h.storedAttestation(r, it, name)
	switch {
	case err != nil:
		h.k.Error(w, r, err)
	case a == nil:
		h.k.Error(w, r, notFound(r))
	default:
		writeJSON(w, http.StatusOK, jsonType, attestationsDocument{Attestations: []attestation{
			{PredicateType: a.PredicateType, Bundle: a.Bundle},
		}})
	}
}

func (h handler) storedAttestation(
	r *http.Request, it model.Item, name string,
) (*npmfmt.Attestation, error) {
	ctx := r.Context()
	st := h.k.DB()
	pv, ok, err := pkgindex.VersionOf(ctx, st, it.ID)
	if err != nil || !ok {
		return nil, err //nolint:wrapcheck // pkgindex wraps its own
	}
	m, err := npmfmt.DecodeMetadata(pv.Metadata)
	if err != nil {
		return nil, fmt.Errorf("npm: %s@%s: %w", name, pv.Version, err)
	}
	if m.Dist.Attestation == "" {
		return nil, nil //nolint:nilnil // no attestation is no failure
	}
	return npmfmt.StoredAttestation( //nolint:wrapcheck // the format wraps its own
		ctx, st, h.k.Blobs(), it, name, pv.Version)
}
