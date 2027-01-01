package aql

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
)

// The query text is AQL's method-chain syntax around JSON values. The JSON
// is parsed here rather than by encoding/json because AQL objects may
// repeat a key ({"path":...,"path":...} is an implicit $and) and because
// errors must point at the offending offset.

type tokKind int

const (
	tokEOF tokKind = iota
	tokIdent
	tokString
	tokNumber
	tokPunct
)

type token struct {
	kind tokKind
	text string // identifier, punctuation, number literal, or decoded string
	pos  int
}

type lexer struct {
	src string
	pos int
}

func syntaxErrf(pos int, format string, args ...any) error {
	return fmt.Errorf("%w at offset %d: %s", ErrSyntax, pos, fmt.Sprintf(format, args...))
}

func (l *lexer) next() (token, error) {
	for l.pos < len(l.src) && strings.IndexByte(" \t\r\n", l.src[l.pos]) >= 0 {
		l.pos++
	}
	start := l.pos
	if l.pos >= len(l.src) {
		return token{kind: tokEOF, pos: start}, nil
	}
	c := l.src[l.pos]
	switch {
	case strings.IndexByte(".(){}[]:,", c) >= 0:
		l.pos++
		return token{kind: tokPunct, text: string(c), pos: start}, nil
	case c == '"':
		return l.str()
	case c == '-' || isDigit(c):
		return l.number()
	case isIdentStart(c):
		for l.pos < len(l.src) && isIdentPart(l.src[l.pos]) {
			l.pos++
		}
		return token{kind: tokIdent, text: l.src[start:l.pos], pos: start}, nil
	}
	r, _ := utf8.DecodeRuneInString(l.src[l.pos:])
	return token{}, syntaxErrf(start, "unexpected %q", r)
}

// str scans a JSON string and decodes it with encoding/json, which checks
// escapes and rejects control characters.
func (l *lexer) str() (token, error) {
	start := l.pos
	l.pos++
	for l.pos < len(l.src) {
		switch l.src[l.pos] {
		case '\\':
			l.pos += 2
			continue
		case '"':
			l.pos++
			var s string
			if err := json.Unmarshal([]byte(l.src[start:l.pos]), &s); err != nil {
				return token{}, syntaxErrf(start, "invalid string: %v", err)
			}
			return token{kind: tokString, text: s, pos: start}, nil
		}
		l.pos++
	}
	return token{}, syntaxErrf(start, "unterminated string")
}

// number scans a JSON number literal.
func (l *lexer) number() (token, error) {
	start := l.pos
	if l.src[l.pos] == '-' {
		l.pos++
	}
	digits := func() int {
		n := 0
		for l.pos < len(l.src) && isDigit(l.src[l.pos]) {
			l.pos++
			n++
		}
		return n
	}
	if digits() == 0 {
		return token{}, syntaxErrf(start, "invalid number")
	}
	if l.pos < len(l.src) && l.src[l.pos] == '.' {
		l.pos++
		if digits() == 0 {
			return token{}, syntaxErrf(start, "invalid number")
		}
	}
	if l.pos < len(l.src) && (l.src[l.pos] == 'e' || l.src[l.pos] == 'E') {
		l.pos++
		if l.pos < len(l.src) && (l.src[l.pos] == '+' || l.src[l.pos] == '-') {
			l.pos++
		}
		if digits() == 0 {
			return token{}, syntaxErrf(start, "invalid number")
		}
	}
	return token{kind: tokNumber, text: l.src[start:l.pos], pos: start}, nil
}

func isDigit(c byte) bool      { return c >= '0' && c <= '9' }
func isIdentStart(c byte) bool { return c == '_' || (c|0x20 >= 'a' && c|0x20 <= 'z') }
func isIdentPart(c byte) bool  { return isIdentStart(c) || isDigit(c) }

// valueKind is the kind of a JSON value.
type valueKind int

const (
	vObject valueKind = iota
	vArray
	vString
	vNumber
	vBool
	vNull
)

// value is a JSON value that keeps object members in order, duplicates
// included.
type value struct {
	kind    valueKind
	pos     int
	members []member
	items   []value
	text    string // string contents or number literal
	b       bool
}

