package api

import (
	"strconv"
	"strings"
	"time"
	"unicode"
)

// buildSegmentDecoding reverses the encoding of a build name or number in
// the path of its build-info document: the percent escapes the JFrog CLI
// writes for the characters AQL treats specially (EncodeBuildSegment, which this must stay the
// reverse of). %22 is the apostrophe, as the CLI writes it.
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

// buildInfoEncoding is jfrog-client-go's specialAqlCharacters
// (artifactory/services/utils/aqlquerybuilder.go). The apostrophe maps to
// %22, not %27, in the client; it is kept, because the item path must match
// what the CLI queries for.
var buildInfoEncoding = map[rune]string{
	'/':  "%2F",
	'\\': "%5C",
	'|':  "%7C",
	'*':  "%2A",
	'?':  "%3F",
	'\'': "%22",
	':':  "%3A",
	';':  "%3B",
	'%':  "%25",
}

// EncodeBuildSegment encodes a build name, number or project key as the
// CLI's encodeForBuildInfoRepository does: every whitespace rune becomes a
// space, the AQL-special characters are percent-encoded, and a space next
// to an encoded slash becomes %20. It is here, beside the decoder it must
// stay the reverse of, so that a module that may import only this package
// can name a build-info document; core/model's EncodeBuildInfoSegment calls
// it, so there is one encoder.
func EncodeBuildSegment(s string) string {
	var b strings.Builder
	for _, r := range s {
		if unicode.IsSpace(r) {
			r = ' '
		}
		if enc, ok := buildInfoEncoding[r]; ok {
			b.WriteString(enc)
			continue
		}
		b.WriteRune(r)
	}
	slash := buildInfoEncoding['/']
	out := strings.ReplaceAll(b.String(), slash+" ", slash+"%20")
	return strings.ReplaceAll(out, " "+slash, "%20"+slash)
}

// The key of the default project's build-info repository, and what ends
// every other project's (core/model's BuildInfoRepo writes both).
const (
	defaultBuildRepository = "artifactory-build-info"
	buildRepositorySuffix  = "-build-info"
)

// ProjectOfBuildRepository returns the project whose build-info repository
// key is: "" for artifactory-build-info, the default project's, and for
// <segment>-build-info the project key the segment encodes. ok is false for
// any other key, and for a segment the encoding would not have written, so
// that a key maps to a project only when that project's repository has
// exactly this key.
func ProjectOfBuildRepository(key string) (project string, ok bool) {
	if key == defaultBuildRepository {
		return "", true
	}
	segment, found := strings.CutSuffix(key, buildRepositorySuffix)
	if !found || segment == "" {
		return "", false
	}
	project, decoded := decodeBuildSegment(segment)
	// "default" is another name of the default project, whose repository
	// is not default-build-info.
	if !decoded || project == "" || project == "default" || EncodeBuildSegment(project) != segment {
		return "", false
	}
	return project, true
}

// BuildDocumentPath returns the path of a run's document in its build-info
// repository, "<name>/<number>-<started, in milliseconds>.json" with both
// names encoded: the path core/model's Build.DocumentItem gives, and the one
// BuildOfDocument reads back.
func BuildDocumentPath(name, number string, started time.Time) string {
	return EncodeBuildSegment(name) + "/" + EncodeBuildSegment(number) + "-" +
		strconv.FormatInt(started.UnixMilli(), 10) + ".json"
}
