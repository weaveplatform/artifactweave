package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"

	"gopkg.in/yaml.v3"

	"github.com/weaveplatform/artifactweave/internal/evidence/core/verify"
)

// trustedSignersKey names the list in every error about one of its rules.
const trustedSignersKey = "evidence.trusted_signers"

// Evidence holds the trust configuration of evidence signatures (P23 owner
// decision 69). It is application configuration and not a stored setting, so
// that changing whom the server trusts takes a restart by an operator of the
// host, not a REST call.
type Evidence struct {
	// TrustedRootFile is the path of a file of Sigstore trusted roots: one
	// JSON document, or several one after another, each on its own line.
	// Empty configures no root, and then no certificate-signed bundle
	// verifies. The file is read once, at start; this package does not open
	// it, so config validate accepts a path that does not exist yet.
	TrustedRootFile string `yaml:"trusted_root_file"`
	// TrustedSigners are the certificate identities whose bundles count as
	// verified once the roots of TrustedRootFile vouch for the certificate.
	// Empty trusts no signer: every such bundle is stored unverified. A
	// source that sets the list replaces all of it; rules are never merged
	// across the file, the environment and the flag.
	TrustedSigners TrustedSigners `yaml:"trusted_signers"`
}

// TrustedSigner is one rule of evidence.trusted_signers.
type TrustedSigner struct {
	// Name is what a verdict records when the rule matches; it is unique in
	// the list.
	Name string `yaml:"name" json:"name"`
	// Issuer is the OIDC issuer in the signer's certificate, compared
	// exactly.
	Issuer string `yaml:"issuer" json:"issuer"`
	// Subject is the certificate's subject alternative name, compared
	// exactly. Exactly one of Subject and SubjectRegexp is set.
	Subject string `yaml:"subject,omitempty" json:"subject,omitempty"`
	// SubjectRegexp is an RE2 expression that must match the whole subject;
	// the server anchors it.
	SubjectRegexp string `yaml:"subject_regexp,omitempty" json:"subject_regexp,omitempty"`
}

// TrustedSigners is the list of rules. It decodes itself so that the file,
// the environment and the flag refuse the same things with the same words:
// an unknown or repeated member, and a member that is not text.
type TrustedSigners []TrustedSigner

// member is one member of a rule as its source gave it, before it is known
// to be one a rule has.
type member struct {
	name, value string
	// text is false for a value that is not a string.
	text bool
}

// ruleLabel names a rule in an error by its position in the list, from 1,
// and by its name when the members give one.
func ruleLabel(position int, members []member) string {
	for _, m := range members {
		if m.name == "name" && m.text && m.value != "" {
			return "rule " + strconv.Quote(m.value)
		}
	}
	return "rule " + strconv.Itoa(position)
}

// signerOf builds the rule at position from its members.
func signerOf(position int, members []member) (TrustedSigner, error) {
	var (
		out  TrustedSigner
		seen = map[string]bool{}
	)
	fields := map[string]*string{
		"name": &out.Name, "issuer": &out.Issuer, "subject": &out.Subject, "subject_regexp": &out.SubjectRegexp,
	}
	for _, m := range members {
		dst, known := fields[m.name]
		switch {
		case !known:
			return TrustedSigner{}, fmt.Errorf("%w: %s: %s has the unknown member %q",
				ErrUnknownKey, trustedSignersKey, ruleLabel(position, members), m.name)
		case seen[m.name]:
			return TrustedSigner{}, fmt.Errorf("%w: %s: %s repeats the member %q",
				ErrInvalidValue, trustedSignersKey, ruleLabel(position, members), m.name)
		case !m.text:
			return TrustedSigner{}, fmt.Errorf("%w: %s: %s has a %s that is not text",
				ErrInvalidValue, trustedSignersKey, ruleLabel(position, members), m.name)
		}
		seen[m.name] = true
		*dst = m.value
	}
	return out, nil
}

