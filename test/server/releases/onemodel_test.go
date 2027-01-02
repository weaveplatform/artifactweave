package releases_test

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/test/server/support/harness"
)

const graphQLPath = "/onemodel/api/v1/graphql"

// graph sends query as user, as a client does.
func (w *world) graph(user, query string) *httptest.ResponseRecorder {
	w.t.Helper()
	// Marshal cannot fail: the body is a map of strings.
	body, _ := json.Marshal(map[string]string{"query": query})
	return w.send(http.MethodPost, graphQLPath, user, string(body))
}

// graphData is the data of the answer to query, which must be a 200 without
// errors.
func (w *world) graphData(user, query string) map[string]any {
	w.t.Helper()
	rec := w.graph(user, query)
	doc := w.object(query, rec)
	data, ok := doc["data"].(map[string]any)
	if !ok || doc["errors"] != nil {
		w.t.Fatalf("%s\nas %s answered %s, want data and no errors", query, user, rec.Body)
	}
	return data
}

// getVersion is the query of selection on the version k.
func getVersion(k model.VersionKey, selection string) string {
	return fmt.Sprintf(`{ releaseBundleVersion { getVersion(repositoryKey: %q, name: %q, version: %q) { %s } } }`,
		k.Repository, k.Name, k.Version, selection)
}

// graphVersion is what getVersion answers user for k.
func (w *world) graphVersion(user string, k model.VersionKey, selection string) map[string]any {
	w.t.Helper()
	return in(w.graphData(user, getVersion(k, selection)), "releaseBundleVersion", "getVersion")
}

// in is the object at path below doc, nil when there is none.
func in(doc map[string]any, path ...string) map[string]any {
	for _, name := range path {
		doc, _ = doc[name].(map[string]any)
	}
	return doc
}

// nodes are the nodes of a connection's edges.
func nodes(connection map[string]any) []map[string]any {
	list, _ := connection["edges"].([]any)
	out := make([]map[string]any, 0, len(list))
	for _, e := range list {
		edge, _ := e.(map[string]any)
		out = append(out, in(edge, "node"))
	}
	return out
}

// graphRefused fails unless query answers user with 200, no data at path and
// one error with the text and the members of a refusal.
func (w *world) graphRefused(user, query, message string, path ...string) {
	w.t.Helper()
	rec := w.graph(user, query)
	doc := w.object(query, rec)
	list, _ := doc["errors"].([]any)
	if len(list) != 1 {
		w.t.Fatalf("%s\nas %s answered %s, want one error", query, user, rec.Body)
	}
	e, _ := list[0].(map[string]any)
	if want := map[string]any{"serviceName": "jfevd", "code": "DOWNSTREAM_SERVICE_ERROR"}; e["message"] != message ||
		!reflect.DeepEqual(e["extensions"], any(want)) {
		w.t.Fatalf("%s\nas %s answered the error %v, want %q with %v", query, user, e, message, want)
	}
	at, _ := doc["data"].(map[string]any)
	for _, name := range path {
		next, found := at[name]
		if !found {
			w.t.Fatalf("%s\nas %s answered %s, want %q to be null", query, user, rec.Body, path)
		}
		at, _ = next.(map[string]any)
	}
	if at != nil {
		w.t.Fatalf("%s\nas %s answered %s, want %q to be null", query, user, rec.Body, path)
	}
}

// approve posts an approval of the file at path of repository, whose content
// has the digest, as the administrator, and returns its record. extra is as
// in approval: the same statement is stored once for a file.
func (w *world) approve(sign func([]byte) string, repository, path, digest, extra string) map[string]any {
	w.t.Helper()
	return w.decoded("the evidence about "+repository+"/"+path,
		w.send(http.MethodPost, subjectRoute+repository+"/"+path, "admin", sign(approval(digest, extra))), http.StatusCreated)
}

