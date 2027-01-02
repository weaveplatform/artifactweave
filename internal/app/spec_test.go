package app

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/go-chi/chi/v5"

	"github.com/weaveplatform/artifactweave/api"
	accesshttp "github.com/weaveplatform/artifactweave/internal/access/adapters/http"
	artifactshttp "github.com/weaveplatform/artifactweave/internal/artifacts/adapters/http"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	configurationhttp "github.com/weaveplatform/artifactweave/internal/configuration/adapters/http"
	evidencehttp "github.com/weaveplatform/artifactweave/internal/evidence/adapters/http"
	"github.com/weaveplatform/artifactweave/internal/gateway/onemodel"
	accessgen "github.com/weaveplatform/artifactweave/internal/platform/gen/access"
	artgen "github.com/weaveplatform/artifactweave/internal/platform/gen/artifactory"
	distributiongen "github.com/weaveplatform/artifactweave/internal/platform/gen/distribution"
	eventgen "github.com/weaveplatform/artifactweave/internal/platform/gen/event"
	evidencegen "github.com/weaveplatform/artifactweave/internal/platform/gen/evidence"
	gridgen "github.com/weaveplatform/artifactweave/internal/platform/gen/grid"
	lifecyclegen "github.com/weaveplatform/artifactweave/internal/platform/gen/lifecycle"
	onemodelgen "github.com/weaveplatform/artifactweave/internal/platform/gen/onemodel"
	peergen "github.com/weaveplatform/artifactweave/internal/platform/gen/peer"
	pfedgen "github.com/weaveplatform/artifactweave/internal/platform/gen/pfed"
	workergen "github.com/weaveplatform/artifactweave/internal/platform/gen/worker"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/repopath"
	releaseshttp "github.com/weaveplatform/artifactweave/internal/releases/adapters/http"
	workershttp "github.com/weaveplatform/artifactweave/internal/workers/adapters/http"
)

// specFiles is every bundled service spec, so a new service is checked
// without editing the tests.
var specFiles = api.SpecFiles

func loadSpec(t *testing.T, name string) *openapi3.T {
	t.Helper()
	root := repopath.Root(t)
	loader := openapi3.NewLoader()
	doc, err := loader.LoadFromFile(filepath.Join(root, "api", name))
	if err != nil {
		t.Fatalf("load %s: %v", name, err)
	}
	if err := doc.Validate(context.Background()); err != nil {
		t.Fatalf("validate %s: %v", name, err)
	}
	return doc
}

// TestAccOpenAPIFieldDescriptions enforces docs/implementation/api-description-conventions.md:
// every property and parameter is described, and the description opens with
// its presence, matching the schema's required list.
func TestAccOpenAPIFieldDescriptions(t *testing.T) {
	for _, name := range specFiles {
		doc := loadSpec(t, name)
		var problems []string
		seen := map[*openapi3.Schema]bool{}
		// Scaffolded fragments carry x-draft and TODO(author) placeholders until
		// an author writes the descriptions; they are generated and served (501)
		// but not held to the conventions yet.
		for schemaName, ref := range doc.Components.Schemas {
			if isDraft(ref.Value.Extensions) {
				continue
			}
			checkSchema(name+"#"+schemaName, ref.Value, seen, &problems)
		}
		for path, item := range doc.Paths.Map() {
			for method, op := range item.Operations() {
				if isDraft(op.Extensions) {
					continue
				}
				where := name + " " + method + " " + path
				for _, p := range op.Parameters {
					checkParameter(where, p.Value, &problems)
				}
				if op.RequestBody != nil && op.RequestBody.Value != nil {
					for _, mt := range op.RequestBody.Value.Content {
						if mt.Schema != nil {
							checkSchema(where+" request", mt.Schema.Value, seen, &problems)
						}
					}
				}
				for status, resp := range op.Responses.Map() {
					for _, mt := range resp.Value.Content {
						if mt.Schema != nil {
							checkSchema(where+" response "+status, mt.Schema.Value, seen, &problems)
						}
					}
				}
			}
		}
		sort.Strings(problems)
		for _, p := range problems {
			t.Error(p)
		}
	}
}

func isDraft(ext map[string]any) bool {
	v, ok := ext["x-draft"]
	return ok && v == true
}

func checkSchema(
	where string,
	s *openapi3.Schema,
	seen map[*openapi3.Schema]bool,
	problems *[]string,
) {
	if s == nil || seen[s] {
		return
	}
	seen[s] = true
	required := map[string]bool{}
	for _, r := range s.Required {
		required[r] = true
	}
	for propName, ref := range s.Properties {
		prop := ref.Value
		want := "Optional within this object."
		if required[propName] {
			want = "Required within this object."
		}
		if !strings.HasPrefix(prop.Description, want) {
			*problems = append(*problems, where+"."+propName+": description must start with "+want)
		}
		checkSchema(where+"."+propName, prop, seen, problems)
	}
	if s.Items != nil {
		checkSchema(where+"[]", s.Items.Value, seen, problems)
	}
	for _, sub := range s.AllOf {
		checkSchema(where, sub.Value, seen, problems)
	}
}

