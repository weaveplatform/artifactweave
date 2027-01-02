package artifacts_test

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	"github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/authn"
	"github.com/weaveplatform/artifactweave/internal/access/core/token"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/item"
	artmodel "github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/fs"
	"github.com/weaveplatform/artifactweave/internal/platform/instance"
)

// buildsAQLWorld is a router over a store with runs app/1, app/2 and
// tool/1, each producing libs-local/app.jar, and a promotion of app/1. dev
// may read libs-local and the builds under app/**; tokens can be issued.
func buildsAQLWorld(t *testing.T, tune ...func(*Config)) (http.Handler, *token.Service) {
	t.Helper()
	ctx := context.Background()
	db := inmem.New()
	cheapSeed(t, db)
	if err := db.Instance().Init(ctx, instance.InstanceIdentity{
		InstanceID: "jfrt@01234567-89ab-4cde-8f01-23456789abcd", ProtocolVersion: 1,
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Users().
		Create(ctx, accesstest.User{Name: "dev", PasswordHash: cheapHash}); err != nil {
		t.Fatal(err)
	}
	dev := accesstest.Grants{Users: map[string]api.Actions{"dev": api.ActionRead}}
	if err := db.Permissions().Create(ctx, accesstest.Permission{
		Name: "dev-app", Resources: map[api.ResourceType]accesstest.Resource{
			api.ResourceArtifact: {
				Actions: dev,
				Targets: map[string]accesstest.Target{"libs-local": {Include: []string{"**"}}},
			},
			api.ResourceBuild: {
				Actions: dev,
				Targets: map[string]accesstest.Target{
					"artifactory-build-info": {Include: []string{"app/**"}},
				},
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
	blobs, err := fs.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	c := repo.Config{Key: "libs-local", Class: repo.Local}
	if err := db.Repos().Create(ctx, *repo.Defaults(&c)); err != nil {
		t.Fatal(err)
	}
	if _, err := (&item.Service{
		Store: db, Blobs: blobs, Formats: ecosystem.For,
	}).Deploy(ctx, item.Deploy{
		Target: item.Target{Repo: c, Path: "app.jar"}, Body: strings.NewReader("jar"),
	}); err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	jar := artmodel.BuildFile{Name: "app.jar", Checksums: kernel.Checksums{SHA1: sha1Hex("jar")}}
	for n, run := range [][2]string{{"app", "1"}, {"app", "2"}, {"tool", "1"}} {
		b, err := db.Builds().Put(ctx, artmodel.Build{
			Name: run[0], Number: run[1], Started: base.Add(time.Duration(n) * time.Minute),
			Created: base.Add(time.Hour), CreatedBy: "ci", URL: "https://ci/" + run[0],
			Modules: []artmodel.BuildModule{{ID: run[0], Artifacts: []artmodel.BuildFile{jar}}},
		})
		if err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			if _, err := db.Builds().AddPromotion(ctx, artmodel.BuildPromotion{
				BuildID: b.ID, Created: base.Add(2 * time.Hour), CreatedBy: "admin",
				Status: "released", Repo: "libs-release", CIUser: "jenkins",
			}); err != nil {
				t.Fatal(err)
			}
		}
	}
	tokens, err := token.New(ctx, db, token.Options{KeyBits: 1024})
	if err != nil {
		t.Fatal(err)
	}
	a, err := authn.NewAuthenticator(db.Users(), db.Settings(), authn.Options{
		Hash: testHash, Tokens: tokens,
	})
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{
		CompatVersion: "7.155.0", Store: db, Blobs: blobs, Auth: a, PasswordHash: testHash,
		Tokens: tokens,
	}
	for _, f := range tune {
		f(&cfg)
	}
	return New(cfg), tokens
}

// bearerFor issues dev a token with scope.
func bearerFor(t *testing.T, tokens *token.Service, scope string) map[string]string {
	t.Helper()
	sc, err := kernel.ParseScope(scope)
	if err != nil {
		t.Fatal(err)
	}
	issued, err := tokens.Issue(context.Background(), token.Request{Username: "dev", Scope: sc})
	if err != nil {
		t.Fatal(err)
	}
	return map[string]string{"Authorization": "Bearer " + issued.AccessToken}
}

// buildRows runs query and returns each row as "<name>/<number>" and the
// range block.
func buildRows(
	t *testing.T,
	h http.Handler,
	as map[string]string,
	query string,
) ([]string, map[string]any) {
	t.Helper()
	rec := do(t, h, http.MethodPost, aqlURL, as, query)
	var res struct {
		Results []map[string]any `json:"results"`
		Range   map[string]any   `json:"range"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("%s: %d %s", query, rec.Code, rec.Body)
	}
	out := make([]string, len(res.Results))
	for n, r := range res.Results {
		out[n] = r["build.name"].(string) + "/" + r["build.number"].(string)
	}
	return out, res.Range
}

func TestAccSearchAQLBuilds(t *testing.T) {
	h, tokens := buildsAQLWorld(t)
	admin := basic("admin", "pw")
	rec := do(t, h, http.MethodPost, aqlURL+"?compact=true", admin, `builds.find({"name":"tool"})`)
	want := `{"results":[{"build.created":"2026-01-01T01:00:00.000Z","build.created_by":"ci",` +
		`"build.name":"tool","build.number":"1","build.repo":"artifactory-build-info",` +
		`"build.started":"2026-01-01T00:02:00.000Z","build.url":"https://ci/tool"}],` +
		`"range":{"start_pos":0,"end_pos":1,"total":1}}`
	if rec.Code != http.StatusOK || rec.Body.String() != want {
		t.Fatalf("builds row %d\n%s\nwant\n%s", rec.Code, rec.Body, want)
	}
	rec = do(t, h, http.MethodPost, aqlURL+"?compact=true", admin, `build.promotions.find()`)
	want = `{"results":[{"build.promotion.created":"2026-01-01T02:00:00.000Z",` +
		`"build.promotion.created_by":"admin","build.promotion.repo":"libs-release",` +
		`"build.promotion.status":"released","build.promotion.user":"jenkins"}],` +
		`"range":{"start_pos":0,"end_pos":1,"total":1}}`
	if rec.Code != http.StatusOK || rec.Body.String() != want {
		t.Fatalf("promotions row %d\n%s\nwant\n%s", rec.Code, rec.Body, want)
	}
	// The JFrog CLI's build search: the item a run produced, by the run's
	// name and number together.
	rows, _ := aqlRows(t, &itemWorld{t: t, h: h}, "admin",
		`items.find({"$or":[{"$and":[{"artifact.module.build.name":"tool",`+
			`"artifact.module.build.number":"1"}]}]}).include("repo","path","name")`)
	if !slices.Equal(rows, []string{"libs-local/./app.jar"}) {
		t.Fatalf("build artifacts %q", rows)
	}

	const named = `builds.find().include("name","number","repo")`
	scoped := bearerFor(t, tokens, "build:artifactory-build-info/**:r")
	// The defaults carry name, number and repo; an include must name them.
	wantStatus(t, do(t, h, http.MethodPost, aqlURL, scoped,
		`builds.find().include("name","number")`), http.StatusBadRequest)
	// Rows are the runs dev's build permission covers: app/**.
	if rows, _ := buildRows(t, h, scoped, named); !slices.Equal(rows, []string{"app/1", "app/2"}) {
		t.Fatalf("scoped builds %q", rows)
	}
	// The token's own pattern narrows that, on the document path.
	one := bearerFor(t, tokens, "build:artifactory-build-info/app/1-*:r")
	if rows, _ := buildRows(t, h, one, named); !slices.Equal(rows, []string{"app/1"}) {
		t.Fatalf("narrowed builds %q", rows)
	}
	// Promotions are an administrator's to query: 7.184.0 answers anyone else
	// 200 without rows, whatever runs the token covers.
	for _, query := range []string{`build.promotions.find()`, `build.promotions.find().include("status","build.number")`} {
		for name, as := range map[string]map[string]string{"one run": one, "every run": scoped} {
			rec = do(t, h, http.MethodPost, aqlURL+"?compact=true", as, query)
			if want := `{"results":[],"range":{"start_pos":0,"end_pos":0,"total":0}}`; rec.Code != http.StatusOK || rec.Body.String() != want {
				t.Fatalf("%s by a token of %s: %d %s, want %s", query, name, rec.Code, rec.Body, want)
			}
		}
	}
	// A query that does not parse is refused before that.
	wantStatus(t, do(t, h, http.MethodPost, aqlURL, one, `build.promotions.find().include("nope")`), http.StatusBadRequest)
	// A build scope reaches no artifact.
	rows, _ = aqlRows(t, &itemWorld{t: t, h: h}, "", `items.find().include("repo","path","name")`,
		"Authorization", scoped["Authorization"])
	if len(rows) != 0 {
		t.Fatalf("a build-scoped token read items %q", rows)
	}

	// The limit applies before permission filtering; a scan factor reads
	// ahead.
	desc := named + `.sort({"$desc":["name"]}).limit(1)`
	if rows, _ := buildRows(t, h, scoped, desc); len(rows) != 0 {
		t.Fatalf("limit before filtering %q", rows)
	}
	scan := map[string]string{"Authorization": scoped["Authorization"], "scan-factor": "3"}
	if rows, _ := buildRows(t, h, scan, desc); !slices.Equal(rows, []string{"app/1"}) {
		t.Fatalf("scan factor %q", rows)
	}
}

// TestAccSearchAQLBuildsByReader: a caller with a right to read some builds
// queries the builds domain without a build-scoped token, as captured on
// JFrog 7.184.0, and sees those runs only, in the rows, their order, the
// total and the rows an include nests. A caller without such a right, and a
// token that reaches artifacts alone, get no row; a promotions query keeps
// asking for the scope.
func TestAccSearchAQLBuildsByReader(t *testing.T) {
	h, tokens := buildsAQLWorld(t, func(c *Config) {
		ctx := context.Background()
		for _, name := range []string{"nobody", "one"} {
			if err := c.Store.Users().Create(ctx, accesstest.User{Name: name, PasswordHash: cheapHash}); err != nil {
				t.Fatal(err)
			}
		}
		if err := c.Store.Permissions().Create(ctx, accesstest.Permission{
			Name: "one-run", Resources: map[api.ResourceType]accesstest.Resource{
				api.ResourceBuild: {
					Actions: accesstest.Grants{Users: map[string]api.Actions{"one": api.ActionRead}},
					Targets: map[string]accesstest.Target{
						"artifactory-build-info": {Include: []string{"app/2-*"}},
					},
				},
			},
		}); err != nil {
			t.Fatal(err)
		}
	})
	const named = `builds.find().include("name","number","repo")`
	dev, one, nobody := basic("dev", "pw"), basic("one", "pw"), basic("nobody", "pw")
	for _, c := range []struct {
		name     string
		as       map[string]string
		query    string
		expected []string
	}{
		{"reader of app", dev, named, []string{"app/1", "app/2"}},
		{"default fields", dev, `builds.find()`, []string{"app/1", "app/2"}},
		{"sorted", dev, named + `.sort({"$desc":["number"]})`, []string{"app/2", "app/1"}},
		{"limited", dev, `builds.find({"name":"app"}).include("name","number","repo").sort({"$asc":["number"]}).limit(1)`, []string{"app/1"}},
		{"a run it may not read, by name", dev, `builds.find({"name":"tool"}).include("name","number","repo")`, []string{}},
		{"reader of one run", one, named, []string{"app/2"}},
		{"no right", nobody, named, []string{}},
		{"ordinary token", bearerFor(t, tokens, "applied-permissions/user"), named, []string{"app/1", "app/2"}},
		{"build scope", bearerFor(t, tokens, "build:artifactory-build-info/app/1-*:r"), named, []string{"app/1"}},
		{"artifact scope alone", bearerFor(t, tokens, "artifact:libs-local/**:r"), named, []string{}},
	} {
		rows, rng := buildRows(t, h, c.as, c.query)
		if !slices.Equal(rows, c.expected) {
			t.Errorf("%s: %q, want %q", c.name, rows, c.expected)
		}
		if total, _ := rng["total"].(float64); int(total) != len(c.expected) || rng["notification"] != nil {
			t.Errorf("%s: range %v, want a total of %d", c.name, rng, len(c.expected))
		}
	}

	// An include nests the jar for a caller who may read it, and leaves it
	// out for one who may read the run alone.
	const related = `builds.find().include("name","number","repo","module.artifact.item.repo")`
	for _, c := range []struct {
		name     string
		as       map[string]string
		hasNamed bool
	}{{"reader of the jar", dev, true}, {"reader of the run alone", one, false}} {
		rec := do(t, h, http.MethodPost, aqlURL, c.as, related)
		wantStatus(t, rec, http.StatusOK)
		if body := rec.Body.String(); strings.Contains(body, "libs-local") != c.hasNamed || strings.Contains(body, "tool") {
			t.Errorf("%s: an include nests %s", c.name, body)
		}
	}

	// Without repo a row cannot be checked.
	rec := do(t, h, http.MethodPost, aqlURL, dev, `builds.find().include("name","number")`)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "name, number and repo") {
		t.Errorf("without repo: %d %s", rec.Code, rec.Body)
	}
	rec = do(t, h, http.MethodPost, aqlURL, dev, `build.promotions.find()`)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "build:") {
		t.Errorf("promotions without the scope: %d %s", rec.Code, rec.Body)
	}
	wantStatus(t, do(t, h, http.MethodPost, aqlURL, nil, named), http.StatusUnauthorized)
}

func TestAccSearchAQLBuildsCap(t *testing.T) {
	h, _ := buildsAQLWorld(t, func(c *Config) { c.AQL.MaxResults = 2 })
	rows, rng := buildRows(t, h, basic("admin", "pw"), `builds.find()`)
	if len(rows) != 2 || rng["notification"] != aqlTrimmed {
		t.Fatalf("capped builds %q %v", rows, rng)
	}
	rows, rng = buildRows(t, h, basic("admin", "pw"), `builds.find().limit(2)`)
	if len(rows) != 2 || rng["notification"] != nil {
		t.Fatalf("a limit within the cap %q %v", rows, rng)
	}
}
