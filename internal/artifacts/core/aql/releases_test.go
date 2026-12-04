package aql

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	releasesapi "github.com/weaveplatform/artifactweave/internal/releases/api"
)

// fakeBundles is a BundleReader over fixed rows, two per window so that
// LoadReleases pages. missing names versions whose artifacts read
// ErrNotFound, as a version deleted after its listing does; fail fails
// every read.
type fakeBundles struct {
	rows    []releasesapi.ReleaseRow
	arts    map[string][]releasesapi.ReleaseArtifactRow
	missing map[string]bool
	fail    error
	reads   int
}

func (f *fakeBundles) Releases(_ context.Context, after string, _ int) ([]releasesapi.ReleaseRow, string, error) {
	if f.fail != nil {
		return nil, "", f.fail
	}
	from := 0
	if after != "" {
		from, _ = strconv.Atoi(after)
	}
	to := min(from+2, len(f.rows))
	next := ""
	if to < len(f.rows) {
		next = strconv.Itoa(to)
	}
	return f.rows[from:to], next, nil
}

func (f *fakeBundles) ReleaseArtifacts(_ context.Context, name, version string) ([]releasesapi.ReleaseArtifactRow, error) {
	f.reads++
	if f.missing[name+"/"+version] {
		return nil, kernel.ErrNotFound
	}
	if f.fail != nil {
		return nil, f.fail
	}
	return f.arts[name+"/"+version], nil
}

// corpusSearch is an ItemSearch over a corpus's items; searches counts
// the searches made.
type corpusSearch struct {
	c        *Corpus
	searches int
	fail     error
}

func (s *corpusSearch) Search(_ context.Context, q *Query, o Options) ([]Hit, error) {
	s.searches++
	if s.fail != nil {
		return nil, s.fail
	}
	return SelectItems(q, o, s.c), nil
}

var releaseAt = time.Date(2026, 3, 4, 5, 6, 7, 890_000_000, time.UTC)

// releaseFixture holds app/1.0 (a stored source version kept from
// retention), app/2.0 (a source version still storing) and lib/1.0 (a
// received version), with their artifacts, and the items at two of the
// paths: the stored copy of app/1.0's a.jar and lib/1.0's placed file.
func releaseFixture() (*fakeBundles, *corpusSearch) {
	rd := &fakeBundles{
		rows: []releasesapi.ReleaseRow{
			{
				Name: "app", Version: "1.0", Status: "COMPLETE", Created: releaseAt, Signature: "sig1",
				Type: "SOURCE", StoringRepo: "release-bundles", Keep: 1,
			},
			{
				Name: "app", Version: "2.0", Status: "IN_PROGRESS", Created: releaseAt.Add(time.Hour),
				Signature: "sig2", Type: "SOURCE", StoringRepo: "release-bundles",
			},
			{
				Name: "lib", Version: "1.0", Status: "COMPLETE", Created: releaseAt.Add(-time.Hour),
				Signature: "sig3", Type: "TARGET", SourceServiceID: "jfrt@source",
			},
		},
		arts: map[string][]releasesapi.ReleaseArtifactRow{
			"app/1.0": {
				{Path: "release-bundles/app/1.0/libs/a.jar", SHA256: "aa"},
				{Path: "release-bundles/app/1.0/libs/b.jar", SHA256: "bb"},
			},
			"app/2.0": {{Path: "release-bundles/app/2.0/libs/a.jar", SHA256: "aa"}},
			"lib/1.0": {{Path: "bad", SHA256: "dd"}, {Path: "prod/lib.jar", SHA256: "cc"}},
		},
	}
	items := &corpusSearch{c: &Corpus{Items: []Hit{
		{
			Item: model.Item{
				ID: 1, RepoKey: "release-bundles", Path: "app/1.0/libs", Name: "a.jar", Size: 3,
				Actual: kernel.Checksums{SHA1: "s1"},
			},
			Properties: model.Properties{"release": {"1.0"}},
		},
		{Item: model.Item{ID: 2, RepoKey: "prod", Path: kernel.RootPath, Name: "lib.jar", Size: 4}},
		{Item: model.Item{ID: 3, RepoKey: "other", Path: kernel.RootPath, Name: "x.jar", Size: 5}},
	}}}
	return rd, items
}

