package onemodel_test

import (
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	evidenceapi "github.com/weaveplatform/artifactweave/internal/evidence/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	releasesapi "github.com/weaveplatform/artifactweave/internal/releases/api"
)

// bundleTypes is research 47's table of the release bundle types
// ("GraphQL"), one member a line. Every name, argument, type and default in
// it is captured by introspection on JFrog 7.184.0, so none is an [I]
// choice. Each of the three evidenceConnections has no orderBy.
const bundleTypes = `
Query: releaseBundleVersion: ReleaseBundleVersionQueries!
ReleaseBundleVersionQueries: getVersion(repositoryKey: String, projectKey: String, name: String!, version: String!): ReleaseBundleVersion
ReleaseBundleVersion: createdBy: String
ReleaseBundleVersion: createdAt: Date
ReleaseBundleVersion: artifactsConnection(first: Int, after: Cursor, where: ReleaseBundleVersionArtifactWhereInput): ReleaseBundleVersionArtifactConnection
ReleaseBundleVersion: evidenceConnection(first: Int, after: Cursor, where: ReleaseBundleVersionToEvidenceWhereInput): EvidenceConnection
ReleaseBundleVersion: fromBuilds: [ReleaseBundleVersionBuild!]
ReleaseBundleVersionArtifactWhereInput: hasEvidence: Boolean
ReleaseBundleVersionToEvidenceWhereInput: includeRevoked: Boolean = false
ReleaseBundleVersionArtifactToEvidenceWhereInput: includeRevoked: Boolean = false
ReleaseBundleVersionBuildToEvidenceWhereInput: includeRevoked: Boolean = false
ReleaseBundleVersionArtifactConnection: edges: [ReleaseBundleVersionArtifactEdge!]
ReleaseBundleVersionArtifactConnection: pageInfo: PageInfo!
ReleaseBundleVersionArtifactConnection: totalCount: Int!
ReleaseBundleVersionArtifactEdge: node: ReleaseBundleVersionArtifact
ReleaseBundleVersionArtifactEdge: cursor: Cursor
ReleaseBundleVersionArtifact: path: String
ReleaseBundleVersionArtifact: name: String
ReleaseBundleVersionArtifact: sha256: Sha256
ReleaseBundleVersionArtifact: sourceRepositoryPath: String
ReleaseBundleVersionArtifact: packageType: String
ReleaseBundleVersionArtifact: packageName: String
ReleaseBundleVersionArtifact: packageVersion: String
ReleaseBundleVersionArtifact: size: Int
ReleaseBundleVersionArtifact: properties: [ReleaseBundleVersionArtifactProperty!]
ReleaseBundleVersionArtifact: evidenceConnection(first: Int, after: Cursor, where: ReleaseBundleVersionArtifactToEvidenceWhereInput): EvidenceConnection
ReleaseBundleVersionArtifactProperty: key: String
ReleaseBundleVersionArtifactProperty: values: [String]
ReleaseBundleVersionBuild: name: String
ReleaseBundleVersionBuild: number: String
ReleaseBundleVersionBuild: startedAt: Date
ReleaseBundleVersionBuild: repositoryKey: String
ReleaseBundleVersionBuild: evidenceConnection(first: Int, after: Cursor, where: ReleaseBundleVersionBuildToEvidenceWhereInput): EvidenceConnection
`

// TestUnitReleaseBundleSchema: introspection gives exactly research 47's
// types, with their arguments, nullability and defaults.
func TestUnitReleaseBundleSchema(t *testing.T) {
	lines, _ := schemaLines(t)
	sameSchema(t, "research 47", bundleTypes, slices.DeleteFunc(lines, func(line string) bool { return !ofReleaseBundles(line) }))
}

// bundleStart is when the version of fakeVersions was created.
var bundleStart = time.Date(2026, 12, 30, 19, 24, 33, 91_000_000, time.UTC)

// fakeVersions has one version, app 1 of release-bundles-v2, and answers
// its reads from what a test lists. err fails the read of the version and
// lateErr those of its files and builds.
type fakeVersions struct {
	artifacts    []releasesapi.VersionArtifact
	builds       []releasesapi.VersionBuild
	err, lateErr error

	mu sync.Mutex
	// asked are the versions read as repository/name/version, windows the
	// files' windows and built how often the builds were read.
	asked   []string
	windows [][2]int
	built   int
}

func (f *fakeVersions) Version(_ context.Context, repository, name, version string) (releasesapi.VersionView, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked = append(f.asked, repository+"/"+name+"/"+version)
	if f.err != nil {
		return releasesapi.VersionView{}, f.err
	}
	return releasesapi.VersionView{
		Repository: repository, Name: name, Version: version, CreatedBy: "alice", Created: bundleStart,
		ManifestPath: name + "/" + version + "/release-bundle.json.evd", ManifestSHA256: hex("f"),
	}, nil
}

func (f *fakeVersions) Artifacts(
	_ context.Context, _ releasesapi.VersionView, offset, limit int,
) ([]releasesapi.VersionArtifact, int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.windows = append(f.windows, [2]int{offset, limit})
	from := min(offset, len(f.artifacts))
	return f.artifacts[from:min(from+limit, len(f.artifacts))], len(f.artifacts), f.lateErr
}

