package bowerhttp

import (
	"testing"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
)

// TestUnitRefsOwnerOfAProjectScopedRemote holds that a project-scoped Bower
// remote names the shared repository in its refs and binary paths, which
// that repository answers only for its own key.
func TestUnitRefsOwnerOfAProjectScopedRemote(t *testing.T) {
	on := true
	scoped := repo.Config{Key: "beta-bower", Class: repo.Remote, ProjectScopedReadUpstream: &on, UpstreamRepoKey: "alpha-bower"}
	if got := refsOwner(scoped); got != "alpha-bower" {
		t.Fatalf("project-scoped owner = %q", got)
	}
	if got := refsOwner(repo.Config{Key: "bower-remote", Class: repo.Remote}); got != "bower-remote" {
		t.Fatalf("owner = %q", got)
	}
}
