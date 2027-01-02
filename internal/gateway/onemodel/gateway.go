package onemodel

import (
	"context"
	"crypto"
	_ "embed"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/graph-gophers/graphql-go"
	"github.com/graph-gophers/graphql-go/log"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	evidenceapi "github.com/weaveplatform/artifactweave/internal/evidence/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/middleware"
	releasesapi "github.com/weaveplatform/artifactweave/internal/releases/api"
)

// The limits of one request. A body over its limit is refused with 413; a
// query over one of the others is answered with a GraphQL error before any
// evidence is read. The queries jf sends are under 4 KiB, ten fields deep
// and select fewer than a hundred fields.
const (
	maxBodyBytes  = 1 << 20
	maxQueryBytes = 64 << 10
	// maxDepth admits the standard introspection query, which follows
	// ofType nine levels down and is fifteen fields deep with
	// __schema, types, fields, args and type.
	maxDepth = 15
	// maxSelections counts the fields of a query with its fragments
	// expanded. The standard introspection query has about two hundred.
	maxSelections = 500
)

//go:embed schema.graphql
var schemaText string

// PublicKeys is the part of accessapi.TrustedKeys the gateway reads.
type PublicKeys interface {
	ByAlias(ctx context.Context, alias string) (accessapi.TrustedKey, crypto.PublicKey, error)
}

// Gateway answers the OneModel GraphQL operation.
type Gateway struct {
	reader evidenceapi.Reader
	schema *graphql.Schema
}

// New returns the gateway over evidence, keys and versions. A nil evidence
// is a server without the evidence module, whose operation answers 501;
// without keys no signing key's public key is known, and without versions
// every release bundle version is refused.
//
// The schema is parsed here, once, and shared by every request. It panics
// when the embedded schema and the resolvers do not match, which no input
// causes.
func New(evidence evidenceapi.Reader, keys PublicKeys, versions releasesapi.VersionReader) Gateway {
	queries := &evidenceQueries{reader: evidence, keys: keys}
	return Gateway{
		reader: evidence,
		schema: graphql.MustParseSchema(
			schemaText, &root{evidence: queries, bundles: &bundleQueries{versions: versions, evidence: queries}},
			graphql.UseStringDescriptions(),
			graphql.UseFieldResolvers(),
			graphql.MaxQueryLength(maxQueryBytes),
			graphql.MaxDepth(maxDepth),
			graphql.MaxSelections(maxSelections),
			graphql.PanicHandler(panicHandler{}),
			// The panic reaches the access log through the error
			// panicHandler makes. The library's own logger would print
			// the request's context.
			graphql.Logger(log.LoggerFunc(func(context.Context, any) {})),
		),
	}
}

// request is the body of a GraphQL request. A pointer tells an absent or
// null query from an empty one.
type request struct {
	Query         *string        `json:"query"`
	OperationName string         `json:"operationName"` //nolint:tagliatelle // GraphQL's own name
	Variables     map[string]any `json:"variables"`
	Extensions    map[string]any `json:"extensions"`
}

// QuerySupergraph answers POST /onemodel/api/v1/graphql: 200 for every
// query it executes or refuses as GraphQL, whose errors the body lists.
func (g Gateway) QuerySupergraph(w http.ResponseWriter, r *http.Request) {
	if g.reader == nil {
		httpkit.WriteErr(w, r, apierror.ErrNotImplemented)
		return
	}
	// The operation needs "any authenticated principal", so the anonymous
	// user is refused also where anonymous access is on.
	if _, err := kernel.RequireAuthenticated(r.Context()); err != nil {
		httpkit.WriteErr(w, r, err)
		return
	}
	req, err := decode(w, r)
	if err != nil {
		httpkit.WriteErr(w, r, err)
		return
	}
	resp := g.schema.Exec(withBudget(r.Context()), *req.Query, req.OperationName, req.Variables)
	// The library answers a cancelled request with the context's error in
	// place of whatever failed; there is no result to report.
	if err := r.Context().Err(); err != nil {
		httpkit.WriteErr(w, r, err)
		return
	}
	if cause := finish(resp, *req.Query, req.OperationName); cause != nil {
		httpkit.NoteCause(r.Context(), cause)
	}
	httpkit.WriteJSON(w, http.StatusOK, resp)
}

// decode reads the request's body.
func decode(w http.ResponseWriter, r *http.Request) (request, error) {
	if r.ContentLength > maxBodyBytes {
		return request{}, middleware.BodyTooLarge(maxBodyBytes) //nolint:wrapcheck // the answer itself
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	var (
		tooLarge *http.MaxBytesError
		timeout  *httpkit.BodyTimeoutError
	)
	switch {
	case errors.As(err, &tooLarge):
		// The router's own cap, when it is set lower, is met first.
		return request{}, middleware.BodyTooLarge(tooLarge.Limit) //nolint:wrapcheck // the answer itself
	case errors.As(err, &timeout):
		return request{}, timeout
	case err != nil:
		return request{}, httpkit.BadRequestf("the request body could not be read")
	}
	var req request
	if err := json.Unmarshal(raw, &req); err != nil || req.Query == nil {
		return request{}, httpkit.BadRequestf("the request body must be a JSON object with a string query")
	}
	return req, nil
}