func (f *fakeVersions) Builds(context.Context, releasesapi.VersionView) ([]releasesapi.VersionBuild, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.built++
	return f.builds, f.lateErr
}

// manyArtifacts has n files of libs, f000.bin and on, whose order is their
// paths'.
func manyArtifacts(n int) *fakeVersions {
	f := &fakeVersions{}
	for i := range n {
		f.artifacts = append(f.artifacts, releasesapi.VersionArtifact{
			Path: fmt.Sprintf("f%03d.bin", i), SourceRepository: "libs", SHA256: hex("a"), PackageType: "generic",
		})
	}
	return f
}

// evidenceOf is one record about the i-th file of manyArtifacts, n minutes
// after the epoch.
func evidenceOf(id string, i, n int) evidenceapi.Evidence {
	return evidenceapi.Evidence{
		ID: id, CreatedAt: time.Unix(int64(n)*60, 0),
		Subject: evidenceapi.Subject{Repository: "libs", Path: fmt.Sprintf("f%03d.bin", i), SHA256: hex("a")},
	}
}

func bundleQuery(selection string) string {
	return `{ releaseBundleVersion { getVersion(name: "app", version: "1") { ` + selection + ` } } }`
}

// bundleData is the whole answer to bundleQuery.
func bundleData(members string) string {
	return `{"data":{"releaseBundleVersion":{"getVersion":{` + members + `}}}}`
}

// refusedVersion is the whole answer to a refused getVersion.
func refusedVersion(message string) string {
	return `{"errors":[{"message":"` + message + `","path":["releaseBundleVersion","getVersion"],"locations":[{"line":1,"column":26}],` +
		`"extensions":{"serviceName":"jfevd","code":"DOWNSTREAM_SERVICE_ERROR"}}],"data":{"releaseBundleVersion":{"getVersion":null}}}`
}

// TestUnitReleaseBundleRepositories: the repository each pair of keys reads
// the version from, and each refusal, which reads nothing.
func TestUnitReleaseBundleRepositories(t *testing.T) {
	get := func(args string) string {
		return `{ releaseBundleVersion { getVersion(` + args + `) { createdBy } } }`
	}
	for args, want := range map[string]string{
		``:                                      "release-bundles-v2",
		`repositoryKey: null`:                   "release-bundles-v2",
		`repositoryKey: ""`:                     "release-bundles-v2",
		`projectKey: ""`:                        "release-bundles-v2",
		`projectKey: "default"`:                 "release-bundles-v2",
		`projectKey: "p"`:                       "p-release-bundles-v2",
		`projectKey: "p", repositoryKey: ""`:    "p-release-bundles-v2",
		`repositoryKey: "p-release-bundles-v2"`: "p-release-bundles-v2",
		`repositoryKey: "p-release-bundles-v2", projectKey: "p"`:       "p-release-bundles-v2",
		`repositoryKey: "p-release-bundles-v2", projectKey: "default"`: "p-release-bundles-v2",
		`repositoryKey: "release-bundles-v2", projectKey: ""`:          "release-bundles-v2",
	} {
		versions := &fakeVersions{}
		answers(t, servedWith(&fakeReader{}, nil, versions, io.Discard), get(`name: "app", version: "1", `+args),
			`{"data":{"releaseBundleVersion":{"getVersion":{"createdBy":"alice"}}}}`)
		if !slices.Equal(versions.asked, []string{want + "/app/1"}) {
			t.Errorf("{%s} read %q, want %s", args, versions.asked, want)
		}
	}
	const (
		mixed   = "repositoryKey and projectKey refer to different projects"
		segment = "subject path contains invalid path segments"
	)
	for args, message := range map[string]string{
		`name: "app", version: "1", repositoryKey: "release-bundles-v2", projectKey: "p"`:     mixed,
		`name: "app", version: "1", repositoryKey: "q-release-bundles-v2", projectKey: "p"`:   mixed,
		`name: "app", version: "1", repositoryKey: "q-application-versions", projectKey: "p"`: mixed,
		`name: "app", version: "1", repositoryKey: "p-application-versions", projectKey: "p"`: "Repository p-application-versions not found",
		`name: "app", version: "1", repositoryKey: "application-versions"`:                    "Repository application-versions not found",
		`name: "app", version: "1", repositoryKey: "libs"`:                                    "Repository libs not found",
		`name: "", version: "1"`:                        segment,
		`name: "app", version: ""`:                      segment,
		`name: "a\u0000", version: "1"`:                 "name holds a NUL character",
		`name: "a", version: "1", projectKey: "\u0000"`: "projectKey holds a NUL character",
	} {
		versions := &fakeVersions{}
		answers(t, servedWith(&fakeReader{}, nil, versions, io.Discard), get(args), refusedVersion(message))
		if len(versions.asked) != 0 {
			t.Errorf("{%s} read %q", args, versions.asked)
		}
	}
	answers(t, served(&fakeReader{}, nil, io.Discard), bundleQuery("createdBy"), refusedVersion("Release bundles are not supported by this server"))
}

