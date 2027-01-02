package evidence_test

import (
	"crypto/ed25519"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	evidenceapi "github.com/weaveplatform/artifactweave/internal/evidence/api"
	"github.com/weaveplatform/artifactweave/test/server/support"
	"github.com/weaveplatform/artifactweave/test/server/support/harness"
)

const graphQLPath = "/onemodel/api/v1/graphql"

// The bodies jf 2.139.0 sends, byte for byte, about org/app/1.0/app-1.0.jar
// of libs-local and about the entity sbom app/1. Its source is
// github.com/jfrog/jfrog-cli-evidence at 79be0b09; each names the file that
// holds its template, whose fields evidence/utils/graphql_builder.go
// writes. A body without attachments is the one jf retries with.
const (
	// evidence/get/get_custom.go: jf evd get.
	getFile = `{"query":"{ evidence { searchEvidence( where: { hasSubjectWith: { repositoryKey: \"libs-local\", path: \"org/app/1.0\", name: \"app-1.0.jar\"}} ) { totalCount edges { node { predicateSlug predicateType downloadPath verified signingKey { alias } createdBy createdAt subject { sha256 } attachments { name sha256 type downloadPath } } } } } }"}`
	// The same with --include-predicate and --include-revoked.
	getFileAll = `{"query":"{ evidence { searchEvidence( where: { hasSubjectWith: { repositoryKey: \"libs-local\", path: \"org/app/1.0\", name: \"app-1.0.jar\"}, includeRevoked: true} ) { totalCount edges { node { predicateSlug predicateType downloadPath verified signingKey { alias } createdBy createdAt subject { sha256 } attachments { name sha256 type downloadPath } predicate revoked revocation { revokedAt revokedBy } } } } } }"}`
	getFileOld = `{"query":"{ evidence { searchEvidence( where: { hasSubjectWith: { repositoryKey: \"libs-local\", path: \"org/app/1.0\", name: \"app-1.0.jar\"}} ) { totalCount edges { node { predicateSlug predicateType downloadPath verified signingKey { alias } createdBy createdAt subject { sha256 } } } } } }"}`
	// evidence/get/get_entity.go: jf evd get --entity-type.
	getEntity = `{"query":"{ evidence { searchEvidence( where: { hasSubjectWith: { entityType: \"sbom\", entityId: \"app/1\", repositoryKey: \"libs-local\" }} ) { totalCount edges { node { predicateSlug predicateType downloadPath verified signingKey { alias } createdBy createdAt subject { sha256 fullPath repositoryKey path name } attachments { name sha256 type downloadPath } } } } } }"}`
	// evidence/verify/verify_base.go: jf evd verify --public-keys.
	verifyFile = `{"query":"{ evidence { searchEvidence( where: { hasSubjectWith: { repositoryKey: \"libs-local\", path: \"org/app/1.0\", name: \"app-1.0.jar\" }} ) { edges { cursor node { downloadPath predicateType createdAt createdBy verified subject { sha256 } attachments { name sha256 type downloadPath } } } } } }"}`
	// The same with --use-artifactory-keys.
	verifyFileKeys = `{"query":"{ evidence { searchEvidence( where: { hasSubjectWith: { repositoryKey: \"libs-local\", path: \"org/app/1.0\", name: \"app-1.0.jar\" }} ) { edges { cursor node { downloadPath predicateType createdAt createdBy verified subject { sha256 } attachments { name sha256 type downloadPath } signingKey {alias, publicKey} } } } } }"}`
	// evidence/verify/verify_entity.go: jf evd verify --entity-type.
	verifyEntity = `{"query":"{ evidence { searchEvidence( where: { hasSubjectWith: { entityType: \"sbom\", entityId: \"app/1\", repositoryKey: \"libs-local\" }} ) { edges { cursor node { downloadPath predicateType createdAt createdBy subject { sha256 } attachments { name sha256 type downloadPath } signingKey {alias, publicKey} } } } } }"}`
)

// graph posts body as user, as jf does.
func (w *fileWorld) graph(user, body string) *httptest.ResponseRecorder {
	w.t.Helper()
	headers := map[string]string{"Content-Type": "application/json"}
	if user != "" {
		headers["Authorization"] = support.Basic(user, "pw")["Authorization"]
	}
	return support.Do(w.t, w.h, http.MethodPost, graphQLPath, headers, body)
}

