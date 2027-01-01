package app

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/middleware"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/repopath"
)

func TestAccManagementBodyLimitIsConfigured(t *testing.T) {
	h := NewRouter(RouterConfig{ManagementBodyLimit: 2048})
	for _, tc := range []struct{ name, method, path string }{
		{"generated", http.MethodPut, "/artifactory/api/repositories/example"},
		{"lifecycle", http.MethodPost, "/lifecycle/api/v2/release_bundle"},
		{"lifecycle_tag", http.MethodPut, "/lifecycle/api/v2/release_bundle/records/app/1/tag"},
		{"lifecycle_update", http.MethodPatch, "/lifecycle/api/v2/release_bundle"},
		{"lifecycle_delete", http.MethodDelete, "/lifecycle/api/v2/release_bundle/records/app/1"},
		{"lifecycle_promote", http.MethodPost, "/lifecycle/api/v2/promotion/records/app/1"},
		{"lifecycle_rollback", http.MethodPost, "/lifecycle/api/v2/promotion/rollback/app/1"},
		{"descriptor", http.MethodPatch, "/artifactory/api/system/configuration"},
		{"service_trust", http.MethodPost, "/artifactory/api/v1/service_trust/exchange"},
		{"access", http.MethodPost, "/artifactory/api/security/token"},
		{"multipart", http.MethodPost, "/artifactory/api/v1/uploads/create"},
		{"metadata", http.MethodPatch, "/artifactory/api/metadata/example/file"},
		{"replication", http.MethodPost, "/artifactory/api/replication/execute/example"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(strings.Repeat(" ", 2048)))
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			if w.Code == http.StatusRequestEntityTooLarge {
				t.Fatalf("at limit: %d %s", w.Code, w.Body)
			}
			checkDeclaredManagementLimit(t, h, tc.method, tc.path, 2049, "request body exceeds 2048 bytes")
		})
	}
	t.Run("zero", func(t *testing.T) {
		checkDeclaredManagementLimit(t, NewRouter(RouterConfig{}), http.MethodPatch, "/artifactory/api/system/configuration", 67108865, "request body exceeds 67108864 bytes")
	})
}

