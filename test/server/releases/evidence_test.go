package releases_test

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/evidence"
	evidenceapi "github.com/weaveplatform/artifactweave/internal/evidence/api"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/attest"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/register"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/test/server/support/harness"
)

const (
	evidenceBase  = "/evidence/api/v1"
	subjectRoute  = evidenceBase + "/subject/"
	entityRoute   = evidenceBase + "/entity/release-bundle-version/"
	approvalType  = "https://example.test/approval/v1"
	trustedAlias  = "ci-signer"
	onlyStatement = "Evidence can be attached only to the release-bundle.json.evd of a Release Bundle version"
	draftEvidence = "Evidence cannot be added to a draft Release Bundle"
)

// signer stores the public half of a new key as the trusted key
// trustedAlias and returns a function that signs a statement with the other.
func (w *world) signer() func(payload []byte) string {
	w.t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		w.t.Fatal(err)
	}
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		w.t.Fatal(err)
	}
	w.trust(trustedAlias, string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})))
	return func(payload []byte) string {
		sig := ed25519.Sign(priv, attest.PAE(attest.PayloadType, payload))
		return `{"payload":"` + base64.StdEncoding.EncodeToString(payload) + `","payloadType":"` + attest.PayloadType +
			`","signatures":[{"keyid":"` + trustedAlias + `","sig":"` + base64.StdEncoding.EncodeToString(sig) + `"}]}`
	}
}

// trust stores key as the trusted key alias through its route.
func (w *world) trust(alias, key string) {
	w.t.Helper()
	body, err := json.Marshal(map[string]string{"alias": alias, "key": key})
	if err != nil {
		w.t.Fatal(err)
	}
	w.must(w.send(http.MethodPost, "/artifactory/api/security/keys/trusted", "admin", string(body)), http.StatusCreated)
}

// digest is the SHA-256 of the signed statement of k.
func (w *world) digest(k model.VersionKey) string {
	w.t.Helper()
	return sum(w.stored(k.Repository, k.ManifestPath()))
}

// approval is a client's statement about the content with the digest, with
// extra members appended.
func approval(digest, extra string) []byte {
	return []byte(`{"_type":"https://in-toto.io/Statement/v1","subject":[{"digest":{"sha256":"` + digest +
		`"}}],"predicateType":"` + approvalType + `","predicate":{"approved":true}` + extra + `}`)
}

// onVersion is the subject route of the signed statement of k.
func onVersion(k model.VersionKey) string {
	return subjectRoute + k.Repository + "/" + k.ManifestPath()
}

// asEntity is the entity route of the version k.
func asEntity(k model.VersionKey) string {
	p := entityRoute + k.Name + "/" + k.Version
	if q := scoped(k); q != "" {
		p += "?" + q
	}
	return p
}

// evidenceAt is the evidence a read of path returns to user.
func (w *world) evidenceAt(step, user, path string) []map[string]any {
	w.t.Helper()
	return entries(w.t, step, w.object(step, w.get(user, path)), "evidence")
}

// evidenceRecords are the stored evidence records about the file at path
// of repository, revoked ones included, as the store holds them.
func (w *world) evidenceRecords(repository, path string) []evidenceapi.Evidence {
	w.t.Helper()
	found, next, err := w.evidenceStore().EvidenceRecords().Search(w.t.Context(), evidenceapi.Query{
		Repository: repository, Path: path, IncludeRevoked: true,
	}, kernel.Page{Limit: kernel.MaxLimit})
	if err != nil || next != "" {
		w.t.Fatalf("the evidence records of %s/%s: %v, next page %q", repository, path, err, next)
	}
	return found
}

func (w *world) evidenceStore() evidence.Store {
	w.t.Helper()
	st, ok := w.store.(evidence.Store)
	if !ok {
		w.t.Fatal("the composite store is not the evidence module's")
	}
	return st
}

