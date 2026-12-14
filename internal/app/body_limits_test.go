package app

import (
	"bytes"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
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

	"github.com/go-chi/chi/v5"

	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/middleware"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/repopath"
)

func TestAccManagementBodyLimitIsConfigured(t *testing.T) {
	h := NewRouter(RouterConfig{ManagementBodyLimit: 2048})
	for _, tc := range []struct{ name, method, path string }{
		{"generated", http.MethodPut, "/artifactory/api/repositories/example"},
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
	testPackage, testName string
}

type bodyRoute struct {
	bodyRouteEvidence
	// Dispatchers beneath an opaque wildcard mount can have separate body policies.
	readerPackage string
	readers       map[string]bodyRouteEvidence
}

var (
	storagePropertiesBody = bodyRoute{bodyRouteEvidence: bodyRouteEvidence{class: "none", testPackage: "test/server/artifacts", testName: "TestAccStoragePropertiesIgnoreRequestBody"}}
	peerRequestBody       = bodyRoute{bodyRouteEvidence: bodyRouteEvidence{class: "own", bound: "peeradapter.Server.MaxRequestBody", testPackage: "internal/federation/adapters/peer", testName: "TestUnitMiddlewareRefusals"}}
)

func storedBody(bound, reason string) bodyRoute {
	return bodyRoute{bodyRouteEvidence: bodyRouteEvidence{class: "streaming", bound: bound, reason: reason}}
}

func boundedBody(bound, pkg, test string) bodyRoute {
	return bodyRoute{bodyRouteEvidence: bodyRouteEvidence{class: "own", bound: bound, testPackage: pkg, testName: test}}
}

func unreadRoute(pkg, test string) bodyRoute {
	return bodyRoute{bodyRouteEvidence: bodyRouteEvidence{class: "none", testPackage: pkg, testName: test}}
}

var (
	nixUpload   = storedBody("nixfmt.MaxArchiveBytes or nixfmt.MaxMetadataBytes", "The Nix cache stores the uploaded archive or cache metadata under its repository path.")
	swiftUpload = storedBody("swiftfmt.MaxArchiveBytes+maxPublishMetadata+(1<<20)", "Swift stores the release archive from the multipart request.")
	nugetUpload = storedBody("pkgroute.maxFormFields (non-file fields)", "NuGet stores the package file from the multipart request.")
	pypiUpload  = storedBody("pkgroute.maxFormFields (non-file fields)", "PyPI stores the distribution file from the multipart request.")
)

func packageWildcard(row bodyRoute, pkg string, readers map[string]bodyRouteEvidence) bodyRoute {
	row.readerPackage = "internal/artifacts/ecosystem/" + pkg + "/http"
	row.readers = readers
	return row
}

var bodyRoutes = map[string]bodyRoute{
	"POST /artifactory/api/composer/*":                                                                                packageWildcard(unreadRoute("test/server/artifacts", "TestAccComposerReindexIgnoresRequestBody"), "composer", nil),
	"DELETE /artifactory/api/npm/{repoKey}/-/user/token/{token}":                                                      unreadRoute("test/server/artifacts/npm", "TestAccNPMLogoutTokenNotLogged"),
	"POST /artifactory/api/maven/calculateMetadata/{repoKey}/{folderPath}":                                            unreadRoute("test/server/artifacts/maven", "TestAccCalculateMetadataOverHTTP"),
	"POST /artifactory/api/maven/generatePom/{repoKey}/{jarFilePath}":                                                 unreadRoute("test/server/artifacts/maven", "TestAccGeneratePomOverHTTP"),
	"POST /artifactory/api/oauth2/token":                                                                              boundedBody("loginFormBodyLimit", "internal/access/adapters/http/login", "TestUnitNativeLoginBodyLimits"),
	"POST /ui/native-login":                                                                                           boundedBody("loginFormBodyLimit", "internal/access/adapters/http/login", "TestUnitNativeLoginBodyLimits"),
	"POST /artifactory/api/npm/{repoKey}/-/v1/login":                                                                  boundedBody("npmLoginBodyLimit", "internal/access/adapters/http/login", "TestUnitNativeLoginBodyLimits"),
	"PUT /artifactory/api/machinelearning/{repoKey}/model/entity-manifest/{namespace}/{name}/{version}/{transaction}": boundedBody("maxCommitBody", "internal/artifacts/ecosystem/machinelearning/http", "TestUnitModelCommitBodyLimit"),
	"PUT /artifactory/api/machinelearning/{repoKey}/model/entity-manifest/{name}/{version}/{transaction}":             boundedBody("maxCommitBody", "internal/artifacts/ecosystem/machinelearning/http", "TestUnitModelCommitBodyLimit"),
	"POST /artifactory/api/bower/{repoKey}/packages":                                                                  boundedBody("maxRegistrationBody", "test/server/artifacts", "TestAccPackageMetadataRequestReadBounds"),
	"DELETE /artifactory/api/gems/{repoKey}/api/v1/gems/yank":                                                         boundedBody("maxYankBody", "test/server/artifacts", "TestAccPackageMetadataRequestReadBounds"),
	"DELETE /artifactory/api/gems/{repoKey}/api/v1/yank":                                                              boundedBody("maxYankBody", "test/server/artifacts", "TestAccPackageMetadataRequestReadBounds"),
	"POST /artifactory/api/huggingfaceml/{repoKey}/api/artifactweave/migrations/legacy-layout":                        boundedBody("maxMigrationBody", "test/server/artifacts", "TestAccPackageMetadataRequestReadBounds"),
	"POST /artifactory/api/huggingfaceml/{repoKey}/api/repos/create":                                                  boundedBody("maxMetadataBody", "test/server/artifacts", "TestAccPackageMetadataRequestReadBounds"),
	"POST /artifactory/api/huggingfaceml/{repoKey}/api/models/{owner}/{name}/preupload/{revision}":                    boundedBody("maxMetadataBody", "test/server/artifacts", "TestAccPackageMetadataRequestReadBounds"),
	"POST /artifactory/api/huggingfaceml/{repoKey}/api/datasets/{owner}/{name}/preupload/{revision}":                  boundedBody("maxMetadataBody", "test/server/artifacts", "TestAccPackageMetadataRequestReadBounds"),
	"POST /artifactory/api/huggingfaceml/{repoKey}/api/models/{owner}/{name}/branch/{revision}":                       boundedBody("maxMetadataBody", "test/server/artifacts", "TestAccPackageMetadataRequestReadBounds"),
	"POST /artifactory/api/huggingfaceml/{repoKey}/api/datasets/{owner}/{name}/branch/{revision}":                     boundedBody("maxMetadataBody", "test/server/artifacts", "TestAccPackageMetadataRequestReadBounds"),
	"POST /artifactory/api/huggingfaceml/{repoKey}/{owner}/{name}.git/info/lfs/objects/batch":                         boundedBody("maxMetadataBody", "test/server/artifacts", "TestAccPackageMetadataRequestReadBounds"),
	"POST /artifactory/api/huggingfaceml/{repoKey}/datasets/{owner}/{name}.git/info/lfs/objects/batch":                boundedBody("maxMetadataBody", "test/server/artifacts", "TestAccPackageMetadataRequestReadBounds"),
	"POST /artifactory/api/huggingfaceml/{repoKey}/xet/{kind}/{owner}/{name}/{revision}/v1/xorbs/default/{hash}":      storedBody("xet.MaxEncodedXorb", "The Xet upload stores the verified encoded Xorb as a blob."),
	"PUT /artifactory/api/nuget/v3/{repoKey}/symbols":                                                                 nugetUpload,
	"PUT /artifactory/api/nuget/v3/{repoKey}/symbols/":                                                                nugetUpload,
	"PUT /artifactory/api/nuget/{repoKey}/":                                                                           nugetUpload,
	"POST /artifactory/api/pypi/{repoKey}/":                                                                           pypiUpload,
	"PUT /artifactory/api/nuget/{repoKey}/*":                                                                          packageWildcard(nugetUpload, "nuget", nil),
	"POST /artifactory/api/pypi/{repoKey}/*":                                                                          packageWildcard(pypiUpload, "pypi", nil),
	"POST /artifactory/api/nuget/{repoKey}/*":                                                                         packageWildcard(unreadRoute("test/server/artifacts/nuget", "TestAccNuGetClientWrites"), "nuget", nil),
	"DELETE /artifactory/api/nuget/{repoKey}/*":                                                                       packageWildcard(unreadRoute("test/server/artifacts/nuget", "TestAccNuGetClientWrites"), "nuget", nil),
	"PUT /artifactory/api/nix/{repoKey}/*":                                                                            packageWildcard(nixUpload, "nix", map[string]bodyRouteEvidence{"put": nixUpload.bodyRouteEvidence}),
	"DELETE /artifactory/api/nix/{repoKey}/*":                                                                         packageWildcard(unreadRoute("test/server/artifacts/nix", "TestAccNixDeleteIgnoresRequestBody"), "nix", map[string]bodyRouteEvidence{"put": nixUpload.bodyRouteEvidence}),
	"PUT /artifactory/api/swift/{repoKey}/*":                                                                          packageWildcard(swiftUpload, "swift", map[string]bodyRouteEvidence{"uploadRelease": swiftUpload.bodyRouteEvidence}),

	"POST /artifactory/api/copy/{srcRepoKey}/{srcFilePath}":                                                unreadRoute("test/server/artifacts", "TestAccItemMutationsIgnoreRequestBody"),
	"POST /artifactory/api/move/{srcRepoKey}/{srcFilePath}":                                                unreadRoute("test/server/artifacts", "TestAccItemMutationsIgnoreRequestBody"),
	"POST /artifactory/api/zap/{repoPath}":                                                                 unreadRoute("test/server/artifacts", "TestAccItemMutationsIgnoreRequestBody"),
	"DELETE /artifactory/{repoKey:(?:[^a/][^/]*|a(?:[^p/][^/]*)?|ap(?:[^i/][^/]*)?|api[^/]+)}/{filePath}":  unreadRoute("test/server/artifacts", "TestAccItemMutationsIgnoreRequestBody"),
	"POST /artifactory/api/machinelearning/{repoKey}/model/{namespace}/{name}/start-transaction/{version}": unreadRoute("test/server/artifacts", "TestAccPackageOperationsIgnoreRequestBody"),
	"POST /artifactory/api/machinelearning/{repoKey}/model/{namespace}/{name}/start-transaction":           unreadRoute("test/server/artifacts", "TestAccPackageOperationsIgnoreRequestBody"),
	"POST /artifactory/api/machinelearning/{repoKey}/model/{name}/start-transaction/{version}":             unreadRoute("test/server/artifacts", "TestAccPackageOperationsIgnoreRequestBody"),
	"POST /artifactory/api/machinelearning/{repoKey}/model/{name}/start-transaction":                       unreadRoute("test/server/artifacts", "TestAccPackageOperationsIgnoreRequestBody"),
	"POST /artifactory/api/chef/{repoKey}/reindex":                                                         unreadRoute("test/server/artifacts", "TestAccPackageOperationsIgnoreRequestBody"),
	"POST /artifactory/api/nix/{repoKey}/reindex":                                                          unreadRoute("test/server/artifacts", "TestAccPackageOperationsIgnoreRequestBody"),
	"POST /artifactory/api/puppet/{repoKey}/reindex":                                                       unreadRoute("test/server/artifacts", "TestAccPackageOperationsIgnoreRequestBody"),
	"POST /artifactory/api/helm/{repoKey}/{pathForPartialReindex}/reindex":                                 unreadRoute("test/server/artifacts", "TestAccPackageOperationsIgnoreRequestBody"),
	"DELETE /artifactory/api/chef/{repoKey}/api/v1/cookbooks/{name}/versions/{version}":                    unreadRoute("test/server/artifacts/chef", "TestAccCookbookDeletesIgnoreRequestBody"),
	"DELETE /artifactory/api/chef/{repoKey}/api/v1/cookbooks/{name}/{version}":                             unreadRoute("test/server/artifacts/chef", "TestAccCookbookDeletesIgnoreRequestBody"),
	"DELETE /artifactory/api/chef/{repoKey}/api/v1/cookbooks/{name}":                                       unreadRoute("test/server/artifacts/chef", "TestAccCookbookDeletesIgnoreRequestBody"),
	"POST /artifactory/api/terraform/remote/v2/workspaces/{id}/actions/lock":                               unreadRoute("test/server/artifacts/terraformbackend", "TestAccWorkspaceActionsIgnoreRequestBody"),
	"POST /artifactory/api/terraform/remote/v2/workspaces/{id}/actions/unlock":                             unreadRoute("test/server/artifacts/terraformbackend", "TestAccWorkspaceActionsIgnoreRequestBody"),
	"POST /artifactory/api/terraform/remote/v2/workspaces/{id}/actions/force-unlock":                       unreadRoute("test/server/artifacts/terraformbackend", "TestAccWorkspaceActionsIgnoreRequestBody"),
	"DELETE /artifactory/api/terraform/remote/v2/workspaces/{id}":                                          unreadRoute("test/server/artifacts/terraformbackend", "TestAccWorkspaceActionsIgnoreRequestBody"),
	"DELETE /artifactory/api/terraform/remote/v2/organizations/{repo}/workspaces/{name}":                   unreadRoute("test/server/artifacts/terraformbackend", "TestAccWorkspaceActionsIgnoreRequestBody"),
	"DELETE /artifactory/api/cargo/{repoKey}/api/v1/crates/{name}/{version}/yank":                          unreadRoute("test/server/artifacts", "TestAccCargoYankIgnoresRequestBody"),
	"PUT /artifactory/api/cargo/{repoKey}/api/v1/crates/{name}/{version}/unyank":                           unreadRoute("test/server/artifacts", "TestAccCargoYankIgnoresRequestBody"),
	"POST /artifactory/api/retention/search":                                                               boundedBody("aqlBodyLimit", "test/server/artifacts", "TestAccAQLRequestReadBound"),
	"POST /artifactory/api/search/aql":                                                                     boundedBody("aqlBodyLimit", "test/server/artifacts", "TestAccAQLRequestReadBound"),
	"POST /artifactory/api/terraform/remote/v2/organizations/{repo}/workspaces":                            boundedBody("bodyLimit", "internal/artifacts/ecosystem/terraformbackend/http", "TestAccBodyLimitsAndDisconnect"),
	"POST /artifactory/api/lfs/{repoKey}/locks":                                                            boundedBody("maxLockRequest", "internal/artifacts/ecosystem/gitlfs/http", "TestAccLFSLockRequestBound"),
	"POST /artifactory/api/lfs/{repoKey}/locks/verify":                                                     boundedBody("maxLockRequest", "internal/artifacts/ecosystem/gitlfs/http", "TestAccLFSLockRequestBound"),
	"POST /artifactory/api/lfs/{repoKey}/locks/{id}/unlock":                                                boundedBody("maxLockRequest", "internal/artifacts/ecosystem/gitlfs/http", "TestAccLFSLockRequestBound"),
	"POST /artifactory/api/lfs/{repoKey}/objects/batch":                                                    boundedBody("maxBatchBytes", "internal/artifacts/ecosystem/gitlfs/http", "TestAccLFSBatchRequestBound"),
	"PUT /artifactory/api/npm/{repoKey}/-/user/org.couchdb.user:{user}":                                    boundedBody("loginBodyMax", "internal/artifacts/ecosystem/npm/http", "TestAccLoginNames"),
	"POST /artifactory/api/ansible/{repoKey}/api/v3/artifacts/collections":                                 storedBody("2*ansiblefmt.MaxArchiveBytes+maxPageBytes", "The multipart file contains the collection archive to publish."),
	"POST /artifactory/api/ansible/{repoKey}/api/v3/artifacts/collections/":                                storedBody("2*ansiblefmt.MaxArchiveBytes+maxPageBytes", "The multipart file contains the collection archive to publish."),
	"POST /artifactory/api/chef/{repoKey}/api/v1/cookbooks":                                                storedBody("2*cheffmt.MaxArchiveBytes", "The uploaded cookbook is stored as an artifact."),
	"POST /artifactory/api/chef/{repoKey}/api/v1/cookbooks/{name}":                                         storedBody("2*cheffmt.MaxArchiveBytes", "The uploaded cookbook is stored as an artifact."),
	"POST /artifactory/api/gems/{repoKey}/api/v1/gems":                                                     storedBody("gemfmt.MaxGemBytes", "The request contains the gem to publish."),
	"POST /artifactory/api/gems/{repoKey}/api/v1/gems/":                                                    storedBody("gemfmt.MaxGemBytes", "The request contains the gem to publish."),
	"POST /artifactory/api/cran/{repoKey}/binaries":                                                        storedBody("cranUploadLimit", "CRAN spools the uploaded package archive before publishing it."),
	"POST /artifactory/api/cran/{repoKey}/sources":                                                         storedBody("cranUploadLimit", "CRAN spools the uploaded package archive before publishing it."),
	"POST /artifactory/api/pub/{repoKey}/api/packages/versions/new":                                        storedBody("maxMultipartBytes", "The multipart file contains the Dart package archive."),
	"POST /artifactory/api/skills/{repoKey}/api/v1/skills":                                                 storedBody("skillsfmt.MaxArchiveBytes+maxPayloadBytes+(1<<20)", "The multipart upload contains a skill archive."),
	"PUT /artifactory/api/agentpackages/{repoKey}/v1/packages/{owner}/{name}/versions/{version}":           storedBody("apmfmt.MaxArchiveBytes", "This request publishes the agent package archive."),
	"PUT /artifactory/api/lfs/{repoKey}/objects/{oid}":                                                     storedBody("maxObjectBytes and the declared object size", "The body supplies the Git LFS object content."),
	"PUT /artifactory/api/huggingfaceml/{repoKey}/lfs/upload/{oid}":                                        storedBody("size from the signed upload request", "The body supplies the Git LFS object content."),
	"PUT /artifactory/api/cargo/{repoKey}/api/v1/crates/new":                                               storedBody("cargo.MaxCrate+maxPublishMetadata+16", "The publish request contains the crate archive and its metadata."),
	"POST /artifactory/api/luarocks/{repoKey}/api/1/{key}/upload":                                          storedBody("pkgroute.maxFormFields (non-file fields)", "LuaRocks stores the multipart file and optional signature in blob storage."),
	"POST /artifactory/api/luarocks/{repoKey}/api/1/{key}/upload_rock/{versionID}":                         storedBody("pkgroute.maxFormFields (non-file fields)", "LuaRocks stores the multipart file and optional signature in blob storage."),
	"PUT /artifactory/api/system/configuration/baseUrl":                                                    boundedBody("configurationhttp.urlBaseBodyLimit", "internal/configuration/adapters/http", "TestAccPutBaseURL"),
	"POST /artifactory/api/aieditorextensions/{repoKey}/_apis/public/gallery/extensionquery":               boundedBody("maxQueryBody", "internal/artifacts/ecosystem/aieditorextensions/http", "TestUnitGalleryQueryGrammarAndCacheSeparation"),
	"PUT /artifactory/api/storage/{repoKey}":                                                               storagePropertiesBody,
	"PUT /artifactory/api/storage/{repoKey}/{itemPath}":                                                    storagePropertiesBody,
	"PUT /artifactory/api/storage/{repoKey}/*":                                                             storagePropertiesBody,
	"DELETE /artifactory/api/storage/{repoKey}":                                                            storagePropertiesBody,
	"DELETE /artifactory/api/storage/{repoKey}/{itemPath}":                                                 storagePropertiesBody,
	"DELETE /artifactory/api/storage/{repoKey}/*":                                                          storagePropertiesBody,
	"DELETE /artifactweave/peer/v1/pair":                                                                   peerRequestBody,
	"POST /artifactweave/peer/v1/pair":                                                                     peerRequestBody,
	"POST /artifactweave/peer/v1/repositories/{repoKey}/cleanup-exclusions":                                peerRequestBody,
	"POST /artifactweave/peer/v1/repositories/{repoKey}/downloads":                                         peerRequestBody,
	"POST /artifactweave/peer/v1/streams/{stream}/events":                                                  peerRequestBody,
	"POST /artifactweave/peer/v1/streams/{stream}/resync":                                                  peerRequestBody,
	"PUT /artifactweave/peer/v1/repositories/{repoKey}":                                                    peerRequestBody,
	"PUT /artifactweave/peer/v1/token-keys":                                                                peerRequestBody,
	"PUT /artifactweave/peer/v1/trusted-keys":                                                              peerRequestBody,
	"POST /artifactory/api/system/usage":                                                                   {bodyRouteEvidence: bodyRouteEvidence{class: "own", bound: "configurationhttp.SinkBodyLimit", testPackage: "internal/app", testName: "TestAccTelemetrySinkBodyLimit"}},
	"POST /jfconnect/api/v1/backoffice/metrics/log":                                                        {bodyRouteEvidence: bodyRouteEvidence{class: "own", bound: "configurationhttp.SinkBodyLimit", testPackage: "internal/app", testName: "TestAccTelemetrySinkBodyLimit"}},
	"PUT /artifactory/api/v1/uploads/part":                                                                 {bodyRouteEvidence: bodyRouteEvidence{class: "streaming", bound: "multipart.MaxPartSize", reason: "The handler streams an artifact part into the multipart upload."}},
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
	for _, problem := range problems {
		t.Error(problem)
	}
	t.Logf("management=%d own=%d none=%d streaming=%d", counts["management"], counts["own"], counts["none"], counts["streaming"])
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
			if strings.TrimSpace(e.reason) == "" {
				problems = append(problems, label+"missing streaming reason")
			}
		default:
			problems = append(problems, label+"unclassified")
		}
	}
	check("", row.bodyRouteEvidence)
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

func TestUnitBodyRouteGuardFixtures(t *testing.T) {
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
