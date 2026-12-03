package artifactshttp

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	releasesapi "github.com/weaveplatform/artifactweave/internal/releases/api"
)

// releaseRows is a BundleReader of one received version holding
// libs-local/app.jar and a stored source version; err fails every read.
type releaseRows struct{ err error }

var releaseCreated = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

func (r releaseRows) Releases(context.Context, string, int) ([]releasesapi.ReleaseRow, string, error) {
	if r.err != nil {
		return nil, "", r.err
	}
	return []releasesapi.ReleaseRow{
		{Name: "app", Version: "1", Status: "COMPLETE", Created: releaseCreated, Signature: "s", Type: "TARGET"},
		{
			Name: "app", Version: "2", Status: "COMPLETE", Created: releaseCreated.Add(time.Hour), Signature: "t",
			Type: "SOURCE", StoringRepo: "release-bundles",
		},
	}, "", nil
}

func (r releaseRows) ReleaseArtifacts(_ context.Context, _, version string) ([]releasesapi.ReleaseArtifactRow, error) {
	if version == "2" {
		return []releasesapi.ReleaseArtifactRow{{Path: "release-bundles/app/2/libs-local/app.jar"}}, nil
	}
	return []releasesapi.ReleaseArtifactRow{{Path: "libs-local/app.jar"}}, nil
}

// TestAccSearchAQLReleaseDomains: an administrator's releases and
// release_artifacts queries answer over the reader, nesting the item a
// release artifact holds; anyone else gets 403; a server without the
// reader refuses both domains as before they were served; the cap trims
// with Artifactory's notification, and a failing reader answers 500. The
// other domains' answers are unchanged.
func TestAccSearchAQLReleaseDomains(t *testing.T) {
	h, _ := buildsAQLWorld(t, func(c *Config) { c.Releases = releaseRows{} })
	admin, dev := basic("admin", "pw"), basic("dev", "pw")
	code, body := compactAQL(t, h, admin, `releases.find({"name":"app","type":"TARGET"})`)
	if want := `{"results":[{"release.created":"2026-12-01T00:00:00.000Z","release.keep":0,` +
		`"release.name":"app","release.signature":"s","release.status":"COMPLETE","release.type":"TARGET",` +
		`"release.version":"1"}],"range":{"start_pos":0,"end_pos":1,"total":1}}`; code != http.StatusOK || body != want {
		t.Fatalf("releases.find: %d\n got %s\nwant %s", code, body, want)
	}
	code, body = compactAQL(t, h, admin,
		`release_artifacts.find({"release.version":"1"}).include("path","item.repo","item.name")`)
	if want := `{"results":[{"release_artifact.repo_path":"libs-local/app.jar",` +
		`"items":[{"repo":"libs-local","name":"app.jar"}]}],"range":{"start_pos":0,"end_pos":1,"total":1}}`; code != http.StatusOK || body != want {
		t.Fatalf("release_artifacts.find: %d\n got %s\nwant %s", code, body, want)
	}
	for _, q := range []string{`releases.find()`, `release_artifacts.find()`} {
		if code, body := compactAQL(t, h, dev, q); code != http.StatusForbidden ||
			!strings.Contains(body, aqlReleasesRestricted) {
			t.Errorf("non-admin %s: %d %s", q, code, body)
		}
	}
	if code, body := compactAQL(t, h, admin, `releases.find({"nosuch":"a"})`); code != http.StatusBadRequest ||
		!strings.Contains(body, `unknown field \"nosuch\"`) {
		t.Errorf("unknown field: %d %s", code, body)
	}
	// The other domains answer as before.
	if code, body := compactAQL(t, h, admin, `builds.find({"name":"tool"}).include("name")`); code != http.StatusOK ||
		body != `{"results":[{"build.name":"tool"}],"range":{"start_pos":0,"end_pos":1,"total":1}}` {
		t.Errorf("builds: %d %s", code, body)
	}

	capped, _ := buildsAQLWorld(t, func(c *Config) {
		c.Releases = releaseRows{}
		c.AQL.MaxResults = 1
	})
	if code, body := compactAQL(t, capped, admin, `releases.find().include("version")`); code != http.StatusOK ||
		body != `{"results":[{"release.version":"1"}],"range":{"start_pos":0,"end_pos":1,"total":1,`+
			`"notification":"`+aqlTrimmed+`"}}` {
		t.Errorf("capped: %d %s", code, body)
	}

	none, _ := buildsAQLWorld(t)
	for _, as := range []map[string]string{admin, dev} {
		for _, q := range []string{`releases.find()`, `release_artifacts.find()`} {
			domain := strings.TrimSuffix(q, ".find()")
			code, body := compactAQL(t, none, as, q)
			if code != http.StatusBadRequest || !strings.Contains(body, "the "+domain+
				" domain (items, builds, build.promotions and properties.update are served)") {
				t.Errorf("without a reader %s: %d %s", q, code, body)
			}
		}
	}

	failing, _ := buildsAQLWorld(t, func(c *Config) { c.Releases = releaseRows{err: errors.New("boom")} })
	if code, _ := compactAQL(t, failing, admin, `releases.find()`); code != http.StatusInternalServerError {
		t.Errorf("a failing reader: %d", code)
	}
	timed, _ := buildsAQLWorld(t, func(c *Config) {
		c.Releases = releaseRows{err: context.DeadlineExceeded}
		c.AQL.Timeout = time.Nanosecond
	})
	if code, _ := compactAQL(t, timed, admin, `releases.find()`); code != http.StatusRequestTimeout {
		t.Errorf("a timed-out read: %d", code)
	}
	broken, _ := buildsAQLWorld(t, func(c *Config) {
		c.Releases = releaseRows{}
		c.Store = faultyStore{Store: c.Store.(*inmem.Store), fail: map[string]bool{"list": true}}
	})
	if code, _ := compactAQL(t, broken, admin, `releases.find().include("release_artifact.item")`); code !=
		http.StatusInternalServerError {
		t.Errorf("a failing repository read while nesting: %d", code)
	}
}

