package app

import (
	"bytes"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/go-chi/chi/v5"

	accesshttp "github.com/weaveplatform/artifactweave/internal/access/adapters/http"
	operationshttp "github.com/weaveplatform/artifactweave/internal/operations/adapters/http"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/repopath"
)

// This ledger joins the served specs, the implementation/status inventory and
// the real mounted router. Updating it is explicit; CI rejects stale evidence.
// The prose policies are reviewed conclusions, not guesses from operation names.
type apiReviewOperation struct {
	Route        string   `json:"route"`
	Spec         string   `json:"spec,omitempty"`
	OperationID  string   `json:"operation_id,omitempty"`
	State        string   `json:"state"`
	Contract     string   `json:"contract,omitempty"`
	Handler      string   `json:"handler"`
	Calls        []string `json:"direct_calls,omitempty"`
	Family       string   `json:"review_family"`
	Effects      string   `json:"effects"`
	Retry        string   `json:"retry"`
	Admission    string   `json:"admission"`
	PageControls []string `json:"declared_page_controls,omitempty"`
	Collections  []string `json:"response_collections,omitempty"`
	Pagination   string   `json:"pagination_execution"`
	Evidence     []string `json:"evidence"`
	// classes is set for a spec operation, and apiReviewDerive takes retry,
	// admission and pagination_execution from it; a hand-written alias has
	// none and keeps the route heuristics.
	classes *apiReviewClasses
}

type apiReviewHandler struct {
	Source string
	Calls  []string
}

func TestAccAPIReliabilityLedger(t *testing.T) {
	root := repopath.Root(t)
	handlers := apiReviewHandlers(t)
	stubbed := stubbedHandwritten(t)
	entries := map[string]apiReviewOperation{}
	for _, spec := range specFiles {
		doc := loadSpec(t, spec)
		for path, item := range doc.Paths.Map() {
			for method, op := range item.Operations() {
				route := method + " " + doc.Servers[0].URL + path
				e := apiReviewOperation{
					Route:       route,
					Spec:        spec,
					OperationID: op.OperationID,
					Contract:    op.Description,
					classes:     apiReviewClassesOf(item, op),
				}
				handwritten, _ := op.Extensions["x-handwritten"].(bool)
				h, hasHandler := handlers[strings.TrimSuffix(spec, ".openapi.yaml")+":"+strings.ToLower(op.OperationID)]
				switch {
				case stubbed[route]:
					e.State, e.Handler = "stub: 501", handwrittenStubHandler
				case handwritten:
					e.State = "partial: native dispatch; supported modes follow the contract"
					e.Handler = "internal/app/router.go: NewRouter -> protocol/handwritten route"
				case implemented[route] && hasHandler:
					e.State, e.Handler, e.Calls = "implemented", h.Source, h.Calls
					if apiReviewPartial(op) {
						e.State = "partial: handler enforces the contract's limitations"
					}
				case implemented[route]:
					e.State = "partial: handwritten override of generated operation"
					e.Handler = "internal/app/router.go: handwritten routes precede generated handlers"
				default:
					e.State = "stub: 501"
					e.Handler = "internal/platform/gen/" + strings.TrimSuffix(
						spec,
						".openapi.yaml",
					) + "/unimplemented.gen.go"
				}
				// The spec's tier is the served contract's own account of the
				// operation; TestAccUnimplementedOperationsAnswer501 holds
				// implemented and stubbed to what the router serves (#1328,
				// #1386). Many generated stubs carry no tier, so only a
				// hand-written one must carry x-tier: stub.
				tier, _ := op.Extensions["x-tier"].(string)
				switch {
				case tier == "stub" && (implemented[route] || handwritten && !stubbed[route]):
					t.Errorf("%s (%s) is served, but %s tiers it x-tier: stub",
						route, op.OperationID, spec)
				case stubbed[route] && tier != "stub":
					t.Errorf(
						"%s (%s) answers 501 from handwrittenStub, but %s does not tier it x-tier: stub",
						route,
						op.OperationID,
						spec,
					)
				}
				for _, p := range append(append(openapi3.Parameters{}, item.Parameters...), op.Parameters...) {
					if pageControl(p.Value.Name) {
						e.PageControls = append(
							e.PageControls,
							p.Value.In+" "+p.Value.Name+": "+p.Value.Description,
						)
					}
				}
				for status, response := range op.Responses.Map() {
					if !strings.HasPrefix(status, "2") {
						continue
					}
					for media, content := range response.Value.Content {
						if content.Schema != nil {
							apiReviewCollections(
								status+" "+media,
								content.Schema.Value,
								map[*openapi3.Schema]bool{},
								&e.Collections,
							)
						}
					}
				}
				e.PageControls, e.Collections = sortedReview(
					e.PageControls,
				), sortedReview(
					e.Collections,
				)
				entries[route] = e
			}
		}
	}
	// Include every production alias/dispatch route, including native protocols
	// absent from the seven generated contracts. Do not mount test-only pkgtest.
	for _, router := range []chi.Routes{NewRouter(RouterConfig{}).(chi.Routes), NewRouter(nativeRouteInventoryConfig()).(chi.Routes)} {
		err := chi.Walk(
			router,
			func(method, path string, handler http.Handler, _ ...func(http.Handler) http.Handler) error {
				route := method + " " + path
				if _, exists := entries[route]; exists {
					return nil
				}
				fn := runtime.FuncForPC(reflect.ValueOf(handler).Pointer())
				file, _ := fn.FileLine(fn.Entry())
				if file == "<autogenerated>" {
					// Method-value wrappers have no source position; retain their real
					// symbol and the router that mounts them instead of an OS path.
					file = filepath.Join(root, "internal/app/router.go")
				}
				rel, err := filepath.Rel(root, file)
				if err != nil {
					return err
				}
				if strings.Contains(filepath.ToSlash(rel), "internal/platform/gen/") {
					return fmt.Errorf("generated route missing from specs: %s", route)
				}
				if stubbed[route] {
					entries[route] = apiReviewOperation{
						Route:   route,
						State:   "stub: 501",
						Handler: handwrittenStubHandler,
					}
					return nil
				}
				entries[route] = apiReviewOperation{
					Route: route,
					State: "partial: mounted handwritten dispatch; may refuse unsupported paths or modes",
					Handler: filepath.ToSlash(
						rel,
					) + ": " + strings.TrimPrefix(
						fn.Name(),
						"github.com/weaveplatform/artifactweave/",
					),
				}
				return nil
			},
		)
		if err != nil {
			t.Fatal(err)
		}
	}
	out := make([]apiReviewOperation, 0, len(entries))
	for _, e := range entries {
		apiReviewPolicy(&e)
		out = append(out, e)
	}
	apiReviewCheckComplete(t, out)
	apiReviewP15Stubs(t, out)
	slices.SortFunc(
		out,
		func(a, b apiReviewOperation) int { return strings.Compare(a.Route, b.Route) },
	)
	apiReviewPagedInStore(t, out)
	apiReviewEvidenceExists(t, root, out)
	data, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	data = append(data, '\n')
	path := filepath.Join(root, "docs/research/api-reliability/operations.json")
	if os.Getenv("ARTIFACTWEAVE_UPDATE_API_LEDGER") == "1" {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(data, want) {
		t.Fatal("API reliability ledger is stale: review source changes, then run make api-ledger")
	}
	t.Logf(
		"retained %d operations/aliases from %d specs and the production router",
		len(out),
		len(specFiles),
	)
}

// apiReviewP15Stubs pins the P15 operation inventory and the receiving
// phases of the Distribution operations P15 leaves unimplemented.
func apiReviewP15Stubs(t *testing.T, ops []apiReviewOperation) {
	t.Helper()
	retained := make(map[string]string, len(distributionRetained))
	for _, op := range distributionRetained {
		retained[op.route] = op.phase
	}
	var total, stubbed int
	for _, op := range ops {
		_, path, _ := strings.Cut(op.Route, " ")
		switch {
		case op.Spec == "distribution.openapi.yaml":
		case op.Spec == "artifactory.openapi.yaml" && (strings.HasPrefix(path, "/artifactory/api/release/") ||
			strings.HasPrefix(path, "/artifactory/api/v1/bundle/retention/") ||
			strings.HasPrefix(path, "/artifactory/api/security/keys/trusted")):
		default:
			continue
		}
		total++
		if op.State == "stub: 501" {
			stubbed++
		}
		phase := retained[op.Route]
		if phase == "" {
			if op.State == "stub: 501" {
				t.Errorf("P15 operation %s is still stubbed", op.Route)
			}
			continue
		}
		if op.State != "stub: 501" || !strings.Contains(op.Contract, phase) {
			t.Errorf("P15 retained operation %s has state %q and contract %q, want a 501 with its receiving phase",
				op.Route, op.State, op.Contract)
		}
	}
	if total != 78 || stubbed != 15 {
		t.Errorf("P15 operation inventory has %d operations and %d stubs, want 78 and 15", total, stubbed)
	}
}

// handwrittenStubHandler is the ledger's handler for a route that
// stubbedHandwritten lists.
const handwrittenStubHandler = "internal/app/router.go: handwrittenStub"

func apiReviewPartial(op *openapi3.Operation) bool {
	text := strings.ToLower(op.Description)
	for _, limitation := range []string{"not implemented", "not supported", "unsupported", "ignored", "answers 501", "local repositories only", "requires opt-in"} {
		if strings.Contains(text, limitation) {
			return true
		}
	}
	return false
}

func sortedReview(in []string) []string { sort.Strings(in); return slices.Compact(in) }

// pageControl reports a parameter that pages a list by its name: the
// ledger records it, and the principles guard takes an operation with one
// that answers an array for a collection.
func pageControl(name string) bool {
	name = strings.ToLower(name)
	return strings.Contains(name, "page") || strings.Contains(name, "cursor") ||
		strings.Contains(name, "offset") ||
		slices.Contains(
			[]string{"limit", "start_pos", "num_of_rows", "n", "last", "$skip", "$top"},
			name,
		)
}

func apiReviewHandlers(t *testing.T) map[string]apiReviewHandler {
	t.Helper()
	// The operations' handler methods live in the modules' HTTP adapters and
	// in the ecosystems' http packages, named by their paths from the
	// repository root; the router declares none, it only mounts them.
	root := repopath.Root(t)
	var files []string
	for _, dir := range []string{
		"internal/access/adapters/http",
		"internal/access/adapters/http/scim",
		"internal/artifacts/adapters/http",
		"internal/artifacts/ecosystem/*/http",
		"internal/configuration/adapters/http",
		"internal/evidence/adapters/http",
		"internal/federation/adapters/http",
		"internal/gateway/onemodel",
		"internal/notifications/adapters/http",
		"internal/operations/adapters/http",
		"internal/releases/adapters/http",
		"internal/retention/adapters/http",
		"internal/workers/adapters/http",
	} {
		found, err := filepath.Glob(filepath.Join(root, dir, "*.go"))
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, found...)
	}
	// The artifactory spec's operations are split over partials, which the
	// router's composites embed; each receiver keys its handlers by its spec.
	specOf := map[string]string{
		"ArtifactoryAPI":       "artifactory",
		"MetricsAPI":           "artifactory",
		"VCSAPI":               "artifactory",
		"NPMAPI":               "artifactory",
		"DockerAPI":            "artifactory",
		"DebianAPI":            "artifactory",
		"CranAPI":              "artifactory",
		"RPMAPI":               "artifactory",
		"SecurityAPI":          "artifactory",
		"SystemAPI":            "artifactory",
		"HealthAPI":            "artifactory",
		"AccessService":        "access",
		"ProvisioningAPI":      "access",
		"SubscriptionsAPI":     "event",
		"ReplicationAPI":       "artifactory",
		"FederatedAPI":         "artifactory",
		"PackagePoliciesAPI":   "artifactory",
		"ArchivePoliciesAPI":   "artifactory",
		"ArchiveAPI":           "artifactory",
		"ArchivePreviewAPI":    "artifactory",
		"LegacyArchiveRunsAPI": "artifactory",
		"SmartArchiveRunsAPI":  "artifactory",
		"ArchiveRestoreAPI":    "artifactory",
		"EvidenceAPI":          "evidence",
		"Gateway":              "onemodel",
		"GridAPI":              "grid",
		"LifecycleAPI":         "lifecycle",
		"PfedAPI":              "pfed",
		"AccessFederationAPI":  "access",
		"DistributionAPI":      "distribution",
		"ReleaseBundlesAPI":    "artifactory",
		"WorkersAPI":           "worker",
	}
	out := map[string]apiReviewHandler{}
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		rel, err := filepath.Rel(root, file)
		if err != nil {
			t.Fatal(err)
		}
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, file, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv == nil || fn.Body == nil {
				continue
			}
			receiver, ok := fn.Recv.List[0].Type.(*ast.Ident)
			if !ok {
				continue
			}
			spec, ok := specOf[receiver.Name]
			if !ok {
				continue
			}
			var calls []string
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				if call, ok := n.(*ast.CallExpr); ok {
					if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
						calls = append(calls, apiReviewExpr(sel.X)+"."+sel.Sel.Name)
					}
				}
				return true
			})
			out[spec+":"+strings.ToLower(fn.Name.Name)] = apiReviewHandler{
				Source: filepath.ToSlash(rel) + ": " + receiver.Name + "." + fn.Name.Name,
				Calls:  sortedReview(calls),
			}
		}
	}
	return out
}

func apiReviewExpr(expr ast.Expr) string {
	switch e := expr.(type) {
	case *ast.Ident:
		return e.Name
	case *ast.SelectorExpr:
		return apiReviewExpr(e.X) + "." + e.Sel.Name
	case *ast.CallExpr:
		return apiReviewExpr(e.Fun) + "()"
	default:
		return "expression"
	}
}

