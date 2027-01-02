package pkgroute

import (
	"errors"
	"net/http"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote/source"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

// fillRefusal is SourceError's answer to a *source.CacheFillDenied: the 404
// of a file the remote does not have, which every lookup that goes on
// after a miss reads (a virtual repository's walk, a merged listing, a
// discovery document's default), still carrying the refusal for FillAnswer.
// It is not kernel.ErrNotFound, as SourceError's other misses are not, so
// it has no Unwrap to the refusal, which is.
type fillRefusal struct {
	answer *apierror.Error
	denied *source.CacheFillDenied
}

func (e *fillRefusal) Error() string { return e.denied.Error() }

func (e *fillRefusal) Unwrap() error { return e.answer }

// As finds the refusal behind the 404.
func (e *fillRefusal) As(target any) bool {
	denied, ok := target.(**source.CacheFillDenied)
	if ok {
		*denied = e.denied
	}
	return ok
}

func refusedFill(denied *source.CacheFillDenied) error {
	return &fillRefusal{
		answer: apierror.New(http.StatusNotFound, http.StatusText(http.StatusNotFound)),
		denied: denied,
	}
}

// IsFillRefusal reports whether err is the refusal to fill a remote's cache
// for a caller without the right (source.CacheFillDenied), for a lookup
// that must not take it for a file the upstream lacks.
func IsFillRefusal(err error) bool { return errors.As(err, new(*source.CacheFillDenied)) }

// FillAnswer is the answer to r when err is the refusal to fill the cache
// of the remote repository r names, and err otherwise: 403 "Rejected
// artifact download request: " with the missing right, as captured on JFrog
// 7.184.0 for a package file, a Docker manifest and an index, and 401 for an
// anonymous caller, so that the client sends credentials, as the item route
// answers one. Error applies it, so only a handler that writes its own
// envelope calls it.
//
// A virtual repository passes over a member that refuses the fill, so its
// own request keeps the miss, which names no member.
func FillAnswer(r *http.Request, err error) error {
	if q := RequestFrom(r); q.Repo.Class == repo.Virtual || q.virtual != nil {
		return err
	}
	p, ok := kernel.FromContext(r.Context())
	return DirectFillAnswer(err, !ok || p.Anonymous || p.Name == "")
}

// DirectFillAnswer is FillAnswer for a route that no protocol binds, whose
// caller knows that the request names the remote itself.
func DirectFillAnswer(err error, anonymous bool) error {
	var denied *source.CacheFillDenied
	if !errors.As(err, &denied) {
		return err
	}
	if anonymous {
		return apierror.New(http.StatusUnauthorized, http.StatusText(http.StatusUnauthorized))
	}
	return apierror.New(http.StatusForbidden, "Rejected artifact download request: "+denied.Message())
}

// FillRefusedAt is err with a refused cache fill restated for path, for a
// download that first reads an index to find its file: JFrog 7.184.0 names
// the file the client asked for, and the caller would otherwise be told of
// a document it never requested. Any other err is returned as it is.
func FillRefusedAt(err error, path string) error {
	var denied *source.CacheFillDenied
	if !errors.As(err, &denied) {
		return err
	}
	return refusedFill(&source.CacheFillDenied{User: denied.User, Repo: denied.Repo, Path: path})
}

// FillMissed is err with a refused cache fill answered as the plain 404 of
// a document the remote does not have, for those JFrog 7.184.0 answers so:
// the npm package document, the PyPI project page, NuGet's v3 service index
// and registration, and Conda's repodata.json. Any other err is returned as
// it is.
func FillMissed(err error) error {
	if !IsFillRefusal(err) {
		return err
	}
	return apierror.New(http.StatusNotFound, http.StatusText(http.StatusNotFound))
}
