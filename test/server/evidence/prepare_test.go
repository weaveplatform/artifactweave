package evidence_test

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/attest"
	"github.com/weaveplatform/artifactweave/test/server/support"
	"github.com/weaveplatform/artifactweave/test/server/support/harness"
)

const (
	preparePath = base + "/evidence/prepare"
	// packagePath is the one file of the package p23pkg 1.0.0 of
	// pkgs-local, and so its lead file.
	packagePath    = "p23pkg/1.0.0/p23pkg.bin"
	packageContent = "the package"
	noSubject      = "subject not found"
)

// buildStarted is when run 1 of the build app started.
var buildStarted = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

// Subjects of a prepare request.
const (
	artifactSubject = `{"subject_type":"artifact","repo_path":"libs-local/` + appPath + `"}`
	packageSubject  = `{"subject_type":"package","package_repo":"pkgs-local","package_name":"p23pkg","package_version":"1.0.0"}`
	buildSubject    = `{"subject_type":"build","build_name":"app","build_number":"1"}`
)

// prepareBody is a prepare request about subject, with extra top-level
// members appended.
func prepareBody(subject, extra string) string {
	return `{"predicate":{"builder":"ci"},"predicate_type":"` + slsaType + `","subject":` + subject + extra + `}`
}

// prepare posts body to the prepare route as user, with query appended.
func (w *fileWorld) prepare(user, query, body string) *httptest.ResponseRecorder {
	w.t.Helper()
	headers := map[string]string{"Content-Type": "application/json"}
	if user != "" {
		headers["Authorization"] = support.Basic(user, "pw")["Authorization"]
	}
	return support.Do(w.t, w.h, http.MethodPost, preparePath+query, headers, body)
}

// prepared is a prepare's answer.
type prepared struct {
	PostURL     string  `json:"post_url"`
	Payload     []byte  `json:"dsse_payload"`
	PayloadType string  `json:"dsse_payload_type"`
	PAE         *string `json:"pre_authentication_encoding"`
	Attachments []struct {
		Repository string `json:"repository"`
		Path       string `json:"path"`
		SHA256     string `json:"sha256"`
	} `json:"attachments"`
}

// prepares is the 200 of a prepare.
func (w *fileWorld) prepares(user, query, body string) prepared {
	w.t.Helper()
	rec := w.must(w.prepare(user, query, body), http.StatusOK)
	if got := rec.Header().Get("Content-Type"); got != "application/json" {
		w.t.Errorf("prepare answered Content-Type %q", got)
	}
	var out prepared
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		w.t.Fatalf("prepare answered %s: %v", rec.Body, err)
	}
	return out
}

// packages adds the generic repository pkgs-local and pam, who holds Read
// and Annotate on its package p23pkg.
func (w *fileWorld) packages() {
	w.t.Helper()
	c := repo.Config{Key: "pkgs-local", Class: repo.Local, PackageType: repo.Generic}
	if err := w.store.Repos().Create(w.t.Context(), *repo.Defaults(&c)); err != nil {
		w.t.Fatal(err)
	}
	w.user("pam", accessapi.ResourceArtifact, "pkgs-local", "p23pkg/**", accessapi.ActionRead|accessapi.ActionAnnotate)
}

// publish publishes run 1 of the build app, started at buildStarted, and
// returns its document's path in the build-info repository and SHA-256.
func (w *fileWorld) publish() (document, digest string) {
	w.t.Helper()
	w.must(support.Do(w.t, w.h, http.MethodPut, buildsPath, map[string]string{
		"Authorization": support.Basic("admin", "pw")["Authorization"],
		"Content-Type":  "application/vnd.org.jfrog.artifactory+json",
	}, `{"name":"app","number":"1","started":"2026-01-02T03:04:05.000+0000"}`), http.StatusNoContent)
	for _, line := range w.tree(accessapi.BuildInfoRepository) {
		if p, sum, file := strings.Cut(line, " "); file && strings.HasPrefix(p, "app/") {
			document, digest = p, sum
		}
	}
	if document == "" {
		w.t.Fatalf("the build published no document: %q", w.tree(accessapi.BuildInfoRepository))
	}
	return document, digest
}

