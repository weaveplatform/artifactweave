package app

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"runtime"
	"sort"
	"strings"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/go-chi/chi/v5"

	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/test/server/support"
)

// implemented lists the generated operations that have real handlers:
// generatedRoutes, and each format's (statusParts). Every other generated
// operation must reach the UnimplementedStrict stub and answer 501 in its
// service's envelope; this list grows as phases land.
var implemented = routeUnion(append(
	[]map[string]bool{generatedRoutes, support.NPMGeneratedRoutes()},
	partRoutes(func(p statusPart) map[string]bool { return p.generated })...,
)...)

// generatedRoutes are the generated operations with real handlers outside
// the formats' parts.
var generatedRoutes = map[string]bool{
	"GET /lifecycle/api/v2/release_bundle/signatures/{name}/{version}":                                                           true,
	"POST /lifecycle/api/v2/release_bundle":                                                                                      true,
	"PATCH /lifecycle/api/v2/release_bundle":                                                                                     true,
	"POST /lifecycle/api/v2/release_bundle/{name}/{version}/finalize":                                                            true,
	"DELETE /lifecycle/api/v2/release_bundle/records/{name}/{version}":                                                           true,
	"GET /lifecycle/api/v2/release_bundle/records/deleted":                                                                       true,
	"POST /lifecycle/api/v2/release_bundle/records/{name}/{version}/restore":                                                     true,
	"GET /lifecycle/api/v2/release_bundle/statuses/{name}/{version}":                                                             true,
	"GET /lifecycle/api/v2/release_bundle/records/{name}/{version}":                                                              true,
	"GET /lifecycle/api/v2/release_bundle/records/{name}":                                                                        true,
	"GET /lifecycle/api/v2/release_bundle/records/{name}/latest":                                                                 true,
	"GET /lifecycle/api/v2/release_bundle/names":                                                                                 true,
	"GET /lifecycle/api/v2/release_bundle/groups":                                                                                true,
	"GET /lifecycle/api/v2/release_bundle/existence/{name}/{version}":                                                            true,
	"GET /lifecycle/api/v2/release_bundle/search-by-artifact":                                                                    true,
	"PUT /lifecycle/api/v2/release_bundle/records/{name}/{version}/tag":                                                          true,
	"DELETE /lifecycle/api/v2/release_bundle/records/{name}/{version}/tag":                                                       true,
	"GET /artifactory/api/v1/metrics":                                                                                            true,
	"POST /artifactory/api/retention/restore":                                                                                    true,
	"GET /artifactory/api/retention/restore/executions":                                                                          true,
	"GET /artifactory/api/federation/status":                                                                                     true,
	"GET /artifactory/api/federation/validate/{repoKey}":                                                                         true,
	"GET /artifactory/api/federation/repos":                                                                                      true,
	"GET /artifactory/api/federation/baseUrlAndRepos":                                                                            true,
	"POST /artifactory/api/federation/properties/{repoKey}":                                                                      true,
	"GET /artifactory/api/federation/property/{repoKey}/{fileName}":                                                              true,
	"GET /artifactory/api/federation/extendedInfo/{repoKey}":                                                                     true,
	"GET /artifactory/api/federation/ready/{repoKey}":                                                                            true,
	"GET /artifactory/api/federation/repoExists/{repoKey}":                                                                       true,
	"POST /artifactory/api/federation/metadata":                                                                                  true,
	"PUT /artifactory/api/federation/metadata":                                                                                   true,
	"POST /artifactory/api/federation/metadata/invalidate":                                                                       true,
	"PUT /artifactory/api/federation/negotiation/disable":                                                                        true,
	"POST /artifactory/api/federation/repos/enable":                                                                              true,
	"POST /artifactory/api/federation/dryfullsync/repo/{fileName}":                                                               true,
	"POST /artifactory/api/federation/fullsync/repo/{fileName}":                                                                  true,
	"GET /artifactory/api/federation/fullsync/repo/{fileName}":                                                                   true,
	"DELETE /artifactory/api/federation/fullsync/repo/{fileName}":                                                                true,
	"POST /artifactory/api/federation/fullsync/systemRepo":                                                                       true,
	"GET /artifactory/api/federation/federatedRepoConfigInfo":                                                                    true,
	"GET /artifactory/api/federation/federatedConfigInfo/{repoKey}":                                                              true,
	"POST /artifactory/api/federation/disableRemoteMember":                                                                       true,
	"POST /artifactory/api/federation/member/enable":                                                                             true,
	"GET /artifactory/api/federation/lastIdInSystem":                                                                             true,
	"POST /artifactory/api/federation/task/submit":                                                                               true,
	"GET /artifactory/api/federation/binary/provider/v2/check":                                                                   true,
	"POST /artifactory/api/federation/queue/remaining":                                                                           true,
	"PUT /artifactory/api/federation/queue/stop":                                                                                 true,
	"PUT /artifactory/api/federation/queue/deregister":                                                                           true,
	"POST /artifactory/api/federation/queue/reset":                                                                               true,
	"GET /artifactory/api/federation/queue/state":                                                                                true,
	"PUT /artifactory/api/federation/queue/state/{state}":                                                                        true,
	"GET /artifactory/api/federation/tenant/move/status":                                                                         true,
	"PUT /artifactory/api/federation/snapshotFederatedRepos":                                                                     true,
	"GET /artifactory/api/federation/migration/status/verbose":                                                                   true,
	"PUT /artifactory/api/federation/binaries/rtfs":                                                                              true,
	"GET /artifactory/api/federation/binaries/rtfs":                                                                              true,
	"POST /artifactory/api/federation/grid/topology/events":                                                                      true,
	"GET /grid/api/v1/jpds":                                                                                                      true,
	"GET /grid/api/v1/topology":                                                                                                  true,
	"POST /grid/api/v1/topology":                                                                                                 true,
	"GET /grid/api/v1/topology/{key}":                                                                                            true,
	"PATCH /grid/api/v1/topology/{key}":                                                                                          true,
	"DELETE /grid/api/v1/topology/{key}":                                                                                         true,
	"GET /grid/api/v1/topology/{key}/monitoring/entities":                                                                        true,
	"GET /grid/api/v1/topology/{key}/monitoring/entities/summary":                                                                true,
	"GET /grid/api/v1/topology/{key}/monitoring/entities/{entity_type}/{entity_id}":                                              true,
	"GET /pfed/api/v1/jpd":                                                                                                       true,
	"GET /distribution/api/v1/metrics":                                                                                           true,
	"GET /distribution/api/v1/system/info":                                                                                       true,
	"GET /distribution/api/v1/release_bundle":                                                                                    true,
	"POST /distribution/api/v1/release_bundle":                                                                                   true,
	"GET /distribution/api/v1/release_bundle/{release_bundle_name}":                                                              true,
	"DELETE /distribution/api/v1/release_bundle/{release_bundle_name}":                                                           true,
	"GET /distribution/api/v1/release_bundle/{release_bundle_name}/LATEST":                                                       true,
	"GET /distribution/api/v1/release_bundle/{release_bundle_name}/{release_bundle_version}":                                     true,
	"HEAD /distribution/api/v1/release_bundle/{release_bundle_name}/{release_bundle_version}":                                    true,
	"PUT /distribution/api/v1/release_bundle/{release_bundle_name}/{release_bundle_version}":                                     true,
	"POST /distribution/api/v1/release_bundle/{release_bundle_name}/{release_bundle_version}/sign":                               true,
	"DELETE /distribution/api/v1/release_bundle/{release_bundle_name}/{release_bundle_version}":                                  true,
	"POST /distribution/api/v1/distribution/{release_bundle_name}/{release_bundle_version}":                                      true,
	"PUT /distribution/api/v1/distribution/{release_bundle_name}/{release_bundle_version}/abort":                                 true,
	"POST /distribution/api/v1/distribution/{release_bundle_name}/{release_bundle_version}/delete":                               true,
	"GET /distribution/api/v1/distribution/edge_nodes":                                                                           true,
	"GET /distribution/api/v1/release_bundle/distribution":                                                                       true,
	"GET /distribution/api/v1/release_bundle/{release_bundle_name}/distribution":                                                 true,
	"GET /distribution/api/v1/release_bundle/{release_bundle_name}/{release_bundle_version}/distribution":                        true,
	"GET /distribution/api/v1/release_bundle/{release_bundle_name}/{release_bundle_version}/distribution/{distribution_tracker}": true,
	"POST /distribution/api/v1/dynamic/distribute":                                                                               true,
	"POST /distribution/api/v1/maintenance/distributeByLastDays":                                                                 true,
	"POST /distribution/api/v1/maintenance/execute/{actionType}":                                                                 true,
	"GET /distribution/api/v1/maintenance/generate_token/{actionType}":                                                           true,
	"GET /distribution/api/v1/maintenance/stuck_distributions":                                                                   true,
	"GET /artifactory/api/release/bundles":                                                                                       true,
	"GET /artifactory/api/release/bundles/{bundleName}":                                                                          true,
	"GET /artifactory/api/release/bundles/{bundleName}/{bundleVersion}":                                                          true,
	"DELETE /artifactory/api/release/bundles/source/{bundleName}/{bundleVersion}":                                                true,
	"POST /distribution/api/v1/export/release_bundle/{release_bundle_name}/{release_bundle_version}":                             true,
	"GET /distribution/api/v1/export/release_bundle/{release_bundle_name}/{release_bundle_version}/status":                       true,
	"DELETE /distribution/api/v1/export/release_bundle/{release_bundle_name}/{release_bundle_version}":                           true,
	"POST /distribution/api/release/import":                                                                                      true,
	"POST /artifactory/api/release/import":                                                                                       true,
	"GET /artifactory/api/release/import/{name}/{version}/status":                                                                true,
	"GET /distribution/api/v1/keys/pgp":                                                                                          true,
	"POST /distribution/api/v1/keys/pgp":                                                                                         true,
	"GET /distribution/api/v1/keys/pgp/aliases":                                                                                  true,
	"GET /distribution/api/v1/keys/pgp/{alias}":                                                                                  true,
	"PUT /distribution/api/v1/keys/pgp/{alias}":                                                                                  true,
	"DELETE /distribution/api/v1/keys/pgp/{alias}":                                                                               true,
	"POST /distribution/api/v1/keys/pgp/propagate":                                                                               true,
	"GET /distribution/api/v1/system/ping":                                                                                       true,
	"GET /distribution/api/v1/system/settings":                                                                                   true,
	"POST /distribution/api/v1/system/settings":                                                                                  true,
	"GET /distribution/api/v1/security/permissions":                                                                              true,
	"GET /distribution/api/v1/security/permissions/{permission_name}":                                                            true,
	"PUT /distribution/api/v1/security/permissions/{permission_name}":                                                            true,
	"DELETE /distribution/api/v1/security/permissions/{permission_name}":                                                         true,
	"GET /distribution/api/v1/security/token":                                                                                    true,
	"POST /distribution/api/v1/security/token":                                                                                   true,
	"POST /distribution/api/v1/security/token/revoke":                                                                            true,
	"POST /pfed/api/v1/jpd":                                                                                                      true,
	"GET /pfed/api/v1/jpd/{id}":                                                                                                  true,
	"PUT /pfed/api/v1/jpd/{id}":                                                                                                  true,
	"DELETE /pfed/api/v1/jpd/{id}":                                                                                               true,
	"GET /pfed/api/v1/federations":                                                                                               true,
	"POST /pfed/api/v1/federations":                                                                                              true,
	"GET /pfed/api/v1/federations/{id}":                                                                                          true,
	"DELETE /pfed/api/v1/federations/{id}":                                                                                       true,
	"GET /access/api/v1/system/federation":                                                                                       true,
	"POST /access/api/v1/system/federation":                                                                                      true,
	"POST /access/api/v1/system/federation/validate_server":                                                                      true,
	"GET /access/api/v1/system/federation/{serverName}":                                                                          true,
	"PATCH /access/api/v1/system/federation/{serverName}":                                                                        true,
	"DELETE /access/api/v1/system/federation/{serverName}":                                                                       true,
	"PUT /access/api/v1/system/federation/{serverName}/full_broadcast":                                                           true,
	"PUT /artifactory/api/federation/rtfs":                                                                                       true,
	"PUT /artifactory/api/federation/migration":                                                                                  true,
	"PUT /artifactory/api/federation/migration/status/verbose":                                                                   true,
	"GET /artifactory/api/federation/rtfs":                                                                                       true,
	"GET /artifactory/api/federation/migration/status":                                                                           true,
	"GET /artifactory/api/federation/state":                                                                                      true,
	"GET /artifactory/api/federation/status/mirrorsLag":                                                                          true,
	"GET /artifactory/api/federation/status/unavailableMirrors":                                                                  true,
	"GET /artifactory/api/federation/status/stateList":                                                                           true,
	"GET /artifactory/api/federation/status/stateSummary":                                                                        true,
	"GET /artifactory/api/federation/inconsistentRepos":                                                                          true,
	"GET /artifactory/api/federation/status/repo/{repoKey}":                                                                      true,
	"GET /artifactory/api/federation/status/repo/{repoKey}/{federatedKey}":                                                       true,
	"GET /artifactory/api/v2/federation/status/repo/{repoKey}/{federatedKey}":                                                    true,
	"GET /artifactory/api/v2/federation/status/repo/{repoKey}":                                                                   true,
	"POST /artifactory/api/system/debug/loggers":                                                                                 true,
	"DELETE /artifactory/api/system/debug/loggers":                                                                               true,
	"GET /artifactory/api/system/debug/loggers/{className}":                                                                      true,
	"GET /artifactory/api/replications/{repoKey}":                                                                                true,
	"PUT /artifactory/api/replications/{repoKey}":                                                                                true,
	"POST /artifactory/api/replications/{repoKey}":                                                                               true,
	"POST /artifactory/api/replications/enable":                                                                                  true,
	"POST /artifactory/api/replications/disable":                                                                                 true,
	"DELETE /artifactory/api/replications/{repoKey}":                                                                             true,
	"GET /artifactory/api/system/replications":                                                                                   true,
	"POST /artifactory/api/system/replications/block":                                                                            true,
	"POST /artifactory/api/system/replications/unblock":                                                                          true,
	"DELETE /artifactory/api/federation/binaries/failures/delete":                                                                true,
	"GET /artifactory/api/federation/binaries/failures/list":                                                                     true,
	"PUT /artifactory/api/federation/binaries/failures/replay":                                                                   true,
	"GET /artifactory/api/federation/binaries/tasks/{repoKey}":                                                                   true,
	"GET /artifactory/api/federation/status/repoState/{repoKey}/binaries/":                                                       true,

	"GET /artifactory/api/federation/status/connectionStates/{repoKey}":                 true,
	"POST /artifactory/api/federation/configSync/{repoKey}":                             true,
	"POST /artifactory/api/federation/migrate/{repoKey}":                                true,
	"POST /artifactory/api/federation/convertToLocal":                                   true,
	"POST /artifactory/api/federation/replaceUrl":                                       true,
	"POST /artifactory/api/federation/updateMemberUrl":                                  true,
	"POST /artifactory/api/federation/fullSync/{repoKey}":                               true,
	"POST /artifactory/api/federation/forceFullSync/{repoKey}":                          true,
	"POST /artifactory/api/federation/recovery":                                         true,
	"POST /artifactory/api/federation/reconnect":                                        true,
	"POST /artifactory/api/federation/removeMember":                                     true,
	"PUT /artifactory/api/federation/prioritization/{repoKey}":                          true,
	"PUT /artifactory/api/federation/propagateCreatedTime":                              true,
	"GET /artifactory/api/cleanup/packages/policies":                                    true,
	"POST " + archiveConvertRoute:                                                       true,
	"POST " + archivePreviewRoute:                                                       true,
	"POST /artifactory/api/cleanup/packages/policies/{policyKey}":                       true,
	"GET /artifactory/api/cleanup/packages/policies/{policyKey}":                        true,
	"PUT /artifactory/api/cleanup/packages/policies/{policyKey}":                        true,
	"DELETE /artifactory/api/cleanup/packages/policies/{policyKey}":                     true,
	"POST /artifactory/api/cleanup/packages/policies/{policyKey}/enablement":            true,
	"PUT /artifactory/api/cleanup/policies/forceDisableAll":                             true,
	"PUT /artifactory/api/cleanup/packages/policies/{policyKey}/run":                    true,
	"PUT /artifactory/api/cleanup/policies/runs/{runId}":                                true,
	"PUT /artifactory/api/cleanup/policies/runs/forceStopAll":                           true,
	"GET /artifactory/api/cleanup/policies/view":                                        true,
	"GET /artifactory/api/cleanup/policies/runs/view":                                   true,
	"GET /artifactory/api/cleanup/policies/runs/{policyKey}/{triggerId}":                true,
	"GET /artifactory/api/cleanup/policies/runs/summaryReports":                         true,
	"GET /artifactory/api/cleanup/policies/runs/downloadReport":                         true,
	"GET /artifactory/api/v1/bundle/retention/config":                                   true,
	"POST /artifactory/api/v1/bundle/retention/config":                                  true,
	"GET /artifactory/api/v1/bundle/retention/config/enable":                            true,
	"POST /artifactory/api/v1/bundle/retention/config/enable":                           true,
	"POST /artifactory/api/v1/bundle/retention/keep":                                    true,
	"POST /artifactory/api/v1/bundle/retention/report":                                  true,
	"POST /artifactory/api/v1/bundle/retention/delete":                                  true,
	"GET /artifactory/api/v1/bundle/retention/audit":                                    true,
	"GET /access/api/v1/projects/_/repositories/{repoName}":                             true,
	"PUT /access/api/v1/projects/_/attach/repositories/{repoName}/{targetProjectKey}":   true,
	"DELETE /access/api/v1/projects/_/attach/repositories/{repoName}":                   true,
	"PUT /access/api/v1/projects/_/share/repositories/{repoName}":                       true,
	"DELETE /access/api/v1/projects/_/share/repositories/{repoName}":                    true,
	"PUT /access/api/v1/projects/_/share/repositories/{repoName}/{targetProjectKey}":    true,
	"DELETE /access/api/v1/projects/_/share/repositories/{repoName}/{targetProjectKey}": true,
	"GET /artifactory/api/system/version":                                               true,
	"GET /artifactory/api/system/license":                                               true,
	"GET /artifactory/api/system/service_id":                                            true,
	"GET /artifactory/api/v1/system/readiness":                                          true,
	"GET /artifactory/api/v1/system/liveness":                                           true,
	"POST /artifactory/api/deb/{repoKey}/snapshot":                                      true,
	"GET /access/api/v1/system/version":                                                 true,

	// Subscription administration (WEB-02), with the secret update, test
	// delivery and troubleshooting of OBS-02 and OBS-03 (#1767, #1768).
	"GET /event/api/v1/subscriptions":                      true,
	"POST /event/api/v1/subscriptions":                     true,
	"GET /event/api/v1/subscriptions/{key}":                true,
	"PUT /event/api/v1/subscriptions/{key}":                true,
	"DELETE /event/api/v1/subscriptions/{key}":             true,
	"PUT /event/api/v1/subscriptions/{key}/secrets/{name}": true,
	"POST /event/api/v1/subscriptions/test":                true,
	"GET /event/api/v1/troubleshooting":                    true,

	// Project administration (PRJ-01); content grants and repository sharing
	// are separate P11 tickets and retain their existing status inventory.
	"GET /access/api/v1/projects":                                                     true,
	"POST /access/api/v1/projects":                                                    true,
	"GET /access/api/v1/projects/{projectKey}":                                        true,
	"PUT /access/api/v1/projects/{projectKey}":                                        true,
	"DELETE /access/api/v1/projects/{projectKey}":                                     true,
	"GET /access/api/v1/projects/{projectKey}/environments":                           true,
	"POST /access/api/v1/projects/{projectKey}/environments":                          true,
	"POST /access/api/v1/projects/{projectKey}/environments/{environmentName}/rename": true,
	"DELETE /access/api/v1/projects/{projectKey}/environments/{environmentName}":      true,
	"GET /access/api/v1/projects/{projectKey}/roles":                                  true,
	"POST /access/api/v1/projects/{projectKey}/roles":                                 true,
	"GET /access/api/v1/projects/{projectKey}/roles/{role}":                           true,
	"PUT /access/api/v1/projects/{projectKey}/roles/{role}":                           true,
	"DELETE /access/api/v1/projects/{projectKey}/roles/{role}":                        true,
	"GET /access/api/v1/projects/{projectKey}/users":                                  true,
	"GET /access/api/v1/projects/{projectKey}/users/{user}":                           true,
	"PUT /access/api/v1/projects/{projectKey}/users/{user}":                           true,
	"DELETE /access/api/v1/projects/{projectKey}/users/{user}":                        true,
	"GET /access/api/v1/projects/{projectKey}/groups":                                 true,
	"GET /access/api/v1/projects/{projectKey}/groups/{group}":                         true,
	"PUT /access/api/v1/projects/{projectKey}/groups/{group}":                         true,
	"DELETE /access/api/v1/projects/{projectKey}/groups/{group}":                      true,
	"GET /access/api/v2/projects":                                                     true,

	"GET /artifactory/api/repositories":                                        true,
	"GET /artifactory/api/repositories/configurations":                         true,
	"GET /artifactory/api/repositories/existence":                              true,
	"GET /artifactory/api/repositories/{remoteRepoName}/configuration":         true,
	"GET /artifactory/api/repositories/{repoKey}":                              true,
	"PUT /artifactory/api/repositories/{repoKey}":                              true,
	"POST /artifactory/api/repositories/{repoKey}":                             true,
	"DELETE /artifactory/api/repositories/{repoKey}":                           true,
	"GET /artifactory/api/v2/repositories/{repoKey}":                           true,
	"GET /artifactory/api/v2/repositories/batch":                               true,
	"PUT /artifactory/api/v2/repositories/batch":                               true,
	"POST /artifactory/api/v2/repositories/batch":                              true,
	"DELETE /artifactory/api/v2/repositories/batch":                            true,
	"GET /artifactory/api/admin/projects/{projectKey}/connectableRepos":        true,
	"GET /artifactory/api/admin/repositories/{repoKey}/projectScopedConsumers": true,

	// Archive policy administration is available without a configured cold tier.
	"GET /artifactory/api/archive/v2/packages/policies":                         true,
	"GET /artifactory/api/archive/v2/packages/policies/{policyKey}":             true,
	"POST /artifactory/api/archive/v2/packages/policies/{policyKey}":            true,
	"PUT /artifactory/api/archive/v2/packages/policies/{policyKey}":             true,
	"DELETE /artifactory/api/archive/v2/packages/policies/{policyKey}":          true,
	"GET /artifactory/api/archive/v2/packages/policies/view":                    true,
	"POST /artifactory/api/archive/v2/packages/policies/{policyKey}/enablement": true,
	"GET /artifactory/api/retention/archive/policies":                           true,
	"GET /artifactory/api/retention/archive/policies/{policyKey}":               true,
	"POST /artifactory/api/retention/archive/policies/{policyKey}":              true,
	"PUT /artifactory/api/retention/archive/policies/{policyKey}":               true,
	"DELETE /artifactory/api/retention/archive/policies/{policyKey}":            true,

	"GET /artifactory/api/retention/archive/executions":                     true,
	"POST /artifactory/api/retention/archive/policies/{policyKey}/preview":  true,
	"POST /artifactory/api/retention/archive/policies/{policyKey}/trigger":  true,
	"POST /artifactory/api/retention/archive/policies/{policyKey}/stop":     true,
	"PUT /artifactory/api/archive/v2/packages/policies/forceDisableAll":     true,
	"GET /artifactory/api/archive/v2/packages/policies/runs/downloadReport": true,
	"PUT /artifactory/api/archive/v2/packages/policies/runs/forceStopAll":   true,
	"GET /artifactory/api/archive/v2/packages/policies/runs/summaryReports": true,
	"PUT /artifactory/api/archive/v2/packages/policies/runs/{runId}":        true,
	"PUT /artifactory/api/archive/v2/packages/policies/{policyKey}/run":     true,
	"POST /artifactory/api/archive/v2/restore/packages":                     true,
	"POST /artifactory/api/retention/searchPackages":                        true,

	"GET /artifactory/api/v1/uploads/config": true,

	// VCS remote REST handlers (#786). The selected-file routes validate their
	// selector before loading a repository, so they must not be tested as stubs.
	"GET /artifactory/api/vcs/branches/{repoKey}/{userOrg}/{repo}":                                     true,
	"GET /artifactory/api/vcs/downloadBranch/{repoKey}/{userOrg}/{branchName}":                         true,
	"GET /artifactory/api/vcs/downloadBranch/{repoKey}/{userOrg}/{repo}/archive/refs/{branchName}":     true,
	"GET /artifactory/api/vcs/downloadBranch/{repoKey}/{userOrg}/{repo}/{branchName}":                  true,
	"GET /artifactory/api/vcs/downloadBranchFile/{repoKey}/{userOrg}/{branchName}":                     true,
	"GET /artifactory/api/vcs/downloadBranchFile/{repoKey}/{userOrg}/{repo}/archive/refs/{branchName}": true,
	"GET /artifactory/api/vcs/downloadBranchFile/{repoKey}/{userOrg}/{repo}/{branchName}":              true,
	"GET /artifactory/api/vcs/downloadCommit/{repoKey}/{userOrg}/{repo}/{commitId}":                    true,
	"GET /artifactory/api/vcs/downloadRelease/{repoKey}/{userOrg}/{repo}/{releaseName}":                true,
	"GET /artifactory/api/vcs/downloadTag/{repoKey}/{userOrg}/{repo}/archive/refs/{tagName}":           true,
	"GET /artifactory/api/vcs/downloadTag/{repoKey}/{userOrg}/{repo}/{tagName}":                        true,
	"GET /artifactory/api/vcs/downloadTag/{repoKey}/{userOrg}/{tagName}":                               true,
	"GET /artifactory/api/vcs/downloadTagFile/{repoKey}/{userOrg}/{repo}/archive/refs/{tagName}":       true,
	"GET /artifactory/api/vcs/downloadTagFile/{repoKey}/{userOrg}/{repo}/{tagName}":                    true,
	"GET /artifactory/api/vcs/downloadTagFile/{repoKey}/{userOrg}/{tagName}":                           true,
	"GET /artifactory/api/vcs/refs/{repoKey}/{userOrg}/{repo}":                                         true,
	"GET /artifactory/api/vcs/tags/{repoKey}/{userOrg}/{repo}":                                         true,

	// The reverse proxy read, for the Docker access method (#220), and its
	// administration and nginx snippet (#1826).
	"GET /artifactory/api/system/configuration/webServer":          true,
	"POST /artifactory/api/system/configuration/webServer":         true,
	"GET /artifactory/api/system/configuration/reverseProxy/nginx": true,

	// The GET searches (#169).
	"GET /artifactory/api/search/artifact":    true,
	"GET /artifactory/api/search/badChecksum": true,
	"GET /artifactory/api/search/checksum":    true,
	"GET /artifactory/api/search/creation":    true,
	"GET /artifactory/api/search/dates":       true,
	"GET /artifactory/api/search/pattern":     true,
	"GET /artifactory/api/search/prop":        true,
	"GET /artifactory/api/search/usage":       true,
	// The layout and build searches (#170).
	"GET /artifactory/api/search/gavc":            true,
	"GET /artifactory/api/search/versions":        true,
	"GET /artifactory/api/search/latestVersion":   true,
	"GET /artifactory/api/search/dependency":      true,
	"POST /artifactory/api/search/buildArtifacts": true,

	"GET /artifactory/api/security/users":                                            true,
	"GET /artifactory/api/security/users/{userName}":                                 true,
	"PUT /artifactory/api/security/users/{userName}":                                 true,
	"POST /artifactory/api/security/users/{userName}":                                true,
	"DELETE /artifactory/api/security/users/{userName}":                              true,
	"GET /artifactory/api/security/groups":                                           true,
	"GET /artifactory/api/security/groups/{groupName}":                               true,
	"PUT /artifactory/api/security/groups/{groupName}":                               true,
	"POST /artifactory/api/security/groups/{groupName}":                              true,
	"DELETE /artifactory/api/security/groups/{groupName}":                            true,
	"GET /artifactory/api/security/lockedUsers":                                      true,
	"POST /artifactory/api/security/unlockAllUsers":                                  true,
	"POST /artifactory/api/security/unlockUsers":                                     true,
	"POST /artifactory/api/security/unlockUsers/{userName}":                          true,
	"GET /artifactory/api/security/userLockPolicy":                                   true,
	"PUT /artifactory/api/security/userLockPolicy":                                   true,
	"GET /artifactory/api/security/configuration/passwordExpirationPolicy":           true,
	"PUT /artifactory/api/security/configuration/passwordExpirationPolicy":           true,
	"GET /artifactory/api/securityconfig":                                            true,
	"GET /artifactory/api/oauth":                                                     true,
	"POST /artifactory/api/security/users/authorization/expirePassword":              true,
	"POST /artifactory/api/security/users/authorization/unexpirePassword/{userName}": true,
	"POST /artifactory/api/security/users/authorization/expirePassword/{userName}":   true,
	"POST /artifactory/api/security/users/authorization/expirePasswordForAllUsers":   true,
	"POST /artifactory/api/security/users/authorization/changePassword":              true,
	"POST /artifactory/api/security/apiKey":                                          true,
	"PUT /artifactory/api/security/apiKey":                                           true,
	"GET /artifactory/api/security/apiKey":                                           true,
	"DELETE /artifactory/api/security/apiKey":                                        true,
	"DELETE /artifactory/api/security/apiKey/{username}":                             true,

	"POST /artifactory/api/system/storage/gc":        true,
	"DELETE /artifactory/api/trash/clean/{repoPath}": true,
	"POST /artifactory/api/trash/empty":              true,
	"POST /artifactory/api/trash/restore/{fromPath}": true,
	"GET /artifactory/api/storageinfo":               true,
	"POST /artifactory/api/storageinfo/calculate":    true,
	"POST /artifactory/api/system/storage/optimize":  true,

	"GET /artifactory/api/retention/namespace": true,

	// Key encryption, which answers DONE and changes nothing (#1385).
	"POST /artifactory/api/system/encrypt": true,
	"POST /artifactory/api/system/decrypt": true,

	"POST /artifactory/api/v2/repositories/{repoName}/keyPairs":                 true,
	"POST /artifactory/api/v2/repositories/{repoName}/keyPairs/primary":         true,
	"POST /artifactory/api/v2/repositories/{repoName}/keyPairs/secondary":       true,
	"POST /artifactory/api/v2/repositories/{repoName}/keyPairs/promote":         true,
	"DELETE /artifactory/api/v2/repositories/{repoName}/keyPairs/primary":       true,
	"DELETE /artifactory/api/v2/repositories/{repoName}/keyPairs/secondary":     true,
	"DELETE /artifactory/api/v2/repositories/{repoName}/keyPairs/{keyName}":     true,
	"GET /artifactory/api/v2/repositories/{repoName}/keyPairs/primary/public":   true,
	"GET /artifactory/api/v2/repositories/{repoName}/keyPairs/secondary/public": true,

	"GET /access/api/v1/environments":                                         true,
	"POST /access/api/v1/environments":                                        true,
	"DELETE /access/api/v1/environments/{environmentName}":                    true,
	"POST /access/api/v1/environments/{environmentName}/rename":               true,
	"GET /access/api/v2/lifecycle":                                            true,
	"PATCH /access/api/v2/lifecycle":                                          true,
	"GET /access/api/v2/stages":                                               true,
	"POST /access/api/v2/stages":                                              true,
	"GET /access/api/v2/stages/{stageName}":                                   true,
	"PATCH /access/api/v2/stages/{stageName}":                                 true,
	"DELETE /access/api/v2/stages/{stageName}":                                true,
	"POST /access/api/v2/stages/{stageName}/rename":                           true,
	"GET /access/api/v1/roles":                                                true,
	"POST /access/api/v1/roles":                                               true,
	"GET /access/api/v1/roles/{role}":                                         true,
	"PUT /access/api/v1/roles/{role}":                                         true,
	"DELETE /access/api/v1/roles/{role}":                                      true,
	"GET /artifactory/api/security/permissions":                               true,
	"GET /artifactory/api/security/permissions/{permissionTargetName}":        true,
	"PUT /artifactory/api/security/permissions/{permissionTargetName}":        true,
	"DELETE /artifactory/api/security/permissions/{permissionTargetName}":     true,
	"GET /artifactory/api/v2/security/permissions":                            true,
	"GET /artifactory/api/v2/security/permissions/groups/{groupName}":         true,
	"GET /artifactory/api/v2/security/permissions/users/{userName}":           true,
	"GET /artifactory/api/v2/security/permissions/{permissionTargetName}":     true,
	"HEAD /artifactory/api/v2/security/permissions/{permissionTargetName}":    true,
	"POST /artifactory/api/v2/security/permissions/{permissionTargetName}":    true,
	"PUT /artifactory/api/v2/security/permissions/{permissionTargetName}":     true,
	"DELETE /artifactory/api/v2/security/permissions/{permissionTargetName}":  true,
	"GET /access/api/v2/permissions":                                          true,
	"POST /access/api/v2/permissions":                                         true,
	"GET /access/api/v2/permissions/{permissionName}":                         true,
	"DELETE /access/api/v2/permissions/{permissionName}":                      true,
	"GET /access/api/v2/permissions/{permissionName}/{resourceType}":          true,
	"PUT /access/api/v2/permissions/{permissionName}/{resourceType}":          true,
	"PATCH /access/api/v2/permissions/{permissionName}/{resourceType}":        true,
	"DELETE /access/api/v2/permissions/{permissionName}/{resourceType}":       true,
	"GET /artifactory/api/security/keypair":                                   true,
	"POST /artifactory/api/security/keypair":                                  true,
	"PUT /artifactory/api/security/keypair":                                   true,
	"POST /artifactory/api/security/keypair/verify":                           true,
	"GET /artifactory/api/security/keypair/{keyPairName}":                     true,
	"DELETE /artifactory/api/security/keypair/{keyPairName}":                  true,
	"GET /artifactory/api/security/keypair/public/repositories/{repoKey}":     true,
	"GET /artifactory/api/security/keypair/{keyPairName}/public":              true,
	"GET /artifactory/api/security/keys/trusted":                              true,
	"POST /artifactory/api/security/keys/trusted":                             true,
	"DELETE /artifactory/api/security/keys/trusted/{keyId}":                   true,
	"PUT /artifactory/api/gpg/key/private":                                    true,
	"GET /artifactory/api/gpg/key/public":                                     true,
	"PUT /artifactory/api/gpg/key/public":                                     true,
	"PUT /artifactory/api/gpg/passphrase":                                     true,
	"GET /artifactory/api/system/security/certificates":                       true,
	"POST /artifactory/api/system/security/certificates/{certificateAlias}":   true,
	"DELETE /artifactory/api/system/security/certificates/{certificateAlias}": true,
	"GET /access/api/v1/tokens":                                               true,
	"POST /access/api/v1/tokens":                                              true,
	"DELETE /access/api/v1/tokens/revoke":                                     true,
	"GET /access/api/v1/tokens/{tokenId}":                                     true,
	"DELETE /access/api/v1/tokens/{tokenId}":                                  true,
	"GET /access/api/v1/config/token/default_expiry":                          true,
	"PUT /access/api/v1/config/token/default_expiry":                          true,
	"GET /artifactory/api/security/token":                                     true,
	"GET /artifactory/api/security/encryptedPassword":                         true,

	// Access v2 users and groups and the identity configuration (#81).
	"GET /access/api/v2/users":                                                       true,
	"POST /access/api/v2/users":                                                      true,
	"POST /access/api/v2/users/expire_password_for_all_users":                        true,
	"POST /access/api/v2/users/unexpire_password_for_all_users":                      true,
	"GET /access/api/v2/users/{username}":                                            true,
	"PATCH /access/api/v2/users/{username}":                                          true,
	"DELETE /access/api/v2/users/{username}":                                         true,
	"PATCH /access/api/v2/users/{username}/groups":                                   true,
	"PUT /access/api/v2/users/{username}/password":                                   true,
	"POST /access/api/v2/users/{username}/password/expire":                           true,
	"POST /access/api/v2/users/{username}/unlock":                                    true,
	"DELETE /access/api/v1/auth/mfa/{username}/status":                               true,
	"GET /access/api/v2/groups":                                                      true,
	"POST /access/api/v2/groups":                                                     true,
	"GET /access/api/v2/groups/{name}":                                               true,
	"PATCH /access/api/v2/groups/{name}":                                             true,
	"PUT /access/api/v2/groups/{name}":                                               true,
	"DELETE /access/api/v2/groups/{name}":                                            true,
	"PATCH /access/api/v2/groups/{name}/members":                                     true,
	"GET /access/api/v1/config/security/authentication/basic_authentication_enabled": true,
	"PUT /access/api/v1/config/security/authentication/basic_authentication_enabled": true,
	"PUT /access/api/v1/config/security/password_policy":                             true,
	"PATCH /access/api/v1/config/security/password_policy":                           true,
	"GET /access/api/v1/config/security/user_lock_policy":                            true,
	"PUT /access/api/v1/config/security/user_lock_policy":                            true,

	// The Builds API (#165), with promotion and retention (#166).
	"GET /artifactory/api/build":                                                       true,
	"PUT /artifactory/api/build":                                                       true,
	"POST /artifactory/api/build/append/{buildName}/{buildNumber}":                     true,
	"POST /artifactory/api/build/delete":                                               true,
	"POST /artifactory/api/build/promote/{buildName}/{buildNumber}":                    true,
	"POST /artifactory/api/build/rename/{buildName}":                                   true,
	"POST /artifactory/api/build/retention/{buildName}":                                true,
	"DELETE /artifactory/api/build/{buildName}":                                        true,
	"GET /artifactory/api/build/{buildName}":                                           true,
	"GET /artifactory/api/build/{buildName}/{buildNumber}":                             true,
	"GET /artifactory/api/builds/buildArtifacts/{buildName}/{buildNumber}/{buildRepo}": true,

	// The OIDC integration (#83).
	"GET /access/api/v1/oidc":                                                     true,
	"POST /access/api/v1/oidc":                                                    true,
	"POST /access/api/v1/oidc/token":                                              true,
	"GET /access/api/v1/oidc/{name}":                                              true,
	"PUT /access/api/v1/oidc/{name}":                                              true,
	"DELETE /access/api/v1/oidc/{name}":                                           true,
	"GET /access/api/v1/oidc/{provider_name}/identity_mappings":                   true,
	"POST /access/api/v1/oidc/{provider_name}/identity_mappings":                  true,
	"GET /access/api/v1/oidc/{provider_name}/identity_mappings/{mapping_name}":    true,
	"PUT /access/api/v1/oidc/{provider_name}/identity_mappings/{mapping_name}":    true,
	"DELETE /access/api/v1/oidc/{provider_name}/identity_mappings/{mapping_name}": true,

	// The Crowd settings (CRWD-01, #2626); internal/app/crowd_status_test.go
	// and test/server/access/crowd_test.go hold their rows.
	"GET /access/api/v1/crowd": true,
	"PUT /access/api/v1/crowd": true,
	// The SCIM discovery reads (SCIM-02, #2685); internal/app/scim_status_test.go
	// and test/server/access/scim_discovery_test.go hold their rows.
	"GET /access/api/v1/scim/v2/ServiceProviderConfig": true,
	"GET /access/api/v1/scim/v2/ResourceTypes":         true,
	"GET /access/api/v1/scim/v2/Schemas":               true,
	"GET /access/api/v1/scim/v2/Schemas/{schemaId}":    true,
	// The SCIM user operations (SCIM-04, #2687); the same two files and
	// test/server/access/scim_users_test.go hold their rows.
	"GET /access/api/v1/scim/v2/Users":               true,
	"POST /access/api/v1/scim/v2/Users":              true,
	"GET /access/api/v1/scim/v2/Users/{username}":    true,
	"PUT /access/api/v1/scim/v2/Users/{username}":    true,
	"PATCH /access/api/v1/scim/v2/Users/{username}":  true,
	"DELETE /access/api/v1/scim/v2/Users/{username}": true,
	// The SCIM group operations (SCIM-05, #2688); the same two files and
	// test/server/access/scim_groups_test.go hold their rows.
	"GET /access/api/v1/scim/v2/Groups":                true,
	"POST /access/api/v1/scim/v2/Groups":               true,
	"GET /access/api/v1/scim/v2/Groups/{groupName}":    true,
	"PUT /access/api/v1/scim/v2/Groups/{groupName}":    true,
	"PATCH /access/api/v1/scim/v2/Groups/{groupName}":  true,
	"DELETE /access/api/v1/scim/v2/Groups/{groupName}": true,

	// The LDAP connections (#1832) and their connection test (#1833);
	// test/server/access/ldap_test.go and ldap_login_test.go hold their rows.
	"GET /access/api/v1/ldap/settings":          true,
	"POST /access/api/v1/ldap/settings":         true,
	"PUT /access/api/v1/ldap/settings":          true,
	"GET /access/api/v1/ldap/settings/{key}":    true,
	"DELETE /access/api/v1/ldap/settings/{key}": true,
	"POST /access/api/v1/ldap/settings/reorder": true,
	"POST /access/api/v1/ldap/settings/test":    true,

	// The LDAP group settings and their sync (#1834); test/server/access
	// ldap_groups_test.go holds their rows.
	"GET /access/api/v1/ldap/groups":                 true,
	"POST /access/api/v1/ldap/groups":                true,
	"PUT /access/api/v1/ldap/groups":                 true,
	"GET /access/api/v1/ldap/groups/{name}":          true,
	"DELETE /access/api/v1/ldap/groups/{name}":       true,
	"GET /access/api/v1/ldap/groups/strategy":        true,
	"POST /access/api/v1/ldap/groups/search":         true,
	"POST /access/api/v1/ldap/groups/import":         true,
	"POST /access/api/v1/ldap/groups/{name}/refresh": true,

	// The SAML settings (#2624, SAML-01); test/server/access/saml_test.go and
	// internal/app/saml_status_test.go hold their rows.
	"GET /access/api/v1/saml":                  true,
	"POST /access/api/v1/saml":                 true,
	"GET /access/api/v1/saml/general_settings": true,
	"PUT /access/api/v1/saml/general_settings": true,
	"GET /access/api/v1/saml/{name}":           true,
	"PUT /access/api/v1/saml/{name}":           true,
	"DELETE /access/api/v1/saml/{name}":        true,
	// The HTTP SSO settings (HSSO-01); test/server/access/httpsso_test.go
	// holds their proofs, internal/app/httpsso_status_test.go their rows.
	"GET /access/api/v1/httpsso": true,
	"PUT /access/api/v1/httpsso": true,

	// The multi-architecture tag delete (#226), the promotion and the parent
	// manifest lookup. test/server/artifacts/docker holds their rows
	// (support.DockerRoutes).
	"DELETE /artifactory/api/docker/{repoKey}/v2/delete":         true,
	"POST /artifactory/api/docker/{repo-key}/v2/promote":         true,
	"POST /artifactory/api/docker/{repo-key}/v2/parentManifests": true,

	// PyPI's JSON API, which RegisterPypiMetadataRoutes mounts over the
	// generated routes, as Puppet's v3 reads are; test/server/artifacts/pypi
	// holds their rows (support.PyPIRoutes).
	"GET /artifactory/api/pypi/{repository}/pypi/{package}/json":           true,
	"GET /artifactory/api/pypi/{repository}/pypi/{package}/{version}/json": true,
}

