package app

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/item"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
)

// Evidence's served operations: the two reads of #2761 (FND-01), the
// create for a file and the read by subject of #2767 (EVD-01), the search
// and the read by id of #2772 (EVD-04), the revocation of #2773 (EVD-05),
// the statement preparation of #2771 (EVD-03) and the entity routes of
// #2774 (EVD-06). test/server/evidence proves what they store and answer
// on SQLite and PostgreSQL.

const (
	stEvdVersion = "GET /evidence/api/v1/system/version"
	stEvdConfig  = "GET /evidence/api/v1/config"
	// stEvdConfigSlash is the spelling the 7.x capture used.
	stEvdConfigSlash = "/evidence/api/v1/config/"
	stEvdBySubject   = "GET /evidence/api/v1/subject/{subjectRepoPath}"
	stEvdDeploy      = "POST /evidence/api/v1/subject/{subjectRepoPath}"
	stEvdSearch      = "GET /evidence/api/v1/evidence-search"
	stEvdByID        = "GET /evidence/api/v1/evidence-by-id/{id}"
	stEvdRevoke      = "DELETE /evidence/api/v1/evidence/{selector}"
	stEvdPrepare     = "POST /evidence/api/v1/evidence/prepare"
	stEvdEntity      = "GET /evidence/api/v1/entity/{type}/{id}"
	stEvdEntityPost  = "POST /evidence/api/v1/entity/{type}/{id}"
	stEvdEntityGone  = "DELETE /evidence/api/v1/entity/{type}/{id}/{evidenceName}"
	evdSubject       = "/evidence/api/v1/subject/"
	evdEntity        = "/evidence/api/v1/entity/"
	// evdContent is what the files the evidence rows are about hold.
	evdContent = "evidence"
)

// evidenceEnvelope is a DSSE envelope about a file that holds evdContent,
// signed under an alias no trusted key has: it is stored, unverified.
func evidenceEnvelope() string {
	sum := sha256.Sum256([]byte(evdContent))
	return evidenceAbout("sha256", hex.EncodeToString(sum[:]))
}

// evidenceAbout is such an envelope whose statement's subject digest is the
// one member.
func evidenceAbout(member, value string) string {
	statement := `{"_type":"https://in-toto.io/Statement/v1","subject":[{"digest":{"` + member + `":"` + value +
		`"}}],"predicateType":"https://slsa.dev/provenance/v1","predicate":{}}`
	return `{"payload":"` + base64.StdEncoding.EncodeToString([]byte(statement)) +
		`","payloadType":"application/vnd.in-toto+json","signatures":[{"keyid":"ci","sig":"c2ln"}]}`
}

