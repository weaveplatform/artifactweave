package evidence_test

import (
	"context"
	"crypto"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	evidenceapi "github.com/weaveplatform/artifactweave/internal/evidence/api"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/attest"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/facts"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/port"
	"github.com/weaveplatform/artifactweave/test/server/support"
	"github.com/weaveplatform/artifactweave/test/server/support/harness"
)

const (
	// revokeBase is what a revocation's selector follows.
	revokeBase = base + "/evidence/"
	// reportPath is a file alice may read, which evidence attaches.
	reportPath    = "org/reports/scan.pdf"
	reportContent = "the scan report"
)

// user adds a user with the password "pw" who holds actions on include of
// target, in the rt section.
func (w *fileWorld) user(name string, rt accessapi.ResourceType, target, include string, actions accessapi.Actions) {
	w.t.Helper()
	if err := w.store.Users().Create(w.t.Context(), accesstest.User{Name: name, PasswordHash: support.CheapHash}); err != nil {
		w.t.Fatal(err)
	}
	w.grant(name+"-rights", rt, target, include, name, actions)
}

// rita adds rita, who holds Read and Delete on libs-local's org/**: she
// may revoke evidence there, and attach none.
func (w *fileWorld) rita() {
	w.t.Helper()
	w.user("rita", accessapi.ResourceArtifact, "libs-local", "org/**", accessapi.ActionRead|accessapi.ActionDelete)
}

// selector is the path that revokes the stored record with id.
func (w *fileWorld) selector(id string) string {
	w.t.Helper()
	e := w.record(id)
	return revokeBase + e.Subject.Repository + "/" + e.Subject.Path + "/" + e.Name
}

// properties are the properties of the file at p of libs-local.
func (w *fileWorld) properties(p string) map[string][]string {
	w.t.Helper()
	it, err := w.store.Items().Get(w.t.Context(), "libs-local", false, p)
	if err != nil {
		w.t.Fatal(err)
	}
	props, err := w.store.Items().Properties(w.t.Context(), it.ID)
	if err != nil {
		w.t.Fatal(err)
	}
	return props
}

// rebuilt is the record the file of the stored record e describes itself
// as: what a copy, a restore or a federation member would rebuild.
func (w *fileWorld) rebuilt(e evidenceapi.Evidence) evidenceapi.Evidence {
	w.t.Helper()
	got, err := facts.RecordOf(e.Subject.Repository, e.Path, e.SHA256, e.Size, w.properties(e.Path))
	if err != nil {
		w.t.Fatal(err)
	}
	return got
}

// download is the bytes of the file at p of libs-local.
func (w *fileWorld) download(p string) string {
	w.t.Helper()
	return w.must(w.send(http.MethodGet, "/artifactory/libs-local/"+strings.ReplaceAll(p, " ", "%20"), "admin", ""), http.StatusOK).Body.String()
}

// withAttachment is an envelope about content, signed under keyID by
// sign, that attaches the report.
func withAttachment(content, keyID string, sign func(payload []byte, keyID string) signature) string {
	payload := statementFor(sha256Hex(content), "")
	return envelopeOf(payload, `,"attachments":[{"repository":"libs-local","path":"`+reportPath+`","sha256":"`+
		sha256Hex(reportContent)+`"}]`, sign(payload, keyID))
}

// revokedMembers are the three members a revoked record's view adds.
var revokedMembers = []string{"revoked", "revoked_at", "revoked_by"}

