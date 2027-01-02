package app

import "strings"

// OneModel's one served operation, the GraphQL query of #2778 and #2859.
// test/server/evidence and test/server/releases prove what it answers on
// SQLite and PostgreSQL.

const (
	stGraphQL = "POST /onemodel/api/v1/graphql"
	graphQL   = "/onemodel/api/v1/graphql"
)

// graphQLSearch is a search the service answers to anyone it admits, with
// the evidence they may read.
const graphQLSearch = `{"query":"{ evidence { searchEvidence(where: { hasSubjectWith: { repositoryKey: \"libs-local\" } }) { totalCount } } }"}`

// graphQLVersion asks for a release bundle version that does not exist.
const graphQLVersion = `{"query":"{ releaseBundleVersion { getVersion(name: \"none\", version: \"1\") { createdBy } } }"}`

var oneModelStatusPart = statusPart{
	generated: map[string]bool{stGraphQL: true},
	rows: func() []statusCase {
		return []statusCase{
			{stGraphQL, graphQL, "admin", graphQLSearch, 200},
			{stGraphQL, graphQL, "admin-token", graphQLSearch, 200},
			{stGraphQL, graphQL, "user", graphQLSearch, 200},
			{stGraphQL, graphQL, "admin", graphQLVersion, 200},
			{stGraphQL, graphQL, "user", graphQLVersion, 200},
			// A GraphQL error is an answer, not a refused request.
			{stGraphQL, graphQL, "admin", `{"query":"{ nosuch }"}`, 200},
			{stGraphQL, graphQL, "admin", `{"query":"{"}`, 200},
			{stGraphQL, graphQL, "admin", `{"query":""}`, 200},
			{stGraphQL, graphQL, "admin", "", 400},
			{stGraphQL, graphQL, "admin", "{", 400},
			{stGraphQL, graphQL, "admin", "[]", 400},
			{stGraphQL, graphQL, "admin", "{}", 400},
			{stGraphQL, graphQL, "admin", `{"query":1}`, 400},
			{stGraphQL, graphQL, "admin", `{"query":"{ evidence { __typename } }","variables":[]}`, 400},
			{stGraphQL, graphQL, "admin", strings.Repeat(" ", 1<<20) + graphQLSearch, 413},
			{stGraphQL, graphQL, "", graphQLSearch, 401},
			// Anonymous access admits no one here (research 46, register).
			{stGraphQL, graphQL, "anonymous", graphQLSearch, 401},
			{stGraphQL, graphQL, "forged", graphQLSearch, 401},
		}
	},
}

var oneModelMatrixPart = matrixPart{
	rows: func() []matrixRow {
		// Any user is answered; the evidence module filters what each sees.
		return []matrixRow{at(stGraphQL, graphQLSearch, signedIn, 200)}
	},
}