// queryBody is the request body of query.
func queryBody(query string) string {
	body, _ := json.Marshal(map[string]string{"query": query})
	return string(body)
}

// evidenceData is data.evidence of the answer to body, which must be a 200
// without errors.
func (w *fileWorld) evidenceData(user, body string) map[string]any {
	w.t.Helper()
	rec := w.must(w.graph(user, body), http.StatusOK)
	doc := decoded(w.t, rec)
	data, _ := doc["data"].(map[string]any)
	found, ok := data["evidence"].(map[string]any)
	if !ok || doc["errors"] != nil {
		w.t.Fatalf("%s\nas %s answered %s, want data.evidence and no errors", body, user, rec.Body)
	}
	return found
}

// edgesOf is the edges of a connection.
func edgesOf(t *testing.T, connection any) []map[string]any {
	t.Helper()
	c, _ := connection.(map[string]any)
	list, ok := c["edges"].([]any)
	if !ok {
		t.Fatalf("%v has no edges", connection)
	}
	out := make([]map[string]any, len(list))
	for i, e := range list {
		out[i], _ = e.(map[string]any)
	}
	return out
}

// nodeIDs is the evidenceId of each edge's node, in order.
func nodeIDs(t *testing.T, connection any) []string {
	t.Helper()
	out := []string{}
	for _, e := range edgesOf(t, connection) {
		node, _ := e["node"].(map[string]any)
		id, _ := node["evidenceId"].(string)
		out = append(out, id)
	}
	return out
}