// TestAccRevokeHidesAndKeeps: a revocation answers 204 and the evidence
// leaves every default read: by subject, by search and by id. With
// include_revoked=true each returns it again, marked with who revoked it
// and when, and still verified. The file, its attachment and the record's
// other facts are as they were, and the file carries the revocation.
// Evidence of content since overwritten is revoked too, and stays revoked
// when the content is back.
func TestAccRevokeHidesAndKeeps(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newFileWorld(t, st)
		w.rita()
		w.put("libs-local/"+reportPath, reportContent)
		const subject = "libs-local/" + appPath
		kept := w.about(appPath, appContent, `,"stage":"kept"`)
		body := withAttachment(appContent, "signer", w.sign)
		created := w.created("alice", subject, body)
		id, _ := created["id"].(string)
		before := w.record(id)
		if created["verified"] != true || len(before.Attachments) != 1 {
			t.Fatalf("the fixture: %v", created)
		}
		tree, verdict := w.tree("libs-local"), w.properties(before.Path)[facts.Verdict]

		start := time.Now().Add(-time.Second)
		rec := w.must(w.send(http.MethodDelete, w.selector(id), "rita", ""), http.StatusNoContent)
		if rec.Body.Len() != 0 {
			t.Errorf("the 204 has a body: %s", rec.Body)
		}

		// The record: revoked by rita just now, and otherwise the same.
		after := w.record(id)
		if after.RevokedBy != "rita" || after.RevokedAt.Before(start) || after.RevokedAt.After(time.Now().Add(time.Second)) {
			t.Errorf("revoked by %q at %v", after.RevokedBy, after.RevokedAt)
		}
		want := before
		want.RevokedBy, want.RevokedAt = after.RevokedBy, after.RevokedAt
		if !sameRecord(after, want) || !after.Verdict.Verified() {
			t.Errorf("the revocation changed more than the revocation:\n%+v, want\n%+v", after, want)
		}
		if got := w.record(kept); !got.RevokedAt.IsZero() {
			t.Errorf("the subject's other evidence is revoked: %+v", got)
		}

		// The files: the same bytes at the same paths, and the revocation
		// among the document's facts.
		if got := w.tree("libs-local"); !reflect.DeepEqual(got, tree) {
			t.Errorf("the revocation changed the repository:\n%q, want\n%q", got, tree)
		}
		if got := w.download(before.Path); got != body {
			t.Errorf("the revoked document holds %q, want the uploaded bytes", got)
		}
		if got := w.download(before.Attachments[0].Path); got != reportContent {
			t.Errorf("the revoked evidence's attachment holds %q", got)
		}
		props := w.properties(before.Path)
		if len(props) != 4 || len(props[facts.Revocation]) != 1 || !reflect.DeepEqual(props[facts.Verdict], verdict) {
			t.Errorf("the revoked document's properties: %v", props)
		}
		if got := w.rebuilt(after); !sameRecord(got, after) {
			t.Errorf("the revoked document describes\n%+v, want the stored record\n%+v", got, after)
		}

		// Default reads.
		for _, user := range []string{"bob", "admin", "rita"} {
			if got := idsIn(t, w.listed(user, subject)); !reflect.DeepEqual(got, []string{kept}) {
				t.Errorf("%s reads the subject's evidence: %v, want the one not revoked", user, got)
			}
			list, _ := w.searched(user, "repository_key=libs-local")
			if got := idsIn(t, list); !reflect.DeepEqual(got, []string{kept}) {
				t.Errorf("%s searches: %v, want the one not revoked", user, got)
			}
			refused(t, user+" reads the revoked record by id", w.byID(user, id, ""), 404, notFound+id)
			refused(t, user+" reads it by id with include_revoked=false", w.byID(user, id, "include_revoked=false"), 404, notFound+id)
		}

		// Reads that ask for revoked evidence.
		marked := func(name string, record map[string]any) {
			t.Helper()
			text, _ := record["revoked_at"].(string)
			at, err := time.Parse(time.RFC3339Nano, text)
			if record["id"] != id || record["revoked"] != true || record["revoked_by"] != "rita" ||
				err != nil || !at.Equal(after.RevokedAt) || record["verified"] != true {
				t.Errorf("%s: %v, want the record marked revoked by rita at %v and still verified", name, record, after.RevokedAt)
			}
		}
		for _, user := range []string{"bob", "admin"} {
			var found int
			for _, e := range w.listed(user, subject+"?include_revoked=true") {
				record, _ := e.(map[string]any)
				if record["id"] == id {
					found++
					marked("by subject", record)
					continue
				}
				for _, member := range revokedMembers {
					if _, has := record[member]; has || record["id"] != kept {
						t.Errorf("by subject: the active record %v carries %s", record, member)
					}
				}
			}
			if found != 1 {
				t.Errorf("%s reads the subject with include_revoked=true: the revoked record %d times", user, found)
			}
			list, _ := w.searched(user, "repository_key=libs-local&include_revoked=true")
			if got := idsIn(t, list); len(got) != 2 {
				t.Fatalf("%s searches with include_revoked=true: %v", user, got)
			}
			for _, e := range list {
				if record, _ := e.(map[string]any); record["id"] == id {
					marked("by search", record)
				}
			}
			marked("by id", decoded(t, w.must(w.byID(user, id, "include_revoked=true"), http.StatusOK)))
		}
		active := decoded(t, w.must(w.byID("bob", kept, "include_revoked=true"), http.StatusOK))
		for _, member := range revokedMembers {
			if _, has := active[member]; has {
				t.Errorf("by id: the active record carries %s: %v", member, active)
			}
		}

		// Evidence of overwritten content.
		const oldPath = "org/old.jar"
		w.put("libs-local/"+oldPath, "the first build")
		old := w.about(oldPath, "the first build", "")
		w.put("libs-local/"+oldPath, "the second build")
		w.must(w.send(http.MethodDelete, w.selector(old), "rita", ""), http.StatusNoContent)
		if got := w.record(old); got.RevokedBy != "rita" || got.RevokedAt.IsZero() {
			t.Fatalf("evidence of overwritten content was not revoked: %+v", got)
		}
		w.put("libs-local/"+oldPath, "the first build")
		if list := w.listed("bob", "libs-local/"+oldPath); len(list) != 0 {
			t.Errorf("with the content back, the revoked evidence is listed: %v", list)
		}
		refused(t, "the revoked evidence by id, with the content back", w.byID("bob", old, ""), 404, notFound+old)
		if got := idsIn(t, w.listed("bob", "libs-local/"+oldPath+"?include_revoked=true")); !reflect.DeepEqual(got, []string{old}) {
			t.Errorf("with the content back and include_revoked=true: %v, want the revoked record", got)
		}
	})
}

