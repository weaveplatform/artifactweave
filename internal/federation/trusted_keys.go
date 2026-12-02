package federation

import (
	"context"

	"github.com/weaveplatform/artifactweave/internal/federation/api"
	"github.com/weaveplatform/artifactweave/internal/federation/core/pairing"
)

// OpenTrustedKeyPush gives the module the transport TrustedKeyPush sends
// bundle signing keys through, the signed peer client. Until it is called
// every push fails as api.ErrPeerUnreachable.
func (m *Module) OpenTrustedKeyPush(remote pairing.TrustedKeyRemote) {
	m.pushMu.Lock()
	defer m.pushMu.Unlock()
	m.trustedKeyRemote = remote
}

// TrustedKeyPush sends public bundle signing keys to the peers paired for
// distribution (decision 0023, "Trusted keys"; KEY-04), through the
// transport OpenTrustedKeyPush gives it, which the runtime opens after the
// modules are built. nil when the store has no peer records or instance
// identity.
func (m *Module) TrustedKeyPush() api.TrustedKeyPush {
	if _, err := m.Pairing(nil); err != nil {
		return nil
	}
	return trustedKeyPush{m: m}
}

type trustedKeyPush struct{ m *Module }

func (p trustedKeyPush) Push(ctx context.Context, peerInstanceID string, keys []api.PublicKey) error {
	svc, _ := p.m.Pairing(nil)                            // TrustedKeyPush checked the store
	return svc.PushTrustedKeys(ctx, peerInstanceID, keys) //nolint:wrapcheck // the service names the peer and the reason
}
