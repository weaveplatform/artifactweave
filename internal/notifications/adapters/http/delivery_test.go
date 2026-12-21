package notificationshttp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/notifications/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/notifications/core/delivery"
	"github.com/weaveplatform/artifactweave/internal/notifications/core/model"
	"github.com/weaveplatform/artifactweave/internal/notifications/core/webhook"
	eventgen "github.com/weaveplatform/artifactweave/internal/platform/gen/event"
	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
	"github.com/weaveplatform/artifactweave/internal/platform/tx/memtx"
	eventclient "github.com/weaveplatform/artifactweave/pkg/client/event"
)

type fakeTester struct {
	err  error
	sent []model.WebhookSubscription
}

func (f *fakeTester) Test(_ context.Context, w model.WebhookSubscription, _ outbox.Actor) error {
	f.sent = append(f.sent, w)
	return f.err
}

// projectPolicy refuses the "hidden" project.
type projectPolicy struct{}

func (projectPolicy) Any() bool                     { return true }
func (projectPolicy) Allows(project, _ string) bool { return project != "hidden" }

type deliveryHarness struct {
	t      *testing.T
	store  *inmem.Store
	tester *fakeTester
	router http.Handler
	scopes []kernel.ScopeActions
	err    error
}

func newDeliveryHarness(t *testing.T) *deliveryHarness {
	h := &deliveryHarness{t: t, store: inmem.New(memtx.New()), tester: &fakeTester{}}
	h.router = subscriptionRouter(webhook.Administration{
		Service: webhook.Service{Store: h.store},
		Authorize: func(_ context.Context, scope kernel.ScopeActions) (webhook.Policy, error) {
			h.scopes = append(h.scopes, scope)
			return projectPolicy{}, h.err
		},
		Tester:          h.tester,
		Troubleshooting: true,
	})
	return h
}

func (h *deliveryHarness) do(method, path, contentType, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "/event/api/v1/"+path, strings.NewReader(body)).WithContext(h.t.Context())
	if contentType != "" {
		r.Header.Set("Content-Type", contentType)
	}
	w := httptest.NewRecorder()
	h.router.ServeHTTP(w, r)
	return w
}

func (h *deliveryHarness) want(w *httptest.ResponseRecorder, status int) {
	h.t.Helper()
	if w.Code != status {
		h.t.Fatalf("status %d, want %d: %s", w.Code, status, w.Body.String())
	}
}

const testBody = `{"key":"probe","enabled":true,"event_filter":{"domain":"artifact","event_types":["deployed"],"criteria":{"anyLocal":true}},"handlers":[{"handler_type":"webhook","url":"https://receiver.example/hook","secret":"s"}]}`

func TestAccWebhookTestEndpoint(t *testing.T) {
	h := newDeliveryHarness(t)
	h.want(h.do(http.MethodPost, "subscriptions/test", "application/json", testBody), http.StatusOK)
	if len(h.tester.sent) != 1 || h.tester.sent[0].Handlers[0].Secret != "s" || h.scopes[0] != kernel.ScopeExecute {
		t.Fatalf("sent %+v with scopes %v", h.tester.sent, h.scopes)
	}
	if _, err := h.store.Webhooks().Get(t.Context(), "probe"); err == nil {
		t.Fatal("a test stored its subscription")
	}
	h.tester.err = &delivery.TestFailure{Reason: "the receiver answered 503"}
	w := h.do(http.MethodPost, "subscriptions/test", "application/json", testBody)
	h.want(w, http.StatusBadRequest)
	if !strings.Contains(w.Body.String(), "test delivery failed: the receiver answered 503") {
		t.Errorf("failure body %s", w.Body.String())
	}
	h.want(h.do(http.MethodPost, "subscriptions/test", "application/json", strings.Replace(testBody, `"deployed"`, `"pushed"`, 1)),
		http.StatusBadRequest)
	h.want(h.do(http.MethodPost, "subscriptions/test", "application/json",
		strings.Replace(testBody, `"enabled":true`, `"enabled":true,"project_key":"hidden"`, 1)), http.StatusForbidden)
	h.err = kernel.ErrBadCredentials
	h.want(h.do(http.MethodPost, "subscriptions/test", "application/json", testBody), http.StatusUnauthorized)
}

