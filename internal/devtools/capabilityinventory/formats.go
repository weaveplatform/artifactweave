package capabilityinventory

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// FormatInventoryPath is the package format inventory that tools/formatinventory
// holds to repo.AllowedPackageTypes. Its classes strings are the registered
// format and class pairs, so this package reads the pairs from it and does
// not import the repository module.
const FormatInventoryPath = "docs/implementation/package-format-inventory.json"

// recipeDir holds one client recipe per type, docs/client-recipes/src/<type>.json.
const recipeDir = "docs/client-recipes/src"

// formatKind is the kind whose rows are format and class pairs.
const formatKind = "format-class"

// formatClasses are the class letters of a format-class subject, in the order
// the format inventory writes them.
const formatClasses = "LRVF"

// formatCatalog is the part of the format inventory the format rules and the
// formats sync read. tools/formatinventory owns the file's shape, so it is
// decoded leniently.
type formatCatalog struct {
	Rows []formatRow `json:"rows"`
}

type formatRow struct {
	Type            string         `json:"type"`
	Classes         string         `json:"classes"`
	Client          string         `json:"client"`
	Status          string         `json:"status"`
	Evidence        string         `json:"evidence"`
	VirtualEvidence []virtualProof `json:"virtual_evidence"`
}

type virtualProof struct {
	Kind   string `json:"kind"`
	Path   string `json:"path"`
	Anchor string `json:"anchor"`
}

// clientRecipe is the part of a client recipe the format rules, the client
// workflow rules and the sync read. Its fields copy those of the type recipe
// in tools/clientrecipes (main.go), which owns the shape and is a main
// package that cannot be imported.
type clientRecipe struct {
	Publish     recipeOperation  `json:"publish"`
	Install     recipeOperation  `json:"install"`
	Limitations []string         `json:"limitations"`
	Evidence    []recipeEvidence `json:"evidence"`
}

type recipeOperation struct {
	Classes string `json:"classes"`
}

type recipeEvidence struct {
	Path string `json:"path"`
}

// formatSource is the format inventory with the recipe of each type that has
// one.
type formatSource struct {
	rows    []formatRow
	recipes map[string]clientRecipe
}

// loadFormats reads the format inventory under root and the recipe of every
// type it lists. A type with no recipe file has no entry in recipes. found is
// false when the format inventory does not exist; problem names a file that
// cannot be read or decoded, and is empty when both reads succeed.
func loadFormats(root string) (src formatSource, found bool, problem string) {
	data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(FormatInventoryPath)))
	if errors.Is(err, fs.ErrNotExist) {
		return formatSource{}, false, ""
	}
	if err != nil {
		return formatSource{}, true, FormatInventoryPath + " cannot be read: " + reason(err)
	}
	var catalog formatCatalog
	if err := decode(data, &catalog, false); err != nil {
		return formatSource{}, true, FormatInventoryPath + " does not decode: " + err.Error()
	}
	src = formatSource{rows: catalog.Rows, recipes: map[string]clientRecipe{}}
	for _, r := range catalog.Rows {
		p := recipeDir + "/" + r.Type + ".json"
		data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(p)))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return formatSource{}, true, p + " cannot be read: " + reason(err)
		}
		var rec clientRecipe
		if err := decode(data, &rec, false); err != nil {
			return formatSource{}, true, p + " does not decode: " + err.Error()
		}
		src.recipes[r.Type] = rec
	}
	return src, true, ""
}

// registered returns the format row of the pair's type and whether the
// format inventory registers the pair.
func (src formatSource) registered(subject string) (formatRow, bool) {
	typ, class, ok := strings.Cut(subject, "/")
	if !ok || len(class) != 1 {
		return formatRow{}, false
	}
	for _, r := range src.rows {
		if r.Type == typ {
			return r, strings.Contains(r.Classes, class)
		}
	}
	return formatRow{}, false
}