func TestAccGeneratedBodyLimitWithoutLength(t *testing.T) {
	h := NewRouter(RouterConfig{ManagementBodyLimit: 2048})
	body := strings.NewReader(strings.Repeat(" ", 2048) + "{}")
	req := httptest.NewRequest(http.MethodPut, "/artifactory/api/repositories/example", io.MultiReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	// The generated binder reports its decoding error after reading just one
	// excess byte. An explicit Content-Length takes the earlier middleware path.
	const message = "can't decode JSON body: http: request body too large"
	var result struct{ Errors []struct{ Message string } }
	if w.Code != http.StatusRequestEntityTooLarge || json.Unmarshal(w.Body.Bytes(), &result) != nil || len(result.Errors) != 1 || result.Errors[0].Message != message ||
		body.Len() != 1 {
		t.Fatalf("undeclared length: %d %s, left %d bytes, want 413 %q and one unread byte", w.Code, w.Body, body.Len(), message)
	}
}

func checkDeclaredManagementLimit(t *testing.T, h http.Handler, method, path string, length int64, message string) {
	t.Helper()
	req := httptest.NewRequest(method, path, &endlessBody{t: t})
	req.ContentLength = length
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	var body struct{ Errors []struct{ Message string } }
	if w.Code != http.StatusRequestEntityTooLarge || json.Unmarshal(w.Body.Bytes(), &body) != nil || len(body.Errors) != 1 || body.Errors[0].Message != message {
		t.Fatalf("declared length %d: %d %s, want 413 %q", length, w.Code, w.Body, message)
	}
}

type bodyRouteEvidence struct {
	class, bound, reason  string
	reader                string
	testPackage, testName string
}

type bodyRoute struct {
	bodyRouteEvidence
	// A single function can handle content, metadata and body-free operations.
	branches map[string]bodyRouteEvidence
	// Dispatchers beneath an opaque wildcard mount can have separate body policies.
	readerPackage string
	readers       map[string]bodyRouteEvidence
}

var (
	storagePropertiesBody = bodyRoute{
		bodyRouteEvidence: bodyRouteEvidence{class: "none", testPackage: "test/server/artifacts", testName: "TestAccStoragePropertiesIgnoreRequestBody"},
	}
	peerRequestBody = bodyRoute{
		bodyRouteEvidence: bodyRouteEvidence{
			class:       "own",
			bound:       "peeradapter.Server.MaxRequestBody",
			testPackage: "internal/federation/adapters/peer",
			testName:    "TestUnitMiddlewareRefusals",
		},
	}
)

func storedBody(reader, bound, reason string) bodyRoute {
	return bodyRoute{bodyRouteEvidence: bodyRouteEvidence{class: "streaming", reader: reader, bound: bound, reason: reason}}
}

func boundedBody(bound, pkg, test string) bodyRoute {
	return bodyRoute{bodyRouteEvidence: bodyRouteEvidence{class: "own", bound: bound, testPackage: pkg, testName: test}}
}

func unreadRoute(pkg, test string) bodyRoute {
	return bodyRoute{bodyRouteEvidence: bodyRouteEvidence{class: "none", testPackage: pkg, testName: test}}
}

var (
	nixUpload = storedBody(
		"ecosystem/nix/http/nix.go:put",
		"nixfmt.MaxArchiveBytes or nixfmt.MaxMetadataBytes",
		"The Nix cache stores the uploaded archive or cache metadata under its repository path.",
	)
	swiftUpload = storedBody(
		"ecosystem/swift/http/publish.go:uploadRelease",
		"swiftfmt.MaxArchiveBytes+maxPublishMetadata+(1<<20)",
		"Swift stores the release archive from the multipart request.",
	)
	nugetUpload = storedBody("adapters/http/pkgroute/form.go:readForm", "pkgroute.maxFormFields (non-file fields)", "NuGet stores the package file from the multipart request.")
	pypiUpload  = storedBody("adapters/http/pkgroute/form.go:readForm", "pkgroute.maxFormFields (non-file fields)", "PyPI stores the distribution file from the multipart request.")
)

func packageWildcard(row bodyRoute, pkg string, readers map[string]bodyRouteEvidence) bodyRoute {
	row.readerPackage = "internal/artifacts/ecosystem/" + pkg + "/http"
	row.readers = readers
	return row
}

var (
	unsupportedMethod = unreadRoute("test/server/artifacts", "TestAccRefusedMutationsIgnoreRequestBody")
	itemMutation      = unreadRoute("test/server/artifacts", "TestAccItemMutationsIgnoreRequestBody")
	artifactDeploy    = storedBody("adapters/http/items.go:deployRequest", "", "The item service stores the submitted file or expands its archive into repository items.")
	goUpload          = storedBody("ecosystem/golang/http/publish.go:publish", "", "Go stores immutable module zip and mod files.")
	dockerBlob        = storedBody("ecosystem/docker/http/blobs.go:startUpload", "", "The Docker registry stores a complete blob in one request.")
	dockerChunk       = storedBody("ecosystem/docker/http/blobs.go:chunk", "chunk Content-Range length when supplied", "The Docker registry appends the upload chunk to a blob.")
	dockerManifest    = storedBody(
		"ecosystem/docker/http/manifests.go:readManifest",
		"layout.MaxManifestSize",
		"The Docker registry stores the original bytes of a verified manifest.",
	)
	conanUpload = storedBody("ecosystem/conan/http/local.go:upload", "maxUpload", "Conan stores a recipe or package file.")
	npmPublish  = storedBody("ecosystem/npm/http/publish.go:publish", "h.maxPublish", "npm stores the package tarball from the publish document.")
	npmTag      = boundedBody("maxTagBody", "internal/artifacts/ecosystem/npm/http", "TestAccDistTagReadBound")
	npmDelete   = unreadRoute("test/server/artifacts/npm", "TestAccNPMRemovalsIgnoreRequestBody")
)

func deployBody() bodyRoute {
	row := artifactDeploy
	row.branches = map[string]bodyRouteEvidence{
		"recordChecksum":   boundedBody("checksumSidecarLimit", "test/server/artifacts", "TestAccDeploymentBodyBranches").bodyRouteEvidence,
		"makeFolder":       unreadRoute("test/server/artifacts", "TestAccDeploymentBodyBranches").bodyRouteEvidence,
		"deployByChecksum": unreadRoute("test/server/artifacts", "TestAccDeploymentBodyBranches").bodyRouteEvidence,
	}
	return row
}

func conanBody(row bodyRoute) bodyRoute {
	row.branches = map[string]bodyRouteEvidence{
		"upload manifest": boundedBody("maxManifest", "test/server/artifacts/conan", "TestAccConanManifestAndUploadRejections").bodyRouteEvidence,
	}
	return packageWildcard(row, "conan", map[string]bodyRouteEvidence{"upload": conanUpload.bodyRouteEvidence})
}

func dockerBody(row bodyRoute) bodyRoute {
	return packageWildcard(row, "docker", map[string]bodyRouteEvidence{
		"startUpload":  dockerBlob.bodyRouteEvidence,
		"chunk":        dockerChunk.bodyRouteEvidence,
		"readManifest": dockerManifest.bodyRouteEvidence,
	})
}

func npmBody(row bodyRoute) bodyRoute {
	const pkg = "internal/artifacts/ecosystem/npm/http"
	row.branches = map[string]bodyRouteEvidence{
		"publish metadata update": boundedBody("h.maxPublish", pkg, "TestAccPublishSizeLimits").bodyRouteEvidence,
	}
	return packageWildcard(row, "npm", map[string]bodyRouteEvidence{
		"publish":           npmPublish.bodyRouteEvidence,
		"unpublishVersions": boundedBody("h.maxPublish", pkg, "TestAccUnpublishRefusals").bodyRouteEvidence,
		"addTag":            npmTag.bodyRouteEvidence,
		"login":             boundedBody("loginBodyMax", pkg, "TestAccLoginNames").bodyRouteEvidence,
	})
}

// Keep this list independent of the route walk. A newly mounted method
// needs its own evidence even when the other methods share one dispatcher.
// Each new streaming reader must call middleware.ContentBody before its first read.
var bodyRoutes = allBodyRoutes()

func allBodyRoutes() map[string]bodyRoute {
	rows := operationBodyRoutes()
	for _, method := range []string{"POST", "PUT", "PATCH", "DELETE"} {
		for _, pattern := range []string{
			"/.well-known/terraform.json", "/apptrust/*", "/lifecycle/*", "/mc/*", "/xray/*",
			"/artifactory/api/conan/{repoKey}/", "/v2", "/artifactory/api/docker/{repoKey}/v2",
			"/artifactory/api/docker/{repo-key}/v2/_catalog", "/artifactory/api/docker/{repo-key}/v2/{imageName}/tags/list",
		} {
			rows[method+" "+pattern] = unsupportedMethod
		}
		rows[method+" /artifactory/api/terraform/*"] = packageWildcard(unsupportedMethod, "terraform", nil)
	}
	// Evidence's creates and deletes are outside the management group. The
	// creates bring their own bound, evidencehttp.FileSizeLimitMB, and the
	// revocations read no body (EVD-05, EVD-06).
	for _, route := range []string{
		"POST /evidence/api/v1/subject/{subjectRepoPath}", "POST /evidence/api/v1/subject/*",
		"POST /evidence/api/v1/entity/{type}/{id}", "POST /evidence/api/v1/entity/{type}/*",
	} {
		rows[route] = boundedBody("evidencehttp.FileSizeLimitMB", "test/server/evidence", "TestAccEvidenceBodyLimit")
	}
	for _, route := range []string{
		"DELETE /evidence/api/v1/entity/{type}/{id}/{evidenceName}", "DELETE /evidence/api/v1/entity/{type}/{id}/*",
	} {
		rows[route] = unreadRoute("test/server/evidence", "TestAccEntityRevokeIgnoresRequestBody")
	}
	for _, route := range []string{"DELETE /evidence/api/v1/evidence/{selector}", "DELETE /evidence/api/v1/evidence/*"} {
		rows[route] = unreadRoute("test/server/evidence", "TestAccRevokeIsRepeatable")
	}
	for _, prefix := range []string{"/v2/*", "/artifactory/api/docker/{repoKey}/v2/*"} {
		rows["POST "+prefix] = dockerBody(dockerBlob)
		rows["PATCH "+prefix] = dockerBody(dockerChunk)
		rows["PUT "+prefix] = dockerBody(dockerManifest)
		rows["DELETE "+prefix] = dockerBody(unreadRoute("test/server/artifacts", "TestAccDockerCancellationIgnoresRequestBody"))
	}
	return rows
}

func operationBodyRoutes() map[string]bodyRoute {
	const item = "/artifactory/{repoKey:(?:[^a/][^/]*|a(?:[^p/][^/]*)?|ap(?:[^i/][^/]*)?|api[^/]+)}/"
	const backend = "internal/artifacts/ecosystem/terraformbackend/http"
	const hub = "test/server/artifacts/huggingface"
	mavenCalculation := unreadRoute("test/server/artifacts/maven", "TestAccCalculateMetadataOverHTTP")
	pomGeneration := unreadRoute("test/server/artifacts/maven", "TestAccGeneratePomOverHTTP")
	loginForm := boundedBody("loginFormBodyLimit", "internal/access/adapters/http/login", "TestUnitNativeLoginBodyLimits")
	modelCommit := boundedBody("maxCommitBody", "internal/artifacts/ecosystem/machinelearning/http", "TestUnitModelCommitBodyLimit")
	gemYank := boundedBody("maxYankBody", "test/server/artifacts", "TestAccPackageMetadataRequestReadBounds")
	hubMetadata := boundedBody("maxMetadataBody", "test/server/artifacts", "TestAccPackageMetadataRequestReadBounds")
	nugetMutation := unreadRoute("test/server/artifacts/nuget", "TestAccNuGetClientWrites")
	packageOperation := unreadRoute("test/server/artifacts", "TestAccPackageOperationsIgnoreRequestBody")
	cookbookDeletion := unreadRoute("test/server/artifacts/chef", "TestAccCookbookDeletesIgnoreRequestBody")
	workspaceAction := unreadRoute("test/server/artifacts/terraformbackend", "TestAccWorkspaceActionsIgnoreRequestBody")
	cargoYank := unreadRoute("test/server/artifacts", "TestAccCargoYankIgnoresRequestBody")
	aqlQuery := boundedBody("aqlBodyLimit", "test/server/artifacts", "TestAccAQLRequestReadBound")
	lfsLock := boundedBody("maxLockRequest", "internal/artifacts/ecosystem/gitlfs/http", "TestAccLFSLockRequestBound")
	ansibleUpload := storedBody(
		"ecosystem/ansible/http/ansible.go:publish",
		"2*ansiblefmt.MaxArchiveBytes+maxPageBytes",
		"The multipart file contains the collection archive to publish.",
	)
	cookbookUpload := storedBody("ecosystem/chef/http/chef.go:publish", "2*cheffmt.MaxArchiveBytes", "The uploaded cookbook is stored as an artifact.")
	gemUpload := storedBody("ecosystem/gems/http/gems.go:push", "gemfmt.MaxGemBytes", "The request contains the gem to publish.")
	cranUpload := storedBody("ecosystem/cran/http/cran_upload.go:uploadCran", "cranUploadLimit", "CRAN spools the uploaded package archive before publishing it.")
	luaUpload := storedBody(
		"adapters/http/pkgroute/form.go:readForm",
		"pkgroute.maxFormFields (non-file fields)",
		"LuaRocks stores the multipart file and optional signature in blob storage.",
	)
	return map[string]bodyRoute{
		"POST /artifactory/api/system/configuration": unsupportedMethod,
		// Hand-written so that the archive stays outside the management limit;
		// until DST-05 serves it the stub reads nothing.
		"POST /lifecycle/api/v2/release_bundle/import":      unsupportedMethod,
		"DELETE /artifactory/api/composer/*":                packageWildcard(unsupportedMethod, "composer", nil),
		"PUT /artifactory/api/composer/*":                   packageWildcard(unsupportedMethod, "composer", nil),
		"PATCH /artifactory/api/composer/*":                 packageWildcard(unsupportedMethod, "composer", nil),
		"POST /artifactory/api/conan/{repoKey}/*":           conanBody(unsupportedMethod),
		"PATCH /artifactory/api/conan/{repoKey}/*":          conanBody(unsupportedMethod),
		"DELETE /artifactory/api/conan/{repoKey}/*":         conanBody(unreadRoute("test/server/artifacts/conan", "TestAccConanSearchAndPackageDeletion")),
		"PUT /artifactory/api/conan/{repoKey}/*":            conanBody(conanUpload),
		"PUT /artifactory/api/npm/{repoKey}/*":              npmBody(npmPublish),
		"PUT /artifactory/api/npm/{repoKey}/-/package/*":    npmBody(npmTag),
		"DELETE /artifactory/api/npm/{repoKey}/*":           npmBody(npmDelete),
		"DELETE /artifactory/api/npm/{repoKey}/-/package/*": npmBody(npmDelete),
		"PUT /artifactory/api/pypi/{repoKey}/*":             packageWildcard(deployBody(), "pypi", nil),
		"PUT /artifactory/api/go/{repoKey}/*": packageWildcard(goUpload, "golang", map[string]bodyRouteEvidence{
			"publish":   goUpload.bodyRouteEvidence,
			"storeInfo": boundedBody("goformat.MaxInfo", "test/server/artifacts", "TestAccPackageMetadataRequestReadBounds").bodyRouteEvidence,
		}),

		"POST /artifactory/api/terraform/remote/v2/workspaces/{id}/state-versions":                     boundedBody("bodyLimit", backend, "TestAccBodyLimitsAndDisconnect"),
		"PUT /artifactory/api/terraform/remote/v2/state-versions/{id}/content":                         boundedBody("rawStateLimit", backend, "TestAccRawStateUploadLimit"),
		"POST /artifactory/api/huggingfaceml/{repoKey}/api/models/{owner}/{name}/commit/{revision}":    boundedBody("maxCommitBody", hub, "TestAccHubInstructionBodyBounds"),
		"POST /artifactory/api/huggingfaceml/{repoKey}/api/datasets/{owner}/{name}/commit/{revision}":  boundedBody("maxCommitBody", hub, "TestAccHubInstructionBodyBounds"),
		"POST /artifactory/api/huggingfaceml/{repoKey}/xet/{kind}/{owner}/{name}/{revision}/v1/shards": boundedBody("xet.MaxShard", hub, "TestAccHubInstructionBodyBounds"),
		"POST /artifactory/api/huggingfaceml/{repoKey}/xet/{kind}/{owner}/{name}/{revision}/v2/shards": boundedBody("xet.MaxShard", hub, "TestAccHubInstructionBodyBounds"),

		"POST /artifactory/api/copy/{srcRepoKey}/*":                 itemMutation,
		"POST /artifactory/api/move/{srcRepoKey}/*":                 itemMutation,
		"POST /artifactory/api/trash/restore/*":                     itemMutation,
		"DELETE /artifactory/api/trash/clean/*":                     itemMutation,
		"POST /artifactory/api/zap/*":                               unreadRoute("test/server/artifacts", "TestAccCacheMaintenancePermissionsAndAliases"),
		"DELETE " + item + "*":                                      itemMutation,
		"PUT " + item + "*":                                         deployBody(),
		"PUT " + item + "{filePath}":                                deployBody(),
		"POST /artifactory/api/maven/calculateMetadata/{repoKey}/*": packageWildcard(mavenCalculation, "maven", nil),
		"POST /artifactory/api/maven/generatePom/{repoKey}/*":       packageWildcard(pomGeneration, "maven", nil),

		"POST /artifactory/api/composer/*": packageWildcard(
			unreadRoute("test/server/artifacts", "TestAccComposerReindexIgnoresRequestBody"),
			"composer",
			nil,
		),
		"DELETE /artifactory/api/npm/{repoKey}/-/user/token/{token}": unreadRoute(
			"test/server/artifacts/npm",
			"TestAccNPMLogoutTokenNotLogged",
		),
		"POST /artifactory/api/maven/calculateMetadata/{repoKey}/{folderPath}": mavenCalculation,
		"POST /artifactory/api/maven/generatePom/{repoKey}/{jarFilePath}":      pomGeneration,
		"POST /artifactory/api/oauth2/token":                                   loginForm,
		"POST /ui/native-login":                                                loginForm,
		"POST /ui/api/v1/auth/saml/loginResponse/{name}": boundedBody(
			"saml.MaxResponse",
			"internal/access/adapters/saml",
			"TestUnitSAMLLoginAdapterRefusals",
		),
		"POST /artifactory/ui/saml/loginResponse": boundedBody(
			"saml.MaxResponse",
			"internal/access/adapters/saml",
			"TestUnitSAMLLoginLegacyACS",
		),
		"POST /ui/native-login/oauth/{provider}/backchannel-logout": boundedBody(
			"maxLogoutBody",
			"internal/access/adapters/oidcidp",
			"TestUnitOAuthLoginBackchannelLogout",
		),
		"POST /ui/mfa": loginForm,
		"POST /artifactory/api/npm/{repoKey}/-/v1/login": boundedBody(
			"npmLoginBodyLimit",
			"internal/access/adapters/http/login",
			"TestUnitNativeLoginBodyLimits",
		),
		"PUT /artifactory/api/machinelearning/{repoKey}/model/entity-manifest/{namespace}/{name}/{version}/{transaction}": modelCommit,
		"PUT /artifactory/api/machinelearning/{repoKey}/model/entity-manifest/{name}/{version}/{transaction}":             modelCommit,
		"POST /artifactory/api/bower/{repoKey}/packages": boundedBody(
			"maxRegistrationBody",
			"test/server/artifacts",
			"TestAccPackageMetadataRequestReadBounds",
		),
		"DELETE /artifactory/api/gems/{repoKey}/api/v1/gems/yank": gemYank,
		"DELETE /artifactory/api/gems/{repoKey}/api/v1/yank":      gemYank,
		"POST /artifactory/api/huggingfaceml/{repoKey}/api/artifactweave/migrations/legacy-layout": boundedBody(
			"maxMigrationBody",
			"test/server/artifacts",
			"TestAccPackageMetadataRequestReadBounds",
		),
		"POST /artifactory/api/huggingfaceml/{repoKey}/api/repos/create":                                   hubMetadata,
		"POST /artifactory/api/huggingfaceml/{repoKey}/api/models/{owner}/{name}/preupload/{revision}":     hubMetadata,
		"POST /artifactory/api/huggingfaceml/{repoKey}/api/datasets/{owner}/{name}/preupload/{revision}":   hubMetadata,
		"POST /artifactory/api/huggingfaceml/{repoKey}/api/models/{owner}/{name}/branch/{revision}":        hubMetadata,
		"POST /artifactory/api/huggingfaceml/{repoKey}/api/datasets/{owner}/{name}/branch/{revision}":      hubMetadata,
		"POST /artifactory/api/huggingfaceml/{repoKey}/{owner}/{name}.git/info/lfs/objects/batch":          hubMetadata,
		"POST /artifactory/api/huggingfaceml/{repoKey}/datasets/{owner}/{name}.git/info/lfs/objects/batch": hubMetadata,
		"POST /artifactory/api/huggingfaceml/{repoKey}/xet/{kind}/{owner}/{name}/{revision}/v1/xorbs/default/{hash}": storedBody(
			"ecosystem/huggingface/http/xet_upload.go:xetUploadXorb",
			"xet.MaxEncodedXorb",
			"The Xet upload stores the verified encoded Xorb as a blob.",
		),
		"PUT /artifactory/api/nuget/v3/{repoKey}/symbols":  nugetUpload,
		"PUT /artifactory/api/nuget/v3/{repoKey}/symbols/": nugetUpload,
		"PUT /artifactory/api/nuget/{repoKey}/":            nugetUpload,
		"POST /artifactory/api/pypi/{repoKey}/":            pypiUpload,
		"PUT /artifactory/api/nuget/{repoKey}/*":           packageWildcard(nugetUpload, "nuget", nil),
		"POST /artifactory/api/pypi/{repoKey}/*":           packageWildcard(pypiUpload, "pypi", nil),
		"POST /artifactory/api/nuget/{repoKey}/*": packageWildcard(
			nugetMutation,
			"nuget",
			nil,
		),
		"DELETE /artifactory/api/nuget/{repoKey}/*": packageWildcard(
			nugetMutation,
			"nuget",
			nil,
		),
		"PUT /artifactory/api/nix/{repoKey}/*": packageWildcard(
			nixUpload,
			"nix",
			map[string]bodyRouteEvidence{"put": nixUpload.bodyRouteEvidence},
		),
		"DELETE /artifactory/api/nix/{repoKey}/*": packageWildcard(
			unreadRoute("test/server/artifacts/nix", "TestAccNixDeleteIgnoresRequestBody"),
			"nix",
			map[string]bodyRouteEvidence{"put": nixUpload.bodyRouteEvidence},
		),
		"PUT /artifactory/api/swift/{repoKey}/*": packageWildcard(
			swiftUpload,
			"swift",
			map[string]bodyRouteEvidence{"uploadRelease": swiftUpload.bodyRouteEvidence},
		),

		"POST /artifactory/api/copy/{srcRepoKey}/{srcFilePath}":                                                itemMutation,
		"POST /artifactory/api/move/{srcRepoKey}/{srcFilePath}":                                                itemMutation,
		"POST /artifactory/api/zap/{repoPath}":                                                                 itemMutation,
		"DELETE " + item + "{filePath}":                                                                        itemMutation,
		"POST /artifactory/api/machinelearning/{repoKey}/model/{namespace}/{name}/start-transaction/{version}": packageOperation,
		"POST /artifactory/api/machinelearning/{repoKey}/model/{namespace}/{name}/start-transaction":           packageOperation,
		"POST /artifactory/api/machinelearning/{repoKey}/model/{name}/start-transaction/{version}":             packageOperation,
		"POST /artifactory/api/machinelearning/{repoKey}/model/{name}/start-transaction":                       packageOperation,
		"POST /artifactory/api/chef/{repoKey}/reindex":                                                         packageOperation,
		"POST /artifactory/api/nix/{repoKey}/reindex":                                                          packageOperation,
		"POST /artifactory/api/puppet/{repoKey}/reindex":                                                       packageOperation,
		"POST /artifactory/api/helm/{repoKey}/{pathForPartialReindex}/reindex":                                 packageOperation,
		"DELETE /artifactory/api/chef/{repoKey}/api/v1/cookbooks/{name}/versions/{version}":                    cookbookDeletion,
		"DELETE /artifactory/api/chef/{repoKey}/api/v1/cookbooks/{name}/{version}":                             cookbookDeletion,
		"DELETE /artifactory/api/chef/{repoKey}/api/v1/cookbooks/{name}":                                       cookbookDeletion,
		"POST /artifactory/api/terraform/remote/v2/workspaces/{id}/actions/lock":                               workspaceAction,
		"POST /artifactory/api/terraform/remote/v2/workspaces/{id}/actions/unlock":                             workspaceAction,
		"POST /artifactory/api/terraform/remote/v2/workspaces/{id}/actions/force-unlock":                       workspaceAction,
		"DELETE /artifactory/api/terraform/remote/v2/workspaces/{id}":                                          workspaceAction,
		"DELETE /artifactory/api/terraform/remote/v2/organizations/{repo}/workspaces/{name}":                   workspaceAction,
		"DELETE /artifactory/api/cargo/{repoKey}/api/v1/crates/{name}/{version}/yank":                          cargoYank,
		"PUT /artifactory/api/cargo/{repoKey}/api/v1/crates/{name}/{version}/unyank":                           cargoYank,
		"POST /artifactory/api/retention/search":                                                               aqlQuery,
		"POST /artifactory/api/search/aql":                                                                     aqlQuery,
		"POST /artifactory/api/terraform/remote/v2/organizations/{repo}/workspaces": boundedBody(
			"bodyLimit",
			"internal/artifacts/ecosystem/terraformbackend/http",
			"TestAccBodyLimitsAndDisconnect",
		),
		"POST /artifactory/api/lfs/{repoKey}/locks":             lfsLock,
		"POST /artifactory/api/lfs/{repoKey}/locks/verify":      lfsLock,
		"POST /artifactory/api/lfs/{repoKey}/locks/{id}/unlock": lfsLock,
		"POST /artifactory/api/lfs/{repoKey}/objects/batch": boundedBody(
			"maxBatchBytes",
			"internal/artifacts/ecosystem/gitlfs/http",
			"TestAccLFSBatchRequestBound",
		),
		"PUT /artifactory/api/npm/{repoKey}/-/user/org.couchdb.user:{user}": boundedBody(
			"loginBodyMax",
			"internal/artifacts/ecosystem/npm/http",
			"TestAccLoginNames",
		),
		"POST /artifactory/api/ansible/{repoKey}/api/v3/artifacts/collections":  ansibleUpload,
		"POST /artifactory/api/ansible/{repoKey}/api/v3/artifacts/collections/": ansibleUpload,
		"POST /artifactory/api/chef/{repoKey}/api/v1/cookbooks":                 cookbookUpload,
		"POST /artifactory/api/chef/{repoKey}/api/v1/cookbooks/{name}":          cookbookUpload,
		"POST /artifactory/api/gems/{repoKey}/api/v1/gems":                      gemUpload,
		"POST /artifactory/api/gems/{repoKey}/api/v1/gems/":                     gemUpload,
		"POST /artifactory/api/cran/{repoKey}/binaries":                         cranUpload,
		"POST /artifactory/api/cran/{repoKey}/sources":                          cranUpload,
		"POST /artifactory/api/pub/{repoKey}/api/packages/versions/new": storedBody("ecosystem/pub/http/publish.go:publishUpload",
			"maxMultipartBytes",
			"The multipart file contains the Dart package archive.",
		),
		"POST /artifactory/api/skills/{repoKey}/api/v1/skills": storedBody("ecosystem/skills/http/skills.go:readPublish",
			"skillsfmt.MaxArchiveBytes+maxPayloadBytes+(1<<20)",
			"The multipart upload contains a skill archive.",
		),
		"PUT /artifactory/api/agentpackages/{repoKey}/v1/packages/{owner}/{name}/versions/{version}": storedBody("ecosystem/agentpackages/http/agentpackages.go:publish",
			"apmfmt.MaxArchiveBytes",
			"This request publishes the agent package archive.",
		),
		"PUT /artifactory/api/lfs/{repoKey}/objects/{oid}": storedBody("ecosystem/gitlfs/http/protocol.go:upload",
			"maxObjectBytes and the declared object size",
			"The body supplies the Git LFS object content.",
		),
		"PUT /artifactory/api/huggingfaceml/{repoKey}/lfs/upload/{oid}": storedBody("ecosystem/huggingface/http/upload.go:lfsUpload",
			"size from the signed upload request",
			"The body supplies the Git LFS object content.",
		),
		"PUT /artifactory/api/cargo/{repoKey}/api/v1/crates/new": storedBody("ecosystem/cargo/http/cargo.go:publish",
			"cargo.MaxCrate+maxPublishMetadata+16",
			"The publish request contains the crate archive and its metadata.",
		),
		"POST /artifactory/api/luarocks/{repoKey}/api/1/{key}/upload":                  luaUpload,
		"POST /artifactory/api/luarocks/{repoKey}/api/1/{key}/upload_rock/{versionID}": luaUpload,
		"PUT /artifactory/api/system/configuration/baseUrl": boundedBody(
			"configurationhttp.urlBaseBodyLimit",
			"internal/configuration/adapters/http",
			"TestAccPutBaseURL",
		),
		"POST /artifactory/api/aieditorextensions/{repoKey}/_apis/public/gallery/extensionquery": boundedBody(
			"maxQueryBody",
			"internal/artifacts/ecosystem/aieditorextensions/http",
			"TestUnitGalleryQueryGrammarAndCacheSeparation",
		),
		"PUT /artifactory/api/storage/{repoKey}":                                storagePropertiesBody,
		"PUT /artifactory/api/storage/{repoKey}/{itemPath}":                     storagePropertiesBody,
		"PUT /artifactory/api/storage/{repoKey}/*":                              storagePropertiesBody,
		"DELETE /artifactory/api/storage/{repoKey}":                             storagePropertiesBody,
		"DELETE /artifactory/api/storage/{repoKey}/{itemPath}":                  storagePropertiesBody,
		"DELETE /artifactory/api/storage/{repoKey}/*":                           storagePropertiesBody,
		"DELETE /artifactweave/peer/v1/pair":                                    peerRequestBody,
		"POST /artifactweave/peer/v1/pair":                                      peerRequestBody,
		"POST /artifactweave/peer/v1/repositories/{repoKey}/cleanup-exclusions": peerRequestBody,
		"POST /artifactweave/peer/v1/repositories/{repoKey}/downloads":          peerRequestBody,
		"POST /artifactweave/peer/v1/streams/{stream}/events":                   peerRequestBody,
		"POST /artifactweave/peer/v1/streams/{stream}/resync":                   peerRequestBody,
		"PUT /artifactweave/peer/v1/repositories/{repoKey}":                     peerRequestBody,
		"PUT /artifactweave/peer/v1/token-keys":                                 peerRequestBody,
		"PUT /artifactweave/peer/v1/trusted-keys":                               peerRequestBody,
		"POST /artifactory/api/system/usage": {
			bodyRouteEvidence: bodyRouteEvidence{class: "own", bound: "configurationhttp.SinkBodyLimit", testPackage: "internal/app", testName: "TestAccTelemetrySinkBodyLimit"},
		},
		"POST /jfconnect/api/v1/backoffice/metrics/log": {
			bodyRouteEvidence: bodyRouteEvidence{class: "own", bound: "configurationhttp.SinkBodyLimit", testPackage: "internal/app", testName: "TestAccTelemetrySinkBodyLimit"},
		},
		"PUT /artifactory/api/v1/uploads/part": {
			bodyRouteEvidence: bodyRouteEvidence{
				class:  "streaming",
				reader: "adapters/http/multipart.go:putMultipartPart",
				bound:  "multipart.MaxPartSize",
				reason: "The handler streams an artifact part into the multipart upload.",
			},
		},
	}
}

const probeBodyLimit = 1024

var bodyPathParameter = regexp.MustCompile(`\{[^}]+\}|\*`)

type bodyGuardRouter struct {
	chi.Router
	// Production recovers handler panics and logs them before returning 500.
	log *bytes.Buffer
}

func TestAccEveryBodyRouteIsBounded(t *testing.T) {
	var routers []bodyGuardRouter
	for _, cfg := range []RouterConfig{{}, nativeRouteInventoryConfig()} {
		cfg.ManagementBodyLimit = probeBodyLimit
		log := new(bytes.Buffer)
		cfg.Logger = slog.New(slog.NewJSONHandler(log, nil))
		routers = append(routers, bodyGuardRouter{NewRouter(cfg).(chi.Router), log})
	}
	problems, counts := checkBodyRoutes(t, routers, bodyRoutes)
	checkContentReaderOptOuts(t, bodyRoutes)
	for _, problem := range problems {
		t.Error(problem)
	}
	t.Logf("management=%d own=%d none=%d streaming=%d", counts["management"], counts["own"], counts["none"], counts["streaming"])
}

// Check explicit content readers against actual calls, including ordinary
// (non-wildcard) routes and management handlers with no table row.
func checkContentReaderOptOuts(t *testing.T, routes map[string]bodyRoute) {
	t.Helper()
	// The exported package deploy helper has no production caller today.
	// TestAccDeployExemptsStoredContent checks the Kit fixture's mounted PUT.
	want := map[string]bool{"adapters/http/pkgroute/pkgroute.go:Deploy": true}
	record := func(e bodyRouteEvidence) {
		if e.class == "streaming" {
			want[e.reader] = true
		}
	}
	for _, row := range routes {
		record(row.bodyRouteEvidence)
		for _, reader := range row.readers {
			record(reader)
		}
	}
	files := map[string]bool{}
	for reader := range want {
		path, _, _ := strings.Cut(reader, ":")
		files["artifacts/"+path] = true
	}
	root := filepath.Join(repopath.Root(t), "internal")
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") || strings.HasSuffix(path, ".gen.go") {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		// Parse all listed files even if someone removed their last opt-out.
		if !files[rel] && !bytes.Contains(data, []byte("ContentBody")) {
			return nil
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, data, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			key := strings.TrimPrefix(rel, "artifacts/") + ":" + fn.Name.Name
			if problem := contentReaderProblem(fn, want[key]); problem != "" {
				t.Errorf("%s: %s", key, problem)
			}
			delete(want, key)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for key := range want {
		t.Errorf("missing content reader %q", key)
	}
}

func contentReaderProblem(fn *ast.FuncDecl, streaming bool) string {
	calls := 0
	ast.Inspect(fn.Body, func(node ast.Node) bool {
		if call, ok := node.(*ast.CallExpr); ok {
			if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "ContentBody" {
				calls++
			}
		}
		return true
	})
	if streaming && (calls != 1 || !readsRequestBody(fn)) {
		return "streaming reader requires one ContentBody call"
	}
	if !streaming && calls != 0 {
		return "unexpected ContentBody call on a bounded reader"
	}
	return ""
}

func checkBodyRoutes(t *testing.T, routers []bodyGuardRouter, table map[string]bodyRoute) ([]string, map[string]int) {
	t.Helper()
	var problems []string
	seen := map[string]bool{}
	classes := map[string]map[string]bool{}
	packages := bodyPackageCache{}
	for _, router := range routers {
		for key, handler := range servedRoutes(t, router) {
			method, pattern, _ := strings.Cut(key, " ")
			if !slices.Contains([]string{"POST", "PUT", "PATCH", "DELETE"}, method) {
				continue
			}
			seen[key] = true
			path := bodyPathParameter.ReplaceAllString(pattern, "example")
			// A literal route can shadow a parameter or wildcard in the concrete URL.
			// A response is evidence only for the route that actually ran.
			matched := router.Find(chi.NewRouteContext(), method, path)
			if matched != pattern && strings.HasSuffix(pattern, "/*") {
				path += "/example"
				matched = router.Find(chi.NewRouteContext(), method, path)
			}
			if matched != pattern {
				problems = append(problems, fmt.Sprintf("%s: probe %s matches %s", key, path, matched))
				continue
			}
			covered, status, err := probeBodyRoute(t, router, method, path)
			if err != nil {
				problems = append(problems, key+": "+err.Error())
				continue
			}
			row, listed := table[key]
			class := row.class
			if covered {
				class = "management"
				if listed {
					problems = append(problems, key+": "+row.class+" row under management cap")
				}
			} else if !listed {
				problems = append(problems, key+": unclassified")
			} else {
				if row.class == "streaming" && status == http.StatusRequestEntityTooLarge {
					problems = append(problems, key+": streaming route answered 413")
				}
				if strings.HasSuffix(pattern, "/*") && row.readerPackage == "" && nativeBodyWildcard(handler) {
					problems = append(problems, key+": native wildcard missing reader package")
				}
				for _, err := range validateBodyRoute(t, packages, row) {
					problems = append(problems, key+": "+err)
				}
			}
			if classes[class] == nil {
				classes[class] = map[string]bool{}
			}
			classes[class][key] = true
		}
	}
	for key := range table {
		if !seen[key] {
			problems = append(problems, key+": stale row")
		}
	}
	counts := map[string]int{}
	for class, keys := range classes {
		counts[class] = len(keys)
	}
	slices.Sort(problems)
	return slices.Compact(problems), counts
}

// A native wildcard can hide multiple operations behind one chi endpoint.
// Ordinary item and storage wildcard paths dispatch to visible route handlers.
func nativeBodyWildcard(h http.Handler) bool {
	v := reflect.ValueOf(h)
	if v.Kind() != reflect.Func {
		return false
	}
	name := runtime.FuncForPC(v.Pointer()).Name()
	return strings.Contains(name, "/artifacts/ecosystem/") || strings.Contains(name, "/artifacts/adapters/http/pkgroute.")
}

func probeBodyRoute(t *testing.T, router bodyGuardRouter, method, path string) (covered bool, status int, err error) {
	t.Helper()
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("handler panic: %v", p)
		}
	}()
	body := &endlessBody{t: t, budget: probeBodyLimit + 1}
	req := httptest.NewRequest(method, path, io.LimitReader(body, probeBodyLimit+1))
	req.ContentLength = probeBodyLimit + 1
	req.Header.Set("Content-Type", "application/json")
	if router.log != nil {
		router.log.Reset()
	}
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	if router.log != nil && bytes.Contains(router.log.Bytes(), []byte(`"msg":"panic"`)) {
		return false, w.Code, fmt.Errorf("handler panic in router log")
	}
	expected := httptest.NewRecorder()
	apierror.Write(expected, errorProfileFor(path), middleware.BodyTooLarge(probeBodyLimit))
	return w.Code == http.StatusRequestEntityTooLarge && body.read == 0 && bytes.Equal(expected.Body.Bytes(), w.Body.Bytes()), w.Code, nil
}