func TestAccWebhookSecretUpdate(t *testing.T) {
	h := newDeliveryHarness(t)
	custom := `{"key":"cc","enabled":true,"event_filter":{"domain":"artifact","event_types":["deployed"],"criteria":{"anyLocal":true}},"handlers":[{"handler_type":"custom-webhook","url":"https://receiver.example/{{.secrets.token}}","secrets":[{"name":"token","value":"old"},{"name":"other","value":"keep"}]}]}`
	h.want(h.do(http.MethodPost, "subscriptions", "application/json", custom), http.StatusCreated)
	h.want(h.do(http.MethodPost, "subscriptions", "application/json", testBody), http.StatusCreated)
	w := h.do(http.MethodPut, "subscriptions/cc/secrets/token", "text/plain", "new-value")
	h.want(w, http.StatusNoContent)
	if w.Body.Len() != 0 {
		t.Errorf("204 with a body %q", w.Body.String())
	}
	stored, err := h.store.Webhooks().Get(t.Context(), "cc")
	if err != nil || stored.Handlers[0].Secrets[0].Value != "new-value" || stored.Handlers[0].Secrets[1].Value != "keep" {
		t.Fatalf("stored %+v, %v", stored.Handlers, err)
	}
	h.want(h.do(http.MethodPut, "subscriptions/cc/secrets/nope", "text/plain", "v"), http.StatusNotFound)
	h.want(h.do(http.MethodPut, "subscriptions/none/secrets/token", "text/plain", "v"), http.StatusNotFound)
	h.want(h.do(http.MethodPut, "subscriptions/probe/secrets/token", "text/plain", "v"), http.StatusBadRequest)
	h.want(h.do(http.MethodPut, "subscriptions/cc/secrets/token", "text/plain", strings.Repeat("v", delivery.MaxSecretBytes)),
		http.StatusBadRequest)
}

func (h *deliveryHarness) record(key, url string, minute int) {
	h.t.Helper()
	req, _ := json.Marshal(delivery.RecordRequest{Method: "POST", URL: url, Headers: map[string]string{}})
	_, err := h.store.Webhooks().AddDelivery(h.t.Context(), model.WebhookDelivery{
		WebhookKey: key, Domain: model.DomainArtifact, EventID: "E", EventType: "deployed",
		AttemptedAt: time.UnixMilli(int64(minute) * 60000), Status: 500, Errors: []string{"boom"}, Request: req,
		Event: []byte(`{"id":"E","subscription_key":"` + key + `"}`),
	})
	if err != nil {
		h.t.Fatal(err)
	}
}

func lines(body string) []map[string]any {
	var out []map[string]any
	for line := range strings.SplitSeq(strings.TrimSpace(body), "\n") {
		if line == "" {
			continue
		}
		var v map[string]any
		_ = json.Unmarshal([]byte(line), &v)
		out = append(out, v)
	}
	return out
}

func TestAccWebhookTroubleshootingFetch(t *testing.T) {
	h := newDeliveryHarness(t)
	h.want(h.do(http.MethodPost, "subscriptions", "application/json", testBody), http.StatusCreated)
	hidden := strings.Replace(strings.Replace(testBody, `"probe"`, `"hid"`, 1), `"enabled":true`, `"enabled":true,"project_key":"hidden"`, 1)
	h.err = nil
	if err := h.store.Webhooks().Create(t.Context(), model.WebhookSubscription{
		Key: "hid", ProjectKey: "hidden", Domain: model.DomainArtifact,
	}); err != nil {
		t.Fatal(err, hidden)
	}
	h.record("probe", "https://hooks.github.com/a", 1)
	h.record("probe", "https://other.example/b", 2)
	h.record("hid", "https://hooks.github.com/c", 3)
	h.record("probe", "https://hooks.github.com/d", 4)

	w := h.do(http.MethodGet, "troubleshooting?start=0&count=10", "", "")
	h.want(w, http.StatusOK)
	got := lines(w.Body.String())
	if len(got) != 3 || w.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("records %v (%s)", got, w.Header().Get("Content-Type"))
	}
	if got[0]["timestamp"] != float64(60000) || got[0]["errors"].([]any)[0] != "boom" {
		t.Errorf("first record %v", got[0])
	}
	if got := lines(h.do(http.MethodGet, "troubleshooting?start=0&count=10&target=github.com", "", "").Body.String()); len(got) != 2 {
		t.Errorf("target filter %v", got)
	}
	if got := lines(h.do(http.MethodGet, "troubleshooting?start=0&count=1", "", "").Body.String()); len(got) != 1 {
		t.Errorf("count %v", got)
	}
	if got := lines(h.do(http.MethodGet, "troubleshooting?start=120000&end=240000", "", "").Body.String()); len(got) != 1 {
		t.Errorf("window %v", got)
	}
	if got := lines(h.do(http.MethodGet, "troubleshooting?start=0&end=999999999&subscription=hid", "", "").Body.String()); len(got) != 0 {
		t.Errorf("a hidden project's records %v", got)
	}
	h.want(h.do(http.MethodGet, "troubleshooting?end=5", "", ""), http.StatusBadRequest)
	h.want(h.do(http.MethodGet, "troubleshooting?count=5", "", ""), http.StatusBadRequest)
	h.want(h.do(http.MethodGet, "troubleshooting?start=0&count=0", "", ""), http.StatusBadRequest)
	h.err = kernel.ErrForbidden
	h.want(h.do(http.MethodGet, "troubleshooting?start=0&count=1", "", ""), http.StatusForbidden)
	if h.scopes[len(h.scopes)-1] != kernel.ScopeRead {
		t.Errorf("scopes %v", h.scopes)
	}
}

