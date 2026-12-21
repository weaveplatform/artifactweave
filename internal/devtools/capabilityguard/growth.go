package capabilityguard

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/weaveplatform/artifactweave/internal/devtools/capabilityinventory"
)

// ListGaps is the name of the gap guard's unmapped list.
const ListGaps = "gaps"

// ListNames holds the registered unmapped lists. A list file that is new at
// the head of a pull request is accepted only when the same diff adds its
// name here, which is a reviewed code change.
var ListNames = []string{ListGaps, ListClients}

const (
	listPrefix = "unmapped-"
	listSuffix = ".json"

	noBaseNotice    = "capabilityinventory: no -base; comparisons with the base skipped"
	emptyBaseNotice = "capabilityinventory: empty -base; comparisons with the base skipped"
)

var (
	errNotRegistered = errors.New("not a registered unmapped list")
	errListSchema    = errors.New("schema must be 1")
	errListOrder     = errors.New("keys are not sorted and unique")
	errListKey       = errors.New("is not \"<kind> <subject>\" of a registered kind")
	errTrailingData  = errors.New("data after the JSON value")
)

// listFile is the form of an unmapped list.
type listFile struct {
	Schema int      `json:"schema"`
	Keys   []string `json:"keys"`
}

// ListFile returns the file name of the unmapped list with the given name.
func ListFile(name string) string { return listPrefix + name + listSuffix }

// ParseList decodes the content of the unmapped list with the given name,
// strictly: unknown keys are rejected, the schema is 1, the keys are sorted
// and unique and each names a registered kind. It does not ask whether a key
// has a row, or whether its kind's file exists yet.
func ParseList(name string, data []byte) ([]string, error) {
	var file listFile
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&file); err != nil {
		return nil, fmt.Errorf("%s: %w", ListFile(name), err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%s: %w", ListFile(name), errTrailingData)
	}
	if file.Schema != capabilityinventory.SchemaVersion {
		return nil, fmt.Errorf("%s: %w", ListFile(name), errListSchema)
	}
	for i, key := range file.Keys {
		if i > 0 && file.Keys[i-1] >= key {
			return nil, fmt.Errorf("%s: %w: %q follows %q", ListFile(name), errListOrder, key, file.Keys[i-1])
		}
		kind, subject, _ := strings.Cut(key, " ")
		if subject == "" || !slices.ContainsFunc(capabilityinventory.Kinds, func(k capabilityinventory.Kind) bool { return k.Name == kind }) {
			return nil, fmt.Errorf("%s: key %q %w", ListFile(name), key, errListKey)
		}
	}
	return file.Keys, nil
}

// ReadLists reads the registered unmapped lists of the inventory directory,
// keyed by list name. A registered list with no file has no entry. Any other
// unmapped-*.json in the directory is an error.
func ReadLists(dir string) (map[string][]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("read the inventory directory: %w", err)
	}
	lists := map[string][]string{}
	var problems []error
	for _, entry := range entries {
		name, isList := strings.CutPrefix(entry.Name(), listPrefix)
		name, isJSON := strings.CutSuffix(name, listSuffix)
		if entry.IsDir() || !isList || !isJSON {
			continue
		}
		if !slices.Contains(ListNames, name) {
			problems = append(problems, fmt.Errorf("%s: %w", entry.Name(), errNotRegistered))
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			problems = append(problems, fmt.Errorf("%s: %w", entry.Name(), err))
			continue
		}
		keys, err := ParseList(name, data)
		if err != nil {
			problems = append(problems, err)
			continue
		}
		lists[name] = keys
	}
	if len(problems) != 0 {
		return nil, errors.Join(problems...)
	}
	return lists, nil
}

// WriteList writes the registered unmapped list with the given name into dir
// in canonical form: two-space indent, keys sorted and unique, one trailing
// newline.
func WriteList(dir, name string, keys []string) error {
	if !slices.Contains(ListNames, name) {
		return fmt.Errorf("%s: %w", ListFile(name), errNotRegistered)
	}
	keys = slices.Clone(keys)
	slices.Sort(keys)
	keys = slices.Compact(keys)
	if keys == nil {
		keys = []string{}
	}
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	// A key may hold <, > or &; the escaped form is unreadable in review.
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(listFile{Schema: capabilityinventory.SchemaVersion, Keys: keys}); err != nil {
		return fmt.Errorf("%s: %w", ListFile(name), err)
	}
	if err := os.WriteFile(filepath.Join(dir, ListFile(name)), out.Bytes(), 0o600); err != nil {
		return fmt.Errorf("write %s: %w", ListFile(name), err)
	}
	return nil
}

// SourcePaths are the slash-separated repository paths that GapItems and
// ClientItems read. The command materialises them at the merge base to learn
// which keys the base itself derives unmapped, so a source a guard starts to
// read belongs here too: one left out makes that guard's items unreadable at
// the base, and every key the list gains is then growth.
var SourcePaths = slices.Concat(sourceRoots, []string{
	LedgerPath, BaselinePath, ProviderSchemaPath, ScenariosPath, FormatInventoryPath, RecipesPath,
})

// Growth compares the unmapped lists at the head with those at the merge
// base, both keyed by list name, and returns a problem for each key the head
// adds. A list with no entry in base was absent there: its keys are not
// growth, which is what lets the pull request that registers a list
// introduce it. derived holds, by list name, the keys the base commit itself
// derives unmapped from its own sources and inventory. A key added from it
// is not growth either: the pull request did not introduce the item, the
// list was stale at the base, which is what two pull requests that each
// passed alone leave behind when one adds an item and the other writes the
// list from an older main.
func Growth(base, head, derived map[string][]string) []capabilityinventory.Problem {
	var problems []capabilityinventory.Problem
	for name, keys := range head {
		before, present := base[name]
		if !present {
			continue
		}
		for _, key := range keys {
			if !slices.Contains(before, key) && !slices.Contains(derived[name], key) {
				problems = append(problems, capabilityinventory.Problem{
					File:    ListFile(name),
					Message: "unmapped list " + name + " grew: " + key,
				})
			}
		}
	}
	return sorted(problems)
}

// BaseMode decides what -base asks for: given says whether the flag was
// passed and value is its value. A non-empty value compares with that
// commit. An absent flag, and a flag with an empty value (the quality gate
// passes one when it has no merge base), skip the comparisons with the base
// and nothing else, and return the notice to print. It returns no error
// today; the signature has one for the ticket that makes the base mandatory.
func BaseMode(given bool, value string) (compare bool, notice string, err error) {
	switch {
	case value != "":
		return true, "", nil
	case given:
		return false, emptyBaseNotice, nil
	}
	return false, noBaseNotice, nil
}