// graphDate is t as a Date is answered.
func graphDate(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000Z") }

// graphNode is what the fields jf asks for in every query answer for e.
func graphNode(e evidenceapi.Evidence) map[string]any {
	attachments := []any{}
	for _, a := range e.Attachments {
		var mediaType any
		if a.Type != "" {
			mediaType = a.Type
		}
		attachments = append(attachments, map[string]any{
			"name": a.Name, "sha256": a.SHA256, "type": mediaType, "downloadPath": e.Subject.Repository + "/" + a.Path,
		})
	}
	return map[string]any{
		"downloadPath": e.Subject.Repository + "/" + e.Path, "predicateType": e.PredicateType,
		"createdAt": graphDate(e.CreatedAt), "createdBy": e.CreatedBy,
		"subject": map[string]any{"sha256": e.Subject.SHA256}, "attachments": attachments,
	}
}

// TestAccOneModelClientQueries: each query jf sends answers 200 with the
// subject's evidence, newest first, and exactly the fields asked for: the
// attachments, the signed predicate, the revocation and the trusted key's
// text.
func TestAccOneModelClientQueries(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newFileWorld(t, st)
		const otherPath = "org/other.bin"
		w.put("libs-local/"+reportPath, reportContent)
		w.put("libs-local/"+otherPath, "other")
		w.about(appPath, appContent, "")
		attached, _ := w.created("alice", "libs-local/"+appPath, withAttachment(appContent, "signer", w.sign))["id"].(string)
		revoked := w.about(appPath, appContent, `,"stage":"withdrawn"`)
		w.revoke(revoked)
		// Another subject's evidence, which none of the queries about the
		// first may return. The id jf's own test sends has a slash, which no
		// create takes, so the record is stored as it is.
		entity := subjectOf(otherPath, "other")
		entity.Type, entity.EntityType, entity.EntityID = evidenceapi.SubjectEntity, "sbom", "app/1"
		w.insert(evidenceapi.Evidence{
			ID: "entity", Subject: entity, Name: "sbom.json", Path: ".evidence/sbom.json", SHA256: sha256Hex("sbom"),
			PredicateType: slsaType, PredicateSlug: "slsa-provenance", CreatedAt: time.Unix(1_700_000_000, 123_456_000), CreatedBy: "alice",
			Verdict: w.record(attached).Verdict,
		})
		if len(w.record(attached).Attachments) != 1 {
			t.Fatalf("the fixture has no attachment: %+v", w.record(attached))
		}

		get := func(e evidenceapi.Evidence, change func(map[string]any)) map[string]any {
			node := graphNode(e)
			node["predicateSlug"], node["verified"] = e.PredicateSlug, true
			node["signingKey"] = map[string]any{"alias": "signer"}
			change(node)
			return node
		}
		verify := func(verified, keys bool) func(evidenceapi.Evidence) map[string]any {
			return func(e evidenceapi.Evidence) map[string]any {
				node := graphNode(e)
				if verified {
					node["verified"] = true
				}
				if keys {
					node["signingKey"] = map[string]any{"alias": "signer", "publicKey": "the key"}
				}
				return node
			}
		}
		for _, c := range []struct {
			name, body string
			revoked    bool
			entity     bool
			total      bool
			node       func(evidenceapi.Evidence) map[string]any
		}{
			{name: "evd get", body: getFile, total: true, node: func(e evidenceapi.Evidence) map[string]any {
				return get(e, func(map[string]any) {})
			}},
			{name: "evd get with the predicate and revoked evidence", body: getFileAll, revoked: true, total: true, node: func(e evidenceapi.Evidence) map[string]any {
				return get(e, func(node map[string]any) {
					node["predicate"] = map[string]any{"builder": "ci"}
					node["revoked"], node["revocation"] = false, nil
					if e.ID == revoked {
						node["revoked"] = true
						node["revocation"] = map[string]any{"revokedAt": graphDate(e.RevokedAt), "revokedBy": "admin"}
					}
				})
			}},
			{name: "evd get without attachments", body: getFileOld, total: true, node: func(e evidenceapi.Evidence) map[string]any {
				return get(e, func(node map[string]any) { delete(node, "attachments") })
			}},
			{name: "evd get for an entity", body: getEntity, entity: true, total: true, node: func(e evidenceapi.Evidence) map[string]any {
				return get(e, func(node map[string]any) {
					node["subject"] = map[string]any{
						"sha256": sha256Hex("other"), "fullPath": "libs-local/" + otherPath, "repositoryKey": "libs-local", "path": "org", "name": "other.bin",
					}
				})
			}},
			{name: "evd verify", body: verifyFile, node: verify(true, false)},
			{name: "evd verify with the server's keys", body: verifyFileKeys, node: verify(true, true)},
			{name: "evd verify for an entity", body: verifyEntity, entity: true, node: verify(false, true)},
		} {
			var records []evidenceapi.Evidence
			for _, e := range w.records() {
				if (e.ID == "entity") == c.entity && (c.revoked || e.RevokedAt.IsZero()) {
					records = append(records, e)
				}
			}
			var want []any
			for _, id := range newestFirst(records) {
				want = append(want, c.node(w.record(id)))
			}
			for _, user := range []string{"bob", "admin"} {
				search, _ := w.evidenceData(user, c.body)["searchEvidence"].(map[string]any)
				var got []any
				for _, e := range edgesOf(t, search) {
					node, _ := e["node"].(map[string]any)
					if key, _ := node["signingKey"].(map[string]any); key["publicKey"] != nil {
						key["publicKey"] = w.keyIn(key["publicKey"])
					}
					if cursor, _ := e["cursor"].(string); !c.total && cursor == "" {
						t.Errorf("%s: an edge has no cursor: %v", c.name, e)
					}
					got = append(got, node)
				}
				if !reflect.DeepEqual(got, want) {
					t.Errorf("%s as %s:\n%v, want\n%v", c.name, user, got, want)
				}
				if total, asked := search["totalCount"]; asked != c.total || asked && total != float64(len(want)) {
					t.Errorf("%s as %s: totalCount %v, want %d: %t", c.name, user, total, len(want), c.total)
				}
			}
		}
	})
}

// keyIn is "the key" when text is a PEM block of the world's public key,
// which is how jf reads it, and text itself when it is not.
func (w *fileWorld) keyIn(text any) any {
	s, _ := text.(string)
	block, _ := pem.Decode([]byte(s))
	if block == nil {
		return text
	}
	pub, err := x509.ParsePKIXPublicKey(block.Bytes)
	if key, ok := pub.(ed25519.PublicKey); err != nil || !ok || !key.Equal(w.priv.Public()) {
		return text
	}
	return "the key"
}

