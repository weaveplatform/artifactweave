package swift

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/aql"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/format"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/virtual"
)

func TestUnitSwiftRepositoryURLsOfMetadata(t *testing.T) {
	long := "https://git.example/" + strings.Repeat("u", model.PropertyValueMax)
	many := make([]string, maxRepositoryURLs+5)
	for i := range many {
		many[i] = fmt.Sprintf("https://git.example/%03d.git", i)
	}
	manyJSON, err := json.Marshal(map[string][]string{"repositoryURLs": many})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name     string
		metadata []string
		want     []string
		ok       bool
	}{
		{"none", nil, nil, true},
		{"no URLs", []string{`{"description":"x"}`}, nil, true},
		{"sorted, each once", []string{`{"repositoryURLs":["b","a","b"]}`}, []string{"a", "b"}, true},
		{"another case of the field", []string{`{"repositoryurls":["a"]}`}, nil, true},
		{"not a list", []string{`{"repositoryURLs":"a"}`}, nil, true},
		{
			"values no lookup can find",
			[]string{`{"repositoryURLs":[7,null,{},""," ","*","a\u0000b","` + long + `","a"]}`},
			[]string{"a"},
			true,
		},
		{"more than a release keeps", []string{string(manyJSON)}, many[:maxRepositoryURLs], true},
		{"malformed", []string{`{"repositoryURLs":["a"`}, nil, false},
		{"null", []string{`null`}, nil, false},
		{"two values", []string{`{}`, `{"repositoryURLs":["a"]}`}, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := repositoryURLs(tc.metadata)
			if ok != tc.ok || !slices.Equal(got, tc.want) {
				t.Fatalf("repositoryURLs = %v, %v; want %v, %v", got, ok, tc.want, tc.ok)
			}
		})
	}
}

// A write's own value for the derived property is replaced, and the
// caller's map is not changed.
func TestUnitSwiftWriteTakesRepositoryURLsFromItsMetadata(t *testing.T) {
	sent := model.Properties{
		MetadataProperty: {`{"repositoryURLs":["a"]}`}, RepositoryURLProperty: {"forged"}, "team": {"core"},
	}
	got := withRepositoryURLs(sent)
	if !slices.Equal(got[RepositoryURLProperty], []string{"a"}) || !slices.Equal(got["team"], []string{"core"}) ||
		!slices.Equal(sent[RepositoryURLProperty], []string{"forged"}) {
		t.Fatalf("got %v from %v", got, sent)
	}
	if got := withRepositoryURLs(model.Properties{RepositoryURLProperty: {"forged"}}); len(got) != 0 {
		t.Fatalf("a value without metadata was kept: %v", got)
	}
	if got := withRepositoryURLs(nil); got != nil {
		t.Fatalf("no properties became %v", got)
	}
}

func declare(t *testing.T, st *inmem.Store, c repo.Config, p Package, url string) model.Item {
	t.Helper()
	it := swiftCoverageItem(t, st, c, p, strings.Repeat("a", 64), 1)
	if err := st.Items().SetProperties(t.Context(), it.ID,
		model.Properties{RepositoryURLProperty: {url}}, time.Now()); err != nil {
		t.Fatal(err)
	}
	return it
}

// The lookup reads past a page of releases the caller may not read, in the
// same package and in others, names a package once however many releases it
// has, and stops at its bound.
func TestUnitSwiftFindIdentifiersReadsInPages(t *testing.T) {
	st := inmem.New()
	c := *repo.Defaults(&repo.Config{Key: "swift-local", Class: repo.Local, PackageType: repo.Swift})
	const url = "https://git.example/many.git"
	for i := range lookupPage + 10 {
		declare(t, st, c, Package{Scope: "acme", Name: "Many", Version: fmt.Sprintf("1.0.%d", i)}, url)
	}
	declare(t, st, c, Package{Scope: "acme", Name: "Next", Version: "1.0.0"}, url)
	all := func(string) bool { return true }
	for _, tc := range []struct {
		name     string
		readable func(string) bool
		want     []string
	}{
		{"everything", all, []string{"acme.Many", "acme.Next"}},
		{"the last release alone", func(p string) bool { return p == "acme/Many/Many-1.0.99.zip" }, []string{"acme.Many"}},
		{"another package", func(p string) bool { return strings.HasPrefix(p, "acme/Next/") }, []string{"acme.Next"}},
		{"nothing", func(string) bool { return false }, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := FindIdentifiers(t.Context(), st.Items(), c, url, tc.readable)
			if err != nil || !slices.Equal(got, tc.want) {
				t.Fatalf("identifiers = %v, %v; want %v", got, err, tc.want)
			}
		})
	}

	const popular = "https://git.example/popular.git"
	for i := range MaxIdentifiers + 1 {
		declare(t, st, c, Package{Scope: "acme", Name: fmt.Sprintf("P%03d", i), Version: "1.0.0"}, popular)
	}
	got, err := FindIdentifiers(t.Context(), st.Items(), c, popular, all)
	if err != nil || len(got) != MaxIdentifiers || got[0] != "acme.P000" {
		t.Fatalf("%d identifiers from %q, %v", len(got), got, err)
	}
}

