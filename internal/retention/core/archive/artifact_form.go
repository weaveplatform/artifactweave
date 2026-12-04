package archive

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/kernel/antpath"
)

type formCriterion struct {
	values  []string
	all     bool
	exclude bool
}

type formPathCriterion struct {
	formCriterion
	patterns []antpath.Pattern
}

type archiveForm struct {
	terms []aqlExpression
	paths []formPathCriterion
}

// aqlExpression retains grouping until exclusions can be inverted with De
// Morgan's law. The AQL wire grammar does not have a general NOT operator.
type aqlExpression struct {
	operator string
	field    string
	value    any
	children []aqlExpression
}

func condition(field, operator string, value any) aqlExpression {
	return aqlExpression{field: field, operator: operator, value: value}
}

func group(all bool, terms []aqlExpression) aqlExpression {
	op := "$or"
	if all {
		op = "$and"
	}
	return aqlExpression{operator: op, children: terms}
}

func (x aqlExpression) wire() map[string]any {
	if x.field != "" {
		return map[string]any{x.field: map[string]any{x.operator: x.value}}
	}
	children := make([]map[string]any, 0, len(x.children))
	for _, child := range x.children {
		children = append(children, child.wire())
	}
	return map[string]any{x.operator: children}
}

// negate operates only on repository, path, name and property expressions.
func (x aqlExpression) negate() aqlExpression {
	if x.field == "" {
		terms := make([]aqlExpression, 0, len(x.children))
		for _, child := range x.children {
			terms = append(terms, child.negate())
		}
		return group(x.operator == "$or", terms)
	}
	x.operator = map[string]string{"$eq": "$ne", "$ne": "$eq", "$match": "$nmatch"}[x.operator]
	return x
}

func writeFormQuery(terms []aqlExpression) (string, error) {
	doc, err := json.Marshal(group(true, terms).wire())
	if err != nil {
		return "", fmt.Errorf("encode archive selection query: %w", err)
	}
	query := "items.find(" + string(doc) + ")"
	if utf8.RuneCountInString(query) > artifactsapi.MaxAQLQueryLength {
		return "", invalidSelection("archive selection exceeds the AQL query length limit")
	}
	return query, nil
}

// ConvertForm converts the JSON searchCriteriaForm used by legacy policies
// to AQL. Every returned query uses the same criteria as a form preview.
func ConvertForm(raw []byte) (string, error) {
	form, err := parseForm(raw)
	if err != nil {
		return "", err
	}
	for _, path := range form.paths {
		terms := make([]aqlExpression, 0, len(path.values))
		for _, pattern := range path.values {
			term, err := convertAntPath(pattern)
			if err != nil {
				return "", err
			}
			terms = append(terms, term)
		}
		term := group(path.all, terms)
		if path.exclude {
			term = term.negate()
		}
		form.terms = append(form.terms, term)
	}
	return writeFormQuery(form.terms)
}

func (f archiveForm) matchPath(path string) bool {
	if path == kernel.RootPath {
		path = ""
	}
	for _, criterion := range f.paths {
		match := criterion.all
		for _, pattern := range criterion.patterns {
			holds := pattern.Match(path)
			if holds != criterion.all {
				match = holds
				break
			}
		}
		if match == criterion.exclude {
			return false
		}
	}
	return true
}

func parseForm(raw []byte) (archiveForm, error) {
	fields, err := formObject(raw)
	if err != nil {
		return archiveForm{}, err
	}
	form := archiveForm{terms: []aqlExpression{condition("type", "$eq", "file")}}
	for _, key := range sortedFormKeys(fields) {
		raw := fields[key]
		var err error
		switch key {
		case "includedRepositories", "excludedRepositories", "includedPathPatterns",
			"excludedPathPatterns", "includedNamePatterns", "excludedNamePatterns":
			err = form.addValues(key, raw)
		case "includedProperties", "excludedProperties":
			err = form.addProperties(key, raw)
		case "deployedBeforeInDays", "lastDownloadedBeforeInDays":
			err = form.addAge(key, raw)
		default:
			err = invalidSelection(fmt.Sprintf("unknown conversion key %q", key))
		}
		if err != nil {
			return archiveForm{}, err
		}
	}
	return form, nil
}

func validToken(value string) bool {
	return strings.TrimSpace(value) != "" && !strings.ContainsFunc(value, unicode.IsControl)
}