func apiReviewCollections(
	path string,
	s *openapi3.Schema,
	seen map[*openapi3.Schema]bool,
	out *[]string,
) {
	if s == nil || seen[s] {
		return
	}
	seen[s] = true
	defer delete(seen, s)
	if s.Items != nil {
		*out = append(*out, path+"[]")
		return
	}
	for name, child := range s.Properties {
		apiReviewCollections(path+"."+name, child.Value, seen, out)
	}
	// A read can expose different collections to administrators and public
	// readers. Keep every possible response path in the pagination review.
	for _, alternatives := range []openapi3.SchemaRefs{s.AllOf, s.OneOf, s.AnyOf} {
		for _, child := range alternatives {
			apiReviewCollections(path, child.Value, seen, out)
		}
	}
}

func apiReviewPolicy(e *apiReviewOperation) {
	method, path, _ := strings.Cut(e.Route, " ")
	// The family's sources come first, so the reviewed additions below
	// extend them: assigning them later silently dropped every source an
	// operation appended before it (#1804).
	e.Family, e.Pagination, e.Evidence = apiReviewPersistence(path)
	// A reviewed operation's effects and sources hold however the router
	// serves it, as implemented, partial or a handwritten override; only a
	// stub, which performs no effect, keeps the stub account below.
	served := !strings.HasPrefix(e.State, "stub:")
	cleanupPolicy := false
	cleanupExecution := false
	switch e.OperationID {
	case "getAllPackageCleanupPolicies",
		"createPackageCleanupPolicy",
		"getPackageCleanupPolicy",
		"updatePackageCleanupPolicy",
		"deletePackageCleanupPolicy",
		"enableDisablePackageCleanupPolicy",
		"disableAllCleanupPolicies":
		cleanupPolicy = served
	case "runPackageCleanupPolicy", "stopRunningCleanupPolicy", "stopAllRunningCleanupPolicies":
		cleanupExecution = served
	}
	projectRepository := false
	switch e.OperationID {
	case "getProjectRepositoryStatus",
		"attachRepositoryToProject",
		"unassignProjectFromRepository",
		"shareRepositoryWithAllProjects",
		"unshareRepositoryWithAllProjects",
		"shareRepositoryWithTargetProject",
		"unshareRepositoryWithTargetProject":
		projectRepository = served
	}
	r := &http.Request{Method: method, URL: &url.URL{Path: path}}
	e.Admission = "shared authentication/global/principal; resolved repository/project when applicable; 128 local in-flight; no queue"
	if expensiveRequest(r) {
		e.Admission += "; expensive shared/global/principal rates, 32 local/16 per-principal permits, 2m deadline"
	}
	if strings.Contains(path, "/api/storage/") {
		e.Admission += "; ?list additionally selects expensive policy"
	}
	if operationshttp.HealthRequest(r) {
		e.Admission = "health exemption"
	}
	if accesshttp.APIRecoveryRequest(r) {
		e.Admission = "administrator recovery reserve: 2 concurrent and 60/min per process; 5s deadline"
	}
	if projectRepository {
		e.Admission += "; current platform administration refreshed under the project guard before repository lookup and retained through publication"
	}
	e.Effects = "resource mutation/action; see served contract and handler calls"
	e.Retry = "no key support; reconcile ambiguous completion before retrying"
	switch method {
	case "GET", "HEAD", "OPTIONS":
		e.Effects = "read; downloads may update cache, usage statistics or remote-fetch state"
		e.Retry = "bounded read retry with deadline/backoff and Retry-After; do not send Idempotency-Key"
	case "PUT", "DELETE":
		e.Effects = "resource-addressed write/delete; additional index, retention, audit or lifecycle effects are possible"
		e.Retry = "reconcile the addressed resource; verb alone is not proof of safe retry for every mode"
	}
	if method == http.MethodGet && (path == "/artifactory/api/replication/{repoPath}" || path == "/artifactory/api/replication/*") {
		e.Effects = "read-only current target/repository lifetime and selected-effect history; no sealed credentials, artifact/cache mutation, upstream request or queue admission"
		e.Admission += "; current credential and Read covering the requested subtree refreshed under the shared project guard"
	}
	if method == http.MethodPost && (path == "/artifactory/api/replication/execute/{repoPath}" || path == "/artifactory/api/replication/execute/*") {
		e.Effects = "atomic direction progress, immutable execution linkage, separately sealed one-shot options and reference-only queue admission; no peer I/O during enqueue; explicit push destinations require no saved row and never inherit saved credentials"
		e.Retry = "no Idempotency-Key; each accepted request creates a distinct logical execution; inspect durable status before retrying ambiguous admission"
		e.Admission += "; current repository management and original caller transfer authority before transactionally admitting work"
	}
	if cleanupPolicy {
		if method == "GET" {
			e.Effects = "authorized policy configuration read; optional repository availability projection never rewrites stored criteria"
		} else {
			e.Effects = "atomic policy generation and schedule position publication; create is disabled, enablement is separate, active-run update/delete is refused, and deletion retains run history; ordinary disable retains admitted runs, force-disable requests STOPPING and wakes their work"
			e.Retry = "no Idempotency-Key; reconcile policy state after ambiguous completion; identical configuration/enablement preserves generation and queued position, while edits and disablement fence old queued work"
		}
	}
	if projectRepository {
		if method == "GET" {
			e.Effects = "canonical owner/environment and standard-share snapshot; no upstream credential hydration or source activation"
		} else {
			e.Effects = "atomic repository configuration/binding or standard-share publication; detach retains shares and content; readOnly and the direct modes are a permission ceiling; the proxied modes grant nothing directly and admit project-scoped remote reads; a share in another mode than the existing shares answers 400"
			e.Retry = "no Idempotency-Key; reconcile current status/configuration; a repeated target share answers 409; moving an existing owner requires explicit force; existing keys never change spelling"
		}
		e.Evidence = append(
			e.Evidence,
			"internal/access/core/project/repositories.go",
			"internal/artifacts/core/repos/api.go",
			"test/server/access/project_repository_bindings_test.go",
		)
	}
	if strings.Contains(path, "/move-archives") {
		e.Effects, e.Retry = "CRAN archive move even on GET", "reconcile source/destination; no request deduplication"
	}
	if strings.Contains(path, "/api/build/append/") {
		e.Effects, e.Retry = "append build modules and persist build-info metadata/blob", "optional quoted key: same credential/resource/body, atomic durable receipt, current authorization, 24h retention; otherwise every call appends"
	}
	// The Yum metadata calculation, POST /artifactory/api/yum/{repoKey}, is
	// the one reindex whose path names neither.
	if strings.Contains(path, "/reindex") || strings.Contains(path, "/calculate") ||
		strings.HasPrefix(path, "/artifactory/api/yum/") {
		e.Effects += "; index rebuild/possibly queued work; queue coalescing is not a replay guarantee"
	}
	if path == "/artifactory/api/search/aql" {
		e.Effects, e.Retry = "AQL find reads; items.delete/properties.update also execute through this route", "retry only proven read queries; reconcile actions; no idempotency key"
	}
	if strings.Contains(path, "/api/build/") && method == "DELETE" {
		e.Retry = "latest-run/retention selection can change: reconcile; do not automatically repeat"
	}
	if strings.Contains(path, "/tokens") || strings.Contains(path, "/security/token") ||
		strings.Contains(path, "/oidc/token") {
		if method == "POST" {
			e.Effects, e.Retry = "token issuance/rotation/revocation; secret response", "no replay storage and no key support; reconcile; never blindly repeat issuance/refresh"
		}
	}
	if path == "/distribution/api/v1/maintenance/generate_token/{actionType}" {
		e.Effects = "single-use maintenance token issuance even on GET; secret response; only the token's SHA-256, action and expiry are stored"
	}
	if e.Family == "cleanup-reports" {
		e.Effects = "current-authorized policy/run metadata and saved outcome reads; original project lifetime retained; no artifact deletion, upstream request or restoration of saved execution credentials"
		if e.OperationID == "downloadCleanupPolicyRunReport" {
			e.Effects += "; completed local CSV response marks only reportDownloaded after a final authority refresh"
		}
	}
	if cleanupPolicy {
		e.Evidence = append(e.Evidence, "internal/retention/core/cleanup/policies.go", "test/server/retention/policies_test.go", "internal/app/storetest/cleanup_policies.go")
	}
	if cleanupExecution {
		e.Effects = "atomic STOPPING request and queue wake for durable worker settlement; terminal history retained; policies remain enabled"
		if e.OperationID == "runPackageCleanupPolicy" {
			e.Effects = "atomic integer run/trigger, frozen private policy/caller snapshot, bounded progress and distinct work enqueue, sharing a receipt transaction when keyed; worker performs normal guarded item/trash/index/usage/event deletion; dry-run records selection only"
		}
		e.Evidence = append(e.Evidence,
			"internal/retention/adapters/http/runs.go",
			"internal/retention/adapters/http/idempotency.go",
			"internal/retention/core/cleanup/runs.go",
			"internal/retention/core/cleanup/executor.go",
			"test/server/retention/runs_test.go",
			"internal/app/runtime_schedules_test.go",
		)
	}
	if path == "/artifactory/api/huggingfaceml/{repoKey}/api/artifactweave/migrations/legacy-layout" {
		e.Effects = "administrator-only bounded copy of one legacy revision; atomic item/index publication preserves source bytes/properties/access policy; quiesced writes/configuration required"
		e.Retry = "no key required; repeat the identical mapping with dry_run=true after ambiguous completion: ready permits apply, complete is a no-op; conflicting destinations return 409; reapply never rewinds an advanced ref"
		e.Pagination = "singular migration status; internal cursor scans capped at 1024 tree items and 1024 permission documents; payload verification capped at 16 GiB and streamed"
		e.Evidence = append(
			e.Evidence,
			"internal/artifacts/ecosystem/huggingface/http/migration.go",
			"internal/artifacts/ecosystem/huggingface/http/migration_publish.go",
			"internal/artifacts/ecosystem/huggingface/http/migration_scope_test.go",
			"docs/operations/huggingface-migration.md",
		)
	}
	if method == "POST" && path == "/artifactory/api/bower/{repoKey}/packages" {
		e.Effects = "create immutable repository/name Git registration; virtual routing selects an eligible remote member; duplicate returns native 403"
		e.Retry = "no Idempotency-Key or response replay; repository/name uniqueness prevents duplicates; reconcile registry lookup after ambiguous completion or 403"
		e.Pagination = "singular registration mutation; no collection query"
		e.Evidence = append(
			e.Evidence,
			"internal/artifacts/ecosystem/bower/http/register.go",
			"internal/artifacts/adapters/storetest/bower.go",
		)
	}
	e.Evidence = append(
		e.Evidence,
		"docs/research/decisions/0043-api-reliability.md",
		"internal/app/limits.go",
	)
	if strings.HasPrefix(e.State, "stub:") {
		e.Effects, e.Retry, e.Pagination = "no operation effect; middleware still authenticates/admit-limits", "501 is not transient; do not retry until support changes", "schema-only; no collection query executes"
		if e.Spec == peerSpec {
			// User authentication skips the peer API (peerRequest); its
			// signature check arrives with PEER-03.
			e.Effects = "no operation effect; user authentication skips the peer API, admission still limits"
		}
		e.Evidence = []string{
			e.Handler,
			"internal/app/stub_test.go: TestAccUnimplementedOperationsAnswer501",
		}
	}
	apiReviewDerive(e)
	apiReviewArchiveAdministration(e, method)
	apiReviewArchivePreview(e)
	apiReviewLegacyArchiveRuns(e)
	apiReviewSmartArchiveRuns(e)
	apiReviewArchiveDiscovery(e)
	apiReviewArchiveRestore(e)
	apiReviewNativeLogin(e)
	apiReviewSAMLLogin(e)
	apiReviewOAuthLogin(e)
	apiReviewOAuthLogout(e)
	apiReviewLoggers(e)
	apiReviewLDAPTest(e)
	if served {
		apiReviewSCIM(e)
		apiReviewEvidenceBySubject(e)
		apiReviewGraphQL(e)
	}
	if served && e.OperationID == "reorderLdapSettings" {
		e.Effects = "validate and save the complete LDAP connection order in one guarded transaction; login and group synchronization use the committed order"
		e.Admission += "; current platform administrator required under the administration guard"
		e.Evidence = append(e.Evidence, "internal/access/core/ldap/order.go", "test/server/access/ldap_reorder_test.go")
	}
	apiReviewLDAPGroups(e)
	apiReviewCleanupObservation(e)
	apiReviewCleanupCoordination(e)
	if served && e.OperationID == "getOpenMetricsForDistribution" {
		e.Family = "instance-metrics"
		e.Effects = "authorized scrape reads process-lifetime release and distribution metrics"
		e.Evidence = []string{
			e.Handler,
			"internal/releases/metrics.go",
			"internal/releases/adapters/http/metrics.go",
			"internal/app/distribution_metrics_test.go",
			"internal/app/limits_operations_test.go: TestAccAPILimitTelemetryClass",
			"docs/research/41-open-metrics-7x.md",
		}
	}
	if served && e.OperationID == "getOpenMetricsForArtifactory" {
		e.Family = "instance-metrics"
		e.Effects = "authorized telemetry collection reads work-queue statistics when enabled"
		e.Evidence = []string{
			e.Handler,
			"internal/platform/observe/observe.go",
			"internal/platform/httpkit/middleware/metrics.go",
			"internal/app/limits.go",
			"internal/app/metrics_test.go: TestAccMetricsExposition",
			"docs/research/decisions/0043-api-reliability.md",
		}
	}
	if served && e.OperationID == "getNamespace" {
		e.Effects = "read the persisted archive namespace"
		e.Admission += "; platform administrator required before namespace lookup"
		e.Evidence = append(e.Evidence,
			"internal/platform/store/sql/instance.go",
			"internal/app/archive_namespace_test.go: TestAccArchiveNamespaceOverStores",
		)
	}
	if cleanupPolicy {
		e.Admission += "; current platform/project administration refreshed under the project guard before disclosure/publication; project administrators require own-project collection filter"
	}
	if cleanupExecution {
		e.Admission += "; current platform/project administration under the project guard; force-stop-all requires platform administration"
		if e.OperationID == "runPackageCleanupPolicy" {
			e.Retry += "; optional key replays the committed integer trigger under current policy/project authority; dryRun participates in the fingerprint; unkeyed admissions remain distinct"
		}
	}
}

