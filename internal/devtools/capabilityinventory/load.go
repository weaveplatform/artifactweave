package capabilityinventory

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

// notCanonical is the message of a file whose bytes differ from its canonical
// form. Generate rewrites such a file, so it is the one Load problem that
// does not stop a rewrite.
const notCanonical = "is not in canonical form; run make capability-inventory"

// Load reads the inventory directory. It reports a file the file table does
// not name, a file that does not decode strictly, a gap object with no
// depends_on key, and a file whose bytes differ from Canonical of what it
// decoded. It returns what it could decode together with its problems, so
// Validate can still run. Problems name files by their slash-separated path
// inside dir.
func Load(dir string) (Inventory, []Problem) {
	inv := Inventory{Files: map[string]KindFile{}}
	names, err := listFiles(dir)
	if err != nil {
		return inv, []Problem{{File: GapsFile, Message: "the inventory directory cannot be read: " + reason(err)}}
	}
	var problems []Problem
	report := func(name, subject, message string) {
		problems = append(problems, Problem{File: name, Subject: subject, Message: message})
	}
	if !slices.Contains(names, GapsFile) {
		report(GapsFile, "", "the gap register is missing")
	}
	for _, name := range names {
		form, kind := formOf(name)
		if form == "" {
			report(name, "", "unknown file in the inventory directory; the ticket that adds a file registers it in the file table")
			continue
		}
		if form == FormProse {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(name)))
		if err != nil {
			report(name, "", "cannot be read: "+reason(err))
			continue
		}
		switch form {
		case FormJSON:
			if !json.Valid(data) {
				report(name, "", "is not valid JSON")
			}
		case FormGaps:
			var file GapFile
			strict := decode(data, &file, true)
			if strict != nil {
				report(name, "", "does not decode: "+strict.Error())
				// A lenient second read keeps the gaps, so one unknown key
				// does not also report every row as citing an unknown gap.
				if decode(data, &file, false) != nil {
					continue
				}
			}
			inv.Gaps = file
			for _, id := range gapsWithoutDependsOn(data) {
				report(name, id, "depends_on is absent; write [] for a gap with no dependency")
			}
			if strict == nil && !canonical(name, file, data) {
				report(name, "", notCanonical)
			}
		case formKind:
			var file KindFile
			strict := decode(data, &file, true)
			if strict != nil {
				report(name, "", "does not decode: "+strict.Error())
				if decode(data, &file, false) != nil {
					continue
				}
			}
			inv.Files[kind] = file
			if strict == nil && !canonical(name, file, data) {
				report(name, "", notCanonical)
			}
		}
	}
	return inv, problems
}

var (
	errTrailingData    = errors.New("data after the JSON value")
	errNoCanonicalForm = errors.New("no canonical form for a value that is neither a KindFile nor a GapFile")
)

// formKind is the form of a kind file. It is not a file table form: the kind
// table names the kind files.
const formKind = "kind"

// formOf returns the form of the file with the given slash-separated path in
// the inventory directory, and for a kind file the kind's name. The form is
// empty for a file neither table names.
func formOf(name string) (form, kind string) {
	for _, k := range Kinds {
		if k.File == name {
			return formKind, k.Name
		}
	}
	for _, f := range Files {
		if strings.HasSuffix(f.Name, "/") {
			if strings.HasPrefix(name, f.Name) {
				return f.Form, ""
			}
			continue
		}
		if ok, _ := path.Match(f.Name, name); ok {
			return f.Form, ""
		}
	}
	return "", ""
}

// listFiles returns the slash-separated path of every file under dir, sorted.
func listFiles(dir string) ([]string, error) {
	var names []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return fmt.Errorf("name %s inside the inventory directory: %w", p, err)
		}
		names = append(names, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		// The walk's error is a *fs.PathError, which reason reads through
		// the wrapping.
		return nil, fmt.Errorf("list the inventory directory: %w", err)
	}
	slices.Sort(names)
	return names, nil
}

// decode reads one JSON value from data into v and rejects anything after
// it. With strict it also rejects a key v has no field for.
func decode(data []byte, v any, strict bool) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	if strict {
		dec.DisallowUnknownFields()
	}
	if err := dec.Decode(v); err != nil {
		return err //nolint:wrapcheck // the decoder's text is the whole of a problem's reason
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errTrailingData
	}
	return nil
}