// jfReleaseBundle is the query jf evd get --release-bundle sends about k, as
// evidence/get/get_release_bundle.go of jfrog-cli-evidence writes it. The
// form without attachments is the one it retries with.
func jfReleaseBundle(k model.VersionKey, revoked, predicate, attachments bool) string {
	all, first, node := "", "(first: 0)", "predicateSlug predicateType downloadPath verified signingKey { alias } createdBy createdAt subject { sha256 }"
	if attachments {
		node += " attachments { name sha256 type downloadPath }"
	}
	if predicate {
		node += " predicate"
	}
	if revoked {
		all, first = "(where: { includeRevoked: true })", "(first: 0, where: { includeRevoked: true })"
		node += " revoked revocation { revokedAt revokedBy }"
	}
	return getVersion(k, `evidenceConnection`+all+` { edges { node { `+node+` } } } `+
		`artifactsConnection(first: 1000, after: "YXJ0aWZhY3Q6MA==", where: { hasEvidence: true }) { totalCount edges { node { `+
		`sourceRepositoryPath packageType evidenceConnection`+first+` { totalCount edges { node { `+node+` } } } } } } `+
		`fromBuilds { name number startedAt evidenceConnection`+all+` { edges { node { `+node+` } } } }`)
}

// TestAccOneModelReleaseBundleJFQuery: each query jf sends about a version
// answers with the evidence of its statement, its evidenced files with
// theirs and its builds with theirs, and no error: with and without revoked
// evidence, with and without the predicates, and in the form without
// attachments. The version is a global one made from a project's build, so
// that build's evidence is read from the project's build-info repository.
func TestAccOneModelReleaseBundleJFQuery(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st)
		sign := w.signer()
		w.project("alpha")
		w.put("libs-local/svc/a.bin;build.name=svc;build.number=7", "with evidence")
		w.put("libs-local/svc/b.bin;build.name=svc;build.number=7", "without")
		buildRepository, document, buildSHA := w.publish("alpha", "svc", "7", runAt(0), []entry{{"a.bin", "with evidence"}, {"b.bin", "without"}}, nil)
		k := global("svc", "1.0.0")
		w.created("the create", w.create("admin", "async=false",
			fromBuilds("svc", "1.0.0", with(build("svc", "7"), "build_repository", buildRepository))), http.StatusCreated, k)

		// Each subject has one evidence and one that was revoked.
		for _, s := range []struct{ repository, path, digest string }{
			{k.Repository, k.ManifestPath(), w.digest(k)},
			{"libs-local", "svc/a.bin", sum("with evidence")},
			{buildRepository, document, buildSHA},
		} {
			w.approve(sign, s.repository, s.path, s.digest, "")
			name, _ := w.approve(sign, s.repository, s.path, s.digest, `,"stage":"OTHER"`)["name"].(string)
			w.must(w.send(http.MethodDelete, evidenceBase+"/evidence/"+s.repository+"/"+s.path+"/"+name, "admin", ""), http.StatusNoContent)
		}

		for _, c := range []struct{ revoked, predicate, attachments bool }{
			{false, false, true}, {true, false, true}, {false, true, true}, {true, true, true}, {false, false, false},
		} {
			data := w.graphData("admin", jfReleaseBundle(k, c.revoked, c.predicate, c.attachments))
			version := in(data, "releaseBundleVersion", "getVersion")
			evidence := func(what string, connection map[string]any, digest string) {
				t.Helper()
				found := nodes(connection)
				want := 1
				if c.revoked {
					want = 2
				}
				if len(found) != want {
					t.Fatalf("%+v: %s has %d evidence, want %d: %v", c, what, len(found), want, connection)
				}
				revoked := 0
				for _, e := range found {
					if e["predicateType"] != approvalType || e["verified"] != true || e["createdBy"] != "admin" ||
						!reflect.DeepEqual(e["subject"], any(map[string]any{"sha256": digest})) ||
						!reflect.DeepEqual(e["signingKey"], any(map[string]any{"alias": trustedAlias})) {
						t.Fatalf("%+v: the evidence of %s is %v", c, what, e)
					}
					if _, sent := e["attachments"]; sent != c.attachments {
						t.Fatalf("%+v: the evidence of %s has attachments %t", c, what, sent)
					}
					if c.predicate && !reflect.DeepEqual(e["predicate"], any(map[string]any{"approved": true})) {
						t.Fatalf("%+v: the predicate of %s is %v", c, what, e["predicate"])
					}
					if e["revoked"] == true {
						revoked++
						if in(e, "revocation")["revokedBy"] != "admin" {
							t.Fatalf("%+v: the revocation of %s is %v", c, what, e["revocation"])
						}
					}
				}
				if revoked != want-1 {
					t.Fatalf("%+v: %s has %d revoked evidence, want %d", c, what, revoked, want-1)
				}
			}
			evidence("the version", in(version, "evidenceConnection"), w.digest(k))

			artifacts := in(version, "artifactsConnection")
			files := nodes(artifacts)
			if artifacts["totalCount"] != 1.0 || len(files) != 1 || files[0]["sourceRepositoryPath"] != "libs-local/svc/a.bin" ||
				files[0]["packageType"] != "generic" {
				t.Fatalf("%+v: the evidenced files are %v", c, artifacts)
			}
			evidence("the file", in(files[0], "evidenceConnection"), sum("with evidence"))

			builds := entries(t, "the builds", version, "fromBuilds")
			if len(builds) != 1 || builds[0]["name"] != "svc" || builds[0]["number"] != "7" || builds[0]["startedAt"] != "2026-12-30T10:00:00.000Z" {
				t.Fatalf("%+v: the builds are %v", c, builds)
			}
			evidence("the build", in(builds[0], "evidenceConnection"), buildSHA)
		}
		if got := entries(t, "the builds", w.graphVersion("admin", k, "fromBuilds { repositoryKey }"), "fromBuilds"); got[0]["repositoryKey"] != buildRepository {
			t.Fatalf("the build was read from %v, want %s", got, buildRepository)
		}
	})
}