type member struct {
	key string
	pos int
	val value
}

type parser struct {
	lx  lexer
	tok token
}

func (p *parser) advance() error {
	t, err := p.lx.next()
	p.tok = t
	return err
}

func (p *parser) punct(s string) bool { return p.tok.kind == tokPunct && p.tok.text == s }

func (p *parser) expect(s string) error {
	if !p.punct(s) {
		return syntaxErrf(p.tok.pos, "expected %q, found %s", s, p.describe())
	}
	return p.advance()
}

func (p *parser) describe() string {
	if p.tok.kind == tokEOF {
		return "end of query"
	}
	return strconv.Quote(p.tok.text)
}

// maxValueDepth bounds raw JSON nesting; criteria nesting is checked
// against maxDepth when the tree is built, and an $and or $or level is an
// object and an array.
const maxValueDepth = 2*maxDepth + 4

func (p *parser) value(depth int) (value, error) {
	if depth > maxValueDepth {
		return value{}, syntaxErrf(p.tok.pos, "nesting deeper than %d levels", maxDepth)
	}
	t := p.tok
	switch {
	case p.punct("{"):
		return p.object(depth)
	case p.punct("["):
		if err := p.advance(); err != nil {
			return value{}, err
		}
		v := value{kind: vArray, pos: t.pos}
		for !p.punct("]") {
			if len(v.items) > 0 {
				if err := p.expect(","); err != nil {
					return value{}, err
				}
			}
			item, err := p.value(depth + 1)
			if err != nil {
				return value{}, err
			}
			v.items = append(v.items, item)
		}
		return v, p.advance()
	case t.kind == tokString:
		return value{kind: vString, pos: t.pos, text: t.text}, p.advance()
	case t.kind == tokNumber:
		return value{kind: vNumber, pos: t.pos, text: t.text}, p.advance()
	case t.kind == tokIdent && (t.text == "true" || t.text == "false"):
		return value{kind: vBool, pos: t.pos, b: t.text == "true"}, p.advance()
	case t.kind == tokIdent && t.text == "null":
		return value{kind: vNull, pos: t.pos}, p.advance()
	}
	return value{}, syntaxErrf(t.pos, "expected a value, found %s", p.describe())
}

func (p *parser) object(depth int) (value, error) {
	v := value{kind: vObject, pos: p.tok.pos}
	if err := p.advance(); err != nil {
		return value{}, err
	}
	for !p.punct("}") {
		if len(v.members) > 0 {
			if err := p.expect(","); err != nil {
				return value{}, err
			}
		}
		if p.tok.kind != tokString {
			return value{}, syntaxErrf(p.tok.pos, "expected a quoted key, found %s", p.describe())
		}
		m := member{key: p.tok.text, pos: p.tok.pos}
		if err := p.advance(); err != nil {
			return value{}, err
		}
		if err := p.expect(":"); err != nil {
			return value{}, err
		}
		val, err := p.value(depth + 1)
		if err != nil {
			return value{}, err
		}
		m.val = val
		v.members = append(v.members, m)
	}
	return v, p.advance()
}

// otherDomains are AQL's other primary domains, refused as unsupported
// rather than as a syntax error. item.infos is documented as a primary
// domain (aql-entities-fields-reference); the item store keeps no record
// of who changed an item's properties or of their checksum, so it is not
// served.
var otherDomains = []string{
	"entries", "archive", "property", "item.infos",
	"promotions", "modules", "dependencies", "artifacts",
}

// methods maps each served domain's methods to what they do. The
// properties domain is served for its update action only: it selects items
// by their "item.<field>" criteria.
var methods = map[string]map[string]Action{
	"items":             {"find": Find, "delete": DeleteItems},
	"properties":        {"update": UpdateProperties},
	"builds":            {"find": Find},
	"build.promotions":  {"find": Find},
	"releases":          {"find": Find},
	"release_artifacts": {"find": Find},
}

// domains maps each served domain to what its queries find; the actions
// both work on items.
var domains = map[string]Domain{
	"items": DomainItems, "properties": DomainItems,
	"builds": DomainBuilds, "build.promotions": DomainPromotions,
	"releases": DomainReleases, "release_artifacts": DomainReleaseArtifacts,
}

