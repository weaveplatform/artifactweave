package aql

import (
	"path"
	"slices"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// TestUnitEvidenceExcluded: both ways a search is answered leave a
// repository's evidence folder out. Compile writes the rule beside the
// criteria of every items query, in both dialects, and SelectItems, which
// the in-memory store calls and Select wraps, passes the same rows over,
// a query that names the path included. Only the folder at the root of a
// repository's content is left out, a remote one's cache included,
// compared by case.
func TestUnitEvidenceExcluded(t *testing.T) {
	// The folder itself is the row of path "." and name ".evidence"; what
	// is below it has a path that is ".evidence" or starts ".evidence/".
	// The 10 is the length of ".evidence/".
	const rule = "(NOT ((items.path = '.' AND items.name = '.evidence') OR " +
		"items.path = '.evidence' OR substr(items.path, 1, 10) = '.evidence/'))"
	for _, d := range []Dialect{SQLite, PostgreSQL} {
		for _, src := range []string{
			`items.find()`,
			`items.find({"type":"any","path":".evidence/aa"})`,
			`items.find({"$or":[{"name":"doc.json"},{"name":".evidence"}]}).sort({"$asc":["name"]}).limit(3)`,
		} {
			q := mustParse(t, src)
			c, err := q.Compile(d, Options{})
			if err != nil {
				t.Fatal(err)
			}
			// The criteria are parenthesised, so an $or in them cannot
			// take the rule as one of its branches.
			if !strings.HasPrefix(c.Where, "(") || !strings.HasSuffix(c.Where, ") AND "+rule) {
				t.Errorf("dialect %d, %s: where\n%s\nlacks the rule\n%s", d, src, c.Where, rule)
			}
			// The rule binds no value: the placeholders are the query's.
			if n := strings.Count(c.Where+c.Tail, "?"); n != len(c.Args) {
				t.Errorf("dialect %d, %s: %d placeholders for %d values", d, src, n, len(c.Args))
			}
		}
	}
	// A build has no path: the rule is the items domain's alone.
	for _, src := range []string{`builds.find({"name":"app"})`, `build.promotions.find({"status":"released"})`} {
		c, err := mustParse(t, src).Compile(SQLite, Options{})
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(c.Where, "evidence") {
			t.Errorf("%s carries the items rule: %s", src, c.Where)
		}
	}

	var hits []Hit
	add := func(repoKey string, cached bool, full string, folder bool) {
		parent, name := path.Split(full)
		parent = strings.TrimSuffix(parent, "/")
		if parent == "" {
			parent = kernel.RootPath
		}
		it := model.Item{
			ID: int64(len(hits) + 1), RepoKey: repoKey, Cached: cached, Path: parent, Name: name, Folder: folder,
		}
		_, _, it.Depth, _ = kernel.SplitItemPath(full)
		hits = append(hits, Hit{Item: it, Properties: model.Properties{"k": {"v"}}})
	}
	add("libs-local", false, ".evidence", true)                // 1: the folder
	add("libs-local", false, ".evidence/aa", true)             // 2: a folder below it
	add("libs-local", false, ".evidence/aa/doc.json", false)   // 3: a file below it
	add("libs-local", false, ".evidence/doc.json", false)      // 4: a file in it
	add("libs-local", false, ".Evidence/doc.json", false)      // 5: another case
	add("libs-local", false, ".evidencex", false)              // 6: the name as a prefix
	add("libs-local", false, "libs/.evidence/doc.json", false) // 7: not at the root
	add("remote", true, ".evidence/doc.json", false)           // 8: a cache's, the server's as well
	add("libs-local", false, "doc.json", false)                // 9
	add("remote", true, "pkg/doc.json", false)                 // 10: a cached file
	for src, want := range map[string][]int64{
		`items.find({"type":"any"})`:                                {5, 6, 7, 9, 10},
		`items.find({"name":"doc.json"})`:                           {5, 7, 9, 10},
		`items.find({"type":"folder"})`:                             nil,
		`items.find({"type":"any","name":".evidence"})`:             nil,
		`items.find({"type":"any","path":{"$match":".evidence*"}})`: nil,
		`items.find({"path":".evidence/aa","name":"doc.json"})`:     nil,
		`items.find({"@k":"v"}).include("property")`:                {5, 6, 7, 9, 10},
		`items.find({"$or":[{"path":".evidence"},{"path":"."}]})`:   {6, 9},
		// The window counts what is left: with the folder's rows it would
		// start one row earlier and return another file.
		`items.find({"type":"any"}).sort({"$desc":["name"]}).limit(2)`:                {5, 7},
		`items.find({"depth":{"$gte":2}}).sort({"$asc":["path"]}).offset(1).limit(1)`: {7},
	} {
		q := mustParse(t, src)
		for name, got := range map[string][]Hit{
			"SelectItems": SelectItems(q, Options{}, &Corpus{Items: slices.Clone(hits)}),
			"Select":      Select(q, Options{}, slices.Clone(hits)),
		} {
			var ids []int64
			for _, h := range got {
				ids = append(ids, h.Item.ID)
			}
			if !slices.Equal(ids, want) {
				t.Errorf("%s, %s = %v, want %v", name, src, ids, want)
			}
		}
	}
}
