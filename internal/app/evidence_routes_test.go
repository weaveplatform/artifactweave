package app

import (
	"testing"

	"github.com/google/go-cmp/cmp"
)

// TestAccEvidenceWildcardRoutes: each documented Evidence operation that
// is not served yet answers its own 501 in the Evidence envelope, and a
// path that names none of them answers 404 (#2761, FND-01). The prefix
// route that answered 501 for everything below /evidence/ is gone, so a
// client can tell an operation that is not served yet from a path that
// does not exist.
//
// A subject path, a selector and an entity id hold slashes, which a chi
// {param} does not match: the escaped spelling routes to the {param}
// pattern and the unescaped one to the wildcard beside it, and both must
// reach the same operation. A stub names its operation in the message, so
// no other route's 501 passes for it; the create for a file and the read
// by subject, which are served (#2767, EVD-01), give both spellings the
// same answer about the same file. The search and the read by id are
// served too (#2772, EVD-04) and answer their own refusals; an id holds no
// slash, so a path with one below evidence-by-id names no operation. The
// revocation is served (#2773, EVD-05) and splits both spellings of its
// selector alike. The statement preparation is served (#2771, EVD-03): its
// path is one of the selector's parent, and a POST there is never taken
// for a selector.
func TestAccEvidenceWildcardRoutes(t *testing.T) {
	h := statusFixture(t, false)
	const base = "/evidence/api/v1"
	handwritten := func(method, template string) string {
		return method + " " + base + template + " is specified but not implemented yet"
	}
	for _, c := range []struct {
		name, method, path, body string
		status                   int
		message                  string
	}{
		{"deployEvidence, one segment", "POST", "/subject/libs-local", "{}", 400, "the path is not a repository key and a path"},
		{"deployEvidence, escaped", "POST", "/subject/libs-local%2Fa%2Fb%2Fc.txt", "{}", 404, "File not found: libs-local/a/b/c.txt"},
		{"deployEvidence, unescaped", "POST", "/subject/libs-local/a/b/c.txt", "{}", 404, "File not found: libs-local/a/b/c.txt"},
		{"getEvidenceBySubject, one segment", "GET", "/subject/libs-local", "", 400, "the path is not a repository key and a path"},
		{"getEvidenceBySubject, escaped", "GET", "/subject/no-such-repo%2Fa%2Fb%2Fc.txt", "", 404, "Repository no-such-repo not found"},
		{"getEvidenceBySubject, unescaped", "GET", "/subject/no-such-repo/a/b/c.txt", "", 404, "Repository no-such-repo not found"},
		{
			"prepareEvidence", "POST", "/evidence/prepare", `{"predicate":{},"predicate_type":"t","subject":{"subject_type":"nothing"}}`, 400,
			"Key: 'IntotoStatementGenerateRequest.Subject.SubjectType' Error:Field validation for 'SubjectType' failed on the 'oneof' tag",
		},
		{"getEvidenceById", "GET", "/evidence-by-id/0123abcd", "", 404, "evidence not found: 0123abcd"},
		{"getEvidenceById, a slash in the id", "GET", "/evidence-by-id/0123/abcd", "", 404, "not found: GET " + base + "/evidence-by-id/0123/abcd"},
		{"searchEvidence, no repository", "GET", "/evidence-search", "", 400, "repoKey is empty"},
		{"deleteEvidence, two segments", "DELETE", "/evidence/libs-local/c.json", "", 400, "the selector is not a repository key, a subject path and an evidence file name"},
		{"deleteEvidence, escaped", "DELETE", "/evidence/no-such-repo%2Fa%2Fb.txt%2Fc.json", "", 404, "Repository no-such-repo not found"},
		{"deleteEvidence, unescaped", "DELETE", "/evidence/no-such-repo/a/b.txt/c.json", "", 404, "Repository no-such-repo not found"},
		{"deployEvidenceByEntity, escaped", "POST", "/entity/artifact/libs-local%2Fa%2Fc.txt", "{}", 501, handwritten("POST", "/entity/{type}/{id}")},
		{"deployEvidenceByEntity, unescaped", "POST", "/entity/artifact/libs-local/a/c.txt", "{}", 501, handwritten("POST", "/entity/{type}/{id}")},
		{"getEvidenceByEntity, escaped", "GET", "/entity/artifact/libs-local%2Fa%2Fc.txt", "", 501, handwritten("GET", "/entity/{type}/{id}")},
		{"getEvidenceByEntity, unescaped", "GET", "/entity/artifact/libs-local/a/c.txt", "", 501, handwritten("GET", "/entity/{type}/{id}")},
		{"deleteEvidenceByEntity", "DELETE", "/entity/model/m-1/e.json", "", 501, handwritten("DELETE", "/entity/{type}/{id}/{evidenceName}")},
		{"deleteEvidenceByEntity, escaped id", "DELETE", "/entity/artifact/libs-local%2Fa%2Fc.txt/e.json", "", 501, handwritten("DELETE", "/entity/{type}/{id}/{evidenceName}")},
		{"deleteEvidenceByEntity, unescaped id", "DELETE", "/entity/artifact/libs-local/a/c.txt/e.json", "", 501, handwritten("DELETE", "/entity/{type}/{id}/{evidenceName}")},
		{"unknown path", "GET", "/nothing", "", 404, "not found: GET " + base + "/nothing"},
		{"unknown path below an operation's parent", "GET", "/subject", "", 404, "not found: GET " + base + "/subject"},
		{"the old prefix's root", "GET", "", "", 404, "not found: GET " + base},
	} {
		t.Run(c.name, func(t *testing.T) {
			headers := basic("admin", "pw")
			if c.body != "" {
				headers["Content-Type"] = "application/json"
			}
			rec := do(t, h, c.method, base+c.path, headers, c.body)
			if rec.Code != c.status {
				t.Fatalf("%s %s: status %d, want %d: %s", c.method, c.path, rec.Code, c.status, rec.Body)
			}
			want := map[string]any{"errors": []any{map[string]any{"message": c.message}}}
			if diff := cmp.Diff(want, decode(t, rec.Body.String())); diff != "" {
				t.Errorf("%s %s: body (-want +got):\n%s", c.method, c.path, diff)
			}
		})
	}
}