// evidenceFiles are the paths of the files the storing repository of k
// keeps for the evidence about k, in order.
func (w *world) evidenceFiles(k model.VersionKey) []string {
	w.t.Helper()
	folder := register.Folder(k.ManifestPath(), "")
	out := []string{}
	for _, entry := range w.tree(k.Repository) {
		if p, _, _ := strings.Cut(entry, " "); strings.HasPrefix(p, strings.TrimSuffix(folder, "/")+"/") {
			out = append(out, p)
		}
	}
	return out
}

// evidenceFile is the content of the evidence file at path of repository.
func (w *world) evidenceFile(repository, path string) string {
	w.t.Helper()
	rc, err := w.artifacts.EvidenceFiles.Open(w.t.Context(), repository, path)
	if err != nil {
		w.t.Fatal(err)
	}
	defer func() { _ = rc.Close() }()
	b, err := io.ReadAll(rc)
	if err != nil {
		w.t.Fatal(err)
	}
	return string(b)
}

// prepare asks for a statement about the version as user, with extra
// members in the subject's place when subject is not empty.
func (w *world) prepare(user, subject, extra string) *httptest.ResponseRecorder {
	w.t.Helper()
	return w.send(http.MethodPost, evidenceBase+"/evidence/prepare", user,
		`{"predicate":{"approved":true},"predicate_type":"`+approvalType+`","subject":`+subject+extra+`}`)
}

// bundleSubject is the subject of a prepare request about name/version.
func bundleSubject(name, version string) string {
	return `{"subject_type":"release_bundle","release_bundle_name":"` + name + `","release_bundle_version":"` + version + `"}`
}

