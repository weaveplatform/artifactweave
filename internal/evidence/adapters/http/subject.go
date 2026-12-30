package evidencehttp

import (
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	evidenceapi "github.com/weaveplatform/artifactweave/internal/evidence/api"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/service"
	evidencegen "github.com/weaveplatform/artifactweave/internal/platform/gen/evidence"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/middleware"
)

const (
	subjectPrefix = "/evidence/api/v1/subject/"
	// selectorPrefix is what a revocation's selector follows.
	selectorPrefix = "/evidence/api/v1/evidence/"
	// maxBody is the largest create request, FileSizeLimitMB in bytes.
	maxBody = FileSizeLimitMB << 20
)

// RegisterRoutes mounts the operations whose path parameter spans
// segments, which the generated server cannot route (decision 0002), at
// the {param} and the wildcard form of each.
//
// A create is bounded by FileSizeLimitMB here, not by the management
// limit: an evidence document may be larger than a management request.
func (a EvidenceAPI) RegisterRoutes(r chi.Router) {
	for _, p := range httpkit.ChiPatterns(subjectPrefix + "{subjectRepoPath}") {
		r.Get(p, a.GetEvidenceBySubject)
		r.With(middleware.BodyLimit(maxBody)).Post(p, a.DeployEvidence)
	}
	for _, p := range httpkit.ChiPatterns(selectorPrefix + "{selector}") {
		r.Delete(p, a.DeleteEvidence)
	}
}

// served reports whether the module has the evidence files these
// operations need, and answers 501 when it has not: a server built
// without a blob store, which no deployment is, stores no file.
func (a EvidenceAPI) served(w http.ResponseWriter, r *http.Request) bool {
	if a.Service == nil {
		httpkit.WriteErr(w, r, apierror.ErrNotImplemented)
		return false
	}
	return true
}

// repoPath splits what follows prefix in the request's path into a
// repository key and a path. It reads the decoded path, so the escaped
// spelling, which routes to the {param} pattern, and the plain one, which
// routes to the wildcard, name the same file.
func repoPath(r *http.Request, prefix string) (key, p string, err error) {
	key, p, _ = strings.Cut(strings.TrimPrefix(r.URL.Path, prefix), "/")
	if key == "" || strings.Trim(p, "/") == "" {
		return "", "", httpkit.BadRequestf("the path is not a repository key and a path")
	}
	return key, p, nil
}

// selector splits what follows selectorPrefix in the request's path: the
// first segment is the repository key, the last the evidence file's name
// and what lies between the subject's path. Fewer than three segments
// name no evidence [I]. Like repoPath it reads the decoded path.
func selector(r *http.Request) (key, subject, name string, err error) {
	key, rest, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, selectorPrefix), "/")
	if i := strings.LastIndex(rest, "/"); i >= 0 {
		subject, name = strings.Trim(rest[:i], "/"), rest[i+1:]
	}
	if key == "" || subject == "" || name == "" {
		return "", "", "", httpkit.BadRequestf("the selector is not a repository key, a subject path and an evidence file name")
	}
	return key, subject, name, nil
}

// boolQuery reads a query parameter that is a boolean, false when absent.
func boolQuery(q url.Values, name string) (bool, error) {
	if !q.Has(name) {
		return false, nil
	}
	v, err := strconv.ParseBool(q.Get(name))
	if err != nil {
		return false, httpkit.BadRequestf("%s is not a boolean", name)
	}
	return v, nil
}

// list splits a comma-separated query parameter, dropping empty entries.
func list(v string) []string {
	var out []string
	for _, part := range strings.Split(v, ",") {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}

// DeployEvidence answers POST subject/{subjectRepoPath}: the body is
// stored as evidence about the file the path names.
func (a EvidenceAPI) DeployEvidence(w http.ResponseWriter, r *http.Request) {
	if !a.served(w, r) {
		return
	}
	key, p, err := repoPath(r, subjectPrefix)
	if err != nil {
		httpkit.WriteErr(w, r, err)
		return
	}
	// BodyLimit refused a declared length above the limit and capped the
	// reader, so an undeclared body stops here.
	body, err := io.ReadAll(r.Body)
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			err = middleware.BodyTooLarge(maxBody)
		}
		httpkit.WriteErr(w, r, err)
		return
	}
	e, err := a.Service.Create(r.Context(), service.CreateRequest{
		Repository: key, Path: p, ProviderID: r.URL.Query().Get("providerId"), Body: body,
	})
	if err != nil {
		httpkit.WriteErr(w, r, err)
		return
	}
	httpkit.WriteJSON(w, http.StatusCreated, view(e))
}

