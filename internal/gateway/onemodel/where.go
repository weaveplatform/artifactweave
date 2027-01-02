package onemodel

import (
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/graph-gophers/graphql-go"

	evidenceapi "github.com/weaveplatform/artifactweave/internal/evidence/api"
)

// The scalars, each held as text. One that is not valid is refused by the
// resolver, not here: the library reports a scalar's own error without the
// path and extensions that every other refusal carries.
type (
	sha256Text string
	dateText   string
	cursorText string
)

// ImplementsGraphQLType binds the type to the scalar of the schema.
func (sha256Text) ImplementsGraphQLType(name string) bool { return name == "Sha256" }

// UnmarshalGraphQL keeps an argument as its text.
func (s *sha256Text) UnmarshalGraphQL(v any) error {
	*s = sha256Text(fmt.Sprint(v))
	return nil
}

// ImplementsGraphQLType binds the type to the scalar of the schema.
func (dateText) ImplementsGraphQLType(name string) bool { return name == "Date" }

// UnmarshalGraphQL keeps an argument as its text.
func (d *dateText) UnmarshalGraphQL(v any) error {
	*d = dateText(fmt.Sprint(v))
	return nil
}

// ImplementsGraphQLType binds the type to the scalar of the schema.
func (cursorText) ImplementsGraphQLType(name string) bool { return name == "Cursor" }

// UnmarshalGraphQL keeps an argument as its text.
func (c *cursorText) UnmarshalGraphQL(v any) error {
	*c = cursorText(fmt.Sprint(v))
	return nil
}

// An includeRevoked has a default in the schema, for which the library takes
// no pointer, and a client may still write null.
type evidenceWhere struct {
	HasSubjectWith subjectWhere
	IncludeRevoked graphql.NullBool
}

type subjectWhere struct {
	RepositoryKey, ProjectKey, ApplicationKey *string
	Path, Name                                *string
	SHA256                                    *sha256Text
	EntityType, EntityID                      *string
}

type subjectEvidenceWhere struct {
	PredicateCategory, PredicateType, PredicateSlug *string
	Verified                                        *bool
	CreatedBy, ProviderID, StageName                *string
	CreatedAfter, CreatedBefore                     *dateText
	IncludeRevoked                                  graphql.NullBool
}

type evidenceOrder struct{ Field, Direction string }

// arguments reads a query's text arguments and keeps the first refusal.
type arguments struct{ err error }

// text is an optional argument, "" when absent. PostgreSQL takes no NUL in
// text and would fail the read as a fault.
func (a *arguments) text(name string, v *string) string {
	if v == nil {
		return ""
	}
	if strings.ContainsRune(*v, 0) && a.err == nil {
		a.err = invalid("%s holds a NUL character", name)
	}
	return *v
}

var sha256Hex = regexp.MustCompile(`^[0-9a-f]{64}$`)

func (a *arguments) digest(name string, v *sha256Text) string {
	if v == nil {
		return ""
	}
	if !sha256Hex.MatchString(string(*v)) && a.err == nil {
		a.err = invalid("%s must be 64 lower-case hexadecimal characters", name)
	}
	return string(*v)
}

// dateLayouts are the forms of ISO 8601 a Date argument may take. Parse
// accepts a fraction of a second after either's seconds.
var dateLayouts = []string{time.RFC3339, "2006-01-02T15:04:05Z0700"}

func (a *arguments) date(name string, v *dateText) time.Time {
	if v == nil {
		return time.Time{}
	}
	for _, layout := range dateLayouts {
		if t, err := time.Parse(layout, string(*v)); err == nil {
			return t.UTC()
		}
	}
	if a.err == nil {
		a.err = invalid("%s must be an ISO 8601 date and time with a time zone", name)
	}
	return time.Time{}
}

// folder is a subject's folder as the Reader compares it: "" for the
// repository's root, which "." names too, as in the REST search.
func folder(path string) string {
	if path = strings.Trim(path, "/"); path == "." {
		return ""
	}
	return path
}