// TestAccOneModelPermissions: callers whose rights differ, asking at once
// over the one schema, each see the evidence they may read and no more, in
// the edges, in totalCount and in both single reads; evidence they may not
// read is answered byte for byte as evidence that does not exist; and
// without a user the answer is 401, also with anonymous access on.
func TestAccOneModelPermissions(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newFileWorld(t, st)
		w.put("libs-local/"+secretPath, secretContent)
		open, secret := w.about(appPath, appContent, ""), w.about(secretPath, secretContent, "")
		w.insert(evidenceapi.Evidence{ID: "second", Subject: subjectOf(appPath, appContent), CreatedAt: time.Unix(60, 0)})

		const (
			search = `{ evidence { searchEvidence(where: { hasSubjectWith: { repositoryKey: "libs-local" } }) { totalCount edges { node { evidenceId } } } } }`
			byID   = `{ evidence { getEvidenceById(id: "%s") { evidenceId subject { evidenceConnection { totalCount } } } } }`
			byName = `{ evidence { getEvidence(repositoryKey: "libs-local", path: "%s", name: "%s") { evidenceId } } }`
		)
		var wg sync.WaitGroup
		for range 8 {
			for user, want := range map[string][]string{"admin": {open, secret, "second"}, "bob": {open, "second"}, "carol": {}} {
				wg.Go(func() {
					found, _ := w.evidenceData(user, queryBody(search))["searchEvidence"].(map[string]any)
					got := nodeIDs(t, found)
					slices.Sort(got)
					sorted := slices.Sorted(slices.Values(want))
					if len(got) != len(want) || !slices.Equal(got, sorted) || found["totalCount"] != float64(len(want)) {
						t.Errorf("%s finds %v of %v, want %v", user, got, found["totalCount"], sorted)
					}
				})
			}
		}
		wg.Wait()

		answer := func(user, query string) string {
			return w.must(w.graph(user, queryBody(query)), http.StatusOK).Body.String()
		}
		for id, e := range map[string]evidenceapi.Evidence{open: w.record(open), secret: w.record(secret)} {
			for _, c := range []struct{ query, missing, want string }{
				{
					fmt.Sprintf(byID, id), fmt.Sprintf(byID, "0123abcd"),
					`{"data":{"evidence":{"getEvidenceById":{"evidenceId":"` + id + `","subject":{"evidenceConnection":{"totalCount":%d}}}}}}`,
				},
				{
					fmt.Sprintf(byName, e.Subject.Path, e.Name), fmt.Sprintf(byName, "closed/nothing.bin", e.Name),
					`{"data":{"evidence":{"getEvidence":{"evidenceId":"` + id + `"}}}}`,
				},
			} {
				want := c.want
				if strings.Contains(want, "%d") {
					want = fmt.Sprintf(want, map[string]int{open: 2, secret: 1}[id])
				}
				if got := strings.TrimSpace(answer("admin", c.query)); got != want {
					t.Errorf("the administrator reads %s, want %s", got, want)
				}
				for _, user := range []string{"bob", "carol"} {
					got, missing := answer(user, c.query), answer(user, c.missing)
					if user == "bob" && id == open {
						if strings.TrimSpace(got) != want {
							t.Errorf("bob reads %s, want %s", got, want)
						}
						continue
					}
					if got != missing || !strings.Contains(got, ":null") || strings.Contains(got, "errors") {
						t.Errorf("%s reads %s, and %s where there is none", user, got, missing)
					}
				}
			}
		}

		for _, anonymous := range []bool{false, true} {
			w.anonymous(anonymous)
			rec := w.graph("", queryBody(search))
			doc := decoded(t, rec)
			if message, _ := doc["message"].(string); rec.Code != http.StatusUnauthorized || len(doc) != 2 || doc["code"] != "Unauthorized" || message == "" {
				t.Errorf("anonymous access %t: %d %s, want 401 with code and message", anonymous, rec.Code, rec.Body)
			}
		}
	})
}

