package openapi31

import (
	"bytes"
	"errors"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

// Options selects the optional rules of Convert.
type Options struct {
	// Unwrap applies W1: an allOf holding one bare $ref becomes that $ref
	// with the wrapper's siblings beside it.
	Unwrap bool
}

// Edits counts how many times each rule fired.
type Edits struct {
	N1 int `json:"n1"`
	N2 int `json:"n2"`
	N3 int `json:"n3"`
	N4 int `json:"n4"`
	W1 int `json:"w1"`
}

// Total is the number of edits of every rule.
func (e Edits) Total() int { return e.N1 + e.N2 + e.N3 + e.N4 + e.W1 }

// Add adds another count to this one.
func (e *Edits) Add(o Edits) {
	e.N1 += o.N1
	e.N2 += o.N2
	e.N3 += o.N3
	e.N4 += o.N4
	e.W1 += o.W1
}

// RefusalError reports a construct Convert has no rule for, or a layout it
// cannot rewrite, by the line and key of the source fragment.
type RefusalError struct {
	Line   int
	Key    string
	Reason string
}

func (e *RefusalError) Error() string {
	return fmt.Sprintf("openapi31: line %d: %s: %s", e.Line, e.Key, e.Reason)
}

var errParse = errors.New("openapi31: parse fragment")

const (
	keyNullable = "nullable"
	keyType     = "type"
	keyRef      = "$ref"
	keyAllOf    = "allOf"
	boolTag     = "!!bool"
	from30      = "3.0.3"
	to31        = "3.1.0"
)

// nameMaps are the keys whose value maps names to objects, so the keys
// inside are a property, a path or a media type and never a keyword: a
// property called nullable is not the nullable keyword.
var nameMaps = map[string]bool{
	"properties": true, "patternProperties": true, "dependentSchemas": true, "$defs": true,
	"definitions": true, "schemas": true, "parameters": true, "responses": true, "headers": true,
	"requestBodies": true, "examples": true, "securitySchemes": true, "links": true,
	"callbacks": true, "pathItems": true, "content": true, "encoding": true, "paths": true,
	"variables": true, "mapping": true, "scopes": true,
}

// dataKeys hold literal data, in which a key called nullable means nothing.
var dataKeys = map[string]bool{"example": true, "default": true, "enum": true, "const": true, "value": true}

// compositions are the keys that make a schema without a type one N3 matches.
var compositions = map[string]bool{keyRef: true, keyAllOf: true, "oneOf": true, "anyOf": true}

type rule int

const (
	ruleN1 rule = iota
	ruleN2
	ruleN3
	ruleN4
	ruleW1
)

// site is one place a rule matches: the mapping and the index of the key
// (openapi, nullable or allOf) in its Content.
type site struct {
	rule rule
	m    *yaml.Node
	i    int
}

// Convert rewrites one YAML fragment of an OpenAPI 3.0.3 description to
// OpenAPI 3.1.0 and reports how many times each rule fired. It returns an
// error and no output for a construct it has no rule for. Lines it does not
// edit keep their bytes.
func Convert(src []byte, opts Options) ([]byte, Edits, error) {
	var edits Edits
	sites, err := find(src, opts)
	if err != nil {
		return nil, Edits{}, err
	}
	s := newSource(src)
	var spans []span
	for _, st := range sites {
		var add []span
		switch st.rule {
		case ruleN1:
			edits.N1++
			add, err = s.replaceVersion(st)
		case ruleN2:
			edits.N2++
			add, err = s.typeArray(st)
		case ruleN4:
			edits.N4++
			add, err = s.removeEntry(st.m, st.i)
		case ruleN3, ruleW1:
			// Both restructure a schema, so each is applied to a fresh parse
			// below, after the edits that only touch a line.
		}
		if err != nil {
			return nil, Edits{}, err
		}
		spans = append(spans, add...)
	}
	out := apply(src, spans)
	// N3 re-indents a whole schema, which moves every position inside it, so
	// each one is applied alone and the fragment parsed again.
	for {
		st, ok, err := first(out, opts, ruleN3)
		if err != nil {
			return nil, Edits{}, err
		}
		if !ok {
			break
		}
		edits.N3++
		if out, err = newSource(out).anyOfNull(st); err != nil {
			return nil, Edits{}, err
		}
	}
	// W1 runs last: N3 can leave a wrapper that W1 matches, and converting
	// converted output must change nothing.
	if opts.Unwrap {
		sites, err := find(out, opts)
		if err != nil {
			return nil, Edits{}, err
		}
		s, spans = newSource(out), nil
		for _, st := range sites {
			if st.rule != ruleW1 {
				continue
			}
			edits.W1++
			add, err := s.unwrap(st)
			if err != nil {
				return nil, Edits{}, err
			}
			spans = append(spans, add...)
		}
		out = apply(out, spans)
	}
	return out, edits, nil
}

// find parses a fragment and returns every site in document order, or the
// first refusal by line.
func find(src []byte, opts Options) ([]site, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(src, &doc); err != nil {
		return nil, fmt.Errorf("%w: %w", errParse, err)
	}
	w := &walker{unwrap: opts.Unwrap}
	if len(doc.Content) == 1 {
		root := doc.Content[0]
		if root.Kind == yaml.MappingNode {
			for i := 0; i < len(root.Content); i += 2 {
				if k, v := root.Content[i], root.Content[i+1]; k.Value == "openapi" && v.Value == from30 {
					w.sites = append(w.sites, site{ruleN1, root, i})
				}
			}
		}
		w.visit(root)
	}
	if len(w.refusals) > 0 {
		sort.SliceStable(w.refusals, func(a, b int) bool { return w.refusals[a].Line < w.refusals[b].Line })
		return nil, w.refusals[0]
	}
	return w.sites, nil
}

func first(src []byte, opts Options, r rule) (site, bool, error) {
	sites, err := find(src, opts)
	if err != nil {
		return site{}, false, err
	}
	for _, st := range sites {
		if st.rule == r {
			return st, true, nil
		}
	}
	return site{}, false, nil
}

type walker struct {
	unwrap   bool
	sites    []site
	refusals []*RefusalError
}

func (w *walker) refuse(n *yaml.Node, reason string) {
	w.refusals = append(w.refusals, &RefusalError{Line: n.Line, Key: n.Value, Reason: reason})
}

func (w *walker) visit(n *yaml.Node) {
	switch n.Kind {
	case yaml.MappingNode:
		w.keywords(n)
	case yaml.SequenceNode:
		for _, c := range n.Content {
			w.visit(c)
		}
	case yaml.DocumentNode, yaml.ScalarNode, yaml.AliasNode:
	}
}

// keywords walks a mapping whose keys are keywords of the description.
func (w *walker) keywords(m *yaml.Node) {
	for i := 0; i < len(m.Content); i += 2 {
		k, v := m.Content[i], m.Content[i+1]
		switch {
		case k.Value == keyNullable:
			w.nullable(m, i)
		case k.Value == "exclusiveMinimum" || k.Value == "exclusiveMaximum":
			if v.Kind == yaml.ScalarNode && v.Tag == boolTag {
				w.refuse(k, "a boolean bound has no rule: OpenAPI 3.1 wants a number")
			}
		case k.Value == keyAllOf && w.unwrap && wrapper(m, i):
			w.sites = append(w.sites, site{ruleW1, m, i})
		case dataKeys[k.Value] || strings.HasPrefix(k.Value, "x-"):
		case nameMaps[k.Value] && v.Kind == yaml.MappingNode:
			for j := 1; j < len(v.Content); j += 2 {
				w.visit(v.Content[j])
			}
		default:
			w.visit(v)
		}
	}
}

func (w *walker) nullable(m *yaml.Node, i int) {
	k, v := m.Content[i], m.Content[i+1]
	if v.Kind != yaml.ScalarNode || v.Tag != boolTag {
		w.refuse(k, "the value is not true or false")
		return
	}
	if v.Value != "true" {
		w.sites = append(w.sites, site{ruleN4, m, i})
		return
	}
	var typ *yaml.Node
	enum, composed := false, false
	for j := 0; j < len(m.Content); j += 2 {
		switch key := m.Content[j].Value; {
		case key == keyType:
			typ = m.Content[j+1]
		case key == "enum":
			enum = true
		case compositions[key]:
			composed = true
		}
	}
	switch {
	case typ != nil && typ.Kind != yaml.ScalarNode:
		w.refuse(k, "the schema's type is already a list")
	case enum:
		w.refuse(k, "the schema has an enum, to which OpenAPI 3.1 needs null added")
	case typ != nil:
		w.sites = append(w.sites, site{ruleN2, m, i})
	case composed:
		w.sites = append(w.sites, site{ruleN3, m, i})
	default:
		w.refuse(k, "not beside a type, $ref, allOf, oneOf or anyOf")
	}
}

// wrapper reports whether the allOf at index i of m is W1's shape: one
// member that is a bare $ref, with only description and extension keys
// beside the allOf.
func wrapper(m *yaml.Node, i int) bool {
	v := m.Content[i+1]
	if v.Kind != yaml.SequenceNode || len(v.Content) != 1 {
		return false
	}
	member := v.Content[0]
	if member.Kind != yaml.MappingNode || len(member.Content) != 2 || member.Content[0].Value != keyRef ||
		member.Content[1].Kind != yaml.ScalarNode {
		return false
	}
	for j := 0; j < len(m.Content); j += 2 {
		if key := m.Content[j].Value; j != i && key != "description" && !strings.HasPrefix(key, "x-") {
			return false
		}
	}
	return true
}

// span replaces src[start:end] with text.
type span struct {
	start, end int
	text       string
}

func apply(src []byte, spans []span) []byte {
	if len(spans) == 0 {
		return src
	}
	sort.SliceStable(spans, func(a, b int) bool { return spans[a].start < spans[b].start })
	var out bytes.Buffer
	at := 0
	for _, sp := range spans {
		out.Write(src[at:sp.start])
		out.WriteString(sp.text)
		at = sp.end
	}
	out.Write(src[at:])
	return out.Bytes()
}

// source maps the line and column of a node to a byte offset.
type source struct {
	data  []byte
	lines []int
}

func newSource(data []byte) *source {
	s := &source{data: data, lines: []int{0}}
	for i, b := range data {
		if b == '\n' {
			s.lines = append(s.lines, i+1)
		}
	}
	return s
}

// lineStart is the offset of a 1-based line, or the end of the data.
func (s *source) lineStart(line int) int {
	if line-1 >= len(s.lines) {
		return len(s.data)
	}
	return s.lines[line-1]
}

// offset is the byte offset of a node. yaml.v3 counts columns in characters.
func (s *source) offset(n *yaml.Node) int {
	at := s.lineStart(n.Line)
	for c := 1; c < n.Column && at < len(s.data); c++ {
		_, size := utf8.DecodeRune(s.data[at:])
		at += size
	}
	return at
}

func layout(n *yaml.Node, what string) *RefusalError {
	return &RefusalError{Line: n.Line, Key: what, Reason: "a layout this converter cannot rewrite"}
}

// scalarEnd is the offset after a scalar's text: its closing quote, or the
// end of a plain scalar on one line.
func (s *source) scalarEnd(n *yaml.Node, what string) (int, error) {
	at := s.offset(n)
	if at >= len(s.data) {
		return 0, layout(n, what)
	}
	if q := s.data[at]; q == '"' || q == '\'' {
		for i := at + 1; i < len(s.data); i++ {
			switch {
			case q == '"' && s.data[i] == '\\':
				i++
			case s.data[i] == q && q == '\'' && i+1 < len(s.data) && s.data[i+1] == q:
				i++
			case s.data[i] == q:
				return i + 1, nil
			}
		}
		return 0, layout(n, what)
	}
	end := at + len(n.Value)
	if end > len(s.data) || string(s.data[at:end]) != n.Value {
		return 0, layout(n, what)
	}
	return end, nil
}

func flow(n *yaml.Node) bool { return n.Style&yaml.FlowStyle != 0 }

func (s *source) replaceVersion(st site) ([]span, error) {
	v := st.m.Content[st.i+1]
	end, err := s.scalarEnd(v, "openapi")
	if err != nil {
		return nil, err
	}
	at := s.offset(v)
	return []span{{at, end, strings.Replace(string(s.data[at:end]), from30, to31, 1)}}, nil
}

// typeArray is N2: the nullable entry goes and the type becomes a list with
// "null".
func (s *source) typeArray(st site) ([]span, error) {
	spans, err := s.removeEntry(st.m, st.i)
	if err != nil {
		return nil, err
	}
	for j := 0; j < len(st.m.Content); j += 2 {
		if st.m.Content[j].Value != keyType {
			continue
		}
		v := st.m.Content[j+1]
		end, err := s.scalarEnd(v, keyType)
		if err != nil {
			return nil, err
		}
		at := s.offset(v)
		spans = append(spans, span{at, end, "[" + string(s.data[at:end]) + `, "null"]`})
	}
	return spans, nil
}

// removeEntry removes the scalar entry at index i of mapping m.
func (s *source) removeEntry(m *yaml.Node, i int) ([]span, error) {
	k, v := m.Content[i], m.Content[i+1]
	start := s.offset(k)
	end, err := s.scalarEnd(v, k.Value)
	if err != nil {
		return nil, err
	}
	last := i+2 >= len(m.Content)
	switch {
	case len(m.Content) == 2:
		// The only key: an empty block mapping would read as null.
		return []span{{start, end, "{}"}}, nil
	case flow(m) && !last:
		return []span{{start, s.offset(m.Content[i+2]), ""}}, nil
	case flow(m):
		comma := bytes.LastIndexByte(s.data[:start], ',')
		if comma < 0 || len(bytes.TrimSpace(s.data[comma+1:start])) != 0 {
			return nil, layout(k, k.Value)
		}
		return []span{{comma, end, ""}}, nil
	}
	line := s.lineStart(k.Line)
	if len(bytes.TrimSpace(s.data[line:start])) == 0 {
		return []span{{line, s.lineStart(v.Line + 1), ""}}, nil
	}
	// The key shares its line with the dash of a sequence item, which must
	// stay: the next key moves up beside it.
	if last {
		return nil, layout(k, k.Value)
	}
	return []span{{start, s.offset(m.Content[i+2]), ""}}, nil
}

// anyOfNull is N3: the schema without its nullable entry becomes the first
// member of an anyOf whose second member is the null type.
func (s *source) anyOfNull(st site) ([]byte, error) {
	if flow(st.m) {
		return s.anyOfNullFlow(st)
	}
	k, v := st.m.Content[st.i], st.m.Content[st.i+1]
	head := st.m.Content[0]
	indent := s.offset(head) - s.lineStart(head.Line)
	from, to := head.Line, head.Line
	for l := head.Line + 1; l <= len(s.lines); l++ {
		text := s.line(l)
		if len(strings.TrimSpace(text)) == 0 {
			continue
		}
		if len(text)-len(strings.TrimLeft(text, " ")) < indent {
			break
		}
		to = l
	}
	if k.Line != v.Line {
		return nil, layout(k, keyNullable)
	}
	eol := "\n"
	if strings.HasSuffix(string(s.data[s.lineStart(from):s.lineStart(from+1)]), "\r\n") {
		eol = "\r\n"
	}
	pad := strings.Repeat(" ", indent)
	out := []string{s.line(from)[:indent] + "anyOf:"}
	opened := false
	for l := from; l <= to; l++ {
		text := s.line(l)
		if len(text) >= indent {
			text = text[indent:]
		} else {
			text = ""
		}
		trimmed := strings.TrimSpace(text)
		switch {
		case l == k.Line:
		case trimmed == "":
			out = append(out, "")
		case !opened && !strings.HasPrefix(trimmed, "#"):
			opened = true
			out = append(out, pad+"- "+text)
		default:
			out = append(out, pad+"  "+text)
		}
	}
	out = append(out, pad+`- type: "null"`)
	var b bytes.Buffer
	b.Write(s.data[:s.lineStart(from)])
	b.WriteString(strings.Join(out, eol))
	rest := s.data[s.lineStart(to+1):]
	if len(rest) > 0 || bytes.HasSuffix(s.data, []byte("\n")) {
		b.WriteString(eol)
	}
	b.Write(rest)
	return b.Bytes(), nil
}

// line is a 1-based line without its line ending.
func (s *source) line(l int) string {
	return strings.TrimRight(string(s.data[s.lineStart(l):s.lineStart(l+1)]), "\r\n")
}

func (s *source) anyOfNullFlow(st site) ([]byte, error) {
	k := st.m.Content[st.i]
	open := s.offset(st.m)
	if open >= len(s.data) || s.data[open] != '{' {
		return nil, layout(k, keyNullable)
	}
	end, ok := s.flowEnd(open)
	if !ok {
		return nil, layout(k, keyNullable)
	}
	spans, err := s.removeEntry(st.m, st.i)
	if err != nil {
		return nil, err
	}
	spans = append(spans, span{open, open, "{anyOf: ["}, span{end, end, `, {type: "null"}]}`})
	return apply(s.data, spans), nil
}

// flowEnd is the offset after the bracket that closes the one at open.
func (s *source) flowEnd(open int) (int, bool) {
	depth := 0
	var quote byte
	for i := open; i < len(s.data); i++ {
		c := s.data[i]
		switch {
		case quote == '"' && c == '\\':
			i++
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '"' || c == '\'':
			quote = c
		case c == '{' || c == '[':
			depth++
		case c == '}' || c == ']':
			depth--
			if depth == 0 {
				return i + 1, true
			}
		}
	}
	return 0, false
}

// unwrap is W1: everything from the allOf key up to the $ref key goes, and
// so do the brackets a flow-style wrapper closes with.
func (s *source) unwrap(st site) ([]span, error) {
	k, seq := st.m.Content[st.i], st.m.Content[st.i+1]
	member := seq.Content[0]
	spans := make([]span, 0, 2)
	spans = append(spans, span{s.offset(k), s.offset(member.Content[0]), ""})
	if !flow(seq) && !flow(member) {
		return spans, nil
	}
	end, err := s.scalarEnd(member.Content[1], keyRef)
	if err != nil {
		return nil, err
	}
	at := end
	for _, closer := range []struct {
		on bool
		c  byte
	}{{flow(member), '}'}, {flow(seq), ']'}} {
		if !closer.on {
			continue
		}
		for at < len(s.data) && (s.data[at] == ' ' || s.data[at] == '\n' || s.data[at] == '\r') {
			at++
		}
		if at >= len(s.data) || s.data[at] != closer.c {
			return nil, layout(k, keyAllOf)
		}
		at++
	}
	return append(spans, span{end, at, ""}), nil
}
