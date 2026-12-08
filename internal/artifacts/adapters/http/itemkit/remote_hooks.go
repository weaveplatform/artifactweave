package itemkit

import (
	"net/http"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/baseurl"
)

// TrackRemoteReads is the router's middleware for the remote Workers
// (HOOK-10). A remote repository's policy runs them deep below the route
// that read it, where no request is in sight, so for a GET or HEAD it
// hands the policy the request's headers, method, path, peer and base URL
// (artapi.WithGateClient), which the workers' payloads describe, and a
// warning carrier, whose messages it writes as X-JFrog-Worker-Warning when
// the handler starts its answer. It does so only while an enabled worker
// of a remote action exists: otherwise the request passes on untouched,
// with no context value and no allocation. Without the hooks it returns
// next itself.
func (s *Kit) TrackRemoteReads(next http.Handler) http.Handler {
	if s.Remote == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead || !s.wantsRemote() {
			next.ServeHTTP(w, r)
			return
		}
		ctx := artapi.WithGateClient(artapi.WithGateWarnings(r.Context()), r, baseurl.From(r.Context())+"/artifactory")
		r = r.WithContext(ctx)
		next.ServeHTTP(&warningWriter{ResponseWriter: w, r: r}, r)
	})
}

// wantsRemote reports whether any enabled worker of a remote action
// exists: at most seven map lookups, one per action (HOOK-10, HOOK-11).
func (s *Kit) wantsRemote() bool {
	for _, action := range remoteActions {
		if s.Remote.Wants(action, "", "") {
			return true
		}
	}
	return false
}

// remoteActions are the actions a remote read can run.
var remoteActions = [...]string{
	artapi.ActionAltRemotePath, artapi.ActionBeforeRemoteInfo, artapi.ActionBeforeRemoteDownload,
	artapi.ActionAltAllResponses, artapi.ActionAltResponse, artapi.ActionAltRemoteContent,
	artapi.ActionAfterRemoteDownload,
}
