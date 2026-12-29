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

// Evidence's served operations: the two reads of #2761 (FND-01), and the
// create for a file and the read by subject of #2767 (EVD-01). Its other
// operations are stubs, which TestAccEvidenceWildcardRoutes and
// TestAccUnimplementedOperationsAnswer501 hold; test/server/evidence proves
// what the served ones store and answer on SQLite and PostgreSQL.

const (
	stEvdVersion = "GET /evidence/api/v1/system/version"
	stEvdConfig  = "GET /evidence/api/v1/config"
	// stEvdConfigSlash is the spelling the 7.x capture used.
	stEvdConfigSlash = "/evidence/api/v1/config/"
	stEvdBySubject   = "GET /evidence/api/v1/subject/{subjectRepoPath}"
	stEvdDeploy      = "POST /evidence/api/v1/subject/{subjectRepoPath}"
	evdSubject       = "/evidence/api/v1/subject/"
	// evdContent is what the files the evidence rows are about hold.
	evdContent = "evidence"
)

// evidenceEnvelope is a DSSE envelope about a file that holds evdContent,
// signed under an alias no trusted key has: it is stored, unverified.
func evidenceEnvelope() string {
	sum := sha256.Sum256([]byte(evdContent))
	statement := `{"_type":"https://in-toto.io/Statement/v1","subject":[{"digest":{"sha256":"` + hex.EncodeToString(sum[:]) +
		`"}}],"predicateType":"https://slsa.dev/provenance/v1","predicate":{}}`
	return `{"payload":"` + base64.StdEncoding.EncodeToString([]byte(statement)) +
		`","payloadType":"application/vnd.in-toto+json","signatures":[{"keyid":"ci","sig":"c2ln"}]}`
}

var evidenceStatusPart = statusPart{
	generated:   map[string]bool{stEvdVersion: true, stEvdConfig: true},
	handwritten: map[string]bool{stEvdBySubject: true, stEvdDeploy: true},
	rows: func() []statusCase {
		const (
			version, config = "/evidence/api/v1/system/version", "/evidence/api/v1/config"
			stored          = evdSubject + "libs-local/evidence/app.bin"
			escaped         = evdSubject + "libs-local%2Fevidence%2Fapp.bin"
			missing         = evdSubject + "libs-local/evidence/none.bin"
		)
		body := evidenceEnvelope()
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
		}
	},
}