// TestAccOneModelReleaseBundleRepository: the two keys choose the storing
// repository, by the same name and version in the global one and in a
// project's, and keys that disagree or name no storing repository are
// refused. A version that is not complete is not found; a draft is read.
func TestAccOneModelReleaseBundleRepository(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st)
		w.project("alpha")
		w.put("libs-local/app/a.txt", "a")
		w.put("libs-local/app/b.txt", "b")
		w.version("app", "1.0.0", "libs-local/app/a.txt")
		w.must(w.create("admin", "project=alpha&async=false", fromArtifacts("app", "1.0.0", named("libs-local/app/b.txt")...)), http.StatusCreated)
		query := func(args string) string {
			return `{ releaseBundleVersion { getVersion(name: "app", version: "1.0.0"` + args + `) { artifactsConnection { edges { node { name } } } } } }`
		}
		const own = `repositoryKey: "alpha-release-bundles-v2"`
		for args, want := range map[string]string{
			``:                                      "a.txt",
			`, projectKey: ""`:                      "a.txt",
			`, projectKey: "default"`:               "a.txt",
			`, repositoryKey: ""`:                   "a.txt",
			`, projectKey: "alpha"`:                 "b.txt",
			`, ` + own:                              "b.txt",
			`, projectKey: "alpha", ` + own:         "b.txt",
			`, projectKey: "default", ` + own:       "b.txt",
			`, repositoryKey: "release-bundles-v2"`: "a.txt",
		} {
			version := in(w.graphData("admin", query(args)), "releaseBundleVersion", "getVersion")
			if got := column(nodes(in(version, "artifactsConnection")), "name"); !slices.Equal(got, []string{want}) {
				t.Fatalf("{%s} read the version of %q, want that of %s", args, got, want)
			}
		}
		const mixed = "repositoryKey and projectKey refer to different projects"
		for args, message := range map[string]string{
			`, projectKey: "beta", ` + own:                                       mixed,
			`, projectKey: "alpha", repositoryKey: "release-bundles-v2"`:         mixed,
			`, projectKey: "alpha", repositoryKey: "alpha-application-versions"`: "Repository alpha-application-versions not found",
			`, projectKey: "beta"`:                                               "Repository beta-release-bundles-v2 not found",
			`, repositoryKey: "beta-release-bundles-v2"`:                         "Repository beta-release-bundles-v2 not found",
			`, repositoryKey: "libs-local"`:                                      "Repository libs-local not found",
			`, repositoryKey: "none"`:                                            "Repository none not found",
		} {
			w.graphRefused("admin", query(args), message, "releaseBundleVersion", "getVersion")
		}

		failed := w.failed("broken", "1.0.0", 1)
		for _, k := range []model.VersionKey{failed, global("app", "9"), global("none", "1.0.0")} {
			w.graphRefused("admin", getVersion(k, "createdBy"), "Release bundle version "+k.Name+"/"+k.Version+" not found", "releaseBundleVersion", "getVersion")
		}
		draft := global("draft", "1.0.0")
		w.draftCreated("a draft", w.create("releaser", "async=false",
			drafted(fromArtifacts("draft", "1.0.0", named("libs-local/app/a.txt")...))), http.StatusCreated, draft)
		w.edit(draft, func(v *model.Version) { v.Created = tick(2) })
		got := w.graphVersion("admin", draft, "createdBy createdAt fromBuilds { name } evidenceConnection { totalCount }")
		if want := map[string]any{
			"createdBy": "releaser", "createdAt": "2026-03-01T12:00:02.000Z", "fromBuilds": nil,
			"evidenceConnection": map[string]any{"totalCount": 0.0},
		}; !reflect.DeepEqual(got, want) {
			t.Fatalf("a draft is %v, want %v", got, want)
		}
	})
}

