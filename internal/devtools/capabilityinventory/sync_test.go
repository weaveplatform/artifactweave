package capabilityinventory

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// syncDir runs the formats sync and fails the test on an error.
func syncDir(t *testing.T, dir, root string) {
	t.Helper()
	if err := Sync(dir, root, SyncFormats); err != nil {
		t.Fatalf("Sync: %v", err)
	}
}

// readInventory returns the bytes of every file of the inventory directory.
func readInventory(t *testing.T, dir string) map[string][]byte {
	t.Helper()
	files := map[string][]byte{}
	names, err := listFiles(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		data, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(name)))
		if err != nil {
			t.Fatal(err)
		}
		files[name] = data
	}
	return files
}

func TestUnitSyncFormatsDefaults(t *testing.T) {
	f := validFixture()
	f.formats.Rows = nil
	clientAnchor := Evidence{Path: featurePath, Anchor: "A client installs <package>"}
	f.catalog.Rows = append(f.catalog.Rows,
		// A core type's virtual pair starts delivered like a native one's.
		formatRow{Type: "generic", Classes: "V", Client: "jf rt", Status: "core", VirtualEvidence: []virtualProof{
			{Kind: "client", Path: clientAnchor.Path, Anchor: clientAnchor.Anchor},
		}},
		// A virtual pair proved by a server anchor only starts partial.
		formatRow{Type: "conan", Classes: "RV", Client: "conan", Status: "native", VirtualEvidence: []virtualProof{
			{Kind: "server", Path: goTestPath, Anchor: "TestAccPing"},
		}},
		// A planned type's virtual pair starts partial even with a client anchor.
		formatRow{Type: "rb", Classes: "V", Client: "rb", Status: "planned", VirtualEvidence: []virtualProof{
			{Kind: "client", Path: clientAnchor.Path, Anchor: clientAnchor.Anchor},
		}},
	)
	root, dir := f.write(t)
	syncDir(t, dir, root)
	inv, found := Load(dir)
	if len(found) != 0 {
		t.Fatalf("Load after Sync: %v", found)
	}
	want := []Row{
		{Subject: "conan/R", Schema: SchemaPresent, Runtime: RuntimePartial, Attrs: map[string]string{"client": "conan"}},
		{Subject: "conan/V", Schema: SchemaPresent, Runtime: RuntimePartial, Attrs: map[string]string{"client": "conan"}},
		{
			Subject: "generic/V", Schema: SchemaPresent, Runtime: RuntimeDelivered,
			Evidence: []Evidence{clientAnchor}, Attrs: map[string]string{"client": "jf rt"},
		},
		{
			Subject: "npm/L", Schema: SchemaPresent, Runtime: RuntimePartial,
			Attrs: map[string]string{"client": "npm", "recipe": "publish,install"},
		},
		{
			Subject: "npm/V", Schema: SchemaPresent, Runtime: RuntimeDelivered,
			Evidence: []Evidence{clientAnchor}, Attrs: map[string]string{"client": "npm", "recipe": "install"},
		},
		{Subject: "rb/V", Schema: SchemaPresent, Runtime: RuntimePartial, Attrs: map[string]string{"client": "rb"}},
	}
	got := inv.Files[formatKind]
	if got.Schema != SchemaVersion || got.Kind != formatKind {
		t.Errorf("formats.json header: schema %d, kind %q", got.Schema, got.Kind)
	}
	if len(got.Rows) != len(want) {
		t.Fatalf("Sync wrote %d rows, want %d: %+v", len(got.Rows), len(want), got.Rows)
	}
	for i := range want {
		g, w := got.Rows[i], want[i]
		if g.Subject != w.Subject || g.Schema != w.Schema || g.Runtime != w.Runtime || g.Gap != "" ||
			!slices.Equal(g.Evidence, w.Evidence) || !equalAttrs(g.Attrs, w.Attrs) {
			t.Errorf("row %d: %+v, want %+v", i, g, w)
		}
	}

	// The second run changes no file.
	before := readInventory(t, dir)
	syncDir(t, dir, root)
	if after := readInventory(t, dir); !equalFiles(before, after) {
		t.Error("a second sync changed a file")
	}
}

