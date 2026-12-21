package capabilityinventory

import (
	"bytes"
	"encoding/json"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/platform/testkit/repopath"
)

const (
	distributionOperationsPath = inventoryDir + "/sources/distribution-operations.json"
	decisionHandoffsPath       = inventoryDir + "/sources/decision-handoffs.json"
)

// handoffDecisions are the six records that handed contract discovery to
// P20; TestUnitNoDecisionHandsWorkToP20 holds them to the gap IDs instead.
var handoffDecisions = []string{
	"docs/research/decisions/0023-release-bundles-and-distribution.md",
	"docs/research/decisions/0034-npm.md",
	"docs/research/decisions/0037-pypi.md",
	"docs/research/decisions/0038-nuget.md",
	"docs/research/decisions/0040-terraform.md",
	"docs/research/decisions/0041-terraform-backend.md",
}

// distributionArtifactoryPaths are the Artifactory-side path prefixes of
// decision 0023's operation set: the bundle view, bundle retention and the
// trusted keys.
var distributionArtifactoryPaths = []string{
	"/artifactory/api/release",
	"/artifactory/api/v1/bundle/retention",
	"/artifactory/api/security/keys/trusted",
}

type distributionOperations struct {
	Schema       int `json:"schema"`
	ClientSource struct {
		Repository string `json:"repository"`
		Version    string `json:"version"`
		RequiredBy string `json:"required_by"`
	} `json:"client_source"`
	Operations []struct {
		Subject     string `json:"subject"`
		Source      string `json:"source"`
		SourceClass string `json:"source_class"`
		InSpec      bool   `json:"in_spec"`
	} `json:"operations"`
}

type decisionHandoffs struct {
	Schema   int `json:"schema"`
	Handoffs []struct {
		Decision string   `json:"decision"`
		Path     string   `json:"path"`
		Contract string   `json:"contract"`
		Rows     []string `json:"rows"`
		Gap      string   `json:"gap"`
		Phase    string   `json:"phase"`
	} `json:"handoffs"`
}

// readStrict decodes the repository file rel into v, rejecting unknown keys.
func readStrict(t *testing.T, rel string, v any) {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(repopath.Read(t, rel)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		t.Fatalf("%s: %v", rel, err)
	}
}

// committedInventory loads the committed inventory directory.
func committedInventory(t *testing.T) Inventory {
	t.Helper()
	inv, problems := Load(repopath.Path(t, inventoryDir))
	for _, p := range problems {
		t.Error(p)
	}
	return inv
}

// openGap returns the gap id names and whether it is open.
func openGap(inv Inventory, id string) (Gap, bool) {
	for _, g := range inv.Gaps.Gaps {
		if g.ID == id {
			return g, g.Status == StatusOpen
		}
	}
	return Gap{}, false
}

func TestUnitDistributionOperationSetIsMapped(t *testing.T) {
	var src distributionOperations
	readStrict(t, distributionOperationsPath, &src)
	if src.ClientSource.Version == "" {
		t.Error("client_source names no jfrog-client-go version")
	}
	inv := committedInventory(t)
	listed := map[string]bool{}
	specified, outside := 0, 0
	for _, op := range src.Operations {
		if listed[op.Subject] {
			t.Errorf("%s is listed twice", op.Subject)
		}
		listed[op.Subject] = true
		if op.Source == "" || !slices.Contains(sourceClasses, op.SourceClass) {
			t.Errorf("%s: source %q, source_class %q", op.Subject, op.Source, op.SourceClass)
		}
		row, found := inv.Row(operationKind, op.Subject)
		if !found {
			t.Errorf("%s has no operation row", op.Subject)
			continue
		}
		if _, hasSpec := row.Attrs[attrSpec]; hasSpec != op.InSpec {
			t.Errorf("%s: in_spec %t, but the row's attrs.spec is %q", op.Subject, op.InSpec, row.Attrs[attrSpec])
		}
		if op.InSpec {
			specified++
			continue
		}
		outside++
		if row.Attrs[attrOrigin] != OriginResearch {
			t.Errorf("%s is outside the specification and its row's origin is %q, not research", op.Subject, row.Attrs[attrOrigin])
		}
		if _, open := openGap(inv, row.Gap); !open {
			t.Errorf("%s is outside the specification and its row cites no open gap", op.Subject)
		}
	}
	for _, row := range inv.Files[operationKind].Rows {
		if inDistributionSet(row) && !listed[row.Subject] {
			t.Errorf("%s (%s) is a Distribution operation that %s does not list", row.Subject, row.Attrs[attrSpec], distributionOperationsPath)
		}
	}
	t.Logf("specified=%d outside=%d", specified, outside)
}

