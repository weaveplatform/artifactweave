package selection

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Folders holds a package policy's includedFolderPaths and excludedFolderPaths.
// Each pattern is compared with the folder that holds a version's lead file,
// from the repository root, as GavcSearcher.addIncludedFolderPathsFilter does
// with node_path in 7.161.26 [S] for Maven; other formats use the same basis [I].
type Folders struct {
	included, excluded []*regexp.Regexp
}

// NewFolders compiles both lists. A star stands for any run of characters, as
// the source's LIKE translation does; every other character is literal.
func NewFolders(included, excluded []string) Folders {
	return Folders{included: compileFolders(included, true), excluded: compileFolders(excluded, false)}
}

func compileFolders(patterns []string, inclusion bool) []*regexp.Regexp {
	out := make([]*regexp.Regexp, 0, len(patterns))
	for _, pattern := range patterns {
		pattern = strings.TrimSpace(pattern)
		// An inclusion list of only * or ** adds no filter in the source
		// (containsOnlyDefaultWildcards), which a literal compile would
		// otherwise turn into "folder is not the repository root".
		if inclusion && (pattern == "*" || pattern == "**") {
			return nil
		}
		quoted := strings.ReplaceAll(regexp.QuoteMeta(pattern), `\*`, `.*`)
		out = append(out, regexp.MustCompile("^(?:"+quoted+")$"))
	}
	return out
}

// Active reports whether either list constrains selection, so the caller
// must find the version's lead file before it can decide.
func (f Folders) Active() bool { return len(f.included) != 0 || len(f.excluded) != 0 }

// Excluded reports whether folder matches an excludedFolderPaths entry.
func (f Folders) Excluded(folder string) bool { return Matches(f.excluded, folder) }

// Included reports whether folder matches an includedFolderPaths entry, or
// the policy has none.
func (f Folders) Included(folder string) bool {
	return len(f.included) == 0 || Matches(f.included, folder)
}

// FolderOf returns the repository-relative folder holding the item at path;
// an item at the repository root has the empty folder.
func FolderOf(path string) string {
	path = strings.Trim(path, "/")
	if i := strings.LastIndexByte(path, '/'); i >= 0 {
		return path[:i]
	}
	return ""
}

// MaxFolderPaths is the documented limit on each folder list ("Up to 10
// entries", Create a Cleanup Policy [D]).
const MaxFolderPaths = 10

// NormalizeFolders trims each entry, as PackageCleanupPolicyDtoMapper's
// trimFolderPaths does [S], and drops repeats: the source keeps a set, so
// order carries no meaning, and keeping the first spelling keeps ours stable.
func NormalizeFolders(paths []string) []string {
	if paths == nil {
		return nil
	}
	out := make([]string, 0, len(paths))
	for _, path := range paths {
		path = strings.TrimSpace(path)
		if !slices.Contains(out, path) {
			out = append(out, path)
		}
	}
	return out
}

// ValidateFolders enforces the documented pattern rules [D] on normalized
// lists: a nonempty entry, a wildcard only at the start or the end, no **,
// at most MaxFolderPaths entries, and no entry in both lists. The wording of
// the refusal is artifactweave's [I].
func ValidateFolders(included, excluded []string) error {
	for _, field := range []struct {
		name string
		list []string
	}{{"includedFolderPaths", included}, {"excludedFolderPaths", excluded}} {
		name, list := field.name, field.list
		if len(list) > MaxFolderPaths {
			return folderPathError(fmt.Sprintf("%s accepts at most %d entries", name, MaxFolderPaths))
		}
		for _, path := range list {
			if path == "" || !utf8.ValidString(path) || strings.ContainsFunc(path, unicode.IsControl) {
				return folderPathError(name + " entries must be nonempty paths")
			}
			if strings.Contains(path, "**") || strings.Contains(strings.TrimSuffix(strings.TrimPrefix(path, "*"), "*"), "*") {
				return folderPathError(name + " accepts a wildcard only at the start or the end of an entry, and not **")
			}
		}
	}
	for _, path := range included {
		if slices.Contains(excluded, path) {
			return folderPathError(fmt.Sprintf("includedFolderPaths and excludedFolderPaths cannot both contain %q", path))
		}
	}
	return nil
}

// FolderPathError is a refused folder list; its text is the whole message.
type FolderPathError string

func (e FolderPathError) Error() string { return string(e) }

func folderPathError(msg string) error { return FolderPathError(msg) }