// gapsWithoutDependsOn returns the ID of every gap object in data that has no
// depends_on key. After decoding into a Gap an absent key and [] are the
// same, so the key is read through a pointer here and Validate never sees
// the difference. A gap with no ID is named by its position.
func gapsWithoutDependsOn(data []byte) []string {
	var file struct {
		Gaps []struct {
			ID        string    `json:"id"`
			DependsOn *[]string `json:"depends_on"`
		} `json:"gaps"`
	}
	// The caller has already decoded data into a GapFile, which these fields
	// are a subset of, so this cannot fail.
	_ = json.Unmarshal(data, &file)
	var ids []string
	for i, g := range file.Gaps {
		if g.DependsOn == nil {
			ids = append(ids, gapSubject(i, g.ID))
		}
	}
	return ids
}

// canonical reports whether data is the canonical form of v.
func canonical(name string, v any, data []byte) bool {
	want, err := Canonical(name, v)
	return err == nil && bytes.Equal(want, data)
}

// Canonical returns the canonical bytes of an inventory file: name is the
// file's name and v its decoded value, a KindFile or a GapFile. The form is
// two-space indent, rows sorted by subject and gaps by id, keys in the order
// of the schema reference's field tables, attrs keys sorted, empty optional
// fields omitted, reviewed_limitations sorted by ref, local_only sorted by
// path, and one trailing newline. v is not changed.
func Canonical(name string, v any) ([]byte, error) {
	switch file := v.(type) {
	case KindFile:
		file.Rows = slices.Clone(file.Rows)
		if file.Rows == nil {
			file.Rows = []Row{}
		}
		slices.SortStableFunc(file.Rows, func(a, b Row) int { return strings.Compare(a.Subject, b.Subject) })
		file.ReviewedNotes = slices.Clone(file.ReviewedNotes)
		slices.SortStableFunc(file.ReviewedNotes, func(a, b ReviewedNote) int {
			return cmp.Or(
				strings.Compare(a.Path, b.Path),
				strings.Compare(a.Phrase, b.Phrase),
				strings.Compare(a.Identifier, b.Identifier),
			)
		})
		file.ReviewedLimitations = slices.Clone(file.ReviewedLimitations)
		slices.SortStableFunc(file.ReviewedLimitations, func(a, b ReviewedLimitation) int { return strings.Compare(a.Ref, b.Ref) })
		file.LocalOnly = slices.Clone(file.LocalOnly)
		slices.SortStableFunc(file.LocalOnly, func(a, b LocalOnly) int { return strings.Compare(a.Path, b.Path) })
		v = file
	case GapFile:
		sortGaps(&file)
		v = file
	default:
		return nil, fmt.Errorf("%s: %w, which is a %T", name, errNoCanonicalForm, v)
	}
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	// A subject or a contract may hold <, > or &; the escaped form would be
	// unreadable in review and is not needed outside HTML.
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	return out.Bytes(), nil
}

// Write writes gaps.json and every kind file of inv into dir in canonical
// form, creating dir when it does not exist. It writes no file for a kind
// that inv has no file for.
func Write(dir string, inv Inventory) error {
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return fmt.Errorf("create the inventory directory: %w", err)
	}
	files := map[string]any{GapsFile: inv.Gaps}
	for _, k := range Kinds {
		if file, ok := inv.Files[k.Name]; ok {
			files[k.File] = file
		}
	}
	for _, name := range slices.Sorted(maps.Keys(files)) {
		data, err := Canonical(name, files[name])
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
			return fmt.Errorf("write %s: %w", name, err)
		}
	}
	return nil
}

// reason returns an error's text without the operating system's path, which
// differs by machine and by OS and would make a problem unstable.
func reason(err error) string {
	var pathErr *fs.PathError
	if errors.As(err, &pathErr) {
		return pathErr.Err.Error()
	}
	return err.Error()
}

// sortGaps gives a copy of the gap register's lists their canonical form:
// gaps sorted by ID, and every required list written [] and never null, so
// an empty one stays visible in review.
func sortGaps(file *GapFile) {
	if file.Areas == nil {
		file.Areas = map[string]string{}
	}
	file.Gaps = slices.Clone(file.Gaps)
	if file.Gaps == nil {
		file.Gaps = []Gap{}
	}
	for i := range file.Gaps {
		if file.Gaps[i].Contract == nil {
			file.Gaps[i].Contract = []string{}
		}
		if file.Gaps[i].DependsOn == nil {
			file.Gaps[i].DependsOn = []string{}
		}
	}
	slices.SortStableFunc(file.Gaps, func(a, b Gap) int { return strings.Compare(a.ID, b.ID) })
}