// preparedStatement is the post_url and the statement of a prepare's 200.
func (w *world) preparedStatement(step string, rec *httptest.ResponseRecorder) (postURL string, payload []byte, statement map[string]any) {
	w.t.Helper()
	w.must(rec, http.StatusOK)
	var doc struct {
		PostURL string `json:"post_url"`
		Payload []byte `json:"dsse_payload"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		w.t.Fatalf("%s: %s: %v", step, rec.Body, err)
	}
	if err := json.Unmarshal(doc.Payload, &statement); err != nil {
		w.t.Fatalf("%s: the payload %s is no statement: %v", step, doc.Payload, err)
	}
	return doc.PostURL, doc.Payload, statement
}

// TestAccEvidencePrepareReleaseBundle: a prepare about a version answers
// 200 with the statement of its signed statement's SHA-256 and the route to
// post it to. The statement carries the version's current stage, and no
// stage before the first promotion. The subject types artifact and entity
// name the same file and the same route, as an entity of a reserved type
// does. What is signed and posted to post_url is accepted.
func TestAccEvidencePrepareReleaseBundle(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st).stages()
		sign := w.signer()
		w.put("libs-local/app/a.txt", "a")
		k := w.version("app", "1.0.0", "libs-local/app/a.txt")
		subjects := map[string]string{
			"release_bundle": bundleSubject("app", "1.0.0"),
			"artifact":       `{"subject_type":"artifact","repo_path":"` + k.Repository + "/" + k.ManifestPath() + `"}`,
			"entity":         `{"subject_type":"entity","entity_type":"release-bundle-version","entity_id":"app/1.0.0"}`,
		}
		check := func(step, stage string) []byte {
			t.Helper()
			var signed []byte
			for kind, subject := range subjects {
				url, payload, statement := w.preparedStatement(step+", "+kind, w.prepare("releaser", subject, ""))
				if want := onVersion(k); url != want {
					t.Fatalf("%s, %s: post_url %q, want %q", step, kind, url, want)
				}
				if got, want := statement["subject"], any([]any{map[string]any{"digest": map[string]any{"sha256": w.digest(k)}}}); !reflect.DeepEqual(got, want) {
					t.Fatalf("%s, %s: the subject is %v, want %v", step, kind, got, want)
				}
				got, has := statement["stage"]
				if has != (stage != "") || has && got != stage {
					t.Fatalf("%s, %s: the stage is %v (%v), want %q", step, kind, got, has, stage)
				}
				if kind == "release_bundle" {
					signed = payload
				}
			}
			return signed
		}
		check("before a promotion", "")
		w.promoted("to DEV", w.promote("admin", k, "async=false", `{"stage":"DEV"}`), http.StatusCreated, k, "DEV", "", "dev-local", "dev-two")
		payload := check("after a promotion", "DEV")
		stored := w.decoded("the envelope posted", w.send(http.MethodPost, onVersion(k), "admin", sign(payload)), http.StatusCreated)
		if stored["stage"] != "DEV" || stored["verified"] != true {
			t.Fatalf("the record of the prepared statement is %v", stored)
		}

		// A bundle of a project is named by project_key.
		w.project("alpha")
		w.must(w.create("admin", "project=alpha&async=false", fromArtifacts("app", "2.0.0", named("libs-local/app/a.txt")...)), http.StatusCreated)
		own := model.VersionKey{Repository: "alpha-" + storing, Name: "app", Version: "2.0.0"}
		url, _, _ := w.preparedStatement("a project's", w.prepare("admin", bundleSubject("app", "2.0.0"), `,"project_key":"alpha"`))
		if url != onVersion(own) {
			t.Fatalf("a project's: post_url %q, want %q", url, onVersion(own))
		}
		if url, _, _ := w.preparedStatement("project default", w.prepare("admin", subjects["release_bundle"], `,"project_key":"default"`)); url != onVersion(k) {
			t.Fatalf("project default: post_url %q, want %q", url, onVersion(k))
		}
	})
}

// TestAccEvidenceOnReleaseBundle: evidence about a version is created by
// the route of its signed statement and by the entity route, and each way
// reads and revokes what the other created. A list leaves the subject's
// name and version empty and a read by id fills them. Evidence signed with
// a trusted key is verified. A project's version is addressed by project.
func TestAccEvidenceOnReleaseBundle(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st)
		sign := w.signer()
		w.project("alpha")
		w.put("libs-local/app/a.txt", "a")
		k := w.version("app", "1.0.0", "libs-local/app/a.txt")
		w.must(w.create("admin", "project=alpha&async=false", fromArtifacts("app", "1.0.0", named("libs-local/app/a.txt")...)), http.StatusCreated)
		own := model.VersionKey{Repository: "alpha-" + storing, Name: "app", Version: "1.0.0"}

		for _, k := range []model.VersionKey{k, own} {
			bySubject := w.decoded("created by subject", w.send(http.MethodPost, onVersion(k)+"?providerId=one", "admin",
				sign(approval(w.digest(k), `,"stage":"ANY"`))), http.StatusCreated)
			entity := asEntity(k)
			sep := "?"
			if strings.Contains(entity, "?") {
				sep = "&"
			}
			byEntity := w.decoded("created by entity", w.send(http.MethodPost, entity+sep+"providerId=two", "admin",
				sign(approval(w.digest(k), ""))), http.StatusCreated)
			for provider, rec := range map[string]map[string]any{"one": bySubject, "two": byEntity} {
				stage := ""
				if provider == "one" {
					stage = "ANY" // a client's own stage is kept as sent
				}
				name, _ := rec["name"].(string)
				path := register.Folder(k.ManifestPath(), w.digest(k)) + "/" + name
				for member, want := range map[string]any{
					"id": register.ID(k.Repository, path), "uri": k.Repository + "/" + path,
					"repository": k.Repository, "path": k.ManifestPath(), "provider_id": provider, "stage": stage,
					"verified": true, "system_evidence": false, "created_by": "admin",
					"subject": map[string]any{"name": "", "version": ""},
				} {
					if !reflect.DeepEqual(rec[member], want) {
						t.Fatalf("%s, provider %s: %s is %v, want %v", k, provider, member, rec[member], want)
					}
				}
			}
			for _, rec := range w.evidenceRecords(k.Repository, k.ManifestPath()) {
				if rec.Subject.Type != evidenceapi.SubjectReleaseBundle || rec.Generated {
					t.Fatalf("%s: a client's record is %+v", k, rec)
				}
			}
			reads := []string{
				onVersion(k), entity, entityRoute + k.Name + "%2F" + k.Version + strings.TrimPrefix(entity, entityRoute+k.Name+"/"+k.Version),
				evidenceBase + "/evidence-search?repository_key=" + k.Repository + "&path=" + k.Folder() + "&name=release-bundle.json.evd",
			}
			for _, path := range reads {
				if got := column(w.evidenceAt(path, "admin", path), "provider_id"); !slices.Equal(got, []string{"two", "one"}) {
					t.Fatalf("GET %s lists the providers %q, want the newest first", path, got)
				}
			}
			id, _ := bySubject["id"].(string)
			read := w.object("by id", w.get("admin", evidenceBase+"/evidence-by-id/"+id))
			if !reflect.DeepEqual(read["subject"], any(map[string]any{"name": "app", "version": "1.0.0"})) {
				t.Fatalf("%s: read by id the subject is %v", k, read["subject"])
			}

			// Each is revoked by the other route.
			one, _ := bySubject["name"].(string)
			two, _ := byEntity["name"].(string)
			scope := strings.TrimPrefix(entity, entityRoute+k.Name+"/"+k.Version)
			w.must(w.send(http.MethodDelete, entityRoute+k.Name+"/"+k.Version+"/"+one+scope, "admin", ""), http.StatusNoContent)
			w.must(w.send(http.MethodDelete, evidenceBase+"/evidence/"+k.Repository+"/"+k.ManifestPath()+"/"+two, "admin", ""), http.StatusNoContent)
			for _, path := range reads {
				if got := w.evidenceAt(path, "admin", path); len(got) != 0 {
					t.Fatalf("GET %s after the revocations lists %v", path, got)
				}
			}
			if got := len(w.evidenceAt("revoked", "admin", onVersion(k)+"?include_revoked=true")); got != 2 {
				t.Fatalf("%s: %d revoked records, want 2", k, got)
			}
		}
	})
}

// TestAccEvidenceReleaseBundleRefusals: a draft takes no evidence, by
// either route, and a prepare answers it as a version that does not exist;
// so does one of an unknown version. A read of both is an empty list. No
// other path of a storing repository takes evidence. An id that is not
// two segments and a scope that is not a project are refused with the
// captured texts. Nothing is stored by any of them.
func TestAccEvidenceReleaseBundleRefusals(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st)
		sign := w.signer()
		w.put("libs-local/app/a.txt", "a")
		k := w.version("app", "1.0.0", "libs-local/app/a.txt")
		draft, missing := global("app", "2.0.0"), global("app", "9.9.9")
		w.draftCreated("the draft", w.create("admin", "async=false", drafted(fromArtifacts("app", "2.0.0", named("libs-local/app/a.txt")...))),
			http.StatusCreated, draft)
		tree := w.tree(storing)
		body := sign(approval(w.digest(k), ""))

		w.refused("a draft by subject", w.send(http.MethodPost, onVersion(draft), "admin", body), http.StatusBadRequest, draftEvidence)
		w.refused("a draft by entity", w.send(http.MethodPost, asEntity(draft), "admin", body), http.StatusBadRequest, draftEvidence)
		w.refused("an unknown version by subject", w.send(http.MethodPost, onVersion(missing), "admin", body), http.StatusNotFound,
			"File not found: "+missing.Repository+"/"+missing.ManifestPath())
		w.refused("an unknown version by entity", w.send(http.MethodPost, asEntity(missing), "admin", body), http.StatusNotFound, "subject not found")
		for _, k := range []model.VersionKey{draft, missing} {
			for step, subject := range map[string]string{
				"release_bundle": bundleSubject(k.Name, k.Version),
				"entity":         `{"subject_type":"entity","entity_type":"release-bundle-version","entity_id":"` + k.Name + "/" + k.Version + `"}`,
				"artifact":       `{"subject_type":"artifact","repo_path":"` + k.Repository + "/" + k.ManifestPath() + `"}`,
			} {
				w.refused("prepare of "+k.String()+" as "+step, w.prepare("admin", subject, ""), http.StatusNotFound,
					"File not found: "+k.Repository+"/"+k.ManifestPath())
			}
			for _, path := range []string{onVersion(k), asEntity(k)} {
				if got := w.evidenceAt(path, "admin", path); len(got) != 0 {
					t.Fatalf("GET %s lists %v", path, got)
				}
			}
		}

		other := k.Folder() + "/artifacts/generic/app/a.txt"
		w.refused("a file of the version", w.send(http.MethodPost, subjectRoute+storing+"/"+other, "admin", sign(approval(sum("a"), ""))),
			http.StatusBadRequest, onlyStatement)
		w.refused("a prepare for a file of the version",
			w.prepare("admin", `{"subject_type":"artifact","repo_path":"`+storing+"/"+other+`"}`, ""), http.StatusBadRequest, onlyStatement)
		w.refused("an entity kept in the storing repository",
			w.send(http.MethodPost, evidenceBase+"/entity/sbom/a?repo="+storing, "admin", sign([]byte(
				`{"_type":"https://in-toto.io/Statement/v1","subject":[{"digest":{"sbom":"a"}}],"predicateType":"`+approvalType+`","predicate":{}}`))),
			http.StatusBadRequest, onlyStatement)

		const (
			idText    = "release-bundle-version entity id must be {name}/{version}"
			scopeText = `use project= (or omit for default); repo and application are not allowed for entity type "release-bundle-version"`
			namesText = "release_bundle_name and release_bundle_version are required for release_bundle subject type"
		)
		for path, text := range map[string]string{
			"app":                         idText,
			"app/1.0.0/more":              idText,
			"app/1.0.0?repo=" + storing:   scopeText,
			"app/1.0.0?application=store": scopeText,
		} {
			w.refused("GET "+path, w.get("admin", entityRoute+path), http.StatusBadRequest, text)
			w.refused("POST "+path, w.send(http.MethodPost, entityRoute+path, "admin", body), http.StatusBadRequest, text)
		}
		w.refused("no version", w.prepare("admin", `{"subject_type":"release_bundle","release_bundle_name":"app"}`, ""), http.StatusBadRequest, namesText)
		w.refused("no name", w.prepare("admin", `{"subject_type":"release_bundle","release_bundle_version":"1.0.0"}`, ""), http.StatusBadRequest, namesText)
		if got := w.tree(storing); !slices.Equal(got, tree) {
			t.Fatalf("after the refusals the storing repository holds %q, want %q", got, tree)
		}
	})
}

// TestAccEvidenceReleaseBundlePermissions: evidence about a version is
// judged by the release bundle permissions alone. Read and Annotate there
// create it without any right on artifacts, and every right on artifacts
// gives nothing: 403, the same for a version that exists and one that does
// not. Read alone reads and prepares, and Delete revokes.
func TestAccEvidenceReleaseBundlePermissions(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st)
		sign := w.signer()
		w.put("libs-local/app/a.txt", "a")
		k := w.version("app", "1.0.0", "libs-local/app/a.txt")
		missing := global("app", "9.9.9")
		const all = accessapi.ActionRead | accessapi.ActionWrite | accessapi.ActionAnnotate | accessapi.ActionDelete
		for name, actions := range map[string]accessapi.Actions{
			"annotator": accessapi.ActionRead | accessapi.ActionAnnotate,
			"looker":    accessapi.ActionRead,
			"revoker":   accessapi.ActionRead | accessapi.ActionDelete,
		} {
			w.user(name)
			w.grant(name+"-bundles", accessapi.ResourceReleaseBundle, storing, "app/**", name, actions)
		}
		w.user("files")
		w.grant("files-storing", accessapi.ResourceArtifact, storing, "**", "files", all)
		body := func(extra string) string { return sign(approval(w.digest(k), extra)) }

		first := w.decoded("annotator by subject", w.send(http.MethodPost, onVersion(k), "annotator", body("")), http.StatusCreated)
		w.decoded("annotator by entity", w.send(http.MethodPost, asEntity(k), "annotator", body(`,"stage":"two"`)), http.StatusCreated)
		id, _ := first["id"].(string)
		name, _ := first["name"].(string)

		forbidden := func(step, user string, k model.VersionKey) {
			t.Helper()
			for request, rec := range map[string]*httptest.ResponseRecorder{
				"create by subject": w.send(http.MethodPost, onVersion(k), user, body(`,"stage":"three"`)),
				"create by entity":  w.send(http.MethodPost, asEntity(k), user, body(`,"stage":"three"`)),
				"revoke by subject": w.send(http.MethodDelete, evidenceBase+"/evidence/"+k.Repository+"/"+k.ManifestPath()+"/"+name, user, ""),
				"revoke by entity":  w.send(http.MethodDelete, asEntity(k)+"/"+name, user, ""),
			} {
				if rec.Code != http.StatusForbidden {
					t.Errorf("%s: %s of %s answered %d %s, want 403", step, request, k, rec.Code, rec.Body)
				}
			}
		}
		for _, k := range []model.VersionKey{k, missing} {
			forbidden("artifact rights only", "files", k)
			forbidden("Read only", "looker", k)
			for request, rec := range map[string]*httptest.ResponseRecorder{
				"read by subject": w.get("files", onVersion(k)),
				"read by entity":  w.get("files", asEntity(k)),
				"prepare":         w.prepare("files", bundleSubject(k.Name, k.Version), ""),
			} {
				if rec.Code != http.StatusForbidden {
					t.Errorf("artifact rights only: %s of %s answered %d %s, want 403", request, k, rec.Code, rec.Body)
				}
			}
		}
		// What another caller may not see is not in a search or by id either.
		search := evidenceBase + "/evidence-search?repository_key=" + storing
		if got := w.evidenceAt("a search with artifact rights only", "files", search); len(got) != 0 {
			t.Fatalf("a search with artifact rights only lists %v", got)
		}
		w.must(w.get("files", evidenceBase+"/evidence-by-id/"+id), http.StatusNotFound)

		for _, path := range []string{onVersion(k), asEntity(k), search} {
			if got := w.evidenceAt(path, "looker", path); len(got) != 2 {
				t.Fatalf("GET %s with Read lists %d records, want 2", path, len(got))
			}
		}
		w.must(w.prepare("looker", bundleSubject("app", "1.0.0"), ""), http.StatusOK)
		w.must(w.send(http.MethodDelete, asEntity(k)+"/"+name, "annotator", ""), http.StatusForbidden)
		w.must(w.send(http.MethodDelete, asEntity(k)+"/"+name, "revoker", ""), http.StatusNoContent)
		if got := w.evidenceAt("after the revocation", "looker", onVersion(k)); len(got) != 1 {
			t.Fatalf("after the revocation %d records are listed, want 1", len(got))
		}
		for _, path := range []string{onVersion(k), asEntity(k), onVersion(missing), asEntity(missing)} {
			w.must(w.get("", path), http.StatusUnauthorized)
		}
	})
}

// TestAccEvidenceReleaseBundleProjectRoles: evidence about a version in a
// project's storing repository is judged by the release bundle actions of
// the project's roles. A Viewer reads, a Developer creates as well, a
// Release Manager revokes as well, and a Contributor, whose role annotates
// the project's files but not its bundles, only reads. A role in another
// project gives nothing, and none of them anything on the version of the
// same name that belongs to no project.
func TestAccEvidenceReleaseBundleProjectRoles(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st)
		sign := w.signer()
		w.project("alpha")
		w.project("beta")
		w.put("libs-local/app/a.txt", "a")
		elsewhere := w.version("app", "1.0.0", "libs-local/app/a.txt")
		w.must(w.create("admin", "project=alpha&async=false", fromArtifacts("app", "1.0.0", named("libs-local/app/a.txt")...)), http.StatusCreated)
		k := model.VersionKey{Repository: "alpha-" + storing, Name: "app", Version: "1.0.0"}
		for user, in := range map[string][2]string{
			"viewer": {"alpha", "Viewer"}, "contributor": {"alpha", "Contributor"}, "developer": {"alpha", "Developer"},
			"manager": {"alpha", "Release Manager"}, "outsider": {"beta", "Release Manager"},
		} {
			w.user(user)
			w.must(w.send(http.MethodPut, "/access/api/v1/projects/"+in[0]+"/users/"+user, "admin", `{"roles":["`+in[1]+`"]}`), http.StatusOK)
		}
		body := func(k model.VersionKey, stage string) string {
			return sign(approval(w.digest(k), `,"stage":"`+stage+`"`))
		}

		first := w.decoded("by subject", w.send(http.MethodPost, onVersion(k), "developer", body(k, "one")), http.StatusCreated)
		w.decoded("by entity", w.send(http.MethodPost, asEntity(k), "manager", body(k, "two")), http.StatusCreated)
		name, _ := first["name"].(string)
		revoke := evidenceBase + "/evidence/" + k.Repository + "/" + k.ManifestPath() + "/" + name

		for _, user := range []string{"viewer", "contributor", "outsider"} {
			w.must(w.send(http.MethodPost, onVersion(k), user, body(k, "three")), http.StatusForbidden)
			w.must(w.send(http.MethodPost, asEntity(k), user, body(k, "three")), http.StatusForbidden)
		}
		for _, user := range []string{"viewer", "contributor", "developer", "outsider"} {
			w.must(w.send(http.MethodDelete, revoke, user, ""), http.StatusForbidden)
		}
		for _, user := range []string{"viewer", "contributor", "developer", "manager"} {
			for _, path := range []string{onVersion(k), asEntity(k)} {
				if got := w.evidenceAt(user, user, path); len(got) != 2 {
					t.Fatalf("GET %s as %s lists %d records, want 2", path, user, len(got))
				}
			}
			w.must(w.prepare(user, bundleSubject("app", "1.0.0"), `,"project_key":"alpha"`), http.StatusOK)
			w.must(w.get(user, onVersion(elsewhere)), http.StatusForbidden)
			w.must(w.send(http.MethodPost, onVersion(elsewhere), user, body(elsewhere, "one")), http.StatusForbidden)
		}
		for _, path := range []string{onVersion(k), asEntity(k)} {
			w.must(w.get("outsider", path), http.StatusForbidden)
		}
		w.must(w.send(http.MethodDelete, revoke, "manager", ""), http.StatusNoContent)
		if got := w.evidenceAt("after the revocation", "viewer", onVersion(k)); len(got) != 1 {
			t.Fatalf("after the revocation %d records are listed, want 1", len(got))
		}
	})
}

// TestAccAQLFindsReleaseBundleManifest: the query jf evd verify sends finds
// the signed statement with its SHA-256, and no evidence file is in the
// answer of it or of a query for the whole repository.
func TestAccAQLFindsReleaseBundleManifest(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st).stages()
		w.put("libs-local/app/a.txt", "a")
		k := w.version("app", "1.0.0", "libs-local/app/a.txt")
		w.promoted("to DEV", w.promote("admin", k, "async=false", `{"stage":"DEV"}`), http.StatusCreated, k, "DEV", "", "dev-local", "dev-two")
		if got := w.evidenceFiles(k); len(got) != 1 {
			t.Fatalf("the promotion left the evidence files %q, want one", got)
		}
		find := func(criteria string) []map[string]any {
			t.Helper()
			step := "items.find(" + criteria + ")"
			return entries(t, step, w.object(step, w.send(http.MethodPost, "/artifactory/api/search/aql", "admin",
				step+`.include("repo","path","name","sha256")`)), "results")
		}
		want := map[string]any{"repo": storing, "path": k.Folder(), "name": "release-bundle.json.evd", "sha256": w.digest(k)}
		got := find(`{"repo":"` + storing + `","path":"` + k.Folder() + `","name":"release-bundle.json.evd"}`)
		if len(got) != 1 || !reflect.DeepEqual(got[0], want) {
			t.Fatalf("the query of jf evd verify finds %v, want %v", got, want)
		}
		if names := column(find(`{"repo":"`+storing+`"}`), "name"); !slices.Equal(slices.Sorted(slices.Values(names)), []string{"a.txt", "release-bundle.json.evd"}) {
			t.Fatalf("a query for the repository finds %q", names)
		}
	})
}
