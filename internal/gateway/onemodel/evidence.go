package onemodel

import (
	"context"
	"encoding/json"
	"errors"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/graph-gophers/graphql-go"

	evidenceapi "github.com/weaveplatform/artifactweave/internal/evidence/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// maxFirst is the documented default and greatest page. It is also the
// most documents the Reader opens at once, so a page's predicates are one
// read.
const maxFirst = evidenceapi.MaxDocuments

// dateFormat is how a Date is answered: ISO 8601 with milliseconds.
const dateFormat = "2006-01-02T15:04:05.000Z07:00"

// root resolves Query.
type root struct {
	evidence *evidenceQueries
	bundles  *bundleQueries
}

// Evidence resolves Query.evidence.
func (r *root) Evidence() *evidenceQueries { return r.evidence }

// ReleaseBundleVersion resolves Query.releaseBundleVersion.
func (r *root) ReleaseBundleVersion() *bundleQueries { return r.bundles }

// evidenceQueries resolves EvidenceQueries.
type evidenceQueries struct {
	reader evidenceapi.Reader
	keys   PublicKeys
}

// GetEvidenceByID resolves getEvidenceById: null for a record that does
// not exist and for one the caller may not read, alike.
func (q *evidenceQueries) GetEvidenceByID(ctx context.Context, args struct {
	ID             string
	IncludeRevoked graphql.NullBool
},
) (*evidence, error) {
	a := &arguments{}
	id := a.text("id", &args.ID)
	if a.err != nil {
		return nil, a.err
	}
	if err := spend(ctx); err != nil {
		return nil, err
	}
	found, err := q.reader.ByID(ctx, id, isTrue(args.IncludeRevoked.Value))
	if errors.Is(err, kernel.ErrNotFound) {
		return nil, nil //nolint:nilnil // the field's null
	}
	if err != nil {
		return nil, refused(err)
	}
	return q.page([]evidenceapi.Evidence{found})[0], nil
}

// GetEvidence resolves getEvidence: the evidence file called name about
// the subject at path, or null as GetEvidenceByID.
func (q *evidenceQueries) GetEvidence(ctx context.Context, args struct {
	RepositoryKey, Path, Name string
	SHA256                    *sha256Text
	IncludeRevoked            graphql.NullBool
},
) (*evidence, error) {
	a := &arguments{}
	query := evidenceapi.Query{
		Repository:     a.text("repositoryKey", &args.RepositoryKey),
		Path:           strings.Trim(a.text("path", &args.Path), "/"),
		DocumentName:   a.text("name", &args.Name),
		DocumentSHA256: a.digest("sha256", args.SHA256),
		IncludeRevoked: isTrue(args.IncludeRevoked.Value),
	}
	if a.err != nil {
		return nil, a.err
	}
	// An empty field of a Query matches any value, and here it names
	// nothing.
	if query.Repository == "" || query.Path == "" || query.DocumentName == "" {
		return nil, nil //nolint:nilnil // the field's null
	}
	if err := spend(ctx); err != nil {
		return nil, err
	}
	found, _, err := q.reader.Search(ctx, query, kernel.Page{Limit: 1})
	if err != nil {
		return nil, refused(err)
	}
	if len(found) == 0 {
		return nil, nil //nolint:nilnil // the field's null
	}
	return q.page([]evidenceapi.Evidence{found[0].Evidence})[0], nil
}

// SearchEvidence resolves searchEvidence.
func (q *evidenceQueries) SearchEvidence(ctx context.Context, args struct {
	Where *evidenceWhere
	First *int32
	After *cursorText
},
) (*connection, error) {
	query, err := args.Where.query()
	if err != nil {
		return nil, err
	}
	return q.search(ctx, query, args.First, args.After)
}

// pageSize is how many entries a page has: what first asks for, and maxFirst
// when it asks for none, for less than one or for more than that.
func pageSize(first *int32) int {
	if first != nil && *first >= 1 && *first <= maxFirst {
		return int(*first)
	}
	return maxFirst
}

// search reads one page.
func (q *evidenceQueries) search(
	ctx context.Context, query evidenceapi.Query, first *int32, after *cursorText,
) (*connection, error) {
	p := kernel.Page{Limit: pageSize(first)}
	if after != nil {
		p.After = string(*after)
	}
	if err := spend(ctx); err != nil {
		return nil, err
	}
	found, next, err := q.reader.Search(ctx, query, p)
	if err != nil {
		return nil, refused(err)
	}
	records := make([]evidenceapi.Evidence, 0, len(found))
	for _, m := range found {
		records = append(records, m.Evidence)
	}
	edges := make([]*edge, 0, len(found))
	for i, node := range q.page(records) {
		cursor := cursorText(found[i].Cursor)
		edges = append(edges, &edge{Node: node, Cursor: &cursor})
	}
	c := &connection{reader: q.reader, query: query, Edges: &edges}
	c.PageInfo = &pageInfo{HasNextPage: next != "", HasPreviousPage: p.After != ""}
	if len(edges) > 0 {
		c.PageInfo.StartCursor = edges[0].Cursor
		c.PageInfo.EndCursor = edges[len(edges)-1].Cursor
	}
	return c, nil
}

// connection resolves EvidenceConnection.
type connection struct {
	reader evidenceapi.Reader
	query  evidenceapi.Query
	// total is set when every record is in hand already, and there is no
	// query to count them by.
	total    *int32
	Edges    *[]*edge
	PageInfo *pageInfo
}

// TotalCount counts every record the caller may read, which costs a read
// of them all; it runs only when the query selects the field.
func (c *connection) TotalCount(ctx context.Context) (int32, error) {
	if c.total != nil {
		return *c.total, nil
	}
	if err := spend(ctx); err != nil {
		return 0, err
	}
	n, err := c.reader.Count(ctx, c.query)
	if err != nil {
		return 0, refused(err)
	}
	return int32(n), nil //nolint:gosec // no instance holds two thousand million records
}

type edge struct {
	Node   *evidence
	Cursor *cursorText
}

type pageInfo struct {
	HasNextPage, HasPreviousPage bool
	StartCursor, EndCursor       *cursorText
}

// page is the records read together, whose predicates and public keys are
// read together too, when the query first selects one.
type page struct {
	queries *evidenceQueries
	records []evidenceapi.Evidence
	// metered takes the read of the documents from the request's budget. A
	// search that made the page paid for its one read of them; one batch
	// read makes as many pages as its records fill.
	metered bool

	predicatesOnce sync.Once
	predicates     map[string]evidenceapi.Document
	predicatesErr  error

	keysOnce sync.Once
	keys     map[string]publicKey
	keysErr  error
}

type publicKey struct{ text, fingerprint string }

// document is the signed file's content of the record id names, false when
// it is gone.
func (p *page) document(ctx context.Context, id string) (evidenceapi.Document, bool, error) {
	p.predicatesOnce.Do(func() {
		if p.metered {
			if p.predicatesErr = spend(ctx); p.predicatesErr != nil {
				return
			}
		}
		ids := make([]string, 0, len(p.records))
		for _, r := range p.records {
			ids = append(ids, r.ID)
		}
		p.predicates, p.predicatesErr = p.queries.reader.Documents(ctx, ids)
	})
	doc, ok := p.predicates[id]
	return doc, ok, p.predicatesErr
}

// key is the trusted key stored under alias, false when there is none. It
// looks each of the page's aliases up once.
func (p *page) key(ctx context.Context, alias string) (publicKey, bool, error) {
	p.keysOnce.Do(func() {
		p.keys = map[string]publicKey{}
		if p.queries.keys == nil {
			return
		}
		asked := map[string]bool{"": true}
		for _, r := range p.records {
			alias := r.Verdict.KeyAlias
			if asked[alias] {
				continue
			}
			asked[alias] = true
			found, _, err := p.queries.keys.ByAlias(ctx, alias)
			switch {
			case errors.Is(err, kernel.ErrNotFound):
			case err != nil:
				p.keysErr = err
				return
			default:
				p.keys[alias] = publicKey{text: found.PublicKey, fingerprint: found.Fingerprint}
			}
		}
	})
	k, ok := p.keys[alias]
	return k, ok, p.keysErr
}

// page returns the resolvers of records, in their order.
func (q *evidenceQueries) page(records []evidenceapi.Evidence) []*evidence {
	return q.nodes(&page{queries: q, records: records})
}

func (q *evidenceQueries) nodes(p *page) []*evidence {
	out := make([]*evidence, 0, len(p.records))
	for _, r := range p.records {
		out = append(out, newEvidence(p, r))
	}
	return out
}

// evidence resolves Evidence. A field the record leaves empty is null.
type evidence struct {
	page   *page
	record evidenceapi.Evidence

	EvidenceID        *string
	DownloadPath      *string
	Name              *string
	SHA256            *sha256Text
	RepositoryKey     *string
	Path              *string
	Subject           *subject
	PredicateCategory *string
	PredicateType     *string
	PredicateSlug     *string
	CreatedAt         *dateText
	CreatedBy         *string
	Verified          *bool
	SystemEvidence    *bool
	SigningKey        *signingKey
	ProviderID        *string
	StageName         *string
	Attachments       []*attachment
	Revoked           bool
	Revocation        *revocation
}

type attachment struct {
	Name         string
	SHA256       sha256Text
	Type         *string
	DownloadPath string
}

type revocation struct {
	RevokedAt *dateText
	RevokedBy *string
}

func newEvidence(p *page, r evidenceapi.Evidence) *evidence {
	var (
		verified = r.Verdict.Verified()
		system   = false
		in       = r.Subject.Repository + "/"
	)
	e := &evidence{
		page: p, record: r,
		EvidenceID: optional(r.ID), DownloadPath: optional(in + r.Path),
		Name: optional(r.Name), SHA256: optional(sha256Text(r.SHA256)),
		RepositoryKey: optional(r.Subject.Repository), Path: optional(r.Subject.Path),
		Subject:           newSubject(p.queries, r.Subject),
		PredicateCategory: optional(r.PredicateCategory),
		PredicateType:     optional(r.PredicateType), PredicateSlug: optional(r.PredicateSlug),
		CreatedAt: date(r.CreatedAt), CreatedBy: optional(r.CreatedBy),
		Verified: &verified, SystemEvidence: &system,
		ProviderID: optional(r.ProviderID), StageName: optional(r.Stage),
		Attachments: make([]*attachment, 0, len(r.Attachments)),
	}
	for _, a := range r.Attachments {
		e.Attachments = append(e.Attachments, &attachment{
			Name: a.Name, SHA256: sha256Text(a.SHA256), Type: optional(a.Type), DownloadPath: in + a.Path,
		})
	}
	if r.Verdict.KeyAlias != "" {
		e.SigningKey = &signingKey{page: p, verdict: r.Verdict, Alias: &r.Verdict.KeyAlias}
	}
	if !r.RevokedAt.IsZero() {
		e.Revoked = true
		e.Revocation = &revocation{RevokedAt: date(r.RevokedAt), RevokedBy: optional(r.RevokedBy)}
	}
	return e
}

// Predicate resolves predicate, null when the signed file is gone.
func (e *evidence) Predicate(ctx context.Context) (*rawJSON, error) {
	doc, ok, err := e.page.document(ctx, e.record.ID)
	if err != nil || !ok {
		return nil, refused(err)
	}
	out := rawJSON(doc.Predicate)
	return &out, nil
}

// rawJSON is the JSON scalar: a value as it was signed, so that a number
// no float64 holds comes back unchanged. No argument takes one.
type rawJSON json.RawMessage

// ImplementsGraphQLType binds the type to the scalar of the schema.
func (rawJSON) ImplementsGraphQLType(name string) bool { return name == "JSON" }

// UnmarshalGraphQL satisfies the library, which asks it of every scalar.
func (*rawJSON) UnmarshalGraphQL(any) error { return errors.ErrUnsupported }

// MarshalJSON returns the value.
func (j rawJSON) MarshalJSON() ([]byte, error) { return j, nil }

// signingKey resolves EvidenceSigningKey.
type signingKey struct {
	page    *page
	verdict evidenceapi.Verdict
	Alias   *string
}

// PublicKey resolves publicKey: the trusted key now stored under the alias.
// It is null when that is not the key which verified the evidence: jf then
// falls back to the recorded verdict, where the wrong key would fail it.
func (k *signingKey) PublicKey(ctx context.Context) (*string, error) {
	found, ok, err := k.page.key(ctx, k.verdict.KeyAlias)
	if err != nil || !ok {
		return nil, refused(err)
	}
	if k.verdict.KeyFingerprint != "" && k.verdict.KeyFingerprint != found.fingerprint {
		return nil, nil //nolint:nilnil // the field's null
	}
	return optional(found.text), nil
}

// subject resolves EvidenceSubject.
type subject struct {
	queries *evidenceQueries
	record  evidenceapi.Subject

	FullPath       string
	RepositoryKey  *string
	ProjectKey     *string
	ApplicationKey *string
	Path           *string
	Name           *string
	SHA256         *sha256Text
	EntityType     *string
	EntityID       *string
}

func newSubject(q *evidenceQueries, s evidenceapi.Subject) *subject {
	in, name := path.Split(s.Path)
	in = strings.TrimSuffix(in, "/")
	return &subject{
		queries: q, record: s,
		FullPath: s.Repository + "/" + s.Path, RepositoryKey: optional(s.Repository),
		ProjectKey: optional(s.Project), ApplicationKey: optional(s.Application),
		// Empty at the repository's root, which is a folder and not an
		// absent value.
		Path: &in, Name: optional(name), SHA256: optional(sha256Text(s.SHA256)),
		EntityType: optional(s.EntityType), EntityID: optional(s.EntityID),
	}
}

// EvidenceConnection resolves evidenceConnection: the evidence about this
// subject. It searches once for each record that selects it, so one inside
// another, which would multiply them, is refused before the outer searches.
func (s *subject) EvidenceConnection(ctx context.Context, args struct {
	Where   *subjectEvidenceWhere
	OrderBy *evidenceOrder
	First   *int32
	After   *cursorText
},
) (*connection, error) {
	if err := unnested(ctx); err != nil {
		return nil, err
	}
	q := evidenceapi.Query{
		Repository: s.record.Repository, Path: s.record.Path, SHA256: s.record.SHA256,
		Order: args.OrderBy.order(),
	}
	if err := args.Where.narrow(&q); err != nil {
		return nil, err
	}
	return s.queries.search(ctx, q, args.First, args.After)
}

// unnested refuses an evidenceConnection, which ctx resolves, that has
// another one inside it.
func unnested(ctx context.Context) error {
	if graphql.HasSelectedField(ctx, "edges.node.subject.evidenceConnection") {
		return invalid("evidenceConnection cannot be selected inside another evidenceConnection")
	}
	return nil
}

// optional is v, or null when it is empty.
func optional[T ~string](v T) *T {
	if v == "" {
		return nil
	}
	return &v
}

func date(t time.Time) *dateText {
	if t.IsZero() {
		return nil
	}
	return optional(dateText(t.UTC().Format(dateFormat)))
}
