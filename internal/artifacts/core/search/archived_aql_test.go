package search

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/artifacts/core/aql"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

type archivePages struct {
	port.ArchivedItemStore
	pages [][]model.ArchivedItem
	calls int
	err   error
}

func (s *archivePages) Items(_ context.Context, _ port.ArchivedFilter, page kernel.Page) ([]model.ArchivedItem, string, error) {
	s.calls++
	if s.err != nil {
		return nil, "", s.err
	}
	index := 0
	if page.After != "" {
		index = s.calls - 1
	}
	next := ""
	if index+1 < len(s.pages) {
		next = kernel.Cursor(string(rune('a' + index)))
	}
	if index >= len(s.pages) {
		return nil, "", nil
	}
	return s.pages[index], next, nil
}

func archiveRecord(id int64, name string, size int64) model.ArchivedItem {
	return model.ArchivedItem{ID: id, Namespace: "cold-namespace", Item: model.Item{ID: 100, RepoKey: "libs", Name: name, Size: size}}
}

func TestUnitArchiveAQLWindowsUseArchiveIdentity(t *testing.T) {
	now := time.Unix(1000, 0).UTC()
	low, high, tie := archiveRecord(1, "pkg/low", 1), archiveRecord(2, "pkg/high", 5), archiveRecord(3, "pkg/tie", 5)
	other := archiveRecord(4, "pkg/expires", 9)
	other.ExpiresAt = now.Add(-time.Microsecond)
	st := &archivePages{pages: [][]model.ArchivedItem{{low, high}, {tie, other}}}
	q := `items.find({"repo":"libs"}).sort({"$desc":["size"]}).include("name","depth","size").offset(1)`
	got, err := ArchivedAQLSearch(t.Context(), st, q, aql.Options{Now: now, Max: 1})
	if err != nil || got.Start != 1 || got.Total != 1 || got.Notification != aql.TrimmedNotification || st.calls != 2 {
		t.Fatalf("archive search envelope %+v, calls %d, error %v", got, st.calls, err)
	}
	raw, err := json.Marshal(got.Rows[0])
	if err != nil || string(raw) != `{"name":"tie","size":5,"depth":2}` {
		t.Fatalf("tied archive row %s, %v", raw, err)
	}
	st.calls = 0
	got, err = ArchivedAQLSearch(t.Context(), st, `items.find({}).offset(1).limit(1)`, aql.Options{Now: now, Max: 1})
	if err != nil || got.Start != 1 || got.Total != 1 || got.Notification != "" || st.calls != 1 {
		t.Fatalf("natural archive window %+v, calls %d, error %v", got, st.calls, err)
	}
}

func TestUnitArchiveAQLProjectsStoredPropertiesAndStats(t *testing.T) {
	at := time.Unix(2000, 0).UTC()
	first, other := archiveRecord(1, "one", 8), archiveRecord(2, "two", 12)
	first.Properties = model.Properties{"team": {"one"}, "unselected": {"internal"}}
	first.Stats = model.ItemStats{DownloadCount: 3, LastDownloaded: at.Add(-time.Second)}
	query := `items.find({"@team":"one","stat.downloads":{"$gte":3}}).include("name","@team","stat.downloads")`
	st := &archivePages{pages: [][]model.ArchivedItem{{other, first}}}
	got, err := ArchivedAQLSearch(t.Context(), st, query, aql.Options{Now: at})
	if err != nil || got.Total != 1 {
		t.Fatalf("archive stats and property selection %+v, %v", got, err)
	}
	raw, err := json.Marshal(got.Rows[0])
	if err != nil {
		t.Fatal(err)
	}
	var row struct {
		Properties []struct{ Key, Value string }
		Stats      []struct{ Downloads int }
	}
	if err := json.Unmarshal(raw, &row); err != nil {
		t.Fatal(err)
	}
	if len(row.Properties) != 1 || row.Properties[0].Key != "team" || row.Properties[0].Value != "one" ||
		len(row.Stats) != 1 || row.Stats[0].Downloads != 3 {
		t.Fatalf("archive projection %s", raw)
	}
}