// TestAccPrepareSignAndPost: for an artifact, a package version and a
// build, the answer's payload is a statement about the SHA-256 of the
// file that stands for the subject, made by the caller now; signed and
// posted to the answer's post_url with the answer's attachment, it is
// stored as verified evidence about that file (#2771, EVD-03).
func TestAccPrepareSignAndPost(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newFileWorld(t, st)
		w.packages()
		w.put("pkgs-local/"+packagePath, packageContent)
		w.put("libs-local/"+reportPath, reportContent)
		document, documentDigest := w.publish()
		seconds := strconv.FormatInt(buildStarted.Unix(), 10)
		millis := strconv.FormatInt(buildStarted.UnixMilli(), 10)
		atTime := func(stamp string) string {
			return `{"subject_type":"build","build_name":"app","build_number":"1","build_timestamp":"` + stamp + `"}`
		}

		for _, c := range []struct {
			name, user, subject, extra string
			// repository, path and digest are the file the evidence is
			// about; provider is what the record must name.
			repository, path, digest, provider string
			attached                           bool
		}{
			{name: "an artifact", user: "alice", subject: artifactSubject, repository: "libs-local", path: appPath, digest: sha256Hex(appContent)},
			{
				name: "an artifact through the virtual repository, with a provider and an attachment", user: "alice",
				subject: `{"subject_type":"artifact","repo_path":"virt/` + appPath + `","subject_sha256":"` + strings.ToUpper(sha256Hex(appContent)) + `"}`,
				extra: `,"provider_id":"ci","markdown":"# Scan <ok>",` +
					`"attachments":[{"repository":"libs-local","path":"` + reportPath + `"}]`,
				repository: "libs-local", path: appPath, digest: sha256Hex(appContent), provider: "ci", attached: true,
			},
			{name: "a package", user: "pam", subject: packageSubject, repository: "pkgs-local", path: packagePath, digest: sha256Hex(packageContent)},
			// The three statements about the build differ by more than their
			// time: a byte-identical document is a duplicate.
			{
				name: "a build", user: "dave", subject: buildSubject,
				repository: accessapi.BuildInfoRepository, path: document, digest: documentDigest,
			},
			{
				name: "a build at its second", user: "dave", subject: atTime(seconds), extra: `,"provider_id":"second","markdown":"by its second"`,
				repository: accessapi.BuildInfoRepository, path: document, digest: documentDigest, provider: "second",
			},
			{
				name: "a build at its millisecond", user: "dave", subject: atTime(millis), extra: `,"provider_id":"millisecond","markdown":"by its millisecond"`,
				repository: accessapi.BuildInfoRepository, path: document, digest: documentDigest, provider: "millisecond",
			},
		} {
			before := w.state()
			sent := time.Now().Add(-time.Second)
			got := w.prepares(c.user, "", prepareBody(c.subject, c.extra))
			if after := w.state(); !reflect.DeepEqual(after, before) {
				t.Fatalf("%s: a prepare left\n%+v, want\n%+v", c.name, after, before)
			}
			wantURL := subjectBase + c.repository + "/" + c.path
			if c.provider != "" {
				wantURL += "?providerId=" + c.provider
			}
			if got.PostURL != wantURL || got.PayloadType != attest.PayloadType || got.PAE != nil {
				t.Errorf("%s: post_url %q, payload type %q, encoding %v; want %q, %q and none",
					c.name, got.PostURL, got.PayloadType, got.PAE, wantURL, attest.PayloadType)
			}
			var statement struct {
				Type    string `json:"_type"`
				Subject []struct {
					Name   *string           `json:"name"`
					Digest map[string]string `json:"digest"`
				} `json:"subject"`
				PredicateType string          `json:"predicateType"`
				Predicate     json.RawMessage `json:"predicate"`
				CreatedAt     string          `json:"createdAt"`
				CreatedBy     string          `json:"createdBy"`
				Markdown      string          `json:"markdown"`
				Attachments   []struct {
					Name   string `json:"name"`
					SHA256 string `json:"sha256"`
				} `json:"attachments"`
			}
			if err := json.Unmarshal(got.Payload, &statement); err != nil {
				t.Fatalf("%s: the payload %s is no statement: %v", c.name, got.Payload, err)
			}
			if statement.Type != "https://in-toto.io/Statement/v1" || len(statement.Subject) != 1 ||
				!reflect.DeepEqual(statement.Subject[0].Digest, map[string]string{"sha256": c.digest}) || statement.Subject[0].Name != nil ||
				statement.PredicateType != slsaType || string(statement.Predicate) != `{"builder":"ci"}` || statement.CreatedBy != c.user {
				t.Errorf("%s: the statement is %s", c.name, got.Payload)
			}
			made, err := time.Parse("2006-01-02T15:04:05.000Z", statement.CreatedAt)
			if err != nil || made.Before(sent) || made.After(time.Now().Add(time.Second)) {
				t.Errorf("%s: createdAt %q, %v; want the time of the request in jf's layout", c.name, statement.CreatedAt, err)
			}
			envelopeExtra := ""
			if c.attached {
				if len(got.Attachments) != 1 || got.Attachments[0].Repository != "libs-local" || got.Attachments[0].Path != reportPath ||
					got.Attachments[0].SHA256 != sha256Hex(reportContent) || len(statement.Attachments) != 1 ||
					statement.Attachments[0].Name != "scan.pdf" || statement.Attachments[0].SHA256 != sha256Hex(reportContent) ||
					statement.Markdown != "# Scan <ok>" || !strings.Contains(string(got.Payload), `"markdown":"# Scan <ok>"`) {
					t.Fatalf("%s: attachments %+v in the answer, statement %s", c.name, got.Attachments, got.Payload)
				}
				envelopeExtra = `,"attachments":[{"repository":"` + got.Attachments[0].Repository + `","path":"` + got.Attachments[0].Path +
					`","sha256":"` + got.Attachments[0].SHA256 + `"}]`
			} else if len(got.Attachments) != 0 || len(statement.Attachments) != 0 {
				t.Errorf("%s: attachments nobody asked for: %+v, %s", c.name, got.Attachments, got.Payload)
			}

			// Signed and posted where the answer says, by the same caller.
			rec := w.must(w.send(http.MethodPost, got.PostURL, c.user, envelopeOf(got.Payload, envelopeExtra, w.sign(got.Payload, "signer"))),
				http.StatusCreated)
			created := decoded(t, rec)
			id, _ := created["id"].(string)
			if created["verified"] != true || created["repository"] != c.repository || created["path"] != c.path ||
				created["created_by"] != c.user || created["predicate_type"] != slsaType {
				t.Errorf("%s: the signed statement was stored as %v", c.name, created)
			}
			stored := w.record(id)
			if stored.Subject.Repository != c.repository || stored.Subject.Path != c.path || stored.Subject.SHA256 != c.digest ||
				stored.ProviderID != c.provider || !stored.Verdict.Verified() || len(stored.Attachments) != btoi(c.attached) {
				t.Errorf("%s: the stored record is %+v", c.name, stored)
			}
			if c.attached && (stored.Attachments[0].Name != "scan.pdf" || stored.Attachments[0].SHA256 != sha256Hex(reportContent)) {
				t.Errorf("%s: the stored attachment is %+v", c.name, stored.Attachments[0])
			}
		}
	})
}