var evidenceStatusPart = statusPart{
	generated: map[string]bool{stEvdVersion: true, stEvdConfig: true, stEvdSearch: true, stEvdByID: true, stEvdPrepare: true},
	handwritten: map[string]bool{
		stEvdBySubject: true, stEvdDeploy: true, stEvdRevoke: true,
		stEvdEntity: true, stEvdEntityPost: true, stEvdEntityGone: true,
	},
	rows: func() []statusCase {
		const (
			version, config = "/evidence/api/v1/system/version", "/evidence/api/v1/config"
			stored          = evdSubject + "libs-local/evidence/app.bin"
			escaped         = evdSubject + "libs-local%2Fevidence%2Fapp.bin"
			missing         = evdSubject + "libs-local/evidence/none.bin"
			search          = "/evidence/api/v1/evidence-search"
			// No evidence has the id: the rows that create some run after
			// these, and an id is not known before its record is stored.
			byID = "/evidence/api/v1/evidence-by-id/0123abcd"
			// A selector: the subject's repository and path, then the
			// evidence file's name. None of the rows names stored
			// evidence, which a revocation answers as it answers one that
			// does; test/server/evidence revokes stored evidence.
			revoke  = "/evidence/api/v1/evidence/"
			prepare = "/evidence/api/v1/evidence/prepare"
			// An entity kept in libs-local, one whose repository does not
			// exist, and the file above by its reserved type.
			commit   = evdEntity + "gitCommit/c0ffee"
			inLibs   = "?repo=libs-local"
			artifact = evdEntity + "artifact/evidence/app.bin"
		)
		entity := evidenceAbout("gitCommit", "c0ffee")
		body := evidenceEnvelope()
		about := func(subject string) string {
			return `{"predicate":{"approved":true},"predicate_type":"https://slsa.dev/provenance/v1","subject":` + subject + `}`
		}
		file := about(`{"subject_type":"artifact","repo_path":"libs-local/evidence/app.bin"}`)
		noFile := about(`{"subject_type":"artifact","repo_path":"libs-local/evidence/none.bin"}`)
		return []statusCase{
			// jf reads the version before it signs in to anything else.
			{stEvdVersion, version, "", "", 200},
			{stEvdVersion, version, "anonymous", "", 200},
			{stEvdVersion, version, "user", "", 200},
			// Authentication is skipped, so a bad credential is never read.
			{stEvdVersion, version, "forged", "", 200},

			{stEvdConfig, config, "admin", "", 200},
			{stEvdConfig, stEvdConfigSlash, "admin", "", 200},
			{stEvdConfig, config, "user", "", 200},
			{stEvdConfig, config, "user-token", "", 200},
			{stEvdConfig, config, "", "", 401},
			{stEvdConfig, stEvdConfigSlash, "", "", 401},
			// Anonymous access admits no one here (research 46, register).
			{stEvdConfig, config, "anonymous", "", 401},
			{stEvdConfig, stEvdConfigSlash, "anonymous", "", 401},
			{stEvdConfig, config, "forged", "", 401},

			{stEvdBySubject, stored, "admin", "", 200},
			{stEvdBySubject, escaped, "admin", "", 200},
			{stEvdBySubject, stored, "admin-token", "", 200},
			// A readable path without a file has no evidence.
			{stEvdBySubject, missing, "admin", "", 200},
			{stEvdBySubject, stored + "?include_revoked=maybe", "admin", "", 400},
			{stEvdBySubject, evdSubject + "libs-local", "admin", "", 400},
			{stEvdBySubject, evdSubject + "no-such-repo/evidence/app.bin", "admin", "", 404},
			// Refused alike whether or not the file exists.
			{stEvdBySubject, stored, "user", "", 403},
			{stEvdBySubject, missing, "user", "", 403},
			{stEvdBySubject, stored, "", "", 401},
			{stEvdBySubject, stored, "anonymous", "", 401},
			{stEvdBySubject, stored, "forged", "", 401},

			{stEvdSearch, search + "?repository_key=libs-local", "admin", "", 200},
			{stEvdSearch, search + "?repository_key=libs-local&path=evidence&name=app.bin&include=predicates,signatures", "admin-token", "", 200},
			// A repository that does not exist has no evidence (captured).
			{stEvdSearch, search + "?repository_key=no-such-repo", "admin", "", 200},
			// A caller who may read no subject gets an empty list, as one
			// who may read some gets theirs.
			{stEvdSearch, search + "?repository_key=libs-local", "user", "", 200},
			{stEvdSearch, search + "?repository_key=libs-local", "anonymous", "", 200},
			{stEvdSearch, search, "admin", "", 400},
			{stEvdSearch, search + "?repository_key=libs-local&limit=-1", "admin", "", 400},
			{stEvdSearch, search + "?repository_key=libs-local&offset=x", "admin", "", 400},
			{stEvdSearch, search + "?repository_key=libs-local&include=attachments", "admin", "", 400},
			{stEvdSearch, search + "?repository_key=libs-local&include_revoked=maybe", "admin", "", 400},
			{stEvdSearch, search + "?repository_key=libs-local", "", "", 401},
			{stEvdSearch, search + "?repository_key=libs-local", "forged", "", 401},

			// One answer for an id nobody is shown, whoever asks.
			{stEvdByID, byID, "admin", "", 404},
			{stEvdByID, byID + "?include_revoked=true", "admin-token", "", 404},
			{stEvdByID, byID, "user", "", 404},
			{stEvdByID, byID, "anonymous", "", 404},
			{stEvdByID, "/evidence/api/v1/evidence-by-id/" + strings.Repeat("a", 65), "admin", "", 400},
			{stEvdByID, byID + "?include=attachments", "admin", "", 400},
			{stEvdByID, byID + "?include_revoked=maybe", "admin", "", 400},
			{stEvdByID, byID, "", "", 401},
			{stEvdByID, byID, "forged", "", 401},

			{stEvdDeploy, stored, "admin", body, 201},
			// The same bytes for the same subject (ruling R6).
			{stEvdDeploy, escaped, "admin", body, 409},
			{stEvdDeploy, stored, "admin", "{}", 400},
			{stEvdDeploy, evdSubject + "libs-local", "admin", body, 400},
			{stEvdDeploy, missing, "admin", body, 404},
			{stEvdDeploy, evdSubject + "no-such-repo/evidence/app.bin", "admin", body, 404},
			{stEvdDeploy, stored, "user", body, 403},
			{stEvdDeploy, missing, "user", body, 403},
			{stEvdDeploy, stored, "", body, 401},
			{stEvdDeploy, stored, "anonymous", body, 401},
			{stEvdDeploy, stored, "forged", body, 401},

			{stEvdRevoke, revoke + "libs-local/evidence/app.bin/none.json", "admin", "", 204},
			{stEvdRevoke, revoke + "libs-local%2Fevidence%2Fapp.bin%2Fnone.json", "admin-token", "", 204},
			{stEvdRevoke, revoke + "libs-local/evidence/none.bin/none.json", "admin", "", 204},
			{stEvdRevoke, revoke + "libs-local/none.json", "admin", "", 400},
			{stEvdRevoke, revoke + "no-such-repo/evidence/app.bin/none.json", "admin", "", 404},
			{stEvdRevoke, revoke + "libs-local/evidence/app.bin/none.json", "user", "", 403},
			{stEvdRevoke, revoke + "libs-local/evidence/none.bin/none.json", "user", "", 403},
			{stEvdRevoke, revoke + "libs-local/evidence/app.bin/none.json", "", "", 401},
			{stEvdRevoke, revoke + "libs-local/evidence/app.bin/none.json", "anonymous", "", 401},
			{stEvdRevoke, revoke + "libs-local/evidence/app.bin/none.json", "forged", "", 401},

			{stEvdEntity, commit + inLibs, "admin", "", 200},
			{stEvdEntity, artifact + inLibs, "admin-token", "", 200},
			{stEvdEntity, artifact, "admin", "", 400},
			{stEvdEntity, evdEntity + "gitCommit/a/b" + inLibs, "admin", "", 400},
			{stEvdEntity, commit + inLibs + "&project=p", "admin", "", 400},
			{stEvdEntity, commit + inLibs + "&include_revoked=maybe", "admin", "", 400},
			{stEvdEntity, evdEntity + "application-version/a", "admin", "", 400},
			// An id of one segment: a name without a version.
			{stEvdEntity, evdEntity + "release-bundle-version/a", "admin", "", 400},
			{stEvdEntity, commit, "admin", "", 404},
			{stEvdEntity, commit + inLibs, "user", "", 403},
			{stEvdEntity, commit + inLibs, "", "", 401},
			{stEvdEntity, commit + inLibs, "anonymous", "", 401},
			{stEvdEntity, commit + inLibs, "forged", "", 401},

			{stEvdEntityPost, commit + inLibs, "admin", entity, 201},
			{stEvdEntityPost, commit + inLibs, "admin", entity, 409},
			{stEvdEntityPost, commit + inLibs, "admin", body, 400},
			{stEvdEntityPost, commit + inLibs, "admin", "{}", 400},
			{stEvdEntityPost, commit, "admin", entity, 404},
			{stEvdEntityPost, evdEntity + "artifact/evidence/none.bin" + inLibs, "admin", body, 404},
			{stEvdEntityPost, commit + inLibs, "user", entity, 403},
			{stEvdEntityPost, commit + inLibs, "", entity, 401},
			{stEvdEntityPost, commit + inLibs, "anonymous", entity, 401},
			{stEvdEntityPost, commit + inLibs, "forged", entity, 401},

			{stEvdEntityGone, commit + "/none.json" + inLibs, "admin", "", 204},
			{stEvdEntityGone, artifact + "/none.json" + inLibs, "admin-token", "", 204},
			{stEvdEntityGone, commit + "/more/none.json" + inLibs, "admin", "", 400},
			{stEvdEntityGone, commit + "/none.json", "admin", "", 404},
			{stEvdEntityGone, commit + "/none.json" + inLibs, "user", "", 403},
			{stEvdEntityGone, commit + "/none.json" + inLibs, "", "", 401},
			{stEvdEntityGone, commit + "/none.json" + inLibs, "anonymous", "", 401},
			{stEvdEntityGone, commit + "/none.json" + inLibs, "forged", "", 401},

			{stEvdPrepare, prepare, "admin", file, 200},
			{stEvdPrepare, prepare + "?include_pae=true", "admin-token", file, 200},
			{stEvdPrepare, prepare + "?include_pae=maybe", "admin", file, 400},
			{stEvdPrepare, prepare, "admin", "{}", 400},
			{stEvdPrepare, prepare, "admin", about(`{"subject_type":"nothing"}`), 400},
			{stEvdPrepare, prepare, "admin", about(`{"subject_type":"artifact"}`), 400},
			// A release bundle without its name and version.
			{stEvdPrepare, prepare, "admin", about(`{"subject_type":"release_bundle"}`), 400},
			// A subject of a later phase (ruling R5).
			{stEvdPrepare, prepare, "admin", about(`{"subject_type":"application_version"}`), 400},
			{stEvdPrepare, prepare, "admin", about(`{"subject_type":"artifact","repo_path":"libs-local/evidence/app.bin","subject_sha256":"00"}`), 400},
			{stEvdPrepare, prepare, "admin", about(`{"subject_type":"build","build_name":"app","build_number":"1","build_timestamp":"soon"}`), 400},
			{stEvdPrepare, prepare, "admin", about(`{"subject_type":"entity","entity_type":"gitCommit","entity_id":"a/b"}`), 400},
			{stEvdPrepare, prepare, "admin", about(`{"subject_type":"entity","entity_type":"gitCommit","entity_id":"c0ffee"}`), 404},
			{stEvdPrepare, prepare, "admin", noFile, 404},
			{stEvdPrepare, prepare, "admin", about(`{"subject_type":"build","build_name":"no-such-build","build_number":"1"}`), 404},
			{stEvdPrepare, prepare, "admin", about(`{"subject_type":"package","package_repo":"libs-local","package_name":"none","package_version":"1"}`), 404},
			// A file the caller may not read is answered as a missing one,
			// to the anonymous user too.
			{stEvdPrepare, prepare, "user", file, 404},
			{stEvdPrepare, prepare, "user", noFile, 404},
			{stEvdPrepare, prepare, "anonymous", file, 404},
			{stEvdPrepare, prepare, "", file, 401},
			{stEvdPrepare, prepare, "forged", file, 401},
		}
	},
	seed: func(t *testing.T, db *inmem.Store, blobs blob.Store) {
		t.Helper()
		libs, err := db.Repos().Get(t.Context(), "libs-local")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := (&item.Service{Store: db, Blobs: blobs, Formats: ecosystem.For}).Deploy(t.Context(), item.Deploy{
			Target: item.Target{Repo: libs, Path: "evidence/app.bin"}, Body: strings.NewReader(evdContent),
		}); err != nil {
			t.Fatal(err)
		}
	},
}

