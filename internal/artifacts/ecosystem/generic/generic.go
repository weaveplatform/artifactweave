package generic

import (
	"context"
	"fmt"
	"net/http"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/format"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
)

// Handler implements format.Handler for generic content.
type Handler struct{}

// Deployed does nothing: a generic file belongs to no package.
func (Handler) Deployed(context.Context, format.Env, repo.Config, model.Item) error { return nil }

// Deleting does nothing.
func (Handler) Deleting(context.Context, format.Env, repo.Config, model.Item) error { return nil }

// Deleted does nothing.
func (Handler) Deleted(context.Context, format.Env, repo.Config, []model.Item) error { return nil }

// Admit refuses writes to a blacked-out repository and to paths its
// include and exclude patterns reject, as Artifactory does for every
// package type.
func (Handler) Admit(
	_ context.Context,
	_ format.Env,
	c repo.Config,
	w format.Write,
) (format.Write, error) {
	if err := CheckBlackedOut(c, w.Path); err != nil {
		return w, err
	}
	path, err := w.PatternPath(c)
	if err != nil {
		return w, fmt.Errorf("write pattern path: %w", err)
	}
	if err := CheckPatterns(c, path); err != nil {
		return w, err
	}
	return w, nil
}

// CheckBlackedOut refuses any write to, or download from, a blacked-out
// repository. Status and wording are Artifactory's BlackedOutException,
// which keeps RepoRejectException's default 404 for both (Artifactory OSS
// 6.20, RealRepoBase.assertValidPath). A format overriding Admit checks this
// first, and its own policies (Maven's snapshot handling) before
// CheckPatterns, in Artifactory's order.
func CheckBlackedOut(c repo.Config, path string) error {
	if c.BlackedOut == nil || !*c.BlackedOut {
		return nil
	}
	return format.PolicyRefusal(http.StatusNotFound,
		"The repository '%[1]s' is blacked out and cannot serve artifact '%[1]s:%[2]s'.", c.Key, path)
}

// CheckPatterns refuses a file path outside c's includesPattern or inside
// its excludesPattern: 409 for a write in Artifactory's
// IncludeExcludeException, which a download answers 404 (CheckDownload).
func CheckPatterns(c repo.Config, path string) error {
	if repo.PatternsOf(c).Accepts(path, false) {
		return nil
	}
	refused := format.PolicyRefusal(http.StatusConflict, rejectedByPatterns, c.Key, path)
	refused.Patterns = true
	return refused
}

// rejectedByPatterns is IncludeExcludeException's message, a
// format.PolicyRefusal template.
const rejectedByPatterns = "The repository '%[1]s' rejected the artifact '%[1]s:%[2]s' due to its " +
	"include/exclude pattern settings."

// CheckDownload refuses what Artifactory refuses before it looks for the
// item a download names, whether or not it exists, and for an administrator
// too (DbLocalRepo.checkDownloadIsAllowed calls RealRepoBase.assertValidPath
// with downloadRequest set, ahead of the read permission check):
//   - any path of a blacked-out repository, 404;
//   - a path c's include and exclude patterns reject, 404 with
//     IncludeExcludeException's message.
//
// path is the one Artifactory checks: the archive of an archive entry and
// the file a checksum sidecar describes (RepoBase.accepts). folder is
// whether the request named a folder, which in Artifactory is a trailing
// slash (RepoPathImpl). The root is always accepted, and so is a system
// path by the patterns (repo.RepoPatterns.AcceptsRequest), though not by
// the blackout.
//
// A virtual repository has no blackedOut (only RealRepoDescriptor carries
// it), and its own patterns refusing the path leave it no member to search
// (VirtualRepoDownloadStrategy.getInfoFromSearchableRepositories), which it
// answers 404 with that message.
func CheckDownload(c repo.Config, path string, folder bool) error {
	if c.Class != repo.Virtual {
		if err := CheckBlackedOut(c, path); err != nil {
			return err
		}
	}
	if repo.PatternsOf(c).AcceptsRequest(path, folder) {
		return nil
	}
	if c.Class == repo.Virtual {
		return format.PolicyRefusal(http.StatusNotFound,
			"No repository found to serve the request for %[1]s:%[2]s", c.Key, path)
	}
	return format.PolicyRefusal(http.StatusNotFound, rejectedByPatterns, c.Key, path)
}

// CheckExcluded is CheckDownload of c's exclude patterns alone: for a second
// path a file is known by, at which an include need not admit it and the
// blackout has been asked already.
func CheckExcluded(c repo.Config, path string) error {
	c.BlackedOut, c.IncludesPattern = nil, nil
	return CheckDownload(c, path, false)
}

// Classify reports every generic file as unique content.
func (Handler) Classify(repo.Config, string) format.Class { return format.ClassUnique }
