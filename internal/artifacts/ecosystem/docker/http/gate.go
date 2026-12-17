package dockerhttp

import (
	"errors"
	"net/http"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote/source"
)

// gateDownload runs the download gates (Options.GateDownload) for the
// file at p in c, the repository that holds it, and returns the request to
// serve with. It reports false once it has answered: a worker's refusal is
// 409, as every other STOP is (#2505), with the registry's DENIED code and
// the worker's message, as the registry's other refusals keep its error
// form (decision 0031). 7.x's Docker addon is closed, so the code is [I].
func (g *Registry) gateDownload(w http.ResponseWriter, r *http.Request, c repo.Config, p string) (*http.Request, bool) {
	if g.gate == nil {
		return r, true
	}
	gated, err := g.gate(w, r, c, p)
	if err == nil {
		return gated, true
	}
	var refusal *artapi.GateRefusal
	if errors.As(err, &refusal) {
		Write(w, Errorf(http.StatusConflict, CodeDenied, "%s", refusal.Message))
		return r, false
	}
	g.writeErr(w, r, err)
	return r, false
}

// remoteItemPath is the path in a remote repository of the file a pull
// reads through it: the cached copy's, the stream's, or the path a refused
// pull would name (storagePath).
func remoteItemPath(q Request, result source.Result) string {
	switch {
	case result.Item != nil:
		return result.Item.FullPath()
	case result.Stream != nil && result.Stream.Path != "":
		return result.Stream.Path
	}
	return q.storagePath()
}
