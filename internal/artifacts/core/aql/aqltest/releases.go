package aqltest

import (
	"context"

	"github.com/weaveplatform/artifactweave/internal/artifacts/core/aql"
	releasesapi "github.com/weaveplatform/artifactweave/internal/releases/api"
)

// releaseBundles is a BundleReader of two release bundle versions whose
// artifacts are at Seeds' paths: app-bundle/1.0 holds the jar, which
// app/1 and app/2 produced and tool/1 consumed, and naïve.txt, which app/2
// and tool/1 produced; docs-bundle/2.0, a received version, holds a_b.txt,
// which tool/1 produced, and a path no item is at.
type releaseBundles struct{}

func (releaseBundles) Releases(context.Context, string, int) ([]releasesapi.ReleaseRow, string, error) {
	return []releasesapi.ReleaseRow{
		{Name: "app-bundle", Version: "1.0", Status: "COMPLETE", Created: Base, Type: "SOURCE", Keep: 1},
		{Name: "docs-bundle", Version: "2.0", Status: "COMPLETE", Created: Base, Type: "TARGET"},
	}, "", nil
}

func (releaseBundles) ReleaseArtifacts(_ context.Context, name, _ string) ([]releasesapi.ReleaseArtifactRow, error) {
	if name == "app-bundle" {
		return []releasesapi.ReleaseArtifactRow{{Path: jar}, {Path: naive}}, nil
	}
	return []releasesapi.ReleaseArtifactRow{{Path: aUnder}, {Path: "generic-local/docs/gone.txt"}}, nil
}

// boundRelease is a case of query, which reaches release rows from an
// item a build path reaches, with its criteria on them bound over
// releaseBundles, as the server runs it (aql.Query.BindReleases): the
// stores run plain path criteria on the items. A query that does not bind
// is left as text, which no store runs as the case wants.
func boundRelease(name, query string, want ...string) Case {
	c := Case{Name: "release paths/" + name, Query: query, Want: want}
	q, err := aql.Parse(query)
	if err != nil {
		return c
	}
	corpus, err := q.LoadReleases(context.Background(), releaseBundles{}, nil)
	if err != nil {
		return c
	}
	if c.Built, err = q.BindReleases(corpus, Now); err != nil {
		c.Built = nil
	}
	return c
}

// releaseCases are items queries whose build paths reach release rows
// (#2142).
func releaseCases() []Case {
	return []Case{
		boundRelease("an artifact's item",
			`items.find({"artifact.item.release_artifact.release.name":"docs-bundle"})`, aUnder),
		boundRelease("a dependency's item",
			`items.find({"dependency.item.release_artifact.release.name":"app-bundle"})`, jar),
		boundRelease("the found item and an artifact's item",
			`items.find({"release_artifact.release.type":"SOURCE","artifact.item.release_artifact.release.keep":1})`,
			jar, naive),
		boundRelease("an alternative without the path",
			`items.find({"$or":[{"name":"readme.md"},{"artifact.item.release_artifact.release.type":"TARGET"}]})`,
			readme, aUnder),
	}
}

// releaseBuildCases are builds and build.promotions queries whose paths
// reach release rows (#2142).
func releaseBuildCases(app1, app2, tool, tooled string) []Case {
	return []Case{
		boundRelease("produced a release artifact",
			`builds.find({"module.artifact.item.release_artifact.release.name":"app-bundle"})`, app1, app2, tool),
		boundRelease("consumed a release artifact",
			`builds.find({"module.dependency.item.release_artifact.release.name":"app-bundle"})`, tool),
		boundRelease("the release path shares the item's row",
			`builds.find({"module.artifact.item.release_artifact.release.name":"app-bundle",`+
				`"module.artifact.item.repo":"generic-local"})`, app2, tool),
		boundRelease("a received version's artifact",
			`builds.find({"module.artifact.item.release_artifact.release.type":"TARGET"})`, tool),
		boundRelease("promotion of a build that produced one",
			`build.promotions.find({"build.module.artifact.item.release_artifact.release.type":"TARGET"})`, tooled),
	}
}