// TestAccSearchAQLItemsReachReleases: an administrator's items query may
// name the release artifacts at an item's path and their version, in its
// criteria and its include; anyone else gets the release domains' 403; a
// server without the reader, and a transitive query, keep the 400 such a
// query had before; criteria past the binding's bound answer 400.
func TestAccSearchAQLItemsReachReleases(t *testing.T) {
	h, _ := buildsAQLWorld(t, func(c *Config) { c.Releases = releaseRows{} })
	admin, dev := basic("admin", "pw"), basic("dev", "pw")
	code, body := compactAQL(t, h, admin, `items.find({"release_artifact.release.type":"TARGET"}).`+
		`include("repo","name","release_artifact.path","release_artifact.release.version")`)
	if want := `{"results":[{"repo":"libs-local","name":"app.jar","releaseBundleFiles":[` +
		`{"release_artifact.repo_path":"libs-local/app.jar","releaseBundles":[{"release.version":"1"}]}]}],` +
		`"range":{"start_pos":0,"end_pos":1,"total":1}}`; code != http.StatusOK || body != want {
		t.Fatalf("items reaching releases: %d\n got %s\nwant %s", code, body, want)
	}
	if code, body := compactAQL(t, h, admin, `items.find({"release_artifact.release.name":"none"})`); code != http.StatusOK ||
		body != `{"results":[],"range":{"start_pos":0,"end_pos":0,"total":0}}` {
		t.Errorf("no version: %d %s", code, body)
	}
	const before = `field \"release_artifact.release.name\" (a domain items do not relate to)`
	if code, body := compactAQL(t, h, dev, `items.find({"release_artifact.release.name":"app"})`); code != http.StatusForbidden ||
		!strings.Contains(body, aqlReleasesRestricted) {
		t.Errorf("non-admin: %d %s", code, body)
	}
	if code, body := compactAQL(t, h, admin, `items.find({"release_artifact.release.name":"app"}).transitive()`); code != http.StatusBadRequest ||
		!strings.Contains(body, before) {
		t.Errorf("transitive: %d %s", code, body)
	}
	var many []string
	for i := range 65 {
		many = append(many, `{"release_artifact.path":"p`+strconv.Itoa(i)+`"}`)
	}
	if code, body := compactAQL(t, h, admin, `items.find({"$or":[`+strings.Join(many, ",")+`]})`); code != http.StatusBadRequest ||
		!strings.Contains(body, "more than 64 criteria on release rows") {
		t.Errorf("too many criteria: %d %s", code, body)
	}

	none, _ := buildsAQLWorld(t)
	for _, as := range []map[string]string{admin, dev} {
		if code, body := compactAQL(t, none, as, `items.find({"release_artifact.release.name":"app"})`); code != http.StatusBadRequest ||
			!strings.Contains(body, before) {
			t.Errorf("without a reader: %d %s", code, body)
		}
	}
	failing, _ := buildsAQLWorld(t, func(c *Config) { c.Releases = releaseRows{err: errors.New("boom")} })
	if code, _ := compactAQL(t, failing, admin, `items.find({"release_artifact.release.name":"app"})`); code != http.StatusInternalServerError {
		t.Errorf("a failing reader: %d", code)
	}
}

