package peers_test

import (
	"encoding/json"
	"net/http"
	"testing"

	fedapi "github.com/weaveplatform/artifactweave/internal/federation/api"
	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/test/peers"
)

func TestAccDistributionPairingSQLite(t *testing.T) {
	t.Parallel()
	testDistributionPairing(t, peers.SQLite)
}

func TestAccDistributionPairingPostgres(t *testing.T) {
	t.Parallel()
	testDistributionPairing(t, peers.Postgres)
}

// edgeSettings is the edge's distribution section in city.
func edgeSettings(city string) map[string]any {
	return map[string]any{"edge_role": true, "site_name": "edge-pt", "city_name": city, "country_code": "pt"}
}

// gridJPD is the Grid JPD view's name and location of the JPD id on in.
func gridJPD(t *testing.T, in *peers.Instance, id string) (string, string, string) {
	t.Helper()
	status, body := in.Do(t, http.MethodGet, "/grid/api/v1/jpds", "")
	var list []struct {
		ID       string `json:"id"`
		Name     string `json:"name"`
		Location struct {
			City    string `json:"city_name"`
			Country string `json:"country_code"`
		} `json:"location"`
	}
	if status != http.StatusOK || json.Unmarshal([]byte(body), &list) != nil {
		t.Fatalf("GET /grid/api/v1/jpds on %s: %d %s", in.Name, status, body)
	}
	for _, j := range list {
		if j.ID == id {
			return j.Name, j.Location.City, j.Location.Country
		}
	}
	t.Fatalf("%s lists no JPD %s", in.Name, id)
	return "", "", ""
}

// testDistributionPairing pairs a source and an edge for distribution on
// peer protocol 1.2 (DIST-01, #2084). The edge's own distribution section
// is the authority: the source records what the edge reported, its role,
// site, city and upper-cased country, shows it in the Grid JPD view as the
// edge's own view of itself does (#2111), and lists the edge among
// DistributionPeers.Edges, while the edge records the source's default
// site name, its instance id. Restarted in another city, the edge's report
// reaches the source at the next status read. Unpaired, the edge leaves
// Edges.
func testDistributionPairing(t *testing.T, driver peers.Driver) {
	c := peers.Start(t, peers.Options{
		Instances: 2, Driver: driver, PeerProbeInterval: probeInterval,
		Distribution: func(i int) map[string]any {
			if i == 1 {
				return edgeSettings("Lisbon")
			}
			return nil
		},
	})
	src, edge := c.Instances[0], c.Instances[1]
	srcID, edgeID := src.Identity(t).InstanceID, edge.Identity(t).InstanceID
	c.PairDistribution(0, 1)

	want := model.DistributionSite{EdgeRole: true, SiteName: "edge-pt", CityName: "Lisbon", CountryCode: "PT"}
	if p, ok := src.Peer(t, edgeID); !ok || p.Site() != want || !p.Has(model.UseDistribution) {
		t.Fatalf("source's record of the edge: %+v", p)
	}
	if p, ok := edge.Peer(t, srcID); !ok || p.Site() != (model.DistributionSite{SiteName: srcID}) {
		t.Fatalf("edge's record of the source: %+v", p)
	}
	edges, err := src.DistributionPeers(t).Edges(t.Context())
	if err != nil || len(edges) != 1 || edges[0].InstanceID != edgeID || edges[0].SiteName != "edge-pt" ||
		edges[0].CityName != "Lisbon" || edges[0].CountryCode != "PT" || !edges[0].EdgeRole {
		t.Fatalf("source's edges: %+v %v", edges, err)
	}
	if self, err := src.DistributionPeers(t).Self(t.Context()); err != nil || self.SiteName != srcID || self.EdgeRole {
		t.Fatalf("source's own report: %+v %v", self, err)
	}
	// The edge holds no edge: the source reported none.
	if edges, err := edge.DistributionPeers(t).Edges(t.Context()); err != nil || len(edges) != 0 {
		t.Fatalf("edge's edges: %+v %v", edges, err)
	}
	if name, city, country := gridJPD(t, src, edgeID); name != "edge-pt" || city != "Lisbon" || country != "PT" {
		t.Fatalf("source's Grid view of the edge: %s %s %s", name, city, country)
	}
	// Each lists itself as its peer lists it (#2111): the edge by its
	// configured site and location, the source by its id, with none.
	if name, city, country := gridJPD(t, edge, edgeID); name != "edge-pt" || city != "Lisbon" || country != "PT" {
		t.Fatalf("edge's Grid view of itself: %s %s %s", name, city, country)
	}
	if name, city, country := gridJPD(t, src, srcID); name != srcID || city != "" || country != "" {
		t.Fatalf("source's Grid view of itself: %s %s %s", name, city, country)
	}

	// The edge restarts in Porto; one status read later the source has it.
	c.Stop(1)
	edge.SetDistribution(t, edgeSettings("Porto"))
	c.Restart(1)
	awaitPeer(t, src, edgeID, "the edge in Porto", func(p model.Peer) bool { return p.CityName == "Porto" })
	if name, city, _ := gridJPD(t, src, edgeID); name != "edge-pt" || city != "Porto" {
		t.Fatalf("source's Grid view after the restart: %s %s", name, city)
	}
	if name, city, _ := gridJPD(t, edge, edgeID); name != "edge-pt" || city != "Porto" {
		t.Fatalf("edge's Grid view of itself after the restart: %s %s", name, city)
	}

	// Unpaired, the edge is no longer one, on either side.
	body, err := json.Marshal(map[string]string{"base_url": edge.URL})
	if err != nil {
		t.Fatal(err)
	}
	if status, out := src.Do(t, http.MethodDelete, "/artifactory/api/v1/service_trust/pairing/distribution", string(body)); status != http.StatusOK {
		t.Fatalf("unpair: %d %s", status, out)
	}
	if edges, err := src.DistributionPeers(t).Edges(t.Context()); err != nil || len(edges) != 0 {
		t.Fatalf("source's edges after unpairing: %+v %v", edges, err)
	}
	if _, err := src.DistributionPeers(t).Edge(t.Context(), edgeID); err == nil {
		t.Fatal("an unpaired edge is still one")
	}
	if _, ok := edge.Peer(t, srcID); ok {
		t.Fatal("the edge still records the source")
	}
	var _ fedapi.DistributionPeers = src.DistributionPeers(t)
}
