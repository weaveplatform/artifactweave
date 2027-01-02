package vcs_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote/source"
)

// This pins the path at which the download policy checks a VCS remote's
// references. The refs that a listing and every tag, branch or release
// download read first are checked at 7.x's cached refs file,
// <owner>/<name>/gitrefs (RTFACT-30171): an exclude such as
// team/project/* refuses them, as RTFACT-30743 shows 7.x refusing
// jqlang/jq/*, where the project folder admitted it, and the refusal names
// that file without asking upstream. Read permission is still checked
// first, at the folder, a commit download reads no refs, and the blackout
// refuses the refs at the same path.
func TestAccVCSRefsFollowThePolicyAtTheirCachedPath(t *testing.T) {
	var calls int
	w := vcsWorldWithSource(
		t,
		func(ctx context.Context, q source.Request, permit source.Permit) (source.Result, error) {
			calls++
			return vcsProviderData(t, ctx, q, permit)
		},
	)
	patch := func(change func(*repo.Config)) {
		t.Helper()
		c, err := w.db.Repos().Get(t.Context(), "vcs-gitlab")
		if err != nil {
			t.Fatal(err)
		}
		change(&c)
		if err = w.db.Repos().Update(t.Context(), c); err != nil {
			t.Fatal(err)
		}
	}
	const base = "/artifactory/api/vcs/"
	refsFirst := []string{
		"tags/vcs-gitlab/team/project",
		"branches/vcs-gitlab/team/project",
		"refs/vcs-gitlab/team/project",
		"downloadTag/vcs-gitlab/team/project/v1.0.0",
		"downloadBranch/vcs-gitlab/team/project/main",
		"downloadRelease/vcs-gitlab/team/project/v1.0.0",
		"downloadTagFile/vcs-gitlab/team/project/v1.0.0!README.md",
	}
	refused := func(path, message string) {
		t.Helper()
		res := w.do(http.MethodGet, base+path, "reader", "")
		wantStatus(t, res, http.StatusNotFound)
		if !strings.Contains(res.Body.String(), message) {
			t.Fatalf("%s: %s, want %q", path, res.Body.String(), message)
		}
		wantStatus(t, w.do(http.MethodGet, base+path, "user", ""), http.StatusForbidden)
	}
	for _, exclude := range []string{"team/project/*", "**/gitrefs"} {
		patch(func(c *repo.Config) { c.ExcludesPattern = &exclude })
		calls = 0
		for _, path := range refsFirst {
			refused(path, "The repository 'vcs-gitlab' rejected the artifact "+
				"'vcs-gitlab:team/project/gitrefs' due to its include/exclude pattern settings.")
		}
		if calls != 0 {
			t.Fatalf("refused refs reached upstream %d times", calls)
		}
		commit := w.do(http.MethodGet,
			base+"downloadCommit/vcs-gitlab/team/project/"+vcsTestOID, "reader", "")
		wantStatus(t, commit, http.StatusOK)
	}
	// Captured on 7.184.0: an archive is judged where it is cached, and a
	// file within one at its own path, so **/*.tar.gz leaves the file.
	const release = "releases/v1.0.0/project-v1.0.0.tar.gz"
	archives := map[string]string{
		"downloadTag/vcs-gitlab/team/project/v1.0.0":     "tags/v1.0.0/project-v1.0.0-" + vcsTestOID + ".tar.gz",
		"downloadBranch/vcs-gitlab/team/project/main":    "branches/main/project-main-" + vcsTestOID + ".tar.gz",
		"downloadRelease/vcs-gitlab/team/project/v1.0.0": release,
		"downloadCommit/vcs-gitlab/team/project/" + vcsTestOID: "commits/" + vcsTestOID +
			"/project-" + vcsTestOID + ".tar.gz",
	}
	file := base + "downloadTagFile/vcs-gitlab/team/project/v1.0.0!README.md"
	for path, cached := range archives {
		for _, exclude := range []string{"**/*.tar.gz", "team/project/" + cached} {
			patch(func(c *repo.Config) { c.ExcludesPattern = &exclude })
			refused(path, "The repository 'vcs-gitlab' rejected the artifact "+
				"'vcs-gitlab:team/project/"+cached+"' due to its include/exclude pattern settings.")
			wantStatus(t, w.do(http.MethodGet, file, "reader", ""), http.StatusOK)
		}
	}
	exclude := "**/README.md"
	patch(func(c *repo.Config) { c.ExcludesPattern = &exclude })
	wantStatus(t, w.do(http.MethodGet, file, "reader", ""), http.StatusNotFound)
	for path := range archives {
		wantStatus(t, w.do(http.MethodGet, base+path, "reader", ""), http.StatusOK)
	}
	// An exclude of refs/, where artifactweave keeps an archive, refuses it
	// too, and a file within it by the file's own name there; an include of
	// refs/ admits nothing, as 7.184.0 knows no such path.
	const held = "/project-" + vcsTestOID + ".tar.gz"
	refs := map[string]string{
		"downloadTag/vcs-gitlab/team/project/v1.0.0":               "refs/tags/v1.0.0" + held,
		"downloadBranch/vcs-gitlab/team/project/main":              "refs/heads/main" + held,
		"downloadRelease/vcs-gitlab/team/project/v1.0.0":           "refs/tags/v1.0.0" + held,
		"downloadCommit/vcs-gitlab/team/project/" + vcsTestOID:     "refs/commits/" + vcsTestOID + held,
		"downloadTagFile/vcs-gitlab/team/project/v1.0.0!README.md": "refs/tags/v1.0.0/README.md",
	}
	for path, kept := range refs {
		folder := "team/project/" + kept[:strings.LastIndex(kept, "/")] + "/**"
		patch(func(c *repo.Config) { c.ExcludesPattern = &folder })
		refused(path, "The repository 'vcs-gitlab' rejected the artifact "+
			"'vcs-gitlab:team/project/"+kept+"' due to its include/exclude pattern settings.")
		include := "team/project/gitrefs,team/project/refs/**"
		patch(func(c *repo.Config) { c.ExcludesPattern, c.IncludesPattern = nil, &include })
		wantStatus(t, w.do(http.MethodGet, base+path, "reader", ""), http.StatusNotFound)
		patch(func(c *repo.Config) { c.IncludesPattern = nil })
	}
	on := true
	patch(func(c *repo.Config) { c.ExcludesPattern, c.BlackedOut = nil, &on })
	refused("tags/vcs-gitlab/team/project", "The repository 'vcs-gitlab' is blacked out "+
		"and cannot serve artifact 'vcs-gitlab:team/project/gitrefs'.")
}