// UnsupportedDomain is the refusal of a primary domain this server does not
// serve, and of a release domain when it is built without the releases
// module's reader. Its text predates the release domains and is kept, so
// the answer of a domain that stays unsupported does not change.
func UnsupportedDomain(domain string) error {
	return fmt.Errorf(
		"%w: the %s domain (items, builds, build.promotions and properties.update are served)",
		ErrUnsupported,
		domain,
	)
}

// String is the action as a query spells it.
func (a Action) String() string {
	switch a {
	case DeleteItems:
		return "items.delete"
	case UpdateProperties:
		return "properties.update"
	}
	return "items.find"
}

// Parse parses an items, builds, build.promotions, releases or
// release_artifacts query, items.delete or properties.update. Errors wrap ErrEmpty, ErrSyntax, ErrUnsupported,
// ErrInvalid or ErrTooLong.
//
//nolint:gocyclo // One pass in grammar order, so each error is raised where the text breaks the grammar.
func Parse(src string) (*Query, error) {
	if strings.TrimSpace(src) == "" {
		return nil, ErrEmpty
	}
	if utf8.RuneCountInString(src) > MaxLength {
		return nil, ErrTooLong
	}
	p := &parser{lx: lexer{src: src}}
	if err := p.advance(); err != nil {
		return nil, err
	}
	if p.tok.kind != tokIdent {
		return nil, syntaxErrf(p.tok.pos, "expected a domain, found %s", p.describe())
	}
	domain, err := p.domain()
	if err != nil {
		return nil, err
	}
	served, ok := methods[domain]
	if !ok {
		if slices.Contains(otherDomains, domain) {
			return nil, UnsupportedDomain(domain)
		}
		return nil, syntaxErrf(p.tok.pos, "unknown domain %q", domain)
	}
	d := domains[domain]
	if err := p.advance(); err != nil {
		return nil, err
	}
	if err := p.expect("."); err != nil {
		return nil, err
	}
	method := p.tok.text
	action, ok := served[method]
	if p.tok.kind != tokIdent || !ok {
		if p.tok.kind == tokIdent && slices.Contains([]string{"find", "delete", "update"}, method) {
			return nil, fmt.Errorf("%w: %s.%s", ErrUnsupported, domain, method)
		}
		return nil, syntaxErrf(p.tok.pos, "expected find, delete or update, found %s", p.describe())
	}
	if err := p.advance(); err != nil {
		return nil, err
	}
	if err := p.expect("("); err != nil {
		return nil, err
	}
	// An action without .dryRun() is a dry run: Artifactory documents no
	// default, and the one that cannot destroy anything by omission is safe.
	q := &Query{
		Distinct: true, Domain: d, Action: action, DryRun: action != Find,
		isRooted: d == DomainItems,
	}
	root, err := p.criteriaList(method, action, d)
	if err != nil {
		return nil, err
	}
	// The implicit type=file is the items domain's; properties.update
	// reaches folders too, since they carry properties.
	if d == DomainItems && action != UpdateProperties && !mentionsType(root) {
		root = append(root, &FieldCriterion{Field: FieldType, Op: OpEq, Text: "file"})
	}
	q.Criteria = root
	seen := map[string]bool{}
	for p.punct(".") {
		if err := p.advance(); err != nil {
			return nil, err
		}
		if p.tok.kind != tokIdent {
			return nil, syntaxErrf(p.tok.pos, "expected a modifier, found %s", p.describe())
		}
		name, pos := p.tok.text, p.tok.pos
		if seen[name] {
			return nil, syntaxErrf(pos, "%s given twice", name)
		}
		seen[name] = true
		if err := p.advance(); err != nil {
			return nil, err
		}
		if err := p.expect("("); err != nil {
			return nil, err
		}
		if err := p.modifier(q, name, pos); err != nil {
			return nil, err
		}
		if err := p.expect(")"); err != nil {
			return nil, err
		}
	}
	if p.tok.kind != tokEOF {
		return nil, syntaxErrf(p.tok.pos, "unexpected %s after the query", p.describe())
	}
	if action == UpdateProperties && (!seen["keys"] || !seen["newValue"]) {
		return nil, fmt.Errorf("%w: properties.update needs .keys() and .newValue()", ErrInvalid)
	}
	if err := q.validate(); err != nil {
		return nil, err
	}
	// "@<key>" includes also filter out items that have none of the keys
	// (research 22 §1.2), as any-value criteria joined by $or would; one of a
	// related row, or a run's own, filters on the row its path reaches.
	if q.Domain == DomainItems {
		switch keys := q.keyIncludes(); len(keys) {
		case 0:
		case 1:
			q.Criteria = append(q.Criteria.(And), anyKey(keys)[0])
		default:
			q.Criteria = append(q.Criteria.(And), anyKey(keys))
		}
	}
	q.Criteria = append(q.Criteria.(And), q.keyFilters()...)
	// properties.update changes the keys an item has and adds none, so an
	// item without any of them is not affected and is no row.
	if action == UpdateProperties {
		q.Criteria = append(q.Criteria.(And), anyKey(q.Keys))
	}
	q.Criteria = joinRoot(q.Criteria.(And)) //nolint:forcetypeassert // the root is always an And
	return q, nil
}

