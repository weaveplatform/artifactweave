package capabilityinventory

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

// SyncFormats is the kind argument of Sync that creates and refreshes the
// format-class rows from the format inventory and the client recipes.
const SyncFormats = "formats"

// SyncOperations is the kind argument of Sync that creates and refreshes the
// operation rows from the API ledger, JFrog's catalogue and the parity
// baseline.
const SyncOperations = "operations"

// syncKinds lists the kind arguments of Sync, for the error that names them.
var syncKinds = []string{SyncFormats, SyncOperations, SyncParity}

var (
	errUnknownSync     = errors.New("unknown sync kind")
	errSyncSources     = errors.New("the sync cannot read its sources")
	errSyncPartialRead = errors.New("the inventory does not load, so the sync would rewrite it from a partial read")
)

// Sync creates the missing rows of one kind from that kind's source and
// rewrites the fields the source determines, then writes the directory in
// canonical form. It sets runtime and evidence only on a row it creates; it
// never changes runtime, gap, evidence, covered_by or note on an existing row,
// and never deletes a row. A second run changes no file. dir is the
// inventory directory, root the repository root the source is read from, and
// kind the source: SyncFormats or SyncOperations.
func Sync(dir, root, kind string) error {
	if !slices.Contains(syncKinds, kind) {
		return fmt.Errorf("%w %q; the kinds are %s", errUnknownSync, kind, strings.Join(syncKinds, ", "))
	}
	inv, problems := Load(dir)
	for _, p := range problems {
		// Only the form of the bytes may be wrong: Write rewrites it.
		if p.Message != notCanonical {
			return fmt.Errorf("%w: %s", errSyncPartialRead, p)
		}
	}
	switch kind {
	case SyncFormats:
		src, found, problem := loadFormats(root)
		switch {
		case !found:
			return fmt.Errorf("%w: %s does not exist", errSyncSources, FormatInventoryPath)
		case problem != "":
			return fmt.Errorf("%w: %s", errSyncSources, problem)
		}
		inv.Files[formatKind] = syncFormats(inv.Files[formatKind], src)
	case SyncOperations:
		src, err := loadOperationSources(root)
		if err != nil {
			return fmt.Errorf("%w: %w", errSyncSources, err)
		}
		inv.Files[operationKind] = syncOperations(inv.Files[operationKind], src)
	case SyncParity:
		findings, err := loadFindings(root)
		if err != nil {
			return fmt.Errorf("%w: %w", errSyncSources, err)
		}
		file, err := syncParity(inv.Files[parityKind], findings, inv.Files[operationKind])
		if err != nil {
			return fmt.Errorf("%w: %w", errSyncSources, err)
		}
		inv.Files[parityKind] = file
	}
	return Write(dir, inv)
}

// syncFormats returns file with a row for every registered pair. A row of an
// unregistered pair is kept as it is, attributes included: F2 judges it.
func syncFormats(file KindFile, src formatSource) KindFile {
	file.Schema, file.Kind = SchemaVersion, formatKind
	rows := slices.Clone(file.Rows)
	for _, pair := range src.pairs() {
		typ, _ := src.registered(pair)
		attrs := pairAttrs(typ, src.recipes[typ.Type], pair[len(pair)-1:])
		i := slices.IndexFunc(rows, func(r Row) bool { return r.Subject == pair })
		if i >= 0 {
			rows[i].Schema = SchemaPresent
			rows[i].Attrs = attrs
			continue
		}
		rows = append(rows, newPairRow(pair, typ, attrs))
	}
	file.Rows = rows
	return file
}

// pairAttrs returns the attributes the sources determine for a pair of the
// type with the given class letter.
func pairAttrs(typ formatRow, rec clientRecipe, class string) map[string]string {
	attrs := map[string]string{"client": typ.Client}
	var ops []string
	if strings.Contains(rec.Publish.Classes, class) {
		ops = append(ops, "publish")
	}
	if strings.Contains(rec.Install.Classes, class) {
		ops = append(ops, "install")
	}
	// An empty recipe value is omitted rather than written "", so the
	// absence of a recipe class reads the same as the absence of a recipe.
	if len(ops) != 0 {
		attrs["recipe"] = strings.Join(ops, ",")
	}
	return attrs
}

// newPairRow is the row the sync creates for a registered pair with no row.
// A virtual pair of a native or core type starts delivered on the type's
// client virtual anchors, which the format inventory already proves; every
// other pair starts partial with no gap, which the check rejects until a
// reviewer decides it.
func newPairRow(pair string, typ formatRow, attrs map[string]string) Row {
	r := Row{Subject: pair, Schema: SchemaPresent, Runtime: RuntimePartial, Attrs: attrs}
	native := typ.Status == "native" || typ.Status == "core"
	if anchors := typ.clientAnchors(); native && strings.HasSuffix(pair, "/V") && len(anchors) != 0 {
		r.Runtime, r.Evidence = RuntimeDelivered, anchors
	}
	return r
}