func checkParameter(where string, p *openapi3.Parameter, problems *[]string) {
	presence := "Optional"
	if p.Required {
		presence = "Required"
	}
	want := presence + " " + p.In + " parameter."
	if !strings.HasPrefix(p.Description, want) {
		*problems = append(*problems, where+" param "+p.Name+": description must start with "+want)
	}
}

// generatedMux mounts one bundled spec's generated server on a router.
type generatedMux struct {
	spec  string
	mount func(chi.Router)
}

// generatedMuxes is every generated server TestAccHandwrittenRoutesNotGenerated
// checks against its spec. TestAccPeerServiceOutsideParityOracle reads it
// too, so the peer service, which the parity oracle never sees, cannot drop
// out of the one check that holds its mux to its document.
func generatedMuxes() []generatedMux {
	return []generatedMux{
		{"artifactory.openapi.yaml", func(r chi.Router) {
			artgen.HandlerWithOptions(
				artgen.NewStrictHandler(artifactoryServer{
					SecurityAPI:       &accesshttp.SecurityAPI{},
					SystemAPI:         &configurationhttp.SystemAPI{},
					ArtifactoryAPI:    &artifactshttp.ArtifactoryAPI{},
					ReleaseBundlesAPI: &releaseshttp.ReleaseBundlesAPI{},
				}, nil),
				artgen.ChiServerOptions{BaseRouter: r},
			)
		}},
		{"access.openapi.yaml", func(r chi.Router) {
			accessgen.HandlerWithOptions(
				accessgen.NewStrictHandler(
					accessServer{AccessService: &accesshttp.AccessService{}},
					nil,
				),
				accessgen.ChiServerOptions{BaseRouter: r},
			)
		}},
		{"event.openapi.yaml", func(r chi.Router) {
			eventgen.HandlerWithOptions(
				eventgen.NewStrictHandler(eventService{}, nil),
				eventgen.ChiServerOptions{BaseRouter: r},
			)
		}},
		{"distribution.openapi.yaml", func(r chi.Router) {
			distributiongen.HandlerWithOptions(
				distributiongen.NewStrictHandler(
					distributionService{DistributionAPI: &releaseshttp.DistributionAPI{}},
					nil,
				),
				distributiongen.ChiServerOptions{BaseRouter: r},
			)
		}},
		{"worker.openapi.yaml", func(r chi.Router) {
			workergen.HandlerWithOptions(
				workergen.NewStrictHandler(workerService{WorkersAPI: &workershttp.WorkersAPI{}}, nil),
				workergen.ChiServerOptions{BaseRouter: r},
			)
		}},
		{"pfed.openapi.yaml", func(r chi.Router) {
			pfedgen.HandlerWithOptions(
				pfedgen.NewStrictHandler(pfedService{}, nil),
				pfedgen.ChiServerOptions{BaseRouter: r},
			)
		}},
		{"grid.openapi.yaml", func(r chi.Router) {
			gridgen.HandlerWithOptions(
				gridgen.NewStrictHandler(gridService{}, nil),
				gridgen.ChiServerOptions{BaseRouter: r},
			)
		}},
		{"evidence.openapi.yaml", func(r chi.Router) {
			evidencegen.HandlerWithOptions(
				evidencegen.NewStrictHandler(evidencehttp.EvidenceAPI{}, nil),
				evidencegen.ChiServerOptions{BaseRouter: r},
			)
		}},
		{"lifecycle.openapi.yaml", func(r chi.Router) {
			lifecyclegen.HandlerWithOptions(
				lifecyclegen.NewStrictHandler(lifecycleService{LifecycleAPI: &releaseshttp.LifecycleAPI{}}, nil),
				lifecyclegen.ChiServerOptions{BaseRouter: r},
			)
		}},
		{"onemodel.openapi.yaml", func(r chi.Router) {
			onemodelgen.HandlerWithOptions(onemodel.New(nil, nil, nil), onemodelgen.ChiServerOptions{BaseRouter: r})
		}},
		{peerSpec, func(r chi.Router) {
			peergen.HandlerWithOptions(
				peergen.NewStrictHandler(peerService{}, nil),
				peergen.ChiServerOptions{BaseRouter: r},
			)
		}},
	}
}

// TestAccHandwrittenRoutesNotGenerated asserts that every operation marked
// x-handwritten is excluded from the generated mux (decision 0002), and that
// every other operation is present, so the exclusion cannot silently widen.
func TestAccHandwrittenRoutesNotGenerated(t *testing.T) {
	gens := generatedMuxes()
	covered := map[string]bool{}
	for _, g := range gens {
		covered[g.spec] = true
	}
	for _, name := range specFiles {
		if !covered[name] {
			t.Errorf("%s has no generated mux in this test; add it so its routes are checked", name)
		}
	}
	for _, g := range gens {
		doc := loadSpec(t, g.spec)
		r := chi.NewRouter()
		g.mount(r)
		checked := 0
		for path, item := range doc.Paths.Map() {
			for method, op := range item.Operations() {
				handwritten := false
				if v, ok := op.Extensions["x-handwritten"]; ok {
					handwritten, _ = v.(bool)
				}
				rctx := chi.NewRouteContext()
				matched := r.Match(rctx, method, path)
				if handwritten && matched {
					t.Errorf(
						"%s %s %s is x-handwritten but the generated mux claims it",
						g.spec,
						method,
						path,
					)
				}
				if !handwritten && !matched {
					t.Errorf(
						"%s %s %s is not x-handwritten but the generated mux lacks it",
						g.spec,
						method,
						path,
					)
				}
				checked++
			}
		}
		if checked == 0 {
			t.Fatalf("%s: no operations checked", g.spec)
		}
	}
}