// TestAccSearchAQLBuildPathsReachReleases: the item a build path reaches
// steps to the release artifacts at its path and their version (#2142),
// in an administrator's items, builds and build.promotions queries, their
// criteria and their includes; anyone else gets the release domains' 403;
// a server without the reader, and a transitive query, keep the 400 such
// a query had before; criteria past the binding's bound answer 400 and a
// failing reader 500.
func TestAccSearchAQLBuildPathsReachReleases(t *testing.T) {
	h, _ := buildsAQLWorld(t, func(c *Config) { c.Releases = releaseRows{} })
	admin, dev := basic("admin", "pw"), basic("dev", "pw")
	for q, want := range map[string]string{
		// Every run produced libs-local/app.jar, which app/1 holds.
		`builds.find({"module.artifact.item.release_artifact.release.type":"TARGET"}).include("name","number")`: `{"results":[` +
			`{"build.name":"app","build.number":"1"},{"build.name":"app","build.number":"2"},` +
			`{"build.name":"tool","build.number":"1"}],"range":{"start_pos":0,"end_pos":3,"total":3}}`,
		// app/2's artifact is its stored copy, where no item is.
		`builds.find({"module.artifact.item.release_artifact.release.version":"2"})`: `{"results":[],"range":{"start_pos":0,"end_pos":0,"total":0}}`,
		`build.promotions.find({"build.module.artifact.item.release_artifact.release.version":"1"}).include("status")`: `{"results":[` +
			`{"build.promotion.status":"released"}],"range":{"start_pos":0,"end_pos":1,"total":1}}`,
		`items.find({"artifact.item.release_artifact.release.version":"1"}).include("repo","name")`: `{"results":[` +
			`{"repo":"libs-local","name":"app.jar"}],"range":{"start_pos":0,"end_pos":1,"total":1}}`,
		`builds.find({"name":"tool"}).include("name","module.artifact.item.release_artifact.release.version")`: `{"results":[` +
			`{"build.name":"tool","modules":[{"artifacts":[{"items":[{"releaseBundleFiles":[{"releaseBundles":[` +
			`{"release.version":"1"}]}]}]}]}]}],"range":{"start_pos":0,"end_pos":1,"total":1}}`,
	} {
		if code, body := compactAQL(t, h, admin, q); code != http.StatusOK || body != want {
			t.Errorf("%s: %d\n got %s\nwant %s", q, code, body, want)
		}
	}
	const (
		builds = `builds.find({"module.artifact.item.release_artifact.release.name":"app"})`
		items  = `items.find({"artifact.item.release_artifact.release.name":"app"})`
	)
	for _, q := range []string{builds, items, `builds.find().include("module.dependency.item.release_artifact")`} {
		if code, body := compactAQL(t, h, dev, q); code != http.StatusForbidden ||
			!strings.Contains(body, aqlReleasesRestricted) {
			t.Errorf("non-admin %s: %d %s", q, code, body)
		}
	}
	if code, body := compactAQL(t, h, admin, items+`.transitive()`); code != http.StatusBadRequest ||
		!strings.Contains(body, `offset 12: unknown field \"artifact.item.release_artifact.release.name\"`) {
		t.Errorf("transitive: %d %s", code, body)
	}
	var many []string
	for i := range 65 {
		many = append(many, `{"module.artifact.item.release_artifact.path":"p`+strconv.Itoa(i)+`"}`)
	}
	if code, body := compactAQL(t, h, admin, `builds.find({"$or":[`+strings.Join(many, ",")+`]})`); code != http.StatusBadRequest ||
		!strings.Contains(body, "more than 64 criteria on release rows") {
		t.Errorf("too many criteria: %d %s", code, body)
	}

	none, _ := buildsAQLWorld(t)
	for _, as := range []map[string]string{admin, dev} {
		for q, want := range map[string]string{
			builds: `offset 13: unknown field \"module.artifact.item.release_artifact.release.name\"`,
			items:  `offset 12: unknown field \"artifact.item.release_artifact.release.name\"`,
		} {
			if code, body := compactAQL(t, none, as, q); code != http.StatusBadRequest || !strings.Contains(body, want) {
				t.Errorf("without a reader %s: %d %s", q, code, body)
			}
		}
	}
	failing, _ := buildsAQLWorld(t, func(c *Config) { c.Releases = releaseRows{err: errors.New("boom")} })
	if code, _ := compactAQL(t, failing, admin, builds); code != http.StatusInternalServerError {
		t.Errorf("a failing reader: %d", code)
	}
}
