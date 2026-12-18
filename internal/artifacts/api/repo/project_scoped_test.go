package repo_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
)

func projectScoped(key, upstream string) repo.Config {
	on := true
	return repo.Config{
		Key: key, Class: repo.Remote, PackageType: repo.NPM, ProjectKey: "beta",
		ProjectScopedReadUpstream: &on, UpstreamRepoKey: upstream,
	}
}

// TestUnitProjectScopedRemoteValidatesWithoutURL holds the create rules of
// createrepository.md (#487): a project-scoped remote needs upstreamRepoKey
// and no url; another remote still needs its url, and the flag belongs to
// remotes only.
func TestUnitProjectScopedRemoteValidatesWithoutURL(t *testing.T) {
	c := projectScoped("beta-npm", "alpha-npm")
	if err := repo.Validate(&c); err != nil {
		t.Fatalf("a project-scoped remote without a url: %v", err)
	}
	c.UpstreamRepoKey = ""
	if err := repo.Validate(&c); !errors.Is(err, repo.ErrInvalid) || !strings.Contains(err.Error(), "upstreamRepoKey") {
		t.Fatalf("a project-scoped remote without upstreamRepoKey: %v", err)
	}
	off := false
	c.ProjectScopedReadUpstream = &off
	if err := repo.Validate(&c); err == nil || !strings.Contains(err.Error(), repo.MsgNoURL) {
		t.Fatalf("an ordinary remote without a url: %v", err)
	}
	on := true
	local := repo.Config{Key: "beta-local", Class: repo.Local, PackageType: repo.NPM, ProjectScopedReadUpstream: &on}
	if err := repo.Validate(&local); err == nil || !strings.Contains(err.Error(), "projectScopedReadUpstream") {
		t.Fatalf("a local repository with projectScopedReadUpstream: %v", err)
	}
	if local.ProjectScoped() {
		t.Fatal("a local repository counts as project-scoped")
	}
}

// TestUnitProjectScopedRemoteReadsWithEmptyURL holds the read sample of
// getrepositoryconfigurationv2.md: a project-scoped remote reads with
// "url": "" beside its upstream fields; an ordinary remote's read is
// unchanged and writes none of the three.
func TestUnitProjectScopedRemoteReadsWithEmptyURL(t *testing.T) {
	c := projectScoped("beta-npm", "alpha-npm")
	c.UpstreamProjectKey = "alpha"
	got := viewJSON(t, repo.Masked(c))
	if got["url"] != "" || got["upstreamRepoKey"] != "alpha-npm" || got["upstreamProjectKey"] != "alpha" ||
		got["projectScopedReadUpstream"] != true {
		t.Fatalf("project-scoped read: %v", got)
	}
	plain := repo.Config{Key: "npmjs", Class: repo.Remote, PackageType: repo.NPM, URL: "https://registry.npmjs.org"}
	got = viewJSON(t, repo.Masked(plain))
	for _, field := range []string{"projectScopedReadUpstream", "upstreamRepoKey", "upstreamProjectKey"} {
		if _, ok := got[field]; ok {
			t.Errorf("an ordinary remote's read writes %s: %v", field, got)
		}
	}
	if got["url"] != "https://registry.npmjs.org" {
		t.Fatalf("an ordinary remote's url: %v", got)
	}
	if pub := repo.Public(c); pub.UpstreamRepoKey != "alpha-npm" || pub.URL != "" || pub.UpstreamProjectKey != "" {
		t.Fatalf("public view of a project-scoped remote: %+v", pub)
	}
}

func viewJSON(t *testing.T, c repo.Config) map[string]any {
	t.Helper()
	b, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out
}
