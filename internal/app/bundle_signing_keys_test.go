package app

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/armor"
	"github.com/ProtonMail/go-crypto/openpgp/packet"

	"github.com/weaveplatform/artifactweave/internal/access"
	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/authn"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/signing"
)

const (
	pgpKeysRoute  = "/distribution/api/v1/keys/pgp"
	pgpKeyDefault = "GET " + pgpKeysRoute
	pgpKeyUpload  = "POST " + pgpKeysRoute
	pgpKeyAliases = "GET " + pgpKeysRoute + "/aliases"
	pgpKeyGet     = "GET " + pgpKeysRoute + "/{alias}"
	pgpKeyRename  = "PUT " + pgpKeysRoute + "/{alias}"
	pgpKeyDelete  = "DELETE " + pgpKeysRoute + "/{alias}"
	// pgpKeyPropagate answers the report: with no edge, FAILURE.
	pgpKeyPropagate = "POST " + pgpKeysRoute + "/propagate"
)

// pgpKeyBody is a key upload body: the flat form, or the wrapped form when
// wrapped, of the fixture's GPG pair under alias.
func pgpKeyBody(alias string, wrapped bool) string {
	k := testKeys()
	key := map[string]string{"alias": alias, "public_key": k.gpgPublic, "private_key": k.gpgPrivate}
	var body any = key
	if wrapped {
		body = map[string]any{"key": key}
	}
	b, err := json.Marshal(body)
	if err != nil {
		panic(err)
	}
	return string(b)
}

// bundleSigningKeyStatusRows walk keys through upload in both forms, the
// reads, rename and delete as an administrator, and refuse everyone else:
// every keys/pgp operation is an administrator's (baseline rule 10).
func bundleSigningKeyStatusRows() []statusCase {
	const (
		flat    = pgpKeysRoute + "/status-flat"
		wrapped = pgpKeysRoute + "/status-wrapped"
		renamed = pgpKeysRoute + "/status-renamed"
		missing = pgpKeysRoute + "/status-none"
	)
	upload := pgpKeyBody("status-flat", false)
	return []statusCase{
		{pgpKeyDefault, pgpKeysRoute, "admin", "", 404},
		{pgpKeyUpload, pgpKeysRoute, "user", upload, 403},
		{pgpKeyUpload, pgpKeysRoute, "", upload, 401},
		{pgpKeyUpload, pgpKeysRoute, "anonymous", upload, 401},
		{pgpKeyUpload, pgpKeysRoute, "admin", upload, 200},
		{pgpKeyUpload, pgpKeysRoute, "admin", pgpKeyBody("status-wrapped", true), 200},
		{pgpKeyUpload, pgpKeysRoute, "admin", upload, 400},
		{pgpKeyUpload, pgpKeysRoute, "admin", `{"key":{"alias":"status-vault","vault_data":{"vault_id":"hashicorp"}}}`, 400},
		{pgpKeyUpload, pgpKeysRoute, "admin", `{"alias":"status-bare"}`, 400},

		{pgpKeyDefault, pgpKeysRoute, "admin", "", 200},
		{pgpKeyDefault, pgpKeysRoute, "user", "", 403},
		{pgpKeyDefault, pgpKeysRoute, "", "", 401},
		{pgpKeyDefault, pgpKeysRoute, "anonymous", "", 401},
		{pgpKeyAliases, pgpKeysRoute + "/aliases", "admin", "", 200},
		{pgpKeyAliases, pgpKeysRoute + "/aliases", "user", "", 403},
		{pgpKeyAliases, pgpKeysRoute + "/aliases", "", "", 401},
		{pgpKeyGet, flat, "admin", "", 200},
		{pgpKeyGet, missing, "admin", "", 404},
		{pgpKeyGet, flat, "user", "", 403},
		{pgpKeyGet, flat, "", "", 401},

		{pgpKeyRename, wrapped, "admin", `{"new_alias":"status-renamed"}`, 200},
		{pgpKeyRename, missing, "admin", `{"alias":"x"}`, 404},
		{pgpKeyRename, renamed, "admin", `{}`, 400},
		{pgpKeyRename, renamed, "admin", `{"alias":"status-flat"}`, 400},
		{pgpKeyRename, renamed, "user", `{"alias":"x"}`, 403},
		{pgpKeyRename, renamed, "", `{"alias":"x"}`, 401},

		{pgpKeyDelete, renamed, "user", "", 403},
		{pgpKeyDelete, renamed, "", "", 401},
		{pgpKeyDelete, renamed, "admin", "", 200},
		{pgpKeyDelete, renamed, "admin", "", 404},

		{pgpKeyPropagate, pgpKeysRoute + "/propagate?alias=status-flat", "admin", "", 200},
		{pgpKeyPropagate, pgpKeysRoute + "/propagate?all=true", "admin", "", 200},
		{pgpKeyPropagate, pgpKeysRoute + "/propagate?alias=status-flat", "user", "", 403},
		{pgpKeyPropagate, pgpKeysRoute + "/propagate?alias=status-flat", "", "", 401},
		{pgpKeyPropagate, pgpKeysRoute + "/propagate?alias=status-flat", "anonymous", "", 401},
	}
}