// inDistributionSet reports whether a spec row belongs to decision 0023's
// operation set.
func inDistributionSet(row Row) bool {
	switch row.Attrs[attrSpec] {
	case "distribution.openapi.yaml":
		return true
	case "artifactory.openapi.yaml":
		_, path, _ := strings.Cut(row.Subject, " ")
		for _, prefix := range distributionArtifactoryPaths {
			if path == prefix || strings.HasPrefix(path, prefix+"/") {
				return true
			}
		}
	}
	return false
}

func TestUnitDecisionHandoffsAreMapped(t *testing.T) {
	var src decisionHandoffs
	readStrict(t, decisionHandoffsPath, &src)
	inv := committedInventory(t)
	decisions := map[string]bool{}
	contracts := map[string]bool{}
	for _, h := range src.Handoffs {
		decisions[h.Decision] = true
		if contracts[h.Contract] {
			t.Errorf("contract %s is listed twice", h.Contract)
		}
		contracts[h.Contract] = true
		if !strings.HasPrefix(h.Path, "docs/research/decisions/"+h.Decision+"-") {
			t.Errorf("%s: path %q is not decision %s", h.Contract, h.Path, h.Decision)
		} else if _, err := os.Stat(repopath.Path(t, h.Path)); err != nil {
			t.Errorf("%s: %v", h.Contract, err)
		}
		if len(h.Rows) == 0 || h.Gap == "" {
			t.Errorf("%s names no row or no gap", h.Contract)
		}
		if g, open := openGap(inv, h.Gap); !open {
			t.Errorf("%s: gap %s is not an open gap", h.Contract, h.Gap)
		} else if g.Phase != h.Phase {
			t.Errorf("%s: gap %s is owned by %s, the entry says %s", h.Contract, h.Gap, g.Phase, h.Phase)
		}
		for _, subject := range h.Rows {
			row, found := inv.Row(operationKind, subject)
			switch {
			case !found:
				t.Errorf("%s: %s has no operation row", h.Contract, subject)
			case row.Gap != h.Gap:
				t.Errorf("%s: %s cites %q, not %s", h.Contract, subject, row.Gap, h.Gap)
			case row.Attrs[attrHandoff] != h.Decision:
				t.Errorf("%s: %s has attrs.handoff %q, not %s", h.Contract, subject, row.Attrs[attrHandoff], h.Decision)
			case row.Attrs[attrApplicability] == "":
				t.Errorf("%s: %s has no attrs.applicability", h.Contract, subject)
			}
		}
	}
	t.Logf("handoffs=%d contracts=%d", len(decisions), len(contracts))
}

// handsWorkToP20 matches the sentences by which a record handed contract
// discovery to P20.
var handsWorkToP20 = regexp.MustCompile(`P20 inventories|P19/P20|P20/P28`)

func TestUnitNoDecisionHandsWorkToP20(t *testing.T) {
	for _, rel := range handoffDecisions {
		body := strings.ReplaceAll(string(repopath.Read(t, rel)), "\r\n", "\n")
		for i, line := range strings.Split(body, "\n") {
			if handsWorkToP20.MatchString(line) {
				t.Errorf("%s:%d hands work to P20: %s", rel, i+1, strings.TrimSpace(line))
			}
		}
	}
}
