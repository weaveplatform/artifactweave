package app

import "strings"

// OneModel's one served operation, the GraphQL query of #2778 (GQL-01).
// test/server/evidence proves what it answers on SQLite and PostgreSQL.

const (
	stGraphQL = "POST /onemodel/api/v1/graphql"
	graphQL   = "/onemodel/api/v1/graphql"
)

// graphQLSearch is a search the service answers to anyone it admits, with
// the evidence they may read.
const graphQLSearch = `{"query":"{ evidence { searchEvidence(where: { hasSubjectWith: { repositoryKey: \"libs-local\" } }) { totalCount } } }"}`

var oneModelStatusPart = statusPart{
	generated: map[string]bool{stGraphQL: true},
	rows: func() []statusCase {
		return []statusCase{
			{stGraphQL, graphQL, "admin", graphQLSearch, 200},
			{stGraphQL, graphQL, "admin-token", graphQLSearch, 200},
			{stGraphQL, graphQL, "user", graphQLSearch, 200},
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
