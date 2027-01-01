package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/releases/core/bundlev2"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
)

const (
	bundleSignature     = "GET /lifecycle/api/v2/release_bundle/signatures/{name}/{version}"
	bundleSignaturePath = "/lifecycle/api/v2/release_bundle/signatures"
	bundleV2Create      = "POST /lifecycle/api/v2/release_bundle"
	bundleV2CreatePath  = "/lifecycle/api/v2/release_bundle"
	bundleV2Status      = "GET /lifecycle/api/v2/release_bundle/statuses/{name}/{version}"
	bundleV2StatusPath  = "/lifecycle/api/v2/release_bundle/statuses"
)

// lifecycleStatusRows: the signature read (RB-01), and the create and the
// status read (RB-02). The fixture stores no release bundle v2 version, so
// the administrator's answer to a read is the 404 of a version that is
// absent; TestAccBundleV2SignatureRead and the suites of
// test/server/releases read stored ones. The create is a dry run of a
// source that is missing, so no row leaves a version, a key pair or a
// storing repository behind for the rows after it. The bundle's permission
// is asked before anything is read, so everyone else is refused the same
// for any name; only the form of a create is checked before that.
func lifecycleStatusRows() []statusCase {
	const (
		path   = bundleSignaturePath + "/st-app/1.0.0"
		status = bundleV2StatusPath + "/st-app/1.0.0"
		dryRun = bundleV2CreatePath + "?dry_run=true"
		create = `{"release_bundle_name":"st-app","release_bundle_version":"1.0.0","source_type":"artifacts",` +
			`"source":{"artifacts":[{"path":"st-nowhere/app.txt"}]}}`
		nameless = `{"release_bundle_version":"1.0.0"}`
	)
	return []statusCase{
		{bundleV2Create, dryRun, "admin", create, 404},
		{bundleV2Create, dryRun, "admin", nameless, 400},
		{bundleV2Create, dryRun, "user", nameless, 400},
		{bundleV2Create, dryRun, "admin", `{`, 400},
		// No boolean is refused: one that is not "true" is false.
		{bundleV2Create, dryRun + "&async=perhaps", "admin", create, 404},
		{bundleV2Create, dryRun, "user", create, 403},
		{bundleV2Create, dryRun, "", create, 401},
		{bundleV2Create, dryRun, "anonymous", create, 401},
		{bundleV2Status, status, "admin", "", 404},
		{bundleV2Status, status + "?project=default", "admin", "", 404},
		{bundleV2Status, status, "user", "", 403},
		{bundleV2Status, status, "", "", 401},
		{bundleV2Status, status, "anonymous", "", 401},
		{bundleSignature, path, "admin", "", 404},
		{bundleSignature, path + "?project=default", "admin", "", 404},
		{bundleSignature, path, "user", "", 403},
		{bundleSignature, path, "", "", 401},
		{bundleSignature, path, "anonymous", "", 401},
	}
}

// lifecycleMatrixRows: the signature and status reads need Read on the
// bundle in the release bundle section of the permissions, and the create
// Read and Write there. No principal of the matrix holds anything in that
// section, its grants being the artifact and build sections', so the rule
// is the administrators'; a holder of Read alone is
// TestAccBundleV2SignatureRead's reader, and TestAccBundleV2CreateRights
// has the holders of the create's two. The create is a dry run of a file
// that exists, so a principal who may read that file is still refused, and
// no principal's request changes what the next one sees.
func lifecycleMatrixRows() []matrixRow {
	return []matrixRow{
		row(bundleV2Create, bundleV2CreatePath+"?dry_run=true",
			`{"release_bundle_name":"m-{p}","release_bundle_version":"1","source_type":"artifacts",`+
				`"source":{"artifacts":[{"path":"libs-local/rb2/{p}.txt"}]}}`,
			administrators, http.StatusOK).seeding(deployed("rb2/{p}.txt")),
		row(bundleV2Status, bundleV2StatusPath+"/m-{p}/1", "", administrators, http.StatusNotFound),
		row(bundleSignature, bundleSignaturePath+"/m-{p}/1", "", administrators, http.StatusNotFound),
	}
}

// keyMaterialMarkers are what a private key, an armoured signature made
// with one, or a passphrase would look like in an answer.
var keyMaterialMarkers = []string{"PRIVATE KEY", "PGP PRIVATE", "privateKey", "passphrase"}