// TestAccRevokeIsRepeatable: a second revocation, by anyone, answers 204
// and keeps the first one's user and time; so do a file name that names no
// evidence, a path with no file and the name of another subject's
// evidence, and none of them changes a record or a file. The request's
// body is never read, at the {param} and at the wildcard pattern (internal/app
// TestAccEveryBodyRouteIsBounded lists the route as reading none). A
// selector of fewer than three segments is refused.
func TestAccRevokeIsRepeatable(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newFileWorld(t, st)
		w.rita()
		w.put("libs-local/org/other.jar", "another file")
		id := w.about(appPath, appContent, "")
		other := w.about("org/other.jar", "another file", "")
		name := w.record(id).Name
		unread := func(user, target, pattern string) *httptest.ResponseRecorder {
			t.Helper()
			// A response is evidence only for the route that ran.
			if got := w.h.(chi.Router).Find(chi.NewRouteContext(), http.MethodDelete, target); got != base+pattern {
				t.Fatalf("DELETE %s: matched %q, want %q", target, got, base+pattern)
			}
			return support.DoWithBody(t, w.h, http.MethodDelete, target, support.Basic(user, "pw"), support.UnreadBody(t))
		}
		escaped := revokeBase + strings.ReplaceAll("libs-local/"+appPath+"/"+name, "/", "%2F")

		w.must(unread("rita", escaped, "/evidence/{selector}"), http.StatusNoContent)
		first := w.record(id)
		if first.RevokedBy != "rita" || first.RevokedAt.IsZero() {
			t.Fatalf("the first revocation: by %q at %v", first.RevokedBy, first.RevokedAt)
		}
		type snapshot struct {
			records []evidenceapi.Evidence
			tree    []string
			props   map[string][]string
		}
		state := func() snapshot {
			t.Helper()
			return snapshot{records: w.records(), tree: w.tree("libs-local"), props: w.properties(first.Path)}
		}
		same := func(name string, before snapshot) {
			t.Helper()
			after := state()
			if len(after.records) != len(before.records) || !reflect.DeepEqual(after.tree, before.tree) ||
				!reflect.DeepEqual(after.props, before.props) {
				t.Fatalf("%s changed the repository or the document's properties:\n%+v, want\n%+v", name, after, before)
			}
			for i := range after.records {
				if !sameRecord(after.records[i], before.records[i]) {
					t.Errorf("%s changed a record:\n%+v, want\n%+v", name, after.records[i], before.records[i])
				}
			}
		}
		before := state()

		// Again, by the administrator, a moment later.
		time.Sleep(2 * time.Millisecond)
		w.must(unread("admin", w.selector(id), "/evidence/*"), http.StatusNoContent)
		same("a second revocation", before)
		if again := w.record(id); again.RevokedBy != "rita" || !again.RevokedAt.Equal(first.RevokedAt) {
			t.Errorf("a second revocation: by %q at %v, want the first's, by rita at %v", again.RevokedBy, again.RevokedAt, first.RevokedAt)
		}

		for what, target := range map[string]string{
			"a name that names no evidence":          revokeBase + "libs-local/" + appPath + "/none.json",
			"a path with no file":                    revokeBase + "libs-local/org/app/1.0/none.jar/" + name,
			"a folder":                               revokeBase + "libs-local/org/app/" + name,
			"the name of another subject's evidence": revokeBase + "libs-local/" + appPath + "/" + w.record(other).Name,
			"this evidence's name on another path":   revokeBase + "libs-local/org/other.jar/" + name,
		} {
			for _, user := range []string{"rita", "admin"} {
				rec := w.must(w.send(http.MethodDelete, target, user, ""), http.StatusNoContent)
				if rec.Body.Len() != 0 {
					t.Errorf("%s: the 204 has a body: %s", what, rec.Body)
				}
				same(what, before)
			}
		}
		if got := w.record(other); !got.RevokedAt.IsZero() {
			t.Errorf("another subject's evidence is revoked: %+v", got)
		}

		const badSelector = "the selector is not a repository key, a subject path and an evidence file name"
		for _, target := range []string{"libs-local", "libs-local/" + name, "libs-local%2F" + name} {
			refused(t, "the selector "+target, w.send(http.MethodDelete, revokeBase+target, "admin", ""), 400, badSelector)
		}
		same("the refused selectors", before)
	})
}