// apiReviewEvidenceBySubject states what the create for a file and the read
// by subject do (#2767): the generic rows would say a read may update a
// cache or statistics, which this one never does, and would not say that
// the create's three writes are one transaction.
func apiReviewEvidenceBySubject(e *apiReviewOperation) {
	method, path, _ := strings.Cut(e.Route, " ")
	if path == "/evidence/api/v1/evidence-search" || strings.HasPrefix(path, "/evidence/api/v1/evidence-by-id/") {
		if !strings.HasPrefix(e.State, "stub:") {
			// The search and the read by id (#2772) read more than the
			// records: what each shown subject's path holds now, and with
			// include the signed files.
			e.Effects = "read of the evidence records, of what each subject's path holds now and, with include, of the signed " +
				"documents; no write, cache, statistics or upstream request"
		}
		return
	}
	if path == "/evidence/api/v1/evidence/prepare" {
		// The statement preparation (#2771): a POST that writes nothing,
		// which the generic row would call a change.
		e.Effects = "read of the subject's item, found by its path, as a package version's lead file, as a build run's " +
			"document or as an entity's placeholder, and of the attachment's item; no write, cache, statistics or upstream request"
		e.Retry = "safe to repeat: nothing is stored, and each answer carries the time it was made"
		return
	}
	if method == http.MethodDelete && strings.HasPrefix(path, "/evidence/api/v1/evidence/") {
		// The revocation (#2773): a DELETE that deletes nothing, which
		// the generic row would call a removal.
		e.Effects = "one transaction: the caller's authority read again, then each active record the selector names marked " +
			"revoked and the revocation written onto its evidence file, together or not at all; no file, attachment or record is removed"
		e.Retry = "safe to repeat: evidence already revoked keeps its first revocation and the answer is 204 again; " +
			"the 503 REVOCATION_NOT_PROPAGATED changed nothing and names a Retry-After"
		return
	}
	if strings.HasPrefix(path, "/evidence/api/v1/entity/") {
		apiReviewEvidenceByEntity(e, method)
		return
	}
	if !strings.HasPrefix(path, "/evidence/api/v1/subject/") {
		return
	}
	switch method {
	case http.MethodGet, http.MethodHead:
		e.Effects = "read of the subject's item and of the evidence records of its current content; no cache, statistics or upstream request"
	case http.MethodPost:
		e.Effects = "one transaction: the caller's authority read again, the subject's row locked and its digest " +
			"compared, then the evidence file, a copied attachment and the record written together or not at all; a byte-identical " +
			"document on the subject answers 409 while it is active and, once revoked, is made active again with this upload's verdict " +
			"and nothing stored twice"
		e.Admission += "; request body bounded by the 16 MiB evidence limit, not the management limit"
	}
}

// apiReviewEvidenceByEntity states what the entity routes do (#2774): what
// the subject routes do about the file an entity stands for, and for a
// free entity the placeholder a create may store with it.
func apiReviewEvidenceByEntity(e *apiReviewOperation, method string) {
	switch method {
	case http.MethodGet, http.MethodHead:
		e.Effects = "read of the evidence records of the entity's current content, after a reserved type's id is resolved to its file; " +
			"no cache, statistics or upstream request"
	case http.MethodPost:
		e.Effects = "one transaction: the caller's authority read again, a free entity's placeholder file stored when it is absent, " +
			"the subject's row locked and its digest compared, then the evidence file, a copied attachment and the record written " +
			"together or not at all; the transaction is run once more when another create stored the placeholder first; a " +
			"byte-identical document answers 409 while it is active and is made active again once revoked"
		e.Admission += "; request body bounded by the 16 MiB evidence limit, not the management limit"
	case http.MethodDelete:
		e.Effects = "one transaction: the caller's authority read again, then each active record of the entity with the evidence name " +
			"marked revoked and the revocation written onto its evidence file, together or not at all; no file, attachment, " +
			"placeholder or record is removed"
		e.Retry = "safe to repeat: evidence already revoked keeps its first revocation and the answer is 204 again; " +
			"the 503 REVOCATION_NOT_PROPAGATED changed nothing and names a Retry-After"
	}
}

// apiReviewGraphQL states what the GraphQL query does (#2778): a POST that
// writes nothing, which the generic row would call a change, and whose
// cost the query chooses within the gateway's limits.
func apiReviewGraphQL(e *apiReviewOperation) {
	if e.OperationID != "querySupergraph" {
		return
	}
	e.Effects = "read of the evidence records and of what each subject's path holds now; of the signed documents, the trusted keys " +
		"and a count of every matching record only when the query selects them; no write, cache, statistics or upstream request"
	e.Admission += "; credentials required also where anonymous access is on; request body bounded at 1 MiB, the query at 64 KiB, " +
		"fifteen fields deep and 500 selections"
}

// apiReviewSCIM states what a SCIM write of one user does beyond the
// resource it addresses (research 45, "Deactivation, deletion and
// membership change"): the generic PUT and DELETE text would hide that a
// deactivation is a revocation.
func apiReviewSCIM(e *apiReviewOperation) {
	apiReviewSCIMRetry(e)
	switch e.OperationID {
	case "patchScimUser", "updateScimUser":
		e.Effects = "guarded user write, all or none; a change to inactive deletes the user's tokens in the same transaction and ends " +
			"its browser sessions and approvals once that transaction commits; a change back to active restores none"
	case "deleteScimUser":
		e.Effects = "guarded delete of the user with its memberships; deletes the user's tokens in the same transaction and ends " +
			"its browser sessions and approvals once that transaction commits"
	default:
		return
	}
	e.Evidence = append(e.Evidence,
		"internal/access/core/session/sso.go",
		"test/server/access/scim_revocation_test.go",
	)
}

// apiReviewSCIMRetry states, for each SCIM write, what an identical repeat
// answers (research 45, "Replay, concurrency and conflicts"): the class
// text says only that the answer may differ, and a provisioning client's
// retry needs to know that a 409 or a 404 is its own first request having
// succeeded. The identifier is the declared x-idempotency-natural one.
func apiReviewSCIMRetry(e *apiReviewOperation) {
	repeat, ok := map[string]string{
		"createScimUser": "a repeat answers 409 and changes nothing, in any letter case of the name; of concurrent creates of one name " +
			"exactly one answers 201",
		"createScimGroup": "a repeat answers 409 and changes nothing; of concurrent creates of one name exactly one answers 201",
		"updateScimUser":  "a repeat answers 200 with the same user and changes nothing",
		"patchScimUser":   "a repeat answers 200 with the same user and changes nothing",
		"deleteScimUser":  "a repeat answers 404 and changes nothing",
		"updateScimGroup": "a repeat answers 200 with the same members and changes nothing",
		"patchScimGroup": "a repeat answers 204 and changes nothing: a member is added once, and removing one who is no member " +
			"removes nobody",
		"deleteScimGroup": "a repeat answers 404 and changes nothing",
	}[e.OperationID]
	if !ok || e.classes == nil {
		return
	}
	e.Retry = e.classes.retryClass() + ": " + repeat +
		"; concurrent writes to one resource take effect in a serial order; do not send Idempotency-Key, which answers 400"
	e.Evidence = append(e.Evidence, "test/server/access/scim_replay_test.go", "test/server/access/scim_concurrency_test.go")
}

func apiReviewArchiveAdministration(e *apiReviewOperation, method string) {
	const source = "internal/retention/adapters/http/archive_policies.go: ArchivePoliciesAPI."
	if !strings.HasPrefix(e.Handler, source) {
		return
	}
	if method == http.MethodGet {
		e.Effects = "read policy configuration and any requested run state within the authorized family and scope"
	} else {
		e.Effects = "write policy configuration within the authorized family and scope; deletion retains executions and archived content"
	}
	e.Admission += "; current policy administration refreshed under the project guard"
	e.Evidence = append(e.Evidence,
		"internal/retention/adapters/http/archive_policies.go",
		"internal/retention/core/archive/policies.go",
		"internal/retention/adapters/sql/archive.go",
		"test/server/retention/archive_policies_test.go",
	)
}

func apiReviewArchivePreview(e *apiReviewOperation) {
	if e.State != "implemented" {
		return
	}
	switch e.OperationID {
	case "convertSearchCriteriaToAql":
		e.Effects = "pure form-to-AQL conversion with exact path matching requirements; no repository or blob access"
		e.Pagination = "one form and one AQL string"
	case "previewArchivePolicyByModel":
		e.Effects = "read-only hot metadata selection and byte estimate; no policy, execution, archive record or blob changes"
		e.Pagination = "one count and size estimate; AQL file query and bounded package index pages"
	default:
		return
	}
	e.Family = "archive-policy-selection"
	e.Admission += "; platform administrator required"
	e.Evidence = []string{
		"internal/retention/adapters/http/archive_preview.go",
		"internal/retention/core/archive/artifact_form.go",
		"internal/retention/core/archive/selection.go",
		"internal/retention/core/archive/package_selection.go",
		"internal/artifacts/core/search/archive.go",
		"internal/app/archive_preview_test.go: TestAccArchivePreviewOverStores",
		"docs/research/decisions/0043-api-reliability.md",
		"internal/app/limits.go",
	}
}

func apiReviewLegacyArchiveRuns(e *apiReviewOperation) {
	if e.State != "implemented" {
		return
	}
	switch e.OperationID {
	case "previewArchivePolicyByKey":
		e.Effects = "read the saved legacy policy and estimate its hot selection in one authorized transaction"
		e.Pagination = "one count and size estimate"
		e.Evidence = append(e.Evidence, "internal/retention/core/archive/legacy_preview.go")
	case "getArchivePolicyStatus":
		e.Effects = "read only legacy archive executions; inclusive millisecond start window and literal key substring applied before metadata paging"
		e.Pagination = "complete array in newest execution order from bounded store pages"
		e.Evidence = append(e.Evidence, "internal/retention/core/archive/legacy_history.go")
	case "runArchivePolicy":
		e.Effects = "admit and queue a durable legacy archive run; acknowledge without moving bytes in the request"
		e.Retry += "; keyed replay confirms the original admission under current administration and the same policy lifetime"
		e.Evidence = append(e.Evidence,
			"internal/retention/adapters/http/legacy_archive_idempotency.go",
			"test/server/artifacts/keyed_operations_test.go: TestAccKeyedOperationsReplayOnce",
		)
	case "stopArchivePolicy":
		e.Effects = "persist cooperative stop intent; the current unit can finish before the worker settles"
		e.Evidence = append(e.Evidence, "internal/retention/core/archive/stop.go")
	default:
		return
	}
	e.Family = "legacy-archive-runs"
	e.Admission += "; current platform administration refreshed under the project guard"
	e.Evidence = append(e.Evidence, "internal/app/archive_legacy_runs_test.go: TestAccLegacyArchiveRunRoutes")
}

func apiReviewSmartArchiveRuns(e *apiReviewOperation) {
	if e.State != "implemented" {
		return
	}
	switch e.OperationID {
	case "runSmartArchivingPolicy":
		e.Effects = "admit a real or dry smart archive run by policy scope and return its durable trigger ID"
		e.Retry += "; keyed replay confirms the original policy lifetime and trigger ID behind current administration"
		e.Evidence = append(e.Evidence,
			"internal/retention/adapters/http/smart_archive_idempotency.go",
			"test/server/artifacts/keyed_operations_test.go: TestAccKeyedOperationsReplayOnce",
		)
	case "stopRunningSmartArchivingPolicy":
		e.Effects = "persist stop intent for one authorized smart archive run; its current package version can finish"
		e.Evidence = append(e.Evidence, "internal/retention/core/archive/stop.go")
	case "stopAllRunningSmartArchivingPolicies":
		e.Effects = "persist cooperative stop intent for active global smart archive runs in one guarded transaction"
		e.Evidence = append(e.Evidence, "internal/retention/core/archive/stop.go")
	case "disableAllSmartArchivingPolicies":
		e.Effects = "disable global smart policies and their schedule positions in one guarded transaction; admitted runs continue"
		e.Evidence = append(e.Evidence, "internal/retention/core/archive/policies.go")
	case "viewSmartArchivingPolicyRunSummaryReport":
		e.Effects = "read one smart archive execution and its admitted policy; return committed version totals and logical bytes"
		e.Evidence = append(e.Evidence, "internal/retention/core/archive/smart_reports.go", "internal/app/archive_smart_runs_test.go: TestAccSmartArchiveRunRoutes")
	case "downloadSmartArchivingPolicyRunReport":
		e.Effects = "stream the matching finished smart archive run's saved version outcomes; no report mutation"
		e.Pagination = "complete CSV streamed from bounded ordinal pages; reauthorize the original run scope for every page"
		e.Evidence = append(e.Evidence, "internal/retention/core/archive/smart_reports.go",
			"internal/retention/adapters/http/smart_archive_csv.go",
			"internal/app/archive_smart_runs_test.go: TestAccSmartArchiveRunRoutes",
		)
	default:
		return
	}
	e.Family = "smart-archive-runs"
	e.Admission += "; current policy or run administration checked under the project guard"
	e.Evidence = append(e.Evidence, "test/server/retention/smart_archive_runs_test.go: TestAccSmartArchiveControlRoutes")
	if e.OperationID == "viewSmartArchivingPolicyRunSummaryReport" || e.OperationID == "downloadSmartArchivingPolicyRunReport" {
		e.Evidence = append(e.Evidence, "test/server/retention/smart_archive_report_scope_test.go: TestAccSmartArchiveReportScopes")
	}
}

