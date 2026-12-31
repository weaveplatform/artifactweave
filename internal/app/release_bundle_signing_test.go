package app

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/eddsa"
	josepkg "github.com/go-jose/go-jose/v4"

	"github.com/weaveplatform/artifactweave/internal/access"
	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
	"github.com/weaveplatform/artifactweave/internal/releases/core/bundlev1"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/signing"
)

const bundleSign = "POST " + bundlesRoute + "/{release_bundle_name}/{release_bundle_version}/sign"

// releaseBundleSignStatusRows run after the key rows, which leave the
// fixture's unlocked GPG pair the default key: sign answers 200 once, then
// 400; HEAD and the signed forms answer; a storing repository of another
// type, a signed version's update and an unknown version are refused, and
// so is everyone but an administrator. sign_immediately signs a create and
// an update.
func releaseBundleSignStatusRows() []statusCase {
	const (
		version = bundlesRoute + "/st-sign/1"
		sign    = version + "/sign"
	)
	return []statusCase{
		{bundleCreate, bundlesRoute, "admin", bundleBody("st-sign", "1", "get.txt", ""), 201},
		{bundleSign, sign, "user", "", 403},
		{bundleSign, sign, "", "", 401},
		{bundleSign, sign, "anonymous", "", 401},
		{bundleSign, bundlesRoute + "/st-sign/9/sign", "admin", "", 404},
		{bundleSign, sign, "admin", `{"storing_repository":"libs-local"}`, 400},
		{bundleHead, version, "admin", "", 404},
		{bundleSign, sign, "admin", "", 200},
		{bundleSign, sign, "admin", "", 400},
		{bundleHead, version, "admin", "", 200},
		{bundleGet, version + "?format=jws", "admin", "", 200},
		{bundleGet, version + "?format=jose", "admin", "", 200},
		{bundlePut, version, "admin", updateBody("get.txt", ""), 400},
		{bundleCreate, bundlesRoute, "admin", bundleBody("st-sign", "2", "get.txt", `"sign_immediately":true,`), 201},
		{bundleCreate, bundlesRoute, "admin", bundleBody("st-sign", "3", "get.txt", ""), 201},
		{bundlePut, bundlesRoute + "/st-sign/3", "admin", updateBody("get.txt", `"sign_immediately":true,`), 200},
	}
}

// signableBundle seeds m-{p}/1 OPEN and a default signing key.
func signableBundle(t *testing.T, f *matrixFixture, p string) {
	t.Helper()
	seededBundle(t, f, p)
	k := testKeys()
	if _, err := access.BundleSigningKeysOf(f.db).Add(t.Context(), accessapi.BundleSigningKey{
		Alias: "sign-" + p, PublicKey: k.gpgPublic, PrivateKey: k.gpgPrivate, IsDefault: true,
	}); err != nil {
		t.Fatal(err)
	}
}

// releaseBundleSignMatrixRows: signing is an administrator's.
func releaseBundleSignMatrixRows() []matrixRow {
	return []matrixRow{
		row(bundleSign, bundlesRoute+"/m-{p}/1/sign", "", administrators, http.StatusOK).seeding(signableBundle),
	}
}

// TestAccReleaseBundleSigningOverStores signs and stores a version through
// a runtime on SQLite and on PostgreSQL, as jf ds rbs and rbc --sign do.
func TestAccReleaseBundleSigningOverStores(t *testing.T) {
	for _, backend := range []string{"sqlite", "postgres"} {
		t.Run(backend, func(t *testing.T) { testReleaseBundleSigning(t, backend) })
	}
}