type bodyPackage struct {
	tests   map[string]bool
	readers map[string]bool
	err     error
}
type bodyPackageCache map[string]bodyPackage

func (cache bodyPackageCache) get(t *testing.T, pkg string) bodyPackage {
	t.Helper()
	if p, ok := cache[pkg]; ok {
		return p
	}
	p := bodyPackage{tests: map[string]bool{}, readers: map[string]bool{}}
	dir := filepath.Join(repopath.Root(t), filepath.FromSlash(pkg))
	files, err := os.ReadDir(dir)
	p.err = err
	for _, file := range files {
		name := file.Name()
		if file.IsDir() || !strings.HasSuffix(name, ".go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), filepath.Join(dir, name), nil, parser.SkipObjectResolution)
		if err != nil {
			p.err = err
			break
		}
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok {
				continue
			}
			if strings.HasSuffix(name, "_test.go") {
				if fn.Recv == nil && strings.HasPrefix(fn.Name.Name, "Test") {
					p.tests[fn.Name.Name] = true
				}
			} else if readsRequestBody(fn) {
				p.readers[fn.Name.Name] = true
			}
		}
	}
	cache[pkg] = p
	return p
}

func readsRequestBody(fn *ast.FuncDecl) bool {
	if fn.Body == nil {
		return false
	}
	params := map[string]bool{"r": true}
	for _, field := range fn.Type.Params.List {
		pointer, ok := field.Type.(*ast.StarExpr)
		if !ok {
			continue
		}
		sel, ok := pointer.X.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "Request" {
			continue
		}
		for _, name := range field.Names {
			params[name.Name] = true
		}
	}
	read := false
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		if sel, ok := n.(*ast.SelectorExpr); ok {
			if name, ok := sel.X.(*ast.Ident); ok {
				read = read || sel.Sel.Name == "Body" && params[name.Name] || name.Name == "http" && sel.Sel.Name == "MaxBytesReader"
			}
		}
		return !read
	})
	return read
}

