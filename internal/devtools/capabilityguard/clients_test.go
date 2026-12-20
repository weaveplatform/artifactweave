package capabilityguard

import (
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	inventory "github.com/weaveplatform/artifactweave/internal/devtools/capabilityinventory"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/repopath"
)

const (
	schemaName = "sources/provider-schema.json"
	npmRecipe  = "docs/client-recipes/src/npm.json"
)

func TestUnitClientItemsReadEverySource(t *testing.T) {
	items, err := ClientItems(tree)
	if err != nil {
		t.Fatal(err)
	}
	not := []string{"partial", "stub", "refused", "absent", "inert"}
	const generic = "docs/client-recipes/src/generic.json"
	want := []Item{
		// A scenario declares it: covered, any runtime.
		{"provider resource", "provider-resource", "jfrog/artifactory/resource/artifactory_local_npm_repository", nil, schemaName},
		{"provider resource", "provider-resource", "jfrog/artifactory/resource/artifactory_old_thing", not, schemaName},
		// Declared only in a module of a scenario.
		{"provider data source", "provider-resource", "jfrog/artifactory/data/artifactory_file", nil, schemaName},
		// Declared only under .terraform, which is not a scenario.
		{"provider resource", "provider-resource", "jfrog/platform/resource/platform_scim_user", not, schemaName},
		// An ephemeral resource takes the resource form.
		{"provider resource", "provider-resource", "jfrog/platform/resource/platform_token", not, schemaName},
		// A type with no recipe: every cell uncovered, and no publish to R.
		{"client operation", "client-workflow", "generic/L/publish", not, generic},
		{"client operation", "client-workflow", "generic/L/install", not, generic},
		{"client operation", "client-workflow", "generic/R/install", not, generic},
		// The recipe claims publish for LV and install for LRV.
		{"client operation", "client-workflow", "npm/L/publish", nil, npmRecipe},
		{"client operation", "client-workflow", "npm/L/install", nil, npmRecipe},
		{"client operation", "client-workflow", "npm/R/install", nil, npmRecipe},
		{"client operation", "client-workflow", "npm/V/publish", nil, npmRecipe},
		{"client operation", "client-workflow", "npm/V/install", nil, npmRecipe},
		{"client operation", "client-workflow", "npm/F/publish", not, npmRecipe},
		{"client operation", "client-workflow", "npm/F/install", not, npmRecipe},
	}
	if !reflect.DeepEqual(items, want) {
		t.Errorf("ClientItems:\n got %s\nwant %s", describe(items), describe(want))
	}
	for _, it := range items {
		if strings.HasSuffix(it.Subject, "/R/publish") {
			t.Errorf("%s: publish to a remote repository is not an item", it.Key())
		}
		if !slices.ContainsFunc(inventory.Kinds, func(k inventory.Kind) bool {
			return k.Name == it.RowKind && k.Subject.MatchString(it.Subject)
		}) {
			t.Errorf("%s: no registered kind takes this subject", it.Key())
		}
	}
}

func TestUnitClientSourcesReadFailures(t *testing.T) {
	for _, tc := range []struct {
		name   string
		break_ func(t *testing.T, root string)
		want   string
	}{
		{"no name list", func(t *testing.T, root string) { remove(t, root, ProviderSchemaPath) }, schemaName},
		{"no scenario tree", func(t *testing.T, root string) { remove(t, root, ScenariosPath) }, "read the scenarios under"},
		{"no format inventory", func(t *testing.T, root string) { remove(t, root, FormatInventoryPath) }, FormatInventoryPath},
		{"empty format inventory", func(t *testing.T, root string) { put(t, root, FormatInventoryPath, `{"rows": []}`) }, "holds no route"},
		{"recipe that is not JSON", func(t *testing.T, root string) { put(t, root, npmRecipe, "{") }, npmRecipe},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			if err := os.CopyFS(root, os.DirFS(tree)); err != nil {
				t.Fatal(err)
			}
			tc.break_(t, root)
			_, err := ClientItems(root)
			if err == nil || !strings.Contains(filepath.ToSlash(err.Error()), tc.want) {
				t.Errorf("ClientItems error = %v, want one containing %q", err, tc.want)
			}
		})
	}
}