// TestAccOneModelRevoked: revoked evidence is in no read that does not ask
// for it, and in each that sets includeRevoked, marked with who revoked it
// and when. Content overwritten since hides its evidence from both.
func TestAccOneModelRevoked(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newFileWorld(t, st)
		kept, gone := w.about(appPath, appContent, ""), w.about(appPath, appContent, `,"stage":"withdrawn"`)
		w.revoke(gone)
		record := w.record(gone)
		const node = `evidenceId verified revoked revocation { revokedAt revokedBy }`
		read := func(selection string) any {
			t.Helper()
			for _, found := range w.evidenceData("bob", queryBody(`{ evidence { `+selection+` } }`)) {
				return found
			}
			return nil
		}
		revoked := map[string]any{
			"evidenceId": gone, "verified": true, "revoked": true,
			"revocation": map[string]any{"revokedAt": graphDate(record.RevokedAt), "revokedBy": "admin"},
		}
		for _, c := range []struct{ name, query string }{
			{"by id", `getEvidenceById(id: "` + gone + `"%s) { ` + node + ` }`},
			{"by name", `getEvidence(repositoryKey: "libs-local", path: "` + appPath + `", name: "` + record.Name + `", sha256: "` + record.SHA256 + `"%s) { ` + node + ` }`},
		} {
			for _, flag := range []string{"", ", includeRevoked: false"} {
				if got := read(fmt.Sprintf(c.query, flag)); got != nil {
					t.Errorf("%s%s: %v, want null", c.name, flag, got)
				}
			}
			if got := read(fmt.Sprintf(c.query, ", includeRevoked: true")); !reflect.DeepEqual(got, revoked) {
				t.Errorf("%s with includeRevoked: %v, want %v", c.name, got, revoked)
			}
		}

		search := func(flag string) any {
			return read(`searchEvidence(where: { hasSubjectWith: { repositoryKey: "libs-local" }` + flag + ` }) { totalCount edges { node { ` + node + ` } } }`)
		}
		about := func(where string) any {
			found, _ := read(`getEvidenceById(id: "` + kept + `") { subject { evidenceConnection` + where + ` { totalCount edges { node { ` + node + ` } } } } }`).(map[string]any)
			subject, _ := found["subject"].(map[string]any)
			return subject["evidenceConnection"]
		}
		for name, c := range map[string]struct {
			without, with any
		}{
			"a search":                      {search(""), search(", includeRevoked: true")},
			"the subject's connection":      {about(""), about("(where: { includeRevoked: true })")},
			"a search with the flag false":  {search(", includeRevoked: false"), search(", includeRevoked: true")},
			"a connection's flag set false": {about("(where: { includeRevoked: false })"), about("(where: { includeRevoked: true })")},
		} {
			if got := nodeIDs(t, c.without); !slices.Equal(got, []string{kept}) {
				t.Errorf("%s: %v, want the evidence not revoked", name, got)
			}
			got := nodeIDs(t, c.with)
			if want := newestFirst([]evidenceapi.Evidence{w.record(kept), record}); !slices.Equal(got, want) {
				t.Errorf("%s with includeRevoked: %v, want %v", name, got, want)
			}
			for i, e := range edgesOf(t, c.with) {
				if got[i] == gone && !reflect.DeepEqual(e["node"], any(revoked)) {
					t.Errorf("%s with includeRevoked: %v, want %v", name, e["node"], revoked)
				}
			}
			total := func(connection any) any {
				found, _ := connection.(map[string]any)
				return found["totalCount"]
			}
			if total(c.without) != 1.0 || total(c.with) != 2.0 {
				t.Errorf("%s counts %v, and %v with includeRevoked; want 1 and 2", name, total(c.without), total(c.with))
			}
		}

		w.put("libs-local/"+appPath, "another application")
		if got := nodeIDs(t, search(", includeRevoked: true")); len(got) != 0 {
			t.Errorf("evidence of overwritten content is found: %v", got)
		}
		if got := read(`getEvidenceById(id: "` + kept + `") { evidenceId }`); got != nil {
			t.Errorf("evidence of overwritten content is read: %v", got)
		}
	})
}