// TestAccRevokeRights: a revocation needs Read and Delete on the subject's
// path, and a caller without them is answered the same 403 whether the
// evidence exists, the file exists, or neither. An unknown repository is
// 404 for every caller, and a remote one is judged as a local one is, by
// the caller's rights on it. Through a virtual repository
// the member that holds the file decides, and no such member is 403. A
// build's document is judged in the build section. An edge node refuses
// every revocation.
func TestAccRevokeRights(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newFileWorld(t, st)
		w.rita()
		// Outside the paths rita's permission includes.
		w.put("libs-local/private/app.jar", appContent)
		id := w.about(appPath, appContent, "")
		private := w.about("private/app.jar", appContent, "")
		before := w.records()
		unchanged := func(name string) {
			t.Helper()
			after := w.records()
			if len(after) != len(before) {
				t.Fatalf("%s: %d records, want %d", name, len(after), len(before))
			}
			for i := range after {
				if !sameRecord(after[i], before[i]) {
					t.Fatalf("%s changed a record:\n%+v, want\n%+v", name, after[i], before[i])
				}
			}
		}
		stored := w.selector(id)
		noEvidence := revokeBase + "libs-local/" + appPath + "/none.json"
		noFile := revokeBase + "libs-local/org/app/1.0/none.jar/none.json"

		// bob reads, alice reads and annotates, carol and dave hold nothing
		// on the path: none holds Delete.
		for _, user := range []string{"bob", "alice", "carol", "dave"} {
			a := w.send(http.MethodDelete, stored, user, "")
			refused(t, user+" revokes stored evidence", a, 403, "Forbidden")
			for what, target := range map[string]string{"evidence that does not exist": noEvidence, "evidence of a file that does not exist": noFile} {
				b := w.send(http.MethodDelete, target, user, "")
				if a.Code != b.Code || a.Body.String() != b.Body.String() {
					t.Errorf("%s: stored evidence answers %d %s and %s %d %s; want the same bytes", user, a.Code, a.Body, what, b.Code, b.Body)
				}
			}
		}
		for _, target := range []string{stored, noEvidence, noFile} {
			refused(t, "a revocation without credentials", w.send(http.MethodDelete, target, "", ""), 401, "")
		}
		refused(t, "rita revokes outside her paths", w.send(http.MethodDelete, w.selector(private), "rita", ""), 403, "Forbidden")
		for _, user := range []string{"rita", "bob", "carol", "admin"} {
			refused(t, user+" revokes in an unknown repository",
				w.send(http.MethodDelete, revokeBase+"nowhere/"+appPath+"/none.json", user, ""), 404, "Repository nowhere not found")
		}
		// The remote repository: rita holds nothing on it, and the
		// administrator revokes evidence that does not exist, as in a local
		// one. Its cache's key names the same repository.
		for _, key := range []string{"up", "up-cache"} {
			refused(t, "rita revokes in the remote repository "+key,
				w.send(http.MethodDelete, revokeBase+key+"/"+appPath+"/none.json", "rita", ""), 403, "Forbidden")
			w.must(w.send(http.MethodDelete, revokeBase+key+"/"+appPath+"/none.json", "admin", ""), http.StatusNoContent)
		}
		refused(t, "the cache of a repository that is not remote",
			w.send(http.MethodDelete, revokeBase+"libs-local-cache/"+appPath+"/none.json", "admin", ""), 404, "Repository libs-local-cache not found")

		// The virtual repository: its member's permissions decide, and a
		// path no member holds a file at is refused, for the administrator
		// too.
		name := w.record(id).Name
		for _, user := range []string{"bob", "alice", "carol"} {
			refused(t, user+" revokes through the virtual repository",
				w.send(http.MethodDelete, revokeBase+"virt/"+appPath+"/"+name, user, ""), 403, "Forbidden")
		}
		refused(t, "rita revokes through the virtual repository outside her paths",
			w.send(http.MethodDelete, revokeBase+"virt/private/app.jar/"+w.record(private).Name, "rita", ""), 403, "Forbidden")
		for _, user := range []string{"rita", "carol", "admin"} {
			refused(t, user+" revokes through the virtual repository where no member holds the file",
				w.send(http.MethodDelete, revokeBase+"virt/org/app/1.0/none.jar/none.json", user, ""), 403, "Forbidden")
		}
		unchanged("the refusals")

		w.must(w.send(http.MethodDelete, revokeBase+"virt/"+appPath+"/"+name, "rita", ""), http.StatusNoContent)
		if got := w.record(id); got.RevokedBy != "rita" || got.RevokedAt.IsZero() || got.Subject.Repository != "libs-local" {
			t.Errorf("revoked through the virtual repository: %+v", got)
		}
		if got := w.record(private); !got.RevokedAt.IsZero() {
			t.Errorf("the evidence rita may not revoke is revoked: %+v", got)
		}

		// A build's document: the build section decides.
		w.must(support.Do(t, w.h, http.MethodPut, buildsPath, map[string]string{
			"Authorization": support.Basic("admin", "pw")["Authorization"],
			"Content-Type":  "application/vnd.org.jfrog.artifactory+json",
		}, `{"name":"app","number":"1","started":"2026-01-02T03:04:05.000+0000"}`), http.StatusNoContent)
		var document, digest string
		for _, line := range w.tree(accessapi.BuildInfoRepository) {
			if p, sum, file := strings.Cut(line, " "); file && strings.HasPrefix(p, "app/") {
				document, digest = p, sum
			}
		}
		if document == "" {
			t.Fatalf("the build published no document: %q", w.tree(accessapi.BuildInfoRepository))
		}
		payload := statementFor(digest, "")
		target := accessapi.BuildInfoRepository + "/" + document
		build, _ := w.created("dave", target, envelopeOf(payload, "", w.sign(payload, "signer")))["id"].(string)
		w.user("bill", accessapi.ResourceBuild, accessapi.BuildInfoRepository, "app/**", accessapi.ActionRead|accessapi.ActionDelete)
		// dave reads and annotates the build; rita's rights are on
		// artifacts alone.
		for _, user := range []string{"dave", "rita"} {
			refused(t, user+" revokes a build's evidence", w.send(http.MethodDelete, w.selector(build), user, ""), 403, "Forbidden")
		}
		if got := w.record(build); !got.RevokedAt.IsZero() {
			t.Fatalf("a refused caller revoked the build's evidence: %+v", got)
		}
		w.must(w.send(http.MethodDelete, w.selector(build), "bill", ""), http.StatusNoContent)
		if got := w.record(build); got.RevokedBy != "bill" || got.Subject.Type != evidenceapi.SubjectBuild {
			t.Errorf("the build's evidence after bill's revocation: %+v", got)
		}
		if list := w.listed("dave", target); len(list) != 0 {
			t.Errorf("the build's revoked evidence is listed: %v", list)
		}
	})
	t.Run("edge", func(t *testing.T) {
		overStores(t, func(t *testing.T, st harness.Store) {
			w := newFileWorld(t, st, func(c *harness.Config) { c.EdgeRole = true })
			w.rita()
			for _, user := range []string{"admin", "rita", "carol"} {
				for _, p := range []string{"libs-local/" + appPath + "/none.json", "nowhere/a/b.json", "up/a/b.json", "virt/a/b.json"} {
					refused(t, user+" revokes on an edge node at "+p, w.send(http.MethodDelete, revokeBase+p, user, ""), 403,
						"Evidence cannot be changed on an edge node")
				}
			}
		})
	})
}

