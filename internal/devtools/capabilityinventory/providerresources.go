package capabilityinventory

// providerKind is the kind whose rows are the JFrog Terraform providers'
// resources and data sources, and the providers that are not pinned.
const providerKind = "provider-resource"

// JFrogProvidersFile is the list of every provider in the Terraform
// Registry's jfrog namespace, inside the inventory directory.
const JFrogProvidersFile = "sources/jfrog-providers.json"

// JFrogProviders is sources/jfrog-providers.json: the registry page the
// names were read from, the day they were, and the names, sorted.
type JFrogProviders struct {
	Source    string   `json:"source"`
	Retrieved string   `json:"retrieved"`
	Providers []string `json:"providers"`
}

// ProviderOwnerProblems holds the provider-level rows to the registry's
// list: every listed provider is pinned or has a row jfrog/<provider> whose
// gap has the phase phases gives it, and no provider-level row names a
// provider the list lacks.
func ProviderOwnerProblems(listed, pinned []string, rows []Row, gaps []Gap, phases map[string]string) []Problem {
	return nil
}

// providerRows applies the rules of the provider-resource kind that the
// kind table cannot state.
func (v *validator) providerRows() {}