// UnmarshalYAML reads the list from the configuration file. The file's
// decoder refuses unknown keys, but it does not pass that on to a type that
// decodes itself, so the members are checked here.
func (s *TrustedSigners) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind != yaml.SequenceNode {
		return fmt.Errorf("%w: %s is not a list of rules", ErrInvalidValue, trustedSignersKey)
	}
	// Nil for an empty list, as the default is: one value for "no rules".
	var out TrustedSigners
	for i, item := range node.Content {
		if item.Kind != yaml.MappingNode {
			return fmt.Errorf("%w: %s: rule %d is not a mapping", ErrInvalidValue, trustedSignersKey, i+1)
		}
		// A mapping node holds its keys and values in turn.
		members := make([]member, 0, len(item.Content)/2)
		for k := 0; k+1 < len(item.Content); k += 2 {
			key, value := item.Content[k], item.Content[k+1]
			members = append(members, member{
				name: key.Value, value: value.Value,
				text: value.Kind == yaml.ScalarNode && value.ShortTag() == "!!str",
			})
		}
		rule, err := signerOf(i+1, members)
		if err != nil {
			return err
		}
		out = append(out, rule)
	}
	*s = out
	return nil
}

// setJSON reads the list from the environment variable or the flag, which
// take it as a JSON array of objects with the file's member names.
func (s *TrustedSigners) setJSON(value string) error {
	notArray := fmt.Errorf("%w: %s is not a JSON array of rules", ErrInvalidValue, trustedSignersKey)
	dec := json.NewDecoder(bytes.NewReader([]byte(value)))
	var items []json.RawMessage
	if err := dec.Decode(&items); err != nil || items == nil {
		// null decodes without an error and is no array.
		return notArray
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return notArray
	}
	var out TrustedSigners
	for i, item := range items {
		members, ok := jsonMembers(item)
		if !ok {
			return fmt.Errorf("%w: %s: rule %d is not an object", ErrInvalidValue, trustedSignersKey, i+1)
		}
		rule, err := signerOf(i+1, members)
		if err != nil {
			return err
		}
		out = append(out, rule)
	}
	*s = out
	return nil
}

// jsonMembers reads the members of one JSON object in their order, repeats
// included: decoding into a map would keep the last of two and hide the
// other. item is valid JSON, which the array's decoding established, so the
// tokens of an object cannot fail.
func jsonMembers(item json.RawMessage) ([]member, bool) {
	dec := json.NewDecoder(bytes.NewReader(item))
	if tok, _ := dec.Token(); tok != json.Delim('{') {
		return nil, false
	}
	var out []member
	for dec.More() {
		key, _ := dec.Token()
		var value any
		_ = dec.Decode(&value)
		m := member{}
		m.name, _ = key.(string)
		m.value, m.text = value.(string)
		out = append(out, m)
	}
	return out, true
}

// rules are the signer rules as the evidence module's judge takes them.
func (s TrustedSigners) rules() []verify.SignerRule {
	out := make([]verify.SignerRule, 0, len(s))
	for _, r := range s {
		out = append(out, verify.SignerRule{Name: r.Name, Issuer: r.Issuer, Subject: r.Subject, SubjectRegexp: r.SubjectRegexp})
	}
	return out
}

// SignerRules checks the rules and returns them ready to apply. Validate
// has refused every list this returns an error for; the error is kept for a
// Config that was built without Load.
func (e Evidence) SignerRules() (verify.Signers, error) {
	signers, err := verify.NewSigners(e.TrustedSigners.rules())
	if err != nil {
		return verify.Signers{}, fmt.Errorf("%w: %s: %w", ErrInvalidValue, trustedSignersKey, err)
	}
	return signers, nil
}

// validate applies the evidence module's own check of the rules, so a rule
// the judge could not apply stops the start, and refuses rules without the
// roots they depend on: a signer is only ever known through a certificate
// the roots verified, so such rules could match nothing and every bundle
// would be stored unverified with the operator none the wiser.
func (e Evidence) validate() []error {
	var errs []error
	if _, err := e.SignerRules(); err != nil {
		errs = append(errs, err)
	}
	if len(e.TrustedSigners) > 0 && e.TrustedRootFile == "" {
		errs = append(errs, fmt.Errorf("%w: %s needs evidence.trusted_root_file, whose roots verify a signer's certificate",
			ErrMissingValue, trustedSignersKey))
	}
	return errs
}

func setEvidence(e *Evidence, sub, key, value string) error {
	switch sub {
	case "trusted_root_file":
		e.TrustedRootFile = value
		return nil
	case "trusted_signers":
		return e.TrustedSigners.setJSON(value)
	}
	return fmt.Errorf("%w: %q", ErrUnknownKey, key)
}
