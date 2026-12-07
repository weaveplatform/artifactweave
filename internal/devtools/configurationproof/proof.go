package configurationproof

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/configdoc"
	"github.com/weaveplatform/artifactweave/internal/platform/crypt"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/dialect"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqlite"
	platformsql "github.com/weaveplatform/artifactweave/internal/platform/store/sql"
)

var (
	errPhase           = errors.New("unknown proof phase")
	errTarget          = errors.New("unknown proof target; use proxy/<key>, mail_server/mailserver, ldap/<key> or worker_secret/<worker>/<name>")
	errMasterKey       = errors.New("invalid fixture master key")
	errKeyring         = errors.New("cannot build fixture keyring")
	errDatabasePath    = errors.New("cannot resolve fixture database")
	errDatabaseOpen    = errors.New("cannot open fixture database read-only")
	errStoreRead       = errors.New("cannot read actual configuration with the server keyring")
	errSecretRead      = errors.New("cannot inspect configuration secret storage")
	errDeleted         = errors.New("deleted configuration retained document or secret rows")
	errMissing         = errors.New("expected configuration is missing")
	errClear           = errors.New("password clear retained an actual server secret")
	errPassword        = errors.New("actual server password differs from the expected fixture password")
	errUnsealed        = errors.New("actual server password is not sealed at rest")
	errPublicDocument  = errors.New("public configuration document contains secret material or an unresolved reference")
	errEvidenceRead    = errors.New("cannot read private proof evidence")
	errEvidenceInvalid = errors.New("invalid private proof evidence")
	errEvidenceEncode  = errors.New("cannot encode private proof evidence")
	errEvidenceWrite   = errors.New("cannot retain private proof evidence")
)

type proof struct {
	Phase            string `json:"phase"`
	DocumentPresent  bool   `json:"document_present"`
	SecretRows       int    `json:"secret_rows"`
	Sealed           bool   `json:"sealed"`
	CiphertextSHA256 string `json:"ciphertext_sha256,omitempty"`
}

// secretNames maps each target kind to the name of its one sealed secret.
// The descriptor sections keep the provider's "password"; an LDAP connection
// keeps the Access API's manager_password (internal/access/core/ldap), so a
// proof that read "password" there would find no row and pass a clear.
var secretNames = map[configdoc.ConfigKind]string{
	configdoc.ConfigProxy:      "password",
	configdoc.ConfigMailServer: "password",
	configdoc.ConfigLDAP:       "manager_password",
}

// Run verifies one lifecycle phase of target, proxy/<key>,
// mail_server/mailserver, ldap/<key> or worker_secret/<worker>/<name>,
// against the actual owned fixture store and
// appends credential-free proof evidence only after every assertion passes.
// It opens path read-only with the canonical keyring, never migrates or writes
// the database, and returns redacted errors without credentials or stored data.
// The caller owns path, evidence, the fixture secrets and phase ordering; Run
// must not run concurrently against the same evidence file.
func Run(ctx context.Context, path, target, phase, evidence, master, expected string) error {
	if row, ok := strings.CutPrefix(target, workerSecretKind+"/"); ok {
		return runWorkerSecret(ctx, path, row, phase, evidence, master, expected)
	}
	if !slices.Contains([]string{"created", "updated", "refreshed", "retained", "cleared", "deleted"}, phase) {
		return errPhase
	}
	// The sections whose password the pinned providers write.
	kind, key, _ := strings.Cut(target, "/")
	name, known := secretNames[configdoc.ConfigKind(kind)]
	if !known || key == "" {
		return errTarget
	}
	db, sealedStore, err := openStore(path, master)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	store := platformsql.New(sealedStore)
	doc, getErr := store.Configs().Get(ctx, configdoc.ConfigKind(kind), key)
	result := proof{Phase: phase, DocumentPresent: getErr == nil}
	if getErr != nil && !errors.Is(getErr, kernel.ErrNotFound) {
		return errStoreRead
	}
	var sealed []byte
	err = db.QueryRowContext(ctx,
		"SELECT value FROM config_secrets WHERE kind = ? AND key = ? AND name = ?",
		kind, key, name).Scan(&sealed)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return errSecretRead
	}
	if err == nil {
		result.SecretRows = 1
		result.Sealed = crypt.IsSealed(sealed)
		sum := sha256.Sum256(sealed)
		result.CiphertextSHA256 = hex.EncodeToString(sum[:])
	}
	switch {
	case phase == "deleted":
		if result.DocumentPresent || result.SecretRows != 0 {
			return errDeleted
		}
	case !result.DocumentPresent:
		return errMissing
	case phase == "cleared":
		if result.SecretRows != 0 || len(doc.Secrets) != 0 {
			return errClear
		}
	default:
		if expected == "" || doc.Secrets[name] != expected {
			return errPassword
		}
		if result.SecretRows != 1 || !result.Sealed {
			return errUnsealed
		}
	}
	if bytes.Contains(doc.Document, []byte(`"`+name+`"`)) ||
		(expected != "" && bytes.Contains(doc.Document, []byte(expected))) || bytes.Contains(doc.Document, []byte("${")) {
		return errPublicDocument
	}
	return retainEvidence(evidence, result)
}

// openStore opens path read-only behind a dialect store sealed with the
// fixture master key, as the server's own stores are.
func openStore(path, master string) (*sql.DB, *dialect.Store, error) {
	material, err := crypt.ParseVersionedKey(master)
	if err != nil {
		return nil, nil, errMasterKey
	}
	keys, err := crypt.NewKeyring(material)
	if err != nil {
		return nil, nil, errKeyring
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return nil, nil, errDatabasePath
	}
	// mode=ro refuses a missing file and prevents the checker from migrating,
	// creating or changing the application's store while the server runs.
	u := url.URL{Scheme: "file", Path: absolute, RawQuery: "mode=ro"}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, nil, errDatabaseOpen
	}
	db.SetMaxOpenConns(1)
	return db, dialect.New(db, sqlite.Dialect, keys), nil
}

func retainEvidence(evidence string, result proof) error {
	records := make([]proof, 0, 1)
	data, err := os.ReadFile(evidence)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return errEvidenceRead
	}
	if err == nil && json.Unmarshal(data, &records) != nil {
		return errEvidenceInvalid
	}
	records = append(records, result)
	data, err = json.MarshalIndent(records, "", "  ")
	if err != nil {
		return errEvidenceEncode
	}
	if err := os.WriteFile(evidence, append(data, '\n'), 0o600); err != nil {
		return errEvidenceWrite
	}
	return nil
}