// TestUnitReleaseBundleErrors: what the reader's errors are to the client,
// for the version and for the reads below it.
func TestUnitReleaseBundleErrors(t *testing.T) {
	for _, c := range []struct {
		err     error
		message string
	}{
		{kernel.ErrForbidden, "no read permission for the repository: release-bundles-v2, path: app/1"},
		{kernel.ErrNotFound, "Release bundle version app/1 not found"},
		{releasesapi.ErrNoRepository, "Repository release-bundles-v2 not found"},
	} {
		failed := fmt.Errorf("read: %w", c.err)
		answers(t, servedWith(&fakeReader{}, nil, &fakeVersions{err: failed}, io.Discard), bundleQuery("createdBy"), refusedVersion(c.message))
		for field, selection := range map[string]string{"artifactsConnection": "{ totalCount }", "fromBuilds": "{ name }"} {
			answers(t, servedWith(&fakeReader{}, nil, &fakeVersions{lateErr: failed}, io.Discard), bundleQuery(field+selection),
				fmt.Sprintf(`{"errors":[{"message":%q,"path":["releaseBundleVersion","getVersion",%q],"locations":[{"line":1,"column":66}],`+
					`"extensions":{"serviceName":"jfevd","code":"DOWNSTREAM_SERVICE_ERROR"}}],"data":{"releaseBundleVersion":{"getVersion":{%q:null}}}}`,
					c.message, field, field))
		}
	}
	got := ask(t, servedWith(&fakeReader{}, nil, &fakeVersions{err: errFault}, io.Discard), bundleQuery("createdBy"), nil)
	if e := members(got, "errors")[0]; member(e, "message") != "internal error" ||
		!reflect.DeepEqual(member(e, "extensions"), map[string]any{"serviceName": "jfevd"}) {
		t.Errorf("a fault answered %v", e)
	}
}

// TestUnitReleaseBundleFields: every field of a version, its files and its
// builds, and what is null or empty for a value that is not held.
func TestUnitReleaseBundleFields(t *testing.T) {
	versions := &fakeVersions{
		artifacts: []releasesapi.VersionArtifact{
			{
				Path: "com/acme/app.jar", SourceRepository: "libs", SHA256: hex("a"), PackageType: "maven", PackageName: "com.acme:app",
				PackageVersion: "1.0", Size: 1<<31 - 1,
				Properties: []releasesapi.VersionProperty{{Key: "k", Values: []string{"1", "2"}}, {Key: "empty"}},
			},
			{Path: "bare", SourceRepository: "libs"},
		},
		builds: []releasesapi.VersionBuild{{Name: "ci", Number: "7", Repository: "p-build-info", Started: bundleStart}},
	}
	h := servedWith(&fakeReader{}, nil, versions, io.Discard)
	answers(t, h, bundleQuery(`createdBy createdAt artifactsConnection { totalCount edges { node { path name sha256 sourceRepositoryPath
		packageType packageName packageVersion size properties { key values } } } } fromBuilds { name number startedAt repositoryKey }`),
		bundleData(`"createdBy":"alice","createdAt":"2026-12-30T19:24:33.091Z","artifactsConnection":{"totalCount":2,"edges":[
			{"node":{"path":"com/acme/app.jar","name":"app.jar","sha256":"`+hex("a")+`","sourceRepositoryPath":"libs/com/acme/app.jar",
				"packageType":"maven","packageName":"com.acme:app","packageVersion":"1.0","size":2147483647,
				"properties":[{"key":"k","values":["1","2"]},{"key":"empty","values":[]}]}},
			{"node":{"path":"bare","name":"bare","sha256":null,"sourceRepositoryPath":"libs/bare","packageType":null,"packageName":null,
				"packageVersion":null,"size":0,"properties":[]}}]},
			"fromBuilds":[{"name":"ci","number":"7","startedAt":"2026-12-30T19:24:33.091Z","repositoryKey":"p-build-info"}]`))

	versions.builds, versions.artifacts = nil, []releasesapi.VersionArtifact{{Path: "big", SourceRepository: "libs", Size: 1 << 31}}
	got := ask(t, h, bundleQuery(`fromBuilds { name } artifactsConnection { edges { node { path size } } }`), nil)
	list := members(got, "errors")
	if len(list) != 1 || member(list[0], "message") != "the size of libs/big is more than an Int holds" {
		t.Errorf("a file of 2 GiB answered %v", list)
	}
	version := member(member(got["data"], "releaseBundleVersion"), "getVersion")
	node := member(members(member(version, "artifactsConnection"), "edges")[0], "node")
	if want := map[string]any{"path": "big", "size": nil}; !reflect.DeepEqual(node, want) || member(version, "fromBuilds") != nil {
		t.Errorf("a file of 2 GiB in %v, want %v and no builds", version, want)
	}
}

func cursorAt(text string) string { return base64.StdEncoding.EncodeToString([]byte(text)) }

