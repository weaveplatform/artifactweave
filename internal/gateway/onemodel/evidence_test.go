package onemodel_test

import (
	"fmt"
	"io"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	evidenceapi "github.com/weaveplatform/artifactweave/internal/evidence/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// evidenceTypes is research 46's table of the evidence types with its three
// definitions beside them ("GraphQL"), one member a line.
const evidenceTypes = `
Query: evidence: EvidenceQueries!
PageInfo: hasNextPage: Boolean!
PageInfo: hasPreviousPage: Boolean!
PageInfo: startCursor: Cursor
PageInfo: endCursor: Cursor
SortOrderDirection: ASC
SortOrderDirection: DESC
EvidenceSubject: fullPath: String!
EvidenceSubject: repositoryKey: String
EvidenceSubject: projectKey: String
EvidenceSubject: applicationKey: String
EvidenceSubject: path: String
EvidenceSubject: name: String
EvidenceSubject: sha256: Sha256
EvidenceSubject: entityType: String
EvidenceSubject: entityId: String
EvidenceSubject: evidenceConnection(where: EvidenceSubjectToEvidenceWhereInput, orderBy: EvidenceOrderInput, first: Int, after: Cursor): EvidenceConnection!
EvidenceQueries: getEvidenceById(id: String!, includeRevoked: Boolean = false): Evidence
EvidenceQueries: getEvidence(repositoryKey: String!, path: String!, name: String!, sha256: Sha256, includeRevoked: Boolean = false): Evidence
EvidenceQueries: searchEvidence(where: EvidenceWhereInput, first: Int, after: Cursor): EvidenceConnection!
EvidenceWhereInput: hasSubjectWith: EvidenceSubjectWhereInput!
EvidenceWhereInput: includeRevoked: Boolean = false
EvidenceSubjectWhereInput: repositoryKey: String
EvidenceSubjectWhereInput: projectKey: String
EvidenceSubjectWhereInput: applicationKey: String
EvidenceSubjectWhereInput: path: String
EvidenceSubjectWhereInput: name: String
EvidenceSubjectWhereInput: sha256: Sha256
EvidenceSubjectWhereInput: entityType: String
EvidenceSubjectWhereInput: entityId: String
EvidenceSubjectToEvidenceWhereInput: predicateCategory: String
EvidenceSubjectToEvidenceWhereInput: predicateType: String
EvidenceSubjectToEvidenceWhereInput: predicateSlug: String
EvidenceSubjectToEvidenceWhereInput: verified: Boolean
EvidenceSubjectToEvidenceWhereInput: createdBy: String
EvidenceSubjectToEvidenceWhereInput: providerId: String
EvidenceSubjectToEvidenceWhereInput: stageName: String
EvidenceSubjectToEvidenceWhereInput: createdAfter: Date
EvidenceSubjectToEvidenceWhereInput: createdBefore: Date
EvidenceSubjectToEvidenceWhereInput: includeRevoked: Boolean = false
EvidenceOrderInput: field: EvidenceOrderField!
EvidenceOrderInput: direction: SortOrderDirection! = ASC
EvidenceOrderField: CREATED_AT
EvidenceOrderField: NAME
EvidenceOrderField: PREDICATE_CATEGORY
EvidenceOrderField: PREDICATE_TYPE
EvidenceOrderField: VERIFIED
EvidenceConnection: edges: [EvidenceEdge!]
EvidenceConnection: pageInfo: PageInfo!
EvidenceConnection: totalCount: Int!
EvidenceEdge: node: Evidence
EvidenceEdge: cursor: Cursor
Evidence: evidenceId: String
Evidence: downloadPath: String
Evidence: name: String
Evidence: sha256: Sha256
Evidence: repositoryKey: String @deprecated
Evidence: path: String @deprecated
Evidence: subject: EvidenceSubject
Evidence: predicateCategory: String
Evidence: predicateType: String
Evidence: predicateSlug: String
Evidence: predicate: JSON
Evidence: createdAt: Date
Evidence: createdBy: String
Evidence: verified: Boolean
Evidence: systemEvidence: Boolean
Evidence: signingKey: EvidenceSigningKey
Evidence: providerId: String
Evidence: stageName: String
Evidence: attachments: [EvidenceAttachment!]!
Evidence: revoked: Boolean!
Evidence: revocation: EvidenceRevocation
EvidenceRevocation: revokedAt: Date
EvidenceRevocation: revokedBy: String
EvidenceAttachment: name: String!
EvidenceAttachment: sha256: Sha256!
EvidenceAttachment: type: String
EvidenceAttachment: downloadPath: String!
EvidenceSigningKey: alias: String
EvidenceSigningKey: publicKey: String
`

// introspection is the standard query graphql-js's getIntrospectionQuery
// writes, which clients and editors send whole.
const introspection = `query IntrospectionQuery {
  __schema {
    queryType { name }
    mutationType { name }
    subscriptionType { name }
    types { ...FullType }
    directives { name description locations args { ...InputValue } }
  }
}
fragment FullType on __Type {
  kind name description
  fields(includeDeprecated: true) {
    name description
    args { ...InputValue }
    type { ...TypeRef }
    isDeprecated deprecationReason
  }
  inputFields { ...InputValue }
  interfaces { ...TypeRef }
  enumValues(includeDeprecated: true) { name description isDeprecated deprecationReason }
  possibleTypes { ...TypeRef }
}
fragment InputValue on __InputValue { name description type { ...TypeRef } defaultValue }
fragment TypeRef on __Type {
  kind name
  ofType { kind name ofType { kind name ofType { kind name ofType { kind name ofType { kind name
    ofType { kind name ofType { kind name ofType { kind name ofType { kind name } } } } } } } } }
}`

func member(v any, name string) any {
	m, _ := v.(map[string]any)
	return m[name]
}

func members(v any, name string) []any {
	list, _ := member(v, name).([]any)
	return list
}

// typeName writes an introspected type reference as the schema language
// does.
func typeName(v any) string {
	switch member(v, "kind") {
	case "NON_NULL":
		return typeName(member(v, "ofType")) + "!"
	case "LIST":
		return "[" + typeName(member(v, "ofType")) + "]"
	}
	return fmt.Sprint(member(v, "name"))
}

func argument(v any) string {
	text := fmt.Sprintf("%v: %s", member(v, "name"), typeName(member(v, "type")))
	if value := member(v, "defaultValue"); value != nil {
		text += fmt.Sprint(" = ", value)
	}
	return text
}

// schemaLines asks for the whole schema and writes it one member a line, as
// evidenceTypes does, with the scalars beside it.
func schemaLines(t *testing.T) (lines, scalars []string) {
	t.Helper()
	got := ask(t, served(&fakeReader{}, nil, io.Discard), introspection, nil)
	if got["errors"] != nil {
		t.Fatalf("the standard introspection query is refused: %v", got["errors"])
	}
	schema := member(got["data"], "__schema")
	if member(schema, "mutationType") != nil || member(schema, "subscriptionType") != nil {
		t.Errorf("the schema has a mutation or a subscription: %v", schema)
	}
	for _, typ := range members(schema, "types") {
		name := fmt.Sprint(member(typ, "name"))
		if strings.HasPrefix(name, "__") {
			continue
		}
		if member(typ, "kind") == "SCALAR" {
			scalars = append(scalars, name)
		}
		for _, f := range members(typ, "fields") {
			var args []string
			for _, a := range members(f, "args") {
				args = append(args, argument(a))
			}
			list := ""
			if len(args) > 0 {
				list = "(" + strings.Join(args, ", ") + ")"
			}
			line := fmt.Sprintf("%s: %v%s: %s", name, member(f, "name"), list, typeName(member(f, "type")))
			if member(f, "isDeprecated") == true {
				line += " @deprecated"
			}
			lines = append(lines, line)
		}
		for _, f := range members(typ, "inputFields") {
			lines = append(lines, name+": "+argument(f))
		}
		for _, v := range members(typ, "enumValues") {
			lines = append(lines, fmt.Sprintf("%s: %v", name, member(v, "name")))
		}
	}
	return lines, scalars
}

// ofReleaseBundles reports whether a line of schemaLines is one of the
// release bundle queries', which TestUnitReleaseBundleSchema holds.
func ofReleaseBundles(line string) bool {
	return strings.HasPrefix(line, "ReleaseBundle") || strings.HasPrefix(line, "Query: releaseBundleVersion:")
}

// sameSchema fails for a member in one of the two lists alone.
func sameSchema(t *testing.T, page, types string, lines []string) {
	t.Helper()
	want := strings.Split(strings.TrimSpace(types), "\n")
	slices.Sort(lines)
	slices.Sort(want)
	for _, line := range lines {
		if !slices.Contains(want, line) {
			t.Errorf("not in %s: %s", page, line)
		}
	}
	for _, line := range want {
		if !slices.Contains(lines, line) {
			t.Errorf("not in the schema: %s", line)
		}
	}
}

// TestUnitEvidenceSchema: introspection gives exactly research 46's types,
// with their arguments, defaults and nullability, the four scalars and no mutation,
// and the standard introspection query is within the limits. What it gives
// of the release bundle queries is TestUnitReleaseBundleSchema's.
func TestUnitEvidenceSchema(t *testing.T) {
	lines, scalars := schemaLines(t)
	sameSchema(t, "research 46", evidenceTypes, slices.DeleteFunc(lines, ofReleaseBundles))
	for _, name := range []string{"Sha256", "JSON", "Date", "Cursor"} {
		if !slices.Contains(scalars, name) {
			t.Errorf("no scalar %s among %v", name, scalars)
		}
	}
}

func ptr[T any](v T) *T { return &v }

// TestUnitEvidenceScopes: the Query each subject filter and scope becomes,
// and the refusal of every scope a kind of subject does not take, which
// reads nothing.
func TestUnitEvidenceScopes(t *testing.T) {
	digest := hex("a")
	for _, c := range []struct {
		where string // inside hasSubjectWith
		want  evidenceapi.Query
	}{
		{`repositoryKey: "r"`, evidenceapi.Query{Repository: "r"}},
		{`repositoryKey: "r", path: ""`, evidenceapi.Query{Repository: "r", Folder: ptr("")}},
		{`repositoryKey: "r", path: "."`, evidenceapi.Query{Repository: "r", Folder: ptr("")}},
		{`repositoryKey: "r", path: "/com/acme/"`, evidenceapi.Query{Repository: "r", Folder: ptr("com/acme")}},
		{`repositoryKey: "r", name: "app.jar"`, evidenceapi.Query{Repository: "r", Name: "app.jar"}},
		{`repositoryKey: "r", sha256: "` + digest + `"`, evidenceapi.Query{Repository: "r", SHA256: digest}},
		{
			`repositoryKey: "r", path: "com", name: "app.jar", sha256: "` + digest + `", projectKey: "", entityType: null`,
			evidenceapi.Query{Repository: "r", Folder: ptr("com"), Name: "app.jar", SHA256: digest},
		},
		{
			`repositoryKey: "r", entityType: "artifact", entityId: "com/app.jar"`,
			evidenceapi.Query{Repository: "r", EntityType: "artifact", EntityID: "com/app.jar"},
		},
		{`repositoryKey: "r", entityType: "artifact"`, evidenceapi.Query{Repository: "r", EntityType: "artifact"}},
		{
			`repositoryKey: "r", entityType: "package-version", entityId: "app/versions/1"`,
			evidenceapi.Query{Repository: "r", EntityType: "package-version", EntityID: "app/versions/1"},
		},
		{`entityType: "build-version", entityId: "app/1"`, evidenceapi.Query{EntityType: "build-version", EntityID: "app/1"}},
		{
			`projectKey: "p", entityType: "build-version", entityId: "app/1/2"`,
			evidenceapi.Query{Project: "p", EntityType: "build-version", EntityID: "app/1/2"},
		},
		{`entityType: "sbom", entityId: "42"`, evidenceapi.Query{EntityType: "sbom", EntityID: "42"}},
		{`repositoryKey: "r", entityType: "sbom"`, evidenceapi.Query{Repository: "r", EntityType: "sbom"}},
		{`projectKey: "p", entityType: "sbom"`, evidenceapi.Query{Project: "p", EntityType: "sbom"}},
		{`applicationKey: "a", entityType: "sbom"`, evidenceapi.Query{Application: "a", EntityType: "sbom"}},
		{`entityType: "release-bundle-version"`, evidenceapi.Query{EntityType: "release-bundle-version"}},
		{`entityType: "release-bundle-version", entityId: null`, evidenceapi.Query{EntityType: "release-bundle-version"}},
		{
			`projectKey: "p", entityType: "release-bundle-version", entityId: "app/1.0"`,
			evidenceapi.Query{Project: "p", EntityType: "release-bundle-version", EntityID: "app/1.0"},
		},
	} {
		reader := &fakeReader{}
		h := served(reader, nil, io.Discard)
		for _, revoked := range []string{"", ", includeRevoked: null", ", includeRevoked: false", ", includeRevoked: true"} {
			c.want.IncludeRevoked = strings.HasSuffix(revoked, "true")
			reader.searches, reader.counts = nil, nil
			answers(t, h, `{ evidence { searchEvidence(where: { hasSubjectWith: { `+c.where+` }`+revoked+` }) { totalCount edges { cursor } } } }`,
				`{"data":{"evidence":{"searchEvidence":{"totalCount":0,"edges":[]}}}}`)
			if want := []evidenceapi.Query{c.want}; !reflect.DeepEqual(reader.searches, want) || !reflect.DeepEqual(reader.counts, want) {
				t.Errorf("{ %s }%s searched %+v and counted %+v, want %+v of both", c.where, revoked, reader.searches, reader.counts, c.want)
			}
		}
	}

	const (
		noArtifact = "repositoryKey must be provided for an artifact subject"
		inRepo     = "projectKey and applicationKey do not apply to a subject in a repository"
		oneKey     = "a sbom subject takes one of repositoryKey, projectKey and applicationKey"
		buildKey   = "a build-version subject takes projectKey only"
		notDigest  = "sha256 must be 64 lower-case hexadecimal characters"
		bundleKey  = `use project= (or omit for default); repo and application are not allowed for entity type \"release-bundle-version\"`
		bundleID   = "release-bundle-version entity id must be {name}/{version}"
	)
	for where, message := range map[string]string{
		``:                                    noArtifact,
		`repositoryKey: ""`:                   noArtifact,
		`projectKey: "p"`:                     noArtifact,
		`entityId: "x"`:                       noArtifact,
		`name: "app.jar"`:                     noArtifact,
		`repositoryKey: "r", projectKey: "p"`: inRepo,
		`repositoryKey: "r", applicationKey: "a"`:                            inRepo,
		`repositoryKey: "r", entityId: "x"`:                                  "entityId needs an entityType",
		`entityType: "artifact", entityId: "a"`:                              noArtifact,
		`repositoryKey: "r", entityType: "artifact", projectKey: "p"`:        inRepo,
		`entityType: "package-version"`:                                      "repositoryKey must be provided for a package-version subject",
		`repositoryKey: "r", entityType: "package-version", projectKey: "p"`: inRepo,
		`repositoryKey: "r", entityType: "build-version"`:                    buildKey,
		`applicationKey: "a", entityType: "build-version"`:                   buildKey,
		`repositoryKey: "r", projectKey: "p", entityType: "sbom"`:            oneKey,
		`repositoryKey: "r", applicationKey: "a", entityType: "sbom"`:        oneKey,
		`projectKey: "p", applicationKey: "a", entityType: "sbom"`:           oneKey,
		`applicationKey: "a", entityType: "application-version"`:             "application-version subjects are not supported before phase P25",
		`repositoryKey: "r", entityType: "release-bundle-version"`:           bundleKey,
		`applicationKey: "a", entityType: "release-bundle-version"`:          bundleKey,
		`entityType: "release-bundle-version", entityId: ""`:                 "entity id must not be empty",
		`entityType: "release-bundle-version", entityId: "app"`:              bundleID,
		`entityType: "release-bundle-version", entityId: "app/"`:             bundleID,
		`entityType: "release-bundle-version", entityId: "/1"`:               bundleID,
		`entityType: "release-bundle-version", entityId: "app/1/2"`:          bundleID,
		`repositoryKey: "r", sha256: "` + strings.ToUpper(hex("a")) + `"`:    notDigest,
		`repositoryKey: "r", sha256: ""`:                                     notDigest,
		`repositoryKey: "r", sha256: 5`:                                      notDigest,
		`repositoryKey: "r\u0000"`:                                           "repositoryKey holds a NUL character",
		`repositoryKey: "r", path: "a\u0000", name: "\u0000"`:                "name holds a NUL character",
	} {
		reader := &fakeReader{}
		answers(t, served(reader, nil, io.Discard),
			`{ evidence { searchEvidence(where: { hasSubjectWith: { `+where+` } }) { totalCount } } }`, refusedSearch(message))
		if len(reader.searches)+len(reader.counts) != 0 {
			t.Errorf("{ %s } read %+v", where, reader.searches)
		}
	}
	answers(t, served(&fakeReader{}, nil, io.Discard), `{ evidence { searchEvidence { totalCount } } }`, refusedSearch(noArtifact))
}

// TestUnitGetEvidence: the arguments name one evidence file about one
// path, and an empty one names nothing: it is null without a read, since
// the Reader takes an empty field for any value.
func TestUnitGetEvidence(t *testing.T) {
	reader := &fakeReader{records: []evidenceapi.Evidence{fullRecord()}}
	h := served(reader, nil, io.Discard)
	answers(t, h, `{ evidence { getEvidence(repositoryKey: "libs", path: "/com/app.jar", name: "s.json", sha256: "`+hex("d")+
		`", includeRevoked: true) { evidenceId } } }`, `{"data":{"evidence":{"getEvidence":{"evidenceId":"e1"}}}}`)
	want := []evidenceapi.Query{{
		Repository: "libs", Path: "com/app.jar", DocumentName: "s.json", DocumentSHA256: hex("d"), IncludeRevoked: true,
	}}
	if !reflect.DeepEqual(reader.searches, want) || reader.pages[0].Limit != 1 {
		t.Errorf("searched %+v in %+v, want %+v and one record", reader.searches, reader.pages, want)
	}
	const null = `{"data":{"evidence":{"getEvidence":null}}}`
	for _, args := range []string{
		`repositoryKey: "", path: "p", name: "n"`, `repositoryKey: "r", path: "/", name: "n"`, `repositoryKey: "r", path: "p", name: ""`,
	} {
		answers(t, h, `{ evidence { getEvidence(`+args+`) { evidenceId } } }`, null)
	}
	if len(reader.searches) != 1 {
		t.Errorf("an empty argument searched %+v", reader.searches[1:])
	}
	answers(t, served(&fakeReader{}, nil, io.Discard), `{ evidence { getEvidence(repositoryKey: "r", path: "p", name: "n") { evidenceId } } }`, null)
	for _, c := range []struct{ field, args, message string }{
		{"getEvidence", `repositoryKey: "r", path: "p", name: "n", sha256: "x"`, "sha256 must be 64 lower-case hexadecimal characters"},
		{"getEvidenceById", `id: "\u0000"`, "id holds a NUL character"},
	} {
		answers(t, h, `{ evidence { `+c.field+`(`+c.args+`) { evidenceId } } }`,
			`{"errors":[{"message":"`+c.message+`","path":["evidence","`+c.field+`"],"locations":[{"line":1,"column":14}],`+
				`"extensions":{"serviceName":"jfevd","code":"DOWNSTREAM_SERVICE_ERROR"}}],"data":{"evidence":{"`+c.field+`":null}}}`)
	}
}

// TestUnitEvidencePages: the page first asks for, its default and bounds,
// and the page information of a first, a later and an empty page.
func TestUnitEvidencePages(t *testing.T) {
	const page = `{ evidence { searchEvidence(where: { hasSubjectWith: { repositoryKey: "r" } }%s) { edges { cursor }
		pageInfo { hasNextPage hasPreviousPage startCursor endCursor } } } }`
	two := []evidenceapi.Evidence{{ID: "a"}, {ID: "b"}}
	for _, c := range []struct {
		args, next string
		records    []evidenceapi.Evidence
		page       kernel.Page
		want       string
	}{
		{``, "", two, kernel.Page{Limit: 100}, `"hasNextPage":false,"hasPreviousPage":false,"startCursor":"after-a","endCursor":"after-b"`},
		{`, first: 2`, "after-b", two, kernel.Page{Limit: 2}, `"hasNextPage":true,"hasPreviousPage":false,"startCursor":"after-a","endCursor":"after-b"`},
		{`, first: 1, after: "x"`, "", two[1:], kernel.Page{Limit: 1, After: "x"}, `"hasNextPage":false,"hasPreviousPage":true,"startCursor":"after-b","endCursor":"after-b"`},
		{`, first: 0, after: ""`, "", nil, kernel.Page{Limit: 100}, `"hasNextPage":false,"hasPreviousPage":false,"startCursor":null,"endCursor":null`},
		{`, first: -1, after: null`, "", nil, kernel.Page{Limit: 100}, `"hasNextPage":false,"hasPreviousPage":false,"startCursor":null,"endCursor":null`},
		{`, first: 100`, "", nil, kernel.Page{Limit: 100}, `"hasNextPage":false,"hasPreviousPage":false,"startCursor":null,"endCursor":null`},
		{`, first: 101, after: "x"`, "", nil, kernel.Page{Limit: 100, After: "x"}, `"hasNextPage":false,"hasPreviousPage":true,"startCursor":null,"endCursor":null`},
	} {
		reader := &fakeReader{records: c.records, next: c.next}
		edges := make([]string, 0, len(c.records))
		for _, r := range c.records {
			edges = append(edges, `{"cursor":"after-`+r.ID+`"}`)
		}
		answers(t, served(reader, nil, io.Discard), fmt.Sprintf(page, c.args),
			`{"data":{"evidence":{"searchEvidence":{"edges":[`+strings.Join(edges, ",")+`],"pageInfo":{`+c.want+`}}}}}`)
		if !reflect.DeepEqual(reader.pages, []kernel.Page{c.page}) {
			t.Errorf("{%s} read the pages %+v, want %+v", c.args, reader.pages, c.page)
		}
	}
}

// TestUnitEvidenceConnection: a subject's connection searches the evidence
// about its content with every filter, both time bounds included, and each
// order; a filter it cannot read is refused; and one inside another is
// refused before anything is searched.
func TestUnitEvidenceConnection(t *testing.T) {
	const query = `{ evidence { getEvidenceById(id: "e1") { subject { evidenceConnection%s { totalCount edges { node { evidenceId } } } } } } }`
	about := evidenceapi.Query{Repository: "libs", Path: "com/acme/app.jar", SHA256: hex("a")}
	with := func(change func(*evidenceapi.Query)) evidenceapi.Query {
		q := about
		change(&q)
		return q
	}
	second := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
	for _, c := range []struct {
		args string
		want evidenceapi.Query
	}{
		{``, about},
		{`(where: { predicateCategory: "", createdBy: null })`, about},
		{
			`(where: { predicateCategory: "Workflow", predicateType: "t", predicateSlug: "s", verified: false, createdBy: "bob",
				providerId: "ci", stageName: "dev", includeRevoked: true })`,
			with(func(q *evidenceapi.Query) {
				q.PredicateCategories, q.PredicateType, q.PredicateSlug = []string{"Workflow"}, "t", "s"
				q.Verified, q.CreatedBy, q.ProviderID, q.Stage, q.IncludeRevoked = ptr(false), "bob", "ci", "dev", true
			}),
		},
		{
			// A Date is answered in milliseconds, so the bound copied from
			// one takes in the microseconds that were cut from it.
			`(where: { createdAfter: "2026-02-03T05:05:06.007+01:00", createdBefore: "2026-02-03T04:05:06.007Z" })`,
			with(func(q *evidenceapi.Query) {
				q.CreatedAfter, q.CreatedBefore = second.Add(7*time.Millisecond), second.Add(7_999*time.Microsecond)
			}),
		},
		{
			`(where: { createdAfter: "2026-02-03T04:05:06+0000", createdBefore: "2026-02-03T04:05:06.007001Z" })`,
			with(func(q *evidenceapi.Query) {
				q.CreatedAfter, q.CreatedBefore = second, second.Add(7_001*time.Microsecond)
			}),
		},
		{`(orderBy: { field: CREATED_AT, direction: DESC })`, with(func(q *evidenceapi.Query) { q.Order.Field = evidenceapi.OrderCreatedAt })},
		{
			`(orderBy: { field: NAME, direction: ASC })`,
			with(func(q *evidenceapi.Query) { q.Order = evidenceapi.Order{Field: evidenceapi.OrderName, Ascending: true} }),
		},
		{
			`(orderBy: { field: NAME })`,
			with(func(q *evidenceapi.Query) { q.Order = evidenceapi.Order{Field: evidenceapi.OrderName, Ascending: true} }),
		},
		{`(where: { includeRevoked: null })`, about},
		{
			`(orderBy: { field: PREDICATE_CATEGORY, direction: DESC })`,
			with(func(q *evidenceapi.Query) { q.Order.Field = evidenceapi.OrderPredicateCategory }),
		},
		{`(orderBy: { field: PREDICATE_TYPE, direction: DESC })`, with(func(q *evidenceapi.Query) { q.Order.Field = evidenceapi.OrderPredicateType })},
		{`(orderBy: { field: VERIFIED, direction: DESC })`, with(func(q *evidenceapi.Query) { q.Order.Field = evidenceapi.OrderVerified })},
	} {
		reader := &fakeReader{records: []evidenceapi.Evidence{fullRecord()}}
		answers(t, served(reader, nil, io.Discard), fmt.Sprintf(query, c.args), `{"data":{"evidence":{"getEvidenceById":{"subject":{`+
			`"evidenceConnection":{"totalCount":1,"edges":[{"node":{"evidenceId":"e1"}}]}}}}}}`)
		if want := []evidenceapi.Query{c.want}; !reflect.DeepEqual(reader.searches, want) || !reflect.DeepEqual(reader.counts, want) {
			t.Errorf("%s searched %+v and counted %+v, want %+v of both", c.args, reader.searches, reader.counts, c.want)
		}
	}

	refused := func(message string) string {
		return `{"errors":[{"message":"` + message + `","path":["evidence","getEvidenceById","subject","evidenceConnection"],` +
			`"locations":[{"line":1,"column":52}],"extensions":{"serviceName":"jfevd","code":"DOWNSTREAM_SERVICE_ERROR"}}],` +
			`"data":{"evidence":{"getEvidenceById":{"subject":null}}}}`
	}
	const (
		noDate = " must be an ISO 8601 date and time with a time zone"
		nested = `{ edges { node { subject { ... on EvidenceSubject { inner: evidenceConnection { totalCount } } } } } }`
	)
	for selection, message := range map[string]string{
		`(where: { createdAfter: "yesterday" }) { totalCount }`:                             "createdAfter" + noDate,
		`(where: { createdBefore: "2026-02-03T04:05:06", createdAfter: 5 }) { totalCount }`: "createdAfter" + noDate,
		`(where: { stageName: "\u0000" }) { totalCount }`:                                   "stageName holds a NUL character",
		nested: "evidenceConnection cannot be selected inside another evidenceConnection",
	} {
		reader := &fakeReader{records: []evidenceapi.Evidence{fullRecord()}}
		answers(t, served(reader, nil, io.Discard),
			`{ evidence { getEvidenceById(id: "e1") { subject { evidenceConnection`+selection+` } } } }`, refused(message))
		if len(reader.searches)+len(reader.counts) != 0 {
			t.Errorf("%s searched %+v", selection, reader.searches)
		}
	}
}

// TestUnitGraphQLLimits: a query over the limit of its length, its depth
// or its selections is a GraphQL error that names the limit, and reads
// nothing.
func TestUnitGraphQLLimits(t *testing.T) {
	const read = `getEvidenceById(id: "e1") { name }`
	var many strings.Builder
	for i := range 251 {
		fmt.Fprintf(&many, " a%d: %s", i, read)
	}
	deep := func(levels int) string {
		return `{ evidence { ` + read + ` } __schema { types { fields { type { ` + strings.Repeat("ofType { ", levels) + "name" +
			strings.Repeat(" }", levels) + ` } } } } }`
	}
	reader := &fakeReader{records: []evidenceapi.Evidence{{ID: "e1"}}}
	h := served(reader, nil, io.Discard)
	for _, c := range []struct{ name, query, message string }{
		{"length", `{ evidence { ` + read + ` } }` + strings.Repeat(" ", 64<<10), "exceeds the maximum allowed query length of 65536 bytes"},
		{"depth", deep(11), "exceeds max depth 15"},
		{"selections", `{ evidence {` + many.String() + ` } }`, "query expands to too many selections (limit 500)"},
	} {
		got := ask(t, h, c.query, nil)
		if message := fmt.Sprint(member(members(got, "errors")[0], "message")); !strings.Contains(message, c.message) || got["data"] != nil {
			t.Errorf("%s: %q with data %v, want an error with %q", c.name, message, got["data"], c.message)
		}
	}
	if len(reader.ids) != 0 {
		t.Errorf("a refused query read %d records", len(reader.ids))
	}
	if got := ask(t, h, deep(10), nil); got["errors"] != nil || len(reader.ids) != 1 {
		t.Errorf("a query fifteen fields deep: %v", got["errors"])
	}
}

// TestUnitGraphQLBudget: one request makes at most maxReads searches,
// counts and reads by id however few selections ask for them, a full page
// with each subject's evidence and both totals stays within that, and one
// request's reads are not another's.
func TestUnitGraphQLBudget(t *testing.T) {
	var records []evidenceapi.Evidence
	for i := range 100 {
		records = append(records, evidenceapi.Evidence{ID: fmt.Sprintf("e%03d", i)})
	}
	reader := &fakeReader{records: records}
	h := served(reader, nil, io.Discard)
	query := func(connections string) string {
		return `{ evidence { searchEvidence(where: { hasSubjectWith: { repositoryKey: "r" } }) { totalCount edges { node { subject { ` +
			connections + ` } } } } } }`
	}
	made := func() int {
		n := len(reader.searches) + len(reader.counts) + len(reader.ids)
		reader.searches, reader.counts, reader.ids = nil, nil, nil
		return n
	}
	for range 2 {
		if got := ask(t, h, query(`evidenceConnection { totalCount }`), nil); got["errors"] != nil {
			t.Errorf("a page with each subject's evidence: %v", got["errors"])
		}
		if n := made(); n != 202 {
			t.Errorf("a page with each subject's evidence made %d reads, want 202", n)
		}
	}
	got := ask(t, h, query(`a: evidenceConnection { totalCount } b: evidenceConnection { totalCount } c: evidenceConnection { totalCount }`), nil)
	if got["errors"] == nil {
		t.Fatal("a query that needs 602 reads was answered")
	}
	refused := member(members(got, "errors")[0], "message")
	if want := "the query needs more than 250 reads of evidence; ask for less at once"; refused != want {
		t.Errorf("refused with %q, want %q", refused, want)
	}
	if n := made(); n > 250 {
		t.Errorf("a refused query made %d reads, want 250 at most", n)
	}
}

// TestUnitGraphQLReads: a page of 100 costs one search; one read of its
// documents and one of each key alias only when the query selects them;
// a count only for totalCount; and a subject's connection one search for
// each record.
func TestUnitGraphQLReads(t *testing.T) {
	var records []evidenceapi.Evidence
	for i := range 100 {
		records = append(records, evidenceapi.Evidence{
			ID: fmt.Sprintf("e%03d", i), Verdict: evidenceapi.Verdict{KeyAlias: []string{"", "one", "two", "unknown"}[i%4]},
		})
	}
	for _, c := range []struct {
		name, selection                    string
		searches, counts, documents, keyed int
	}{
		{"the records", `edges { cursor node { name verified signingKey { alias } attachments { name } subject { path } } }`, 1, 0, 0, 0},
		{"a total", `totalCount edges { node { name } }`, 1, 1, 0, 0},
		{"the documents and the keys", `edges { node { predicate signingKey { publicKey } } }`, 1, 0, 1, 3},
		{"each subject's evidence", `edges { node { subject { evidenceConnection(first: 1) { pageInfo { hasNextPage } } } } }`, 101, 0, 0, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			reader := &fakeReader{records: records}
			keys := &fakeKeys{keys: map[string]accessapi.TrustedKey{"one": {PublicKey: "1"}, "two": {PublicKey: "2"}}}
			got := ask(t, served(reader, keys, io.Discard),
				`{ evidence { searchEvidence(where: { hasSubjectWith: { repositoryKey: "r" } }) { `+c.selection+` } } }`, nil)
			if got["errors"] != nil {
				t.Fatalf("errors %v", got["errors"])
			}
			if len(reader.searches) != c.searches || len(reader.counts) != c.counts || len(reader.documents) != c.documents || len(keys.asked) != c.keyed {
				t.Errorf("%d searches, %d counts, %d document reads and the aliases %v; want %d, %d, %d and %d aliases",
					len(reader.searches), len(reader.counts), len(reader.documents), keys.asked, c.searches, c.counts, c.documents, c.keyed)
			}
			if len(reader.ids) != 0 {
				t.Errorf("%d records read one by one", len(reader.ids))
			}
		})
	}
}
