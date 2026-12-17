package storetest

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	accapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/api/accessapitest"
	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/access/core/permission"
	accport "github.com/weaveplatform/artifactweave/internal/access/core/port"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/repos"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
)

// forgetting is the access module's part of a repository delete as
// access.ProjectsOf runs it, which this package cannot import: the
// authenticator's tests import this package, and the access module root
// imports the authenticator. internal/access's own tests check that
// ProjectsOf calls permission.ForgetRepository so.
type forgetting struct {
	*accessapitest.Projects
	perms accport.PermissionStore
}

func (f forgetting) RemoveRepository(ctx context.Context, key string, removed accapi.RemovedRepository) error {
	if removed == accapi.RemovedNone {
		return nil
	}
	//nolint:wrapcheck // test
	return permission.ForgetRepository(ctx, f.perms, key, removed == accapi.RemovedReleaseBundles, time.Now())
}

// testRepositoryPermissions checks that deleting a repository removes its
// key from every permission target in the delete's transaction (#2509), as
// 7.161.26's RepositoryServiceImpl.deleteRepoFromAllRelatedRepoAcls does: a
// local's key, a remote's "-cache" form, a release-bundles repository's key
// in release-bundle sections too, and nothing else. A permission whose last
// target goes stays, matching nothing, and the change reaches the identity
// feed as every permission write does.
func testRepositoryPermissions(t *testing.T, s Store) {
	t.Helper()
	ctx := t.Context()
	for _, c := range []repo.Config{
		{Key: "lib", Class: repo.Local, PackageType: repo.Generic},
		{Key: "up", Class: repo.Remote, PackageType: repo.Generic, URL: "https://upstream.example"},
		{Key: "rb", Class: repo.Local, PackageType: repo.ReleaseBundles},
		{Key: "other", Class: repo.Local, PackageType: repo.Generic},
	} {
		storekit.Must(t, s.Repos().Create(ctx, c))
	}
	grants := model.Grants{Users: map[string]accapi.Actions{"bob": accapi.ActionRead}}
	every := model.Target{Include: []string{"**"}, Exclude: []string{}}
	section := func(targets ...string) model.Resource {
		r := model.Resource{Actions: grants, Targets: map[string]model.Target{}}
		for _, t := range targets {
			r.Targets[t] = model.Target{Include: []string{"org/**"}, Exclude: []string{"org/secret/**"}}
		}
		return r
	}
	for _, p := range []model.Permission{
		{Name: "lib-only", Resources: map[accapi.ResourceType]model.Resource{
			accapi.ResourceArtifact: section("lib"),
		}},
		{Name: "mixed", Resources: map[accapi.ResourceType]model.Resource{
			accapi.ResourceArtifact:      section("lib", "up", "up-cache", "other", accapi.TargetAny),
			accapi.ResourceBuild:         {Actions: grants, Targets: map[string]model.Target{accapi.BuildInfoRepository: every}},
			accapi.ResourceReleaseBundle: section("rb", "lib"),
		}},
		{Name: "bundles", Resources: map[accapi.ResourceType]model.Resource{
			accapi.ResourceArtifact:      section("rb"),
			accapi.ResourceReleaseBundle: section("rb"),
		}},
		{Name: "untouched", Resources: map[accapi.ResourceType]model.Resource{
			accapi.ResourceArtifact: section("other"),
		}},
	} {
		storekit.Must(t, s.Permissions().Create(ctx, p))
	}
	feed := &identityFeed{}
	s.SetIdentityFeed(feed)
	r := repos.NewRepositories(s, nil, forgetting{&accessapitest.Projects{}, s.Permissions()})
	for _, key := range []string{"lib", "up", "rb", "never"} {
		if _, _, err := r.Remove(ctx, key, "admin"); err != nil {
			t.Fatalf("Remove(%s) = %v", key, err)
		}
	}
	// "mixed" still names "lib" in its release-bundle section, below.
	for target, want := range map[string]string{"lib": "[mixed]", "up": "[]", "up-cache": "[]", "rb": "[]"} {
		named, err := s.Permissions().WithTarget(ctx, target)
		storekit.Must(t, err)
		names := []string{}
		for _, p := range named {
			names = append(names, p.Name)
		}
		if got := fmt.Sprint(names); got != want {
			t.Errorf("WithTarget(%s) after the deletes = %s, want %s", target, got, want)
		}
	}
	targets := func(name string) string {
		p, err := s.Permissions().Get(ctx, name)
		storekit.Must(t, err)
		types := p.ResourceTypes()
		out := make([]string, 0, len(types))
		for _, rt := range types {
			res := p.Resources[rt]
			keys := make([]string, 0, len(res.Targets))
			for k := range res.Targets {
				keys = append(keys, k)
			}
			slices.Sort(keys)
			out = append(out, fmt.Sprintf("%s%v grants %d", rt, keys, len(res.Actions.Users)))
		}
		return fmt.Sprint(out)
	}
	for name, want := range map[string]string{
		// The release-bundle section keeps "lib": only a release-bundles
		// repository's key leaves that section.
		"mixed": "[artifact[ANY other] grants 1 build[artifactory-build-info] grants 1 " +
			"release_bundle[lib] grants 1]",
		"lib-only":  "[artifact[] grants 1]",
		"bundles":   "[artifact[] grants 1 release_bundle[] grants 1]",
		"untouched": "[artifact[other] grants 1]",
	} {
		if got := targets(name); got != want {
			t.Errorf("%s after the deletes = %s, want %s", name, got, want)
		}
	}
	mixed, err := s.Permissions().Get(ctx, "mixed")
	storekit.Must(t, err)
	if got := mixed.Resources[accapi.ResourceArtifact].Targets["other"]; !slices.Equal(got.Include, []string{"org/**"}) ||
		!slices.Equal(got.Exclude, []string{"org/secret/**"}) {
		t.Errorf("a remaining target's patterns = %+v", got)
	}
	if mixed.Updated.IsZero() {
		t.Error("the cleanup did not set the permission's update time")
	}
	published := feed.take()
	for _, name := range []string{"lib-only", "mixed", "bundles"} {
		if !slices.ContainsFunc(published, func(c string) bool { return c == "upsert permissions "+name }) {
			t.Errorf("the feed heard %q, without permission %s", published, name)
		}
	}
	if slices.Contains(published, "upsert permissions untouched") {
		t.Errorf("the feed heard an unchanged permission: %q", published)
	}
}