// TestUnitReleaseBundleArtifactPages: the window first and after choose, the
// cursors an answer gives and its page information, and the refusal of a
// cursor of another form, which reads nothing of the files.
func TestUnitReleaseBundleArtifactPages(t *testing.T) {
	const ask3 = `artifactsConnection%s { totalCount pageInfo { hasNextPage hasPreviousPage startCursor endCursor } edges { cursor node { path } } }`
	for _, c := range []struct {
		args        string
		from, limit int
	}{
		{"", 0, 100},
		{"(first: 0)", 0, 100},
		{"(first: -1)", 0, 100},
		{"(first: 1000)", 0, 100},
		{"(first: 101)", 0, 100},
		{"(first: 100)", 0, 100},
		{`(first: 2, after: "")`, 0, 2},
		{`(first: 2, after: "` + cursorAt("artifact:0") + `")`, 0, 2},
		{`(first: 2, after: "` + cursorAt("artifact:2") + `")`, 2, 2},
		{`(first: 2, after: "` + cursorAt("anything:3") + `")`, 3, 2},
		{`(first: 2, after: "` + cursorAt(":4") + `")`, 4, 2},
		{`(after: "` + cursorAt("artifact:5") + `")`, 5, 100},
		{`(after: "` + cursorAt("artifact:90") + `")`, 90, 100},
	} {
		versions := manyArtifacts(5)
		var edges []string
		for i := c.from; i < min(c.from+c.limit, 5); i++ {
			edges = append(edges, fmt.Sprintf(`{"cursor":%q,"node":{"path":"f%03d.bin"}}`, cursorAt(fmt.Sprintf("artifact:%d", i+1)), i))
		}
		start, end := "null", "null"
		if len(edges) > 0 {
			start = fmt.Sprintf("%q", cursorAt(fmt.Sprintf("artifact:%d", c.from+1)))
			end = fmt.Sprintf("%q", cursorAt(fmt.Sprintf("artifact:%d", c.from+len(edges))))
		}
		answers(t, servedWith(&fakeReader{}, nil, versions, io.Discard), bundleQuery(fmt.Sprintf(ask3, c.args)),
			bundleData(fmt.Sprintf(`"artifactsConnection":{"totalCount":5,"pageInfo":{"hasNextPage":%t,"hasPreviousPage":%t,"startCursor":%s,"endCursor":%s},"edges":[%s]}`,
				c.from+c.limit < 5, c.from > 0, start, end, strings.Join(edges, ","))))
		if want := [][2]int{{c.from, c.limit}}; !reflect.DeepEqual(versions.windows, want) {
			t.Errorf("%s read %v, want %v", c.args, versions.windows, want)
		}
	}
	for _, cursor := range []string{"nonsense", cursorAt("artifact"), cursorAt("artifact:"), cursorAt("artifact:x"), cursorAt("artifact:-1"), cursorAt("a:1:2")} {
		versions := manyArtifacts(5)
		got := ask(t, servedWith(&fakeReader{}, nil, versions, io.Discard), bundleQuery(`artifactsConnection(after: "`+cursor+`") { totalCount }`), nil)
		if list := members(got, "errors"); len(list) != 1 || member(list[0], "message") != "failed parsing pagination cursor" {
			t.Errorf("the cursor %q answered %v", cursor, got)
		}
		if len(versions.windows) != 0 {
			t.Errorf("the cursor %q read %v", cursor, versions.windows)
		}
	}
}

// TestUnitReleaseBundleHasEvidence: hasEvidence decides every file before
// the page is cut, in groups of 100, each of which is one read of the files
// and one of their evidence; the count is of the files that match.
func TestUnitReleaseBundleHasEvidence(t *testing.T) {
	versions := manyArtifacts(250)
	reader := &fakeReader{}
	// Every fiftieth file has evidence: 0, 50, 100, 150 and 200.
	for i := 0; i < 250; i += 50 {
		reader.records = append(reader.records, evidenceOf(fmt.Sprintf("e%d", i), i, 1))
	}
	h := servedWith(reader, nil, versions, io.Discard)
	query := func(where, page string) string {
		return bundleQuery(`artifactsConnection(where: { hasEvidence: ` + where + ` }` + page + `) { totalCount pageInfo { hasNextPage } edges { cursor node { path } } }`)
	}
	edge := func(n, file int) string {
		return fmt.Sprintf(`{"cursor":%q,"node":{"path":"f%03d.bin"}}`, cursorAt(fmt.Sprintf("artifact:%d", n)), file)
	}
	answers(t, h, query("true", ""), bundleData(`"artifactsConnection":{"totalCount":5,"pageInfo":{"hasNextPage":false},"edges":[`+
		strings.Join([]string{edge(1, 0), edge(2, 50), edge(3, 100), edge(4, 150), edge(5, 200)}, ",")+`]}`))
	if want := [][2]int{{0, 100}, {100, 100}, {200, 100}}; !reflect.DeepEqual(versions.windows, want) || len(reader.subjects) != 3 {
		t.Errorf("read the files %v and %d batches of evidence, want %v and 3", versions.windows, len(reader.subjects), want)
	}
	answers(t, h, query("true", `, first: 2, after: "`+cursorAt("artifact:2")+`"`),
		bundleData(`"artifactsConnection":{"totalCount":5,"pageInfo":{"hasNextPage":true},"edges":[`+edge(3, 100)+","+edge(4, 150)+`]}`))
	answers(t, h, query("false", `, first: 2, after: "`+cursorAt("artifact:48")+`"`),
		bundleData(`"artifactsConnection":{"totalCount":245,"pageInfo":{"hasNextPage":true},"edges":[`+edge(49, 49)+","+edge(50, 51)+`]}`))
	versions.windows = nil
	answers(t, h, bundleQuery(`artifactsConnection(where: { hasEvidence: null }, first: 1) { totalCount edges { cursor node { path } } }`),
		bundleData(`"artifactsConnection":{"totalCount":250,"edges":[`+edge(1, 0)+`]}`))
	if len(versions.windows) != 1 {
		t.Errorf("without the filter the files were read %v", versions.windows)
	}
}