func TestUnitSwiftParseIdentifier(t *testing.T) {
	if p, ok := ParseIdentifier("acme.Widget"); !ok || p.Scope != "acme" || p.Name != "Widget" {
		t.Fatalf("acme.Widget: %+v, %v", p, ok)
	}
	for _, id := range []string{"", "acme", "acme.", ".Widget", "a/b.Widget", "acme.Widget.x", "acme.Wid get"} {
		if _, ok := ParseIdentifier(id); ok {
			t.Errorf("%q was accepted", id)
		}
	}
}

func TestUnitSwiftIdentifiersMergeIsABoundedUnion(t *testing.T) {
	long := make([]string, MaxIdentifiers)
	for i := range long {
		long[i] = fmt.Sprintf("acme.P%d", i)
	}
	got, err := Identifiers{}.Merge(t.Context(), []virtual.Part[[]string]{
		{Doc: []string{"acme.B", "acme.A"}}, {Doc: []string{"acme.A", "acme.C"}}, {Doc: long},
	})
	if err != nil || len(got) != MaxIdentifiers || !slices.Equal(got[:3], []string{"acme.B", "acme.A", "acme.C"}) {
		t.Fatalf("identifiers = %v, %v", got, err)
	}
}

// A reindex takes the URLs from a release whose archive no longer
// validates, as it takes its version from the index.
func TestUnitSwiftReindexDropsTheURLsOfAnInvalidArchive(t *testing.T) {
	st, blobs := inmem.New(), swiftCoverageBlobs{}
	c := *repo.Defaults(&repo.Config{Key: "swift-local", Class: repo.Local, PackageType: repo.Swift})
	it := declare(t, st, c, Package{Scope: "acme", Name: "Widget", Version: "1.0.0"}, "a")
	blobs[it.Actual.SHA256] = []byte("not a ZIP")
	if err := (Handler{}).Reindex(t.Context(), format.Env{Store: st, Blobs: blobs}, c); err != nil {
		t.Fatal(err)
	}
	props, err := st.Items().Properties(t.Context(), it.ID)
	if err != nil || len(props) != 0 {
		t.Fatalf("properties = %v, %v", props, err)
	}
}

// Annotated acts on a release archive whose derived property a change
// names, and on nothing else.
func TestUnitSwiftAnnotatedLeavesOtherChangesAlone(t *testing.T) {
	st := inmem.New()
	c := *repo.Defaults(&repo.Config{Key: "swift-local", Class: repo.Local, PackageType: repo.Swift})
	it := declare(t, st, c, Package{Scope: "acme", Name: "Widget", Version: "1.0.0"}, "a")
	env := format.Env{Store: st}
	folder := it
	folder.Folder = true
	named := format.Annotation{Removed: []string{RepositoryURLProperty}, At: time.Now()}
	for _, tc := range []struct {
		it   model.Item
		a    format.Annotation
		want int
	}{
		{it, format.Annotation{Set: model.Properties{"team": {"core"}}}, 1},
		{folder, named, 1},
		{it, named, 0},
	} {
		if err := (Handler{}).Annotated(t.Context(), env, c, tc.it, tc.a); err != nil {
			t.Fatal(err)
		}
		props, err := st.Items().Properties(t.Context(), it.ID)
		if err != nil || len(props) != tc.want {
			t.Fatalf("properties = %v, %v; want %d", props, err, tc.want)
		}
	}
}

var errFaultyItems = errors.New("items store failed")

type faultyItems struct{ port.ItemStore }

func (faultyItems) Search(context.Context, *aql.Query, aql.Options) ([]aql.Hit, error) {
	return nil, errFaultyItems
}

func (faultyItems) Properties(context.Context, int64) (model.Properties, error) {
	return nil, errFaultyItems
}

func (faultyItems) PatchProperties(
	context.Context, int64, model.Properties, []string, time.Time,
) error {
	return errFaultyItems
}

type faultyStore struct{ *inmem.Store }

func (s faultyStore) Items() port.ItemStore { return faultyItems{s.Store.Items()} }

func TestUnitSwiftIdentifiersSurfaceStoreFaults(t *testing.T) {
	c := repo.Config{Key: "swift-local", Class: repo.Local, PackageType: repo.Swift}
	env := format.Env{Store: faultyStore{inmem.New()}}
	if _, err := FindIdentifiers(t.Context(), env.Store.Items(), c, "a", nil); !errors.Is(err, errFaultyItems) {
		t.Errorf("search: %v", err)
	}
	if err := relink(t.Context(), env, model.Item{}, time.Time{}); !errors.Is(err, errFaultyItems) {
		t.Errorf("properties: %v", err)
	}
	if err := setRepositoryURLs(t.Context(), env, model.Item{}, nil, time.Time{}); !errors.Is(err, errFaultyItems) {
		t.Errorf("patch: %v", err)
	}
}