// trustedKey stores a public key as a trusted key under alias and returns
// the id that removes it.
func (w *fileWorld) trustedKey(alias string, pub crypto.PublicKey) string {
	w.t.Helper()
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		w.t.Fatal(err)
	}
	body, err := json.Marshal(map[string]string{
		"alias": alias, "key": string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})),
	})
	if err != nil {
		w.t.Fatal(err)
	}
	rec := w.must(support.Do(w.t, w.h, http.MethodPost, "/artifactory/api/security/keys/trusted",
		map[string]string{"Authorization": support.Basic("admin", "pw")["Authorization"], "Content-Type": "application/json"}, string(body)),
		http.StatusCreated)
	kid, _ := decoded(w.t, rec)["kid"].(string)
	if kid == "" {
		w.t.Fatalf("the trusted key has no kid: %s", rec.Body)
	}
	return kid
}

// TestAccReactivateJudgesAgain: the bytes of revoked evidence, posted to
// its subject again, answer 201 with the record's own id, creation time,
// creator and attachment, and the evidence is active again. It is judged
// as an upload of that moment: verified turns true when its key became
// trusted since, and false when the key was removed. The attachment's
// source, which a client deletes after its first upload, need not exist;
// and nothing is stored a second time.
func TestAccReactivateJudgesAgain(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newFileWorld(t, st)
		w.rita()
		w.put("libs-local/"+reportPath, reportContent)
		const subject = "libs-local/" + appPath
		pub, priv, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		// Signed by a key no one trusts yet, under the alias it will get.
		body := withAttachment(appContent, "late", func(payload []byte, keyID string) signature {
			return signature{keyID: keyID, sig: ed25519.Sign(priv, attest.PAE(attest.PayloadType, payload))}
		})
		created := w.created("alice", subject, body)
		id, _ := created["id"].(string)
		first := w.record(id)
		if created["verified"] != false || first.Verdict.Reason != evidenceapi.ReasonUnknownKey || len(first.Attachments) != 1 {
			t.Fatalf("the fixture: %v, verdict %+v", created, first.Verdict)
		}
		// What jf does once its upload is stored.
		w.must(w.send(http.MethodDelete, "/artifactory/libs-local/"+reportPath, "admin", ""), http.StatusNoContent)
		tree := w.tree("libs-local")
		// Active, the document is a duplicate, whatever became of its
		// attachment's source.
		refused(t, "the document while it is active", w.send(http.MethodPost, subjectBase+subject, "alice", body), 409,
			"The subject already holds this evidence document")

		repost := func(name, user string, verified bool, reason evidenceapi.Reason) evidenceapi.Evidence {
			t.Helper()
			w.must(w.send(http.MethodDelete, w.selector(id), "rita", ""), http.StatusNoContent)
			if list := w.listed("bob", subject); len(list) != 0 {
				t.Fatalf("%s: the revoked evidence is listed: %v", name, list)
			}
			revoked := w.record(id)
			time.Sleep(2 * time.Millisecond)
			got := w.created(user, subject, body)
			if got["id"] != id || got["verified"] != verified || got["created_by"] != "alice" ||
				!reflect.DeepEqual(got["created_at"], created["created_at"]) || !reflect.DeepEqual(got["attachments"], created["attachments"]) ||
				!reflect.DeepEqual(got["signing_key"], any(map[string]any{"alias": "late"})) {
				t.Errorf("%s: answered %v, want the first record %v with verified %v", name, got, created, verified)
			}
			for _, member := range revokedMembers {
				if _, has := got[member]; has {
					t.Errorf("%s: the reactivated record carries %s: %v", name, member, got)
				}
			}
			now := w.record(id)
			want := first
			want.Verdict = now.Verdict
			if !sameRecord(now, want) || now.Verdict.Verified() != verified || now.Verdict.Reason != reason ||
				now.Verdict.KeyAlias != "late" || !now.Verdict.DecidedAt.After(revoked.Verdict.DecidedAt) {
				t.Errorf("%s: the record is\n%+v, want the first record\n%+v\nwith a verdict decided again", name, now, want)
			}
			if props := w.properties(now.Path); len(props) != 3 || len(props[facts.Revocation]) != 0 {
				t.Errorf("%s: the reactivated document's properties: %v", name, props)
			}
			if got := w.rebuilt(now); !sameRecord(got, now) {
				t.Errorf("%s: the reactivated document describes\n%+v, want the stored record\n%+v", name, got, now)
			}
			if n := len(w.records()); n != 1 {
				t.Errorf("%s: %d records, want the one reactivated", name, n)
			}
			if got := w.tree("libs-local"); !reflect.DeepEqual(got, tree) {
				t.Errorf("%s: the reactivation changed the repository:\n%q, want\n%q", name, got, tree)
			}
			list := w.listed("bob", subject)
			if len(list) != 1 {
				t.Fatalf("%s: bob reads %v, want the reactivated record alone", name, list)
			}
			if record, _ := list[0].(map[string]any); record["id"] != id || record["verified"] != verified {
				t.Errorf("%s: bob reads %v, want the reactivated record with verified %v", name, list, verified)
			}
			refused(t, name+": the document while it is active again", w.send(http.MethodPost, subjectBase+subject, "alice", body), 409,
				"The subject already holds this evidence document")
			return now
		}

		// No key yet: judged again, and still unverified.
		repost("with its key still unknown", "alice", false, evidenceapi.ReasonUnknownKey)
		// The key became trusted in between; the administrator posts.
		kid := w.trustedKey("late", pub)
		trusted := repost("with its key trusted since", "admin", true, "")
		if trusted.Verdict.KeyFingerprint == "" || trusted.Verdict.Signature != evidenceapi.SignatureValid {
			t.Errorf("the verdict of a trusted key: %+v", trusted.Verdict)
		}
		// Trust alone changes no verdict: only the upload did.
		w.must(w.send(http.MethodDelete, "/artifactory/api/security/keys/trusted/"+kid, "admin", ""), http.StatusNoContent)
		if got := w.record(id); !got.Verdict.Verified() {
			t.Errorf("removing the key changed the stored verdict: %+v", got.Verdict)
		}
		// The key was removed in between.
		removed := repost("with its key removed since", "alice", false, evidenceapi.ReasonUnknownKey)
		if removed.Verdict.KeyFingerprint != "" {
			t.Errorf("the verdict after the key's removal keeps its fingerprint: %+v", removed.Verdict)
		}

		// A document the subject never held still needs its attachment.
		other := statementFor(sha256Hex(appContent), `,"stage":"new"`)
		refused(t, "a new document whose attachment's source is gone", w.send(http.MethodPost, subjectBase+subject, "alice",
			envelopeOf(other, `,"attachments":[{"repository":"libs-local","path":"`+reportPath+`","sha256":"`+sha256Hex(reportContent)+`"}]`,
				w.sign(other, "signer"))), 400, "the attachment is not a file the caller can read with the sha256 the request gives")
	})
}