// TestUnitReleaseBundleArtifactEvidence: the evidence of a page's files is
// one read, and one more with revoked evidence, whatever the selections;
// each file shows its own, in pages whose cursors continue it, and first: 0
// is a page of 100. The predicates are one read for each 100 records.
func TestUnitReleaseBundleArtifactEvidence(t *testing.T) {
	reader := &fakeReader{records: []evidenceapi.Evidence{
		evidenceOf("a3", 0, 3), evidenceOf("a1", 0, 2), evidenceOf("a2", 0, 2), evidenceOf("b1", 1, 1),
	}}
	h := servedWith(reader, nil, manyArtifacts(3), io.Discard)
	query := func(args string) string {
		return bundleQuery(`artifactsConnection { edges { node { evidenceConnection` + args +
			` { totalCount pageInfo { hasNextPage hasPreviousPage startCursor endCursor } edges { cursor node { evidenceId } } } } } }`)
	}
	// page reads the first file's connection: its total, its ids, whether a
	// page follows and precedes, and its last cursor.
	page := func(args string) (total string, ids []string, next, previous bool, last string) {
		t.Helper()
		got := ask(t, h, query(args), nil)
		if got["errors"] != nil {
			t.Fatalf("%s: %v", args, got["errors"])
		}
		files := members(member(member(member(got["data"], "releaseBundleVersion"), "getVersion"), "artifactsConnection"), "edges")
		c := member(member(files[0], "node"), "evidenceConnection")
		for _, e := range members(c, "edges") {
			ids = append(ids, fmt.Sprint(member(member(e, "node"), "evidenceId")))
			last = fmt.Sprint(member(e, "cursor"))
		}
		info := member(c, "pageInfo")
		if len(ids) > 0 && member(info, "endCursor") != last {
			t.Errorf("%s: endCursor %v, want %s", args, member(info, "endCursor"), last)
		}
		return fmt.Sprint(member(c, "totalCount")), ids, member(info, "hasNextPage") == true, member(info, "hasPreviousPage") == true, last
	}
	all := []string{"a3", "a1", "a2"}
	for _, args := range []string{"", "(first: 0)", "(first: 1000)", `(first: 0, where: { includeRevoked: true })`, `(after: "")`} {
		reader.subjects, reader.batches = nil, nil
		total, ids, next, previous, _ := page(args)
		if total != "3" || !slices.Equal(ids, all) || next || previous {
			t.Errorf("%s: %s of %v, next %t, previous %t", args, total, ids, next, previous)
		}
		if want := []evidenceapi.Query{{IncludeRevoked: strings.Contains(args, "true")}}; !reflect.DeepEqual(reader.batches, want) || len(reader.subjects[0]) != 3 {
			t.Errorf("%s: read %+v of %v, want %+v of the page's files", args, reader.batches, reader.subjects, want)
		}
	}
	after := ""
	for i, want := range all {
		total, ids, next, previous, last := page(`(first: 1` + after + `)`)
		if total != "3" || !slices.Equal(ids, []string{want}) || next != (i < 2) || previous != (i > 0) {
			t.Errorf("page %d: %s of %v, next %t, previous %t", i, total, ids, next, previous)
		}
		after = `, after: "` + last + `"`
	}
	if _, ids, next, previous, _ := page(`(first: 1` + after + `)`); len(ids) != 0 || next || !previous {
		t.Errorf("past the end: %v, next %t, previous %t", ids, next, previous)
	}
	for _, cursor := range []string{"%", kernel.Cursor("x"), kernel.Cursor("artifact-evidence", "x", "a1"), kernel.Cursor("created_at", "1", "a1")} {
		got := ask(t, h, query(`(after: "`+cursor+`")`), nil)
		if list := members(got, "errors"); len(list) != 3 || member(list[0], "message") != "after is not a cursor of this list" {
			t.Errorf("the cursor %q answered %v", cursor, got)
		}
	}

	// Both kinds and every alias of one are two reads.
	reader.subjects = nil
	got := ask(t, h, bundleQuery(`artifactsConnection { edges { node { a: evidenceConnection { totalCount } b: evidenceConnection { totalCount }
		c: evidenceConnection(where: { includeRevoked: true }) { totalCount } } } }`), nil)
	if got["errors"] != nil || len(reader.subjects) != 2 {
		t.Errorf("three connections of each file made %d reads, want 2: %v", len(reader.subjects), got["errors"])
	}

	// 150 records are two reads of documents, and two files of equal path
	// and content show the same.
	versions := manyArtifacts(2)
	versions.artifacts = append(versions.artifacts, versions.artifacts[1])
	many := &fakeReader{}
	for i := range 75 {
		many.records = append(many.records, evidenceOf(fmt.Sprintf("x%02d", i), 0, 99-i), evidenceOf(fmt.Sprintf("y%02d", i), 1, 99-i))
	}
	got = ask(t, servedWith(many, nil, versions, io.Discard),
		bundleQuery(`artifactsConnection { edges { node { evidenceConnection { totalCount edges { node { predicate } } } } } }`), nil)
	if got["errors"] != nil || len(many.documents) != 2 || len(many.documents[0])+len(many.documents[1]) != 150 {
		t.Errorf("the predicates of 150 records made %d reads: %v", len(many.documents), got["errors"])
	}
	failing := &fakeReader{records: reader.records, err: kernel.ErrForbidden}
	got = ask(t, servedWith(failing, nil, manyArtifacts(1), io.Discard), query(""), nil)
	if list := members(got, "errors"); len(list) != 1 || member(list[0], "message") != "access denied" {
		t.Errorf("a refused batch answered %v", got)
	}
}

