package capabilityguard

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/weaveplatform/artifactweave/internal/devtools/capabilityinventory"
)

// ListClients is the name of the client guard's unmapped list.
const ListClients = "clients"

// The item kinds of the client guard, as a problem names them.
const (
	LabelProviderResource   = "provider resource"
	LabelProviderDataSource = "provider data source"
	LabelClientOperation    = "client operation"
)

const (
	kindProviderResource = "provider-resource"
	kindClientWorkflow   = "client-workflow"

	// FormatInventoryPath is the package format inventory, whose rows
	// register each type's repository classes.
	FormatInventoryPath = "docs/implementation/package-format-inventory.json"
	// RecipesPath holds one client recipe per package type.
	RecipesPath = "docs/client-recipes/src"

	opPublish = "publish"
	opInstall = "install"
	// classRemote is the one class no client publishes to: the client
	// recipes' README says "Do not publish to a remote or its cache alias".
	// Nothing else is excluded by rule.
	classRemote = 'R'
)

// uncovered holds the runtime values of a row whose item no scenario or
// recipe covers: every value but delivered. binding is not allowed on these
// kinds.
var uncovered = []string{
	capabilityinventory.RuntimePartial,
	capabilityinventory.RuntimeStub,
	capabilityinventory.RuntimeRefused,
	capabilityinventory.RuntimeAbsent,
	capabilityinventory.RuntimeInert,
}

// The subject forms the client guard owns. Rows of the two kinds in other
// forms (a recipe limitation, a jf command, a provider as a whole) belong to
// the tickets that add them, and the guard ignores them.
var (
	providerSubject = regexp.MustCompile(`^jfrog/[a-z0-9]+/(resource|data)/[a-z0-9_]+$`)
	cellSubject     = regexp.MustCompile(`^[a-z0-9]+/[LRVF]/(publish|install)$`)
)

// FormatRow is what the guard reads of one row of the format inventory.
type FormatRow struct {
	Type string `json:"type"`
	// Classes holds the registered class letters, from LRVF.
	Classes string `json:"classes"`
}

// Recipe is what the guard reads of one client recipe: the classes it claims
// for each of the two operations.
type Recipe struct {
	Publish, Install string
}

func (r Recipe) classes(op string) string {
	if op == opPublish {
		return r.Publish
	}
	return r.Install
}

// ClientSources holds what the client guard reads: the committed provider
// name list, the types the scenarios declare, the format inventory and the
// client recipes.
type ClientSources struct {
	Schema ProviderSchema
	// Resources and DataSources are DeclaredTypes' results.
	Resources, DataSources map[string][]string
	Formats                []FormatRow
	// Recipes is keyed by package type; a type with no recipe has no entry.
	Recipes map[string]Recipe
}

// ReadClientSources reads the client guard's sources under root.
func ReadClientSources(root string) (ClientSources, error) {
	var s ClientSources
	var err error
	if s.Schema, err = ReadProviderSchema(pathUnder(root, ProviderSchemaPath)); err != nil {
		return s, err
	}
	if s.Resources, s.DataSources, err = DeclaredTypes(root); err != nil {
		return s, err
	}
	var formats struct {
		Rows []FormatRow `json:"rows"`
	}
	if err := readJSON(root, FormatInventoryPath, &formats); err != nil {
		return s, err
	}
	if len(formats.Rows) == 0 {
		return s, fmt.Errorf("%s: %w", FormatInventoryPath, errNoRoutes)
	}
	s.Formats = formats.Rows
	s.Recipes = map[string]Recipe{}
	for _, row := range s.Formats {
		var recipe struct {
			Publish struct {
				Classes string `json:"classes"`
			} `json:"publish"`
			Install struct {
				Classes string `json:"classes"`
			} `json:"install"`
		}
		err := readJSON(root, recipePath(row.Type), &recipe)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return s, err
		}
		s.Recipes[row.Type] = Recipe{Publish: recipe.Publish.Classes, Install: recipe.Install.Classes}
	}
	return s, nil
}

func recipePath(packageType string) string { return RecipesPath + "/" + packageType + ".json" }

// ClientItems computes the client guard's live set from the files under
// root: one item for each resource and data source of the provider name
// list, and one for each registered format cell.
func ClientItems(root string) ([]Item, error) {
	sources, err := ReadClientSources(root)
	if err != nil {
		return nil, err
	}
	return sources.Items(), nil
}

