package federation

import "github.com/weaveplatform/artifactweave/internal/federation/core/topology"

// PlatformFederations is pfed's platform federations over the module's
// store, administrators only, which /pfed/api/v1/federations serves; nil
// when the store has no peer records or platform federations.
func (m *Module) PlatformFederations() *topology.Federations {
	store, ok := m.deps.Store.(topology.FederationStore)
	if !ok {
		return nil
	}
	return &topology.Federations{Store: store, Authorize: m.deps.pairingAdministrator}
}
