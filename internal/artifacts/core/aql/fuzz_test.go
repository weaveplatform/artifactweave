package aql_test

import (
	"errors"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/weaveplatform/artifactweave/internal/artifacts/core/aql"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/aql/aqltest"
)

func FuzzAQLParse(f *testing.F) {
	for _, c := range append(aqltest.Cases(), aqltest.BuildCases()...) {
		if c.Query != "" {
			f.Add(c.Query)
		}
	}
	for _, src := range []string{
		"",
		" \n\t",
		`"items"`,
		`entries.find()`,
		`item.infos.find()`,
		`releases.delete()`,
		`release_artifacts.update()`,
		`widgets.find()`,
		`items.update({})`,
		`items.search()`,
		`items find()`,
		`items.find(`,
		`items.find([])`,
		`items.find({"name":"a"}`,
		`items.find() trailing`,
		`items.find()#`,
		`items.find({name:"a"})`,
		`items.find({"name" "a"})`,
		`items.find({"name":"a" "b":1})`,
		`items.find({"name":"unterminated)`,
		`items.find({"name":"bad\x"})`,
		`items.find({"size":-})`,
		`items.find({"size":1.})`,
		`items.find({"size":1e})`,
		`items.find({"size":1.5})`,
		`items.find({"size":true})`,
		`items.find({"size":{}})`,
		`items.find({"size":{"$match":"1"}})`,
		`items.find({"size":{"$bogus":1}})`,
		`items.find({"name":1})`,
		`items.find({"name":{"$before":"1d"}})`,
		`items.find({"type":"blob"})`,
		`items.find({"type":{"$gt":"file"}})`,
		`items.find({"created":"yesterday"})`,
		`items.find({"created":5})`,
		`items.find({"created":{"$last":5}})`,
		`items.find({"created":{"$last":"3fortnights"}})`,
		`items.find({"created":{"$last":"d"}})`,
		`items.find({"nosuch":"a"})`,
		`items.find({"stat.nosuch":1})`,
		`items.find({"stat.downloads":{"$gt":null}})`,
		`items.find({"stat.downloads":{"$match":"1"}})`,
		`items.find({"stat.downloaded_by":1})`,
		`items.find({"stat":1})`,
		`items.find({"archive.entry.name":"a"})`,
		`items.find({"virtual_repos":"a"})`,
		`items.find({"property.key":1})`,
		`items.find({"property.value":{"$last":"1d"}})`,
		`items.find({"$msp":[]})`,
		`items.find({"$msp":{}})`,
		`items.find({"$msp":["a"]})`,
		`items.find({"$msp":[{"name":"a"}]})`,
		`items.find({"$msp":[{"@k":1}]})`,
		`items.find({"$msp":[{"@":"a"}]})`,
		`items.find({"$rf":[]})`,
		`items.find({"$not":[]})`,
		`items.find({"$and":{}})`,
		`items.find({"$or":["a"]})`,
		`items.find({"@":"a"})`,
		`items.find({"@k":1})`,
		`items.find({"@k":{"$last":"1d"}})`,
		`items.find({"name":[1,]})`,
		`items.find({"name":nul})`,
		`items.find().include(1)`,
		`items.find().include("stat.nosuch")`,
		`items.find().sort("name")`,
		`items.find().sort({"$up":["name"]})`,
		`items.find().sort({"$asc":[]})`,
		`items.find().sort({"$asc":[1]})`,
		`items.find().sort({"$asc":["property.key"]})`,
		`items.find().limit()`,
		`items.find().limit(-1)`,
		`items.find().offset(1.5)`,
		`items.find().transitive(true)`,
		`items.find().distinct("yes")`,
		`items.find().limit(1).limit(2)`,
		`items.find().explode()`,
		`items.find().(`,
		`items.find().limit(1,`,
		`items.find().limit(1 2)`,
	} {
		f.Add(src)
	}
	const depth = 32 // parser's criteria nesting limit
	for _, n := range []int{depth + 2, 40} {
		f.Add("items.find(" + strings.Repeat(`{"$and":[`, n) + "{}" + strings.Repeat("]}", n) + ")")
	}
	f.Add("items.find(" + strings.Repeat("[", 2*depth+6) + ")")
	f.Add(strings.Repeat("x", aql.MaxLength+1))
	corpus := aqltest.Corpus()
	opts := aql.Options{Now: aqltest.Now}
	f.Fuzz(func(t *testing.T, src string) {
		q, err := aql.Parse(src)
		over := utf8.RuneCountInString(src) > aql.MaxLength
		if over && strings.TrimSpace(src) != "" && !errors.Is(err, aql.ErrTooLong) {
			t.Fatalf("overlong query did not return ErrTooLong")
		}
		if err != nil {
			if !errors.Is(err, aql.ErrEmpty) && !errors.Is(err, aql.ErrSyntax) && !errors.Is(err, aql.ErrUnsupported) && !errors.Is(err, aql.ErrInvalid) &&
				!errors.Is(err, aql.ErrTooLong) {
				t.Fatalf("unexpected Parse error: %v", err)
			}
			return
		}
		if over {
			t.Fatalf("Parse accepted an overlong query")
		}
		q.Resolve(t.Context(), aqltest.Repositories())
		_, _ = q.Compile(aql.SQLite, opts)
		_, _ = q.Compile(aql.PostgreSQL, opts)
		switch q.Domain {
		case aql.DomainItems:
			aql.SelectItems(q, opts, corpus)
		case aql.DomainBuilds, aql.DomainPromotions:
			aql.SelectBuilds(q, opts, corpus)
		case aql.DomainReleases, aql.DomainReleaseArtifacts:
			aql.SelectReleases(q, opts, corpus)
		default:
			t.Fatalf("unexpected accepted domain %v", q.Domain)
		}
	})
}