// TestAccDefaultLifecycleKeyCreatedOnce: two concurrent first uses of the
// default key pair sign with the same pair, which the key pair API then
// lists once and without private material; Prepare refuses to run inside a
// transaction, and Seal after the pair is deleted answers 404 and creates
// none. No operation signs yet, so the test builds the signer from the
// application's own access API and store.
func TestAccDefaultLifecycleKeyCreatedOnce(t *testing.T) {
	for _, backend := range []string{"sqlite", "postgres"} {
		t.Run(backend, func(t *testing.T) {
			const password = "rb-v2-password"
			var logs bytes.Buffer
			logger := slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
			rt, h := releaseSigningRuntime(t, backend, password, logger)
			ctx := t.Context()
			api := rt.modules.access.API()
			signer := bundlev2.Signer{Keys: api.Keys, Ensurer: api.KeypairEnsurer, InTx: rt.Store.InTx}
			st := bundlev2.NewStatement(model.Version{
				Key: model.VersionKey{Repository: model.DefaultRepository, Name: "app", Version: "1.0.0"},
			}, nil, nil, bundlev2.Filters{})

			type sealed struct {
				envelope []byte
				keyID    string
				err      error
			}
			results := make([]sealed, 2)
			start := make(chan struct{})
			var wg sync.WaitGroup
			for i := range results {
				wg.Go(func() {
					<-start
					if _, err := signer.Prepare(ctx, ""); err != nil {
						results[i].err = err
						return
					}
					results[i].envelope, results[i].keyID, results[i].err = signer.Seal(ctx, "", st)
				})
			}
			close(start)
			wg.Wait()
			// The pair is trusted under its name, so Verify proves that
			// both envelopes were signed by the one stored pair.
			stored, err := api.Keys.Keypair(ctx, model.DefaultKeyName)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := api.TrustedKeys.Add(ctx, model.DefaultKeyName, stored.PublicKey); err != nil {
				t.Fatal(err)
			}
			for i, r := range results {
				if r.err != nil || r.keyID != model.DefaultKeyName {
					t.Fatalf("first use %d = %q, %v", i, r.keyID, r.err)
				}
				if name, _, err := bundlev2.Verify(ctx, r.envelope, api.TrustedKeys); err != nil || name != model.DefaultKeyName {
					t.Fatalf("first use %d signed with another pair: %q, %v", i, name, err)
				}
			}

			admin := basic("admin", password)
			rec := do(t, h, http.MethodGet, "/artifactory/api/security/keypair", admin, "")
			wantStatus(t, rec, http.StatusOK)
			var listed []struct {
				PairName, PairType, Alias, PublicKey string
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &listed); err != nil {
				t.Fatalf("decode %s: %v", rec.Body, err)
			}
			if len(listed) != 1 || listed[0].PairName != model.DefaultKeyName || listed[0].PairType != "GPG" ||
				listed[0].Alias != model.DefaultKeyName || listed[0].PublicKey != stored.PublicKey {
				t.Fatalf("key pairs = %+v", listed)
			}
			for _, marker := range keyMaterialMarkers {
				if strings.Contains(rec.Body.String(), marker) {
					t.Fatalf("the key pair list holds %q: %s", marker, rec.Body)
				}
			}

			err = rt.Store.Tx(ctx, func(ctx context.Context) error {
				_, err := signer.Prepare(ctx, "")
				return err
			})
			if err == nil {
				t.Fatal("Prepare inside a transaction went through")
			}

			wantStatus(t, do(t, h, http.MethodDelete, "/artifactory/api/security/keypair/"+model.DefaultKeyName, admin, ""), http.StatusOK)
			_, _, err = signer.Seal(ctx, "", st)
			var typed *apierror.Error
			if !errors.As(err, &typed) || typed.Status != http.StatusNotFound || typed.Message != "Key-pair default-lifecycle-key not found" {
				t.Fatalf("Seal after the pair is deleted = %v", err)
			}
			rec = do(t, h, http.MethodGet, "/artifactory/api/security/keypair", admin, "")
			wantStatus(t, rec, http.StatusOK)
			if strings.TrimSpace(rec.Body.String()) != "[]" {
				t.Fatalf("Seal created a key pair: %s", rec.Body)
			}
			for _, marker := range []string{"-----BEGIN", "PRIVATE KEY"} {
				if strings.Contains(logs.String(), marker) {
					t.Fatalf("the log holds %q", marker)
				}
			}
		})
	}
}

