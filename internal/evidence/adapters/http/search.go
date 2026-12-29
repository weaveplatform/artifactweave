package evidencehttp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	evidenceapi "github.com/weaveplatform/artifactweave/internal/evidence/api"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/service"
	evidencegen "github.com/weaveplatform/artifactweave/internal/platform/gen/evidence"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

const searchPath = "/evidence/api/v1/evidence-search"

// KeepsSearchQuery reports whether r is a search, whose raw query the
// router keeps (httpkit.RawSearchQuery) so the next link repeats every
// parameter the client sent.
func KeepsSearchQuery(r *http.Request) bool {
	return r.Method == http.MethodGet && r.URL.Path == searchPath
}

// included is a read's include parameter: the members of the signed
// document to return with each record.
type included struct{ predicates, signatures bool }

// parseInclude reads the comma-separated include parameter. A value that
// is neither member is refused [I], not ignored: a client that asked for
// something else would otherwise take its absence for an empty document.
func parseInclude(v string) (included, error) {
	var inc included
	for _, member := range list(v) {
		switch member {
		case "predicates":
			inc.predicates = true
		case "signatures":
			inc.signatures = true
		default:
			return included{}, httpkit.BadRequestf("include takes predicates and signatures")
		}
	}
	return inc, nil
}

// views is found as the API returns it, with the members inc asks for
// read from the signed files. A record whose file is gone is returned
// without them.
func (a EvidenceAPI) views(
	ctx context.Context, found []evidenceapi.Evidence, inc included,
) ([]evidencegen.EvidenceView, error) {
	var docs map[string]evidenceapi.Document
	if inc.predicates || inc.signatures {
		var err error
		if docs, err = a.Service.Documents(ctx, found); err != nil {
			return nil, err //nolint:wrapcheck // the service names the read
		}
	}
	out := make([]evidencegen.EvidenceView, 0, len(found))
	for _, e := range found {
		v := view(e)
		if doc, ok := docs[e.ID]; ok {
			if err := include(&v, doc, inc); err != nil {
				return nil, fmt.Errorf("evidence %s: %w", e.ID, err)
			}
		}
		out = append(out, v)
	}
	return out, nil
}

// include adds doc's members to v. The predicate's numbers are kept as
// written: decoded into float64 a large integer would come back changed.
func include(v *evidencegen.EvidenceView, doc evidenceapi.Document, inc included) error {
	if inc.predicates {
		dec := json.NewDecoder(bytes.NewReader(doc.Predicate))
		dec.UseNumber()
		var predicate map[string]any
		if err := dec.Decode(&predicate); err != nil {
			return fmt.Errorf("stored predicate: %w", err)
		}
		v.Predicate = &predicate
	}
	if inc.signatures {
		sigs := make([]evidencegen.Signature, 0, len(doc.Signatures))
		for _, s := range doc.Signatures {
			sigs = append(sigs, evidencegen.Signature{Keyid: &s.KeyID, Sig: &s.Sig})
		}
		v.Signatures = &sigs
	}
	return nil
}

// unnamed is found with each subject's name and version emptied: 7.x
// fills them when a record is read by id and leaves them empty in a list
// (research 46, "Storage and generated evidence").
func unnamed(found []evidenceapi.Evidence) []evidenceapi.Evidence {
	out := make([]evidenceapi.Evidence, len(found))
	for i, e := range found {
		e.Subject.Name, e.Subject.Version = "", ""
		out[i] = e
	}
	return out
}

// SearchEvidence answers GET evidence-search: one page of a repository's
// evidence. The next page, while there is one, is named by a Link header
// (decision 0043), which 7.x does not send.
func (a EvidenceAPI) SearchEvidence(
	ctx context.Context, req evidencegen.SearchEvidenceRequestObject,
) (evidencegen.SearchEvidenceResponseObject, error) {
	if a.Service == nil {
		return nil, apierror.ErrNotImplemented
	}
	p := req.Params
	inc, err := parseInclude(httpkit.Deref(p.Include))
	if err != nil {
		return nil, err
	}
	q := service.SearchQuery{
		Repository: httpkit.Deref(p.RepositoryKey), Name: httpkit.Deref(p.Name),
		SHA256:         strings.ToLower(httpkit.Deref(p.Sha256)),
		IncludeRevoked: httpkit.Deref(p.IncludeRevoked),
		Limit:          httpkit.Deref(p.Limit), Offset: httpkit.Deref(p.Offset),
	}
	if p.Path != nil {
		// path is the subject's folder; empty and "." are the root [I].
		folder := strings.Trim(*p.Path, "/")
		if folder == "." {
			folder = ""
		}
		q.Folder = &folder
	}
	found, more, err := a.Service.Search(ctx, q)
	if err != nil {
		return nil, err //nolint:wrapcheck // the service's error carries its status
	}
	views, err := a.views(ctx, unnamed(found), inc)
	if err != nil {
		return nil, err
	}
	out := evidencegen.SearchEvidence200JSONResponse{Body: evidencegen.EvidenceListResponse{Evidence: &views}}
	if more {
		out.Headers.Link = httpkit.PtrTo(httpkit.NextLink(
			searchPath, httpkit.RawSearchQuery(ctx), "offset", strconv.Itoa(q.Offset+len(found))))
	}
	return out, nil
}

// GetEvidenceById answers GET evidence-by-id/{id}: one record, with its
// subject's name and version.
func (a EvidenceAPI) GetEvidenceById( //nolint:revive,staticcheck // the generated interface's name
	ctx context.Context, req evidencegen.GetEvidenceByIdRequestObject,
) (evidencegen.GetEvidenceByIdResponseObject, error) {
	if a.Service == nil {
		return nil, apierror.ErrNotImplemented
	}
	inc, err := parseInclude(httpkit.Deref(req.Params.Include))
	if err != nil {
		return nil, err
	}
	e, err := a.Service.ByID(ctx, req.Id, httpkit.Deref(req.Params.IncludeRevoked))
	if err != nil {
		return nil, err //nolint:wrapcheck // the service's error carries its status
	}
	views, err := a.views(ctx, []evidenceapi.Evidence{e}, inc)
	if err != nil {
		return nil, err
	}
	return evidencegen.GetEvidenceById200JSONResponse(views[0]), nil
}