// Items returns the live set: the providers' resources, ephemeral resources
// and data sources in the name list's order, then each format row's classes
// with publish and install. Publish to a remote repository is not an item.
// An item no scenario declares, or no recipe claims, is uncovered: its row
// may have any runtime but delivered.
func (s ClientSources) Items() []Item {
	var items []Item
	covered := func(yes bool) []string {
		if yes {
			return nil
		}
		return uncovered
	}
	for _, p := range s.Schema.Providers {
		for _, list := range []struct {
			label, form string
			types       []ProviderType
			declared    map[string][]string
		}{
			{LabelProviderResource, "resource", p.Resources, s.Resources},
			{LabelProviderResource, "resource", p.EphemeralResources, s.Resources},
			{LabelProviderDataSource, "data", p.DataSources, s.DataSources},
		} {
			for _, t := range list.types {
				items = append(items, Item{
					Label:    list.label,
					RowKind:  kindProviderResource,
					Subject:  p.name() + "/" + list.form + "/" + t.Name,
					Runtimes: covered(len(list.declared[t.Name]) != 0),
					Where:    providerSchemaName,
				})
			}
		}
	}
	for _, row := range s.Formats {
		for _, class := range row.Classes {
			for _, op := range []string{opPublish, opInstall} {
				if op == opPublish && class == classRemote {
					continue
				}
				recipe, found := s.Recipes[row.Type]
				items = append(items, Item{
					Label:    LabelClientOperation,
					RowKind:  kindClientWorkflow,
					Subject:  row.Type + "/" + string(class) + "/" + op,
					Runtimes: covered(found && strings.ContainsRune(recipe.classes(op), class)),
					Where:    recipePath(row.Type),
				})
			}
		}
	}
	return items
}

// clientContradiction says why an uncovered item's row may not be delivered.
func clientContradiction(it Item) string {
	if it.Label == LabelClientOperation {
		parts := strings.Split(it.Subject, "/")
		return it.Where + " does not claim " + parts[2] + " for class " + parts[1]
	}
	return "no scenario under " + ScenariosPath + " declares it"
}

// CheckClients applies the client guard to inv: every item of the sources
// needs a mapped row or a key on the list ListClients; an uncovered item's
// row is not delivered; a list key whose item is mapped or gone is stale; a
// row in one of the guard's subject forms matches an item; every type a
// scenario declares is in the name list; and a recipe claims only classes
// its type registers.
func CheckClients(inv capabilityinventory.Inventory, sources ClientSources, lists map[string][]string) []capabilityinventory.Problem {
	items := sources.Items()
	problems := checkItems(inv, items, ListClients, lists[ListClients], clientContradiction)
	report := func(file, message string) {
		problems = append(problems, capabilityinventory.Problem{File: file, Message: message})
	}
	live := map[string]bool{}
	for _, it := range items {
		live[it.Key()] = true
	}
	for _, rule := range []struct {
		kind    string
		form    *regexp.Regexp
		message string
	}{
		{kindProviderResource, providerSubject, "matches no provider resource; remove the row"},
		{kindClientWorkflow, cellSubject, "matches no format cell; remove the row"},
	} {
		for _, r := range inv.Files[rule.kind].Rows {
			if key := rule.kind + " " + r.Subject; rule.form.MatchString(r.Subject) && !live[key] {
				report(kindFile(rule.kind), key+": "+rule.message)
			}
		}
	}

	// A scenario cannot declare a type the pinned providers lack, so a type
	// the list lacks means the list is stale.
	listed := map[string]map[string]bool{"resource": {}, "data": {}}
	for _, p := range sources.Schema.Providers {
		for _, t := range slices.Concat(p.Resources, p.EphemeralResources) {
			listed["resource"][t.Name] = true
		}
		for _, t := range p.DataSources {
			listed["data"][t.Name] = true
		}
	}
	for form, declared := range map[string]map[string][]string{"resource": sources.Resources, "data": sources.DataSources} {
		for name, dirs := range declared {
			if !listed[form][name] && managed(name, sources.Schema) {
				report(providerSchemaName, dirs[0]+" declares "+name+", which "+providerSchemaName+" does not list; "+regenerate)
			}
		}
	}

	registered := map[string]string{}
	for _, row := range sources.Formats {
		registered[row.Type] = row.Classes
	}
	for _, packageType := range slices.Sorted(maps.Keys(sources.Recipes)) {
		for _, op := range []string{opPublish, opInstall} {
			for _, class := range sources.Recipes[packageType].classes(op) {
				if !strings.ContainsRune(registered[packageType], class) {
					report(
						kindFile(kindClientWorkflow),
						"recipe "+packageType+" claims "+op+" for class "+string(class)+", which the format inventory does not register",
					)
				}
			}
		}
	}
	return sorted(problems)
}

// managed reports whether a type a scenario declares belongs to one of the
// name list's providers: Terraform derives the provider from the type's
// first word, so a scenario's null_resource or random_id is not a JFrog
// type the list could lack.
func managed(name string, schema ProviderSchema) bool {
	prefix, _, _ := strings.Cut(name, "_")
	for _, p := range schema.Providers {
		if strings.HasSuffix(p.Source, "/"+prefix) {
			return true
		}
	}
	return false
}
