package model

// MaxChainShared is how many shared properties and secrets a Chain holds
// together: JFrog's default limit (createchain.md, updatechain.md: "50 by
// default"). The limit is not configurable here [I].
const MaxChainShared = 50

// Chain is a JFrog worker Chain: workers of one project, or with no
// project, that share properties and secrets. Every member runs with the
// chain's shared keys, and a key the worker defines itself wins
// (jfrog-platform-workers-api, tag Chains). It is not the call chain of
// workers/api.Chain, the workers whose executions led to a request.
type Chain struct {
	Key         string
	ProjectKey  string
	Description string
	// Members are the member workers' keys, sorted.
	Members []string
	// Properties are the shared properties, in clear text. The store reads
	// them back as nil when there are none.
	Properties map[string]string
	// SecretKeys are the shared secrets' names, sorted; their values are
	// sealed at rest and read only for an execution.
	SecretKeys []string
	// Revision moves with every update of the description or the shared
	// keys, so an update made from a stale read is refused.
	Revision int64
}

// Shared is how many shared properties and secrets c holds together.
func (c Chain) Shared() int { return len(c.Properties) + len(c.SecretKeys) }