func apiReviewArchiveDiscovery(e *apiReviewOperation) {
	if e.OperationID != "searchArchives" {
		return
	}
	e.Handler = "internal/artifacts/adapters/http/archived_aql.go: ArtifactoryAPI.searchArchivedAQL"
	e.Family = "archive-discovery"
	e.Effects = "read archived item metadata without hot item or blob access"
	e.Admission += "; current platform administration required"
	e.Pagination = "native; archive-discovery: ID-ordered metadata pages, AQL offset and limit, capped custom sort results"
	e.Evidence = []string{
		"internal/artifacts/adapters/http/archived_aql.go",
		"internal/artifacts/core/search/archived_aql.go",
		"internal/artifacts/adapters/sql/archived.go",
		"internal/app/archive_search_test.go: TestAccArchivedDiscoveryOverStores",
		"docs/research/decisions/0043-api-reliability.md",
		"internal/app/limits.go",
	}
}

// The read-only peer POST has no configuration/content effect. Current
// membership and the signed transport, rather than user credentials, guard it.
func apiReviewCleanupObservation(e *apiReviewOperation) {
	if strings.HasPrefix(e.State, "stub:") || e.OperationID != "observeRepositoryDownloads" {
		return
	}
	e.Family = "federated-cleanup-observation"
	e.Effects = "read-only bounded metadata observation; no artifact, policy, or cleanup-run mutation; current reciprocal membership and grant checked under the repository lifetime fence"
	e.Retry = "safe read with a fresh challenge; cleanup makes one attempt per member and retains content on unavailable or unverifiable evidence"
	e.Pagination = "one explicit batch of 1–64 logical versions; no file or blob traversal cursor; missing versions are unavailable; bounded reply body"
	e.Admission += "; paired request-bound signature, current federation grant and enabled reciprocal repository membership"
	e.Evidence = append(
		e.Evidence,
		"internal/federation/adapters/peer/cleanup.go",
		"internal/federation/core/cleanup/receiver.go",
		"internal/federation/adapters/peer/cleanup_test.go",
		"test/peers/federated_cleanup_test.go",
	)
}

// apiReviewLDAPTest: the connection test (#1833) asks the directory and
// stores nothing, so the generic POST row would misdescribe it.
func apiReviewLDAPTest(e *apiReviewOperation) {
	if e.State != "implemented" || e.OperationID != "testLdapConnection" {
		return
	}
	e.Effects = "no persisted effect: after the administrator recheck in one guarded transaction, one connect, TLS handshake, manager bind and base read against the directory outside any metadata transaction; a stored connection's sealed manager password is used only for the same key, URL and manager DN"
	e.Admission += "; directory I/O bounded by 10s connect and 15s per-operation deadlines and the request context"
	e.Evidence = append(e.Evidence,
		"internal/access/core/ldap/testconn.go",
		"internal/access/adapters/ldap/client.go",
		"test/server/access/ldap_login_test.go",
	)
}

// apiReviewLDAPGroups: the group search, refresh and Create a Group's
// import (#1834) ask the directory between guarded transactions, so the
// generic POST rows would misdescribe them.
func apiReviewLDAPGroups(e *apiReviewOperation) {
	if e.State != "implemented" {
		return
	}
	const directory = "; directory I/O outside any metadata transaction, bounded by 10s connect and 15s per-operation deadlines and the request context"
	switch e.OperationID {
	case "searchLdapGroups":
		e.Effects = "no persisted effect: the settings are read in one guarded transaction, the directory is searched outside it, and each group's status is read in a second"
	case "refreshLdapGroupSettings":
		e.Effects = "groups imported or refreshed and ldap-realm memberships replaced, all in one guarded transaction that first rechecks every connection's and group setting's revision against those the directory was asked through; a change in between publishes nothing"
	case "createGroup", "replaceGroup":
		e.Effects += "; with import_from_ldap_group_setting the directory is asked first and the group stored only while the setting's snapshot revision is unchanged"
	default:
		return
	}
	e.Admission += directory
	e.Evidence = append(e.Evidence,
		"internal/access/core/ldap/sync.go",
		"internal/access/adapters/ldap/groups.go",
		"test/server/access/ldap_groups_test.go",
	)
}

func apiReviewLoggers(e *apiReviewOperation) {
	if e.State != "implemented" {
		return
	}
	switch e.OperationID {
	case "setLoggerDebugLevels":
		e.Effects = "one process-local 1-100-name temporary level session over actual structured loggers; no persistence; expiry and shutdown restore the current original baseline"
		e.Retry += "; inspect the current level after ambiguous completion; an active session refuses POST with 400, so replace using DELETE then POST"
	case "deleteLoggerDebugLevels":
		e.Effects = "clear the process-local temporary logger session, restore current original handler decisions and join its timer callback; no-op when idle"
	case "getLoggerDebugLevel":
		e.Effects = "read the effective process-local logger level; unknown names return the root level; no logger registration or persistent state"
	default:
		return
	}
	e.Admission += "; module operation refuses an enclosing metadata transaction before logger locks or runtime effects"
	e.Admission += "; current credential and administrator refreshed under the project guard before logger publication/read"
	e.Evidence = []string{
		"internal/configuration/adapters/http/loggers.go",
		"internal/configuration/core/system/loggers.go",
		"internal/configuration/module.go",
		"internal/platform/logging/levels.go",
		"internal/app/loggers_test.go",
		"docs/research/decisions/0043-api-reliability.md",
		"internal/app/limits.go",
	}
}

// apiReviewClasses are the classes decision 0043 has a spec operation
// declare, read as the guard reads them. A class the operation does not
// declare yet, or still holds as TODO(author), is empty.
type apiReviewClasses struct {
	idempotency, reason, cost, pagination string
	natural, expensiveQuery               []string
	position, size, next                  string
	// keyAccepted: the operation references the shared IdempotencyKey, so
	// the server honors a key there; a key elsewhere answers 400.
	keyAccepted bool
}

func apiReviewClassesOf(item *openapi3.PathItem, op *openapi3.Operation) *apiReviewClasses {
	value := func(name string, allowed []string) string {
		v, _ := op.Extensions[name].(string)
		if slices.Contains(allowed, v) {
			return v
		}
		return ""
	}
	c := &apiReviewClasses{
		idempotency: value("x-idempotency", idempotencyClasses),
		reason:      value("x-idempotency-reason", idempotencyReasons),
		cost:        value("x-cost", costClasses),
		pagination:  value("x-pagination", paginationClasses),
	}
	c.natural, _ = stringList(op.Extensions["x-idempotency-natural"])
	c.expensiveQuery, _ = stringList(op.Extensions["x-cost-expensive-query"])
	c.next, _ = op.Extensions["x-pagination-next"].(string)
	if m, ok := op.Extensions["x-pagination-parameters"].(map[string]any); ok {
		c.position, _ = m["position"].(string)
		c.size, _ = m["size"].(string)
	}
	for _, p := range append(append(openapi3.Parameters{}, item.Parameters...), op.Parameters...) {
		if p.Ref == sharedIdempotencyKey {
			c.keyAccepted = true
		}
	}
	return c
}

// The ledger's reading of each idempotency reason (decision 0043,
// "Idempotency classes"): what a client does instead of retrying.
var apiReviewNoneRetry = map[string]string{
	"secret-response":         "the answer carries a credential no replay stores; never blindly repeat; list credentials and revoke any not received",
	"protocol-reconciliation": "reconcile through the protocol's own identifiers and status operations; its clients send no key",
	"external-effect":         "the effect reaches another service, peer, upstream or the file system and cannot roll back; reconcile before repeating",
	"read-or-write":           "retry proven reads only; reconcile writes",
	"record-reconciliation":   "each call adds a record or reverses the newest; read the records before repeating",
}

// apiReviewDerive takes retry, admission and pagination_execution from the
// operation's declared classes, class by class, in place of the route
// heuristics apiReviewPolicy applied, so the ledger states what the spec
// declares and admission, the key gate and paging will read. A class not
// declared yet leaves its heuristic as it was. The persistence family's
// execution text stays beside a collection's class, since the class says
// how the wire pages, not how the store executes it.
func apiReviewDerive(e *apiReviewOperation) {
	c := e.classes
	if c == nil {
		return
	}
	stub := strings.HasPrefix(e.State, "stub:")
	if text := c.admissionText(); text != "" {
		// A stub is admitted like any operation before it answers 501.
		e.Admission = text
	}
	if class := c.retryClass(); class != "" {
		if stub {
			e.Retry += "; intended " + class
		} else {
			e.Retry = class + ": " + c.retryText()
		}
	}
	switch {
	case stub && c.pagination != "":
		e.Pagination += "; declared " + c.pagination
	case stub:
	case c.pagination == "complete":
		e.Pagination = c.pagingText() + ", " + apiReviewCompleteText(e) + "; " +
			e.Family + ": " + e.Pagination
		if apiReviewStreams(e) {
			e.Evidence = append(e.Evidence, "internal/platform/httpkit/stream.go")
		}
	case c.pagination != "":
		e.Pagination = c.pagingText() + "; " + e.Family + ": " + e.Pagination
	case c.idempotency != "" || c.cost != "":
		// A classified operation without x-pagination is not a collection
		// (the guard holds the ones a schema shows).
		e.Pagination = "not a collection"
	}
}

// apiReviewStreams reports an operation whose handler writes its list
// from store pages as it reads them: it hands the pages to
// httpkit.StreamList (decision 0043, "Streaming complete lists").
func apiReviewStreams(e *apiReviewOperation) bool {
	_, handwritten := apiReviewHandwrittenStreams[e.Route]
	return handwritten || slices.Contains(e.Calls, "httpkit.StreamList")
}

// apiReviewHandwrittenStreams are the handwritten routes that write their
// complete lists with httpkit.StreamList: the functions that do, which
// apiReviewCheckComplete holds to that call, since the ledger records no
// calls for a handwritten route, and how the answer streams.
var apiReviewHandwrittenStreams = map[string]struct {
	sources []string
	text    string
}{
	"GET /artifactory/api/storage/{repoKey}/{itemPath}": {
		sources: []string{
			"internal/artifacts/adapters/http/storage.go: storageView.list",
			"internal/artifacts/adapters/http/storage.go: storageView.folderInfo",
			"internal/artifacts/adapters/http/trash.go: trashView.list",
			"internal/artifacts/adapters/http/trash.go: trashView.folderInfo",
		},
		text: "every list streamed from store pages as they are read: a repository's file " +
			"list merges its trees' full path walks, folder information walks each tree's " +
			"children in name order in turn, the trash can's file list and folder " +
			"information walk its tree in path order, and a folder's last modified item " +
			"is folded over the walk of what lies below it",
	},
}

// apiReviewCompleteText says how a served complete operation executes:
// streamed, or collected for the reason apiReviewCollected records.
func apiReviewCompleteText(e *apiReviewOperation) string {
	if h, ok := apiReviewHandwrittenStreams[e.Route]; ok {
		return h.text
	}
	if apiReviewStreams(e) {
		return "streamed from store pages as they are read"
	}
	if reason := apiReviewCollected[e.Route]; reason != "" {
		return "collected before it is written: " + reason
	}
	return "collected before it is written"
}

