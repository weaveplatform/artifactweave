package attest

import (
	"bytes"
	"encoding/json"
	"strings"
)

// statementTypePrefix starts the _type of every in-toto statement version.
const statementTypePrefix = "https://in-toto.io/Statement/"

// ResourceDescriptor is the statement's subject: what the evidence is about.
type ResourceDescriptor struct {
	Name string `json:"name,omitempty"`
	// Digest is {"sha256": …} for a file. For an entity that is not a file
	// it is {"<entity type>": "<id>"}, so no algorithm is required here.
	Digest map[string]string `json:"digest"`
}

// AttachmentRef names a file uploaded beside the evidence.
type AttachmentRef struct {
	Name   string `json:"name"`
	SHA256 string `json:"sha256"`
	Type   string `json:"type,omitempty"`
}

// Statement is a parsed in-toto statement, with the members JFrog's client
// adds to it. It is for reading: a signature covers the payload's bytes,
// which this type cannot reproduce.
type Statement struct {
	Type          string               `json:"_type"` //nolint:tagliatelle // in-toto's member name
	Subject       []ResourceDescriptor `json:"subject"`
	PredicateType string               `json:"predicateType"` //nolint:tagliatelle // in-toto's member name
	Predicate     json.RawMessage      `json:"predicate"`
	CreatedAt     string               `json:"createdAt,omitempty"` //nolint:tagliatelle // JFrog's member name
	CreatedBy     string               `json:"createdBy,omitempty"` //nolint:tagliatelle // JFrog's member name
	Markdown      string               `json:"markdown,omitempty"`
	Stage         string               `json:"stage,omitempty"`
	Attachments   []AttachmentRef      `json:"attachments,omitempty"`
}

var statementShape = &shape{
	known: []string{
		"_type", "subject", "predicateType", "predicate",
		"createdAt", "createdBy", "markdown", "stage", "attachments",
	},
	below: map[string]*shape{
		"subject":     {known: []string{"name", "digest"}},
		"attachments": {known: []string{"name", "sha256", "type"}},
	},
}

// ParseStatement parses an envelope's decoded payload as an in-toto
// statement. A malformed one is refused with an error that matches
// kernel.ErrInvalid and names the fault.
func ParseStatement(payload []byte) (Statement, error) {
	doc, err := members(payload, "statement", statementShape)
	if err != nil {
		return Statement{}, err
	}
	var st Statement
	var ok bool
	if st.Type, ok = text(doc["_type"]); !ok || !strings.HasPrefix(st.Type, statementTypePrefix) {
		return Statement{}, invalidf("the statement's _type does not start with %s", statementTypePrefix)
	}
	if st.Subject, err = parseSubject(doc["subject"]); err != nil {
		return Statement{}, err
	}
	if st.PredicateType, ok = text(doc["predicateType"]); !ok || st.PredicateType == "" || !ascii(st.PredicateType) {
		return Statement{}, invalidf("the statement's predicateType is empty or not ASCII")
	}
	if kind(doc["predicate"]) != '{' {
		return Statement{}, invalidf("the statement's predicate is not a JSON object")
	}
	st.Predicate = bytes.Clone(doc["predicate"])
	for _, m := range []struct {
		name string
		into *string
	}{
		{"createdAt", &st.CreatedAt}, {"createdBy", &st.CreatedBy}, {"markdown", &st.Markdown}, {"stage", &st.Stage},
	} {
		if absent(doc[m.name]) {
			continue
		}
		if *m.into, ok = text(doc[m.name]); !ok {
			return Statement{}, invalidf("the statement's %s is not text", m.name)
		}
	}
	if !absent(doc["attachments"]) {
		if err := json.Unmarshal(doc["attachments"], &st.Attachments); err != nil {
			return Statement{}, invalidf("the statement's attachments are not a list of attachment references")
		}
	}
	return st, nil
}

// parseSubject returns the statement's one subject. Evidence is filed under
// one subject, so a statement about several, or none, has no place.
func parseSubject(raw json.RawMessage) ([]ResourceDescriptor, error) {
	var subject []ResourceDescriptor
	if !absent(raw) {
		if err := json.Unmarshal(raw, &subject); err != nil {
			return nil, invalidf("the statement's subject is not a list of resource descriptors")
		}
	}
	if len(subject) != 1 {
		return nil, invalidf("the statement does not have exactly one subject")
	}
	if len(subject[0].Digest) == 0 {
		return nil, invalidf("the statement's subject has no digest")
	}
	for algorithm, value := range subject[0].Digest {
		// A null value decodes to an empty one, which no stored digest or
		// entity id may be compared with.
		if algorithm == "" || value == "" {
			return nil, invalidf("the statement's subject has an empty digest")
		}
	}
	return subject, nil
}

func ascii(s string) bool {
	for i := range len(s) {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}