// TestAccPreparePreAuthenticationEncoding: with include_pae=true the
// answer carries the DSSE pre-authentication encoding of its payload, the
// exact bytes to sign: a signature over them alone makes evidence that
// verifies. Without the parameter, and with false, the member is absent;
// any other value is refused.
func TestAccPreparePreAuthenticationEncoding(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newFileWorld(t, st)
		body := prepareBody(artifactSubject, "")
		got := w.prepares("alice", "?include_pae=true", body)
		if got.PAE == nil {
			t.Fatal("include_pae=true answered no pre_authentication_encoding")
		}
		toSign, err := base64.StdEncoding.DecodeString(*got.PAE)
		if err != nil || string(toSign) != string(attest.PAE(attest.PayloadType, got.Payload)) {
			t.Fatalf("pre_authentication_encoding %q, %v; want the encoding of the payload and its type", toSign, err)
		}
		if want := "DSSEv1 " + strconv.Itoa(len(attest.PayloadType)) + " " + attest.PayloadType + " " +
			strconv.Itoa(len(got.Payload)) + " " + string(got.Payload); string(toSign) != want {
			t.Errorf("the encoding is %q, want %q", toSign, want)
		}
		created := w.created("alice", strings.TrimPrefix(got.PostURL, subjectBase),
			envelopeOf(got.Payload, "", signature{keyID: "signer", sig: ed25519.Sign(w.priv, toSign)}))
		if created["verified"] != true {
			t.Errorf("a signature over the answer's encoding is stored as %v", created)
		}

		for _, query := range []string{"", "?include_pae=false"} {
			rec := w.must(w.prepare("alice", query, body), http.StatusOK)
			if _, ok := decoded(t, rec)["pre_authentication_encoding"]; ok {
				t.Errorf("POST %s%s answers a pre_authentication_encoding: %s", preparePath, query, rec.Body)
			}
		}
		for _, query := range []string{"?include_pae=maybe", "?include_pae=TRUE", "?include_pae=1"} {
			refused(t, query, w.prepare("alice", query, body), 400, "include_pae is not a boolean")
		}
	})
}

