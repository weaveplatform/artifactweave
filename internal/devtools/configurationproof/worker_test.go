package configurationproof

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/platform/crypt"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/dialect"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqlite"
	platformsql "github.com/weaveplatform/artifactweave/internal/platform/store/sql"
	workerssql "github.com/weaveplatform/artifactweave/internal/workers/adapters/sql"
	"github.com/weaveplatform/artifactweave/internal/workers/core/model"
)

const (
	fixtureWorker      = "gate"
	fixtureSecret      = "gate_token"
	fixtureWorkerValue = "worker-proof-private-fixture"
	workerTarget       = workerSecretKind + "/" + fixtureWorker + "/" + fixtureSecret
)

// newWorkerFixture saves one worker with one secret through the workers
// SQL store, sealed with fixtureMaster, as the server saves it.
func newWorkerFixture(t *testing.T) proofFixture {
	t.Helper()
	path := filepath.Join(t.TempDir(), "fixture.db")
	db, err := sqlite.OpenDB(path, sqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	modules := []dialect.Module{platformsql.Module, workerssql.Module}
	if _, err := dialect.Migrate(t.Context(), db, sqlite.Dialect, modules, ""); err != nil {
		t.Fatal(err)
	}
	material, err := crypt.ParseVersionedKey(fixtureMaster)
	if err != nil {
		t.Fatal(err)
	}
	keys, err := crypt.NewKeyring(material)
	if err != nil {
		t.Fatal(err)
	}
	store := workerssql.New(dialect.New(db, sqlite.Dialect, keys)).Workers()
	if err := store.Create(t.Context(), model.Worker{Key: fixtureWorker, Action: "BEFORE_DOWNLOAD"}); err != nil {
		t.Fatal(err)
	}
	if err := store.PutSecret(t.Context(), fixtureWorker, fixtureSecret, fixtureWorkerValue); err != nil {
		t.Fatal(err)
	}
	return proofFixture{database: path, evidence: filepath.Join(t.TempDir(), "proof.json"), db: db}
}

func TestAccWorkerSecretProofFindsTheSealedValueAndItsRemoval(t *testing.T) {
	f := newWorkerFixture(t)
	if err := Run(t.Context(), f.database, workerTarget, "present", f.evidence, fixtureMaster, fixtureWorkerValue); err != nil {
		t.Fatal(err)
	}
	f.exec(t, "DELETE FROM worker_secrets WHERE worker_key = ? AND name = ?", fixtureWorker, fixtureSecret)
	if err := Run(t.Context(), f.database, workerTarget, "removed", f.evidence, fixtureMaster, ""); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(f.evidence)
	if err != nil {
		t.Fatal(err)
	}
	var records []proof
	if err := json.Unmarshal(data, &records); err != nil {
		t.Fatal(err)
	}
	if len(records) != 2 ||
		records[0].Phase != "present" || records[0].SecretRows != 1 || !records[0].Sealed ||
		records[1].Phase != "removed" || records[1].SecretRows != 0 {
		t.Fatalf("worker proof records = %+v; want a sealed present row, then none", records)
	}
	if bytes.Contains(data, []byte(fixtureWorkerValue)) || bytes.Contains(data, []byte(fixtureMaster)) {
		t.Fatal("worker proof evidence exposed credentials")
	}
}

func TestAccWorkerSecretProofRejectsFailuresWithoutPublishingEvidence(t *testing.T) {
	for _, tc := range []struct {
		name, target, phase, master, expected, want string
		prepare                                     func(*testing.T, *proofFixture)
	}{
		{name: "unknown phase", phase: "created", want: "unknown worker secret proof phase"},
		{name: "no secret name", target: workerSecretKind + "/" + fixtureWorker, want: "unknown proof target"},
		{name: "empty secret name", target: workerSecretKind + "/" + fixtureWorker + "/", want: "unknown proof target"},
		{name: "invalid master", master: "short", want: "invalid fixture master key"},
		{name: "wrong key", master: "different-master-key-material-32-bytes", want: "cannot read actual worker secrets"},
		{name: "missing worker", target: workerSecretKind + "/absent/" + fixtureSecret, want: "expected worker is missing"},
		{name: "different value", expected: "another-private-fixture", want: "actual worker secret differs"},
		{name: "no expected value", expected: "-", want: "actual worker secret differs"},
		{name: "absent secret", want: "actual worker secret differs", prepare: func(t *testing.T, f *proofFixture) {
			f.exec(t, "DELETE FROM worker_secrets")
		}},
		{name: "plaintext at rest", want: "actual worker secret is not sealed at rest", prepare: func(t *testing.T, f *proofFixture) {
			f.exec(t, "UPDATE worker_secrets SET value = ?", []byte(fixtureWorkerValue))
		}},
		{name: "removed secret retained", phase: "removed", want: "removed worker secret retained an actual server row"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newWorkerFixture(t)
			if err := Run(t.Context(), f.database, workerTarget, "present", f.evidence, fixtureMaster, fixtureWorkerValue); err != nil {
				t.Fatal(err)
			}
			if tc.prepare != nil {
				tc.prepare(t, &f)
			}
			target, phase, master, expected := tc.target, tc.phase, tc.master, tc.expected
			if target == "" {
				target = workerTarget
			}
			if phase == "" {
				phase = "present"
			}
			if master == "" {
				master = fixtureMaster
			}
			switch expected {
			case "":
				expected = fixtureWorkerValue
			case "-":
				expected = ""
			}
			before, err := os.ReadFile(f.evidence)
			if err != nil {
				t.Fatal(err)
			}
			err = Run(t.Context(), f.database, target, phase, f.evidence, master, expected)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("worker proof error = %v; want %s", err, tc.want)
			}
			for _, private := range []string{fixtureWorkerValue, fixtureMaster, master} {
				if strings.Contains(err.Error(), private) {
					t.Fatal("worker proof error exposed private fixture material")
				}
			}
			after, err := os.ReadFile(f.evidence)
			if err != nil || !bytes.Equal(before, after) {
				t.Fatal("failed worker proof changed prior evidence")
			}
		})
	}
}

// The proof reads the store read-only, so a missing database is refused
// rather than created.
func TestAccWorkerSecretProofRefusesAMissingDatabase(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "absent.db")
	err := Run(t.Context(), missing, workerTarget, "present", filepath.Join(t.TempDir(), "proof.json"),
		fixtureMaster, fixtureWorkerValue)
	if err == nil || !strings.Contains(err.Error(), "cannot read actual worker secrets") {
		t.Fatalf("worker proof error = %v; want a read refusal", err)
	}
	if _, statErr := os.Stat(missing); !os.IsNotExist(statErr) {
		t.Fatal("worker proof created the database it was asked to read")
	}
}