func sortedFormKeys(fields map[string]json.RawMessage) []string {
	keys := make([]string, 0, len(fields))
	for key := range fields {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}

func formObject(raw []byte) (map[string]json.RawMessage, error) {
	if !utf8.Valid(raw) {
		return nil, invalidSelection("invalid UTF-8 in archive form")
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	if token, err := d.Token(); err != nil || token != json.Delim('{') {
		return nil, invalidSelection("expected a JSON object")
	}
	out := map[string]json.RawMessage{}
	for d.More() {
		token, err := d.Token()
		if err != nil {
			return nil, invalidSelection(err.Error())
		}
		key, ok := token.(string)
		if !ok {
			return nil, invalidSelection("expected an object key")
		}
		if _, duplicate := out[key]; duplicate {
			return nil, invalidSelection(fmt.Sprintf("duplicate key %q", key))
		}
		var value json.RawMessage
		if err := d.Decode(&value); err != nil {
			return nil, invalidSelection(err.Error())
		}
		out[key] = value
	}
	if _, err := d.Token(); err != nil {
		return nil, invalidSelection(err.Error())
	}
	if _, err := d.Token(); err != io.EOF {
		return nil, invalidSelection("expected a single JSON object")
	}
	return out, nil
}

func readFormCriterion(raw []byte, field, required string) (bool, json.RawMessage, error) {
	object, err := formObject(raw)
	if err != nil {
		return false, nil, fmt.Errorf("%s: %w", field, err)
	}
	var all bool
	for _, key := range sortedFormKeys(object) {
		switch key {
		case "operator":
			var op string
			if err := json.Unmarshal(object[key], &op); err != nil || (op != "OR" && op != "AND") {
				return false, nil, invalidSelection(fmt.Sprintf("%s operator must be AND or OR", field))
			}
			all = op == "AND"
		case required:
		default:
			return false, nil, invalidSelection(fmt.Sprintf("unknown conversion key %q", field+"."+key))
		}
	}
	if !presentSelection(object[required]) {
		return false, nil, invalidSelection(fmt.Sprintf("%s requires %s", field, required))
	}
	return all, object[required], nil
}

func formStrings(raw []byte) ([]string, error) {
	var in []*string
	if err := json.Unmarshal(raw, &in); err != nil || in == nil {
		return nil, invalidSelection("expected an array of strings")
	}
	out := make([]string, 0, len(in))
	for _, value := range in {
		if value == nil {
			return nil, invalidSelection("expected a string, found null")
		}
		out = append(out, *value)
	}
	return out, nil
}

func (f *archiveForm) addValues(key string, raw []byte) error {
	all, valuesRaw, err := readFormCriterion(raw, key, "values")
	if err != nil {
		return err
	}
	values, err := formStrings(valuesRaw)
	if err != nil {
		return fmt.Errorf("%s: %w", key, err)
	}
	if len(values) == 0 {
		return nil
	}
	exclude := strings.HasPrefix(key, "excluded")
	switch {
	case strings.HasSuffix(key, "PathPatterns"):
		return f.addPaths(formCriterion{values: values, all: all, exclude: exclude})
	case strings.HasSuffix(key, "NamePatterns"):
		return f.addNames(formCriterion{values: values, all: all, exclude: exclude})
	default:
		terms := make([]aqlExpression, 0, len(values))
		for _, value := range values {
			if !validToken(value) || strings.ContainsAny(value, "/*?\\") {
				return invalidSelection(fmt.Sprintf("invalid repository key %q", value))
			}
			terms = append(terms, condition("repo", "$eq", value))
		}
		f.addGroup(all, exclude, terms)
		return nil
	}
}

func (f *archiveForm) addGroup(all, exclude bool, terms []aqlExpression) {
	if len(terms) == 0 {
		return
	}
	term := group(all, terms)
	if exclude {
		term = term.negate()
	}
	f.terms = append(f.terms, term)
}

func (f *archiveForm) addNames(criterion formCriterion) error {
	terms := make([]aqlExpression, 0, len(criterion.values))
	for _, value := range criterion.values {
		if !validToken(value) || strings.ContainsAny(value, "/\\") || value == "." || value == ".." {
			return invalidSelection(fmt.Sprintf("invalid name pattern %q", value))
		}
		op := "$eq"
		if strings.ContainsAny(value, "*?") {
			op = "$match"
		}
		terms = append(terms, condition("name", op, value))
	}
	f.addGroup(criterion.all, criterion.exclude, terms)
	return nil
}

func (f *archiveForm) addPaths(criterion formCriterion) error {
	patterns := make([]antpath.Pattern, 0, len(criterion.values))
	for _, value := range criterion.values {
		if !validToken(value) || strings.Contains(value, "\\") || strings.Contains(value, "//") {
			return invalidSelection(fmt.Sprintf("invalid path pattern %q", value))
		}
		for seg := range strings.SplitSeq(strings.Trim(value, "/"), "/") {
			if seg == "." || seg == ".." {
				return invalidSelection(fmt.Sprintf("invalid path segment in pattern %q", value))
			}
		}
		patterns = append(patterns, antpath.CompilePattern(value))
	}
	f.paths = append(f.paths, formPathCriterion{formCriterion: criterion, patterns: patterns})
	return nil
}

func (f *archiveForm) addProperties(key string, raw []byte) error {
	all, propertiesRaw, err := readFormCriterion(raw, key, "properties")
	if err != nil {
		return err
	}
	properties, err := formObject(propertiesRaw)
	if err != nil {
		return err
	}
	terms := make([]aqlExpression, 0, len(properties))
	for _, name := range sortedFormKeys(properties) {
		if !validToken(name) || name == "*" {
			return invalidSelection(fmt.Sprintf("invalid property key %q", name))
		}
		values, err := formStrings(properties[name])
		if err != nil || len(values) == 0 {
			return invalidSelection(fmt.Sprintf("%s.%s requires at least one property value", key, name))
		}
		choices := make([]aqlExpression, 0, len(values))
		for _, value := range values {
			if strings.ContainsRune(value, 0) {
				return invalidSelection(fmt.Sprintf("invalid property value for %q", name))
			}
			choices = append(choices, condition("@"+name, "$eq", value))
		}
		terms = append(terms, group(false, choices))
	}
	f.addGroup(all, key == "excludedProperties", terms)
	return nil
}

func (f *archiveForm) addAge(key string, raw []byte) error {
	var days *int
	if err := json.Unmarshal(raw, &days); err != nil || days == nil || *days < 0 ||
		int64(*days) > math.MaxInt64/int64(24*time.Hour) {
		return invalidSelection(fmt.Sprintf("invalid age for %s", key))
	}
	span := fmt.Sprintf("%dd", *days)
	if key == "deployedBeforeInDays" {
		f.terms = append(f.terms, condition("created", "$before", span))
		return nil
	}
	f.terms = append(f.terms, group(false, []aqlExpression{
		condition("stat.downloaded", "$before", span), condition("stat.downloaded", "$eq", nil),
	}))
	return nil
}
