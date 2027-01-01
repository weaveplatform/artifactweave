package npm

import (
	"context"
	"net/http"
	"strings"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/format"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/generic"
)

// Admit applies the deploy policy of every package type, then, under
// npm.enforce_path, checks a deploy's file name (checkFileName).
//
// handleReleases and handleSnapshots are stored and refuse nothing: JFrog
// 7.184.0 takes a release, a pre-release and a -SNAPSHOT into a local npm
// repository with either of them off, by npm publish and by PUT, whatever
// KB 000006800 says. [I] A federated or remote repository is taken to do
// the same.
func (h Handler) Admit(
	_ context.Context,
	env format.Env,
	c repo.Config,
	w format.Write,
) (format.Write, error) {
	if err := generic.CheckBlackedOut(c, w.Path); err != nil {
		return w, err //nolint:wrapcheck // the generic policy's RejectionError, answered as it is
	}
	if err := generic.CheckPatterns(c, w.Path); err != nil {
		return w, err //nolint:wrapcheck // the generic policy's RejectionError, answered as it is
	}
	if err := h.Settings.checkFileName(env, c, w); err != nil {
		return w, err
	}
	return w, nil
}

// enforces reports whether npm.enforce_path checks w, a write to c: an
// upload of a .tgz to a local or federated repository, by a REST deploy,
// a checksum deploy, an archive's entry or npm publish. 7.x documents the
// property as rejecting uploads to npm local repositories
// (npm-repositories). [I] Whether it checks a federated repository, a copy
// or a move, or a package tarball named other than .tgz is undocumented
// (#216); a copy or move is not an upload, and the file it lands stays
// unindexed off its canonical path, as any stray tarball does.
func (s Settings) enforces(c repo.Config, w format.Write) bool {
	return s.EnforcePath && w.Op == format.OpDeploy && !w.Cached &&
		(c.Class == repo.Local || c.Class == repo.Federated) &&
		strings.HasSuffix(w.Path, ".tgz")
}

// checkFileName refuses with 400, under npm.enforce_path, the upload of a
// package tarball whose file name is not the one its package.json gives,
// <name>-<version>.tgz with the version cleaned as the index cleans it:
// 7.x's property prevents "uploading packages with file names that do not
// match the internal metadata of the package" (npm-repositories), which
// RTDEV-86877 (7.146.22) enforces on every such upload. A scoped
// package's file name keeps its scope, as npm names its tarball
// (CanonicalPath), so @scope/name/-/@scope/name-1.0.0.tgz passes and
// @scope/name/-/name-1.0.0.tgz does not. Content without a readable
// package.json names no package to compare and is stored, as strict layout
// stores it. [I] 7.x's status and message, whether it compares the folders
// before the file name or a scoped name's scope, and how it treats content
// without a readable package.json are undocumented (#216).
func (s Settings) checkFileName(env format.Env, c repo.Config, w format.Write) error {
	if !s.enforces(c, w) {
		return nil
	}
	in, ok := env.Inspection.(*inspection)
	if !ok || in.tarball == nil {
		return nil
	}
	want := fileName(in.tarball.Name, in.tarball.Version)
	if w.Path == want || strings.HasSuffix(w.Path, "/"+want) {
		return nil
	}
	return format.Rejectf(http.StatusBadRequest,
		"The repository '%s' rejected '%s': the file name of npm package %s@%s must be %s.",
		c.Key, w.Path, in.tarball.Name, in.tarball.Version, want)
}

// canonicalName reads p as <name>/-/<name>-<version>.tgz, with a name npm
// accepts, and returns the name.
func canonicalName(p string) (string, bool) {
	name, file, ok := strings.Cut(p, "/-/")
	if !ok || !ValidName(name) {
		return "", false
	}
	rest, ok := strings.CutPrefix(file, name+"-")
	return name, ok && strings.HasSuffix(rest, ".tgz")
}
