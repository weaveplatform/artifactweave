package evidencehttp

import (
	"context"
	"net/http"
	"strings"

	evidenceapi "github.com/weaveplatform/artifactweave/internal/evidence/api"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/service"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
)

// entityPrefix is what an entity's type and id follow.
const entityPrefix = "/evidence/api/v1/entity/"

// entity reads the entity the request addresses: the path's first segment
// is its type and the rest its id, which may span segments. Like repoPath
// it reads the decoded path, so an id's slashes may be escaped or not.
// Whether the address is one the server knows is the service's to decide.
func entity(r *http.Request) service.Entity {
	q := r.URL.Query()
	e := service.Entity{Repository: q.Get("repo"), Project: q.Get("project"), Application: q.Get("application")}
	e.Type, e.ID, _ = strings.Cut(strings.TrimPrefix(r.URL.Path, entityPrefix), "/")
	return e
}

// DeployEvidenceByEntity answers POST entity/{type}/{id}: the body is
// stored as evidence about the entity.
func (a EvidenceAPI) DeployEvidenceByEntity(w http.ResponseWriter, r *http.Request) {
	if !a.served(w, r) {
		return
	}
	a.create(w, r, func(ctx context.Context, req service.CreateRequest) (evidenceapi.Evidence, error) {
		return a.Service.CreateForEntity(ctx, entity(r), req) //nolint:wrapcheck // the refusal carries its status
	})
}

// GetEvidenceByEntity answers GET entity/{type}/{id}: the evidence of the
// entity, newest first.
func (a EvidenceAPI) GetEvidenceByEntity(w http.ResponseWriter, r *http.Request) {
	if !a.served(w, r) {
		return
	}
	a.read(w, r, func(ctx context.Context, q service.SubjectQuery) ([]evidenceapi.Evidence, error) {
		return a.Service.ByEntity(ctx, entity(r), q) //nolint:wrapcheck // the refusal carries its status
	})
}

// DeleteEvidenceByEntity answers DELETE entity/{type}/{id}/{evidenceName}
// as DeleteEvidence does. The last segment is always the name [I].
func (a EvidenceAPI) DeleteEvidenceByEntity(w http.ResponseWriter, r *http.Request) {
	if !a.served(w, r) {
		return
	}
	e := entity(r)
	i := strings.LastIndex(e.ID, "/")
	if i <= 0 || i == len(e.ID)-1 {
		httpkit.WriteErr(w, r, httpkit.BadRequestf("the path is not an entity type, an id and an evidence file name"))
		return
	}
	var name string
	e.ID, name = e.ID[:i], e.ID[i+1:]
	revoked(w, r, a.Service.RevokeForEntity(r.Context(), e, name))
}
