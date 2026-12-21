package capabilityinventory_test

// The tests of the committed provider rows read the name list and the
// scenarios through internal/devtools/capabilityguard, which imports this
// package, so they are in the external test package.

import (
	"encoding/json"
	"os"
	"path"
	"slices"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/devtools/capabilityguard"
	"github.com/weaveplatform/artifactweave/internal/devtools/capabilityinventory"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/repopath"
)

const inventoryDir = "docs/implementation/capability-inventory"

// unpinnedPhases is the owning phase of each JFrog provider that is not
// pinned, from the capability roadmap's product rows.
var unpinnedPhases = map[string]string{
	"xray":            "P26",
	"apptrust":        "P25",
	"unifiedpolicy":   "P25",
	"distribution":    "P24",
	"runtime":         "P27",
	"mission-control": "P40",
	"myjfrog":         "P40",
	"pipeline":        "P40",
	"bridge":          "P40",
}

func committed(t *testing.T) (capabilityinventory.Inventory, capabilityguard.ProviderSchema) {
	t.Helper()
	inv, loaded := capabilityinventory.Load(repopath.Path(t, inventoryDir))
	if len(loaded) != 0 {
		t.Fatalf("Load: %v", loaded)
	}
	schema, err := capabilityguard.ReadProviderSchema(repopath.Path(t, capabilityguard.ProviderSchemaPath))
	if err != nil {
		t.Fatal(err)
	}
	return inv, schema
}

func TestUnitProviderRowsFollowTheScenarios(t *testing.T) {
	inv, schema := committed(t)
	resources, dataSources, err := capabilityguard.DeclaredTypes(repopath.Root(t))
	if err != nil {
		t.Fatal(err)
	}
	rows := map[string]capabilityinventory.Row{}
	for _, r := range inv.Files["provider-resource"].Rows {
		rows[r.Subject] = r
	}
	declared, undeclared := 0, 0
	for _, p := range schema.Providers {
		_, name, _ := strings.Cut(p.Source, "/")
		for _, list := range []struct {
			form  string
			types []capabilityguard.ProviderType
			dirs  map[string][]string
		}{
			{"resource", p.Resources, resources},
			{"data", p.DataSources, dataSources},
		} {
			for _, typ := range list.types {
				subject := name + "/" + list.form + "/" + typ.Name
				r, ok := rows[subject]
				if !ok {
					t.Errorf("%s has no row", subject)
					continue
				}
				if typ.Deprecated && r.Attrs["deprecated"] != "true" {
					t.Errorf("%s: the provider deprecates it and attribute deprecated is %q", subject, r.Attrs["deprecated"])
				}
				dirs := list.dirs[typ.Name]
				if len(dirs) == 0 {
					undeclared++
					continue
				}
				declared++
				if r.Runtime != capabilityinventory.RuntimeDelivered || len(r.Evidence) == 0 {
					t.Errorf("%s: a scenario declares it and the row is %s with %d evidence entries", subject, r.Runtime, len(r.Evidence))
				}
				for _, e := range r.Evidence {
					if !slices.Contains(dirs, path.Dir(e.Path)) {
						t.Errorf("%s: evidence %s is no file of a declaring scenario %v", subject, e.Path, dirs)
					}
				}
			}
		}
	}
	t.Logf("declared=%d undeclared=%d", declared, undeclared)
}

func TestUnitEveryJFrogProviderIsOwned(t *testing.T) {
	inv, schema := committed(t)
	data, err := os.ReadFile(repopath.Path(t, inventoryDir+"/"+capabilityinventory.JFrogProvidersFile))
	if err != nil {
		t.Fatal(err)
	}
	var list capabilityinventory.JFrogProviders
	if err := json.Unmarshal(data, &list); err != nil {
		t.Fatal(err)
	}
	var pinned []string
	for _, p := range schema.Providers {
		pinned = append(pinned, path.Base(p.Source))
	}
	rows := inv.Files["provider-resource"].Rows
	if got := capabilityinventory.ProviderOwnerProblems(list.Providers, pinned, rows, inv.Gaps.Gaps, unpinnedPhases); len(got) != 0 {
		t.Errorf("the committed provider rows: %v", got)
	}
	if len(list.Providers) != 12 || !slices.IsSorted(list.Providers) {
		t.Errorf("%s holds %d names, sorted %t", capabilityinventory.JFrogProvidersFile, len(list.Providers), slices.IsSorted(list.Providers))
	}

	gaps := []capabilityinventory.Gap{{ID: "GAP-PROVIDER-0001", Phase: "P26"}}
	xray := capabilityinventory.Row{Subject: "jfrog/xray", Runtime: capabilityinventory.RuntimeAbsent, Gap: "GAP-PROVIDER-0001"}
	phases := map[string]string{"xray": "P26", "extra": "P40"}
	for _, tc := range []struct {
		name   string
		listed []string
		rows   []capabilityinventory.Row
		gaps   []capabilityinventory.Gap
		want   string
	}{
		{
			name:   "a listed provider with no row",
			listed: []string{"artifactory", "extra", "xray"},
			rows:   []capabilityinventory.Row{xray},
			gaps:   gaps,
			want:   "jfrog/extra: the provider is not pinned and has no provider-level row",
		},
		{
			name:   "a provider-level row for a provider the list lacks",
			listed: []string{"artifactory", "xray"},
			rows:   []capabilityinventory.Row{xray, {Subject: "jfrog/gone", Runtime: capabilityinventory.RuntimeAbsent, Gap: "GAP-PROVIDER-0001"}},
			gaps:   gaps,
			want:   "jfrog/gone: no provider gone in " + capabilityinventory.JFrogProvidersFile,
		},
		{
			name:   "a provider-level row whose gap has another phase",
			listed: []string{"artifactory", "xray"},
			rows:   []capabilityinventory.Row{xray},
			gaps:   []capabilityinventory.Gap{{ID: "GAP-PROVIDER-0001", Phase: "P40"}},
			want:   "jfrog/xray: gap GAP-PROVIDER-0001 is owned by P40; the provider's phase is P26",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := capabilityinventory.ProviderOwnerProblems(tc.listed, []string{"artifactory"}, tc.rows, tc.gaps, phases)
			text := make([]string, len(got))
			for i, p := range got {
				text[i] = p.String()
			}
			if !slices.ContainsFunc(text, func(p string) bool { return strings.Contains(p, tc.want) }) {
				t.Errorf("problems %q; want one containing %q", text, tc.want)
			}
		})
	}
}

func TestUnitProviderNamesLeaveTheUnmappedList(t *testing.T) {
	data, err := os.ReadFile(repopath.Path(t, inventoryDir+"/unmapped-clients.json"))
	if err != nil {
		t.Fatal(err)
	}
	var list struct {
		Keys []string `json:"keys"`
	}
	if err := json.Unmarshal(data, &list); err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, key := range list.Keys {
		if strings.HasPrefix(key, "provider-resource ") {
			n++
		}
	}
	if n != 0 {
		t.Errorf("unmapped-clients.json lists %d provider-resource keys; give each name a row in provider-resources.json", n)
	}
}
