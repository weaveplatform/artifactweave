package verify

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
)

// ErrSignerRule reports a trusted signer rule that cannot be applied. Its
// text names the rule, or the rule's position when it has no name, for the
// administrator who wrote it.
var ErrSignerRule = errors.New("invalid trusted signer rule")

// SignerRule is one trusted signer rule as the administrator wrote it: an
// OIDC issuer, and the certificate subject either whole or as an
// expression.
type SignerRule struct {
	// Name is what a verdict records when the rule matches. It is unique
	// among the rules.
	Name string
	// Issuer is the OIDC issuer of the signer's certificate, compared
	// exactly.
	Issuer string
	// Subject is the certificate's subject alternative name, compared
	// exactly. Exactly one of Subject and SubjectRegexp is set.
	Subject string
	// SubjectRegexp is an RE2 expression that must match the whole subject.
	SubjectRegexp string
}

// signer is a rule ready to apply; pattern is nil for an exact subject.
type signer struct {
	name, issuer, subject string
	pattern               *regexp.Regexp
}

// Signers are the trusted signer rules, in the administrator's order. The
// zero value holds no rule and trusts no signer. It is safe for concurrent
// use.
type Signers struct {
	rules []signer
}

// label names a rule in an error: by its name, or by its position, from 1,
// when it has none.
func label(position int, name string) string {
	if name == "" {
		return "rule " + strconv.Itoa(position)
	}
	return "rule " + strconv.Quote(name)
}

// NewSigners checks the rules and prepares them. Every fault is reported,
// each as an error that matches ErrSignerRule: a missing or repeated name,
// a missing issuer, both or neither of Subject and SubjectRegexp, and an
// expression that does not compile.
func NewSigners(rules []SignerRule) (Signers, error) {
	var (
		out  Signers
		errs []error
		seen = map[string]bool{}
	)
	fault := func(i int, format string, a ...any) {
		errs = append(errs, fmt.Errorf("%w: %s %s", ErrSignerRule, label(i+1, rules[i].Name), fmt.Sprintf(format, a...)))
	}
	for i, r := range rules {
		switch {
		case r.Name == "":
			fault(i, "has no name")
		case seen[r.Name]:
			fault(i, "repeats the name of an earlier rule")
		}
		seen[r.Name] = true
		if r.Issuer == "" {
			fault(i, "has no issuer")
		}
		s := signer{name: r.Name, issuer: r.Issuer, subject: r.Subject}
		switch {
		case r.Subject != "" && r.SubjectRegexp != "":
			fault(i, "sets both subject and subject_regexp")
		case r.Subject == "" && r.SubjectRegexp == "":
			fault(i, "sets neither subject nor subject_regexp")
		case r.SubjectRegexp != "":
			var err error
			if s.pattern, err = whole(r.SubjectRegexp); err != nil {
				fault(i, "has a subject_regexp that is no RE2 expression: %v", err)
			}
		}
		out.rules = append(out.rules, s)
	}
	if len(errs) > 0 {
		return Signers{}, errors.Join(errs...)
	}
	return out, nil
}

// whole compiles expr so that it matches only a whole subject. The anchors
// are added here and never left to the administrator: an expression that
// matched anywhere would accept the trusted subject as the query of a URL
// at another host.
//
// expr is compiled alone first: "a)|(b" is no expression, but inside the
// group it would close the group early and compile, anchored at one end
// only.
func whole(expr string) (*regexp.Regexp, error) {
	if _, err := regexp.Compile(expr); err != nil {
		return nil, err //nolint:wrapcheck // the caller names the rule
	}
	return regexp.Compile(`^(?:` + expr + `)$`) //nolint:wrapcheck // the caller names the rule
}

// Match returns the name of the first rule, in the administrator's order,
// that trusts the signer with that issuer and subject. An empty issuer or
// subject matches no rule: a certificate without one names nobody.
func (s Signers) Match(issuer, subject string) (string, bool) {
	if issuer == "" || subject == "" {
		return "", false
	}
	for _, r := range s.rules {
		if r.issuer != issuer {
			continue
		}
		if r.pattern == nil && r.subject == subject || r.pattern != nil && r.pattern.MatchString(subject) {
			return r.name, true
		}
	}
	return "", false
}