// The generated event client reads a bounded troubleshooting fetch of 0, 1
// and 2 stored records, one JSON record per line, and gives every record
// back (#2597).
func TestAccWebhookTroubleshootingThroughGeneratedClient(t *testing.T) {
	for _, n := range []int{0, 1, 2} {
		t.Run(fmt.Sprintf("%d records", n), func(t *testing.T) {
			h := newDeliveryHarness(t)
			h.want(h.do(http.MethodPost, "subscriptions", "application/json", testBody), http.StatusCreated)
			for i := range n {
				h.record("probe", fmt.Sprintf("https://hooks.example/%d", i), i+1)
			}
			server := httptest.NewServer(h.router)
			t.Cleanup(server.Close)
			client, err := eventclient.NewClientWithResponses(server.URL+"/event", eventclient.WithHTTPClient(server.Client()))
			if err != nil {
				t.Fatal(err)
			}
			start, count := int64(0), 10
			res, err := client.StreamWebhookTroubleshootingWithResponse(t.Context(),
				&eventclient.StreamWebhookTroubleshootingParams{Start: &start, Count: &count})
			if err != nil {
				t.Fatalf("the generated client failed: %v", err)
			}
			if res.StatusCode() != http.StatusOK || res.HTTPResponse.Header.Get("Content-Type") != "application/json" {
				t.Fatalf("%d %s: %s", res.StatusCode(), res.HTTPResponse.Header.Get("Content-Type"), res.Body)
			}
			records, err := res.Records()
			if err != nil {
				t.Fatal(err)
			}
			if len(records) != n {
				t.Fatalf("%d records, want %d: %s", len(records), n, res.Body)
			}
			for i, r := range records {
				if r.Timestamp == nil || *r.Timestamp != int64(i+1)*60000 || r.Request == nil || r.Request.Url == nil ||
					*r.Request.Url != fmt.Sprintf("https://hooks.example/%d", i) {
					t.Errorf("record %d: %s", i, res.Body)
				}
			}
			// The client's record type is written by hand; a field the
			// server sends and the type lacks fails here.
			dec := json.NewDecoder(bytes.NewReader(res.Body))
			dec.DisallowUnknownFields()
			for dec.More() {
				var r eventclient.TroubleshootingRecord
				if err := dec.Decode(&r); err != nil {
					t.Fatalf("the client's record type: %v", err)
				}
			}
		})
	}
}

func TestAccWebhookTroubleshootingStreamsLive(t *testing.T) {
	h := newDeliveryHarness(t)
	h.want(h.do(http.MethodPost, "subscriptions", "application/json", testBody), http.StatusCreated)
	h.record("probe", "https://hooks.example/old", 1)
	srv := httptest.NewServer(h.router)
	t.Cleanup(srv.Close)
	for _, c := range []struct {
		query string
		first string
	}{
		{"start=0", "/old"},
		{"", "/new-live"},
	} {
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/event/api/v1/troubleshooting?"+c.query, nil)
		res, err := srv.Client().Do(req)
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		// The live mode reads its starting point before the request
		// returns; a record added now arrives on the next poll.
		h.record("probe", "https://hooks.example"+c.first, 9)
		scanner := bufio.NewScanner(res.Body)
		if !scanner.Scan() || !strings.Contains(scanner.Text(), c.first) {
			t.Errorf("%q: first line %q", c.query, scanner.Text())
		}
		cancel()
		_ = res.Body.Close()
	}
}

