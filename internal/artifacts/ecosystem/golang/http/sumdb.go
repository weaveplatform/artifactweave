package golanghttp

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/http/pkgroute"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote/source"
	goformat "github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/golang"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

// sumDB answers the checksum database paths of decision 0035. The go
// command asks each GOPROXY entry for "supported" and moves on after a 404
// alone, so every repository that cannot serve the database, or that the
// caller may not read, answers the 404 of a missing one: any other answer
// would fail the build, and a 401 or 403 would tell which keys are remotes.
// The one exception is a caller who may read the remote and whose cache fill
// is refused (sumDBSource).
type sumDB struct {
	k      *pkgroute.Kit
	config goformat.SumDB
}

// sumDBSource words the refused cache fill of a checksum database path as
// JFrog 7.184.0 answers it: 403, where the other Go reads answer their own
// miss. It does so here because pkgroute.SourceError keeps only the miss.
type sumDBSource struct{ goformat.GoSource }

// Read reads q from the remote repository.
func (s sumDBSource) Read(ctx context.Context, q source.Request) (source.Result, error) {
	result, err := s.GoSource.Read(ctx, q)
	var denied *source.CacheFillDenied
	if !strings.HasPrefix(q.Resource.Path, goformat.SumDBPrefix) || !errors.As(err, &denied) {
		return result, err //nolint:wrapcheck // the source's own error, read by errors.Is
	}
	if p, ok := kernel.FromContext(ctx); !ok || p.Anonymous {
		return result, apierror.New(http.StatusUnauthorized, http.StatusText(http.StatusUnauthorized))
	}
	return result, apierror.New(http.StatusForbidden, "Rejected artifact download request: "+denied.Message())
}

// serve answers GET and HEAD.
func (h sumDB) serve(w http.ResponseWriter, r *http.Request) {
	remote, path, ok := h.open(w, r)
	if !ok {
		return
	}
	if !h.config.Serves(path) {
		h.k.Error(w, r, notServed(r))
		return
	}
	if path == goformat.SumDBSupported {
		w.WriteHeader(http.StatusOK)
		return
	}
	resource, err := h.config.Resource(path, r.Method)
	if err != nil {
		h.k.Error(w, r, fmt.Errorf("go checksum database: %w", err))
		return
	}
	asked := pkgroute.Resource(r, path, "")
	resource.Range, resource.IfRange = asked.Range, asked.IfRange
	resource.IfNoneMatch, resource.IfModifiedSince = asked.IfNoneMatch, asked.IfModifiedSince
	key := pkgroute.RequestFrom(r).Repo.Key
	result, err := h.k.Read(remote, resource)
	if err != nil {
		h.k.Error(w, r, hideDenied(err, key))
		return
	}
	if check := result.Revalidate; check != nil {
		// The source checks the caller's access again just before delivery.
		result.Revalidate = func(ctx context.Context) error {
			return hideDenied(check(ctx), key)
		}
	}
	h.k.ServeResult(w, remote, result)
}

// refuse answers every other method: 405 for a path the proxy serves, and
// what a read answers otherwise.
func (h sumDB) refuse(w http.ResponseWriter, r *http.Request) {
	_, path, ok := h.open(w, r)
	switch {
	case !ok:
	case h.config.Serves(path):
		h.k.Error(w, r, notAllowed(r))
	default:
		h.k.Error(w, r, notServed(r))
	}
}

// open finds the remote repository that answers r and r's decoded path, or
// answers r itself and reports false.
func (h sumDB) open(w http.ResponseWriter, r *http.Request) (*http.Request, string, bool) {
	path, err := url.PathUnescape(pkgroute.RequestFrom(r).Rest)
	if err != nil {
		// No permission target can be read from it, and nothing serves it.
		path = goformat.SumDBRoot
	}
	remote, err := h.remote(r, path)
	if err != nil {
		h.k.Error(w, r, err)
		return nil, "", false
	}
	if remote == nil {
		h.k.Error(w, r, pkgroute.NoRepository(pkgroute.RequestFrom(r).Repo.Key))
		return nil, "", false
	}
	return remote, path, true
}

// remote is the request to the remote repository that answers r's checksum
// database paths, or nil when none does: r itself for a remote, and for a
// virtual its first usable remote in resolution order [I] (#216). That one
// alone answers, since every remote asks the same database, so a second
// one would only repeat a failure.
func (h sumDB) remote(r *http.Request, path string) (*http.Request, error) {
	members := []*http.Request{r}
	if pkgroute.RequestFrom(r).Repo.Class == repo.Virtual {
		var err error
		// An empty path checks blackout alone: an include pattern written
		// for module paths must not refuse the database.
		if members, err = h.k.MergeMembers(r, ""); err != nil {
			return nil, fmt.Errorf("go checksum database: %w", err)
		}
	}
	for _, m := range members {
		if h.usable(m, path) {
			return m, nil
		}
	}
	return nil, nil //nolint:nilnil // no usable remote is an answer, not a fault
}

// usable reports whether r's repository is a remote that can reach the
// database and whose caller may read path. A project-scoped remote reaches
// only its shared repository (projectOptions).
func (h sumDB) usable(r *http.Request, path string) bool {
	c := pkgroute.RequestFrom(r).Repo
	return c.Class == repo.Remote && !c.ProjectScoped() &&
		h.k.CheckBlackedOut(r, path) == nil && h.k.Can(r, path, api.ActionRead)
}

// hideDenied turns a refusal of the caller into the answer of a missing
// repository. The database's own 401 or 403 is not one, and stays.
func hideDenied(err error, key string) error {
	if errors.Is(err, source.ErrDenied) || errors.Is(err, kernel.ErrForbidden) ||
		errors.Is(err, kernel.ErrUnauthenticated) {
		return pkgroute.NoRepository(key) //nolint:wrapcheck // the kit's 404, answered as it is
	}
	return err
}

func isSumDB(r *http.Request) bool {
	return strings.HasPrefix(pkgroute.RequestFrom(r).Rest, goformat.SumDBPrefix)
}

func notServed(r *http.Request) error {
	return apierror.New(http.StatusNotFound, "artifactweave does not serve "+r.URL.Path+".")
}

func notAllowed(r *http.Request) error {
	return apierror.New(http.StatusMethodNotAllowed,
		fmt.Sprintf("Method %s is not allowed on %s.", r.Method, r.URL.Path))
}
