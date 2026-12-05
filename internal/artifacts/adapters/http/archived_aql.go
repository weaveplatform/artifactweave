package artifactshttp

import (
	"context"
	"errors"
	"io"
	"net/http"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/aql"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/search"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
)

func (s ArtifactoryAPI) searchArchivedAQL(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if _, err := kernel.RequireAuthenticated(ctx); err != nil {
		httpkit.WriteErr(w, r, err)
		return
	}
	_, authority, err := s.CurrentAccess(ctx)
	if err != nil {
		httpkit.WriteErr(w, r, err)
		return
	}
	if !authority.Decider.ManagesProject("", accessapi.ProjectManage) {
		httpkit.WriteErr(w, r, kernel.ErrForbidden)
		return
	}
	st, err := s.content()
	if err != nil {
		httpkit.WriteErr(w, r, err)
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, aqlBodyLimit))
	if err != nil {
		httpkit.WriteErr(w, r, httpkit.BadRequestf("reading the query: %v", err))
		return
	}
	timeout := s.aqlTimeout(r)
	dbctx := ctx
	if timeout > 0 {
		var cancel context.CancelFunc
		dbctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	out, err := search.ArchivedAQLSearch(dbctx, st.ArchivedItems(), string(raw), aql.Options{Max: s.cfg.AQL.MaxResults})
	if errors.Is(err, kernel.ErrInvalid) {
		httpkit.WriteErr(w, r, httpkit.BadRequestf("%s", err))
		return
	}
	if err != nil {
		httpkit.WriteErr(w, r, s.aqlFailure(ctx, dbctx.Err(), timeout, "aql archive search", err))
		return
	}
	writeAQL(w, r, out)
}