func TestUnitWebhookDeliveryRoutesWithoutAStore(t *testing.T) {
	api := SubscriptionsAPI{}
	ctx := t.Context()
	if _, err := api.TestWebhookSubscription(ctx, eventgen.TestWebhookSubscriptionRequestObject{}); err == nil {
		t.Error("test without a store")
	}
	if _, err := api.UpdateWebhookSubscriptionSecret(ctx, eventgen.UpdateWebhookSubscriptionSecretRequestObject{}); err == nil {
		t.Error("secret without a store")
	}
	if _, err := api.StreamWebhookTroubleshooting(ctx, eventgen.StreamWebhookTroubleshootingRequestObject{}); err == nil {
		t.Error("troubleshooting without a store")
	}
	api.Subscriptions.Service.Store = inmem.New(memtx.New())
	if _, err := api.UpdateWebhookSubscriptionSecret(ctx, eventgen.UpdateWebhookSubscriptionSecretRequestObject{Key: "cc", Name: "token"}); err == nil {
		t.Error("secret without a body")
	}
	if _, err := api.TestWebhookSubscription(ctx, eventgen.TestWebhookSubscriptionRequestObject{}); err == nil {
		t.Error("test without a body")
	}
}

// A HEAD of the live stream answers the GET's status and ends at once.
func TestUnitWebhookTroubleshootingHeadEnds(t *testing.T) {
	h := newDeliveryHarness(t)
	h.want(h.do(http.MethodPost, "subscriptions", "application/json", testBody), http.StatusCreated)
	h.record("probe", "https://hooks.example/x", 1)
	api := SubscriptionsAPI{Subscriptions: webhook.Administration{
		Service: webhook.Service{Store: h.store},
		Authorize: func(context.Context, kernel.ScopeActions) (webhook.Policy, error) {
			return projectPolicy{}, nil
		},
		Troubleshooting: true,
	}}
	handler := Middleware(func(ctx context.Context, w http.ResponseWriter, _ *http.Request, req any) (any, error) {
		res, err := api.StreamWebhookTroubleshooting(ctx, req.(eventgen.StreamWebhookTroubleshootingRequestObject))
		if err != nil {
			return nil, err
		}
		return nil, res.VisitStreamWebhookTroubleshootingResponse(w)
	}, "StreamWebhookTroubleshooting")
	zero := int64(0)
	for _, req := range []eventgen.StreamWebhookTroubleshootingRequestObject{{}, {Params: eventgen.StreamWebhookTroubleshootingParams{Start: &zero}}} {
		rec := httptest.NewRecorder()
		done := make(chan error, 1)
		go func() {
			_, err := handler(t.Context(), rec, httptest.NewRequest(http.MethodHead, "/", nil), req)
			done <- err
		}()
		select {
		case err := <-done:
			if err != nil || rec.Code != http.StatusOK || rec.Body.Len() != 0 || rec.Header().Get("Content-Type") != "application/json" {
				t.Fatalf("HEAD %d %q %v", rec.Code, rec.Body.String(), err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("a HEAD of the live stream did not end")
		}
	}
	other := Middleware(func(ctx context.Context, _ http.ResponseWriter, _ *http.Request, _ any) (any, error) {
		if ctx.Value(headKey{}) != nil {
			t.Error("another operation saw the HEAD mark")
		}
		return nil, nil
	}, "GetWebhookSubscriptions")
	_, _ = other(t.Context(), httptest.NewRecorder(), httptest.NewRequest(http.MethodHead, "/", nil), nil)
}

// With troubleshooting off every mode answers 200 with no record and
// ends, the live stream included, and a refused caller still gets 403.
func TestAccWebhookTroubleshootingOff(t *testing.T) {
	h := newDeliveryHarness(t)
	h.want(h.do(http.MethodPost, "subscriptions", "application/json", testBody), http.StatusCreated)
	h.record("probe", "https://hooks.example/x", 1)
	h.router = subscriptionRouter(webhook.Administration{
		Service: webhook.Service{Store: h.store},
		Authorize: func(context.Context, kernel.ScopeActions) (webhook.Policy, error) {
			return projectPolicy{}, h.err
		},
	})
	for _, query := range []string{"", "?start=0", "?start=0&count=5"} {
		done := make(chan *httptest.ResponseRecorder, 1)
		go func() { done <- h.do(http.MethodGet, "troubleshooting"+query, "", "") }()
		select {
		case w := <-done:
			if w.Code != http.StatusOK || w.Body.Len() != 0 {
				t.Errorf("%q: %d %q", query, w.Code, w.Body.String())
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%q: the stream did not end with troubleshooting off", query)
		}
	}
	h.err = kernel.ErrForbidden
	h.want(h.do(http.MethodGet, "troubleshooting?start=0", "", ""), http.StatusForbidden)
}