const (
	scimUser   = "jfrog/platform/resource/platform_scim_user"
	npmRepo    = "jfrog/artifactory/resource/artifactory_local_npm_repository"
	fileData   = "jfrog/artifactory/data/artifactory_file"
	npmFPub    = "npm/F/publish"
	npmLPub    = "npm/L/publish"
	clientGap  = "GAP-CLIENT-0001"
	scenarioA  = "deploy/artifactweave/terraform/scenario-a"
	clientFile = "client-workflows.json"
)

// clientSet is a fully mapped synthetic inventory with its sources and an
// empty list: the valid state each case of TestUnitClientGuardRejects breaks
// once.
type clientSet struct {
	inv     inventory.Inventory
	sources ClientSources
	lists   map[string][]string
}

func validClientSet() *clientSet {
	s := &clientSet{
		sources: ClientSources{
			Schema:      fixtureSchema(),
			Resources:   map[string][]string{"artifactory_local_npm_repository": {scenarioA}, "null_resource": {scenarioA}},
			DataSources: map[string][]string{"artifactory_file": {scenarioA}},
			Formats:     []FormatRow{{Type: "generic", Classes: "LR"}, {Type: "npm", Classes: "LRVF"}},
			Recipes:     map[string]Recipe{"npm": {Publish: "LV", Install: "LRV"}},
		},
		// The gaps list belongs to the other guard; this one must not read it.
		lists: map[string][]string{ListClients: {}, ListGaps: {"operation GET /x"}},
	}
	s.inv = inventory.Inventory{
		Gaps:  inventory.GapFile{Schema: 1, Gaps: []inventory.Gap{{ID: clientGap, Status: inventory.StatusOpen}}},
		Files: map[string]inventory.KindFile{},
	}
	for _, it := range s.sources.Items() {
		file := s.inv.Files[it.RowKind]
		file.Schema, file.Kind = 1, it.RowKind
		row := inventory.Row{Subject: it.Subject, Schema: inventory.SchemaPresent, Runtime: inventory.RuntimePartial, Gap: clientGap}
		if len(it.Runtimes) == 0 {
			// A covered item may be delivered.
			row.Runtime, row.Gap = inventory.RuntimeDelivered, ""
		}
		file.Rows = append(file.Rows, row)
		s.inv.Files[it.RowKind] = file
	}
	// Rows of the two kinds in forms other tickets own; the guard ignores
	// them.
	for kind, subject := range map[string]string{
		"provider-resource": "jfrog/xray",
		"client-workflow":   "npm/limitation/no-yank",
	} {
		file := s.inv.Files[kind]
		file.Rows = append(file.Rows, inventory.Row{Subject: subject, Schema: inventory.SchemaAbsent, Runtime: inventory.RuntimeAbsent, Gap: clientGap})
		s.inv.Files[kind] = file
	}
	return s
}

func (s *clientSet) dropRow(kind, subject string) {
	file := s.inv.Files[kind]
	file.Rows = slices.DeleteFunc(slices.Clone(file.Rows), func(r inventory.Row) bool { return r.Subject == subject })
	s.inv.Files[kind] = file
}

func (s *clientSet) setRow(kind, subject string, change func(*inventory.Row)) {
	for i := range s.inv.Files[kind].Rows {
		if s.inv.Files[kind].Rows[i].Subject == subject {
			change(&s.inv.Files[kind].Rows[i])
		}
	}
}

func (s *clientSet) addRow(kind, subject string) {
	file := s.inv.Files[kind]
	file.Rows = append(slices.Clone(file.Rows), inventory.Row{Subject: subject, Schema: inventory.SchemaPresent, Runtime: inventory.RuntimePartial, Gap: clientGap})
	s.inv.Files[kind] = file
}