// TestUnitReleaseBundleEvidence: the version's connection searches the
// evidence about its signed statement and a build's that about the run's
// document in its own repository, each with the page and the revocations
// asked for. Inside any of the three another connection is refused.
func TestUnitReleaseBundleEvidence(t *testing.T) {
	versions := manyArtifacts(1)
	versions.builds = []releasesapi.VersionBuild{{Name: "team/ci", Number: "1/2", Repository: "p-build-info", Started: bundleStart}}
	statement := evidenceapi.Query{Repository: "release-bundles-v2", Path: "app/1/release-bundle.json.evd", SHA256: hex("f")}
	document := evidenceapi.Query{Repository: "p-build-info", Path: "team%2Fci/1%2F2-1798658673091.json"}
	for _, c := range []struct {
		args    string
		page    kernel.Page
		revoked bool
	}{
		{"", kernel.Page{Limit: 100}, false},
		{"(first: 0, where: {})", kernel.Page{Limit: 100}, false},
		{"(where: { includeRevoked: null })", kernel.Page{Limit: 100}, false},
		{`(first: 2, after: "x", where: { includeRevoked: true })`, kernel.Page{Limit: 2, After: "x"}, true},
	} {
		for selection, want := range map[string]evidenceapi.Query{
			`evidenceConnection` + c.args + ` { totalCount }`:                statement,
			`fromBuilds { evidenceConnection` + c.args + ` { totalCount } }`: document,
		} {
			reader := &fakeReader{records: []evidenceapi.Evidence{{ID: "e1"}}}
			got := ask(t, servedWith(reader, nil, versions, io.Discard), bundleQuery(selection), nil)
			want.IncludeRevoked = c.revoked
			if got["errors"] != nil || !reflect.DeepEqual(reader.searches, []evidenceapi.Query{want}) ||
				!reflect.DeepEqual(reader.counts, []evidenceapi.Query{want}) || !reflect.DeepEqual(reader.pages, []kernel.Page{c.page}) {
				t.Errorf("%s searched %+v in %+v and counted %+v, want %+v in %+v: %v",
					selection, reader.searches, reader.pages, reader.counts, want, c.page, got["errors"])
			}
		}
	}
	const inner = `evidenceConnection { edges { node { subject { evidenceConnection { totalCount } } } } }`
	for _, selection := range []string{inner, `fromBuilds { ` + inner + ` }`, `artifactsConnection { edges { node { ` + inner + ` } } }`} {
		reader := &fakeReader{records: []evidenceapi.Evidence{evidenceOf("e1", 0, 1)}}
		got := ask(t, servedWith(reader, nil, versions, io.Discard), bundleQuery(selection), nil)
		if list := members(got, "errors"); len(list) != 1 ||
			member(list[0], "message") != "evidenceConnection cannot be selected inside another evidenceConnection" {
			t.Errorf("%s answered %v", selection, got)
		}
		if len(reader.searches)+len(reader.subjects) != 0 {
			t.Errorf("%s searched %+v", selection, reader.searches)
		}
	}
}

// jfReleaseBundle is the query jf evd get --release-bundle sends, as
// evidence/get/get_release_bundle.go of jfrog-cli-evidence writes it.
func jfReleaseBundle(revoked, predicate bool) string {
	all, first, node := "", "(first: 0)", "predicateSlug predicateType downloadPath verified signingKey { alias } createdBy createdAt "+
		"subject { sha256 } attachments { name sha256 type downloadPath }"
	if predicate {
		node += " predicate"
	}
	if revoked {
		all, first = "(where: { includeRevoked: true })", "(first: 0, where: { includeRevoked: true })"
		node += " revoked revocation { revokedAt revokedBy }"
	}
	return `{ releaseBundleVersion { getVersion(repositoryKey: "release-bundles-v2", name: "app", version: "1") {
		evidenceConnection` + all + ` { edges { node { ` + node + ` } } }
		artifactsConnection(first: 1000, after: "YXJ0aWZhY3Q6MA==", where: { hasEvidence: true }) { totalCount edges { node {
			sourceRepositoryPath packageType evidenceConnection` + first + ` { totalCount edges { node { ` + node + ` } } } } } }
		fromBuilds { name number startedAt evidenceConnection` + all + ` { edges { node { ` + node + ` } } } } } } }`
}