// TestAccPrepareErrors: a request that lacks a member answers 400 with
// the validator's line for each; a subject that does not exist answers
// 404; a subject_sha256 that is not the file's answers 400 with 7.x's
// text (7.x answers it 500, docs/implementation/deviations.md); a start
// time that is not digits answers 400. Nothing is stored by any of them.
func TestAccPrepareErrors(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newFileWorld(t, st)
		w.packages()
		w.put("pkgs-local/"+packagePath, packageContent)
		w.put("libs-local/"+reportPath, reportContent)
		w.publish()
		line := func(field, tag string) string {
			last := field[strings.LastIndex(field, ".")+1:]
			return "Key: 'IntotoStatementGenerateRequest." + field + "' Error:Field validation for '" + last + "' failed on the '" + tag + "' tag"
		}
		build := func(members string) string { return `{"subject_type":"build"` + members + `}` }
		attachment := func(members string) string { return `,"attachments":[{` + members + `}]` }
		const unreadable = "the attachment is not a file the caller can read with the sha256 the request gives"
		before := w.state()
		for _, c := range []struct {
			name, user, body string
			status           int
			// text is the whole message; empty accepts any.
			text string
		}{
			{
				"an empty object", "alice", `{}`, 400,
				line("Predicate", "required") + "\n" + line("PredicateType", "required") + "\n" + line("Subject.SubjectType", "required"),
			},
			// Captured from 7.x.
			{
				"an unknown subject type", "alice", prepareBody(`{"subject_type":"nothing"}`, ""), 400,
				"Key: 'IntotoStatementGenerateRequest.Subject.SubjectType' Error:Field validation for 'SubjectType' failed on the 'oneof' tag",
			},
			{"no subject", "alice", `{"predicate":{},"predicate_type":"` + slsaType + `"}`, 400, line("Subject.SubjectType", "required")},
			{"no predicate", "alice", `{"predicate_type":"` + slsaType + `","subject":` + artifactSubject + `}`, 400, line("Predicate", "required")},
			{
				"a null predicate", "alice", `{"predicate":null,"predicate_type":"` + slsaType + `","subject":` + artifactSubject + `}`, 400,
				line("Predicate", "required"),
			},
			{"no predicate type", "alice", `{"predicate":{},"subject":` + artifactSubject + `}`, 400, line("PredicateType", "required")},
			{"an artifact without a path", "alice", prepareBody(`{"subject_type":"artifact"}`, ""), 400, line("Subject.RepoPath", "required_if")},
			{
				"a build without a name or a number", "dave", prepareBody(build(""), ""), 400,
				line("Subject.BuildName", "required_if") + "\n" + line("Subject.BuildNumber", "required_if"),
			},
			{"a build without a number", "dave", prepareBody(build(`,"build_name":"app"`), ""), 400, line("Subject.BuildNumber", "required_if")},
			{
				"a package without a name or a version", "pam", prepareBody(`{"subject_type":"package","package_repo":"pkgs-local"}`, ""), 400,
				line("Subject.PackageName", "required_if") + "\n" + line("Subject.PackageVersion", "required_if"),
			},
			{
				"a package without a repository", "pam",
				prepareBody(`{"subject_type":"package","package_name":"p23pkg","package_version":"1.0.0"}`, ""), 400,
				line("Subject.PackageRepo", "required_if"),
			},
			{"a body that is not JSON", "alice", `{"predicate":`, 400, ""},
			{"a subject that is no object", "alice", `{"predicate":{},"predicate_type":"` + slsaType + `","subject":"app"}`, 400, ""},
			{
				"a predicate that is no object", "alice",
				`{"predicate":["ci"],"predicate_type":"` + slsaType + `","subject":` + artifactSubject + `}`, 400,
				"the statement's predicate is not a JSON object",
			},
			{
				"a predicate type that is not ASCII", "alice", `{"predicate":{},"predicate_type":"https://exämple.test/v1","subject":` + artifactSubject + `}`,
				400, "the statement's predicateType is empty or not ASCII",
			},

			{
				"a file that does not exist", "alice", prepareBody(`{"subject_type":"artifact","repo_path":"libs-local/org/none.jar"}`, ""), 404,
				"File not found: libs-local/org/none.jar",
			},
			{
				"a repository that does not exist", "admin", prepareBody(`{"subject_type":"artifact","repo_path":"nowhere/org/app.jar"}`, ""), 404,
				"File not found: nowhere/org/app.jar",
			},
			{
				"a repository key alone", "admin", prepareBody(`{"subject_type":"artifact","repo_path":"libs-local"}`, ""), 404,
				"File not found: libs-local/",
			},
			{
				"a folder", "admin", prepareBody(`{"subject_type":"artifact","repo_path":"libs-local/org/app"}`, ""), 404,
				"File not found: libs-local/org/app",
			},
			{
				"a file a remote repository has not cached", "admin", prepareBody(`{"subject_type":"artifact","repo_path":"up/org/app.jar"}`, ""), 404,
				"File not found: up/org/app.jar",
			},
			{
				"a package that does not exist", "pam",
				prepareBody(`{"subject_type":"package","package_repo":"pkgs-local","package_name":"p23pkg","package_version":"2.0.0"}`, ""), 404, noSubject,
			},
			{
				"a package of a repository that does not exist", "admin",
				prepareBody(`{"subject_type":"package","package_repo":"nowhere","package_name":"p23pkg","package_version":"1.0.0"}`, ""), 404, noSubject,
			},
			// Captured from 7.x.
			{"a build that does not exist", "dave", prepareBody(build(`,"build_name":"app","build_number":"2"`), ""), 404, noSubject},
			{"a build name that does not exist", "admin", prepareBody(build(`,"build_name":"no-such-build","build_number":"1"`), ""), 404, noSubject},
			{
				"a build of a project that does not exist", "admin",
				prepareBody(build(`,"build_name":"app","build_number":"1"`), `,"project_key":"nowhere"`), 404, noSubject,
			},
			{
				"a build at another second", "dave",
				prepareBody(build(`,"build_name":"app","build_number":"1","build_timestamp":"`+strconv.FormatInt(buildStarted.Unix()+1, 10)+`"`), ""),
				404, noSubject,
			},
			{
				"a build at another millisecond", "dave",
				prepareBody(build(`,"build_name":"app","build_number":"1","build_timestamp":"`+strconv.FormatInt(buildStarted.UnixMilli()+1, 10)+`"`), ""),
				404, noSubject,
			},
			// The number is the published one: LATEST is no alias.
			{"the latest run by an alias", "dave", prepareBody(build(`,"build_name":"app","build_number":"LATEST"`), ""), 404, noSubject},

			{
				"a subject_sha256 that is not the file's", "alice",
				prepareBody(`{"subject_type":"artifact","repo_path":"libs-local/`+appPath+`","subject_sha256":"`+sha256Hex("other")+`"}`, ""), 400,
				"provided subject_sha256 does not match the file's sha256",
			},
			{
				"a subject_sha256 that is not the package's", "pam",
				prepareBody(strings.Replace(packageSubject, `}`, `,"subject_sha256":"`+sha256Hex(appContent)+`"}`, 1), ""), 400,
				"provided subject_sha256 does not match the file's sha256",
			},
			{
				"a start time in words", "dave", prepareBody(build(`,"build_name":"app","build_number":"1","build_timestamp":"soon"`), ""), 400,
				"build_timestamp is not a number of seconds or milliseconds",
			},
			{
				"a start time in JFrog's date layout", "dave",
				prepareBody(build(`,"build_name":"app","build_number":"1","build_timestamp":"2026-01-02T03:04:05.000+0000"`), ""), 400,
				"build_timestamp is not a number of seconds or milliseconds",
			},
			{
				"a start time below zero", "dave", prepareBody(build(`,"build_name":"app","build_number":"1","build_timestamp":"-1"`), ""), 400,
				"build_timestamp is not a number of seconds or milliseconds",
			},
			{
				"a start time no clock holds", "dave",
				prepareBody(build(`,"build_name":"app","build_number":"1","build_timestamp":"99999999999999999999"`), ""), 400,
				"build_timestamp is not a number of seconds or milliseconds",
			},

			{
				"an attachment that does not exist", "alice",
				prepareBody(artifactSubject, attachment(`"repository":"libs-local","path":"org/reports/none.pdf"`)), 400, unreadable,
			},
			{
				"an attachment with another digest", "alice",
				prepareBody(artifactSubject, attachment(`"repository":"libs-local","path":"`+reportPath+`","sha256":"`+sha256Hex("else")+`"`)), 400, unreadable,
			},
			{"two attachments", "alice", prepareBody(artifactSubject, `,"attachments":[{"repository":"libs-local","path":"`+reportPath+
				`"},{"repository":"libs-local","path":"`+reportPath+`"}]`), 400, "the request has more than one attachment"},

			{"no credentials", "", prepareBody(artifactSubject, ""), 401, ""},
		} {
			refused(t, c.name, w.prepare(c.user, "", c.body), c.status, c.text)
		}
		if after := w.state(); !reflect.DeepEqual(after, before) {
			t.Fatalf("the refusals left\n%+v, want\n%+v", after, before)
		}
	})
}

