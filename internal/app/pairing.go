package app

import (
	"context"
	"crypto/x509"
	"fmt"
	"log/slog"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/federation"
	peeradapter "github.com/weaveplatform/artifactweave/internal/federation/adapters/peer"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
	releasesapi "github.com/weaveplatform/artifactweave/internal/releases/api"
)

// federationOptions are what openFederation takes from the configuration
// and the runtime.
type federationOptions struct {
	allowedPrivate       []string
	peerRoots            *x509.CertPool
	blobs                blob.Store
	retention            time.Duration
	probeInterval        time.Duration
	futureEventAllowance time.Duration
	streamClock          func() time.Time
	// items applies other members' changes to federated repositories, and
	// feed is the store that reports every item change to the repository
	// streams (decision 0022).
	items artifactsapi.FederatedItems
	feed  interface{ SetItemFeed(artifactsapi.ItemFeed) }
	// identityFeed is the store that reports every federable identity
	// change to the access stream (decision 0025).
	identityFeed interface{ SetIdentityFeed(accessapi.IdentityFeed) }
	// distribution applies the distribution streams' entries on an edge
	// (the releases module's applier), and distributionSink records the
	// status entries edges return; nil distribution registers no
	// distribution stream (decision 0023).
	distribution     releasesapi.DistributionApplier
	distributionSink releasesapi.StatusSink
}

// openFederation gives the runtime its pairing transport, opens stream
// delivery, configSync and the peer status reads over the same signed peer
// client (decision 0021) and registers the federation module's work, the
// last federation steps OpenRuntime takes.
func (rt *Runtime) openFederation(ctx context.Context, st PeerClientStore, queue *work.Queue, o federationOptions) error {
	f, err := newPeerClients(st, o.allowedPrivate, o.peerRoots, time.Now, rt.Revocation)
	if err != nil {
		return fmt.Errorf("peer transport: %w", err)
	}
	rt.PeerRemote = peeradapter.PairRemote{Factory: f}
	log := slog.Default()
	if rt.Logging != nil {
		log = rt.Logging.Logger("artifactweave.federation")
	}
	rt.Federation.OpenConfigSync(peeradapter.ConfigRemote{Factory: f}, log)
	rt.Federation.OpenCleanup(peeradapter.CleanupRemote{Factory: f})
	rt.Federation.OpenLiveness(peeradapter.StatusRemote{Factory: f}, o.probeInterval)
	rt.Federation.OpenTokenKeySharing(peeradapter.PairRemote{Factory: f}, log)
	rt.Federation.OpenTrustedKeyPush(peeradapter.PairRemote{Factory: f})
	if _, err := rt.Federation.OpenStreams(federation.StreamOptions{
		Blobs: o.blobs, Remote: peeradapter.StreamRemote{Factory: f}, Queue: queue, Retention: o.retention,
		FutureEventAllowance: o.futureEventAllowance, Now: o.streamClock,
		Items: o.items, Feed: o.feed, IdentityFeed: o.identityFeed,
		Distribution: o.distribution, DistributionSink: o.distributionSink, Log: log,
	}); err != nil {
		return err //nolint:wrapcheck // the module names what the engine lacks
	}
	return rt.Federation.RegisterWork(ctx, queue) //nolint:wrapcheck // the module names the work it failed to register
}