// TestAccBundleV2SignatureRead: the signature read returns the bytes stored
// at a version's release-bundle.json.evd, to an administrator and to a user
// who holds Read on the bundle in the release bundle section; a version
// without the file is 404 with its path; a user without Read is refused
// with 403 for a version that exists and for one that does not, and a
// request without credentials with 401. No answer carries key material.
func TestAccBundleV2SignatureRead(t *testing.T) {
	for _, backend := range []string{"sqlite", "postgres"} {
		t.Run(backend, func(t *testing.T) {
			const password = "rb-v2-password"
			rt, h := releaseSigningRuntime(t, backend, password, slog.New(slog.DiscardHandler))
			ctx := t.Context()
			access := rt.modules.access.API()
			artifacts := rt.modules.artifacts.API()
			admin := basic("admin", password)
			adminJSON := map[string]string{"Authorization": admin["Authorization"], "Content-Type": "application/json"}

			// What RB-02 will do on a create: sign a statement with the
			// default pair and put it in the storing repository.
			storing, err := artifacts.ReleaseBundleRepositories.Ensure(ctx, "")
			if err != nil {
				t.Fatal(err)
			}
			signer := bundlev2.Signer{Keys: access.Keys, Ensurer: access.KeypairEnsurer, InTx: rt.Store.InTx}
			if _, err := signer.Prepare(ctx, ""); err != nil {
				t.Fatal(err)
			}
			key := model.VersionKey{Repository: storing.Key, Name: "app", Version: "1.0.0"}
			envelope, _, err := signer.Seal(ctx, "", bundlev2.NewStatement(model.Version{Key: key, CreatedBy: "admin"}, nil, nil, bundlev2.Filters{}))
			if err != nil {
				t.Fatal(err)
			}
			if err := artifacts.BundleItems.Put(ctx, artifactsapi.BundlePut{
				Repository: storing.Key, Path: key.ManifestPath(), Content: envelope,
			}); err != nil {
				t.Fatal(err)
			}

			for _, name := range []string{"reader", "outsider"} {
				if err := rt.Store.Users().Create(ctx, accesstest.User{Name: name, PasswordHash: cheapHash}); err != nil {
					t.Fatal(err)
				}
			}
			wantStatus(t, do(t, h, http.MethodPut, permV2+"/rb-readers", adminJSON,
				`{"name":"rb-readers","releaseBundle":{"repositories":["release-bundles-v2"],`+
					`"actions":{"users":{"reader":["read"]}}}}`), http.StatusOK)
			reader, outsider := basic("reader", "pw"), basic("outsider", "pw")

			const (
				present = bundleSignaturePath + "/app/1.0.0"
				absent  = bundleSignaturePath + "/app/2.0.0"
				missing = `{"errors":[{"message":"Path not found: release-bundles-v2/app/2.0.0/release-bundle.json.evd","status":404}]}`
			)
			var answers strings.Builder
			call := func(path string, headers map[string]string, want int) string {
				t.Helper()
				rec := do(t, h, http.MethodGet, path, headers, "")
				wantStatus(t, rec, want)
				answers.WriteString(rec.Body.String())
				return rec.Body.String()
			}
			for who, headers := range map[string]map[string]string{"the administrator": admin, "a holder of Read": reader} {
				for _, path := range []string{present, present + "?project=default", present + "?repository_key=release-bundles-v2"} {
					if got := call(path, headers, http.StatusOK); got != string(envelope) {
						t.Fatalf("%s read %s:\n got %s\nwant %s", who, path, got, envelope)
					}
				}
				if got := call(absent, headers, http.StatusNotFound); strings.TrimSpace(got) != missing {
					t.Fatalf("%s read a version without the file: %s", who, got)
				}
			}
			rec := do(t, h, http.MethodGet, present, admin, "")
			if got := rec.Header().Get("Content-Type"); got != "application/json" {
				t.Fatalf("Content-Type = %q", got)
			}
			// Read on this repository's bundles says nothing about another's.
			call(present+"?project=alpha", reader, http.StatusForbidden)
			refusals := map[string]string{}
			for _, path := range []string{present, absent} {
				refusals[path] = call(path, outsider, http.StatusForbidden)
				call(path, nil, http.StatusUnauthorized)
			}
			if refusals[present] != refusals[absent] {
				t.Fatalf("a user without Read can tell a version that exists from one that does not:\n%s\n%s",
					refusals[present], refusals[absent])
			}
			if name, statement, err := bundlev2.Verify(ctx, []byte(call(present, reader, http.StatusOK)), access.TrustedKeys); err == nil {
				t.Fatalf("an untrusted pair's envelope verified: %s, %s", name, statement)
			}
			for _, marker := range append([]string{"-----BEGIN", "PGP SIGNATURE"}, keyMaterialMarkers...) {
				if strings.Contains(answers.String(), marker) {
					t.Fatalf("an answer holds %q", marker)
				}
			}
		})
	}
}