func validateBodyRoute(t *testing.T, packages bodyPackageCache, row bodyRoute) []string {
	t.Helper()
	var problems []string
	check := func(label string, e bodyRouteEvidence) {
		switch e.class {
		case "own", "none":
			if e.class == "own" && e.bound == "" {
				problems = append(problems, label+"missing bound")
			}
			if e.class == "none" && !strings.HasPrefix(e.testPackage, "test/server/") {
				problems = append(problems, label+"none requires a test/server package")
			}
			if e.testName == "" || e.testPackage == "" || !packages.get(t, e.testPackage).tests[e.testName] {
				problems = append(problems, label+e.class+" missing test "+e.testPackage+" "+e.testName)
			}
		case "streaming":
			if e.reader == "" {
				problems = append(problems, label+"missing content reader")
			}
			if strings.TrimSpace(e.reason) == "" {
				problems = append(problems, label+"missing streaming reason")
			}
		default:
			problems = append(problems, label+"unclassified")
		}
	}
	check("", row.bodyRouteEvidence)
	for name, branch := range row.branches {
		check(name+": ", branch)
	}
	if row.readerPackage == "" {
		if len(row.readers) != 0 {
			problems = append(problems, "missing reader package")
		}
		return problems
	}
	p := packages.get(t, row.readerPackage)
	if p.err != nil {
		return append(problems, p.err.Error())
	}
	for name := range p.readers {
		if _, ok := row.readers[name]; !ok {
			problems = append(problems, "unlisted wildcard reader "+name)
		}
	}
	for name, e := range row.readers {
		if !p.readers[name] {
			problems = append(problems, "stale wildcard reader "+name)
		}
		check(name+": ", e)
	}
	return problems
}