// TestAccOneModelReleaseBundlePermissions: a caller without Read on a
// version gets the same answer whether it exists or not, and one with Read
// on it sees its files, with the evidence they may read and no other, which
// is neither counted nor found by hasEvidence. Two callers who ask at once
// each get their own answer.
func TestAccOneModelReleaseBundlePermissions(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st)
		sign := w.signer()
		w.grant("reader-app-1", accessapi.ResourceReleaseBundle, storing, "app/1.0.0/**", "reader", accessapi.ActionRead)
		w.put("libs-local/app/a.txt", "a")
		w.put("other-local/app/b.txt", "b")
		k := w.version("app", "1.0.0", "libs-local/app/a.txt", "other-local/app/b.txt")
		w.version("app", "2.0.0", "libs-local/app/a.txt")
		w.approve(sign, "libs-local", "app/a.txt", sum("a"), "")
		w.approve(sign, "other-local", "app/b.txt", sum("b"), "")

		for _, hidden := range []model.VersionKey{global("app", "2.0.0"), global("app", "3.0.0"), global("none", "1")} {
			w.graphRefused("reader", getVersion(hidden, "createdBy"),
				"no read permission for the repository: release-bundles-v2, path: "+hidden.Name+"/"+hidden.Version, "releaseBundleVersion", "getVersion")
		}

		selection := `all: artifactsConnection { totalCount edges { node { sourceRepositoryPath evidenceConnection { totalCount edges { node { createdBy } } } } } }
			evidenced: artifactsConnection(where: { hasEvidence: true }) { totalCount }
			bare: artifactsConnection(where: { hasEvidence: false }) { totalCount }`
		about := func(n int) map[string]any {
			edges := []any{}
			for range n {
				edges = append(edges, map[string]any{"node": map[string]any{"createdBy": "admin"}})
			}
			return map[string]any{"totalCount": float64(n), "edges": edges}
		}
		want := func(other int) map[string]any {
			return map[string]any{
				"all": map[string]any{"totalCount": 2.0, "edges": []any{
					map[string]any{"node": map[string]any{"sourceRepositoryPath": "libs-local/app/a.txt", "evidenceConnection": about(1)}},
					map[string]any{"node": map[string]any{"sourceRepositoryPath": "other-local/app/b.txt", "evidenceConnection": about(other)}},
				}},
				"evidenced": map[string]any{"totalCount": float64(1 + other)},
				"bare":      map[string]any{"totalCount": float64(1 - other)},
			}
		}
		var callers sync.WaitGroup
		for user, other := range map[string]int{"admin": 1, "reader": 0} {
			callers.Go(func() {
				for range 5 {
					var doc struct {
						Data   map[string]any `json:"data"`
						Errors []any          `json:"errors"`
					}
					rec := w.graph(user, getVersion(k, selection))
					err := json.Unmarshal(rec.Body.Bytes(), &doc)
					if got := in(doc.Data, "releaseBundleVersion", "getVersion"); err != nil || doc.Errors != nil || !reflect.DeepEqual(got, want(other)) {
						t.Errorf("%s was answered %s, want %v (%v)", user, rec.Body, want(other), err)
					}
				}
			})
		}
		callers.Wait()
	})
}

// manyFiles are n files of libs-local, f-000.txt and on, in an order that is
// not that of their paths. n has no factor 7.
func manyFiles(n int) []model.VersionFile {
	out := make([]model.VersionFile, 0, n)
	for i := range n {
		p := fmt.Sprintf("many/f-%03d.txt", i*7%n)
		out = append(out, model.VersionFile{
			PackageType: "generic", Path: p, SourceRepository: "libs-local", SHA256: sum(p), Size: int64(len(p)), Role: "STANDALONE", Position: i,
		})
	}
	return out
}