// apiReviewCollected are the served complete operations that still build
// their whole answer before writing it (#1409), each with why: the list is
// bounded by configuration or by the request, or the answer's order or
// content is known only once every element is read, so writing it as it
// is read would change the bytes.
var apiReviewCollected = map[string]string{
	"GET /access/api/v1/scim/v2/ResourceTypes":                  "the list is the two resource types the server defines, User and Group, compiled into the binary; nothing is read from a store",
	"GET /access/api/v1/scim/v2/Schemas":                        "the list is the two schema definitions the server defines, User and Group, compiled into the binary; nothing is read from a store",
	"GET /event/api/v1/troubleshooting":                         "the stored records are read before the first byte, so that the read authorizes and a refused caller gets 401 or 403 rather than a 200 stream; they are at most 10,000, the bound the trim keeps every 30 seconds, and the answer is one JSON record per line rather than the array httpkit.StreamList writes",
	"GET /evidence/api/v1/subject/{subjectRepoPath}":            "the list is the evidence attached to one file's current content, each record kept only if the caller may read its subject; the unknown repository's 404 and the 403 are decided before it, and 7.x documents no paging for it",
	"GET /evidence/api/v1/entity/{type}/{id}":                   "the list is the evidence attached to one entity, a placeholder's or a file's current content, each record kept only if the caller may read its subject; the unknown repository's 404 and the 403 are decided before it, and 7.x documents no paging for it",
	"GET /pfed/api/v1/jpd":                                      "the followers are read through the Grid JPD view, which collects and orders every JPD, and are then ordered by follower id; they are paired instances, bounded by pairing",
	"GET /access/api/v1/system/federation":                      "each target is reported by its peer's Access URL, so the targets and then the paired peers are read before the first byte; targets are administrator configuration, one per paired peer at most",
	"GET /pfed/api/v1/federations":                              "the answer is ordered by name, which the store does not index, so every federation is read before the first is written; federations are administrator configuration, a handful per controller",
	"GET /grid/api/v1/jpds":                                     "the answer is ordered by name, which the local instance joins and every status is derived after the peer list is read; the peer records are the platform's paired instances, bounded by pairing",
	"GET /grid/api/v1/topology":                                 "the total and the eligible JPD count are known only once every topology and JPD is read, and each site's status is derived from the JPD list read first; at most one topology exists",
	"GET /artifactory/api/federation/state":                     "the legacy complete report uses one transaction's repository, member and cursor snapshot; 7.x supplies no page parameter",
	"GET /artifactory/api/federation/status/mirrorsLag":         "member lag rows share the same transaction's catalog and cursor snapshot, with the threshold applied to that view",
	"GET /artifactory/api/federation/status/unavailableMirrors": "unavailable members are selected from one transaction's complete repository/peer/cursor snapshot",
	"GET /artifactory/api/federation/status/stateList":          "the complete nested federation/member report uses one metadata snapshot and filters its member states after aggregation",
	"GET /artifactory/api/federation/inconsistentRepos":         "the complete drift result is withheld until signed member comparisons finish and current administrator authority is checked again",

	"GET /artifactory/api/federation/status/connectionStates/{repoKey}":                                   "membership is capped at ten including self; the complete connection list has at most nine peer rows",
	"GET /artifactory/api/cleanup/policies/view":                                                          "administrator-defined configuration in the authorized global/project scope, with current labels and last-run/schedule metadata under one authority transaction; commit or visibility failure must not publish a partial overview",
	"GET /artifactory/api/replications/{repoKey}":                                                         "one repository's single configured target is authorized and redacted under its metadata guard before publication; legacy multi-target configurations are rejected, never published as a list",
	"GET /event/api/v1/subscriptions":                                                                     "complete configuration snapshot is authorized, secret-redacted and committed before response bytes; visibility or commit failure must not expose a partial list; no keyset or constant-memory claim",
	"GET /artifactory/api/archive/v2/packages/policies":                                                   "administrator-defined smart policies in the requested authorized scope, collected under the project guard",
	"GET /artifactory/api/archive/v2/packages/policies/view":                                              "visible smart policies and run state share the same guarded configuration snapshot",
	"GET /artifactory/api/retention/archive/policies":                                                     "legacy configuration and run state share the same guarded snapshot, available only to platform administrators",
	"POST /artifactory/api/retention/searchPackages":                                                      "the versions are ordered newest archive first and range.total is written before them, so every manifest record in scope, one per archived version, is read first",
	"GET /artifactory/api/retention/archive/executions":                                                   "the filtered history shares one guarded transaction with the current platform administrator check; a store or commit failure must not publish a partial history",
	"GET /artifactory/api/cleanup/packages/policies":                                                      "administrator-defined policy configuration, read whole within the explicitly authorized global or project scope",
	"GET /access/api/v1/environments":                                                                     "administrator-defined environments, which the store reads whole",
	"GET /access/api/v2/stages":                                                                           "bounded by the global and project environment limits (P24 ruling R8) plus DEV and PROD, and filtered after it is read",
	"GET /distribution/api/v1/security/permissions":                                                       "administrator-defined permissions, read whole through access/api's DestinationPermissions and kept when they have a destination section; Distribution documents no paging",
	"GET /distribution/api/v1/security/token":                                                             "access/api's Tokens.List keeps the tokens marked as Distribution's by their description, which the store does not index, so the list is read a store page at a time before any byte; an administrator's read, and Distribution documents no paging",
	"GET /access/api/v1/oidc":                                                                             "administrator OIDC configurations, which the store reads whole",
	"GET /access/api/v1/oidc/{provider_name}/identity_mappings":                                           "one provider's identity mappings, administrator configuration the store reads whole",
	"GET /access/api/v1/ldap/settings":                                                                    "administrator LDAP connections, read whole after the authority recheck in one guarded transaction",
	"GET /access/api/v1/saml":                                                                             "administrator SAML settings, read whole after the authority recheck in one guarded transaction",
	"GET /access/api/v1/ldap/groups":                                                                      "administrator LDAP group settings, read whole after the authority recheck in one guarded transaction",
	"POST /access/api/v1/ldap/groups/search":                                                              "the directory's answer, at most 10000 groups, each given its status in a later guarded transaction before any byte is written",
	"GET /access/api/v1/roles":                                                                            "administrator-defined roles, which the store reads whole",
	"GET /access/api/v1/projects":                                                                         "administrator-defined projects, filtered against current project administration under one guarded metadata snapshot",
	"GET /access/api/v1/projects/{projectKey}/environments":                                               "one project's configured environments, bounded by its environment limit and read whole",
	"GET /access/api/v1/projects/{projectKey}/roles":                                                      "one project's configured roles and current global definitions, combined and checked for ambiguous names before publication",
	"GET /access/api/v1/projects/{projectKey}/users":                                                      "one project's direct user-role assignments, read with current management authority in one guarded metadata snapshot",
	"GET /access/api/v1/projects/{projectKey}/groups":                                                     "one project's direct group-role assignments, read with current management authority in one guarded metadata snapshot",
	"GET /artifactory/api/builds/buildArtifacts/{buildName}/{buildNumber}/{buildRepo}":                    "the files of one build run, which that run's record names",
	"GET /artifactory/api/repositories/configurations":                                                    "repository configurations, bounded by configuration and grouped by class",
	"GET /artifactory/api/search/gavc":                                                                    "local hits merge with an upstream's answer, deduplicated by path, and the result limit applies after the merge",
	"GET /artifactory/api/search/versions":                                                                "versions are ordered newest first in Mercury order, known only once every version is read",
	"GET /artifactory/api/security/keypair":                                                               "administrator key pairs, which the store reads whole",
	"GET /artifactory/api/security/keys/trusted":                                                          "administrator trusted keys, which the store reads whole",
	"GET /artifactory/api/system/security/certificates":                                                   "administrator certificates, which the store reads whole",
	"GET /artifactory/api/v2/repositories/batch":                                                          "bounded by the repository names the request lists",
	"GET /lifecycle/api/v2/release_bundle/names":                                                          "the bundle names of one storing repository, which the store reads whole and the caller's permissions then filter; the API documents no paging",
	"GET /distribution/api/v1/keys/pgp/aliases":                                                           "administrator bundle signing keys, which the store reads whole",
	"GET /distribution/api/v1/distribution/edge_nodes":                                                    "the instances paired for distribution in the edge role, each paired by an administrator by hand, which federation's DistributionPeers reads whole; include_source_artifactory puts this instance first and limit caps the answer",
	"GET /distribution/api/v1/maintenance/stuck_distributions":                                            "the unfinished trackers, oldest first, each stuck only once its jobs and their streams' acknowledgements are read; Distribution documents no paging",
	"GET /distribution/api/v1/release_bundle/distribution":                                                "each tracker's status is known only once its jobs and each queued job's stream progress are read, and a caller who is not an administrator sees only the trackers they started; Distribution documents no paging",
	"GET /distribution/api/v1/release_bundle/{release_bundle_name}/distribution":                          "each tracker's status is known only once its jobs and each queued job's stream progress are read, and a caller who is not an administrator sees only the trackers they started; Distribution documents no paging",
	"GET /distribution/api/v1/release_bundle/{release_bundle_name}/{release_bundle_version}/distribution": "one version's trackers; each one's status is known only once its jobs and each queued job's stream progress are read, and the 404 for a caller who started none is decided only once all are read; Distribution documents no paging",
	"GET /artifactory/api/v1/service_trust/pairings/{usecase}":                                            "the instances paired for one use case, each paired by an administrator by hand, which the peer store reads whole",
	"GET /artifactory/api/v2/security/permissions/groups/{groupName}":                                     "the permissions naming one principal, which authorization reads whole for every request that principal makes",
	"GET /artifactory/api/v2/security/permissions/users/{userName}":                                       "the permissions naming one principal, which authorization reads whole for every request that principal makes",
	"GET /artifactory/api/vcs/branches/{repoKey}/{userOrg}/{repo}":                                        "the Git host's reference listing, read whole within the configured reference caps",
	"GET /artifactory/api/vcs/tags/{repoKey}/{userOrg}/{repo}":                                            "the Git host's reference listing, read whole within the configured reference caps",
	"POST /artifactory/api/docker/{repo-key}/v2/parentManifests":                                          "manifest lists are grouped by digest with every tag holding them, known only once every tag of the image is read",
	"POST /artifactory/api/search/buildArtifacts":                                                         "the files of one build run, which that run's record names",
	"GET /artifactory/api/release/bundles":                                                                "versions are grouped under their bundle's name, an object the answer orders by name while the store reads newest first, so every version of the side is read, in one transaction with its store job's status, before the first byte; an administrator's read",
	"GET /artifactory/api/release/bundles/{bundleName}":                                                   "one bundle's signed and received versions, read in one transaction with each store job's status so that offset windows shifting under a concurrent delete neither skip nor repeat a version, and a name with none answers 404 before any byte; an administrator's read",
	"GET /worker/api/v1/actions":                                                                          "the 43 canonical action names of the compiled-in catalogue, held in memory; no store is read",
	"GET /worker/api/v2/actions":                                                                          "the 43 entries of the compiled-in catalogue, held in memory and filtered by project support; no store is read",
	"GET /worker/api/v1/chains":                                                                           "one scope's chains with their members, properties and secret keys, read in one transaction so a concurrent update neither tears a chain nor shows its keys out of step; chains are administrator configuration, which the spec lists whole as a bare array without paging",
	"GET /worker/api/v1/code-samples":                                                                     "always the empty list of a server with no samples source, built in memory; no store is read",
	"GET /worker/api/v1/execution_history":                                                                "at most 100 entries (maxItems, capped there), read newest first by one LIMITed query; the jf client and the spec take a bare array without paging",
	"GET /worker/api/v1/workers":                                                                          "one scope's workers with their properties and secret keys, read in one transaction so a concurrent save neither tears a worker nor shows its secrets out of step; workers are administrator configuration, which the spec lists whole without paging",
}

// apiReviewCheckComplete holds every served complete operation to the
// rule #1409 settles: it streams from store pages, or apiReviewCollected
// says why it does not. A reason left for an operation that streams, or
// that no longer serves a complete list, is stale and fails too.
func apiReviewCheckComplete(t *testing.T, ops []apiReviewOperation) {
	t.Helper()
	collected := map[string]bool{}
	for i := range ops {
		e := &ops[i]
		if e.classes == nil || e.classes.pagination != "complete" ||
			strings.HasPrefix(e.State, "stub:") {
			continue
		}
		_, reason := apiReviewCollected[e.Route]
		switch streams := apiReviewStreams(e); {
		case streams && reason:
			t.Errorf("%s streams its complete list; drop it from apiReviewCollected", e.Route)
		case !streams && !reason:
			t.Errorf("%s collects its complete list: stream it with httpkit.StreamList "+
				"or record why in apiReviewCollected", e.Route)
		case !streams:
			collected[e.Route] = true
		}
	}
	for route := range apiReviewCollected {
		if !collected[route] {
			t.Errorf("apiReviewCollected names %s, which serves no collected complete list", route)
		}
	}
	for route, h := range apiReviewHandwrittenStreams {
		for _, source := range h.sources {
			if !apiReviewCallsStreamList(t, source) {
				t.Errorf("%s: %s no longer calls httpkit.StreamList", route, source)
			}
		}
	}
}

// apiReviewCallsStreamList reports whether the method source names, as
// "file: Receiver.Method", calls httpkit.StreamList.
func apiReviewCallsStreamList(t *testing.T, source string) bool {
	t.Helper()
	file, method, _ := strings.Cut(source, ": ")
	receiver, name, _ := strings.Cut(method, ".")
	f, err := parser.ParseFile(token.NewFileSet(), filepath.Join(repopath.Root(t), file), nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	calls := false
	for _, decl := range f.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv == nil || fn.Body == nil || fn.Name.Name != name ||
			apiReviewExpr(fn.Recv.List[0].Type) != receiver {
			continue
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			if sel, ok := n.(*ast.SelectorExpr); ok &&
				apiReviewExpr(sel.X)+"."+sel.Sel.Name == "httpkit.StreamList" {
				calls = true
			}
			return true
		})
	}
	return calls
}

func (c *apiReviewClasses) admissionText() string {
	switch c.cost {
	case costTelemetry:
		return "telemetry: shared authentication allowance before credential verification; no process permit or request budgets"
	case "exempt":
		return "exempt: health exemption, no admission"
	case "recovery":
		return "recovery: administrator recovery reserve: 2 concurrent and 60/min per process; 5s deadline"
	case "":
		return ""
	}
	text := c.cost + ": shared authentication/global/principal; resolved repository/project when applicable; 128 local in-flight; no queue"
	if c.cost == "expensive" {
		text += "; expensive shared/global/principal rates, 32 local/16 per-principal permits, 2m deadline"
	}
	for _, q := range c.expensiveQuery {
		text += "; ?" + q + " additionally selects expensive policy"
	}
	return text
}

// retryClass names the idempotency class with what qualifies it: a natural
// operation's identifiers or a none operation's reason.
func (c *apiReviewClasses) retryClass() string {
	switch {
	case c.idempotency == "natural" && len(c.natural) > 0:
		return "natural on " + strings.Join(c.natural, ", ")
	case c.idempotency == "none" && c.reason != "":
		return "none (" + c.reason + ")"
	}
	return c.idempotency
}

