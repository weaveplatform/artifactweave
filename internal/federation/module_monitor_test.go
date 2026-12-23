package federation_test

import (
	"context"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/federation"
	"github.com/weaveplatform/artifactweave/internal/federation/core/federated"
	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
)

// putOnly is a configSync transport that cannot read a member's
// configuration.
type putOnly struct{ federated.Remote }

// configRemote is one that can.
type configRemote struct{ putOnly }

func (configRemote) Configuration(context.Context, model.Peer, string) (map[string]any, error) {
	return map[string]any{"key": "fed"}, nil
}

// TestUnitMonitoringResolvesItsTransportAtReadTime: monitoring is built
// before the runtime opens the signed configuration client, so a drift
// read asks for the transport when it runs, and has none while configSync
// is not open or its transport cannot read a configuration.
func TestUnitMonitoringResolvesItsTransportAtReadTime(t *testing.T) {
	m, err := federation.New(federation.Deps{Store: inmem.New()})
	if err != nil {
		t.Fatal(err)
	}
	monitoring, err := m.Monitoring(nil)
	if err != nil {
		t.Fatal(err)
	}
	if monitoring.Remote() != nil {
		t.Fatal("a transport before OpenConfigSync")
	}
	m.OpenConfigSync(putOnly{}, nil)
	if monitoring.Remote() != nil {
		t.Fatal("a transport that cannot read a configuration")
	}
	m.OpenConfigSync(configRemote{}, nil)
	remote := monitoring.Remote()
	if remote == nil {
		t.Fatal("no transport after OpenConfigSync")
	}
	if cfg, err := remote.Configuration(t.Context(), model.Peer{}, "fed"); err != nil || cfg["key"] != "fed" {
		t.Fatalf("configuration = %v, %v", cfg, err)
	}
}