// anyKey is the criterion an item meets when it has one of keys, with any
// value.
func anyKey(keys []string) Or {
	has := make(Or, len(keys))
	for n, k := range keys {
		has[n] = &PropertyCriterion{Key: k, Op: OpEq, Value: "*"}
	}
	return has
}

// criteriaList reads the arguments of find, delete or update and the
// closing parenthesis: no criteria, or criteria objects separated by commas,
// which Artifactory reads as an implicit $and (aql-search-criteria,
// "Compounding Criteria"). The result is always an And, so the implicit
// criteria Parse adds can join it.
func (p *parser) criteriaList(method string, action Action, d Domain) (And, error) {
	root := And{}
	for objects := 0; !p.punct(")"); objects++ {
		if objects > 0 {
			if err := p.expect(","); err != nil {
				return nil, err
			}
		}
		v, err := p.value(0)
		if err != nil {
			return nil, err
		}
		if v.kind != vObject {
			return nil, syntaxErrf(v.pos, "%s takes an object", method)
		}
		if action == UpdateProperties {
			if v, err = itemCriteria(v); err != nil {
				return nil, err
			}
		}
		if len(v.members) == 0 {
			continue
		}
		n, err := criteria(v, 0, d)
		if err != nil {
			return nil, err
		}
		if a, ok := n.(And); ok {
			root = append(root, a...)
		} else {
			root = append(root, n)
		}
	}
	return root, p.expect(")")
}

// domain reads the primary domain's name. build.promotions and item.infos
// are the ones with a dot, so they span three tokens; the parser is left on
// the last.
func (p *parser) domain() (string, error) {
	name := p.tok.text
	if name != "build" && name != "item" {
		return name, nil
	}
	if err := p.advance(); err != nil {
		return "", err
	}
	if err := p.expect("."); err != nil {
		return "", err
	}
	if p.tok.kind != tokIdent {
		return "", syntaxErrf(p.tok.pos, "expected a domain, found %s", p.describe())
	}
	return name + "." + p.tok.text, nil
}

// itemCriteria rewrites properties.update criteria, whose item fields are
// "item.<field>", into the items domain's spelling, through $and and $or.
// The properties domain's own fields, key and value, are not served: the
// keys an update changes are its .keys().
func itemCriteria(v value) (value, error) {
	out := v
	out.members = make([]member, len(v.members))
	for n, m := range v.members {
		f, isItem := strings.CutPrefix(m.key, "item.")
		_, known := fieldKinds[Field(f)]
		switch {
		case m.key == "$and" || m.key == "$or":
			// A malformed operand is left for criterion to report.
			items := make([]value, len(m.val.items))
			for i, item := range m.val.items {
				if item.kind == vObject {
					var err error
					if item, err = itemCriteria(item); err != nil {
						return value{}, err
					}
				}
				items[i] = item
			}
			m.val.items = items
		case isItem && known:
			m.key = f
		case m.key == "$msp", m.key == "key", m.key == "value",
			strings.Contains(m.key, "."), strings.HasPrefix(m.key, "@"):
			return value{}, fmt.Errorf(
				"%w: %q in properties.update (it selects items by item.<field>)",
				ErrUnsupported, m.key,
			)
		case !strings.HasPrefix(m.key, "$"):
			return value{}, syntaxErrf(m.pos, "unknown field %q", m.key)
		}
		out.members[n] = m
	}
	return out, nil
}

