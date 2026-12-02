package aql

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	releasesapi "github.com/weaveplatform/artifactweave/internal/releases/api"
)

// bindItems parses src, loads the release fixture for it, binds it and
// returns the IDs of the fixture's items the bound query selects, after
// checking that both dialects compile it.
func bindItems(t *testing.T, src string) []int64 {
	t.Helper()
	rd, items := releaseFixture()
	q := mustParse(t, src)
	if !q.ReachesReleases() {
		t.Fatalf("%s reaches no release domain", src)
	}
	c, err := q.LoadReleases(t.Context(), rd, items)
	if err != nil {
		t.Fatal(err)
	}
	if items.searches != 0 {
		t.Fatalf("%s: %d item searches, want none: an items query has its items", src, items.searches)
	}
	bound, err := q.BindReleases(c, releaseAt)
	if err != nil {
		t.Fatal(err)
	}
	if bound.ReachesReleases() || !q.ReachesReleases() {
		t.Fatalf("%s: bound %v, original %v", src, bound.ReachesReleases(), q.ReachesReleases())
	}
	for _, d := range []Dialect{SQLite, PostgreSQL} {
		if _, err := bound.Compile(d, Options{}); err != nil {
			t.Fatalf("%s: compile %v: %v", src, d, err)
		}
	}
	var ids []int64
	for _, h := range SelectItems(bound, Options{Now: releaseAt}, items.c) {
		ids = append(ids, h.Item.ID)
	}
	return ids
}

// TestUnitItemsReachReleases: an items query's criteria on the release
// artifacts at an item's path and on their version select the items as a
// relation path does, with the null row of an item no artifact is at, once
// BindReleases has rewritten them for the item store.
func TestUnitItemsReachReleases(t *testing.T) {
	for _, tc := range []struct {
		src  string
		want []int64
	}{
		{`items.find({"release_artifact.release.name":"app"})`, []int64{1}},
		{`items.find({"release_artifact.release.type":"TARGET"})`, []int64{2}},
		{`items.find({"release_artifact.path":{"$match":"*"}})`, []int64{1, 2}},
		{`items.find({"release_artifact.path":{"$ne":"x"}})`, []int64{1, 2}},
		{`items.find({"release_artifact.release.keep":1,"size":3})`, []int64{1}},
		{`items.find({"release_artifact.release.keep":1,"size":4})`, nil},
		{`items.find({"release_artifact.release.created":{"$lt":"2026-03-04T05:00:00Z"}})`, []int64{2}},
		{`items.find({"$or":[{"name":"x.jar"},{"release_artifact.release.name":"lib"}]})`, []int64{2, 3}},
		{`items.find({"$or":[{"name":"x.jar"},{"release_artifact.release.name":"none"}]})`, []int64{3}},
		// One artifact row meets both criteria: app/2.0 holds a.jar's path
		// in its own folder, where no item is.
		{`items.find({"release_artifact.release.name":"app","release_artifact.release.version":"2.0"})`, nil},
		{`items.find({"release_artifact.release.name":"app","release_artifact.path":{"$match":"*/b.jar"}})`, nil},
		{`items.find({"$or":[{"release_artifact.release.name":"lib"},{"release_artifact.release.keep":1}]})`, []int64{1, 2}},
		// Build paths stay in the Joined beside the bound criteria.
		{`items.find({"release_artifact.release.name":"app","artifact.module.build.name":"b"})`, nil},
		{`items.find({"$or":[{"release_artifact.release.name":"app"},{"artifact.module.build.name":"b"}]})`, []int64{1}},
	} {
		if got := bindItems(t, tc.src); !slices.Equal(got, tc.want) {
			t.Errorf("%s = %v, want %v", tc.src, got, tc.want)
		}
	}
}

// TestUnitBindReleasesShapes: a query without release criteria binds to
// itself, its other root criteria stay where they were, and the paths of
// a group nest as a tree that the reference evaluator still reads.
func TestUnitBindReleasesShapes(t *testing.T) {
	rd, items := releaseFixture()
	q := mustParse(t, `items.find({"repo":"prod"}).include("release_artifact.path")`)
	c, err := q.LoadReleases(t.Context(), rd, items)
	if err != nil {
		t.Fatal(err)
	}
	if bound, err := q.BindReleases(c, releaseAt); err != nil || bound != q {
		t.Fatalf("an include alone = %p, %v; want the query itself", bound, err)
	}
	q = mustParse(t, `items.find({"repo":"prod","release_artifact.release.name":"lib"})`)
	bound, err := q.BindReleases(c, releaseAt)
	if err != nil {
		t.Fatal(err)
	}
	root := bound.Criteria.(And)
	if fc, ok := root[0].(*FieldCriterion); !ok || fc.Field != FieldRepo {
		t.Fatalf("bound root %#v keeps no repo criterion first", root)
	}
	if bound.joined() != nil {
		t.Fatalf("bound root %#v keeps a Joined with no path", root)
	}
	// Seventy artifacts in seventy folders: an Or of three Ors.
	many := &fakeBundles{
		rows: []releasesapi.ReleaseRow{{Name: "big", Version: "1", Status: "COMPLETE", Created: releaseAt}},
		arts: map[string][]releasesapi.ReleaseArtifactRow{},
	}
	var hits []Hit
	for i := range 70 {
		many.arts["big/1"] = append(many.arts["big/1"], releasesapi.ReleaseArtifactRow{Path: fmt.Sprintf("libs/d%d/f.jar", i)})
		hits = append(hits, Hit{Item: model.Item{ID: int64(i + 1), RepoKey: "libs", Path: fmt.Sprintf("d%d", i), Name: "f.jar"}})
	}
	hits = append(hits, Hit{Item: model.Item{ID: 9999, RepoKey: "libs", Path: "d1", Name: "g.jar"}})
	q = mustParse(t, `items.find({"release_artifact.release.name":"big"})`)
	c, err = q.LoadReleases(t.Context(), many, nil)
	if err != nil {
		t.Fatal(err)
	}
	if bound, err = q.BindReleases(c, releaseAt); err != nil {
		t.Fatal(err)
	}
	root = bound.Criteria.(And)
	depth := 0
	for n := root[len(root)-1]; ; depth++ {
		o, ok := n.(Or)
		if !ok {
			break
		}
		if len(o) > orFanOut {
			t.Fatalf("an Or of %d alternatives", len(o))
		}
		n = o[0]
	}
	if depth != 2 {
		t.Fatalf("Or depth = %d, want 2", depth)
	}
	if got := SelectItems(bound, Options{}, &Corpus{Items: hits}); len(got) != len(hits)-1 {
		t.Fatalf("selected %d items, want %d", len(got), len(hits)-1)
	}
}