// query is the evidence searchEvidence selects, or the refusal of a scope
// its kind of subject does not take.
func (w *evidenceWhere) query() (evidenceapi.Query, error) {
	if w == nil {
		w = &evidenceWhere{}
	}
	var (
		a = &arguments{}
		s = w.HasSubjectWith
		q = evidenceapi.Query{
			Repository:     a.text("repositoryKey", s.RepositoryKey),
			Project:        a.text("projectKey", s.ProjectKey),
			Application:    a.text("applicationKey", s.ApplicationKey),
			Name:           a.text("name", s.Name),
			SHA256:         a.digest("sha256", s.SHA256),
			EntityType:     a.text("entityType", s.EntityType),
			EntityID:       a.text("entityId", s.EntityID),
			IncludeRevoked: isTrue(w.IncludeRevoked.Value),
		}
	)
	if s.Path != nil {
		in := folder(a.text("path", s.Path))
		q.Folder = &in
	}
	if a.err != nil {
		return q, a.err
	}
	return q, scope(q, s.EntityID != nil)
}

// scope refuses a query whose subject type does not take the scope given.
// Without a type the subject is a file, as jf asks for one. named is whether
// an entityId was given, which may be empty.
func scope(q evidenceapi.Query, named bool) error {
	var (
		inRepository = q.Repository != ""
		elsewhere    = q.Project != "" || q.Application != ""
	)
	switch q.EntityType {
	case "", "artifact", "package-version":
		if !inRepository {
			subject := "an artifact"
			if q.EntityType == "package-version" {
				subject = "a package-version"
			}
			return invalid("repositoryKey must be provided for %s subject", subject)
		}
		if elsewhere {
			return invalid("projectKey and applicationKey do not apply to a subject in a repository")
		}
		if q.EntityType == "" && q.EntityID != "" {
			return invalid("entityId needs an entityType")
		}
	case "build-version":
		if inRepository || q.Application != "" {
			return invalid("a build-version subject takes projectKey only")
		}
	case "application-version":
		return invalid("application-version subjects are not supported before phase P25")
	case "release-bundle-version":
		// The texts are captured on JFrog 7.184.0.
		name, version, two := strings.Cut(q.EntityID, "/")
		switch {
		case inRepository || q.Application != "":
			return invalid(`use project= (or omit for default); repo and application are not allowed for entity type "release-bundle-version"`)
		case !named:
			return nil
		case q.EntityID == "":
			return invalid("entity id must not be empty")
		case !two || name == "" || version == "" || strings.Contains(version, "/"):
			return invalid("release-bundle-version entity id must be {name}/{version}")
		}
	default:
		if inRepository && elsewhere || q.Project != "" && q.Application != "" {
			return invalid("a %s subject takes one of repositoryKey, projectKey and applicationKey", q.EntityType)
		}
	}
	return nil
}

// narrow adds the filters of a subject's evidenceConnection to q.
func (w *subjectEvidenceWhere) narrow(q *evidenceapi.Query) error {
	if w == nil {
		return nil
	}
	a := &arguments{}
	if category := a.text("predicateCategory", w.PredicateCategory); category != "" {
		q.PredicateCategories = []string{category}
	}
	q.PredicateType = a.text("predicateType", w.PredicateType)
	q.PredicateSlug = a.text("predicateSlug", w.PredicateSlug)
	q.CreatedBy = a.text("createdBy", w.CreatedBy)
	q.ProviderID = a.text("providerId", w.ProviderID)
	q.Stage = a.text("stageName", w.StageName)
	q.Verified = w.Verified
	q.IncludeRevoked = isTrue(w.IncludeRevoked.Value)
	q.CreatedAfter = a.date("createdAfter", w.CreatedAfter)
	q.CreatedBefore = a.date("createdBefore", w.CreatedBefore)
	// A Date is answered to the millisecond and stored to the microsecond.
	// Without the rest of its millisecond, the bound a client copies from
	// createdAt would leave out the very record it came from.
	if t := q.CreatedBefore; !t.IsZero() && t.Equal(t.Truncate(time.Millisecond)) {
		q.CreatedBefore = t.Add(time.Millisecond - time.Microsecond)
	}
	return a.err
}

// orderFields are the schema's EvidenceOrderField values.
var orderFields = map[string]evidenceapi.OrderField{
	"CREATED_AT":         evidenceapi.OrderCreatedAt,
	"NAME":               evidenceapi.OrderName,
	"PREDICATE_CATEGORY": evidenceapi.OrderPredicateCategory,
	"PREDICATE_TYPE":     evidenceapi.OrderPredicateType,
	"VERIFIED":           evidenceapi.OrderVerified,
}

// order is the list's order, the Reader's own when none is asked for. The
// schema has checked both values.
func (o *evidenceOrder) order() evidenceapi.Order {
	if o == nil {
		return evidenceapi.Order{}
	}
	return evidenceapi.Order{Field: orderFields[o.Field], Ascending: o.Direction == "ASC"}
}

func isTrue(v *bool) bool { return v != nil && *v }