func releaseSigningRuntime(t *testing.T, backend, password string, logger *slog.Logger) (*Runtime, http.Handler) {
	t.Helper()
	cfg := testConfig(t)
	cfg.Bootstrap.AdminPassword = password
	if backend == "postgres" {
		cfg.Database.Driver = "postgres"
		cfg.Database.DSN = sqltest.ScratchDSN(t, sqltest.PostgresDSN(t))
	}
	rt, err := OpenRuntime(t.Context(), cfg, logger, RuntimeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := rt.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	h := NewRouter(RouterConfig{
		Store: rt.Store, Blobs: rt.Blobs, Auth: rt.Auth, Tokens: rt.Tokens, Logger: logger,
		Access: rt.modules.access.API(), Releases: rt.modules.releases, OnClose: t.Cleanup,
	})
	return rt, h
}

// failAfter enqueues through the queue and then fails, so the signing
// transaction has written both its record and its work item when it rolls
// back.
type failAfter struct{ bundlev1.Enqueuer }

var errAfterEnqueue = errors.New("fail after enqueue")

func (f failAfter) Enqueue(ctx context.Context, kind, key string, payload []byte) error {
	if err := f.Enqueuer.Enqueue(ctx, kind, key, payload); err != nil {
		return err //nolint:wrapcheck // the queue's own error
	}
	return errAfterEnqueue
}

// testReleaseBundleSigning: with a passphrase-locked default key, a wrong
// X-GPG-PASSPHRASE is refused although the stored passphrase unlocks the
// key, and the version stays OPEN; the right one signs: 200 with the
// canonical manifest's SHA-256, which HEAD repeats, and the jose form is a
// compact JWS that verifies with the key's public half, the jws form its
// three parts. The signing record and its work item commit together and
// roll back together. Once the work item runs the version reads STORED
// and its artifacts and manifest are in release-bundles under
// <name>/<version>/, still readable after the sources are deleted. Every
// delete of a stored version, the view's, retention's and the two
// Distribution deletes, removes that folder with the record and leaves the
// sources. No answer, log line or work item carries the passphrase.
func testReleaseBundleSigning(t *testing.T, backend string) {
	const password = "rb-sign-password"
	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	rt, h := releaseSigningRuntime(t, backend, password, logger)
	ctx := t.Context()
	admin := map[string]string{"Authorization": basic("admin", password)["Authorization"], "Content-Type": "application/json"}
	var answers strings.Builder
	call := func(method, path string, headers map[string]string, body string, want int) *http.Response {
		t.Helper()
		rec := do(t, h, method, path, headers, body)
		wantStatus(t, rec, want)
		answers.WriteString(rec.Body.String())
		for k, v := range rec.Header() {
			answers.WriteString(k + ": " + strings.Join(v, ",") + "\n")
		}
		return rec.Result()
	}
	with := func(extra map[string]string) map[string]string {
		out := map[string]string{}
		for k, v := range admin {
			out[k] = v
		}
		for k, v := range extra {
			out[k] = v
		}
		return out
	}

	call(http.MethodPut, "/artifactory/api/repositories/libs-local", admin, `{"rclass":"local","packageType":"generic"}`, http.StatusOK)
	for _, p := range []string{"app/a.jar", "app/b.jar"} {
		call(http.MethodPut, "/artifactory/libs-local/"+p, admin, "content of "+p, http.StatusCreated)
	}
	const passphrase = "rb-sign-passphrase-5e1d"
	public, private := lockedPGPKey(t, passphrase)
	upload, _ := json.Marshal(map[string]string{
		"alias": "release", "public_key": public, "private_key": private, "passphrase": passphrase,
	})
	call(http.MethodPost, pgpKeysRoute, admin, string(upload), http.StatusOK)
	create := `{"name":"app","version":"1.0","description":"first",
	  "spec":{"queries":[{"aql":"items.find({\"repo\":\"libs-local\",\"name\":{\"$match\":\"*.jar\"}})",
	    "mappings":[{"input":"libs-local/app/(.*)","output":"prod/$1"}]}]}}`
	call(http.MethodPost, bundlesRoute, admin, create, http.StatusCreated)
	version := bundlesRoute + "/app/1.0"

	wrong := call(http.MethodPost, version+"/sign", with(map[string]string{"X-GPG-PASSPHRASE": "not-" + passphrase}), "", http.StatusBadRequest)
	if wrong.Header.Get("X-Checksum-Sha256") != "" {
		t.Fatal("a refused sign sent a digest")
	}
	call(http.MethodPost, version+"/sign", admin, `{"storing_repository":"libs-local"}`, http.StatusBadRequest)
	if b, err := rt.Store.Bundles().Get(ctx, "app", "1.0"); err != nil || b.State != model.BundleOpen {
		t.Fatalf("after refusals = %s, %v", b.State, err)
	}

	// The record and its work item roll back together.
	dist, _, _ := rt.modules.releases.HTTP()
	failing := *dist.Bundles
	failing.Work = failAfter{dist.Bundles.Work}
	if _, err := failing.Sign(ctx, "app", "1.0", nil, passphrase); !errors.Is(err, errAfterEnqueue) {
		t.Fatalf("failing sign = %v", err)
	}
	if b, _ := rt.Store.Bundles().Get(ctx, "app", "1.0"); b.State != model.BundleOpen || b.ManifestSHA256 != "" {
		t.Fatalf("a rolled-back sign left %+v", b)
	}
	if _, err := rt.Store.WorkQueue().Get(ctx, bundlev1.StoreKind, "app/1.0"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("a rolled-back sign left its work item: %v", err)
	}

	signed := call(http.MethodPost, version+"/sign", with(map[string]string{"X-GPG-PASSPHRASE": passphrase}), "", http.StatusOK)
	digest := signed.Header.Get("X-Checksum-Sha256")
	b, err := rt.Store.Bundles().Get(ctx, "app", "1.0")
	if err != nil || b.State != model.BundleSigned || b.StoringRepository != "release-bundles" {
		t.Fatalf("signed = %+v, %v", b, err)
	}
	arts, err := rt.Store.Bundles().Artifacts(ctx, "app", "1.0")
	if err != nil {
		t.Fatal(err)
	}
	canonical := signing.Canonical(b, arts)
	if digest == "" || digest != signing.Digest(canonical) {
		t.Fatalf("X-Checksum-Sha256 = %q, want the canonical manifest's", digest)
	}
	payloads := pendingStore(ctx, t, rt, "app", "1.0", nil)
	if head := call(http.MethodHead, version, admin, "", http.StatusOK); head.Header.Get("X-Checksum-Sha256") != digest {
		t.Fatalf("HEAD digest = %q", head.Header.Get("X-Checksum-Sha256"))
	}
	jose := do(t, h, http.MethodGet, version+"?format=jose", admin, "")
	wantStatus(t, jose, http.StatusOK)
	obj, err := josepkg.ParseSigned(jose.Body.String(), []josepkg.SignatureAlgorithm{josepkg.EdDSA})
	if err != nil {
		t.Fatal(err)
	}
	ring, err := openpgp.ReadArmoredKeyRing(strings.NewReader(public))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := obj.Verify(ed25519.PublicKey(ring[0].PrimaryKey.PublicKey.(*eddsa.PublicKey).X)); err != nil {
		t.Fatalf("the JWS does not verify with the public half: %v", err)
	}
	jws := do(t, h, http.MethodGet, version+"?format=jws", admin, "")
	wantStatus(t, jws, http.StatusOK)
	parts := strings.Split(jose.Body.String(), ".")
	if jsonField(t, jws.Body.String(), "protected") != parts[0] || jsonField(t, jws.Body.String(), "payload") != parts[1] ||
		jsonField(t, jws.Body.String(), "signature") != parts[2] || jws.Header().Get("Content-Type") != "application/jose+json" {
		t.Fatalf("jws = %s", jws.Body)
	}
	call(http.MethodPut, version, admin, `{"spec":{"queries":[{"aql":"items.find({\"repo\":\"libs-local\"})"}]}}`, http.StatusBadRequest)

	// The work item copies the version into release-bundles.
	// The runtime's workers run it; EnsureFresh waits for that run.
	if err := rt.Work.EnsureFresh(ctx, bundlev1.StoreKind, bundlev1.StoreKey("app", "1.0")); err != nil {
		t.Fatalf("storing = %v", err)
	}
	if b, _ := rt.Store.Bundles().Get(ctx, "app", "1.0"); b.State != model.BundleStored {
		t.Fatalf("after storing = %s", b.State)
	}
	manifest := do(t, h, http.MethodGet, "/artifactory/release-bundles/app/1.0/release-bundle.json", admin, "")
	wantStatus(t, manifest, http.StatusOK)
	if sum := sha256.Sum256(manifest.Body.Bytes()); hex.EncodeToString(sum[:]) != digest {
		t.Fatalf("the stored manifest's SHA-256 is not the digest: %s", manifest.Body)
	}
	stored := do(t, h, http.MethodGet, "/artifactory/release-bundles/app/1.0/release-bundle.json.jws", admin, "")
	wantStatus(t, stored, http.StatusOK)
	if stored.Body.String() != jose.Body.String() {
		t.Fatal("the stored JWS is not the version's")
	}
	for _, p := range []string{"app/a.jar", "app/b.jar"} {
		call(http.MethodDelete, "/artifactory/libs-local/"+p, admin, "", http.StatusNoContent)
	}
	for _, p := range []string{"a.jar", "b.jar"} {
		copied := do(t, h, http.MethodGet, "/artifactory/release-bundles/app/1.0/prod/"+p, admin, "")
		wantStatus(t, copied, http.StatusOK)
		if copied.Body.String() != "content of app/"+p {
			t.Fatalf("copy of %s = %q", p, copied.Body)
		}
	}

	// rbc --sign: create answers 201 with the digest; a dry run 200
	// without it. The sources were deleted above, so one comes back.
	call(http.MethodPut, "/artifactory/libs-local/app/c.jar", admin, "content of app/c.jar", http.StatusCreated)
	signedCreate := strings.Replace(create, `"version":"1.0"`, `"version":"2.0","sign_immediately":true`, 1)
	dry := call(http.MethodPost, bundlesRoute, with(map[string]string{"X-GPG-PASSPHRASE": passphrase}),
		strings.Replace(signedCreate, `"description"`, `"dry_run":true,"description"`, 1), http.StatusOK)
	if dry.Header.Get("X-Checksum-Sha256") != "" {
		t.Fatal("a dry run sent a digest")
	}
	created := call(http.MethodPost, bundlesRoute, with(map[string]string{"X-GPG-PASSPHRASE": passphrase}), signedCreate, http.StatusCreated)
	b2, err := rt.Store.Bundles().Get(ctx, "app", "2.0")
	if err != nil || b2.State != model.BundleSigned || created.Header.Get("X-Checksum-Sha256") != b2.ManifestSHA256 {
		t.Fatalf("signed create = %+v, %v", b2, err)
	}

	payloads = pendingStore(ctx, t, rt, "app", "2.0", payloads)

	// The Artifactory bundle view (RB-06) reads the stored version
	// COMPLETE, with its manifest and the stored JWS.
	const view = "/artifactory/api/release/bundles"
	versions := call(http.MethodGet, view+"/app", admin, "", http.StatusOK)
	if body := readAll(t, versions); !strings.Contains(body, `"status":"COMPLETE","version":"1.0"`) {
		t.Fatalf("view versions = %s", body)
	}
	manifest = do(t, h, http.MethodGet, view+"/app/1.0", admin, "")
	wantStatus(t, manifest, http.StatusOK)
	if got := jsonField(t, manifest.Body.String(), "artifacts"); !strings.Contains(got, `"repo_path":"prod/a.jar"`) ||
		!strings.Contains(got, `"repo_path":"prod/b.jar"`) {
		t.Fatalf("view manifest artifacts = %s", got)
	}
	viewJWS := do(t, h, http.MethodGet, view+"/app/1.0?format=jws", admin, "")
	wantStatus(t, viewJWS, http.StatusOK)
	if viewJWS.Body.String() != jose.Body.String() {
		t.Fatalf("view jws = %s", viewJWS.Body)
	}

	// Retention's delete of a stored version removes its folder in the
	// storing repository with its record, as the view's delete does.
	if err := rt.Work.EnsureFresh(ctx, bundlev1.StoreKind, bundlev1.StoreKey("app", "2.0")); err != nil {
		t.Fatalf("storing 2.0 = %v", err)
	}
	call(http.MethodGet, "/artifactory/release-bundles/app/2.0/release-bundle.json", admin, "", http.StatusOK)
	const retention = "/artifactory/api/v1/bundle/retention"
	call(http.MethodPost, retention+"/config/enable", admin, `{"enable":true}`, http.StatusOK)
	call(http.MethodPost, retention+"/delete", admin, `[{"bundle_name":"app","bundle_version":"2.0"}]`, http.StatusOK)
	call(http.MethodPost, retention+"/config/enable", admin, `{"enable":false}`, http.StatusOK)
	if _, err := rt.Store.Bundles().Get(ctx, "app", "2.0"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("retention left the record: %v", err)
	}
	if _, err := rt.Store.Items().Get(ctx, "release-bundles", false, "app/2.0"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("retention left the folder: %v", err)
	}

	// The view's delete removes the folder and the record; the sources'
	// repository is untouched.
	call(http.MethodDelete, view+"/source/app/1.0", admin, "", http.StatusOK)
	if _, err := rt.Store.Bundles().Get(ctx, "app", "1.0"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("the view's delete left the record: %v", err)
	}
	if _, err := rt.Store.Items().Get(ctx, "release-bundles", false, "app/1.0"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("the view's delete left the folder: %v", err)
	}
	call(http.MethodGet, "/artifactory/libs-local/app/c.jar", admin, "", http.StatusOK)

	// The Distribution deletes (jf ds rbdel) remove a stored version's
	// folder with its record: one version, then every version of a name,
	// an OPEN one among them.
	for _, v := range []string{"3.0", "4.0"} {
		call(http.MethodPost, bundlesRoute, with(map[string]string{"X-GPG-PASSPHRASE": passphrase}),
			strings.Replace(signedCreate, `"version":"2.0"`, `"version":"`+v+`"`, 1), http.StatusCreated)
		if err := rt.Work.EnsureFresh(ctx, bundlev1.StoreKind, bundlev1.StoreKey("app", v)); err != nil {
			t.Fatalf("storing %s = %v", v, err)
		}
		call(http.MethodGet, "/artifactory/release-bundles/app/"+v+"/prod/c.jar", admin, "", http.StatusOK)
	}
	call(http.MethodPost, bundlesRoute, admin, strings.Replace(create, `"version":"1.0"`, `"version":"5.0"`, 1), http.StatusCreated)
	call(http.MethodDelete, bundlesRoute+"/app/3.0", admin, "", http.StatusNoContent)
	if _, err := rt.Store.Items().Get(ctx, "release-bundles", false, "app/3.0"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("the Distribution delete left the folder: %v", err)
	}
	call(http.MethodGet, "/artifactory/release-bundles/app/4.0/release-bundle.json", admin, "", http.StatusOK)
	call(http.MethodDelete, bundlesRoute+"/app", admin, "", http.StatusNoContent)
	if _, err := rt.Store.Items().Get(ctx, "release-bundles", false, "app/4.0"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("the Distribution delete of every version left the folder: %v", err)
	}
	if _, err := rt.Store.Bundles().Get(ctx, "app", "5.0"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("the Distribution delete of every version left the OPEN one: %v", err)
	}
	call(http.MethodGet, "/artifactory/libs-local/app/c.jar", admin, "", http.StatusOK)
	for _, secret := range []string{passphrase, private} {
		if strings.Contains(answers.String(), secret) || strings.Contains(jose.Body.String(), secret) {
			t.Fatalf("an answer carries %.30q", secret)
		}
		if strings.Contains(logs.String(), secret) {
			t.Fatalf("a log line carries %.30q", secret)
		}
		for _, p := range payloads {
			if strings.Contains(p, secret) {
				t.Fatal("a work item carries the passphrase")
			}
		}
	}
	if logs.Len() == 0 {
		t.Fatal("no log lines to scan")
	}
}

// pendingStore checks the store work item a sign of name/version enqueued
// and returns seen with its payload added. The runtime's workers may have
// run it, and a finished item is removed, before the test reads it: then
// there is nothing left to check, and the version reaching STORED later
// shows it was enqueued. bundlev1's TestUnitServiceSign pins the payload
// exactly, so a passphrase in it fails there whichever way this race goes.
func pendingStore(ctx context.Context, t *testing.T, rt *Runtime, name, version string, seen []string) []string {
	t.Helper()
	it, err := rt.Store.WorkQueue().Get(ctx, bundlev1.StoreKind, bundlev1.StoreKey(name, version))
	if errors.Is(err, kernel.ErrNotFound) {
		return seen
	}
	if want := `{"name":"` + name + `","version":"` + version + `"}`; err != nil || string(it.Payload) != want {
		t.Fatalf("work item = %+v, %v", it, err)
	}
	return append(seen, string(it.Payload))
}

func readAll(t *testing.T, r *http.Response) string {
	t.Helper()
	b, err := io.ReadAll(r.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