// seededSigningKey seeds the fixture's GPG pair as the bundle signing key
// m-{p}.
func seededSigningKey(t *testing.T, f *matrixFixture, p string) {
	t.Helper()
	k := testKeys()
	if _, err := access.BundleSigningKeysOf(f.db).Add(t.Context(), accessapi.BundleSigningKey{
		Alias: "m-" + p, PublicKey: k.gpgPublic, PrivateKey: k.gpgPrivate,
	}); err != nil {
		t.Fatal(err)
	}
}

// bundleSigningKeyMatrixRows: every keys/pgp operation is an
// administrator's.
func bundleSigningKeyMatrixRows() []matrixRow {
	key := pgpKeysRoute + "/m-{p}"
	return []matrixRow{
		at(pgpKeyDefault, "", administrators, http.StatusOK).seeding(seededSigningKey),
		at(pgpKeyUpload, pgpKeyBody("matrix-{p}", false), administrators, http.StatusOK),
		at(pgpKeyAliases, "", administrators, http.StatusOK),
		row(pgpKeyGet, key, "", administrators, http.StatusOK).seeding(seededSigningKey),
		row(pgpKeyRename, key, `{"alias":"m-{p}-renamed"}`, administrators, http.StatusOK).seeding(seededSigningKey),
		row(pgpKeyDelete, key, "", administrators, http.StatusOK).seeding(seededSigningKey),
		row(pgpKeyPropagate, pgpKeysRoute+"/propagate?alias=m-{p}", "", administrators, http.StatusOK).seeding(seededSigningKey),
	}
}

// lockedPGPKey is an Ed25519 OpenPGP pair whose private half passphrase
// unlocks.
func lockedPGPKey(t *testing.T, passphrase string) (public, private string) {
	t.Helper()
	e, err := openpgp.NewEntity("rb", "", "rb@example.invalid", &packet.Config{Algorithm: packet.PubKeyAlgoEdDSA})
	if err != nil {
		t.Fatal(err)
	}
	armoured := func(blockType string, serialize func(*bytes.Buffer) error) string {
		var raw, out bytes.Buffer
		if err := serialize(&raw); err != nil {
			t.Fatal(err)
		}
		w, _ := armor.Encode(&out, blockType, nil)
		_, _ = w.Write(raw.Bytes())
		_ = w.Close()
		return out.String()
	}
	public = armoured(openpgp.PublicKeyType, func(b *bytes.Buffer) error { return e.Serialize(b) })
	if err := e.EncryptPrivateKeys([]byte(passphrase), nil); err != nil {
		t.Fatal(err)
	}
	private = armoured(openpgp.PrivateKeyType, func(b *bytes.Buffer) error { return e.SerializePrivateWithoutSigning(b, nil) })
	return public, private
}

