package golanghttp

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/http/pkgroute"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote/source"
	goformat "github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/golang"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

// Options configures the Go module protocol.
type Options struct {
	// RemoteSources reads remote repositories. Without it none is served, as
	// a virtual repository's member or for the checksum database.
	RemoteSources *source.Service
	// Format carries the go keys of the configuration.
	Format goformat.Settings
}

// Protocol is the Go module protocol. Its errors are plain text: the go
// command shows an error's body only when it is (research 26 section 1.1).
func Protocol(o Options) pkgroute.Protocol {
	sources := map[repo.Class]pkgroute.Source{
		repo.Local: pkgroute.Local{}, repo.Federated: pkgroute.Local{},
		repo.Virtual: pkgroute.Virtual{},
	}
	if o.RemoteSources != nil {
		sources[repo.Remote] = pkgroute.Remote{Service: sumDBSource{goformat.GoSource{
			Source: o.RemoteSources, SumDB: o.Format.SumDB,
		}}}
	}
	return pkgroute.Protocol{
		Name:         "go",
		Types:        []repo.PackageType{repo.Go},
		ErrorProfile: apierror.ProfileText,
		Sources:      sources,
		MemberOnly:   []repo.Class{repo.Remote},
		DirectPaths:  []string{goformat.SumDBPrefix},
		Routes: func(r chi.Router, k *pkgroute.Kit) {
			reads := reads{k: k}
			database := sumDB{k: k, config: o.Format.SumDB}
			r.Get("/sumdb/*", database.serve)
			r.Head("/sumdb/*", database.serve)
			r.Get("/*", reads.serve)
			r.Head("/*", reads.serve)
			r.Put("/*", publisher{k: k, database: database}.publish)
			// A path that names no Go operation answers 404 to every
			// method, and only one that does answers 405 to a method no
			// route serves.
			r.MethodNotAllowed(func(w http.ResponseWriter, r *http.Request) {
				if isSumDB(r) {
					database.refuse(w, r)
					return
				}
				if _, err := operation(r); errors.Is(err, goformat.ErrNoOperation) {
					k.Error(w, r, noOperation(r))
					return
				}
				k.Error(w, r, notAllowed(r))
			})
		},
	}
}

// operation reads the GOPROXY operation the request's path names, with the
// format's errors as they are.
func operation(r *http.Request) (goformat.Request, error) {
	p, err := pkgroute.ParsePath(pkgroute.RequestFrom(r).Rest)
	if err != nil {
		return goformat.Request{}, err //nolint:wrapcheck // the kit's 400, answered as it is
	}
	return goformat.ParseRequest(p.String()) //nolint:wrapcheck // read by errors.Is and errors.As
}

// parse is operation with its errors as a read answers them: 404 for a
// path that names no operation or fails its checks, and the kit's 400 for
// a malformed escape.
func parse(r *http.Request) (goformat.Request, error) {
	q, err := operation(r)
	var invalid *goformat.InvalidPathError
	switch {
	case errors.Is(err, goformat.ErrNoOperation):
		return q, noOperation(r)
	case errors.As(err, &invalid):
		return q, apierror.New(http.StatusNotFound, invalid.Message)
	}
	return q, err
}

func noOperation(r *http.Request) error {
	return apierror.New(http.StatusNotFound,
		fmt.Sprintf("%s names no Go module operation.", r.URL.Path))
}
