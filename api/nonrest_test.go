package api_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/platform/testkit/repopath"
)

// nonRESTFile is the committed list of the contracts JFrog documents that
// are not OpenAPI operations, so the spec oracle cannot see them
// (docs/research/42-non-rest-contracts.md).
const nonRESTFile = "nonrest-contracts.json"

type nonRESTContracts struct {
	Checked   string            `json:"checked"`
	Contracts []nonRESTContract `json:"contracts"`
}

type nonRESTContract struct {
	ID       string   `json:"id"`
	Kind     string   `json:"kind"`
	Group    string   `json:"group"`
	Name     string   `json:"name"`
	Source   string   `json:"source"`
	Evidence string   `json:"evidence"`
	Phases   []string `json:"phases"`
	Members  []string `json:"members,omitempty"`
	Beta     bool     `json:"beta,omitempty"`
}

// The six OneModel services, the ten plugin closures and the Catalog names
// are the complete sets the documentation gave when the file was built. A
// new one on the pages is added here and to the file together.
var (
	graphQLServices = []string{
		"apptrust", "catalog", "evidence", "platform-federation",
		"release-lifecycle-management", "stored-packages",
	}
	pluginClosures = []string{
		"build", "download", "executions", "jobs", "promotions", "realms",
		"replication", "staging", "storage", "upload",
	}
	// catalogNamespaces are written as the Catalog page's queries and
	// JFrog's source write them. The page's prose list says
	// customCatalogLabels, its own mutation and JFrog's Terraform provider
	// say customCatalogLabel, and no field is documented under the plural.
	catalogNamespaces = []string{
		"customCatalogLabel", "customLegalInfo", "publicLegalInfo",
		"publicPackages", "publicSecurityInfo",
	}
	catalogTypes = []string{
		"CustomAssignedLicense", "CustomCatalogLabel", "PublicLicense",
		"PublicPackage", "PublicPackageVersion", "PublicVulnerability",
	}
	nonRESTKinds = []string{
		"graphql-field", "graphql-service", "graphql-type", "mcp-tool",
		"mcp-toolset", "plugin-point", "plugin-variable",
	}
)

var (
	nonRESTPhase   = regexp.MustCompile(`^P[0-9]+[a-z]?$`)
	nonRESTSlugCut = regexp.MustCompile(`[^a-z0-9._]+`)
)

// nonRESTSlug is the id form of a group or name: lower case, each run of
// characters outside [a-z0-9._] one "-", and no "-" at either end.
func nonRESTSlug(v string) string {
	return strings.Trim(nonRESTSlugCut.ReplaceAllString(strings.ToLower(v), "-"), "-")
}

// TestUnitNonRESTContracts checks the form of api/nonrest-contracts.json.
// The file is written by hand from documentation pages, and INV-11 maps one
// gap to each field, tool and point in it, so a wrong id, a tool without its
// toolset or a pasted sentence must fail here rather than be mapped.
func TestUnitNonRESTContracts(t *testing.T) {
	path := filepath.Join(repopath.Root(t), "api", nonRESTFile)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read api/%s: %v", nonRESTFile, err)
	}
	var file nonRESTContracts
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&file); err != nil {
		t.Fatalf("parse api/%s: %v", nonRESTFile, err)
	}
	if _, err := time.Parse(time.DateOnly, file.Checked); err != nil {
		t.Errorf("checked %q is not a YYYY-MM-DD date", file.Checked)
	}

	kinds := map[string]int{}
	services := map[string]bool{}
	toolsets := map[string]bool{}
	tools := map[string]int{}
	points := map[string]int{}
	catalogFields := map[string]bool{}
	catalogNamed := map[string]bool{}
	for i, c := range file.Contracts {
		checkNonRESTForm(t, c)
		if i > 0 && c.ID <= file.Contracts[i-1].ID {
			t.Errorf("%s: not after %s; contracts are sorted by id and no id repeats",
				c.ID, file.Contracts[i-1].ID)
		}
		kinds[c.Kind]++
		switch c.Kind {
		case "graphql-service":
			services[c.Name] = true
		case "mcp-toolset":
			toolsets[c.Name] = true
		case "mcp-tool":
			tools[c.Group]++
		case "plugin-point":
			points[c.Group]++
		case "graphql-field":
			if c.Group == "catalog" {
				namespace, _, _ := strings.Cut(c.Name, ".")
				catalogFields[namespace] = true
			}
		case "graphql-type":
			if c.Group == "catalog" {
				catalogNamed[c.Name] = true
			}
		}
	}

	for _, kind := range nonRESTKinds {
		if kinds[kind] == 0 {
			t.Errorf("no %s entry", kind)
		}
	}
	if got := sortedNames(services); !slices.Equal(got, graphQLServices) {
		t.Errorf("graphql-service entries are %v, want exactly %v", got, graphQLServices)
	}
	for _, c := range file.Contracts {
		checkNonRESTGroup(t, c, services, toolsets)
	}
	for toolset := range toolsets {
		if tools[toolset] == 0 {
			t.Errorf("mcp-toolset %q has no mcp-tool", toolset)
		}
	}
	for _, closure := range pluginClosures {
		if points[closure] == 0 {
			t.Errorf("closure %s has no plugin-point", closure)
		}
	}
	for _, namespace := range catalogNamespaces {
		if !catalogFields[namespace] {
			t.Errorf("catalog has no graphql-field under the namespace %s", namespace)
		}
	}
	for _, name := range catalogTypes {
		if !catalogNamed[name] {
			t.Errorf("catalog has no graphql-type %s", name)
		}
	}
}