// TestUnitReleaseBundleJFQueryFitsBudget: each variant of jf's query is
// answered whole for a version of 100 files with evidence and five builds,
// with the reads the comment of maxReads adds up, 11 and with the predicates
// 12, which other reads in the same request fill up to exactly maxReads. So
// the query is within maxReads, maxDepth and maxSelections.
func TestUnitReleaseBundleJFQueryFitsBudget(t *testing.T) {
	for _, c := range []struct{ revoked, predicate bool }{{}, {true, false}, {false, true}, {true, true}} {
		versions := manyArtifacts(100)
		reader := &fakeReader{}
		for i := range 100 {
			reader.records = append(reader.records, evidenceOf(fmt.Sprintf("e%03d", i), i, 1))
		}
		for i := range 5 {
			versions.builds = append(versions.builds, releasesapi.VersionBuild{Name: "ci", Number: fmt.Sprint(i), Repository: "artifactory-build-info", Started: bundleStart})
		}
		got := ask(t, servedWith(reader, nil, versions, io.Discard), jfReleaseBundle(c.revoked, c.predicate), nil)
		if got["errors"] != nil {
			t.Fatalf("%+v: %v", c, got["errors"])
		}
		version := member(member(got["data"], "releaseBundleVersion"), "getVersion")
		if files := members(member(version, "artifactsConnection"), "edges"); len(files) != 100 || len(members(version, "fromBuilds")) != 5 {
			t.Errorf("%+v: %d files and %d builds", c, len(files), len(members(version, "fromBuilds")))
		}
		// The version, the files' group with its evidence, the page's
		// evidence and the builds; then the version's own evidence and that
		// of each build.
		if len(versions.asked) != 1 || len(versions.windows) != 1 || len(reader.subjects) != 2 || versions.built != 1 || len(reader.searches) != 6 ||
			len(reader.counts) != 0 {
			t.Errorf("%+v: %d reads of the version, %d of its files, %d of their evidence, %d of its builds, %d searches and %d counts",
				c, len(versions.asked), len(versions.windows), len(reader.subjects), versions.built, len(reader.searches), len(reader.counts))
		}
		want := 0
		if c.predicate {
			want = 7
		}
		if len(reader.documents) != want {
			t.Errorf("%+v: %d reads of documents, want %d", c, len(reader.documents), want)
		}

		cost := 11
		if c.predicate {
			cost = 12
		}
		beside := func(n int) map[string]any {
			query := strings.TrimSuffix(jfReleaseBundle(c.revoked, c.predicate), "}") + "evidence {" + spending(n) + " } }"
			return ask(t, servedWith(reader, nil, versions, io.Discard), query, nil)
		}
		if got := beside(250 - cost); got["errors"] != nil {
			t.Errorf("%+v: the query costs more than %d reads: %v", c, cost, got["errors"])
		}
		if !overBudget(beside(250 - cost + 1)) {
			t.Errorf("%+v: the query costs less than %d reads", c, cost)
		}
	}
}

// spending are fields of EvidenceQueries that cost n reads and, for each
// two, two selections: a search with its total is two, a read by id one.
func spending(n int) string {
	out := aliases(n/2, `searchEvidence(where: { hasSubjectWith: { repositoryKey: "r" } }) { totalCount }`)
	if n%2 == 1 {
		out += ` byId: getEvidenceById(id: "e000") { name }`
	}
	return out
}

// aliases selects selection n times.
func aliases(n int, selection string) string {
	var b strings.Builder
	for i := range n {
		fmt.Fprintf(&b, " a%d: %s", i, selection)
	}
	return b.String()
}

// overBudget reports whether an answer has the refusal of a query that
// needs too many reads.
func overBudget(got map[string]any) bool {
	return slices.ContainsFunc(members(got, "errors"), func(e any) bool {
		return member(e, "message") == "the query needs more than 250 reads of evidence; ask for less at once"
	})
}

// TestUnitReleaseBundleBudget: a walk of hasEvidence and the predicates of
// the files are taken from the request's 250 reads, and one
// past them is refused.
func TestUnitReleaseBundleBudget(t *testing.T) {
	check := func(name string, got map[string]any) {
		t.Helper()
		if !overBudget(got) {
			t.Errorf("%s was not refused", name)
		}
	}
	versions := manyArtifacts(1)
	versions.artifacts = slices.Repeat(versions.artifacts, 100*250)
	h := servedWith(&fakeReader{}, nil, versions, io.Discard)
	check("a walk over 250 groups of files", ask(t, h, bundleQuery(`artifactsConnection(where: { hasEvidence: true }) { totalCount }`), nil))
	if len(versions.windows) != 249 {
		t.Errorf("the walk read %d groups, want the 249 the version's read leaves", len(versions.windows))
	}

	// 60 aliases of a page whose files have 400 records: the version, and
	// for each alias its files, four for their evidence, four for what is
	// answered of it and four reads of documents.
	reader, versions := &fakeReader{}, manyArtifacts(4)
	for i := range 400 {
		reader.records = append(reader.records, evidenceOf(fmt.Sprintf("e%03d", i), i%4, 1))
	}
	check("the predicates of 60 pages", ask(t, servedWith(reader, nil, versions, io.Discard),
		bundleQuery(aliases(60, `artifactsConnection { edges { node { evidenceConnection { edges { node { predicate } } } } } }`)), nil))
	if n := len(versions.asked) + len(versions.windows) + len(reader.subjects) + len(reader.documents); n > 250 {
		t.Errorf("a refused query made %d reads, want 250 at most", n)
	}
}

