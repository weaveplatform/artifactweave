package federation

import (
	"context"
	"time"

	"github.com/weaveplatform/artifactweave/internal/federation/api"
	"github.com/weaveplatform/artifactweave/internal/federation/core/pairing"
	"github.com/weaveplatform/artifactweave/internal/federation/core/topology"
	"github.com/weaveplatform/artifactweave/internal/platform/configdoc"
)

// newJPDs builds the JPD view over the module's store, or nil when the
// store has no peer records or instance identity.
func (m *Module) newJPDs() *topology.Service {
	store, ok := m.deps.Store.(topology.Store)
	if !ok {
		return nil
	}
	d := m.deps
	return &topology.Service{
		Store: store,
		// The base URL a pairing token carries when federatedRepoUrlBase is
		// set, so the local JPD's URL is the one its peers hold for it.
		Self: func(ctx context.Context) (string, error) {
			return configdoc.FederatedBase(ctx, d.Store.Configs(), d.BaseURL) //nolint:wrapcheck // names the setting
		},
		StaleAfter: m.staleAfter,
		Authorize:  d.pairingAdministrator,
	}
}

// staleAfter is the pairing service's stale window (Pairing), read when a
// status is derived because OpenLiveness may set the interval after New.
func (m *Module) staleAfter() time.Duration {
	m.pushMu.Lock()
	interval := m.probeInterval
	m.pushMu.Unlock()
	if interval <= 0 {
		interval = pairing.DefaultProbeInterval
	}
	return pairing.StaleAfterProbes(interval)
}

// Topology is the JPD read contract other modules use (P26 OneModel, P40
// estate); nil when the store has no peer records.
func (m *Module) Topology() api.Topology {
	if m.jpds == nil {
		return nil
	}
	return m.jpds
}

// JPDs is the administrator's JPD listing that GET /grid/api/v1/jpds
// serves; nil when the store has no peer records.
func (m *Module) JPDs() *topology.Service { return m.jpds }