// pairs returns every registered pair as a subject, in the format inventory's
// type order and class-letter order.
func (src formatSource) pairs() []string {
	var out []string
	for _, r := range src.rows {
		for _, c := range formatClasses {
			if strings.ContainsRune(r.Classes, c) {
				out = append(out, r.Type+"/"+string(c))
			}
		}
	}
	return out
}

// clientAnchors returns the type's virtual_evidence entries of kind client.
func (r formatRow) clientAnchors() []Evidence {
	var out []Evidence
	for _, p := range r.VirtualEvidence {
		if p.Kind == "client" {
			out = append(out, Evidence{Path: p.Path, Anchor: p.Anchor})
		}
	}
	return out
}

// evidencePaths returns the files a delivered pair of the type may cite:
// the type's evidence file, its virtual_evidence paths and its recipe's
// evidence paths. The format guards already watch each of them.
func (src formatSource) evidencePaths(r formatRow) []string {
	paths := []string{}
	if r.Evidence != "" {
		paths = append(paths, r.Evidence)
	}
	for _, p := range r.VirtualEvidence {
		paths = append(paths, p.Path)
	}
	for _, e := range src.recipes[r.Type].Evidence {
		paths = append(paths, e.Path)
	}
	return paths
}

// formatRules applies rules F1 to F5 of the schema reference when the format
// inventory exists under the root.
func (v *validator) formatRules() {
	src, found, problem := loadFormats(v.root)
	if !found {
		return
	}
	file := fileOf(formatKind)
	if problem != "" {
		v.report(file, "", "the format rules cannot read their sources: %s", problem)
		return
	}
	rows := v.inv.Files[formatKind].Rows
	for _, pair := range src.pairs() {
		i := slices.IndexFunc(rows, func(r Row) bool { return r.Subject == pair })
		switch {
		case i < 0:
			v.report(file, pair, "F1: %s registers this pair and %s has no row for it", FormatInventoryPath, file)
		case rows[i].Schema != SchemaPresent:
			v.report(file, pair, "F1: registered pair has schema %q; a registered pair's schema is present", rows[i].Schema)
		}
	}
	for _, r := range rows {
		typ, reg := src.registered(r.Subject)
		if !reg {
			if r.Schema != SchemaAbsent || r.Runtime != RuntimeAbsent || r.Gap == "" {
				v.report(file, r.Subject,
					"F2: %s does not register this pair, so its row has schema absent, runtime absent and a gap",
					FormatInventoryPath)
			}
			continue
		}
		if typ.Status == "gap" || typ.Status == "planned" {
			// The type has no retained native-client proof per class: no
			// recipe or no client evidence. What already runs may still be
			// evidence on a partial row.
			if r.Runtime != RuntimePartial || r.Gap == "" {
				v.report(file, r.Subject,
					"F4: type %s has format-inventory status %s, so its pair is partial and cites a gap",
					typ.Type, typ.Status)
			}
		}
		if r.Runtime != RuntimeDelivered {
			continue
		}
		if strings.HasSuffix(r.Subject, "/V") {
			anchors := typ.clientAnchors()
			if !slices.ContainsFunc(r.Evidence, func(e Evidence) bool { return slices.Contains(anchors, e) }) {
				v.report(file, r.Subject,
					"F3: delivered virtual pair has no evidence entry equal to a virtual_evidence entry of kind client of type %s",
					typ.Type)
			}
		}
		allowed := src.evidencePaths(typ)
		for _, e := range r.Evidence {
			if !slices.Contains(allowed, e.Path) {
				v.report(file, r.Subject,
					"F5: evidence path %q is not the type's evidence file, a virtual_evidence path of the type or an evidence path of %s/%s.json",
					e.Path, recipeDir, typ.Type)
			}
		}
	}
}

// fileOf returns the file name of the kind with the given name.
func fileOf(kind string) string {
	for _, k := range Kinds {
		if k.Name == kind {
			return k.File
		}
	}
	return ""
}