func after(text string) string {
	return fmt.Sprintf("after: %q", base64.StdEncoding.EncodeToString([]byte(text)))
}

// TestAccOneModelReleaseBundleArtifactPages: 250 files stored in another
// order are read in path order, 100 to a page unless less is asked for, and
// each once over the pages. A cursor past the end is an empty page and one
// of another form an error.
func TestAccOneModelReleaseBundleArtifactPages(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st)
		k := w.draft("many", "1.0.0", 1, manyFiles(250)...)
		paths := make([]string, 0, 250)
		for i := range 250 {
			paths = append(paths, fmt.Sprintf("many/f-%03d.txt", i))
		}
		page := func(args string) map[string]any {
			t.Helper()
			return in(w.graphVersion("admin", k, "artifactsConnection"+args+
				" { totalCount pageInfo { hasNextPage hasPreviousPage endCursor } edges { cursor node { path } } }"), "artifactsConnection")
		}
		for args, want := range map[string][2]int{
			"":                              {0, 100},
			"(first: 0)":                    {0, 100},
			"(first: 1000)":                 {0, 100},
			"(first: 7)":                    {0, 7},
			"(" + after("artifact:0") + ")": {0, 100},
			"(first: 3, " + after("artifact:10") + ")": {10, 13},
			"(" + after("artifact:200") + ")":          {200, 250},
			"(" + after("artifact:250") + ")":          {250, 250},
			"(" + after("artifact:9999") + ")":         {250, 250},
		} {
			got := page(args)
			if p := column(nodes(got), "path"); !slices.Equal(p, paths[want[0]:want[1]]) || got["totalCount"] != 250.0 {
				t.Fatalf("%s: %v files of %v, want files %v of 250", args, p, got["totalCount"], want)
			}
			if info := in(got, "pageInfo"); info["hasNextPage"] != (want[1] < 250) || info["hasPreviousPage"] != (want[0] > 0) {
				t.Fatalf("%s: the page information is %v", args, info)
			}
		}
		var walked []string
		for args, n := "", 0; ; n++ {
			got := page(args)
			walked = append(walked, column(nodes(got), "path")...)
			info := in(got, "pageInfo")
			if info["hasNextPage"] != true || n > 3 {
				break
			}
			args = fmt.Sprintf("(after: %q)", info["endCursor"])
		}
		if !slices.Equal(walked, paths) {
			t.Fatalf("the pages have %d files %v, want the 250 in path order", len(walked), walked)
		}
		for _, cursor := range []string{`after: "x"`, after("artifact"), after("artifact:x"), after("artifact:-1")} {
			w.graphRefused("admin", getVersion(k, "artifactsConnection("+cursor+") { totalCount }"), "failed parsing pagination cursor",
				"releaseBundleVersion", "getVersion", "artifactsConnection")
		}
	})
}

// TestAccOneModelReleaseBundleHasEvidence: true and false split the files of
// a version exactly, each with its own count and pages, whichever group of
// 100 files one is in. Revoked evidence does not count, and evidence about
// other content at a file's path neither.
func TestAccOneModelReleaseBundleHasEvidence(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st)
		sign := w.signer()
		k := w.draft("many", "1.0.0", 1, manyFiles(250)...)
		file := func(i int) string { return fmt.Sprintf("many/f-%03d.txt", i) }
		evidenced := []string{}
		for _, i := range []int{3, 99, 100, 249} {
			w.put("libs-local/"+file(i), file(i))
			w.approve(sign, "libs-local", file(i), sum(file(i)), "")
			evidenced = append(evidenced, file(i))
		}
		w.put("libs-local/"+file(5), file(5))
		name, _ := w.approve(sign, "libs-local", file(5), sum(file(5)), "")["name"].(string)
		w.must(w.send(http.MethodDelete, evidenceBase+"/evidence/libs-local/"+file(5)+"/"+name, "admin", ""), http.StatusNoContent)
		w.put("libs-local/"+file(6), "other content")
		w.approve(sign, "libs-local", file(6), sum("other content"), "")

		split := map[string][]string{}
		for _, has := range []string{"true", "false"} {
			args := ""
			for range 4 {
				c := in(w.graphVersion("admin", k, "artifactsConnection(where: { hasEvidence: "+has+" }"+args+
					") { totalCount pageInfo { hasNextPage endCursor } edges { node { path } } }"), "artifactsConnection")
				split[has] = append(split[has], column(nodes(c), "path")...)
				if want := map[string]any{"true": 4.0, "false": 246.0}[has]; c["totalCount"] != want {
					t.Fatalf("hasEvidence %s counts %v files, want %v", has, c["totalCount"], want)
				}
				if in(c, "pageInfo")["hasNextPage"] != true {
					break
				}
				args = fmt.Sprintf(", after: %q", in(c, "pageInfo")["endCursor"])
			}
		}
		if !slices.Equal(split["true"], evidenced) {
			t.Fatalf("the files with evidence are %q, want %q", split["true"], evidenced)
		}
		rest := []string{}
		for i := range 250 {
			if !slices.Contains(evidenced, file(i)) {
				rest = append(rest, file(i))
			}
		}
		if !slices.Equal(split["false"], rest) {
			t.Fatalf("the files without evidence are %q, want the other 246 in order", split["false"])
		}
	})
}