// checkNonRESTForm checks what one entry shows by itself.
func checkNonRESTForm(t *testing.T, c nonRESTContract) {
	t.Helper()
	if !slices.Contains(nonRESTKinds, c.Kind) {
		t.Errorf("%s: kind %q is not one of %v", c.ID, c.Kind, nonRESTKinds)
	}
	if c.Group == "" || c.Name == "" {
		t.Errorf("%s: group %q and name %q must both be set", c.ID, c.Group, c.Name)
	}
	if want := c.Kind + "/" + nonRESTSlug(c.Group) + "/" + nonRESTSlug(c.Name); c.ID != want {
		t.Errorf("%s: id is not <kind>/<slug(group)>/<slug(name)>, want %s", c.ID, want)
	}
	if !strings.HasPrefix(c.Source, "https://docs.jfrog.com/") &&
		!strings.HasPrefix(c.Source, "https://github.com/jfrog/") {
		t.Errorf("%s: source %q is neither a docs.jfrog.com page nor a jfrog source file",
			c.ID, c.Source)
	}
	if c.Evidence != "D" && c.Evidence != "S" {
		t.Errorf("%s: evidence %q, want D or S", c.ID, c.Evidence)
	}
	if len(c.Phases) == 0 {
		t.Errorf("%s: no phase", c.ID)
	}
	for _, p := range c.Phases {
		if !nonRESTPhase.MatchString(p) {
			t.Errorf("%s: phase %q does not match %s", c.ID, p, nonRESTPhase)
		}
	}
	// Names are identifiers. A value this long is a pasted description,
	// which decision 0001 keeps out of the repository.
	for _, v := range append([]string{c.ID, c.Group, c.Name, c.Source}, c.Members...) {
		if len(v) > 120 {
			t.Errorf("%s: a value is %d characters long, over 120: %.40s...", c.ID, len(v), v)
		}
	}
}

// checkNonRESTGroup checks the group rule of the entry's kind against the
// services and toolsets the file declares.
func checkNonRESTGroup(t *testing.T, c nonRESTContract, services, toolsets map[string]bool) {
	t.Helper()
	switch c.Kind {
	case "graphql-service", "mcp-toolset":
		if c.Group != c.Name {
			t.Errorf("%s: the group of a %s is its own name, got %q", c.ID, c.Kind, c.Group)
		}
	case "graphql-field":
		if !services[c.Group] {
			t.Errorf("%s: group %q is not a graphql-service", c.ID, c.Group)
		}
		if namespace, field, ok := strings.Cut(c.Name, "."); !ok || namespace == "" || field == "" {
			t.Errorf("%s: name %q is not <namespace>.<field>", c.ID, c.Name)
		}
	case "graphql-type":
		if !services[c.Group] {
			t.Errorf("%s: group %q is not a graphql-service", c.ID, c.Group)
		}
	case "mcp-tool":
		if !toolsets[c.Group] {
			t.Errorf("%s: group %q is not an mcp-toolset", c.ID, c.Group)
		}
	case "plugin-point":
		if !slices.Contains(pluginClosures, c.Group) {
			t.Errorf("%s: group %q is not one of the closures %v", c.ID, c.Group, pluginClosures)
		}
	case "plugin-variable":
		if c.Group != "global" {
			t.Errorf("%s: the group of a plugin-variable is global, got %q", c.ID, c.Group)
		}
	}
}

func sortedNames(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for name := range set {
		out = append(out, name)
	}
	slices.Sort(out)
	return out
}
