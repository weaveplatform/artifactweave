package archive

import (
	"fmt"
	"strings"
)

func convertAntPath(pattern string) (aqlExpression, error) {
	segments := antSegments(pattern)
	if len(segments) == 1 && segments[0] == "**" {
		return condition("path", "$match", "*"), nil
	}
	var hasGlobstar bool
	var segmentWildcard bool
	for _, seg := range segments {
		if seg == "**" {
			hasGlobstar = true
			continue
		}
		segmentWildcard = segmentWildcard || strings.ContainsAny(seg, "*?")
	}
	if !hasGlobstar {
		path := strings.Join(segments, "/")
		if !segmentWildcard {
			return condition("path", "$eq", path), nil
		}
		// In a canonical path with exactly these many segments, the
		// delimiters in the glob must align with the stored delimiters.
		return group(true, []aqlExpression{
			condition("path", "$match", path),
			condition("depth", "$eq", len(segments)+1),
		}), nil
	}
	parts, ok := antGlobstarParts(segments)
	if !ok {
		return aqlExpression{}, invalidSelection(fmt.Sprintf(
			"Ant path pattern %q cannot be represented exactly in AQL", pattern,
		))
	}
	if len(parts) == 1 && parts[0] == "*" {
		return condition("depth", "$ne", 1), nil
	}
	optional := 0
	for _, part := range parts {
		if part == "**" {
			optional++
		}
	}
	// Bound the expansion before building a query under the AQL length limit.
	if optional > 7 {
		return aqlExpression{}, invalidSelection(fmt.Sprintf("Ant path pattern %q exceeds AQL conversion limits", pattern))
	}
	terms := make([]aqlExpression, 0, 1<<optional)
	for bits := range 1 << optional {
		variant := make([]string, 0, len(parts))
		remaining := bits
		for _, seg := range parts {
			if seg == "**" {
				if remaining&1 != 0 {
					variant = append(variant, "*")
				}
				remaining >>= 1
				continue
			}
			variant = append(variant, seg)
		}
		value := strings.Join(variant, "/")
		op := "$eq"
		if strings.ContainsRune(value, '*') {
			op = "$match"
		}
		terms = append(terms, condition("path", op, value))
	}
	return group(false, terms), nil
}

// A run of whole-segment wildcards with a globstar accepts any path
// segment sequence of at least as many segments as there are single stars.
func antGlobstarParts(segments []string) ([]string, bool) {
	out := make([]string, 0, len(segments))
	for len(segments) > 0 {
		segment := segments[0]
		if segment != "*" && segment != "**" {
			if strings.ContainsAny(segment, "*?") {
				return nil, false
			}
			out = append(out, segment)
			segments = segments[1:]
			continue
		}
		var stars int
		var recursive bool
		for len(segments) > 0 && (segments[0] == "*" || segments[0] == "**") {
			if segments[0] == "**" {
				recursive = true
			} else {
				stars++
			}
			segments = segments[1:]
		}
		if !recursive {
			return nil, false
		}
		if stars == 0 {
			out = append(out, "**")
		}
		for range stars {
			out = append(out, "*")
		}
	}
	return out, true
}

func antSegments(pattern string) []string {
	pattern = strings.TrimPrefix(pattern, "/")
	if pattern == "" || strings.HasSuffix(pattern, "/") {
		pattern += "**"
	}
	segments := []string{}
	for seg := range strings.SplitSeq(pattern, "/") {
		if seg == "**" && len(segments) != 0 && segments[len(segments)-1] == "**" {
			continue
		}
		segments = append(segments, seg)
	}
	return segments
}
