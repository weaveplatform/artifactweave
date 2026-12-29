package api

import (
	"strings"
)

// buildSegmentDecoding reverses the encoding of a build name or number in
// the path of its build-info document: the percent escapes the JFrog CLI
// writes for the characters AQL treats specially (core/model's
// EncodeBuildInfoSegment, which this must stay the reverse of). %22 is the
// apostrophe, as the CLI writes it.
var buildSegmentDecoding = map[string]byte{
	"%2F": '/', "%5C": '\\', "%7C": '|', "%2A": '*', "%3F": '?',
	"%22": '\'', "%3A": ':', "%3B": ';', "%25": '%', "%20": ' ',
}

// BuildOfDocument returns the name and number of the build whose document
// is stored at path of a build-info repository,
// "<name>/<number>-<started, in milliseconds>.json" with both names
// encoded. ok is false for any other path.
//
// The encoding turned every white-space character into a space, so a name
// reads back with spaces where it had tabs or line breaks.
func BuildOfDocument(path string) (name, number string, ok bool) {
	folder, file, found := strings.Cut(strings.Trim(path, "/"), "/")
	file, isJSON := strings.CutSuffix(file, ".json")
	if !found || !isJSON || strings.Contains(file, "/") {
		return "", "", false
	}
	// The number may hold a hyphen; the last one starts the timestamp.
	cut := strings.LastIndexByte(file, '-')
	if cut < 0 || cut == len(file)-1 || strings.Trim(file[cut+1:], "0123456789") != "" {
		return "", "", false
	}
	name, okName := decodeBuildSegment(folder)
	number, okNumber := decodeBuildSegment(file[:cut])
	if !okName || !okNumber || name == "" || number == "" {
		return "", "", false
	}
	return name, number, true
}

// decodeBuildSegment reverses the escapes of one encoded segment. A
// percent sign that starts none of them was not written by the encoding,
// which escapes the sign itself.
func decodeBuildSegment(s string) (string, bool) {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] != '%' {
			b.WriteByte(s[i])
			continue
		}
		if i+3 > len(s) {
			return "", false
		}
		c, known := buildSegmentDecoding[s[i:i+3]]
		if !known {
			return "", false
		}
		b.WriteByte(c)
		i += 2
	}
	return b.String(), true
}