func (c *apiReviewClasses) retryText() string {
	switch c.idempotency {
	case "safe":
		return "bounded read retry with deadline/backoff and Retry-After; do not send Idempotency-Key"
	case "natural":
		return "repeating the identical request converges on one state, though the answer may differ; reconcile the target after ambiguous completion; do not send Idempotency-Key"
	case "key":
		if c.keyAccepted {
			return "optional quoted Idempotency-Key: same credential/resource/body replays the committed effect under current authorization for 24h; a duplicate in flight waits up to 30s, then 503 Retry-After; without a key every call repeats the effect"
		}
		return "Idempotency-Key not accepted yet and answers 400; reconcile ambiguous completion before retrying"
	}
	if text := apiReviewNoneRetry[c.reason]; text != "" {
		return "no retry protection; " + text
	}
	return "no retry protection; reconcile before retrying"
}

// pagingText names the paging class with its position, size and next
// pointer as declared.
func (c *apiReviewClasses) pagingText() string {
	if c.pagination == "complete" {
		return "complete: the whole collection in one answer"
	}
	var parts []string
	if c.position != "" {
		parts = append(parts, "position "+c.position)
	}
	if c.size != "" {
		parts = append(parts, "size "+c.size)
	}
	if c.next != "" {
		parts = append(parts, "next "+c.next)
	}
	if len(parts) == 0 {
		return c.pagination
	}
	return c.pagination + " (" + strings.Join(parts, ", ") + ")"
}

func apiReviewPersistence(path string) (string, string, []string) {
	if path == "/artifactory/api/federation/binaries/failures/list" {
		return "federation-failed-binary-pages", "repository stream filter and bytewise stream/SHA-256 order in SQL before LIMIT+1/OFFSET; only the selected page receives current pending-path metadata; next Link when another row exists", []string{
			"internal/federation/adapters/http/binaries.go",
			"internal/federation/core/federated/binaries.go",
			"internal/platform/store/sql/outbox.go",
			"internal/platform/store/storetest/outbox.go",
			"internal/federation/core/federated/binaries_test.go: TestUnitFailedBinariesListUsesStorePage",
		}
	}
	if path == "/artifactory/api/federation/status/connectionStates/{repoKey}" {
		return "federation-member-connections", "administrator-only transaction over current membership, peer direction/liveness, stream cursors and full-sync flags; at most ten members; mode is independent of connection health", []string{
			"internal/federation/adapters/http/connections.go",
			"internal/federation/core/federated/connections.go",
			"test/peers/receiver_test.go",
		}
	}

	if path == "/artifactory/api/replication/execute/{repoPath}" || path == "/artifactory/api/replication/execute/*" {
		return "single-replication-execution", "one saved or explicit single target and canonical path; resolved one-shot options, transfer progress, execution and queue reference commit together; bounded direction steps and dual-generation ownership run outside HTTP admission", []string{
			"internal/federation/adapters/http/execute.go",
			"internal/federation/core/replication/coordinator.go",
			"internal/federation/core/replication/worker.go",
			"test/server/federation/execution_runtime_test.go",
		}
	}
	if path == "/artifactory/api/replication/{repoPath}" || path == "/artifactory/api/replication/*" {
		return "single-replication-status", "one current single-target configuration; secret-free target keyset pages of 100; indexed current target/repository incarnation and exact-or-descendant selected effects; latest scoped outcome plus retained last completion", []string{
			"internal/federation/adapters/http/status.go",
			"internal/federation/bind_status.go",
			"internal/federation/core/replication/status.go",
			"internal/federation/adapters/sql/execution_effect.go",
			"test/server/federation/execution_runtime_test.go",
		}
	}
	if path == "/distribution/api/v1/release_bundle/{release_bundle_name}/{release_bundle_version}/sign" {
		return "release-bundle-signing", "singular: signing outside the transaction, then one locked transaction records SIGNED and enqueues the store work item; the worker copies artifacts in transactions of 100 and marks STORED in a last one", []string{
			"internal/releases/adapters/http/sign.go",
			"internal/releases/core/bundlev1/sign.go",
			"internal/releases/core/bundlev1/store.go",
			"internal/app/release_bundle_signing_test.go: TestAccReleaseBundleSigningOverStores",
		}
	}
	// The promotion, its reads, the delete of a promotion and the rollback.
	if strings.HasPrefix(path, "/lifecycle/api/v2/promotion/") {
		return "release-bundle-v2-promotions", "delete and rollback: one transaction each that rechecks the caller, locks the version, reads what it will remove or put back, asks the caller's rights on those paths, and then drops the promotion's rows and its evidence before it removes a file, so the protection of promoted files, which is answered from the rows in that transaction, passes it; promote: one transaction that rechecks the caller, locks the version, checks every target path and records the promotion with its work item, then the files placed in transactions of 100, each under the version's lock, the last one completing the promotion, storing its evidence and writing the version's stage; lists of a name or a version: filter and order in SQL with OFFSET and LIMIT plus a COUNT; record: one promotion and its placed files; status: one promotion; by stage: the version list's own filter, order and window, the caller's permissions deciding the window; by artifact: the promotions that list one path, read through its index, then permission and window in Go", []string{
			"internal/releases/adapters/http/lifecycle_promotion.go",
			"internal/releases/core/lifecycle/service.go",
			"internal/releases/core/lifecycle/promoter.go",
			"internal/releases/core/lifecycle/reads.go",
			"internal/releases/adapters/http/lifecycle_rollback.go",
			"internal/releases/core/lifecycle/remove.go",
			"internal/releases/core/lifecycle/rollback.go",
			"internal/releases/adapters/sql/lifecycle.go",
			"internal/releases/adapters/storetest/lifecycle.go",
			"test/server/releases/promote_test.go",
			"test/server/releases/promotion_remove_test.go",
		}
	}
	// The deleted list and the restore. The list is named apart from the
	// reads because it pages over another table.
	if rest, ok := strings.CutPrefix(path, "/lifecycle/api/v2/release_bundle/records/"); ok &&
		(rest == "deleted" || strings.HasSuffix(rest, "/restore")) {
		return "release-bundle-v2-deleted", "deleted list: one storing repository's deleted versions read in order in store windows of 500, the caller's permissions then deciding the window and the total; restore: one transaction that rechecks the caller, locks the key and records the version, then its files put back a transaction at a time as a create's copy does, the deleted version and its holds going in the transaction that completes it", []string{
			"internal/releases/adapters/http/lifecycle_delete.go",
			"internal/releases/core/bundlev2/delete.go",
			"internal/releases/core/bundlev2/snapshot.go",
			"internal/releases/adapters/sql/lifecycle.go",
			"internal/releases/adapters/storetest/lifecycle.go",
			"test/server/releases/delete_test.go",
		}
	}
	// Only the reads, the tag and the delete of one version, which shares
	// the record's path: create, status, signature and drafts under the
	// same prefix keep their own family.
	if rest, ok := strings.CutPrefix(path, "/lifecycle/api/v2/release_bundle/"); ok &&
		!strings.HasPrefix(rest, "records/deleted") && !strings.HasSuffix(rest, "/restore") &&
		(strings.HasPrefix(rest, "records/") || strings.HasPrefix(rest, "existence/") ||
			rest == "names" || rest == "groups" || rest == "search-by-artifact") {
		return "release-bundle-v2-reads", "version list: filters and order in SQL with OFFSET and LIMIT plus a COUNT, or one ordered scan cut in Go where the caller's permissions or the semantic order decide the window; groups: one aggregate query for the repository, then permission, order and window in Go; record and latest: one version and its files by position in store windows, at most 1000 a window, written as they are read when no limit is sent; search: the versions the indexed path or digest selects, then permission, order and window in Go; names: the repository's names read whole; existence singular; tag: one transaction that rechecks the caller and locks the version; delete of a version: one transaction that rechecks the caller, locks the version and either removes its folder, its promotions, its evidence and its rows and keeps the deleted version with a hold on each content, or marks it for the queue to do so in a transaction of its own", []string{
			"internal/releases/adapters/http/lifecycle_read.go",
			"internal/releases/adapters/http/lifecycle_list.go",
			"internal/releases/adapters/http/lifecycle_tag.go",
			"internal/releases/adapters/http/lifecycle_delete.go",
			"internal/releases/core/bundlev2/read.go",
			"internal/releases/core/bundlev2/delete.go",
			"internal/releases/adapters/sql/lifecycle.go",
			"internal/releases/adapters/storetest/lifecycle.go",
		}
	}
	if distributionPath(path) {
		return "release-bundle-distribution", "distribute: the selection outside the transaction, then one transaction locks the version, creates the tracker and its jobs and opens and fills each job's stream; dynamic distribute: the selection, then the version created and signed in its own transaction, then distribute's, the version removed again if that fails; distributeByLastDays: the window's trackers (created_at, id), then one distribute per version; maintenance: a token issued in one transaction and redeemed in the one that runs UNLOCK_STUCK or STOP_ALL over the unfinished trackers (created_at, id) and their jobs; stuck_distributions: the unfinished trackers and their jobs, read whole; remote delete: the selection outside the transaction, then one transaction locks the version, creates the delete tracker and its jobs and opens each job's stream with its delete and complete entries, and with on_success delete a work item deletes the version through the version delete path once every job completed; abort: one transaction cancels every active job of the version; the status reads: the trackers newest first (created_at, friendly_id, id) and each one's jobs, read whole; edge_nodes: the paired edges, read whole", []string{
			"internal/releases/adapters/http/distribute.go",
			"internal/releases/core/distribution/distribute.go",
			"internal/releases/core/distribution/delete.go",
			"internal/releases/core/distribution/dynamic.go",
			"internal/releases/core/distribution/maintenance.go",
			"internal/releases/core/distribution/status.go",
			"internal/releases/adapters/sql/distribution.go",
			"internal/releases/adapters/sql/maintenance.go",
			"internal/releases/adapters/storetest/distribution.go",
			"internal/releases/adapters/storetest/maintenance.go",
			"internal/app/distribution_test.go: TestUnitDistributionOperationsServed",
		}
	}
	// Only the version paths: the sign, scan and distribution paths under
	// the same prefix are later tickets' and keep their own family.
	if rest, ok := strings.CutPrefix(path, "/distribution/api/v1/release_bundle"); ok &&
		!strings.Contains(rest, "/distribution") && !strings.HasSuffix(rest, "/sign") &&
		!strings.HasSuffix(rest, "/trigger_xray_scan") {
		return "release-bundle-versions", "lists: created DESC, name, version in SQL with OFFSET start_pos and LIMIT 100+1; next Link when another row exists; other operations singular, one version and its frozen artifact list per transaction", []string{
			"internal/releases/adapters/http/bundles.go",
			"internal/releases/core/bundlev1/service.go",
			"internal/releases/adapters/sql/bundles.go",
			"internal/releases/adapters/storetest/bundles.go",
			"internal/app/release_bundles_test.go: TestUnitReleaseBundleListsPage",
		}
	}
	// Only the view: import and retention under /api/release and
	// /api/v1/bundle are other tickets' and keep their own family.
	if strings.HasPrefix(path, "/artifactory/api/release/bundles") {
		return "release-bundle-view", "lists: every signed or received version newest first, read in store windows of kernel.MaxLimit within one transaction with each store job's status; version read: one version and its frozen artifact list per transaction; delete: the storing repository folder and the record in one transaction", []string{
			"internal/releases/adapters/http/artifactory_bundles.go",
			"internal/releases/core/bundlev1/view.go",
			"internal/releases/adapters/sql/bundles.go",
			"internal/app/release_bundle_view_test.go: TestUnitReleaseBundleView",
		}
	}
	if strings.HasPrefix(path, "/artifactory/api/v1/bundle/retention/") {
		return "release-bundle-retention", "report: both rules as one SQL query (ROW_NUMBER per bundle name for the version rule, created_at for the age rule) with pattern, keep filter, order, OFFSET and LIMIT plus a COUNT; audit: indexed ORDER BY field, created_at, id with OFFSET and LIMIT plus a COUNT; next Link while offset+page < total; configuration, enable and keep singular in one transaction; delete and the scheduled run one transaction per version", []string{
			"internal/releases/adapters/http/retention.go",
			"internal/releases/core/retention/service.go",
			"internal/releases/adapters/sql/retention.go",
			"internal/releases/adapters/storetest/retention.go",
			"internal/releases/adapters/http/retention_test.go: TestUnitRetentionOperations",
		}
	}
	if family, execution, evidence := apiReviewCleanupReports(path); family != "" {
		return family, execution, evidence
	}
	if path == "/event/api/v1/subscriptions" || path == "/event/api/v1/subscriptions/{key}" {
		return "webhook-administration", "complete authorized configuration list under one current project/identity/policy transaction; singular CRUD retains immutable project and sealed secret replacement; no receiver requests or delivery claim", []string{
			"internal/notifications/module.go",
			"internal/notifications/adapters/http/subscriptions.go",
			"internal/notifications/core/webhook/administration.go",
			"internal/notifications/core/webhook/validation.go",
			"internal/notifications/adapters/sql/webhooks.go",
			"test/server/notifications/subscriptions_test.go",
		}
	}
	if path == "/event/api/v1/subscriptions/test" || path == "/event/api/v1/subscriptions/{key}/secrets/{name}" ||
		path == "/event/api/v1/troubleshooting" {
		return "webhook-delivery", "test: one sample request, no retry and nothing stored; secret: one sealed value replaced in the subscription's transaction; troubleshooting: records the caller's current policy may read, oldest first by id in pages of 500, then polled once a second while the stream stays open", []string{
			"internal/notifications/adapters/http/delivery.go",
			"internal/notifications/core/webhook/delivery.go",
			"internal/notifications/core/delivery/test.go",
			"internal/notifications/adapters/sql/webhooks.go",
			"internal/notifications/adapters/http/delivery_test.go: TestAccWebhookTroubleshootingFetch",
		}
	}
	if strings.HasPrefix(path, apiRestrictionPath) || path == apiRestrictionAuditPath {
		return "restriction", "audit: default100/max1000, sequence DESC strict id<cursor; filter+administrator-bound cursor; other operations singular", []string{
			"internal/access/adapters/http/api_restrictions.go",
			"internal/access/adapters/sql/api_restriction.go",
			"internal/access/adapters/storetest/api_restriction.go",
		}
	}
	if path == "/access/api/v2/permissions" {
		return "permission-pages", "GET: default100/max99999, name keyset strictly after the bare-name cursor, principal filter as an indexed grant subquery, LIMIT+1; other methods singular mutations", []string{
			"internal/access/adapters/http/permissions.go",
			"internal/access/core/permission/page.go",
			"internal/access/adapters/sql/permission_page.go",
			"internal/access/adapters/storetest/permission_page.go",
		}
	}
	if path == "/access/api/v2/users" || path == "/access/api/v2/groups" {
		return "identity-pages", "GET: default/max1000, indexed name keyset both directions, SQL filters and LIMIT+1; other methods singular mutations; existing name cursor retained", []string{
			"internal/access/adapters/http/access_identity.go",
			"internal/access/adapters/sql/identity_query.go",
			"internal/access/adapters/storetest/identity_query.go",
		}
	}
	if path == "/access/api/v2/projects" {
		return "project-role-pages", "default1000, positive limit; exact direct role membership through correlated EXISTS, distinct projects in indexed bytewise display-name/key order in either direction; tuple seek and SQL LIMIT+1; opaque cursor binds role, direction and last name/key", []string{
			"internal/access/adapters/http/project_roles.go",
			"internal/access/core/project/role_projects.go",
			"internal/access/adapters/sql/project_role_page.go",
			"test/server/access/projects_test.go",
		}
	}
	if strings.HasPrefix(path, "/access/api/v1/projects") {
		return "project-administration", "complete configuration/member lists collected under one project/authority transaction; lifecycle writes coordinate project administration and repository ownership atomically", []string{
			"internal/access/adapters/http/projects.go",
			"internal/access/adapters/http/project_roles.go",
			"internal/access/adapters/http/project_members.go",
			"internal/access/core/project/lifecycle.go",
			"internal/access/adapters/sql/project_lifecycle_test.go",
			"test/server/access/projects_status_test.go",
		}
	}
	if strings.HasPrefix(path, "/access/") ||
		strings.HasPrefix(path, "/artifactory/api/security/") {
		return "identity", "legacy full lists keep their complete contracts; users, groups, locked users, permissions and tokens are written from store pages; configuration lists collect; source contract declares paged variants", []string{
			"internal/access/adapters/http/access_identity.go",
			"internal/access/adapters/http/tokens.go",
			"internal/access/core/identity/identity.go",
			"internal/access/core/token/token.go",
			"internal/access/adapters/sql/identity.go",
			"internal/access/adapters/sql/projects.go",
		}
	}
	if strings.HasPrefix(path, "/artifactory/api/build") {
		return "build", "build names and numbers retain complete legacy collections, written from store keyset pages; a run's files collect from that run; append/replay and run detail are singular", []string{
			"internal/artifacts/adapters/http/builds.go",
			"internal/artifacts/core/build/build.go",
			"internal/artifacts/adapters/sql/builds.go",
			"internal/app/builds_status_test.go",
		}
	}
	if path == "/artifactory/api/repositories" {
		return "repository-pages", "with limit: class, package type, project and the caller's visibility in SQL, COUNT for X-Total-Count, window by key with LIMIT+1 for the Link next; without limit the whole visible filtered list streamed from windows by key as they are read", []string{
			"internal/artifacts/adapters/http/repositories.go",
			"internal/platform/httpkit/stream.go",
			"internal/artifacts/adapters/sql/repo_page.go",
			"internal/artifacts/adapters/storetest/repo_page.go",
			"internal/access/core/authz/authz.go",
		}
	}
	if strings.HasPrefix(path, "/artifactory/api/repositories") ||
		strings.HasPrefix(path, "/artifactory/api/v2/repositories") {
		return "repository", "legacy arrays remain complete; store keysets are collected and filtered; not bounded by client page size", []string{
			"internal/artifacts/adapters/http/repositories.go",
			"internal/artifacts/core/repos/repos.go",
			"internal/artifacts/adapters/sql/content.go",
		}
	}
	if strings.HasPrefix(path, "/artifactory/api/search/") ||
		strings.HasPrefix(path, "/artifactory/api/versions/") {
		return "search", "AQL retains offset/limit/order/filter semantics and configured result/query caps; convenience searches over stored items and the dependency search write authorized results from batches as they are read, while gavc, versions and build artifacts searches collect; no new keyset promise", []string{
			"internal/artifacts/adapters/http/searches.go",
			"internal/artifacts/adapters/http/aql.go",
			"internal/artifacts/adapters/sql/content_items.go",
			"docs/research/decisions/0012-search-and-aql.md",
		}
	}
	if strings.HasPrefix(path, "/grid/api/v1/topology/{key}/monitoring/") {
		return "grid-monitoring", "derived, not stored: every entity the access stream reports on is read with its latest held entry and each target's cursor in one transaction, then filtered, ordered newest change first and, for the list, cut at an opaque offset page_token, page_size default50/max100; bounded by the federated identity, not paged in a store", []string{
			"internal/federation/adapters/http/grid_monitoring.go",
			"internal/federation/core/topology/monitoring.go",
			"internal/federation/core/accessfed/monitor.go",
			"internal/platform/outbox/outbox.go",
		}
	}
	for _, protocol := range []string{"docker", "npm", "nuget", "go", "pypi", "helm", "terraform", "conan", "cran", "conda", "nix", "puppet", "ansible", "chef", "huggingfaceml", "machinelearning", "vcs", "bower", "cocoapods", "vagrant", "gitlfs", "swift", "cargo", "composer", "gems", "deb", "yum", "maven", "lfs", "pods", "pub", "hex", "luarocks", "agentpackages", "agentplugins", "aieditorextensions", "bazelmodules", "jetbrainsplugins", "nimmodel", "skills"} {
		if strings.HasPrefix(path, "/artifactory/api/"+protocol+"/") ||
			protocol == "docker" && strings.HasPrefix(path, "/v2/") {
			return "native-" + protocol, "native wire contract retained: complete indexes, catalog/offset/cursor variants and streaming files differ by route; see family review for exact execution and limits", []string{
				"docs/research/api-reliability/README.md#native-protocols",
				"internal/app/router.go",
				"internal/artifacts/adapters/http/pkgroute/pkgroute.go",
				"internal/artifacts/core/item/item.go",
				"internal/artifacts/adapters/sql/content_items.go",
			}
		}
	}
	if path == "/evidence/api/v1/evidence-search" || strings.HasPrefix(path, "/evidence/api/v1/evidence-by-id/") {
		return "evidence-search", "one record by its primary key, or the records of one repository in keyset pages of the store, newest first, " +
			"filtered in SQL by the indexed subject folder, file name and digest; each store page is then filtered by the caller's Read on the " +
			"subject and by the subject's current content, one item read for each shown path; offset counts shown records, so the records " +
			"before it are read and passed over, a cost that grows with the offset and that the limit of 1000 and the request deadline bound; " +
			"no total is computed", []string{
			"internal/evidence/adapters/http/search.go",
			"internal/evidence/core/service/search.go",
			"internal/evidence/core/reader/reader.go",
			"internal/evidence/adapters/sql/records.go",
			"internal/evidence/adapters/sql/migrations/postgres/0002_evidence_search.sql",
			"internal/artifacts/core/item/evidence.go",
			"test/server/evidence/search_test.go",
		}
	}
	if path == "/onemodel/api/v1/graphql" {
		return "evidence-graphql", "connections of at most 100 edges, the default, continued after an edge's cursor: keyset pages of the " +
			"store filtered by the caller's Read on the subject and by its current content; one read of a page's signed documents and one " +
			"lookup for each of its key aliases; a subject's own connection searches once for each record and cannot be nested; totalCount " +
			"reads every matching record; a release bundle version's files are pages of the store in path order, with the evidence of a page " +
			"in one read and, to filter by evidence, one read for each 100 files", []string{
			"internal/gateway/onemodel/gateway.go",
			"internal/gateway/onemodel/evidence.go",
			"internal/gateway/onemodel/release_bundle.go",
			"internal/releases/core/bundlev2/read.go",
			"internal/evidence/core/reader/reader.go",
			"internal/evidence/adapters/sql/records.go",
			"test/server/evidence/onemodel_test.go",
			"test/server/releases/onemodel_test.go",
		}
	}
	if path == "/evidence/api/v1/evidence/prepare" {
		return "evidence-prepare", "one subject: an item read by its path, a package version's lead file found among the files of " +
			"one folder or of one indexed version, or the runs of one build name read newest first until one the caller may read " +
			"has the number; then one item read for the attachment; nothing is listed", []string{
			"internal/evidence/adapters/http/prepare.go",
			"internal/evidence/core/service/prepare.go",
			"internal/artifacts/bind_build_subjects.go",
			"internal/artifacts/core/build/subject.go",
			"internal/artifacts/core/leadfile/leadfile.go",
			"test/server/evidence/prepare_test.go",
		}
	}
	// Not the prefix: the statement preparation's path lies below it.
	if path == "/evidence/api/v1/evidence/{selector}" || path == "/evidence/api/v1/evidence/*" {
		return "evidence-revoke", "the records of one subject path with one file name, whatever the digest, read through the subject " +
			"index in pages of 1000 until none is left; each active one costs one record update, one record read, one item read and " +
			"one property write, all in the request's transaction", []string{
			"internal/evidence/adapters/http/subject.go",
			"internal/evidence/core/service/revoke.go",
			"internal/evidence/adapters/sql/records.go",
			"test/server/evidence/revoke_test.go",
		}
	}
	if strings.HasPrefix(path, "/evidence/api/v1/subject/") {
		return "evidence-by-subject", "the records of one subject path and content digest, read through the subject index a page at a time, newest first, and filtered by the caller's Read on the subject", []string{
			"internal/evidence/adapters/http/subject.go",
			"internal/evidence/core/service/create.go",
			"internal/evidence/core/service/read.go",
			"internal/evidence/core/reader/reader.go",
			"internal/evidence/adapters/sql/records.go",
			"internal/artifacts/core/item/evidence.go",
			"test/server/evidence/subject_test.go",
		}
	}
	if strings.HasPrefix(path, "/evidence/api/v1/entity/") {
		return "evidence-by-entity", "one subject: a placeholder's path computed from the type and id, or for a reserved type an item read by " +
			"its path, a package version's lead file or a build's runs read newest first; then the records of that path, as for a subject", []string{
			"internal/evidence/adapters/http/entity.go",
			"internal/evidence/core/service/entity.go",
			"internal/evidence/core/resolve/resolve.go",
			"internal/evidence/adapters/sql/records.go",
			"internal/artifacts/core/item/evidence.go",
			"test/server/evidence/entity_test.go",
		}
	}
	return "content-and-configuration", "singular resources, streams or legacy complete collections; declared pagination is retained; no universal keyset/constant-cost claim", []string{
		"internal/app/router.go",
		"internal/artifacts/adapters/http/items.go",
		"internal/artifacts/adapters/http/storage.go",
		"internal/artifacts/adapters/sql/content_items.go",
		"internal/access/adapters/sql/projects.go",
	}
}

