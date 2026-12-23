package federation

import (
	"context"
	"fmt"
	"log/slog"
	"net"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/federation/adapters/pushhttp"
	"github.com/weaveplatform/artifactweave/internal/federation/core/port"
	"github.com/weaveplatform/artifactweave/internal/federation/core/replication"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/revocation"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
)

// PushOptions is immutable trusted HTTP policy supplied by the application.
// Empty trust roots use system trust. Private origins are exact operator grants.
type PushOptions struct {
	Revocation            *revocation.Set
	RootCAsPEM            []byte
	AllowedPrivateOrigins []string
	LookupIP              func(context.Context, string) ([]net.IPAddr, error)
	// Gate runs the replication before-actions (HOOK-12). The workers
	// module implements it and is built after this one, so app hands it
	// over here rather than in Deps; nil replicates without asking.
	Gate artifactsapi.Gate
	// Log receives the workers' warnings about replicated items.
	Log *slog.Logger
}

type pushStore interface {
	Store
	port.PushStore
	Leases() work.LeaseStore
}

// OpenPush initializes single push after Artifacts is assembled. It reads or
// initializes a stable purpose-specific private key and opens an idle HTTP pool;
// no DNS, target request, worker or run admission occurs. App calls it once at
// startup and calls Close after stopping the workers that use Pusher.
func (m *Module) OpenPush(ctx context.Context, source artifactsapi.TransferSource, options PushOptions) error {
	m.pushMu.Lock()
	defer m.pushMu.Unlock()
	if m.closed || m.push != nil {
		return fmt.Errorf("replication push lifecycle already ended or opened: %w", kernel.ErrConflict)
	}
	store, ok := m.deps.Store.(pushStore)
	if !ok || source == nil || m.deps.Access.Projects == nil || m.deps.Access.Authenticator == nil || m.deps.Access.Authorizer == nil {
		return fmt.Errorf("single-push application contracts unavailable: %w", kernel.ErrStore)
	}
	if store.InTx(ctx) {
		return fmt.Errorf("open single push inside metadata transaction: %w", kernel.ErrInvalid)
	}
	key, err := replication.PushPolicyKey(ctx, store)
	if err != nil {
		return err //nolint:wrapcheck // the rule names the policy key and the step that failed
	}
	connections, err := pushhttp.New(store, pushhttp.Options{
		Revocation:  options.Revocation,
		RevisionKey: key, RootCAsPEM: options.RootCAsPEM,
		AllowedPrivateOrigins: options.AllowedPrivateOrigins, LookupIP: options.LookupIP,
	})
	if err != nil {
		return fmt.Errorf("open replication target connections: %w", err)
	}
	m.pushConnections = connections
	m.push = &replication.Push{
		Store: store, Configurations: m.Configurations(), Source: source, Connections: connections, Restore: m.deps.authority().RestoreTransferCaller,
		Gate: options.Gate, Log: options.Log,
	}
	return nil
}

// Pusher returns the initialized bounded transfer driver. The dispatch owner
// still owns run admission, exclusive work ownership and final lease fencing.
func (m *Module) Pusher() (replication.Push, error) {
	m.pushMu.Lock()
	defer m.pushMu.Unlock()
	if m.closed || m.push == nil {
		return replication.Push{}, fmt.Errorf("single push is not open: %w", kernel.ErrStore)
	}
	return *m.push, nil
}

// Close stops new target exchanges and releases idle sockets. Active exchanges
// belong to the worker contexts, which the application cancels and joins first.
func (m *Module) Close() {
	if m == nil {
		return
	}
	m.pushMu.Lock()
	defer m.pushMu.Unlock()
	m.closed = true
	if m.pushConnections != nil {
		m.pushConnections.Close()
	}
}