func TestUnitSyncFormatsKeepsDecisions(t *testing.T) {
	f := validFixture()
	// Hand-set: npm/V's runtime, gap and note; npm/L's evidence; and npm/L's
	// schema, which the sync rewrites. npm/F is a hand-added row of an
	// unregistered pair with an attribute of its own.
	f.row(&f.formats, "npm/V").Note = "Reviewed by hand."
	f.row(&f.formats, "npm/L").Schema = SchemaDivergent
	f.row(&f.formats, "npm/F").Attrs = map[string]string{"client": "hand-written"}
	root, dir := f.write(t)
	unregistered := encode(t, *f.row(&f.formats, "npm/F"))

	// The recipe now publishes on V as well, so npm/V's recipe changes.
	rec := f.recipes["npm"]
	rec.Publish.Classes = "LV"
	writeFile(t, root, npmRecipe, encode(t, rec))
	syncDir(t, dir, root)

	inv, found := Load(dir)
	if len(found) != 0 {
		t.Fatalf("Load after Sync: %v", found)
	}
	v, _ := inv.Row(formatKind, "npm/V")
	if v.Runtime != RuntimePartial || v.Gap != gapFormat || v.Note != "Reviewed by hand." ||
		v.Attrs["recipe"] != "publish,install" {
		t.Errorf("npm/V after Sync: %+v", v)
	}
	l, _ := inv.Row(formatKind, "npm/L")
	if l.Schema != SchemaPresent || !slices.Equal(l.Evidence, validFixture().row(&f.formats, "npm/L").Evidence) {
		t.Errorf("npm/L after Sync: %+v", l)
	}
	unregisteredAfter, _ := inv.Row(formatKind, "npm/F")
	if got := encode(t, unregisteredAfter); got != unregistered {
		t.Errorf("the unregistered row changed:\n%s\nwant:\n%s", got, unregistered)
	}
	if problems := Validate(inv, root, listedStub); len(problems) != 0 {
		t.Errorf("Validate after Sync: %v", problems)
	}

	// On the committed fixture, whose rows already match their sources,
	// the sync changes no byte.
	root, dir = validFixture().write(t)
	before := readInventory(t, dir)
	syncDir(t, dir, root)
	if after := readInventory(t, dir); !equalFiles(before, after) {
		t.Error("a sync of rows that match their sources changed a file")
	}
}

func TestUnitSyncErrors(t *testing.T) {
	root, dir := validFixture().write(t)
	if err := Sync(dir, root, "operations"); !errors.Is(err, errUnknownSync) {
		t.Errorf("Sync of an unknown kind: %v", err)
	}

	writeFile(t, root, npmRecipe, "[]")
	if err := Sync(dir, root, SyncFormats); !errors.Is(err, errSyncSources) ||
		!strings.Contains(err.Error(), npmRecipe+" does not decode") {
		t.Errorf("Sync with a recipe that does not decode: %v", err)
	}

	if err := os.Remove(filepath.Join(root, filepath.FromSlash(FormatInventoryPath))); err != nil {
		t.Fatal(err)
	}
	if err := Sync(dir, root, SyncFormats); !errors.Is(err, errSyncSources) ||
		!strings.Contains(err.Error(), FormatInventoryPath+" does not exist") {
		t.Errorf("Sync without the format inventory: %v", err)
	}

	// A file the inventory does not decode is never rewritten from a
	// partial read; a file that is only out of canonical form is.
	root, dir = validFixture().write(t)
	gaps := filepath.Join(dir, GapsFile)
	data, err := os.ReadFile(gaps)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(gaps, append(data, ' '), 0o600); err != nil {
		t.Fatal(err)
	}
	syncDir(t, dir, root)
	if after, _ := os.ReadFile(gaps); !bytes.Equal(after, data) {
		t.Error("Sync did not rewrite a file that is only out of canonical form")
	}
	writeFile(t, root, inventoryDir+"/extra.json", "{}\n")
	if err := Sync(dir, root, SyncFormats); !errors.Is(err, errSyncPartialRead) {
		t.Errorf("Sync with an unknown file: %v", err)
	}
}

func equalAttrs(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if w, ok := b[k]; !ok || w != v {
			return false
		}
	}
	return true
}

func equalFiles(a, b map[string][]byte) bool {
	if len(a) != len(b) {
		return false
	}
	for name, data := range a {
		if !bytes.Equal(data, b[name]) {
			return false
		}
	}
	return true
}
