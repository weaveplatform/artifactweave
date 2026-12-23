package federation

import (
	"fmt"

	"github.com/weaveplatform/artifactweave/internal/federation/core/replication"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// Status supplies read-only history independently of transfer/credential pools.
func (m *Module) Status() (replication.StatusReader, error) {
	store, ok := m.deps.Store.(replication.StatusStore)
	if !ok {
		return replication.StatusReader{}, fmt.Errorf("replication status store unavailable: %w", kernel.ErrStore)
	}
	return replication.StatusReader{Store: store, Authorize: m.deps.authority().CurrentStatusReader}, nil
}