// TestUnitBindReleasesLimits: more release comparisons than the answers
// hold, or more artifact paths than one statement may bind, are refused.
func TestUnitBindReleasesLimits(t *testing.T) {
	var crit []string
	for i := range 65 {
		crit = append(crit, fmt.Sprintf(`{"release_artifact.path":"p%d"}`, i))
	}
	q := mustParse(t, `items.find({"$or":[`+strings.Join(crit, ",")+`]})`)
	if _, err := q.BindReleases(&Corpus{}, releaseAt); !errors.Is(err, ErrInvalid) {
		t.Fatalf("65 comparisons = %v, want ErrInvalid", err)
	}
	rec := &releaseRec{ReleaseRow: releasesapi.ReleaseRow{Name: "big", Version: "1"}}
	for i := range MaxReleaseBindings + 1 {
		rec.artifacts = append(rec.artifacts, releasesapi.ReleaseArtifactRow{Path: fmt.Sprintf("libs/%d.jar", i)})
	}
	q = mustParse(t, `items.find({"release_artifact.release.name":"big"})`)
	if _, err := q.BindReleases(&Corpus{releases: []*releaseRec{rec}}, releaseAt); !errors.Is(err, ErrInvalid) ||
		!strings.Contains(err.Error(), "10001 release artifact paths") {
		t.Fatalf("too many paths = %v, want ErrInvalid", err)
	}
}

// TestUnitReleasePathError: the refusal names the first release field, or
// the include's path when only the include reaches a release row, with the
// text Parse returned before.
func TestUnitReleasePathError(t *testing.T) {
	for src, want := range map[string]string{
		`items.find({"name":"a","release_artifact.release.name":"x"})`: `aql: unsupported: field "release_artifact.release.name" (a domain items do not relate to)`,
		`items.find().include("release_artifact.path")`:                `aql: unsupported: field "release_artifact" (a domain items do not relate to)`,
	} {
		err := mustParse(t, src).ReleasePathError()
		if !errors.Is(err, ErrUnsupported) || err.Error() != want {
			t.Errorf("%s: %v, want %s", src, err, want)
		}
	}
}

// TestUnitCompileRefusesReleasePaths: an items query that reaches a
// release row unbound does not compile.
func TestUnitCompileRefusesReleasePaths(t *testing.T) {
	q := mustParse(t, `items.find({"release_artifact.path":"a"})`)
	if _, err := q.Compile(SQLite, Options{}); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("Compile = %v, want ErrUnsupported", err)
	}
}

// TestUnitNestItemsReleases: an items query's include nests the release
// artifacts at each item's path and their versions, under the criteria on
// the same paths, from the corpus Nesting.Releases carries.
func TestUnitNestItemsReleases(t *testing.T) {
	rd, items := releaseFixture()
	q := mustParse(t, `items.find({"release_artifact.release.name":{"$match":"*"}}).`+
		`include("name","release_artifact.path","release_artifact.release.version")`)
	c, err := q.LoadReleases(t.Context(), rd, items)
	if err != nil {
		t.Fatal(err)
	}
	bound, err := q.BindReleases(c, releaseAt)
	if err != nil {
		t.Fatal(err)
	}
	hits := SelectItems(bound.ForNesting(), Options{}, items.c)
	related, err := q.Nest(t.Context(), items.c, Nesting{Releases: c}, hits)
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(q.Response(hits).WithRelated(related))
	if err != nil {
		t.Fatal(err)
	}
	want := `{"results":[` +
		`{"name":"a.jar","releaseBundleFiles":[{"release_artifact.repo_path":"release-bundles/app/1.0/libs/a.jar",` +
		`"releaseBundles":[{"release.version":"1.0"}]}]},` +
		`{"name":"lib.jar","releaseBundleFiles":[{"release_artifact.repo_path":"prod/lib.jar",` +
		`"releaseBundles":[{"release.version":"1.0"}]}]}],` +
		`"range":{"start_pos":0,"end_pos":2,"total":2}}`
	if string(b) != want {
		t.Fatalf("nested\n got %s\nwant %s", b, want)
	}
	// Without the corpus no release row nests.
	related, err = q.Nest(t.Context(), items.c, Nesting{}, hits)
	if err != nil {
		t.Fatal(err)
	}
	if b, _ = json.Marshal(q.Response(hits).WithRelated(related)); strings.Contains(string(b), "releaseBundleFiles") {
		t.Fatalf("nested without releases: %s", b)
	}
}