// TestAccOneModelPages: 105 records are returned once each, newest first,
// however many a page asks for; first defaults to 100 and is held to 1 to
// 100; a page past the end is empty; a subject's connection pages in the
// order asked for; and a cursor that is not of the list is refused.
func TestAccOneModelPages(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newFileWorld(t, st)
		const count = 105
		var newest, byName []string
		for n := count; n >= 1; n-- {
			id := fmt.Sprintf("r%03d", n)
			// The name's order is the reverse of the time's.
			w.insert(evidenceapi.Evidence{
				ID: id, Name: id, Subject: subjectOf(appPath, appContent), CreatedAt: time.Unix(int64(n)*60, 0),
			})
			newest = append(newest, id)
		}
		byName = slices.Clone(newest)
		slices.Reverse(byName)

		const fields = `{ totalCount edges { cursor node { evidenceId } } pageInfo { hasNextPage hasPreviousPage startCursor endCursor } }`
		// page checks a page's own facts and returns its ids and the
		// cursor of its last edge.
		page := func(name string, connection any, after string) (ids []string, next bool, end string) {
			t.Helper()
			ids = nodeIDs(t, connection)
			c, _ := connection.(map[string]any)
			info, _ := c["pageInfo"].(map[string]any)
			next, _ = info["hasNextPage"].(bool)
			var first, last any
			if edges := edgesOf(t, connection); len(edges) > 0 {
				first, last = edges[0]["cursor"], edges[len(edges)-1]["cursor"]
			}
			if info["startCursor"] != first || info["endCursor"] != last || info["hasPreviousPage"] != (after != "") || c["totalCount"] != float64(count) {
				t.Errorf("%s: pageInfo %v and totalCount %v of a page from %v to %v", name, info, c["totalCount"], first, last)
			}
			end, _ = last.(string)
			return ids, next, end
		}
		quoted := func(after string) string {
			if after == "" {
				return ""
			}
			return `, after: "` + after + `"`
		}
		search := func(args string) string {
			return `{ evidence { searchEvidence(where: { hasSubjectWith: { repositoryKey: "libs-local" } }` + args + `) ` + fields + ` } }`
		}
		connection := func(args string) string {
			return `{ evidence { getEvidenceById(id: "r001") { subject { evidenceConnection(orderBy: { field: NAME, direction: ASC }` + args + `) ` + fields + ` } } } }`
		}
		searched := func(args string) any { return w.evidenceData("bob", queryBody(search(args)))["searchEvidence"] }
		connected := func(args string) any {
			found, _ := w.evidenceData("bob", queryBody(connection(args)))["getEvidenceById"].(map[string]any)
			subject, _ := found["subject"].(map[string]any)
			return subject["evidenceConnection"]
		}

		for args, want := range map[string]int{"": 100, ", first: 0": 100, ", first: 1": 1, ", first: 100": 100, ", first: 101": 100} {
			if ids, next, _ := page("a search with"+args, searched(args), ""); !slices.Equal(ids, newest[:want]) || !next {
				t.Errorf("a search with{%s}: %v, more %t; want the newest %d and more", args, ids, next, want)
			}
		}
		for _, list := range []struct {
			name string
			read func(args string) any
			want []string
		}{{"searchEvidence", searched, newest}, {"evidenceConnection", connected, byName}} {
			for _, size := range []int{35, 40, 100} {
				name := fmt.Sprintf("%s in pages of %d", list.name, size)
				var all []string
				after, end := "", ""
				for range count {
					var ids []string
					var next bool
					ids, next, end = page(name, list.read(fmt.Sprintf(", first: %d%s", size, quoted(after))), after)
					all = append(all, ids...)
					if !next {
						break
					}
					after = end
				}
				if !slices.Equal(all, list.want) {
					t.Errorf("%s: %v, want %v", name, all, list.want)
				}
				if ids, next, _ := page(name+", past the end", list.read(quoted(end)), end); len(ids) != 0 || next {
					t.Errorf("%s, past the end: %v, more %t", name, ids, next)
				}
			}
		}

		_, _, ofNames := page("evidenceConnection", connected(", first: 1"), "")
		for name, c := range map[string]struct{ query, place, data string }{
			"a cursor that is none": {
				search(quoted("nonsense")), `"path":["evidence","searchEvidence"]`, `"data":null`,
			},
			"a cursor of another order": {
				search(quoted(ofNames)), `"path":["evidence","searchEvidence"]`, `"data":null`,
			},
			"a connection's cursor that is none": {
				connection(quoted("nonsense")), `"path":["evidence","getEvidenceById","subject","evidenceConnection"]`,
				`"data":{"evidence":{"getEvidenceById":{"subject":null}}}`,
			},
		} {
			body := w.must(w.graph("bob", queryBody(c.query)), http.StatusOK).Body.String()
			for _, part := range []string{`"message":"after is not a cursor of this list"`, c.place, c.data, `"code":"DOWNSTREAM_SERVICE_ERROR","serviceName":"jfevd"`} {
				if !strings.Contains(body, part) {
					t.Errorf("%s: %s, want %s", name, body, part)
				}
			}
		}
	})
}
