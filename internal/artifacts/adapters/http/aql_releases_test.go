package artifactshttp

import (
	"context"
	"errors"
	"net/http"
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
