package scim

import (
	"strconv"
	"unicode/utf8"

	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

// The scimType keywords this server answers (RFC 7644 section 3.12; research
// 45 SR-04). The SCIM error profile writes an error's Code as scimType only
// when it is one of these.
const (
	TypeInvalidFilter = "invalidFilter"
	TypeInvalidPath   = "invalidPath"
	TypeNoTarget      = "noTarget"
	TypeInvalidValue  = "invalidValue"
	TypeInvalidSyntax = "invalidSyntax"
	TypeMutability    = "mutability"
	TypeTooMany       = "tooMany"
	TypeUniqueness    = "uniqueness"
)

// The bounds of research 45 SR-20 (owner decision 36). The filter parser
// bounds nothing itself, so each is checked here.
const (
	// MaxFilterLength is the most bytes a filter or a PATCH path may have.
	// It is checked before the parser sees the input, and it is what keeps
	// the parser's recursion shallow.
	MaxFilterLength = 1024
	// MaxFilterNesting is the most levels of not, parentheses, value paths
	// and logical operators a filter or a path may nest.
	MaxFilterNesting = 16
	// MaxPatchOperations is the most operations one PATCH may carry.
	MaxPatchOperations = 1000
	// MaxMembers is the most elements a multi-valued attribute may hold in
	// a request or after a PATCH.
	MaxMembers = 10000
)

// Refuse returns the error of a refused SCIM request: status, with scimType
// when the refusal has one. A refusal without a scimType (SR-04 gives a 413
// none) keeps the status's own code, which the SCIM error profile does not
// write.
func Refuse(status int, scimType, detail string) error {
	if scimType == "" {
		return apierror.New(status, detail)
	}
	return &apierror.Error{Status: status, Code: scimType, Message: detail}
}

// echoLimit is how many bytes of a caller's filter, path or name a detail
// repeats. More would let a request choose most of its own error body.
const echoLimit = 64

// echo quotes at most the first echoLimit bytes of what the caller sent, cut
// at a rune boundary. It is never given a stored value.
func echo(s string) string {
	if len(s) > echoLimit {
		s = s[:echoLimit]
		for len(s) > 0 && !utf8.ValidString(s) {
			s = s[:len(s)-1]
		}
	}
	return strconv.Quote(s)
}