type recordingDeadlineWriter struct {
	*httptest.ResponseRecorder
	calls []time.Time
}

func (w *recordingDeadlineWriter) SetReadDeadline(d time.Time) error {
	w.calls = append(w.calls, d)
	return nil
}

func TestUnitBodyRouteGuardFixtures(t *testing.T) {
	for _, tc := range []struct {
		name, call, want string
		streaming        bool
	}{
		{"streaming_without_optout", "", "requires one ContentBody call", true},
		{"own_with_optout", "middleware.ContentBody(r);", "unexpected ContentBody", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := "package fixture\nfunc read(r *http.Request){" + tc.call + "_ = r.Body}"
			f, err := parser.ParseFile(token.NewFileSet(), "fixture.go", src, parser.SkipObjectResolution)
			if err != nil {
				t.Fatal(err)
			}
			if got := contentReaderProblem(f.Decls[0].(*ast.FuncDecl), tc.streaming); !strings.Contains(got, tc.want) {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
	t.Run("optout_after_wrap", func(t *testing.T) {
		w := &recordingDeadlineWriter{ResponseRecorder: httptest.NewRecorder()}
		h := middleware.BodyDeadline(shortBodyTimeout)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.Body = http.MaxBytesReader(w, r.Body, 8)
			middleware.ContentBody(r)
			data, err := io.ReadAll(r.Body)
			var tooLarge *http.MaxBytesError
			if string(data) != "12345678" || !errors.As(err, &tooLarge) {
				t.Fatalf("size limit: %q, %v", data, err)
			}
		}))
		h.ServeHTTP(w, httptest.NewRequest("PUT", "/", strings.NewReader("123456789")))
		if len(w.calls) != 0 {
			t.Fatalf("unexpected read deadlines: %v", w.calls)
		}
	})
	const key = "POST /example"
	own := bodyRouteEvidence{class: "own", bound: "configurationhttp.SinkBodyLimit", testPackage: "internal/app", testName: "TestAccTelemetrySinkBodyLimit"}
	for _, tc := range []struct {
		name, pattern, want string
		capped              bool
		table               map[string]bodyRoute
	}{
		{"unclassified", "/example", "unclassified", false, nil},
		{"stale_row", "", "stale row", false, map[string]bodyRoute{key: {bodyRouteEvidence: own}}},
		{"own_without_test", "/example", "own missing test", false, map[string]bodyRoute{key: {bodyRouteEvidence: bodyRouteEvidence{class: "own", bound: "size", testPackage: "internal/app", testName: "TestMissingGuardFixture"}}}},
		{"none_without_test", "/example", "none missing test", false, map[string]bodyRoute{key: {bodyRouteEvidence: bodyRouteEvidence{class: "none", testPackage: "test/server/access", testName: "TestMissingGuardFixture"}}}},
		{"streaming_under_cap", "/example", "streaming row under management cap", true, map[string]bodyRoute{key: {bodyRouteEvidence: bodyRouteEvidence{class: "streaming", reason: "Fixture streams content."}}}},
		{"wildcard_reader_unlisted", "/example/*", "unlisted wildcard reader readManifest", false, map[string]bodyRoute{"POST /example/*": {bodyRouteEvidence: own, readerPackage: "internal/artifacts/ecosystem/docker/http"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := chi.NewRouter()
			if tc.capped {
				r.Use(middleware.BodyLimit(probeBodyLimit))
			}
			if tc.pattern != "" {
				r.Post(tc.pattern, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
			}
			problems, _ := checkBodyRoutes(t, []bodyGuardRouter{{Router: r}}, tc.table)
			if !slices.ContainsFunc(problems, func(s string) bool { return strings.Contains(s, tc.want) }) {
				t.Errorf("want %q, got %v", tc.want, problems)
			}
		})
	}
}
