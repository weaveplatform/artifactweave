package federation

import (
	"github.com/weaveplatform/artifactweave/internal/federation/core/accessfed"
	"github.com/weaveplatform/artifactweave/internal/federation/core/topology"
)

// GridMonitoring is Grid monitoring (TOPO-05) over the JPD view, the
// outbox cursors and the access stream's entries and identity: nil when the
// store has no peer records or outbox, or without the access module's
// identity applier, and the monitoring operations then keep their 501.
// It only reads the stream, so it needs no stream engine: a target this
// instance never sends to reads as pending.
func (m *Module) GridMonitoring() *topology.Monitor {
	if m == nil || m.jpds == nil || m.deps.Access.IdentityApplier == nil {
		return nil
	}
	store, ok := m.deps.Store.(topology.MonitorStore)
	if !ok {
		return nil
	}
	access, ok := m.deps.Store.(accessfed.Store)
	if !ok {
		return nil
	}
	return &topology.Monitor{
		Grid: *m.jpds, Store: store,
		Access: accessfed.Stream{Store: access, Identity: m.deps.Access.IdentityApplier},
	}
}
