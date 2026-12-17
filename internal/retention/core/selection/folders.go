package selection

import (
	"regexp"
	"strings"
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
