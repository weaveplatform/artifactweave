package attest

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// invalidError is a refused document. It matches kernel.ErrInvalid, and its
// text is the fault alone, safe to answer a client with: every text is
// written here, and none holds a name or value read from the document.
type invalidError struct{ reason string }

func (e invalidError) Error() string { return e.reason }

// Unwrap makes errors.Is(err, kernel.ErrInvalid) hold.
func (invalidError) Unwrap() error { return kernel.ErrInvalid }

func invalidf(format string, a ...any) error { return invalidError{reason: fmt.Sprintf(format, a...)} }

// shape names the members this package reads at one object level, and the
// shapes of the members that hold objects, or lists of objects, it reads
// into. A nil shape is a level the package reads nothing from, such as the
// predicate.
type shape struct {
	known []string
	below map[string]*shape
}

// members parses raw as one JSON object and returns its members by their
// exact names. what names the document in a refusal.
//
// It refuses a member repeated at any level, and a member whose name
// differs from a known one only in case, before anything is read: two
// parsers that pick different values of one member would see different
// subjects, and encoding/json would read a case variant as the known member.
func members(raw []byte, what string, sh *shape) (map[string]json.RawMessage, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	var first json.RawMessage
	// Decode checks the whole value's syntax and refuses nesting deeper
	// than encoding/json's own limit, which bounds scan's recursion.
	if err := dec.Decode(&first); err != nil {
		return nil, invalidf("the %s is not valid JSON", what)
	}
	if kind(first) != '{' {
		return nil, invalidf("the %s is not a JSON object", what)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, invalidf("the %s has data after its JSON object", what)
	}
	walk := json.NewDecoder(bytes.NewReader(first))
	// Without UseNumber a number outside float64 fails Token, though the
	// document is valid JSON.
	walk.UseNumber()
	if err := scan(walk, sh, what); err != nil {
		return nil, err
	}
	var out map[string]json.RawMessage
	if err := json.Unmarshal(first, &out); err != nil {
		return nil, invalidf("the %s is not valid JSON", what)
	}
	return out, nil
}

// scan reads one value from dec, and refuses a repeated member anywhere in
// it and a case variant of a known member at the levels sh describes.
func scan(dec *json.Decoder, sh *shape, what string) error {
	tok, err := dec.Token()
	if err != nil {
		return invalidf("the %s is not valid JSON", what)
	}
	switch tok {
	case json.Delim('{'):
		seen := map[string]struct{}{}
		for dec.More() {
			nameTok, err := dec.Token()
			name, isName := nameTok.(string)
			if err != nil || !isName {
				return invalidf("the %s is not valid JSON", what)
			}
			if _, repeated := seen[name]; repeated {
				return invalidf("the %s repeats a member", what)
			}
			seen[name] = struct{}{}
			var below *shape
			if sh != nil {
				for _, known := range sh.known {
					// EqualFold is encoding/json's own rule for matching a
					// member to a struct field.
					if name != known && strings.EqualFold(name, known) {
						return invalidf("the %s has a member that differs from %q only in case", what, known)
					}
				}
				below = sh.below[name]
			}
			if err := scan(dec, below, what); err != nil {
				return err
			}
		}
	case json.Delim('['):
		for dec.More() {
			// A list's elements have the shape of the member that holds it.
			if err := scan(dec, sh, what); err != nil {
				return err
			}
		}
	default:
		return nil
	}
	if _, err := dec.Token(); err != nil {
		return invalidf("the %s is not valid JSON", what)
	}
	return nil
}

// kind is the first byte of a JSON value, which tells its type, or 0 for a
// member that is absent.
func kind(raw json.RawMessage) byte {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return 0
	}
	return raw[0]
}

// absent reports that a member is missing or null.
func absent(raw json.RawMessage) bool {
	k := kind(raw)
	return k == 0 || k == 'n'
}

// text returns a member that is a JSON string.
func text(raw json.RawMessage) (string, bool) {
	if kind(raw) != '"' {
		return "", false
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return "", false
	}
	return s, true
}

// decodeBase64 decodes s in the standard or the URL-safe alphabet, padded or
// not. The standard library's decoders each take one of the four forms, so
// the form is read from the text. Text that mixes the alphabets is refused.
func decodeBase64(s string) ([]byte, bool) {
	std, url := strings.ContainsAny(s, "+/"), strings.ContainsAny(s, "-_")
	if std && url {
		return nil, false
	}
	enc := base64.RawStdEncoding
	if url {
		enc = base64.RawURLEncoding
	}
	if strings.HasSuffix(s, "=") {
		enc = enc.WithPadding(base64.StdPadding)
	}
	out, err := enc.DecodeString(s)
	return out, err == nil
}