// revokeFaults is a store whose evidence records fail a revocation at the
// step *fail names: "revoke", the record's write, or "read back", the read
// that follows it, by which time the transaction has written the record.
type revokeFaults struct {
	harness.Store
	fail *string
}

func (s revokeFaults) EvidenceRecords() port.EvidenceStore {
	return faultyRevokes{s.Store.EvidenceRecords(), s.fail}
}

type faultyRevokes struct {
	port.EvidenceStore
	fail *string
}

func (r faultyRevokes) Revoke(ctx context.Context, id, by string, at time.Time) error {
	if *r.fail == "revoke" {
		return errRecordStore
	}
	return r.EvidenceStore.Revoke(ctx, id, by, at) //nolint:wrapcheck // the wrapped store's error is the answer
}

func (r faultyRevokes) ByID(ctx context.Context, id string) (evidenceapi.Evidence, error) {
	if *r.fail == "read back" {
		return evidenceapi.Evidence{}, errRecordStore
	}
	return r.EvidenceStore.ByID(ctx, id) //nolint:wrapcheck // the wrapped store's error is the answer
}

// TestAccRevokeStoreFailure: a revocation the store cannot write answers
// 503 with the code REVOCATION_NOT_PROPAGATED and a Retry-After, and names
// no fault. The evidence stays active in the record and on the file, also
// when the failure came after the record was written inside the
// transaction; the same request then succeeds.
func TestAccRevokeStoreFailure(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		fail := ""
		w := newFileWorld(t, st, func(c *harness.Config) { c.Store = revokeFaults{Store: st, fail: &fail} })
		w.rita()
		const subject = "libs-local/" + appPath
		id := w.about(appPath, appContent, "")
		before := w.record(id)
		props, tree := w.properties(before.Path), w.tree("libs-local")
		target := w.selector(id)

		for _, step := range []string{"revoke", "read back"} {
			fail = step
			rec := w.send(http.MethodDelete, target, "rita", "")
			fail = ""
			var doc map[string][]map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil || rec.Code != http.StatusServiceUnavailable ||
				!reflect.DeepEqual(doc, map[string][]map[string]any{"errors": {{
					"code": "REVOCATION_NOT_PROPAGATED", "message": "The revocation was not stored; try again.",
				}}}) {
				t.Errorf("a failing %s: %d %s, want the 503 with its code and message alone", step, rec.Code, rec.Body)
			}
			if rec.Header().Get("Retry-After") != "1" || strings.Contains(rec.Body.String(), errRecordStore.Error()) {
				t.Errorf("a failing %s: Retry-After %q, body %s", step, rec.Header().Get("Retry-After"), rec.Body)
			}
			if after := w.record(id); !sameRecord(after, before) || !after.RevokedAt.IsZero() {
				t.Errorf("a failing %s left the record\n%+v, want\n%+v", step, after, before)
			}
			if got := w.properties(before.Path); !reflect.DeepEqual(got, props) {
				t.Errorf("a failing %s left the document's properties %v, want %v", step, got, props)
			}
			if got := w.tree("libs-local"); !reflect.DeepEqual(got, tree) {
				t.Errorf("a failing %s changed the repository", step)
			}
			if got := idsIn(t, w.listed("bob", subject)); !reflect.DeepEqual(got, []string{id}) {
				t.Errorf("after a failing %s bob reads %v, want the evidence still active", step, got)
			}
		}
		// A refusal is not the store's failure.
		fail = "revoke"
		refused(t, "bob revokes while the store fails", w.send(http.MethodDelete, target, "bob", ""), 403, "Forbidden")
		fail = ""

		w.must(w.send(http.MethodDelete, target, "rita", ""), http.StatusNoContent)
		if after := w.record(id); after.RevokedBy != "rita" || after.RevokedAt.IsZero() ||
			len(w.properties(before.Path)[facts.Revocation]) != 1 {
			t.Errorf("the retried revocation: %+v", after)
		}
		if list := w.listed("bob", subject); len(list) != 0 {
			t.Errorf("after the retried revocation bob reads %v", list)
		}
	})
}