// DeleteEvidence answers DELETE evidence/{selector}: the evidence the
// selector names is revoked, and 204 is the answer whether it was active,
// already revoked or never there.
func (a EvidenceAPI) DeleteEvidence(w http.ResponseWriter, r *http.Request) {
	if !a.served(w, r) {
		return
	}
	key, subject, name, err := selector(r)
	if err == nil {
		err = a.Service.Revoke(r.Context(), key, subject, name)
	}
	if err != nil {
		if errors.Is(err, service.ErrNotPropagated) {
			// The 503 is a typed answer, which WriteErr does not log: the
			// store's failure behind it would reach no log.
			httpkit.NoteCause(r.Context(), err)
		}
		httpkit.WriteErr(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// GetEvidenceBySubject answers GET subject/{subjectRepoPath}: the evidence
// of the file the path names, newest first.
func (a EvidenceAPI) GetEvidenceBySubject(w http.ResponseWriter, r *http.Request) {
	if !a.served(w, r) {
		return
	}
	key, p, err := repoPath(r, subjectPrefix)
	if err != nil {
		httpkit.WriteErr(w, r, err)
		return
	}
	q := r.URL.Query()
	revoked, err := boolQuery(q, "include_revoked")
	if err != nil {
		httpkit.WriteErr(w, r, err)
		return
	}
	inc, err := parseInclude(q.Get("include"))
	if err != nil {
		httpkit.WriteErr(w, r, err)
		return
	}
	found, err := a.Service.BySubject(r.Context(), key, p, service.SubjectQuery{
		PredicateCategories: list(q.Get("predicate_categories")), IncludeRevoked: revoked,
	})
	if err != nil {
		httpkit.WriteErr(w, r, err)
		return
	}
	views, err := a.views(r.Context(), unnamed(found), inc)
	if err != nil {
		httpkit.WriteErr(w, r, err)
		return
	}
	httpkit.WriteJSON(w, http.StatusOK, evidencegen.EvidenceListResponse{Evidence: &views})
}

// view is e as the API returns it. verified is derived from the verdict,
// which is the only place it is decided. subject's name and version are
// e's: empty in a create's answer, as 7.x's are, emptied by unnamed for a
// list, and filled by the reader for a read by id. The three revocation
// members are written for revoked evidence alone, which a read returns
// only when asked.
func view(e evidenceapi.Evidence) evidencegen.EvidenceView {
	attachments := make([]evidencegen.AttachmentView, 0, len(e.Attachments))
	for _, a := range e.Attachments {
		download := e.Subject.Repository + "/" + a.Path
		attachments = append(attachments, evidencegen.AttachmentView{
			Name: &a.Name, Sha256: &a.SHA256, Type: &a.Type, DownloadPath: &download,
		})
	}
	uri := e.Subject.Repository + "/" + e.Path
	verified := e.Verdict.Verified()
	created := e.CreatedAt.UTC()
	var (
		revoked   *bool
		revokedAt *time.Time
		revokedBy *string
	)
	if !e.RevokedAt.IsZero() {
		at := e.RevokedAt.UTC()
		revoked, revokedAt, revokedBy = httpkit.PtrTo(true), &at, &e.RevokedBy
	}
	return evidencegen.EvidenceView{
		Revoked: revoked, RevokedAt: revokedAt, RevokedBy: revokedBy,
		Id: &e.ID, Name: &e.Name, Uri: &uri, Sha256: &e.SHA256,
		Repository: &e.Subject.Repository, Path: &e.Subject.Path,
		Subject:       &evidencegen.SubjectView{Name: &e.Subject.Name, Version: &e.Subject.Version},
		PredicateType: &e.PredicateType, PredicateSlug: &e.PredicateSlug, PredicateCategory: &e.PredicateCategory,
		ProviderId: &e.ProviderID, Stage: &e.Stage, CreatedAt: &created, CreatedBy: &e.CreatedBy,
		Attachments: &attachments,
		SigningKey:  &evidencegen.SigningKeyView{Alias: &e.Verdict.KeyAlias},
		Verified:    &verified,
	}
}