func apiReviewCleanupReports(path string) (string, string, []string) {
	var execution string
	switch path {
	case "/artifactory/api/cleanup/policies/runs/view":
		execution = "default25/max500, page-number offset; immutable execution project/lifetime and filters in SQL before COUNT and LIMIT/OFFSET; bytewise public-field order with numeric run-ID ties; total/current/last page metadata; legacy report payload is not read"
	case "/artifactory/api/cleanup/policies/view":
		execution = "complete current policy configuration snapshot under current administration authority; last-run queries use one SQL row within immutable execution scope and next-run metadata requires the enabled matching schedule revision"
	case "/artifactory/api/cleanup/policies/runs/downloadReport":
		execution = "CSV from durable item outcomes, at most100 per store page; current authority refreshed between pages; no metadata transaction spans client writes; download marker follows successful local completion; legacy report payload is not read"
	case "/artifactory/api/cleanup/policies/runs/{policyKey}/{triggerId}", "/artifactory/api/cleanup/policies/runs/summaryReports":
		execution = "singular exact integer run identity under current authority and original project lifetime; frozen policy metadata and SQL outcome aggregates; selected dry-run versus acknowledged deletion facts remain distinct; legacy report payload is not read"
	default:
		return "", "", nil
	}
	return "cleanup-reports", execution, []string{
		"internal/retention/adapters/http/reports.go",
		"internal/retention/adapters/http/item_report.go",
		"internal/retention/core/cleanup/reports.go",
		"internal/retention/core/cleanup/item_report.go",
		"internal/retention/core/cleanup/run_view.go",
		"internal/retention/adapters/sql/run_page.go",
		"internal/retention/adapters/sql/outcomes.go",
		"test/server/retention/reports_test.go",
	}
}