// TestUnitReleaseBundleRecordBudget: the records about a page's files cost
// one read for each started 100 that are read together, each time they are,
// and for each started 100 that are answered, whichever connections answer
// them. A query that costs exactly 250 is answered and one more is refused.
func TestUnitReleaseBundleRecordBudget(t *testing.T) {
	evidenced := func(files, each int) *fakeReader {
		reader := &fakeReader{}
		for i := range files * each {
			reader.records = append(reader.records, evidenceOf(fmt.Sprintf("e%05d", i), i%files, 1))
		}
		return reader
	}
	for _, c := range []struct {
		name        string
		files, each int
		query       func(n int) string
		fits        int
	}{
		{
			// The version, its files, 200 records read, and 200 answered by
			// each alias.
			"connections of one page", 2, 100, func(n int) string {
				return bundleQuery(`artifactsConnection { edges { node {` + aliases(n, "evidenceConnection { totalCount }") + ` } } }`)
			}, 123,
		},
		{
			// 245 reads of something else, then the version, its files and
			// 20 records read: the two reads left answer 200 records, 20 by
			// each alias.
			"connections of a few records", 2, 10, func(n int) string {
				return `{ evidence {` + spending(245) + ` } ` + strings.TrimPrefix(
					bundleQuery(`artifactsConnection { edges { node {`+aliases(n, "evidenceConnection { totalCount }")+` } } }`), "{")
			}, 10,
		},
		{
			// The version, and 1,000 records read by each alias.
			"walks of hasEvidence", 4, 250, func(n int) string {
				return bundleQuery(aliases(n, `artifactsConnection(where: { hasEvidence: true }) { totalCount }`))
			}, 24,
		},
	} {
		h := servedWith(evidenced(c.files, c.each), nil, manyArtifacts(c.files), io.Discard)
		if got := ask(t, h, c.query(c.fits), nil); got["errors"] != nil {
			t.Errorf("%s: %d were refused: %v", c.name, c.fits, got["errors"])
		}
		if !overBudget(ask(t, h, c.query(c.fits+1), nil)) {
			t.Errorf("%s: %d were not refused", c.name, c.fits+1)
		}
	}

	// More records than the reader returns at once have the same refusal.
	full := &fakeReader{err: fmt.Errorf("read: %w", evidenceapi.ErrTooManyRecords)}
	for _, selection := range []string{
		`artifactsConnection(where: { hasEvidence: true }) { totalCount }`,
		`artifactsConnection { edges { node { evidenceConnection { totalCount } } } }`,
	} {
		if got := ask(t, servedWith(full, nil, manyArtifacts(1), io.Discard), bundleQuery(selection), nil); !overBudget(got) {
			t.Errorf("%s answered %v, want the refusal of too many reads", selection, got)
		}
	}
}

// largeLoad is a reader whose every batch costs more than a request has.
type largeLoad struct {
	*fakeReader
	loads atomic.Int32
}

func (r *largeLoad) BySubjects(
	_ context.Context, subjects []evidenceapi.SubjectRef, _ evidenceapi.Query,
) (map[evidenceapi.SubjectRef][]evidenceapi.Evidence, error) {
	if r.loads.Add(1) == 1 {
		// Until every other resolver has ended or waits, so that one that
		// could start a load beside this one has done so.
		synctest.Wait()
	}
	return map[evidenceapi.SubjectRef][]evidenceapi.Evidence{subjects[0]: make([]evidenceapi.Evidence, 250*100)}, nil
}

// TestUnitReleaseBundleLoadsOneAtATime: resolvers that run in parallel load
// the evidence of many files one after the other, so none starts once an
// earlier one has used the request's reads.
func TestUnitReleaseBundleLoadsOneAtATime(t *testing.T) {
	query := bundleQuery(aliases(5, `artifactsConnection(where: { hasEvidence: true }) { totalCount }`))
	synctest.Test(t, func(t *testing.T) {
		reader := &largeLoad{fakeReader: &fakeReader{}}
		got := ask(t, servedWith(reader, nil, manyArtifacts(1), io.Discard), query, nil)
		if !overBudget(got) || len(members(got, "errors")) != 5 {
			t.Errorf("answered %v, want each of the five refused", got["errors"])
		}
		if n := reader.loads.Load(); n != 1 {
			t.Errorf("%d loads started, want the first alone", n)
		}
	})
}