// TestAccOneModelReleaseBundleBudget: a walk over the 250 files of a version
// is three reads, so with the version's own read one query makes 83 of them
// and not 84.
func TestAccOneModelReleaseBundleBudget(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st)
		k := w.draft("many", "1.0.0", 1, manyFiles(250)...)
		walks := func(n int) string {
			var b strings.Builder
			for i := range n {
				fmt.Fprintf(&b, " a%d: artifactsConnection(where: { hasEvidence: true }) { totalCount }", i)
			}
			return getVersion(k, b.String())
		}
		if got := in(w.graphData("admin", walks(83)), "releaseBundleVersion", "getVersion"); len(got) != 83 {
			t.Fatalf("83 walks answered %d", len(got))
		}
		doc := w.object("84 walks", w.graph("admin", walks(84)))
		messages := column(entries(t, "84 walks", doc, "errors"), "message")
		if slices.Sort(messages); !slices.Equal(slices.Compact(messages), []string{"the query needs more than 250 reads of evidence; ask for less at once"}) {
			t.Fatalf("84 walks answered the errors %q", messages)
		}
	})
}

// TestAccOneModelSearchEvidenceByReleaseBundle: a search for the evidence of
// a release bundle version by its entity returns that of its signed
// statement, a promotion's record included; without an id, that of every
// version of the project, or of the global repository. The scope is a project or
// none, and a caller without Read on the version is refused the same
// whether or not it exists.
func TestAccOneModelSearchEvidenceByReleaseBundle(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st).stages()
		sign := w.signer()
		w.project("alpha")
		w.put("libs-local/app/a.txt", "a")
		one, two := w.version("app", "1.0.0", "libs-local/app/a.txt"), w.version("app", "2.0.0", "libs-local/app/a.txt")
		w.must(w.create("admin", "project=alpha&async=false", fromArtifacts("app", "1.0.0", named("libs-local/app/a.txt")...)), http.StatusCreated)
		own := model.VersionKey{Repository: "alpha-" + storing, Name: "app", Version: "1.0.0"}
		w.promoted("to DEV", w.promote("admin", one, "async=false", `{"stage":"DEV"}`), http.StatusCreated, one, "DEV", "", "dev-local", "dev-two")
		for _, k := range []model.VersionKey{one, two, own} {
			w.approve(sign, k.Repository, k.ManifestPath(), w.digest(k), "")
		}
		w.approve(sign, "libs-local", "app/a.txt", sum("a"), "")

		search := func(subject string) string {
			return `{ evidence { searchEvidence(where: { hasSubjectWith: { entityType: "release-bundle-version"` + subject +
				` } }) { totalCount edges { node { evidenceId } } } } }`
		}
		ids := func(keys ...model.VersionKey) []string {
			out := []string{}
			for _, k := range keys {
				for _, e := range w.evidenceRecords(k.Repository, k.ManifestPath()) {
					out = append(out, e.ID)
				}
			}
			slices.Sort(out)
			return out
		}
		if n := len(ids(one)); n != 2 {
			t.Fatalf("the promoted version has %d evidence, want the promotion's and the approval", n)
		}
		for subject, want := range map[string][]string{
			`, entityId: "app/1.0.0"`:                      ids(one),
			`, entityId: "app/2.0.0"`:                      ids(two),
			`, entityId: "app/1.0.0", projectKey: "alpha"`: ids(own),
			`, entityId: "app/2.0.0", projectKey: "alpha"`: {},
			`, entityId: "none/1"`:                         {},
			``:                                             ids(one, two),
			`, projectKey: "alpha"`:                        ids(own),
		} {
			c := in(w.graphData("admin", search(subject)), "evidence", "searchEvidence")
			got := column(nodes(c), "evidenceId")
			slices.Sort(got)
			if !slices.Equal(got, want) || c["totalCount"] != float64(len(want)) {
				t.Fatalf("{%s} found %q and counted %v, want %q", subject, got, c["totalCount"], want)
			}
		}

		const scope = `use project= (or omit for default); repo and application are not allowed for entity type "release-bundle-version"`
		for subject, message := range map[string]string{
			`, entityId: "app/1.0.0", repositoryKey: "release-bundles-v2"`: scope,
			`, entityId: "app/1.0.0", applicationKey: "a"`:                 scope,
			`, entityId: ""`:        "entity id must not be empty",
			`, entityId: "app"`:     "release-bundle-version entity id must be {name}/{version}",
			`, entityId: "app/1/2"`: "release-bundle-version entity id must be {name}/{version}",
		} {
			w.graphRefused("admin", search(subject), message)
		}
		for _, id := range []string{"app/1.0.0", "app/9", "none/1"} {
			w.graphRefused("reader", search(`, entityId: "`+id+`"`), "subject not found")
		}
		if c := in(w.graphData("reader", search("")), "evidence", "searchEvidence"); c["totalCount"] != 0.0 || len(nodes(c)) != 0 {
			t.Fatalf("a caller without Read found %v", c)
		}
		w.graphRefused("admin", `{ evidence { searchEvidence(where: { hasSubjectWith: { entityType: "application-version", entityId: "a/1" } }) { totalCount } } }`,
			"application-version subjects are not supported before phase P25")
	})
}