// TestUnitAPIReviewDerivesFromClasses: over the guard's valid fixture,
// every classified operation's retry, admission and pagination_execution
// come from its classes, a stub keeps its 501 advice and names its intended
// classes, and an operation still holding TODO(author) keeps the route
// heuristics.
func TestUnitAPIReviewDerivesFromClasses(t *testing.T) {
	doc := principleFixtureDoc(t, validPaths)
	server := doc.Servers[0].URL
	entry := func(method, path, state string) apiReviewOperation {
		t.Helper()
		item := doc.Paths.Value(path)
		if item == nil || item.GetOperation(method) == nil {
			t.Fatalf("no fixture operation %s %s", method, path)
		}
		e := apiReviewOperation{
			Route: method + " " + server + path, State: state,
			classes: apiReviewClassesOf(item, item.GetOperation(method)),
		}
		apiReviewPolicy(&e)
		return e
	}
	heuristic := func(method, path, state string) apiReviewOperation {
		e := apiReviewOperation{Route: method + " " + server + path, State: state}
		apiReviewPolicy(&e)
		return e
	}
	type want struct{ retry, admission, pagination string }
	ordinary := "ordinary: shared authentication/global/principal; resolved repository/project when applicable; 128 local in-flight; no queue"
	expensive := "expensive: shared authentication/global/principal; resolved repository/project when applicable; 128 local in-flight; no queue; expensive shared/global/principal rates, 32 local/16 per-principal permits, 2m deadline"
	_, searchFamily, _ := apiReviewPersistence(server + "/api/search/cursor")
	_, storageFamily, _ := apiReviewPersistence(server + "/api/storage/{repoKey}")
	cases := []struct {
		method, path, state string
		want                want
	}{
		{
			"GET",
			"/api/system/ping",
			"implemented",
			want{
				"safe: bounded read retry with deadline/backoff and Retry-After; do not send Idempotency-Key",
				"exempt: health exemption, no admission",
				"not a collection",
			},
		},
		{
			"GET",
			"/api/artifactweave/api-restrictions/{user}",
			"implemented",
			want{
				admission: "recovery: administrator recovery reserve: 2 concurrent and 60/min per process; 5s deadline",
			},
		},
		{
			"PUT",
			"/api/repositories/{repoKey}",
			"implemented",
			want{
				retry: "natural on path:repoKey, body:/rclass, header:Content-Type: repeating the identical request converges on one state, " +
					"though the answer may differ; reconcile the target after ambiguous completion; do not send Idempotency-Key",
				admission: expensive,
			},
		},
		{
			"POST",
			"/api/build/append/{buildName}",
			"implemented",
			want{
				retry: "key: optional quoted Idempotency-Key: same credential/resource/body replays the committed effect under current " +
					"authorization for 24h; a duplicate in flight waits up to 30s, then 503 Retry-After; without a key every call repeats the effect",
			},
		},
		{
			"POST",
			"/api/security/token",
			"implemented",
			want{
				retry: "none (secret-response): no retry protection; the answer carries a credential no replay stores; never blindly " +
					"repeat; list credentials and revoke any not received",
			},
		},
		{
			"GET",
			"/api/storage/{repoKey}",
			"implemented",
			want{
				admission: ordinary + "; ?list additionally selects expensive policy",
				pagination: "complete: the whole collection in one answer, collected before it is written; " +
					"content-and-configuration: " + storageFamily,
			},
		},
		{"GET", "/api/search/cursor", "implemented", want{
			pagination: "cursor (position cursor, next link); search: " + searchFamily,
		}},
		{
			"GET",
			"/api/search/offset",
			"implemented",
			want{
				pagination: "offset (position offset, size limit, next body:/next); search: " + searchFamily,
			},
		},
		{
			"DELETE",
			"/api/repositories/{repoKey}",
			"stub: 501",
			want{
				retry:      "501 is not transient; do not retry until support changes; intended natural on route",
				admission:  expensive,
				pagination: "schema-only; no collection query executes",
			},
		},
		{"GET", "/api/search/cursor", "stub: 501", want{
			pagination: "schema-only; no collection query executes; declared cursor",
		}},
	}
	for _, c := range cases {
		got := entry(c.method, c.path, c.state)
		for field, pair := range map[string][2]string{
			"retry":      {got.Retry, c.want.retry},
			"admission":  {got.Admission, c.want.admission},
			"pagination": {got.Pagination, c.want.pagination},
		} {
			if pair[1] != "" && pair[0] != pair[1] {
				t.Errorf(
					"%s %s (%s) %s:\n got %q\nwant %q",
					c.method,
					c.path,
					c.state,
					field,
					pair[0],
					pair[1],
				)
			}
		}
	}
	// A complete list whose handler hands its pages to httpkit.StreamList
	// is streamed, and says so.
	item := doc.Paths.Value("/api/storage/{repoKey}")
	streamed := apiReviewOperation{
		Route: "GET " + server + "/api/storage/{repoKey}", State: "implemented",
		Calls:   []string{"httpkit.StreamList"},
		classes: apiReviewClassesOf(item, item.Get),
	}
	apiReviewPolicy(&streamed)
	if want := "complete: the whole collection in one answer, streamed from store pages as they are read; " +
		"content-and-configuration: " + storageFamily; streamed.Pagination != want ||
		!slices.Contains(streamed.Evidence, "internal/platform/httpkit/stream.go") {
		t.Errorf(
			"a streamed complete list: got %q, evidence %v",
			streamed.Pagination,
			streamed.Evidence,
		)
	}
	// TODO(author) on a draft is no class yet: every heuristic stays.
	got, was := entry(
		"GET",
		"/api/scaffolded",
		"stub: 501",
	), heuristic(
		"GET",
		"/api/scaffolded",
		"stub: 501",
	)
	if got.Retry != was.Retry || got.Admission != was.Admission ||
		got.Pagination != was.Pagination {
		t.Errorf("an unclassified operation changed: got %+v, heuristics %+v", got, was)
	}
	// A key operation that does not reference the shared parameter accepts
	// no key yet, and a none without a listed reason still advises.
	c := &apiReviewClasses{idempotency: "key"}
	if got := c.retryText(); !strings.Contains(got, "not accepted yet") {
		t.Errorf("key without the parameter: %q", got)
	}
	c = &apiReviewClasses{idempotency: "none"}
	if got := c.retryClass() + ": " + c.retryText(); got != "none: no retry protection; reconcile before retrying" {
		t.Errorf("none without a reason: %q", got)
	}
	c = &apiReviewClasses{pagination: "native"}
	if got := c.pagingText(); got != "native" {
		t.Errorf("native without companions: %q", got)
	}
}

// apiReviewPagedInStore fails when a served operation that declares a
// cursor, offset or page class still collects its list before slicing it:
// each pages in its store (#1408), so a new one that collects is a
// regression the ledger would otherwise record without complaint.
func apiReviewPagedInStore(t *testing.T, out []apiReviewOperation) {
	t.Helper()
	for _, e := range out {
		paged := strings.HasPrefix(e.Pagination, "cursor") ||
			strings.HasPrefix(e.Pagination, "offset") ||
			strings.HasPrefix(e.Pagination, "page")
		if e.State == "implemented" && paged && strings.Contains(e.Pagination, "collect") {
			t.Errorf("%s declares a paging class but collects its list: %s", e.Route, e.Pagination)
		}
	}
}

// apiReviewEvidenceExists fails when an entry cites a source twice or one
// the repository no longer has: a moved or deleted file would otherwise
// stay in the review record as evidence nobody can open. An entry may
// name a test after ": " or a section after "#".
func apiReviewEvidenceExists(t *testing.T, root string, out []apiReviewOperation) {
	t.Helper()
	for _, e := range out {
		seen := map[string]bool{}
		for _, evidence := range e.Evidence {
			if seen[evidence] {
				t.Errorf("%s cites %s twice", e.Route, evidence)
			}
			seen[evidence] = true
			file, _, _ := strings.Cut(evidence, ": ")
			file, _, _ = strings.Cut(file, "#")
			if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(file))); err != nil {
				t.Errorf("%s cites %s: %v", e.Route, evidence, err)
			}
		}
	}
}

// TestUnitAPIReviewKeepsOperationEvidence: a served project repository or
// cleanup operation keeps its persistence family's sources, its own
// reviewed sources and the reliability/limits sources, in that order,
// whatever served state the router gives it; a stub keeps only its 501
// account and is not promoted (#1804).
func TestUnitAPIReviewKeepsOperationEvidence(t *testing.T) {
	const (
		attach  = "PUT /access/api/v1/projects/_/attach/repositories/{repoName}/{targetProjectKey}"
		create  = "POST /artifactory/api/cleanup/packages/policies/{policyKey}"
		run     = "PUT /artifactory/api/cleanup/packages/policies/{policyKey}/run"
		partial = "partial: handwritten override of generated operation"
	)
	binding := []string{
		"internal/access/core/project/repositories.go",
		"internal/artifacts/core/repos/api.go",
		"test/server/access/project_repository_bindings_test.go",
	}
	policy := []string{
		"internal/retention/core/cleanup/policies.go",
		"test/server/retention/policies_test.go",
		"internal/app/storetest/cleanup_policies.go",
	}
	execution := []string{
		"internal/retention/adapters/http/runs.go",
		"internal/retention/adapters/http/idempotency.go",
		"internal/retention/core/cleanup/runs.go",
		"internal/retention/core/cleanup/executor.go",
		"test/server/retention/runs_test.go",
		"internal/app/runtime_schedules_test.go",
	}
	reliability := []string{"docs/research/decisions/0043-api-reliability.md", "internal/app/limits.go"}
	family := func(route string) (string, []string) {
		_, path, _ := strings.Cut(route, " ")
		name, _, evidence := apiReviewPersistence(path)
		return name, evidence
	}
	served := func(route string, own []string) (string, []string) {
		name, evidence := family(route)
		return name, slices.Concat(evidence, own, reliability)
	}
	cases := []struct {
		route, id, state, effects string
		own                       []string
	}{
		{attach, "attachRepositoryToProject", "implemented", "atomic repository configuration/binding", binding},
		{attach, "attachRepositoryToProject", partial, "atomic repository configuration/binding", binding},
		{create, "createPackageCleanupPolicy", "implemented", "atomic policy generation", policy},
		{create, "createPackageCleanupPolicy", partial, "atomic policy generation", policy},
		{run, "runPackageCleanupPolicy", "implemented", "atomic integer run/trigger", execution},
	}
	for _, c := range cases {
		e := apiReviewOperation{Route: c.route, OperationID: c.id, State: c.state, Handler: "handler.go"}
		apiReviewPolicy(&e)
		wantFamily, want := served(c.route, c.own)
		if e.State != c.state || e.Family != wantFamily || !slices.Equal(e.Evidence, want) ||
			!strings.HasPrefix(e.Effects, c.effects) {
			t.Errorf("%s (%s):\n got state %q family %q effects %q evidence %v\nwant state %q family %q effects %q... evidence %v",
				c.id, c.state, e.State, e.Family, e.Effects, e.Evidence, c.state, wantFamily, c.effects, want)
		}
	}
	for _, c := range []struct{ route, id string }{
		{attach, "attachRepositoryToProject"},
		{create, "createPackageCleanupPolicy"},
		{run, "runPackageCleanupPolicy"},
	} {
		e := apiReviewOperation{Route: c.route, OperationID: c.id, State: "stub: 501", Handler: handwrittenStubHandler}
		apiReviewPolicy(&e)
		want := []string{handwrittenStubHandler, "internal/app/stub_test.go: TestAccUnimplementedOperationsAnswer501"}
		if e.State != "stub: 501" || !slices.Equal(e.Evidence, want) ||
			!strings.HasPrefix(e.Effects, "no operation effect") || strings.Contains(e.Admission, "project guard") {
			t.Errorf("stub %s: got state %q effects %q admission %q evidence %v",
				c.id, e.State, e.Effects, e.Admission, e.Evidence)
		}
	}
}

func apiReviewCleanupCoordination(e *apiReviewOperation) {
	if strings.HasPrefix(e.State, "stub:") || e.OperationID != "coordinateRepositoryCleanup" {
		return
	}
	e.Family = "federated-cleanup-exclusion"
	e.Effects = "durable participant barrier, terminal reservation identity, and bounded coordinator outcome lookup; no artifact deletion; release requires irreversible abort or applied committed repository watermark"
	e.Retry = "idempotent for an immutable owner/operation/repository/version binding; no expiry-based release; unavailable or ambiguous outcome retains exclusion"
	e.Pagination = "one explicit batch of 1–64 immutable version identities; bounded signed request/reply; no blob traversal"
	e.Admission += "; paired request-bound signature, current federation grant, enabled reciprocal repository binding and coordinator outcome proof"
	e.Evidence = append(
		e.Evidence,
		"internal/federation/core/cleanup/coordination.go",
		"internal/federation/core/cleanup/coordination_receiver.go",
		"internal/federation/adapters/peer/cleanup.go",
	)
}

// distributionPath reports whether path is one of DIST-05's seven
// distribution operations (#2099): distribute, abort, the edge list and
// the four tracker status reads, DIST-06's remote delete (#2100), or
// DIST-07's dynamic distribution and four maintenance operations (#2101).
func distributionPath(path string) bool {
	switch path {
	case "/distribution/api/v1/distribution/{release_bundle_name}/{release_bundle_version}",
		"/distribution/api/v1/dynamic/distribute",
		"/distribution/api/v1/maintenance/distributeByLastDays",
		"/distribution/api/v1/maintenance/execute/{actionType}",
		"/distribution/api/v1/maintenance/generate_token/{actionType}",
		"/distribution/api/v1/maintenance/stuck_distributions",
		"/distribution/api/v1/distribution/{release_bundle_name}/{release_bundle_version}/abort",
		"/distribution/api/v1/distribution/{release_bundle_name}/{release_bundle_version}/delete",
		"/distribution/api/v1/distribution/edge_nodes",
		"/distribution/api/v1/release_bundle/distribution",
		"/distribution/api/v1/release_bundle/{release_bundle_name}/distribution",
		"/distribution/api/v1/release_bundle/{release_bundle_name}/{release_bundle_version}/distribution",
		"/distribution/api/v1/release_bundle/{release_bundle_name}/{release_bundle_version}/distribution/{distribution_tracker}":
		return true
	}
	return false
}