var evidenceMatrixPart = matrixPart{
	rows: func() []matrixRow {
		const file = "work/evidence-{p}/app.bin"
		return []matrixRow{
			open(at(stEvdVersion, "", noCredentials, 200)),
			at(stEvdConfig, "", signedIn, 200),
			row(stEvdConfig, stEvdConfigSlash, "", signedIn, 200),
			// Read on the subject's path reads its evidence; Read and
			// Annotate there attach it (decision 0006).
			row(stEvdBySubject, evdSubject+"libs-local/"+file, "", holds("libs-local", "work/evidence/app.bin", api.ActionRead), 200).
				seeding(holding(file, evdContent)),
			row(stEvdDeploy, evdSubject+"libs-local/"+file, evidenceEnvelope(),
				holds("libs-local", "work/evidence/app.bin", api.ActionRead|api.ActionAnnotate), 201).
				seeding(holding(file, evdContent)),
			// Read and Delete there revoke it, and the answer is the same
			// for a name that names no evidence.
			row(stEvdRevoke, "/evidence/api/v1/evidence/libs-local/"+file+"/none.json", "",
				holds("libs-local", "work/evidence/app.bin", api.ActionRead|api.ActionDelete), 204),
			// An entity of type artifact is the file, with its rights.
			row(stEvdEntity, evdEntity+"artifact/"+file+"?repo=libs-local", "", holds("libs-local", "work/evidence/app.bin", api.ActionRead), 200).
				seeding(holding(file, evdContent)),
			row(stEvdEntityPost, evdEntity+"artifact/"+file+"?repo=libs-local", evidenceEnvelope(),
				holds("libs-local", "work/evidence/app.bin", api.ActionRead|api.ActionAnnotate), 201).
				seeding(holding(file, evdContent)),
			row(stEvdEntityGone, evdEntity+"artifact/"+file+"/none.json?repo=libs-local", "",
				holds("libs-local", "work/evidence/app.bin", api.ActionRead|api.ActionDelete), 204),
			// Read there prepares a statement about it. Every other caller
			// is answered as for a file that does not exist, the anonymous
			// user too while anonymous access is on.
			at(stEvdPrepare, `{"predicate":{},"predicate_type":"https://slsa.dev/provenance/v1","subject":`+
				`{"subject_type":"artifact","repo_path":"libs-local/`+file+`"}}`,
				propertiesRefusal(holds("libs-local", "work/evidence/app.bin", api.ActionRead)), 200).
				seeding(holding(file, evdContent)),
			// Both reads answer any caller and show each only the evidence
			// of subjects it may read: a search lists nothing to a caller
			// who reads none, and no caller is shown the unknown id.
			// test/server/evidence proves the filter record by record.
			row(stEvdSearch, "/evidence/api/v1/evidence-search?repository_key=libs-local", "", anyone, 200),
			row(stEvdByID, "/evidence/api/v1/evidence-by-id/0123abcd", "", anyone, 404),
		}
	},
}
