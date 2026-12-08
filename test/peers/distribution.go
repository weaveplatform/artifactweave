package peers

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/app/config"
	"github.com/weaveplatform/artifactweave/internal/federation"
	fedapi "github.com/weaveplatform/artifactweave/internal/federation/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/instance"
)

// distributionPairing is the Artifactory service_trust pairing endpoint
// for the distribution use case.
const distributionPairing = "/artifactory/api/v1/service_trust/pairing/distribution"

// PairDistribution pairs instance issuer with instance redeemer for
// distribution through the Artifactory service_trust endpoints, as their
// administrators would: a token issued on issuer, redeemed on redeemer.
// Each then records what the other reported of its distribution section
// (Options.Distribution). Any other answer fails the cluster's test.
func (c *Cluster) PairDistribution(issuer, redeemer int) {
	c.t.Helper()
	from, to := c.instance(issuer), c.instance(redeemer)
	status, body := from.Do(c.t, http.MethodPost, distributionPairing, "")
	var tok struct {
		PairingToken string `json:"pairing_token"`
	}
	if status != http.StatusOK || json.Unmarshal([]byte(body), &tok) != nil || tok.PairingToken == "" {
		// The body would hold a token; it is not printed.
		c.t.Fatalf("peers: distribution token from %s: status %d", from.Name, status)
	}
	redeem, err := json.Marshal(map[string]string{"pairing_token": tok.PairingToken})
	if err != nil {
		c.t.Fatal(err)
	}
	if status, body := to.Do(c.t, http.MethodPut, distributionPairing, string(redeem)); status != http.StatusOK {
		c.t.Fatalf("peers: distribution redeem on %s: %d %s", to.Name, status, body)
	}
}

// DistributionPeers is the instance's edge listing over its store, as its
// federation module serves it to distribution, with Self from the
// configuration the instance last started with. The instance must be
// running, as for Peer.
func (in *Instance) DistributionPeers(t testing.TB) fedapi.DistributionPeers {
	t.Helper()
	cfg, err := config.Load(config.LoadOptions{File: in.config})
	if err != nil {
		t.Fatal(err)
	}
	m, err := federation.New(federation.Deps{Store: in.openStore(t), Distribution: cfg.DistributionSite()})
	if err != nil {
		t.Fatal(err)
	}
	peers := m.DistributionPeers()
	if peers == nil {
		t.Fatalf("peers: %s's store has no peer records", in.Name)
	}
	return peers
}

// bundleEventsConsumer is the consumer BundleEvents reads the module event
// stream as. Registering it records a position and nothing acknowledges
// past it, so the scenario's events stay readable however often it reads.
const bundleEventsConsumer = "peers-release-events"

// holdBundleEvents registers bundleEventsConsumer as soon as the instance
// is ready, before the scenario writes anything. The bus prunes what every
// registered consumer has acknowledged, and the workers module's
// after-actions consumer acknowledges each event within a poll: a
// consumer registered only when BundleEvents first reads would start
// after the scenario's events were pruned, and read none.
func (in *Instance) holdBundleEvents(t testing.TB) {
	t.Helper()
	st := in.openStore(t)
	// Closed again at once: a scenario that never reads its events should
	// not hold a second handle on the instance's database.
	defer in.closeStore()
	origin, err := instance.EnsureID(t.Context(), st)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Events().RegisterConsumer(t.Context(), origin, bundleEventsConsumer); err != nil {
		t.Fatal(err)
	}
}

// BundleEvents is the test hook into the instance's module event stream
// (DIST-08): the topics of the releases module's events that name
// name/version, in the order they committed. The instance must be running,
// as for Peer.
func (in *Instance) BundleEvents(t testing.TB, name, version string) []string {
	t.Helper()
	ctx := t.Context()
	st := in.openStore(t)
	origin, err := instance.EnsureID(ctx, st)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Events().RegisterConsumer(ctx, origin, bundleEventsConsumer); err != nil {
		t.Fatal(err)
	}
	page, _, err := st.Events().Next(ctx, origin, bundleEventsConsumer, kernel.MaxLimit)
	if err != nil {
		t.Fatal(err)
	}
	if len(page) == kernel.MaxLimit {
		t.Fatalf("peers: %s holds %d module events or more", in.Name, kernel.MaxLimit)
	}
	var out []string
	for _, e := range page {
		var p struct {
			Bundle struct {
				Name    string `json:"name"`
				Version string `json:"version"`
			} `json:"bundle"`
		}
		if json.Unmarshal(e.Payload, &p) != nil || p.Bundle.Name != name || p.Bundle.Version != version {
			continue
		}
		out = append(out, e.Topic)
	}
	return out
}
