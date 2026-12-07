package vcshttp

import (
	"net/http"

	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/http/itemkit"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

// gate runs the download gates (HOOK-01) for f, a VCS archive or one file
// of one, before any of it is sent, and returns the request to serve with.
// It reports false once it has answered a worker's refusal, 403 in the
// Artifactory envelope, with f's body closed. A file without a path is not
// gated.
func (s VCSAPI) gate(w http.ResponseWriter, r *http.Request, f vcsServed) (*http.Request, bool) {
	if f.path == "" {
		return r, true
	}
	gated, err := s.GateDownload(w, r, itemkit.DownloadTarget{Repo: f.repo, Path: f.path, Modified: f.modified})
	if err != nil {
		if f.body != nil {
			_ = f.body.Close()
		}
		apierror.Write(w, apierror.ProfileArtifactory, itemkit.GateRefusalError(err))
		return r, false
	}
	return gated, true
}