// TestAccPrepareRefusesLaterPhases: a release bundle and an application
// version are refused 400 by name (P23 ruling R5), and so is an entity,
// whatever the caller holds and whatever else the request carries; a
// request that also lacks a member is answered about the member first.
func TestAccPrepareRefusesLaterPhases(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newFileWorld(t, st)
		before := w.state()
		for subject, text := range map[string]string{
			`{"subject_type":"release_bundle","release_bundle_name":"rb","release_bundle_version":"1"}`: "Release bundle subjects are not supported yet (planned for P24)",
			`{"subject_type":"release_bundle"}`: "Release bundle subjects are not supported yet (planned for P24)",
			`{"subject_type":"application_version","application_key":"shop","application_version":"1.0"}`: "Application version subjects are not supported yet (planned for P25)",
			`{"subject_type":"application_version","repo_path":"libs-local/` + appPath + `"}`:             "Application version subjects are not supported yet (planned for P25)",
			`{"subject_type":"entity","entity_type":"model","entity_id":"m1"}`:                            "Entity subjects are not supported yet",
		} {
			for _, user := range []string{"admin", "alice", "carol"} {
				refused(t, user+" prepares "+subject, w.prepare(user, "?include_pae=true", prepareBody(subject, `,"project_key":"p1"`)), 400, text)
			}
		}
		refused(t, "a release bundle without a predicate",
			w.prepare("alice", "", `{"predicate_type":"`+slsaType+`","subject":{"subject_type":"release_bundle"}}`), 400,
			"Key: 'IntotoStatementGenerateRequest.Predicate' Error:Field validation for 'Predicate' failed on the 'required' tag")
		if after := w.state(); !reflect.DeepEqual(after, before) {
			t.Fatalf("the refusals left\n%+v, want\n%+v", after, before)
		}
	})
}