// validate applies Artifactory's output rules (research 22 §1.2): sorting
// only on fields in the output, and virtual_repos only beside repo, path and
// name. Sort, offset and limit beside a property or statistic include are
// not refused, because Artifactory accepts them and jf rt s --offset sends
// .offset() beside "property" (its include drops "property" only for a sort
// or a limit). They apply to the items (decision 0012, "Exploding
// includes").
func (q *Query) validate() error {
	fields := q.Fields()
	if q.Sort != nil {
		for _, f := range q.Sort.Fields {
			if !slices.Contains(fields, f) {
				return fmt.Errorf("%w: sort on %q, which the output leaves out", ErrInvalid, f)
			}
		}
	}
	if q.VirtualRepos() {
		for _, f := range []Field{FieldRepo, FieldPath, FieldName} {
			if !slices.Contains(fields, f) {
				return fmt.Errorf(
					"%w: virtual_repos needs repo, path and name in the output",
					ErrInvalid,
				)
			}
		}
	}
	return nil
}

// modifiers lists the suffixes each kind of query takes.
var modifiers = map[Action][]string{
	Find:             {"include", "sort", "offset", "limit", "transitive", "distinct"},
	DeleteItems:      {"dryRun"},
	UpdateProperties: {"keys", "newValue", "dryRun"},
}

// modifier parses the arguments of one suffix.
//
//nolint:gocyclo // One case per suffix, each with the argument rules Artifactory documents for it.
func (p *parser) modifier(q *Query, name string, pos int) error {
	var args []value
	for !p.punct(")") {
		if len(args) > 0 {
			if err := p.expect(","); err != nil {
				return err
			}
		}
		v, err := p.value(0)
		if err != nil {
			return err
		}
		args = append(args, v)
	}
	if !slices.Contains(modifiers[q.Action], name) {
		for _, names := range modifiers {
			if slices.Contains(names, name) {
				// JFrog documents limit, offset and sort as not supported
				// with delete; the actions return the default fields.
				return fmt.Errorf("%w: %s does not take .%s()", ErrInvalid, q.Action, name)
			}
		}
		return syntaxErrf(pos, "unknown modifier %q", name)
	}
	switch name {
	case "dryRun":
		dry, ok := boolArg(args)
		if !ok {
			return syntaxErrf(pos, `dryRun takes "true" or "false"`)
		}
		q.DryRun = dry
		return nil
	case "keys":
		if len(args) == 0 {
			return syntaxErrf(pos, "keys takes one or more property keys")
		}
		for _, a := range args {
			if a.kind != vString || a.text == "" {
				return syntaxErrf(a.pos, "keys takes property keys")
			}
			if err := model.CheckPropertyKeyLength(a.text); err != nil {
				return fmt.Errorf("%w: keys: %w", ErrInvalid, err)
			}
			if !slices.Contains(q.Keys, a.text) {
				q.Keys = append(q.Keys, a.text)
			}
		}
		return nil
	case "newValue":
		if len(args) != 1 || args[0].kind != vString {
			return syntaxErrf(pos, "newValue takes one string")
		}
		q.NewValue = args[0].text
		return nil
	case "include":
		for _, a := range args {
			if a.kind != vString {
				return syntaxErrf(a.pos, "include takes field names")
			}
			ri, related, err := relatedInclude(a.text, q.Domain.rel())
			switch {
			case err != nil:
				return err
			case related:
				q.addRelated(ri)
				if ri.rel.isRelease() && q.releaseInclude == "" {
					q.releaseInclude = a.text
				}
			case !includable(a.text, q.Domain):
				return fmt.Errorf("%w: include of %q", ErrUnsupported, a.text)
			}
			q.Include = append(q.Include, a.text)
		}
		return nil
	case "sort":
		s, err := sortOf(args, pos, q.Domain)
		q.Sort = s
		return err
	case "offset", "limit":
		if len(args) != 1 || args[0].kind != vNumber {
			return syntaxErrf(pos, "%s takes one number", name)
		}
		n, err := strconv.Atoi(args[0].text)
		if err != nil || n < 0 {
			return syntaxErrf(args[0].pos, "%s must be a non-negative integer", name)
		}
		if name == "offset" {
			q.Offset, q.HasOffset = n, true
		} else {
			q.Limit, q.HasLimit = n, true
		}
		return nil
	case "transitive":
		if len(args) != 0 {
			return syntaxErrf(pos, "transitive takes no arguments")
		}
		q.Transitive = true
		return nil
	default: // distinct, the only name the check above leaves
		if len(args) != 1 || args[0].kind != vBool {
			return syntaxErrf(pos, "distinct takes true or false")
		}
		q.Distinct = args[0].b
		return nil
	}
}