func TestUnitClientGuardRejects(t *testing.T) {
	delivered := func(r *inventory.Row) { r.Runtime, r.Gap = inventory.RuntimeDelivered, "" }
	for _, tc := range []struct {
		name   string
		mutate func(*clientSet)
		// want is a fragment of one problem; empty means no problem at all.
		want string
	}{
		{"fully mapped, empty list", func(*clientSet) {}, ""},
		{
			"row is not mapped",
			func(s *clientSet) {
				s.setRow("provider-resource", scimUser, func(r *inventory.Row) { r.Runtime, r.Gap = inventory.RuntimeAbsent, "" })
			},
			"provider-resources.json: provider-resource " + scimUser + " has a row that is not mapped: cite an open gap",
		},
		{
			"provider: unmapped resource",
			func(s *clientSet) { s.dropRow("provider-resource", scimUser) },
			"provider-resources.json: unmapped provider resource: provider-resource jfrog/platform/resource/platform_scim_user",
		},
		{
			"provider: unmapped data source",
			func(s *clientSet) { s.dropRow("provider-resource", fileData) },
			"unmapped provider data source: provider-resource jfrog/artifactory/data/artifactory_file",
		},
		{
			"provider: delivered row for a name no scenario declares",
			func(s *clientSet) { s.setRow("provider-resource", scimUser, delivered) },
			"provider-resource " + scimUser + ` is "delivered" but no scenario under deploy/artifactweave/terraform declares it`,
		},
		{
			"client operation: unmapped cell",
			func(s *clientSet) { s.dropRow("client-workflow", npmFPub) },
			clientFile + ": unmapped client operation: client-workflow npm/F/publish",
		},
		{
			"client operation: delivered row for a cell the recipe does not claim",
			func(s *clientSet) { s.setRow("client-workflow", npmFPub, delivered) },
			`client-workflow npm/F/publish is "delivered" but docs/client-recipes/src/npm.json does not claim publish for class F`,
		},
		{
			"client operation: delivered row for a type with no recipe",
			func(s *clientSet) { s.setRow("client-workflow", "generic/R/install", delivered) },
			`client-workflow generic/R/install is "delivered" but docs/client-recipes/src/generic.json does not claim install for class R`,
		},
		{
			"scenario declares a resource the list lacks",
			func(s *clientSet) { s.sources.Resources["artifactory_x"] = []string{scenarioA} },
			schemaName + ": " + scenarioA + " declares artifactory_x, which sources/provider-schema.json does not list; run make terraform TERRAFORM_SCHEMA=write",
		},
		{
			"scenario declares a data source the list lacks",
			func(s *clientSet) { s.sources.DataSources["platform_y"] = []string{scenarioA} },
			scenarioA + " declares platform_y, which sources/provider-schema.json does not list",
		},
		{
			"client operation: recipe claims a class the type does not register",
			func(s *clientSet) {
				// The type loses class F, and its F cells and their rows with
				// it, while the recipe goes on claiming publish for F.
				s.sources.Formats[1].Classes = "LRV"
				s.sources.Recipes["npm"] = Recipe{Publish: "LVF", Install: "LRV"}
				s.dropRow("client-workflow", "npm/F/publish")
				s.dropRow("client-workflow", "npm/F/install")
			},
			clientFile + ": recipe npm claims publish for class F, which the format inventory does not register",
		},
		{
			"provider row whose name no longer exists",
			func(s *clientSet) { s.addRow("provider-resource", "jfrog/artifactory/resource/artifactory_gone") },
			"provider-resource jfrog/artifactory/resource/artifactory_gone: matches no provider resource; remove the row",
		},
		{
			"cell row whose cell no longer exists",
			func(s *clientSet) { s.addRow("client-workflow", "npm/R/publish") },
			"client-workflow npm/R/publish: matches no format cell; remove the row",
		},
		{
			"stale unmapped key: the row is mapped",
			func(s *clientSet) { s.lists[ListClients] = []string{"client-workflow " + npmLPub} },
			"unmapped-clients.json: stale unmapped key (mapped): client-workflow " + npmLPub,
		},
		{
			"stale unmapped key: the item is gone and has no row",
			func(s *clientSet) {
				s.lists[ListClients] = []string{"provider-resource jfrog/artifactory/resource/artifactory_gone"}
			},
			"unmapped-clients.json: stale unmapped key (no longer a gap): provider-resource jfrog/artifactory/resource/artifactory_gone",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := validClientSet()
			tc.mutate(s)
			problems := CheckClients(s.inv, s.sources, s.lists)
			if tc.want == "" {
				for _, p := range problems {
					t.Errorf("unexpected problem: %s", p)
				}
				return
			}
			if len(problems) != 1 || !strings.Contains(problems[0].String(), tc.want) {
				t.Errorf("want exactly one problem containing %q; got %q", tc.want, text(problems))
			}
		})
	}

	// The scenarios' types of other providers are not JFrog names the list
	// could lack.
	if s := validClientSet(); len(s.sources.Resources["null_resource"]) == 0 {
		t.Fatal("the valid set lost its null_resource")
	}
	// Listed items are excused in both unmapped states.
	s := validClientSet()
	s.dropRow("provider-resource", npmRepo)
	s.setRow("client-workflow", npmFPub, func(r *inventory.Row) { r.Gap = "" })
	keys := Unmapped(s.inv, s.sources.Items())
	if want := []string{"client-workflow " + npmFPub, "provider-resource " + npmRepo}; !slices.Equal(keys, want) {
		t.Fatalf("Unmapped = %q, want %q", keys, want)
	}
	s.lists[ListClients] = keys
	for _, p := range CheckClients(s.inv, s.sources, s.lists) {
		t.Errorf("unexpected problem with the items listed: %s", p)
	}
}