// runRelease parses src, loads the fixture and returns the rendered body.
func runRelease(t *testing.T, src string, o Options, opt Nesting) string {
	t.Helper()
	rd, items := releaseFixture()
	q := mustParse(t, src)
	c, err := q.LoadReleases(t.Context(), rd, items)
	if err != nil {
		t.Fatal(err)
	}
	hits := SelectReleases(q, o, c)
	related, err := q.NestReleases(t.Context(), c, opt, hits)
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(q.ReleaseResponse(hits).WithRelated(related))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestUnitReleaseDomainsParse: both domains parse as find queries with the
// reference's fields; their default output is every field, in render
// order.
func TestUnitReleaseDomainsParse(t *testing.T) {
	for src, want := range map[string]Domain{
		`releases.find()`:          DomainReleases,
		`release_artifacts.find()`: DomainReleaseArtifacts,
	} {
		q := mustParse(t, src)
		if q.Domain != want || q.Domain.String() != src[:len(src)-len(".find()")] || !q.Domain.Releases() {
			t.Errorf("%s: domain %v", src, q.Domain)
		}
	}
	if DomainBuilds.Releases() || DomainItems.Releases() {
		t.Fatal("builds or items read as release domains")
	}
	got := mustParse(t, `releases.find()`).Fields()
	if want := []Field{
		"created", "keep", "name", "signature", "source_service_id", "status", "storing_repo", "type",
		"version",
	}; !slices.Equal(got, want) {
		t.Fatalf("release default fields %v", got)
	}
	if got := mustParse(t, `release_artifacts.find().include("path")`).Fields(); !slices.Equal(got, []Field{"path"}) {
		t.Fatalf("release artifact fields %v", got)
	}
	if got := mustParse(t, `releases.find().include("version","name")`).Fields(); !slices.Equal(got, []Field{"name", "version"}) {
		t.Fatalf("release include order %v", got)
	}
}

// TestUnitReleaseDomainsParseErrors: unknown fields and paths, properties,
// statistics and other domains' fields are refused with the errors the
// other domains give them; no path steps on from a release row.
func TestUnitReleaseDomainsParseErrors(t *testing.T) {
	for src, want := range map[string]error{
		`releases.find({"nosuch":"a"})`:                                        ErrSyntax,
		`releases.find({"path":"a"})`:                                          ErrSyntax,
		`releases.find({"keep":"one"})`:                                        ErrSyntax,
		`releases.find({"created":"yesterday"})`:                               ErrSyntax,
		`releases.find({"@k":"v"})`:                                            ErrSyntax,
		`releases.find({"$msp":[{"@k":"v"}]})`:                                 ErrSyntax,
		`releases.find({"release_artifact.@k":"v"})`:                           ErrSyntax,
		`releases.find({"release_artifact.item.stat.downloads":1})`:            ErrUnsupported,
		`releases.find({"release_artifact.item.artifact.name":"a"})`:           ErrSyntax,
		`release_artifacts.find({"name":"a"})`:                                 ErrSyntax,
		`release_artifacts.find({"release.nosuch":"a"})`:                       ErrSyntax,
		`releases.find().include("nosuch")`:                                    ErrUnsupported,
		`releases.find().include("release_artifact.nosuch")`:                   ErrUnsupported,
		`releases.find().include("release_artifact.item.artifact")`:            ErrUnsupported,
		`releases.find().include("release_artifact.@k")`:                       ErrUnsupported,
		`releases.find().include("@k")`:                                        ErrUnsupported,
		`releases.find().sort({"$asc":["path"]})`:                              ErrUnsupported,
		`releases.find().include("name").sort({"$asc":["version"]})`:           ErrInvalid,
		`items.find({"artifact.item.release_artifact.item.name":"a"})`:         ErrSyntax,
		`items.find({"artifact.item.release_artifact.@k":"a"})`:                ErrSyntax,
		`items.find({"release_artifact.item.name":"a"})`:                       ErrSyntax,
		`items.find({"release_artifact.release.release_artifact.p":1})`:        ErrSyntax,
		`items.find().include("release_artifact.item.name")`:                   ErrUnsupported,
		`items.find({"release_artifact.@k":"a"})`:                              ErrSyntax,
		`builds.find({"module.artifact.item.release_artifact.path":1})`:        ErrSyntax,
		`builds.find({"module.artifact.item.release_artifact.item.name":"a"})`: ErrSyntax,
		`builds.find().include("module.artifact.item.release_artifact.item")`:  ErrUnsupported,
	} {
		if _, err := Parse(src); !errors.Is(err, want) {
			t.Errorf("Parse(%.70s) = %v, want %v", src, err, want)
		}
	}
	if err := UnsupportedDomain("releases"); !errors.Is(err, ErrUnsupported) ||
		err.Error() != "aql: unsupported: the releases domain (items, builds, build.promotions and properties.update are served)" {
		t.Fatalf("UnsupportedDomain = %v", err)
	}
}

// TestUnitReleasesFind: releases.find renders each version's fields under
// "release.", alphabetically, leaving out empty texts; without a sort they
// order by created.
func TestUnitReleasesFind(t *testing.T) {
	got := runRelease(t, `releases.find({"name":"app"})`, Options{}, Nesting{})
	want := `{"results":[` +
		`{"release.created":"2026-03-04T05:06:07.890Z","release.keep":1,"release.name":"app",` +
		`"release.signature":"sig1","release.status":"COMPLETE","release.storing_repo":"release-bundles",` +
		`"release.type":"SOURCE","release.version":"1.0"},` +
		`{"release.created":"2026-03-04T06:06:07.890Z","release.keep":0,"release.name":"app",` +
		`"release.signature":"sig2","release.status":"IN_PROGRESS","release.storing_repo":"release-bundles",` +
		`"release.type":"SOURCE","release.version":"2.0"}],` +
		`"range":{"start_pos":0,"end_pos":2,"total":2}}`
	if got != want {
		t.Fatalf("releases.find\n got %s\nwant %s", got, want)
	}
	got = runRelease(t, `releases.find({"type":"TARGET"}).include("name","source_service_id")`, Options{}, Nesting{})
	if want := `{"results":[{"release.name":"lib","release.source_service_id":"jfrt@source"}],` +
		`"range":{"start_pos":0,"end_pos":1,"total":1}}`; got != want {
		t.Fatalf("target\n got %s\nwant %s", got, want)
	}
}

// names lists the hits' name/version[/path].
func names(hits []ReleaseHit) []string {
	out := make([]string, len(hits))
	for i, h := range hits {
		out[i] = h.Name() + "/" + h.Version()
		if p := h.Path(); p != "" {
			out[i] += ":" + p
		}
	}
	return out
}

// TestUnitSelectReleases: criteria with the comparison operators, $match,
// times, numbers and relation paths, sorting, offset and limit work on both
// domains as on builds, and the cap trims a query's own limit.
func TestUnitSelectReleases(t *testing.T) {
	now := releaseAt.Add(2 * time.Hour)
	cases := []struct {
		src  string
		o    Options
		want []string
	}{
		{`releases.find()`, Options{}, []string{"lib/1.0", "app/1.0", "app/2.0"}},
		{`releases.find({"name":{"$match":"a*"}})`, Options{}, []string{"app/1.0", "app/2.0"}},
		{`releases.find({"name":{"$nmatch":"a*"}})`, Options{}, []string{"lib/1.0"}},
		{`releases.find({"version":{"$gt":"1.0"}})`, Options{}, []string{"app/2.0"}},
		{`releases.find({"keep":1})`, Options{}, []string{"app/1.0"}},
		{`releases.find({"keep":{"$lt":1}})`, Options{}, []string{"lib/1.0", "app/2.0"}},
		{`releases.find({"created":{"$gte":"2026-03-04T05:06:07.890Z"}})`, Options{}, []string{"app/1.0", "app/2.0"}},
		{`releases.find({"created":{"$before":"90minutes"}})`, Options{Now: now}, []string{"lib/1.0", "app/1.0"}},
		{`releases.find({"created":{"$last":"90minutes"}})`, Options{Now: now}, []string{"app/2.0"}},
		{`releases.find({"$or":[{"status":"IN_PROGRESS"},{"type":"TARGET"}]})`, Options{}, []string{"lib/1.0", "app/2.0"}},
		{`releases.find().sort({"$desc":["name","version"]})`, Options{}, []string{"lib/1.0", "app/2.0", "app/1.0"}},
		{`releases.find().sort({"$asc":["keep"]})`, Options{}, []string{"lib/1.0", "app/2.0", "app/1.0"}},
		{`releases.find().sort({"$desc":["created"]}).offset(1).limit(1)`, Options{}, []string{"app/1.0"}},
		{`releases.find().limit(5)`, Options{Max: 2}, []string{"lib/1.0", "app/1.0"}},
		{`releases.find({"release_artifact.path":{"$match":"prod/*"}})`, Options{}, []string{"lib/1.0"}},
		{`releases.find({"release_artifact.item.name":"a.jar"})`, Options{}, []string{"app/1.0"}},
		{`releases.find({"release_artifact.item.@release":"1.0"})`, Options{}, []string{"app/1.0"}},
		{
			`releases.find({"$or":[{"release_artifact.item.size":4},{"version":"2.0"}]})`,
			Options{},
			[]string{"lib/1.0", "app/2.0"},
		},
		{
			`release_artifacts.find({"release.name":"app","release.version":"1.0"})`,
			Options{},
			[]string{"app/1.0:release-bundles/app/1.0/libs/a.jar", "app/1.0:release-bundles/app/1.0/libs/b.jar"},
		},
		{
			`release_artifacts.find({"path":{"$match":"*/a.jar"}}).sort({"$desc":["path"]})`,
			Options{},
			[]string{"app/2.0:release-bundles/app/2.0/libs/a.jar", "app/1.0:release-bundles/app/1.0/libs/a.jar"},
		},
		{
			`release_artifacts.find({"item.size":{"$gte":3}}).limit(1)`,
			Options{},
			[]string{"lib/1.0:prod/lib.jar"},
		},
		{
			`release_artifacts.find({"item.release_artifact.release.type":"TARGET","release.name":"lib"})`,
			Options{},
			[]string{"lib/1.0:prod/lib.jar"},
		},
		{`release_artifacts.find().offset(4)`, Options{}, []string{"app/2.0:release-bundles/app/2.0/libs/a.jar"}},
	}
	for _, tc := range cases {
		rd, items := releaseFixture()
		q := mustParse(t, tc.src)
		c, err := q.LoadReleases(t.Context(), rd, items)
		if err != nil {
			t.Fatalf("%s: %v", tc.src, err)
		}
		if got := names(SelectReleases(q, tc.o, c)); !slices.Equal(got, tc.want) {
			t.Errorf("%s\n got %v\nwant %v", tc.src, got, tc.want)
		}
	}
}

// TestUnitLoadReleasesReadsOnlyWhatTheQueryReaches: a releases query that
// reaches no artifact reads none, and one that reaches no item searches
// none; one that reaches items searches them in batches. A version deleted
// before its artifacts are read is left out, and the reader's and the
// search's failures are the load's.
func TestUnitLoadReleasesReadsOnlyWhatTheQueryReaches(t *testing.T) {
	rd, items := releaseFixture()
	if _, err := mustParse(t, `releases.find({"name":"app"})`).LoadReleases(t.Context(), rd, items); err != nil {
		t.Fatal(err)
	}
	if rd.reads != 0 || items.searches != 0 {
		t.Fatalf("plain releases read %d artifact lists, %d searches", rd.reads, items.searches)
	}
	q := mustParse(t, `release_artifacts.find()`)
	if _, err := q.LoadReleases(t.Context(), rd, items); err != nil || rd.reads != 3 || items.searches != 0 {
		t.Fatalf("artifacts: err %v, %d reads, %d searches", err, rd.reads, items.searches)
	}
	q = mustParse(t, `releases.find().include("release_artifact.item.name")`)
	if _, err := q.LoadReleases(t.Context(), rd, items); err != nil || items.searches != 1 {
		t.Fatalf("items: err %v, %d searches", err, items.searches)
	}
	// More paths than a batch take more searches.
	big := releaseFixture
	rd, items = big()
	for i := range releaseItemBatch + 1 {
		rd.arts["app/2.0"] = append(rd.arts["app/2.0"], releasesapi.ReleaseArtifactRow{Path: fmt.Sprintf("r/f%d", i)})
	}
	c, err := mustParse(t, `release_artifacts.find({"item.name":"a.jar"})`).LoadReleases(t.Context(), rd, items)
	if err != nil || items.searches != 2 || len(c.Items) != 2 {
		t.Fatalf("batches: err %v, %d searches, %d items", err, items.searches, len(c.Items))
	}
	rd, items = releaseFixture()
	rd.missing = map[string]bool{"app/2.0": true}
	q = mustParse(t, `release_artifacts.find()`)
	c, err = q.LoadReleases(t.Context(), rd, items)
	if err != nil {
		t.Fatal(err)
	}
	if got := names(SelectReleases(q, Options{}, c)); len(got) != 4 {
		t.Fatalf("a deleted version's artifacts listed: %v", got)
	}
	boom := errors.New("boom")
	rd.fail = boom
	if _, err := mustParse(t, `releases.find()`).LoadReleases(t.Context(), rd, items); !errors.Is(err, boom) {
		t.Fatalf("listing failure = %v", err)
	}
	rd.missing = nil
	rd.rows = nil
	rd.fail = nil
	rd.rows = []releasesapi.ReleaseRow{{Name: "x", Version: "1"}}
	rd.arts = nil
	failing := &fakeArtifactsFail{fakeBundles: rd, err: boom}
	if _, err := mustParse(t, `release_artifacts.find()`).LoadReleases(t.Context(), failing, items); !errors.Is(err, boom) {
		t.Fatalf("artifacts failure = %v", err)
	}
	rd, items = releaseFixture()
	items.fail = boom
	if _, err := mustParse(t, `release_artifacts.find({"item.name":"a"})`).LoadReleases(t.Context(), rd, items); !errors.Is(err, boom) {
		t.Fatalf("item search failure = %v", err)
	}
}

// fakeArtifactsFail lists its versions and fails every artifact read.
type fakeArtifactsFail struct {
	*fakeBundles
	err error
}

func (f *fakeArtifactsFail) ReleaseArtifacts(context.Context, string, string) ([]releasesapi.ReleaseArtifactRow, error) {
	return nil, f.err
}

// TestUnitNestReleases: an include of related domains nests their rows
// under 6.20's keys, a release artifact's path as
// "release_artifact.repo_path"; a nested item is left out when the caller
// may not see it, and a release_artifacts query renders its own rows the
// same way.
func TestUnitNestReleases(t *testing.T) {
	got := runRelease(t,
		`releases.find({"name":"app","version":"1.0"}).include("name","release_artifact.path","release_artifact.item.name")`,
		Options{}, Nesting{})
	want := `{"results":[{"release.name":"app","releaseBundleFiles":[` +
		`{"release_artifact.repo_path":"release-bundles/app/1.0/libs/a.jar","items":[{"name":"a.jar"}]},` +
		`{"release_artifact.repo_path":"release-bundles/app/1.0/libs/b.jar"}]}],` +
		`"range":{"start_pos":0,"end_pos":1,"total":1}}`
	if got != want {
		t.Fatalf("nested\n got %s\nwant %s", got, want)
	}
	hidden := Nesting{ItemVisible: func(model.Item) bool { return false }}
	got = runRelease(t, `release_artifacts.find({"release.name":"lib"}).include("path","item","release.name")`,
		Options{}, hidden)
	want = `{"results":[` +
		`{"release_artifact.repo_path":"bad","releaseBundles":[{"release.name":"lib"}]},` +
		`{"release_artifact.repo_path":"prod/lib.jar","releaseBundles":[{"release.name":"lib"}]}],` +
		`"range":{"start_pos":0,"end_pos":2,"total":2}}`
	if got != want {
		t.Fatalf("hidden item\n got %s\nwant %s", got, want)
	}
	got = runRelease(t, `release_artifacts.find({"release.name":"lib","path":"prod/lib.jar"}).include("path","item.size","item.@*")`,
		Options{}, Nesting{})
	if want := `{"results":[{"release_artifact.repo_path":"prod/lib.jar","items":[{"size":4}]}],` +
		`"range":{"start_pos":0,"end_pos":1,"total":1}}`; got != want {
		t.Fatalf("item fields\n got %s\nwant %s", got, want)
	}
	got = runRelease(t, `release_artifacts.find({"path":"prod/lib.jar"}).include("path","item.release_artifact.release.keep")`,
		Options{}, Nesting{})
	if want := `{"results":[{"release_artifact.repo_path":"prod/lib.jar",` +
		`"items":[{"releaseBundleFiles":[{"releaseBundles":[{"release.keep":0}]}]}]}],` +
		`"range":{"start_pos":0,"end_pos":1,"total":1}}`; got != want {
		t.Fatalf("back to the release\n got %s\nwant %s", got, want)
	}
	if r, err := mustParse(t, `releases.find()`).NestReleases(t.Context(), &Corpus{}, Nesting{}, nil); err != nil || r.holders != nil {
		t.Fatalf("no include nests %v, %v", r, err)
	}
}

// TestUnitReleaseItemAt: a release artifact names an item by its stored
// <repo>/<path>; a cached item or a root is no release artifact's.
func TestUnitReleaseItemAt(t *testing.T) {
	for it, want := range map[model.Item]string{
		{RepoKey: "r", Path: "a/b", Name: "c"}:             "r/a/b/c",
		{RepoKey: "r", Path: kernel.RootPath, Name: "c"}:   "r/c",
		{RepoKey: "r", Path: "a", Name: "c", Cached: true}: "",
		model.RootItem("r", false):                         "",
	} {
		if got, ok := itemAt(it); got != want || ok != (want != "") {
			t.Errorf("itemAt(%+v) = %q, %v", it, got, ok)
		}
	}
}
