package deliverytest

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"slices"
	"strings"
)

// Errors the fixtures and the receiver check return.
var (
	ErrNoFixture = errors.New("deliverytest: no fixture")
	ErrMismatch  = errors.New("deliverytest: shape differs")
	ErrSignature = errors.New("deliverytest: X-JFrog-Event-Auth does not match")
)

//go:embed testdata/*.json
var files embed.FS

// Fixture is one documented payload.
type Fixture struct {
	Name       string          `json:"-"`
	Source     string          `json:"source"`
	UpdatedAt  string          `json:"updatedAt"` //nolint:tagliatelle // the fixture file format
	Domain     string          `json:"domain"`
	EventTypes []string        `json:"event_types"`
	Inferred   []string        `json:"inferred"`
	Payload    json.RawMessage `json:"payload"`
}

// Fixtures returns every fixture, by file name.
func Fixtures() ([]Fixture, error) { return fixturesIn(files) }

// fixturesIn reads the fixtures of fsys's testdata directory, refusing a
// file with a field the format does not have, so a misspelt key fails
// rather than leaving its value unchecked.
func fixturesIn(fsys fs.FS) ([]Fixture, error) {
	entries, err := fs.ReadDir(fsys, "testdata")
	if err != nil {
		return nil, fmt.Errorf("deliverytest: %w", err)
	}
	out := make([]Fixture, 0, len(entries))
	for _, e := range entries {
		raw, err := fs.ReadFile(fsys, "testdata/"+e.Name())
		if err != nil {
			return nil, fmt.Errorf("deliverytest: %w", err)
		}
		var f Fixture
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&f); err != nil {
			return nil, fmt.Errorf("deliverytest: %s: %w", e.Name(), err)
		}
		f.Name = strings.TrimSuffix(e.Name(), ".json")
		out = append(out, f)
	}
	return out, nil
}

// For returns the fixture of domain's eventType.
func For(domain, eventType string) (Fixture, error) { return forIn(files, domain, eventType) }

func forIn(fsys fs.FS, domain, eventType string) (Fixture, error) {
	all, err := fixturesIn(fsys)
	if err != nil {
		return Fixture{}, err
	}
	for _, f := range all {
		if f.Domain == domain && slices.Contains(f.EventTypes, eventType) {
			return f, nil
		}
	}
	return Fixture{}, fmt.Errorf("%w for %s %s", ErrNoFixture, domain, eventType)
}

// node is a parsed JSON value that keeps its object keys in order.
type node struct {
	kind  string // object, array, string, number, bool, null
	keys  []string
	items map[string]node
	elems []node
}

func parse(dec *json.Decoder) (node, error) {
	tok, err := dec.Token()
	if err != nil {
		return node{}, err //nolint:wrapcheck // Shape wraps
	}
	switch t := tok.(type) {
	case json.Delim:
		switch t {
		case '{':
			n := node{kind: "object", items: map[string]node{}}
			for dec.More() {
				k, err := dec.Token()
				if err != nil {
					return node{}, err //nolint:wrapcheck // Shape wraps
				}
				key, _ := k.(string)
				v, err := parse(dec)
				if err != nil {
					return node{}, err
				}
				n.keys = append(n.keys, key)
				n.items[key] = v
			}
			_, err := dec.Token()
			return n, err //nolint:wrapcheck // Shape wraps
		case '[':
			n := node{kind: "array"}
			for dec.More() {
				v, err := parse(dec)
				if err != nil {
					return node{}, err
				}
				n.elems = append(n.elems, v)
			}
			_, err := dec.Token()
			return n, err //nolint:wrapcheck // Shape wraps
		}
	case string:
		return node{kind: "string"}, nil
	case json.Number:
		return node{kind: "number"}, nil
	case bool:
		return node{kind: "bool"}, nil
	case nil:
		return node{kind: "null"}, nil
	}
	return node{}, fmt.Errorf("%w: token %v", ErrMismatch, tok)
}

func parseAll(raw []byte) (node, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	n, err := parse(dec)
	if err != nil {
		return node{}, err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return node{}, fmt.Errorf("%w: trailing data after the JSON value", ErrMismatch)
	}
	return n, nil
}

// Shape reports how got differs from want in shape: every object must have
// the same keys in the same order, every value the same JSON type, and
// every array element the shape of want's first element. An empty array
// matches any array.
func Shape(want, got []byte) error {
	w, err := parseAll(want)
	if err != nil {
		return fmt.Errorf("fixture: %w", err)
	}
	g, err := parseAll(got)
	if err != nil {
		return fmt.Errorf("payload: %w", err)
	}
	return compare("$", w, g)
}

func compare(at string, w, g node) error {
	if w.kind != g.kind {
		return fmt.Errorf("%w: %s: want %s, got %s", ErrMismatch, at, w.kind, g.kind)
	}
	switch w.kind {
	case "object":
		if !slices.Equal(w.keys, g.keys) {
			return fmt.Errorf("%w: %s: want keys %v, got %v", ErrMismatch, at, w.keys, g.keys)
		}
		for _, k := range w.keys {
			if err := compare(at+"."+k, w.items[k], g.items[k]); err != nil {
				return err
			}
		}
	case "array":
		if len(w.elems) == 0 {
			return nil
		}
		for i, e := range g.elems {
			if err := compare(fmt.Sprintf("%s[%d]", at, i), w.elems[0], e); err != nil {
				return err
			}
		}
	}
	return nil
}

// Verify checks a predefined handler's X-JFrog-Event-Auth value: the raw
// secret, or with signed set the lowercase hex HMAC-SHA256 of the exact
// body bytes under secret. Both compare in constant time.
func Verify(secret string, body []byte, header string, signed bool) error {
	want := secret
	if signed {
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write(body)
		want = hex.EncodeToString(mac.Sum(nil))
	}
	if !hmac.Equal([]byte(want), []byte(header)) {
		return ErrSignature
	}
	return nil
}