// TestAccOneModelReleaseBundleErrorsAnswer200: every refusal of these fields
// is a 200 with the error in its body. A request that is not executed is
// still 400, 401 or 413.
func TestAccOneModelReleaseBundleErrorsAnswer200(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st)
		w.put("libs-local/app/a.txt", "a")
		k := w.version("app", "1.0.0", "libs-local/app/a.txt")
		w.approve(w.signer(), k.Repository, k.ManifestPath(), w.digest(k), "")
		at := []string{"releaseBundleVersion", "getVersion"}
		for query, message := range map[string]string{
			getVersion(global("", "1"), "createdBy"):                                                     "subject path contains invalid path segments",
			getVersion(global("app", "9"), "createdBy"):                                                  "Release bundle version app/9 not found",
			getVersion(model.VersionKey{Repository: "none", Name: "app", Version: "1.0.0"}, "createdBy"): "Repository none not found",
		} {
			w.graphRefused("admin", query, message, at...)
		}
		for field, message := range map[string]string{
			`artifactsConnection(after: "x") { totalCount }`:                                          "failed parsing pagination cursor",
			`evidenceConnection(after: "x") { totalCount edges { cursor } }`:                          "after is not a cursor of this list",
			`evidenceConnection { edges { node { subject { evidenceConnection { totalCount } } } } }`: "evidenceConnection cannot be selected inside another evidenceConnection",
		} {
			name, _, _ := strings.Cut(field, "(")
			name, _, _ = strings.Cut(name, " ")
			w.graphRefused("admin", getVersion(k, field), message, append(slices.Clone(at), name)...)
		}
		if doc := w.object("an unknown field", w.graph("admin", getVersion(k, "nosuch"))); doc["errors"] == nil {
			t.Fatalf("an unknown field answered %v", doc)
		}
		w.must(w.graph("", getVersion(k, "createdBy")), http.StatusUnauthorized)
		w.must(w.send(http.MethodPost, graphQLPath, "admin", "{"), http.StatusBadRequest)
		w.must(w.send(http.MethodPost, graphQLPath, "admin", `{"query":"`+strings.Repeat(" ", 1<<20)+`"}`), http.StatusRequestEntityTooLarge)
	})
}
