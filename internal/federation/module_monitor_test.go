package federation_test

import (
	"context"
	"log/slog"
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

// TestUnitReceiverLogsWhereConfigSyncDoes: a configuration declined as older
// is answered with success, so the log is the only record of it; it goes to
// the logger configSync was opened with, as the sender's refusals do.
func TestUnitReceiverLogsWhereConfigSyncDoes(t *testing.T) {
	m, err := federation.New(federation.Deps{Store: inmem.New()})
	if err != nil {
		t.Fatal(err)
	}
	before, err := m.Receiver()
	if err != nil || before.Log != nil {
		t.Fatalf("receiver before OpenConfigSync logs to %v, %v", before.Log, err)
	}
	log := slog.New(slog.DiscardHandler)
	m.OpenConfigSync(configRemote{}, log)
	after, err := m.Receiver()
	if err != nil || after.Log != log {
		t.Fatalf("receiver after OpenConfigSync logs to %v, %v", after.Log, err)
	}
}
