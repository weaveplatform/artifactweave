package capabilityinventory

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"slices"
	"strings"
)

// clientKind is the kind whose rows are client workflows: the publish and
// install cells of the format inventory and the recorded client limitations
// that are gaps.
const clientKind = "client-workflow"

// cellSubject is the subject form of a publish or install cell, the form the
// client guard computes its live set in.
var cellSubject = regexp.MustCompile(`^[a-z0-9]+/[LRVF]/(publish|install)$`)

// LimitationRef returns the reference of one limitation sentence of the
// recipe of the type: "<type>#" and the first 12 hex characters of the
// SHA-256 of the sentence's bytes as decoded from JSON. An edited sentence
// gets a new reference, so it is reviewed again.
func LimitationRef(packageType, sentence string) string {
	sum := sha256.Sum256([]byte(sentence))
	return packageType + "#" + hex.EncodeToString(sum[:])[:12]
}

// clientWorkflowRules applies rules C1 to C7 of the schema reference when the
// format inventory exists under the root. C1, the subject form, is the kind
// table's pattern.
func (v *validator) clientWorkflowRules() {
	file, ok := v.inv.Files[clientKind]
	if !ok {
		return
	}
	src, found, problem := loadFormats(v.root)
	// formatRules reports a source it cannot read.
	if !found || problem != "" {
		return
	}
	name := fileOf(clientKind)
	sentences := map[string]bool{}
	for typ, rec := range src.recipes {
		for _, s := range rec.Limitations {
			sentences[LimitationRef(typ, s)] = true
		}
	}
	for _, r := range file.Rows {
		v.clientRow(name, src, sentences, r)
	}
	for _, e := range file.ReviewedLimitations {
		if strings.TrimSpace(e.Reason) == "" {
			v.report(name, e.Ref, "C7: reviewed limitation has no reason")
		}
		if !sentences[e.Ref] {
			v.report(name, e.Ref, "C7: reviewed limitation matches no limitation sentence of a recipe")
		}
	}
}

// clientRow applies rules C2 to C6 to one row.
func (v *validator) clientRow(file string, src formatSource, sentences map[string]bool, r Row) {
	typ, _, _ := strings.Cut(r.Subject, "/")
	i := slices.IndexFunc(src.rows, func(f formatRow) bool { return f.Type == typ })
	if i < 0 {
		v.report(file, r.Subject, "C4: type %s is not in %s", typ, FormatInventoryPath)
		return
	}
	format := src.rows[i]
	own := recipeDir + "/" + typ + ".json"
	_, hasRecipe := src.recipes[typ]
	recipe, named := r.Attrs["recipe"]
	switch {
	case named && !strings.HasPrefix(recipe, recipeDir+"/") || named && !v.exists(recipe):
		v.report(file, r.Subject, "C2: attribute recipe %q is not an existing file under %s/", recipe, recipeDir)
	case named && hasRecipe && recipe != own:
		v.report(file, r.Subject, "C2: attribute recipe %q is not %s, the recipe source of type %s", recipe, own, typ)
	case named && !hasRecipe:
		v.report(file, r.Subject, "C4: type %s has no recipe source, so the row has no attribute recipe", typ)
	case !named && hasRecipe:
		v.report(file, r.Subject, "C4: type %s has the recipe source %s, which attribute recipe names", typ, own)
	}
	if r.Runtime == RuntimeDelivered {
		allowed := src.evidencePaths(format)
		for _, e := range r.Evidence {
			if !slices.Contains(allowed, e.Path) {
				v.report(file, r.Subject,
					"C3: evidence path %q is not the type's evidence file, a virtual_evidence path of the type or an evidence path of %s",
					e.Path, own)
			}
		}
	}
	if cellSubject.MatchString(r.Subject) && r.Attrs["client"] != format.Client {
		v.report(file, r.Subject, "C5: a cell row names the format inventory's client %q in attribute client", format.Client)
	}
	if ref, ok := r.Attrs["limitation"]; ok && (!sentences[ref] || !strings.HasPrefix(ref, typ+"#")) {
		v.report(file, r.Subject, "C6: attribute limitation %q matches no limitation sentence of %s", ref, own)
	}
}
