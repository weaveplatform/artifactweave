package maven

import (
	"context"
	"net/http"
	"strings"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/format"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/generic"
)

// Resolve resolves a download's version tokens and non-unique snapshot name
// (resolveTokens), then refuses the resolved path when the repository's
// release and snapshot policy does, as Artifactory's assertValidPath does
// for downloads and deploys alike. The policy reads the resolved path: a
// [RELEASE] that names a release is a release download.
//
// The patterns are asked of a resolved path here too, since the route asked
// them of the token's path, which names no version. A file the caller may
// not read is left to the route's read check, so that the refusal does not
// name it.
func (Handler) Resolve(
	ctx context.Context,
	env format.Env,
	c repo.Config,
	d format.Download,
) (string, error) {
	p, err := resolveTokens(ctx, env, c, d)
	if err != nil {
		return "", err
	}
	if !handles(c.HandleReleases) || !handles(c.HandleSnapshots) {
		r, err := readerOf(ctx, env, c)
		if err != nil {
			return "", err
		}
		if err := checkPolicy(c, r, p); err != nil {
			return "", err
		}
	}
	if p != d.Path && (d.Readable == nil || d.Readable(p)) {
		if err := generic.CheckDownload(c, p, false); err != nil {
			return "", err //nolint:wrapcheck // a RejectionError is the answer
		}
	}
	return p, nil
}

// checkPolicy refuses a file of a snapshot in a repository that does not
// handle snapshots, or of a release in one that does not handle releases,
// with 409 and SnapshotPolicyException's message
// (RealRepoBase.handlesReleaseSnapshot). A path is a snapshot's when the
// layout reads an integration revision from it or it names
// [INTEGRATION]; metadata, checksums and paths the layout does not read are
// exempt. The refusal is the repository's own policy
// (format.RejectionError.Policy), which assertValidPath checks with the
// blackout and the patterns.
func checkPolicy(c repo.Config, r reader, p string) error {
	if handles(c.HandleReleases) && handles(c.HandleSnapshots) {
		return nil
	}
	co, ok := r.read(p)
	if !ok {
		return nil
	}
	snapshot := co.Integration() || strings.Contains(p, "[INTEGRATION]")
	if snapshot && handles(c.HandleSnapshots) || !snapshot && handles(c.HandleReleases) {
		return nil
	}
	return format.PolicyRefusal(http.StatusConflict,
		"The repository '%[1]s' rejected the resolution of an artifact '%[1]s:%[2]s' due to "+
			"conflict in the snapshot release handling policy.", c.Key, p)
}

// handles reads handleReleases or handleSnapshots, both on unless set off.
func handles(b *bool) bool { return b == nil || *b }

// integration reports whether the layout reads p as an integration
// (snapshot) file, as Artifactory's module info does for the POM check;
// a path the layout does not read is not one.
func (r reader) integration(p string) bool {
	if r.l == nil {
		return false
	}
	co, _ := r.l.Read(p)
	return co.Integration()
}
