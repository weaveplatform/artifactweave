package peers_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/weaveplatform/artifactweave/internal/notifications/core/delivery/deliverytest"
	"github.com/weaveplatform/artifactweave/test/peers"
)

func TestAccWebhookReleaseEventsSQLite(t *testing.T) {
	t.Parallel()
	testWebhookReleaseEvents(t, peers.SQLite)
}

func TestAccWebhookReleaseEventsPostgres(t *testing.T) {
	t.Parallel()
	testWebhookReleaseEvents(t, peers.Postgres)
}

// hookDelivery is one webhook request a releaseReceiver got.
type hookDelivery struct {
	path string
	body string
}

// releaseReceiver is a chi receiver that answers 200 and keeps what it got.
type releaseReceiver struct {
	mu  sync.Mutex
	got []hookDelivery
}

func (r *releaseReceiver) router() http.Handler {
	mux := chi.NewRouter()
	mux.Post("/{subscription}", func(w http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(req.Body)
		r.mu.Lock()
		r.got = append(r.got, hookDelivery{path: req.URL.Path, body: string(body)})
		r.mu.Unlock()
		w.WriteHeader(http.StatusOK)
	})
	return mux
}

// eventTypes returns the event types path got, in arrival order.
func (r *releaseReceiver) eventTypes(t *testing.T, path string) ([]string, []hookDelivery) {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	var (
		types []string
		got   []hookDelivery
	)
	for _, d := range r.got {
		if d.path != path {
			continue
		}
		var v struct {
			EventType string `json:"event_type"`
		}
		if err := json.Unmarshal([]byte(d.body), &v); err != nil {
			t.Fatalf("%s: %v\n%s", path, err, d.body)
		}
		types, got = append(types, v.EventType), append(got, d)
	}
	return types, got
}

