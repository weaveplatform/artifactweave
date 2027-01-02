package kernel

import "strings"

// StoredErrorText returns text, the text of an error or of a failure a remote
// reported, as every store can keep it: each NUL and each run of invalid
// UTF-8 becomes U+FFFD, and any other text is returned as it is. PostgreSQL
// refuses both in a text column, so the write that records a failure would
// fail itself and the failure would go unrecorded; SQLite and the in-memory
// store accept them. The result can be longer than text, so a caller that
// cuts it to a length cuts afterwards.
//
// It is for error texts only. Other content is stored as it was given, and a
// JSON column needs nothing, because the encoding escapes both.
func StoredErrorText(text string) string {
	const replacement = "\uFFFD"
	return strings.ReplaceAll(strings.ToValidUTF8(text, replacement), "\x00", replacement)
}