// TestAccUnimplementedOperationsAnswer501 proves the generated stubs reach the
// client: a specified but unimplemented operation answers 501 rather than 404
// (which would tell clients the endpoint does not exist) or 500. It also
// guards implemented, which the API reliability ledger reads: an operation
// left out of it is recorded there as "stub: 501". So the requests go to the
// status fixture as an administrator. A router without a store would not
// do: a real handler answers 501 without one (itemkit.Kit.Content), and 16
// served operations passed here as stubs that way (#1202).
//
// Every hand-written operation is called too, and must answer handwrittenStub's
// 501 exactly when stubbedHandwritten, which the ledger also reads, lists it:
// ten that answer it were recorded there as served (#1386).
func TestAccUnimplementedOperationsAnswer501(t *testing.T) {
	h := statusFixture(t, false)
	admin := basic("admin", "pw")["Authorization"]
	stubbed := stubbedHandwritten(t)
	// Every operation counts, served or not: the unimplemented ones run out as
	// phases land.
	specified := 0
	for _, name := range specFiles {
		doc := loadSpec(t, name)
		prefix := doc.Servers[0].URL
		if prefix == peerPrefix {
			// Only a paired peer's signed request reaches a peer operation;
			// TestAccPeerOperationsSignedBetweenInstances sends each one
			// signed between two running instances and gets its 501.
			continue
		}
		for path, item := range doc.Paths.Map() {
			for method, op := range item.Operations() {
				specified++
				key := method + " " + prefix + path
				if implemented[key] {
					continue
				}
				handwritten, _ := op.Extensions["x-handwritten"].(bool)
				params := append(openapi3.Parameters{}, item.Parameters...)
				params = append(params, op.Parameters...)
				url := prefix + fillParams(path)
				var query []string
				for _, p := range params {
					if p.Value.Required && p.Value.In == "query" {
						query = append(query, p.Value.Name+"="+plausibleValue(p.Value))
					}
				}
				if len(query) > 0 {
					url += "?" + strings.Join(query, "&")
				}
				body, contentType := plausibleBody(op.RequestBody)
				req := httptest.NewRequest(method, url, body)
				if contentType != "" {
					req.Header.Set("Content-Type", contentType)
				}
				req.Header.Set("Authorization", admin)
				support.SignIn(h, req)
				for _, p := range params {
					if p.Value.Required && p.Value.In == "header" {
						req.Header.Set(p.Value.Name, plausibleValue(p.Value))
					}
				}
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, req)
				if handwritten {
					// handwrittenStub names the operation in its message, so
					// no other handler's 501 can pass for it.
					want := httptest.NewRecorder()
					apierror.Write(want, errorProfileFor(req.URL.Path), apierror.New(
						http.StatusNotImplemented,
						fmt.Sprintf(
							"%s %s is specified but not implemented yet",
							method,
							prefix+path,
						),
					))
					answered := rec.Code == http.StatusNotImplemented &&
						sameBody(want.Body.Bytes(), rec.Body.Bytes())
					switch {
					case stubbed[key] && !answered:
						t.Errorf("%s: mounted as handwrittenStub, but status %d, body %s; "+
							"list it in implementedHandwritten with its status rows",
							key, rec.Code, rec.Body.String())
					case answered && !stubbed[key]:
						t.Errorf(
							"%s answers handwrittenStub's 501, but the ledger records it as served",
							key,
						)
					}
					continue
				}
				if rec.Code != http.StatusNotImplemented {
					t.Errorf("%s: status %d, body %s", key, rec.Code, rec.Body.String())
					continue
				}
				// The body must be exactly what the envelope table renders for
				// this path, so each product keeps its documented error shape.
				want := httptest.NewRecorder()
				apierror.Write(want, errorProfileFor(req.URL.Path), apierror.ErrNotImplemented)
				if !sameBody(want.Body.Bytes(), rec.Body.Bytes()) {
					t.Errorf("%s: body %s, want %s", key, rec.Body.String(), want.Body.String())
				}
			}
		}
	}
	if specified < 700 {
		t.Fatalf("only %d operations specified; the specs look truncated", specified)
	}
}

