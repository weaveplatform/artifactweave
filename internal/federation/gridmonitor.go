package federation

import "github.com/weaveplatform/artifactweave/internal/federation/core/topology"

// GridMonitoring is Grid monitoring (TOPO-05) over the JPD view and the
// access stream: nil before OpenStreams has registered the access stream,
// or when the store has no peer records or outbox, and the monitoring
// operations then keep their 501.
func (m *Module) GridMonitoring() *topology.Monitor {
	if m == nil || m.jpds == nil || m.deps.streams == nil {
		return nil
	}
	store, ok := m.deps.Store.(topology.MonitorStore)
	if !ok {
		return nil
	}
	m.deps.streams.mu.Lock()
	k := m.accessKind
	m.deps.streams.mu.Unlock()
	if k == nil {
		return nil
	}
	return &topology.Monitor{Grid: *m.jpds, Store: store, Access: *k}
}