func TestUnitClientGuardPassesOnTheRepository(t *testing.T) {
	root := repopath.Root(t)
	dir := repopath.Path(t, inventoryDir)
	inv, problems := inventory.Load(dir)
	for _, p := range problems {
		t.Errorf("load: %s", p)
	}
	sources, err := ReadClientSources(root)
	if err != nil {
		t.Fatal(err)
	}
	lists, err := ReadLists(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range CheckClients(inv, sources, lists) {
		t.Error(p)
	}
	if len(sources.Resources) == 0 || len(sources.DataSources) == 0 {
		t.Errorf("the scenarios declare %d resource types and %d data source types; an empty set proves nothing",
			len(sources.Resources), len(sources.DataSources))
	}
	items := sources.Items()
	for _, label := range []string{LabelProviderResource, LabelProviderDataSource, LabelClientOperation} {
		if !slices.ContainsFunc(items, func(it Item) bool { return it.Label == label }) {
			t.Errorf("the live set holds no %s", label)
		}
	}
	// Every type the scenarios declare for a pinned provider is covered, so
	// a list that lost its names cannot pass.
	covered := 0
	for _, it := range items {
		if it.RowKind == "provider-resource" && len(it.Runtimes) == 0 {
			covered++
		}
	}
	declared := 0
	for _, name := range slices.Concat(slices.Collect(maps.Keys(sources.Resources)), slices.Collect(maps.Keys(sources.DataSources))) {
		if managed(name, sources.Schema) {
			declared++
		}
	}
	if covered == 0 || covered != declared {
		t.Errorf("%d provider items are covered, but the scenarios declare %d types of the pinned providers", covered, declared)
	}

	// The name list is of the versions test/terraform/run.sh pins. A
	// checkout on Windows gives the script CRLF line ends, which the
	// pattern leaves outside the version.
	script := string(repopath.Read(t, "test/terraform/run.sh"))
	versions := map[string]string{}
	for provider, variable := range map[string]string{
		"artifactory": "ARTIFACTORY_VERSION", "platform": "PLATFORM_VERSION", "project": "PROJECT_VERSION",
	} {
		m := regexp.MustCompile(`(?m)^` + variable + `=([0-9][0-9.]*)`).FindStringSubmatch(script)
		if m == nil {
			t.Fatalf("test/terraform/run.sh pins no %s", variable)
		}
		versions[provider] = m[1]
	}
	if err := sources.Schema.CheckVersions(versions); err != nil {
		t.Error(err)
	}
}
