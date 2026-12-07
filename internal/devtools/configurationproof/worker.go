package configurationproof

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"strings"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/crypt"
	workerssql "github.com/weaveplatform/artifactweave/internal/workers/adapters/sql"
)

// workerSecretKind prefixes a worker secret target,
// worker_secret/<worker>/<name>. A worker key holds no slash, so the first
// one after the prefix ends it and the rest is the secret's name.
const workerSecretKind = "worker_secret"

var (
	errWorkerPhase   = errors.New("unknown worker secret proof phase; use present or removed")
	errWorkerMissing = errors.New("expected worker is missing")
	errWorkerRead    = errors.New("cannot read actual worker secrets with the server keyring")
	errWorkerSecret  = errors.New("actual worker secret differs from the expected fixture value")
	errWorkerSealed  = errors.New("actual worker secret is not sealed at rest")
	errWorkerRemoved = errors.New("removed worker secret retained an actual server row")
)

// runWorkerSecret proves one secret of a worker the platform provider
// manages. The provider never reads a secret back, so Terraform state cannot
// stand in: present unseals the row through the workers SQL module's
// registered column (purpose worker_secrets.value, row <worker>/<name>,
// decision 0017) and requires the expected plaintext, and that the stored
// bytes are sealed and do not hold it; removed requires that no row is left.
func runWorkerSecret(ctx context.Context, path, row, phase, evidence, master, expected string) error {
	if phase != "present" && phase != "removed" {
		return errWorkerPhase
	}
	worker, name, _ := strings.Cut(row, "/")
	if worker == "" || name == "" {
		return errTarget
	}
	db, sealedStore, err := openStore(path, master)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	secrets, err := workerssql.New(sealedStore).Workers().Secrets(ctx, worker)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		return errWorkerMissing
	case err != nil:
		return errWorkerRead
	}
	result := proof{Phase: phase, DocumentPresent: true}
	var sealed []byte
	err = db.QueryRowContext(ctx,
		"SELECT value FROM worker_secrets WHERE worker_key = ? AND name = ?", worker, name).Scan(&sealed)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return errSecretRead
	}
	if err == nil {
		result.SecretRows = 1
		result.Sealed = crypt.IsSealed(sealed)
		sum := sha256.Sum256(sealed)
		result.CiphertextSHA256 = hex.EncodeToString(sum[:])
	}
	value, held := secrets[name]
	if phase == "removed" {
		if held || result.SecretRows != 0 {
			return errWorkerRemoved
		}
		return retainEvidence(evidence, result)
	}
	if expected == "" || !held || value != expected {
		return errWorkerSecret
	}
	if !result.Sealed || bytes.Contains(sealed, []byte(expected)) {
		return errWorkerSealed
	}
	return retainEvidence(evidence, result)
}