// stubbedHandwritten lists, as "METHOD pattern", the routes the router mounts
// with handwrittenStub, which the API reliability ledger records as
// "stub: 501". It leaves out implementedHandwritten's: HelmPartialReindex
// serves its route before routing, so the stub chi walks there never answers.
func stubbedHandwritten(t *testing.T) map[string]bool {
	t.Helper()
	stub := runtime.FuncForPC(reflect.ValueOf(handwrittenStub("", "")).Pointer()).Name()
	routes := map[string]bool{}
	err := chi.Walk(
		NewRouter(RouterConfig{}).(chi.Routes),
		func(method, route string, h http.Handler, _ ...func(http.Handler) http.Handler) error {
			key := method + " " + route
			if runtime.FuncForPC(reflect.ValueOf(h).Pointer()).Name() == stub &&
				!implementedHandwritten[key] {
				routes[key] = true
			}
			return nil
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	return routes
}

// fillParams substitutes a plausible value for every path parameter so the
// request passes the generated binder; the stub reads none of them.
func fillParams(path string) string {
	var b strings.Builder
	for {
		i := strings.Index(path, "{")
		if i < 0 {
			b.WriteString(path)
			return b.String()
		}
		j := strings.Index(path[i:], "}")
		b.WriteString(path[:i])
		b.WriteString("1")
		path = path[i+j+1:]
	}
}

// plausibleValue satisfies the generated binder for a parameter's type.
func plausibleValue(p *openapi3.Parameter) string {
	if p.Schema != nil && p.Schema.Value != nil && p.Schema.Value.Type != nil {
		switch {
		case p.Schema.Value.Type.Is("integer"), p.Schema.Value.Type.Is("number"):
			return "1"
		case p.Schema.Value.Type.Is("boolean"):
			return "true"
		}
		if len(p.Schema.Value.Enum) > 0 {
			if s, ok := p.Schema.Value.Enum[0].(string); ok {
				return s
			}
		}
	}
	return "x"
}

// plausibleBody returns a body the generated binder accepts for the first
// declared media type: an empty JSON object or array, or a short text body.
func plausibleBody(rb *openapi3.RequestBodyRef) (*strings.Reader, string) {
	if rb == nil || rb.Value == nil {
		return strings.NewReader(""), ""
	}
	types := make([]string, 0, len(rb.Value.Content))
	for mt := range rb.Value.Content {
		types = append(types, mt)
	}
	sort.Strings(types)
	for _, mt := range types {
		if mt == "application/json" || strings.HasSuffix(mt, "+json") {
			schema := rb.Value.Content[mt].Schema
			if schema != nil && schema.Value != nil && schema.Value.Type != nil &&
				schema.Value.Type.Is("array") {
				return strings.NewReader("[]"), mt
			}
			return strings.NewReader("{}"), mt
		}
	}
	if len(types) == 0 {
		return strings.NewReader(""), ""
	}
	return strings.NewReader("x"), types[0]
}

// sameBody compares JSON bodies structurally and anything else byte for byte.
func sameBody(a, b []byte) bool {
	var x, y any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return string(a) == string(b)
	}
	xb, _ := json.Marshal(x)
	yb, _ := json.Marshal(y)
	return string(xb) == string(yb)
}