// TestUnitBundleSigningRoundTrip: through the router an administrator
// uploads the fixture's GPG pair (the tools/gpgkey kind) and a
// passphrase-locked key; the releases module's key service signs a fixed
// manifest with the default key, and the signature verifies through
// signing.Check against a trusted key added through access's TrustedKeys
// contract. The X-GPG-PASSPHRASE choice holds through the service. No
// answer carries a private key and no log line a passphrase; refusals and
// the v2 key operations' 501 come in the Distribution envelope.
func TestUnitBundleSigningRoundTrip(t *testing.T) {
	db := inmem.New()
	cheapSeed(t, db)
	seedFixtureIdentity(t, db)
	if err := db.Users().Create(t.Context(), accesstest.User{Name: "user", PasswordHash: cheapHash}); err != nil {
		t.Fatal(err)
	}
	a, err := authn.NewAuthenticator(db.Users(), db.Settings(), authn.Options{Hash: testHash})
	if err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	rel := releasesFor(t, db, nil)
	h := NewRouter(RouterConfig{Store: db, Auth: a, Releases: rel, Logger: logger, OnClose: t.Cleanup})

	const passphrase = "bundle-passphrase-7f3a"
	lockedPublic, lockedPrivate := lockedPGPKey(t, passphrase)
	k := testKeys()
	admin := map[string]string{"Authorization": basic("admin", "pw")["Authorization"], "Content-Type": "application/json"}
	var answers strings.Builder
	call := func(method, path string, headers map[string]string, body string, want int) string {
		t.Helper()
		rec := do(t, h, method, path, headers, body)
		wantStatus(t, rec, want)
		if want >= 400 {
			wantDistributionEnvelope(t, rec, want)
		}
		answers.WriteString(rec.Body.String())
		return rec.Body.String()
	}

	got := call(http.MethodPost, pgpKeysRoute, admin, pgpKeyBody("ci", true), http.StatusOK)
	if strings.TrimSpace(got) != `{"report":{"status":"PROPAGATION_NOT_REQUESTED"}}` {
		t.Fatalf("upload = %s", got)
	}
	locked, _ := json.Marshal(map[string]string{
		"alias": "locked", "public_key": lockedPublic, "private_key": lockedPrivate, "passphrase": passphrase,
	})
	call(http.MethodPost, pgpKeysRoute, admin, string(locked), http.StatusOK)
	wrong, _ := json.Marshal(map[string]string{
		"alias": "wrong", "public_key": lockedPublic, "private_key": lockedPrivate, "passphrase": "not-" + passphrase,
	})
	call(http.MethodPost, pgpKeysRoute, admin, string(wrong), http.StatusBadRequest)
	got = call(http.MethodGet, pgpKeysRoute, admin, "", http.StatusOK)
	if jsonField(t, got, "alias") != "ci" || jsonField(t, got, "public_key") != k.gpgPublic || jsonField(t, got, "default") != "true" {
		t.Fatalf("default = %s", got)
	}
	got = call(http.MethodGet, pgpKeysRoute+"/aliases", admin, "", http.StatusOK)
	if strings.TrimSpace(got) != `[{"alias":"ci","default":true,"passphrase":false},{"alias":"locked","default":false,"passphrase":true}]` {
		t.Fatalf("aliases = %s", got)
	}
	call(http.MethodGet, pgpKeysRoute, basic("user", "pw"), "", http.StatusForbidden)
	call(http.MethodGet, pgpKeysRoute, nil, "", http.StatusUnauthorized)
	for _, path := range []string{"/distribution/api/v2/distribution/key/ci", "/distribution/api/v2/distribution/key/propagate/ci"} {
		method := http.MethodGet
		if strings.Contains(path, "propagate") {
			method = http.MethodPost
		}
		call(method, path, admin, "", http.StatusNotImplemented)
	}

	b := model.ReleaseBundle{Name: "app", Version: "1.0"}
	canonical := signing.Canonical(b, []model.BundleArtifact{{
		SourcePath: "libs-local/a.jar", TargetPath: "prod/a.jar", Checksums: kernel.Checksums{SHA256: rbSHA},
	}})
	ctx := t.Context()
	signature, used, err := rel.Keys().Sign(ctx, "", "", canonical)
	if err != nil || used.Alias != "ci" {
		t.Fatalf("Sign with the default = %q, %v", used.Alias, err)
	}
	if _, err := signing.Check(ctx, rel.Verifier(), canonical, signature); !errors.Is(err, kernel.ErrInvalid) {
		t.Fatalf("Check before the key is trusted = %v", err)
	}
	kit := accesstest.Over(t, db)
	if _, err := kit.API().TrustedKeys.Add(ctx, "ci-on-edge", k.gpgPublic); err != nil {
		t.Fatal(err)
	}
	trusted, err := signing.Check(ctx, rel.Verifier(), canonical, signature)
	if err != nil || trusted.Alias != "ci-on-edge" {
		t.Fatalf("Check = %q, %v", trusted.Alias, err)
	}
	if _, err := signing.Check(ctx, rel.Verifier(), append(canonical, ' '), signature); !errors.Is(err, kernel.ErrInvalid) {
		t.Fatalf("Check of altered bytes = %v", err)
	}

	// The stored passphrase signs without the header; a header wins.
	if _, _, err := rel.Keys().Sign(ctx, "locked", "", canonical); err != nil {
		t.Fatalf("Sign with the stored passphrase: %v", err)
	}
	if _, _, err := rel.Keys().Sign(ctx, "locked", passphrase, canonical); err != nil {
		t.Fatalf("Sign with the header: %v", err)
	}
	_, _, err = rel.Keys().Sign(ctx, "locked", "header-wrong", canonical)
	if !errors.Is(err, kernel.ErrInvalid) || strings.Contains(err.Error(), "header-wrong") {
		t.Fatalf("Sign with a wrong header = %v", err)
	}

	for _, secret := range []string{k.gpgPrivate, lockedPrivate, passphrase, `"private_key"`} {
		if strings.Contains(answers.String(), secret) {
			t.Fatalf("an answer carries %.40q", secret)
		}
		if strings.Contains(logs.String(), secret) {
			t.Fatalf("a log line carries %.40q", secret)
		}
	}
	if logs.Len() == 0 {
		t.Fatal("no log lines to scan")
	}
}
