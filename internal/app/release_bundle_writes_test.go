package app

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ProtonMail/go-crypto/openpgp"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/releases/core/signing"
)

func TestAccReleaseBundleWriteContracts(t *testing.T) {
	for _, backend := range []string{"sqlite", "postgres"} {
		t.Run(backend, func(t *testing.T) { testBundleWrites(t, backend) })
	}
}

func testBundleWrites(t *testing.T, backend string) {
	const password = "write-contract-fixture"
	rt, h := releaseSigningRuntime(t, backend, password, slog.New(slog.DiscardHandler))
	admin := basic("admin", password)
	admin["Content-Type"] = "application/json"
	call := func(method, path, body string, status int) *httptest.ResponseRecorder {
		t.Helper()
		resp := do(t, h, method, path, admin, body)
		wantStatus(t, resp, status)
		return resp
	}
	serviceID, err := rt.Store.Instance().ID(t.Context())
	if err != nil || serviceID == "" {
		t.Fatalf("source identity: %q, %v", serviceID, err)
	}
	call(http.MethodPut, "/artifactory/api/repositories/libs-local", `{"rclass":"local","packageType":"generic"}`, 200)
	call(http.MethodPut, "/artifactory/libs-local/app/payload", "seven!!", 201)
	call(http.MethodPut, "/artifactory/libs-local/second/payload", "four", 201)
	const alias = "selected-key"
	for _, name := range []string{"default-key", alias} {
		pub, priv := lockedPGPKey(t, password)
		_, err := rt.modules.access.API().BundleSigningKeys.Add(t.Context(), accessapi.BundleSigningKey{Alias: name, PublicKey: pub, PrivateKey: priv, Passphrase: password})
		if err != nil {
			t.Fatal(err)
		}
	}
	selected, err := rt.modules.access.API().BundleSigningKeys.Get(t.Context(), alias)
	if err != nil || selected.IsDefault {
		t.Fatalf("selected key default=%t, err=%v", selected.IsDefault, err)
	}
	ring, err := openpgp.ReadArmoredKeyRing(strings.NewReader(selected.PublicKey))
	if err != nil {
		t.Fatal(err)
	}
	call(http.MethodPost, "/access/api/v1/projects", `{"project_key":"other","display_name":"Other project"}`, http.StatusCreated)
	tokens := rt.modules.access.API().Tokens
	restricted, err := tokens.Issue(t.Context(), accessapi.TokenRequest{
		Username: "admin", Scope: kernel.Scope{Entries: []kernel.ScopeEntry{{Kind: kernel.ScopeGroups, Names: []string{"readers"}}}}, ByAdmin: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	projectToken, err := tokens.Issue(t.Context(), accessapi.TokenRequest{
		Username: "admin", ProjectKey: "other", Scope: kernel.UserScope(), ByAdmin: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	const spec = `{
        "project_key": "alpha",
        "source_artifactory_id": "jfrt@request-metadata",
        "exclude_props_patterns": ["ci.*"],
        "queries": [{
            "query_name": "files",
            "aql": "items.find({\"repo\":\"libs-local\",\"name\":\"payload\"})",
            "mappings": [{"input":"libs-local/(.*)","output":"prod/$1"}],
            "added_props": [{"key":"channel","values":["stable"]}],
            "exclude_props_patterns": ["ignore.*"]
        }]
    }`
	const signed = `"sign_immediately":true,"signing_key_alias":"selected-key",`
	for _, method := range []string{http.MethodPost, http.MethodPut} {
		t.Run(method, func(t *testing.T) {
			name := strings.ToLower(method)
			version := bundlesRoute + "/" + name + "/1"
			create := `{"name":"` + name + `","version":"1",`
			path, body, status := bundlesRoute+"?project=alpha", create+signed+`"spec":`+spec+"}", http.StatusCreated
			if method == http.MethodPut {
				// The body alone selects the project on create. An update must retain it.
				initial := strings.Replace(spec, "prod/$1", "initial/$1", 1)
				call(http.MethodPost, bundlesRoute, create+`"spec":`+initial+"}", 201)
				path, body, status = version, "{"+signed+`"spec":`+spec+"}", http.StatusOK
			}
			wantStatus(t, do(t, h, method, path, nil, body), 401)
			for _, token := range []string{restricted.AccessToken, projectToken.AccessToken} {
				auth := map[string]string{"Authorization": "Bearer " + token, "Content-Type": "application/json"}
				wantStatus(t, do(t, h, method, path, auth, body), http.StatusForbidden)
			}
			call(method, path, strings.Replace(body, `"alpha"`, `"other"`, 1), 400)
			call(method, path, strings.Replace(body, alias, "absent-key", 1), 400)
			dry := call(method, path, strings.Replace(body, `"sign_immediately"`, `"dry_run":true,"sign_immediately"`, 1), 200)
			if dry.Header().Get("X-Checksum-Sha256") != "" || jsonField(t, dry.Body.String(), "state") != "OPEN" || jsonField(t, dry.Body.String(), "state_details") != "null" {
				t.Fatal("dry run returned signed state")
			}
			if method == http.MethodPost {
				call(http.MethodGet, version, "", 404)
			} else {
				got := call(http.MethodGet, version, "", 200)
				if jsonField(t, got.Body.String(), "state") != "OPEN" || jsonField(t, got.Body.String(), "artifacts.0.target_repo_path") != "initial/app/payload" {
					t.Fatal("refused update changed state")
				}
			}
			rec := call(method, path, body, status)
			if rec.Header().Get("Content-Type") != "application/json" {
				t.Fatalf("write media type %q", rec.Header().Get("Content-Type"))
			}
			for field, want := range map[string]string{
				"state": "SIGNED", "status": "SIGNED", "state_details": "IN_PROGRESS", "xray_triggering_status": "NOT_TRIGGERED",
				"artifacts_size": "11", "artifacts.0.sourceRepoPath": "libs-local/app/payload", "artifacts.0.targetRepoPath": "prod/app/payload",
				"artifacts.0.source_artifactory_id": serviceID, "artifacts.0.props.0.key": "channel",
				"spec": jsonField(t, `{"spec":`+spec+"}", "spec"),
			} {
				if got := jsonField(t, rec.Body.String(), field); got != want {
					t.Fatalf("%s = %s, want %s", field, got, want)
				}
			}
			b, err := rt.Store.Bundles().Get(t.Context(), name, "1")
			if err != nil || b.SigningKeyAlias != alias || b.ProjectKey != "alpha" {
				t.Fatalf("stored alias %q project %q err=%v", b.SigningKeyAlias, b.ProjectKey, err)
			}
			arts, err := rt.Store.Bundles().Artifacts(t.Context(), name, "1")
			if err != nil {
				t.Fatal(err)
			}
			canonical := signing.Canonical(b, arts)
			if _, err := openpgp.CheckArmoredDetachedSignature(ring, bytes.NewReader(canonical), bytes.NewReader(b.Signature), nil); err != nil {
				t.Fatalf("selected key failed signature verification: %v", err)
			}
			digest := signing.Digest(canonical)
			if digest != rec.Header().Get("X-Checksum-Sha256") || digest != call(http.MethodHead, version, "", 200).Header().Get("X-Checksum-Sha256") {
				t.Fatal("write and HEAD must return the signed manifest digest")
			}
			read := call(http.MethodGet, version, "", 200).Body.String()
			if jsonField(t, read, "artifacts.0.target_repo_path") != "prod/app/payload" || jsonField(t, read, "artifacts.0.targetRepoPath") != "null" ||
				jsonField(t, read, "spec") != "null" {
				t.Fatal("GET did not preserve the stored target path and read projection")
			}
			call(http.MethodPut, version, `{"spec":`+spec+"}", 400)
			t.Logf(
				"anonymous 401, restricted and other-project tokens 403, project and key conflicts 400, dry run 200, signed write %d application/json, 11 artifact bytes, verified nondefault signature and HEAD checksum, signed update 400",
				status,
			)
		})
	}
}