// testWebhookReleaseEvents qualifies the release bundle, Distribution,
// destination and edge webhook domains through two real instances
// (OBS-04, #1769). A version is created and signed on the source,
// distributed to the edge and then deleted from it with on_success
// delete, all over the REST API. Each instance's subscriptions get every
// event of their domain in the order the source and edge recorded them,
// and every body has the shape of its domain's documented fixture and
// names the version.
func testWebhookReleaseEvents(t *testing.T, driver peers.Driver) {
	recv := &releaseReceiver{}
	srv := httptest.NewServer(recv.router())
	t.Cleanup(srv.Close)

	c := peers.Start(t, peers.Options{
		Instances: 2, Driver: driver,
		Distribution: func(i int) map[string]any {
			if i == 1 {
				return edgeSettings("Lisbon")
			}
			return nil
		},
		// The receiver is on loopback, which a handler without a named
		// proxy reaches directly only with private targets allowed.
		Webhooks: map[string]any{"allow_private_targets": true, "retry_wait": "200ms"},
	})
	src, edge := c.Instances[0], c.Instances[1]
	c.PairDistribution(0, 1)

	hook := func(in *peers.Instance, domain string, types ...string) {
		t.Helper()
		b, _ := json.Marshal(map[string]any{
			"key": "wh-" + domain, "enabled": true,
			"event_filter": map[string]any{"domain": domain, "event_types": types, "criteria": map[string]any{"anyReleaseBundle": true}},
			"handlers":     []map[string]any{{"handler_type": "webhook", "url": srv.URL + "/" + in.Name + "-" + domain}},
		})
		do(t, in, http.MethodPost, "/event/api/v1/subscriptions", string(b), http.StatusCreated)
	}
	hook(src, "release_bundle", "created", "signed", "deleted")
	hook(src, "distribution", "distribute_started", "distribute_completed", "distribute_aborted", "distribute_failed",
		"delete_started", "delete_completed", "delete_failed")
	hook(src, "destination", "received", "delete_started", "delete_completed", "delete_failed")
	hook(edge, "artifactory_release_bundle", "received", "delete_started", "delete_completed", "delete_failed")

	do(t, src, http.MethodPut, "/artifactory/api/repositories/libs", `{"rclass":"local","packageType":"generic"}`, http.StatusOK)
	do(t, src, http.MethodPut, "/artifactory/libs/a.bin", "a.bin content", http.StatusCreated)
	key := newSigningKey(t, "dist secret")
	if r := reportOf(t, expect(t, src, http.MethodPost, pgpKeys,
		uploadBody(t, "dist", key, map[string]any{"propagate_to_edge_nodes": true}), http.StatusOK)); r.Report.Status != "SUCCESS" {
		t.Fatalf("key propagation: %+v", r)
	}
	do(t, edge, http.MethodPut, "/artifactory/api/repositories/dist", `{"rclass":"local","packageType":"generic"}`, http.StatusOK)

	signed := http.Header{"X-Gpg-Passphrase": {"dist secret"}, "Content-Type": {"application/json"}}
	status, _, out := src.DoHeader(t, http.MethodPost, "/distribution/api/v1/release_bundle",
		`{"name":"app","version":"1","sign_immediately":true,"spec":{"queries":[`+
			`{"aql":"items.find({\"repo\":\"libs\"})","mappings":[{"input":"libs/(.*)","output":"dist/app/$1"}]}]}}`, signed)
	if status != http.StatusCreated {
		t.Fatalf("create app/1: %d %s", status, out)
	}
	expect(t, src, http.MethodPost, "/distribution/api/v1/distribution/app/1",
		`{"distribution_rules":[{"site_name":"edge-pt"}]}`, http.StatusAccepted)
	awaitFile(t, []*peers.Instance{edge}, "dist/app/a.bin", "a.bin content")
	eventually(t, src, "app/1 distributed", func() (bool, string) {
		got := latestTracker(t, src, "app", "1")
		return got.Status == "Completed", got.Status
	})
	expect(t, src, http.MethodPost, "/distribution/api/v1/distribution/app/1/delete",
		`{"on_success":"delete","distribution_rules":[{"site_name":"edge-pt"}]}`, http.StatusAccepted)

	for _, tc := range []struct {
		in      *peers.Instance
		domain  string
		fixture string
		want    []string
	}{
		{src, "release_bundle", "release_bundle", []string{"created", "signed", "deleted"}},
		{src, "distribution", "distribution", []string{"distribute_started", "distribute_completed", "delete_started", "delete_completed"}},
		{src, "destination", "destination", []string{"received", "delete_started", "delete_completed"}},
		{edge, "artifactory_release_bundle", "artifactory_release_bundle", []string{"received", "delete_started", "delete_completed"}},
	} {
		path := "/" + tc.in.Name + "-" + tc.domain
		var got []hookDelivery
		eventually(t, tc.in, tc.domain+" webhooks", func() (bool, string) {
			var types []string
			types, got = recv.eventTypes(t, path)
			return slices.Equal(types, tc.want), strings.Join(types, ",")
		})
		for i, d := range got {
			fx, err := deliverytest.For(tc.fixture, tc.want[i])
			if err != nil {
				t.Fatal(err)
			}
			if err := deliverytest.Shape(fx.Payload, []byte(d.body)); err != nil {
				t.Fatalf("%s %s: %v\n%s", tc.domain, tc.want[i], err, d.body)
			}
			if !strings.Contains(d.body, `"release_bundle_name":"app","release_bundle_version":"1"`) {
				t.Errorf("%s %s names another version: %s", tc.domain, tc.want[i], d.body)
			}
		}
	}
	// Nothing arrives after the expected events: each was delivered once.
	time.Sleep(time.Second)
	for _, path := range []string{"/" + src.Name + "-release_bundle", "/" + edge.Name + "-artifactory_release_bundle"} {
		if types, _ := recv.eventTypes(t, path); len(types) != 3 {
			t.Errorf("%s got %v", path, types)
		}
	}
}