func TestUnitArchiveAQLProjectsNamespaceAfterOriginalCoordinates(t *testing.T) {
	now := time.Unix(2000, 0).UTC()
	first, second := archiveRecord(2, "nested/first", 1), archiveRecord(1, "second", 1)
	first.Namespace, first.Item.RepoKey = "z-namespace", "alpha"
	second.Namespace, second.Item.RepoKey = "a-namespace", "beta"
	second.ExpiresAt = now
	for _, tc := range []struct {
		name, query string
		want        []map[string]string
	}{
		{
			"sort by original repository",
			`items.find({}).sort({"$asc":["repo","path"]}).include("repo","path","name")`,
			[]map[string]string{
				{"repo": "z-namespace/alpha", "path": "nested", "name": "first"},
				{"repo": "a-namespace/beta", "path": ".", "name": "second"},
			},
		},
		{
			"filter original repository and path",
			`items.find({"repo":"alpha","path":"nested"}).include("repo","path","name")`,
			[]map[string]string{{"repo": "z-namespace/alpha", "path": "nested", "name": "first"}},
		},
		{"prefixed filter has no match", `items.find({"repo":"z-namespace/alpha"})`, []map[string]string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := &archivePages{pages: [][]model.ArchivedItem{{second}, {first}}}
			got, err := ArchivedAQLSearch(t.Context(), store, tc.query, aql.Options{Now: now})
			if err != nil {
				t.Fatal(err)
			}
			rows, err := json.Marshal(got.Rows)
			if err != nil {
				t.Fatal(err)
			}
			var fields []map[string]string
			if err := json.Unmarshal(rows, &fields); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(fields, tc.want) {
				t.Fatalf("rows %s, want %v", rows, tc.want)
			}
		})
	}
}

func TestUnitArchiveAQLRejectsUnavailableDomainsAndErrors(t *testing.T) {
	for _, q := range []string{
		"items.find(",
		`builds.find({})`,
		`items.delete({})`,
		`items.find({"artifact.module.build.name":"hot"})`,
		`items.find({}).include("repo","path","name","virtual_repos")`,
		`items.find({"created":{"$before":"100001y"}})`,
	} {
		if _, err := ArchivedAQLSearch(t.Context(), nil, q, aql.Options{}); !errors.Is(err, kernel.ErrInvalid) {
			t.Errorf("%s should be invalid: %v", q, err)
		}
	}
	st := &archivePages{err: kernel.ErrConflict}
	if _, err := ArchivedAQLSearch(t.Context(), st, `items.find()`, aql.Options{}); !errors.Is(err, kernel.ErrConflict) {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := ArchivedAQLSearch(ctx, st, `items.find()`, aql.Options{}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestUnitArchiveAQLHeapRetainsOnlyWindow(t *testing.T) {
	q, err := parseArchivedAQL(`items.find({}).sort({"$asc":["size"]})`)
	if err != nil {
		t.Fatal(err)
	}
	rows := archiveRowHeap{query: q}
	for _, size := range []int64{7, 4, 6, 1, 2, 10, 2} {
		rows.offer(archivedAQLRow{hit: aql.Hit{Item: model.Item{Size: size}}}, 3)
	}
	slices.SortFunc(rows.values, rows.compare)
	if len(rows.values) != 3 || rows.values[0].hit.Item.Size != 1 || rows.values[2].hit.Item.Size != 2 {
		t.Fatalf("wrong heap candidates %+v", rows.values)
	}
}

// TestUnitArchiveAQLHidesEvidence: an archived evidence file is a row of
// no archive search, by its path, its repository or no criterion at all,
// and is not counted (#2781, LIFE-01a).
func TestUnitArchiveAQLHidesEvidence(t *testing.T) {
	now := time.Unix(1000, 0).UTC()
	subject := archiveRecord(1, "app/a.jar", 3)
	evidence := archiveRecord(2, ".evidence/0a/0b/slsa-1-0c.json", 7)
	for query, want := range map[string]int{
		`items.find({})`:                                   1,
		`items.find({"repo":"libs"})`:                      1,
		`items.find({"path":{"$match":".evidence*"}})`:     0,
		`items.find({"name":"slsa-1-0c.json"})`:            0,
		`items.find({}).sort({"$desc":["size"]}).limit(1)`: 1,
	} {
		st := &archivePages{pages: [][]model.ArchivedItem{{evidence, subject}}}
		got, err := ArchivedAQLSearch(t.Context(), st, query, aql.Options{Now: now})
		if err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		raw, err := json.Marshal(got.Rows)
		if err != nil {
			t.Fatal(err)
		}
		if len(got.Rows) != want || got.Total != want || strings.Contains(string(raw), "evidence") {
			t.Errorf("%s answered %s with total %d, want %d rows and no evidence", query, raw, got.Total, want)
		}
	}
}