// TestAccPrepareHidesUnreadable: a caller without Read on the file that
// stands for the subject is answered, byte for byte, what the same
// request was answered before the subject existed, for an artifact, a
// package version, a build and an attachment; so the answer tells no
// caller whether a file it may not read is there. An attachment the
// caller may not read is also answered as a readable one with another
// digest. Rights in the other section of a permission do not count.
func TestAccPrepareHidesUnreadable(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newFileWorld(t, st)
		w.packages()
		secret := `{"subject_type":"artifact","repo_path":"libs-local/` + secretPath + `"}`
		through := `{"subject_type":"artifact","repo_path":"virt/` + secretPath + `"}`
		attached := prepareBody(artifactSubject, `,"attachments":[{"repository":"libs-local","path":"`+secretPath+`"}]`)
		withDigest := prepareBody(artifactSubject,
			`,"attachments":[{"repository":"libs-local","path":"`+secretPath+`","sha256":"`+sha256Hex(secretContent)+`"}]`)
		type question struct{ name, user, body string }
		questions := []question{
			{"an artifact", "alice", prepareBody(secret, "")},
			{"an artifact, with its digest", "alice", prepareBody(strings.Replace(secret, `}`, `,"subject_sha256":"`+sha256Hex(secretContent)+`"}`, 1), "")},
			{"an artifact, with another digest", "alice", prepareBody(strings.Replace(secret, `}`, `,"subject_sha256":"`+sha256Hex("other")+`"}`, 1), "")},
			{"an artifact through the virtual repository", "alice", prepareBody(through, "")},
			{"an artifact, to a caller with rights on builds alone", "dave", prepareBody(secret, "")},
			{"an artifact, to a caller without rights", "carol", prepareBody(secret, "")},
			{"a package", "alice", prepareBody(packageSubject, "")},
			{"a package, to a caller without rights", "carol", prepareBody(packageSubject, "")},
			{"a build", "alice", prepareBody(buildSubject, "")},
			{"a build, to a caller without rights", "carol", prepareBody(buildSubject, "")},
			{"a build, to a caller with rights on another package", "pam", prepareBody(buildSubject, "")},
			{"an attachment", "alice", attached},
			{"an attachment, with its digest", "alice", withDigest},
		}
		type answer struct {
			status      int
			contentType string
			body        string
		}
		ask := func(q question) answer {
			rec := w.prepare(q.user, "", q.body)
			return answer{rec.Code, rec.Header().Get("Content-Type"), rec.Body.String()}
		}
		missing := make([]answer, len(questions))
		for i, q := range questions {
			missing[i] = ask(q)
			if missing[i].status != http.StatusNotFound && missing[i].status != http.StatusBadRequest {
				t.Fatalf("%s, before it exists: %+v", q.name, missing[i])
			}
		}
		refused(t, "an artifact that does not exist", w.prepare("alice", "", prepareBody(secret, "")), 404, "File not found: libs-local/"+secretPath)
		refused(t, "a package that does not exist", w.prepare("alice", "", prepareBody(packageSubject, "")), 404, noSubject)
		refused(t, "a build that does not exist", w.prepare("alice", "", prepareBody(buildSubject, "")), 404, noSubject)
		refused(t, "an attachment that does not exist", w.prepare("alice", "", attached), 400,
			"the attachment is not a file the caller can read with the sha256 the request gives")

		w.put("libs-local/"+secretPath, secretContent)
		w.put("pkgs-local/"+packagePath, packageContent)
		w.publish()
		for i, q := range questions {
			if got := ask(q); got != missing[i] {
				t.Errorf("%s the caller may not read: %+v; before it existed: %+v", q.name, got, missing[i])
			}
		}
		// An attachment the caller may not read is answered as one the
		// caller may read whose digest is not the request's.
		w.put("libs-local/"+reportPath, reportContent)
		wrongDigest := ask(question{user: "alice", body: prepareBody(artifactSubject,
			`,"attachments":[{"repository":"libs-local","path":"`+reportPath+`","sha256":"`+sha256Hex("else")+`"}]`)})
		for _, body := range []string{attached, withDigest} {
			if got := ask(question{user: "alice", body: body}); got != wrongDigest || got.status != http.StatusBadRequest {
				t.Errorf("an attachment the caller may not read: %+v; one with another digest: %+v", got, wrongDigest)
			}
		}
		// Each is there: a caller who may read it is answered.
		for _, q := range []question{
			{"the artifact", "admin", prepareBody(secret, "")},
			{"the artifact through the virtual repository", "admin", prepareBody(through, "")},
			{"the package", "pam", prepareBody(packageSubject, "")},
			{"the build", "dave", prepareBody(buildSubject, "")},
			{"the attachment", "admin", attached},
			{"the attachment with its digest", "admin", withDigest},
		} {
			if got := ask(q); got.status != http.StatusOK {
				t.Errorf("%s, to a caller who may read it: %+v", q.name, got)
			}
		}
	})
}
