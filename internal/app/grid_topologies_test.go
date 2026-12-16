package app

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/internal/platform/instance"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
)

// gridTopology is the part of a TopologyResponse the scenario reads.
type gridTopology struct {
	Key         string `json:"key"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Sites       []struct {
		Name    string `json:"site_name"`
		JPDID   string `json:"jpd_id"`
		Current bool   `json:"is_current"`
		Status  string `json:"status"`
		Detail  string `json:"status_description"`
	} `json:"sites"`
}

func (g gridTopology) statuses() map[string]string {
	out := map[string]string{}
	for _, s := range g.Sites {
		out[s.Name] = s.Status
	}
	return out
}

// TestAccGridTopologiesOverStores serves the Grid topology operations over
// a runtime on SQLite and on PostgreSQL holding synthetic peer records:
// create with its validation, the site statuses derived from each peer,
// update refusing the removal of a disconnected site, even with the
// force query 7.x does not define, until the site is reachable, and a delete refused while a repository's gridTopologyId
// links the topology.
func TestAccGridTopologiesOverStores(t *testing.T) {
	for _, backend := range []string{"sqlite", "postgres"} {
		t.Run(backend, func(t *testing.T) {
			testGridTopologies(t, backend)
		})
	}
}

func testGridTopologies(t *testing.T, backend string) {
	const password = "grid-topologies-password"
	cfg := testConfig(t)
	cfg.Bootstrap.AdminPassword = password
	cfg.BaseURL = "https://local.example/"
	if backend == "postgres" {
		cfg.Database.Driver = "postgres"
		cfg.Database.DSN = sqltest.ScratchDSN(t, sqltest.PostgresDSN(t))
	}
	rt, err := OpenRuntime(t.Context(), cfg, slog.New(slog.DiscardHandler), RuntimeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(NewRouter(RouterConfig{
		Store: rt.Store, Blobs: rt.Blobs, Auth: rt.Auth, Tokens: rt.Tokens,
		Access: rt.modules.access.API(), Configuration: rt.modules.configuration.API(),
		Federation: rt.modules.federation, Logging: rt.Logging, BaseURL: cfg.BaseURL,
	}))
	t.Cleanup(func() {
		server.Close()
		if err := rt.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	local, err := rt.Store.Instance().ID(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	const (
		berlin  = "jfrt@00000000-0000-4000-8000-0000000000b1"
		cardiff = "jfrt@00000000-0000-4000-8000-0000000000c1"
		dublin  = "jfrt@00000000-0000-4000-8000-0000000000d1"
	)
	put := func(id, name string, status model.PeerStatus, seen time.Time) {
		t.Helper()
		if err := rt.Store.Peers().Put(t.Context(), model.Peer{
			InstanceID: id, BaseURL: "https://" + strings.ToLower(name) + ".example", DisplayName: name,
			Status: status, LastSeen: seen, ProtocolVersion: instance.ProtocolVersion,
			UseCases: []model.UseCase{model.UseFederatedRepo}, PublicKey: make([]byte, 32),
		}); err != nil {
			t.Fatal(err)
		}
	}
	put(berlin, "Berlin", model.PeerOnline, time.Now())
	put(cardiff, "Cardiff", model.PeerOnline, time.Now())
	put(dublin, "Dublin", model.PeerOnline, time.Now())

	call := func(method, path, body string) (int, string) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), method, server.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.SetBasicAuth("admin", password)
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		out, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, string(out)
	}
	topology := func(method, path, body string, want int) gridTopology {
		t.Helper()
		status, out := call(method, path, body)
		var got gridTopology
		if status != want || json.Unmarshal([]byte(out), &got) != nil {
			t.Fatalf("%s %s: %d %s, want %d", method, path, status, out, want)
		}
		return got
	}

	// Validation: an unknown site and a missing local one, as details.
	status, body := call(http.MethodPost, "/grid/api/v1/topology",
		`{"name":"EU Grid","sites":[{"site_name":"Berlin"},{"site_name":"Nowhere"}]}`)
	var refused struct {
		Code    string `json:"code"`
		Details []struct {
			Target string `json:"target_site"`
			Status string `json:"status"`
		} `json:"details"`
	}
	if status != http.StatusBadRequest || json.Unmarshal([]byte(body), &refused) != nil ||
		refused.Code != "BAD_REQUEST" || len(refused.Details) != 2 ||
		refused.Details[0].Target != "Nowhere" || refused.Details[1].Status != "missing" {
		t.Errorf("invalid sites: %d %s", status, body)
	}

	created := topology(http.MethodPost, "/grid/api/v1/topology",
		`{"name":"EU Grid","description":"Europe","sites":[{"site_name":"Berlin"},{"site_name":"Cardiff"},{"site_name":"`+local+`"}]}`,
		http.StatusCreated)
	if created.Key != "eu-grid" || created.Description != "Europe" || len(created.Sites) != 3 {
		t.Fatalf("created %+v", created)
	}
	for _, s := range created.Sites {
		if s.Current != (s.JPDID == local) || s.Status != "Connected" {
			t.Errorf("created site %+v", s)
		}
	}
	if status, body := call(http.MethodPost, "/grid/api/v1/topology",
		`{"name":"US","sites":[{"site_name":"Dublin"},{"site_name":"`+local+`"}]}`); status != http.StatusConflict ||
		!strings.Contains(body, `"code":"CONFLICT"`) {
		t.Errorf("second topology: %d %s", status, body)
	}

	// Berlin goes partial, Cardiff stale: the read derives both.
	put(berlin, "Berlin", model.PeerPartial, time.Now())
	put(cardiff, "Cardiff", model.PeerOnline, time.Now().Add(-time.Hour))
	got := topology(http.MethodGet, "/grid/api/v1/topology/eu-grid", "", http.StatusOK)
	want := map[string]string{"Berlin": "Partially Connected", "Cardiff": "Disconnected", local: "Connected"}
	for name, w := range want {
		if got.statuses()[name] != w {
			t.Errorf("site %s: %v, want %s", name, got.statuses(), w)
		}
	}

	// Removing disconnected Cardiff is refused; force is no parameter.
	sites := `{"sites":[{"site_name":"Berlin"},{"site_name":"Dublin"},{"site_name":"` + local + `"}]}`
	put(berlin, "Berlin", model.PeerOnline, time.Now())
	if status, body := call(http.MethodPatch, "/grid/api/v1/topology/eu-grid", sites); status != http.StatusBadRequest ||
		!strings.Contains(body, `"target_site":"Cardiff"`) {
		t.Errorf("removing a disconnected site: %d %s", status, body)
	}
	if status, body := call(http.MethodPatch, "/grid/api/v1/topology/eu-grid?force=true", sites); status != http.StatusBadRequest ||
		!strings.Contains(body, `"target_site":"Cardiff"`) {
		t.Errorf("removing a disconnected site with force: %d %s", status, body)
	}
	if listed := topology(http.MethodGet, "/grid/api/v1/topology/eu-grid", "", http.StatusOK); listed.statuses()["Cardiff"] != "Disconnected" {
		t.Errorf("read back: %v", listed.statuses())
	}
	put(cardiff, "Cardiff", model.PeerOnline, time.Now())
	got = topology(http.MethodPatch, "/grid/api/v1/topology/eu-grid", `{"name":"Europe","sites":`+sites[9:], http.StatusOK)
	if _, ok := got.statuses()["Cardiff"]; ok || got.Key != "eu-grid" || got.Name != "Europe" {
		t.Errorf("after Cardiff recovers: %+v", got)
	}

	var list struct {
		Topologies []gridTopology `json:"topologies"`
		Total      int            `json:"total"`
		Eligible   int            `json:"eligible_jpd_count"`
	}
	if status, body := call(http.MethodGet, "/grid/api/v1/topology", ""); status != http.StatusOK ||
		json.Unmarshal([]byte(body), &list) != nil || list.Total != 1 || list.Eligible != 4 || list.Topologies[0].Key != "eu-grid" {
		t.Errorf("list: %d %s", status, body)
	}

	// A federated repository linking the topology keeps it, and reads its
	// link back.
	if status, body := call(http.MethodPut, "/artifactory/api/repositories/fed-eu",
		`{"rclass":"federated","packageType":"generic","gridTopologyId":"eu-grid"}`); status != http.StatusOK {
		t.Fatalf("create linked repository: %d %s", status, body)
	}
	if status, body := call(http.MethodGet, "/artifactory/api/repositories/fed-eu", ""); status != http.StatusOK ||
		!strings.Contains(body, `"gridTopologyId":"eu-grid"`) {
		t.Errorf("linked repository read: %d %s", status, body)
	}

	// Its members are the topology's sites other than this instance (#2012),
	// and follow a site's removal.
	members := func(want ...string) {
		t.Helper()
		status, body := call(http.MethodGet, "/artifactory/api/repositories/fed-eu", "")
		var got struct {
			Members []struct {
				URL string `json:"url"`
			} `json:"members"`
		}
		if status != http.StatusOK || json.Unmarshal([]byte(body), &got) != nil {
			t.Fatalf("read fed-eu: %d %s", status, body)
		}
		urls := make([]string, 0, len(got.Members))
		for _, m := range got.Members {
			urls = append(urls, m.URL)
		}
		if !slices.Equal(urls, want) {
			t.Errorf("fed-eu members %v, want %v", urls, want)
		}
	}
	self := "https://local.example/artifactory/fed-eu"
	members("https://berlin.example/artifactory/fed-eu", "https://dublin.example/artifactory/fed-eu", self)
	topology(http.MethodPatch, "/grid/api/v1/topology/eu-grid",
		`{"sites":[{"site_name":"Berlin"},{"site_name":"`+local+`"}]}`, http.StatusOK)
	members("https://berlin.example/artifactory/fed-eu", self)

	// A link to no topology is refused on any class.
	for _, rclass := range []string{"federated", "local"} {
		if status, body := call(http.MethodPut, "/artifactory/api/repositories/"+rclass+"-nowhere",
			`{"rclass":"`+rclass+`","packageType":"generic","gridTopologyId":"nowhere"}`); status != http.StatusBadRequest ||
			!strings.Contains(body, "Grid topology 'nowhere' does not exist") {
			t.Errorf("%s linking an unknown topology: %d %s", rclass, status, body)
		}
	}
	if status, body := call(http.MethodDelete, "/grid/api/v1/topology/eu-grid", ""); status != http.StatusConflict ||
		!strings.Contains(body, "fed-eu") {
		t.Errorf("delete while linked: %d %s", status, body)
	}
	if status, body := call(http.MethodPost, "/artifactory/api/repositories/fed-eu", `{"gridTopologyId":""}`); status != http.StatusOK {
		t.Fatalf("unlink: %d %s", status, body)
	}
	if status, body := call(http.MethodDelete, "/grid/api/v1/topology/eu-grid", ""); status != http.StatusNoContent {
		t.Errorf("delete: %d %s", status, body)
	}
	if status, body := call(http.MethodGet, "/grid/api/v1/topology/eu-grid", ""); status != http.StatusNotFound ||
		!strings.Contains(body, `"code":"NOT_FOUND"`) {
		t.Errorf("deleted: %d %s", status, body)
	}
}