// TestAccHandwrittenRoutesServed proves the hand-written operations really are
// served by the full router, so excluding them from generation leaves no gap.
func TestAccHandwrittenRoutesServed(t *testing.T) {
	h := testHandler()
	for _, name := range specFiles {
		doc := loadSpec(t, name)
		prefix := doc.Servers[0].URL
		for path, item := range doc.Paths.Map() {
			for method, op := range item.Operations() {
				if v, ok := op.Extensions["x-handwritten"]; !ok || v != true {
					continue
				}
				// A native protocol route needs a repository of its own type;
				// these template requests cannot exercise pkgroute dispatch.
				if v, ok := op.Extensions["x-native-protocol"]; ok && v == true {
					continue
				}
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, httptest.NewRequest(method, prefix+path, nil))
				if rec.Code == http.StatusNotFound || rec.Code == http.StatusMethodNotAllowed {
					t.Errorf(
						"%s %s%s: hand-written route not served (%d)",
						method,
						prefix,
						path,
						rec.Code,
					)
				}
			}
		}
	}
}

// TestAccCargoNativeSpecRoutes checks every Cargo operation marked as owned by
// pkgroute against the full router. This catches a future spec addition that
// would otherwise skip stub registration but have no Cargo handler.
func TestAccCargoNativeSpecRoutes(t *testing.T) {
	w := newItemWorld(t, false)
	if err := w.db.Repos().Create(t.Context(), *repo.Defaults(&repo.Config{
		Key: "cargo-native", Class: repo.Local, PackageType: repo.Cargo,
	})); err != nil {
		t.Fatal(err)
	}
	type want struct {
		status int
		text   string
	}
	cases := map[string]want{
		"GET /api/cargo/{repoKey}/index/config.json": {200, `"dl"`},
		"GET /api/cargo/{repoKey}/index/{indexPath}": {
			404,
			"Cargo index path not found",
		},
		"PUT /api/cargo/{repoKey}/api/v1/crates/new": {
			400,
			"invalid Cargo publish body",
		},
		"GET /api/cargo/{repoKey}/api/v1/crates/{crateName}/{version}/download": {
			404,
			"Cargo crate not found",
		},
		"GET /api/cargo/{repoKey}/api/v1/crates/{crateName}": {
			404,
			"Cargo crate not found",
		},
		"DELETE /api/cargo/{repoKey}/api/v1/crates/{crateName}/{version}/yank": {
			400,
			"invalid Cargo crate identity",
		},
		"PUT /api/cargo/{repoKey}/api/v1/crates/{crateName}/{version}/unyank": {
			400,
			"invalid Cargo crate identity",
		},
	}
	seen := map[string]bool{}
	doc := loadSpec(t, "artifactory.openapi.yaml")
	for path, item := range doc.Paths.Map() {
		for method, op := range item.Operations() {
			if op.Extensions["x-native-protocol"] != true ||
				!strings.HasPrefix(path, "/api/cargo/") {
				continue
			}
			key := method + " " + path
			want, ok := cases[key]
			if !ok {
				t.Fatalf("native Cargo spec operation lacks route test: %s", key)
			}
			seen[key] = true
			url := strings.NewReplacer("{repoKey}", "cargo-native", "{indexPath}", "bad", "{crateName}", "hello_world", "{version}", "invalid").
				Replace(path)
			got := w.do(method, "/artifactory"+url, "admin", "")
			if got.Code != want.status || !strings.Contains(got.Body.String(), want.text) {
				t.Errorf(
					"%s: got %d %s, want %d containing %q",
					key,
					got.Code,
					got.Body.String(),
					want.status,
					want.text,
				)
			}
		}
	}
	if len(seen) != len(cases) {
		t.Fatalf("tested %d Cargo operations, expected %d", len(seen), len(cases))
	}

	// The skip is limited to x-native-protocol: an unrelated handwritten
	// operation still receives the normal 501 stub when no handler owns it.
	bare := chi.NewRouter()
	registerHandwrittenStubs(bare, slog.Default())
	response := do(t, bare, http.MethodGet, "/artifactory/api/system/ping", nil, "")
	if response.Code != http.StatusNotImplemented ||
		!strings.Contains(response.Body.String(), "specified but not implemented yet") {
		t.Fatalf("unclaimed handwritten operation: %d %s", response.Code, response.Body.String())
	}
}