// boolArg reads dryRun's argument: "true" or "false" as JFrog documents it,
// in any case, or a JSON boolean. Anything else is refused rather than read
// as false, which would turn a typo into a real run.
func boolArg(args []value) (b, ok bool) {
	if len(args) != 1 {
		return false, false
	}
	switch a := args[0]; {
	case a.kind == vBool:
		return a.b, true
	case a.kind == vString && strings.EqualFold(a.text, "true"):
		return true, true
	case a.kind == vString && strings.EqualFold(a.text, "false"):
		return false, true
	}
	return false, false
}

// includable reports whether name may appear in an include of d. For items
// that is an item field, "*", virtual_repos, the property secondary domain
// ("property", "property.*", "property.key", "property.value", "@", "@*" or
// "@<key>"), or the stat domain ("stat", "stat.*" or "stat.<field>"). For
// the other domains it is a field of the domain or "*". Related
// domains, and a run's own properties, are relatedInclude's.
func includable(name string, d Domain) bool {
	if d != DomainItems {
		_, ok := d.rel().fieldKind(name)
		return ok || name == "*"
	}
	if _, ok := fieldKinds[Field(name)]; ok {
		return true
	}
	switch name {
	case "*", FieldVirtualRepos, "property", "property.*", "property.key", "property.value",
		"stat", "stat.*":
		return true
	}
	if f, ok := strings.CutPrefix(name, "stat."); ok {
		_, known := statKinds[StatField(f)]
		return known
	}
	return strings.HasPrefix(name, "@")
}

func sortOf(args []value, pos int, d Domain) (*Sort, error) {
	if len(args) != 1 || args[0].kind != vObject || len(args[0].members) != 1 {
		return nil, syntaxErrf(pos, `sort takes {"$asc":[...]} or {"$desc":[...]}`)
	}
	m := args[0].members[0]
	if (m.key != "$asc" && m.key != "$desc") || m.val.kind != vArray || len(m.val.items) == 0 {
		return nil, syntaxErrf(m.pos, `sort takes {"$asc":[...]} or {"$desc":[...]}`)
	}
	s := &Sort{Desc: m.key == "$desc"}
	for _, f := range m.val.items {
		if f.kind != vString {
			return nil, syntaxErrf(f.pos, "sort takes field names")
		}
		if _, ok := d.rel().fieldKind(f.text); !ok {
			return nil, fmt.Errorf(
				"%w: sort on %q (only fields of %s sort)", ErrUnsupported, f.text, d,
			)
		}
		s.Fields = append(s.Fields, Field(f.text))
	}
	return s, nil
}

// mentionsType reports whether the criteria name the type field anywhere;
// without it AQL searches files only.
func mentionsType(n Node) bool {
	switch n := n.(type) {
	case And:
		return slices.ContainsFunc(n, mentionsType)
	case Or:
		return slices.ContainsFunc(n, mentionsType)
	case *FieldCriterion:
		return n.Field == FieldType
	}
	return false
}
