package bundlev2

import "strings"

// given reports whether a filter's member restricts anything: a member
// that was not sent, and one sent empty, match every file, as captured.
func given(member *string) bool { return member != nil && *member != "" }

// matches reports whether the file c meets every member f gives. An empty
// filter matches every file. The package type, name, version and SHA-256
// are compared whole and with regard to case, so a file of no package
// fails any package name. The path is an Ant pattern over the file's
// address (candidate.address).
func (f Filter) matches(c candidate) bool {
	switch {
	case given(f.PackageType) && *f.PackageType != string(c.file.PackageType):
		return false
	case given(f.PackageName) && *f.PackageName != c.packageName:
		return false
	case given(f.PackageVersion) && *f.PackageVersion != c.packageVersion:
		return false
	case given(f.SHA256) && *f.SHA256 != c.file.Checksums.SHA256:
		return false
	case given(f.Path) && !matchPath(*f.Path, c.address()):
		return false
	}
	return true
}

// keeps reports whether the filters keep the file c: it matches one of
// Included, when there is any, and none of Excluded. The conditions of a
// list are alternatives, and exclusion wins.
func (f Filters) keeps(c candidate) bool {
	included := len(f.Included) == 0
	for _, one := range f.Included {
		if included = one.matches(c); included {
			break
		}
	}
	if !included {
		return false
	}
	for _, one := range f.Excluded {
		if one.matches(c) {
			return false
		}
	}
	return true
}

// matchPath reports whether the Ant pattern matches the whole path, with
// regard to case: "?" is one character of a segment, "*" any number of
// them, and a segment that is "**" any number of segments, none included.
// So "**/*.log" and "libs-local/x/*" match "libs-local/x/a.log", and
// "x/*" and "*.log" do not, as captured.
//
// The slashes follow the capture too, which is why internal/kernel/antpath
// is not used: a pattern that starts with "/" matches nothing, an empty
// segment is dropped, so "r//x/f.txt" is "r/x/f.txt", and a pattern that
// ends in "/" matches only when what comes before the slash ends in "**",
// so "r/**/" is "r/**" and "r/x/" matches nothing.
func matchPath(pattern, path string) bool {
	if strings.HasPrefix(pattern, "/") {
		return false
	}
	segments := make([]string, 0, strings.Count(pattern, "/")+1)
	for s := range strings.SplitSeq(pattern, "/") {
		if s != "" {
			segments = append(segments, s)
		}
	}
	if len(segments) == 0 || strings.HasSuffix(pattern, "/") && segments[len(segments)-1] != "**" {
		return false
	}
	return matchSegments(segments, strings.Split(path, "/"))
}

// matchSegments fills a table, one row for each pattern segment from the
// last to the first: after the row of segment i, rest[j] says whether
// pattern[i:] matches path[j:]. A "**" would otherwise be tried against
// every number of segments for each "**" before it, which is exponential
// in a pattern a request sends; the table costs the two lengths multiplied.
func matchSegments(pattern, path []string) bool {
	rest := make([]bool, len(path)+1)
	row := make([]bool, len(path)+1)
	rest[len(path)] = true
	for i := len(pattern) - 1; i >= 0; i-- {
		if pattern[i] == "**" {
			// It takes no segment, or one more than it takes from j+1.
			row[len(path)] = rest[len(path)]
			for j := len(path) - 1; j >= 0; j-- {
				row[j] = rest[j] || row[j+1]
			}
		} else {
			row[len(path)] = false
			for j := range path {
				row[j] = rest[j+1] && matchSegment(pattern[i], path[j])
			}
		}
		rest, row = row, rest
	}
	return rest[0]
}

// matchSegment matches one segment against a pattern of "?", "*" and
// literal characters, by the two-pointer walk that backs up to the last
// "*" on a mismatch.
func matchSegment(patternText, nameText string) bool {
	// By character, so that "?" takes one whatever its encoded length.
	pattern, name := []rune(patternText), []rune(nameText)
	p, n, star, mark := 0, 0, -1, 0
	for n < len(name) {
		switch {
		// Before the literal case: a "*" in the name is no reason to read
		// the pattern's as a literal.
		case p < len(pattern) && pattern[p] == '*':
			star, mark = p, n
			p++
		case p < len(pattern) && (pattern[p] == '?' || pattern[p] == name[n]):
			p++
			n++
		case star >= 0:
			mark++
			p, n = star+1, mark
		default:
			return false
		}
	}
	for p < len(pattern) && pattern[p] == '*' {
		p++
	}
	return p == len(pattern)
}
