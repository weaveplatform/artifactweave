package acceptance

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/cucumber/godog"
	"github.com/go-chi/chi/v5"

	"github.com/weaveplatform/artifactweave/internal/notifications/core/delivery/deliverytest"
)

// registerWebhooks adds the steps of webhooks.feature (OBS-04, #1769): a
// chi receiver the registry delivers to, scripted answers per path, and
// checks of what it received against the documented payload fixtures and
// the X-JFrog-Event-Auth contract, plus reads of the troubleshooting
// records.
func (w *world) registerWebhooks(sc *godog.ScenarioContext) {
	sc.Step(`^a webhook receiver is running$`, w.startWebhookReceiver)
	sc.Step(`^the webhook receiver answers (\d+) on "([^"]*)"$`, w.webhookAnswers)
	sc.Step(`^the webhook receiver answers (\d+) to the first (\d+) requests? on "([^"]*)"$`, w.webhookAnswersFirst)
	sc.Step(`^within (\d+) seconds the webhook receiver has (\d+) requests? on "([^"]*)"$`, w.webhookEventually)
	sc.Step(`^after (\d+) seconds the webhook receiver still has (\d+) requests? on "([^"]*)"$`, w.webhookStill)
	sc.Step(`^the webhook receiver has (\d+) requests? on "([^"]*)"$`, w.webhookCount)
	sc.Step(`^I read webhook request (\d+) on "([^"]*)"$`, w.readWebhookRequest)
	sc.Step(`^the webhook request is an? "([^"]*)" "([^"]*)" event of the documented shape$`, w.webhookShape)
	sc.Step(`^the webhook request is signed with the secret "([^"]*)"$`, w.webhookSigned)
	sc.Step(`^the webhook request carries the secret "([^"]*)" unsigned$`, w.webhookPlainSecret)
	sc.Step(`^the webhook request has no "([^"]*)" header$`, w.webhookHeaderAbsent)
	sc.Step(`^the webhook request has header "([^"]*)" set to "([^"]*)"$`, w.webhookHeaderIs)
	sc.Step(`^the webhook request was sent with method "([^"]*)"$`, w.webhookMethod)
	sc.Step(`^the webhook request body contains "([^"]*)"$`, w.webhookBodyContains)
	sc.Step(`^webhook requests (\d+) and (\d+) on "([^"]*)" have the same body$`, w.webhookSameBody)
	sc.Step(`^within (\d+) seconds subscription "([^"]*)" has (\d+) troubleshooting records? with status (\d+)$`,
		w.troubleshootingEventually)
	sc.Step(`^subscription "([^"]*)" has no troubleshooting record$`, w.troubleshootingNone)
}

// webhookRequest is one request the receiver got.
type webhookRequest struct {
	method string
	header http.Header
	body   []byte
}

// webhookReceiver answers 200 unless a step scripted another status for
// the path; a 3xx carries a Location of /followed on the receiver, so a
// followed redirect would show there.
type webhookReceiver struct {
	srv    *http.Server
	origin string
	mu     sync.Mutex
	always map[string]int
	first  map[string][]int
	got    map[string][]webhookRequest
	// read is the request the last "I read webhook request" chose.
	read *webhookRequest
}

// startWebhookReceiver listens on loopback, which the registry reaches
// only with webhooks.allow_private_targets set, as the feature's
// Background does; its origin is {receiver}.
func (w *world) startWebhookReceiver() error {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return fmt.Errorf("listen: %w", err)
	}
	rc := &webhookReceiver{
		origin: "http://" + l.Addr().String(),
		always: map[string]int{}, first: map[string][]int{}, got: map[string][]webhookRequest{},
	}
	r := chi.NewRouter()
	r.HandleFunc("/*", func(rw http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(req.Body)
		p := req.URL.Path
		rc.mu.Lock()
		rc.got[p] = append(rc.got[p], webhookRequest{method: req.Method, header: req.Header.Clone(), body: body})
		status := http.StatusOK
		if s, ok := rc.always[p]; ok {
			status = s
		}
		if q := rc.first[p]; len(q) > 0 {
			status, rc.first[p] = q[0], q[1:]
		}
		rc.mu.Unlock()
		if status >= 300 && status < 400 {
			rw.Header().Set("Location", rc.origin+"/followed")
		}
		rw.WriteHeader(status)
	})
	rc.srv = &http.Server{Handler: r, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = rc.srv.Serve(l) }()
	w.webhooks = rc
	if w.vars == nil {
		w.vars = map[string]string{}
	}
	w.vars["receiver"] = rc.origin
	w.closers = append(w.closers, func() { _ = rc.srv.Close() })
	return nil
}

func (w *world) receiver() (*webhookReceiver, error) {
	if w.webhooks == nil {
		return nil, fmt.Errorf("no webhook receiver is running")
	}
	return w.webhooks, nil
}

func (w *world) webhookAnswers(status int, path string) error {
	rc, err := w.receiver()
	if err != nil {
		return err
	}
	rc.mu.Lock()
	defer rc.mu.Unlock()
	rc.always[path] = status
	return nil
}

func (w *world) webhookAnswersFirst(status, n int, path string) error {
	rc, err := w.receiver()
	if err != nil {
		return err
	}
	rc.mu.Lock()
	defer rc.mu.Unlock()
	for range n {
		rc.first[path] = append(rc.first[path], status)
	}
	return nil
}

func (rc *webhookReceiver) requests(path string) []webhookRequest {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	return append([]webhookRequest(nil), rc.got[path]...)
}

func (w *world) webhookEventually(seconds, n int, path string) error {
	rc, err := w.receiver()
	if err != nil {
		return err
	}
	deadline := time.Now().Add(time.Duration(seconds) * time.Second)
	for {
		got := len(rc.requests(path))
		if got >= n {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%s got %d requests in %d seconds, want %d", path, got, seconds, n)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// webhookStill waits and then counts exactly, so a retry, a repeat or a
// followed redirect that came late shows.
func (w *world) webhookStill(seconds, n int, path string) error {
	rc, err := w.receiver()
	if err != nil {
		return err
	}
	time.Sleep(time.Duration(seconds) * time.Second)
	if got := len(rc.requests(path)); got != n {
		return fmt.Errorf("%s got %d requests, want %d", path, got, n)
	}
	return nil
}

func (w *world) webhookCount(n int, path string) error { return w.webhookStill(0, n, path) }

// readWebhookRequest chooses request n (from 1) on path for the steps
// after it, and makes its body the one the JSON field steps read.
func (w *world) readWebhookRequest(n int, path string) error {
	rc, err := w.receiver()
	if err != nil {
		return err
	}
	got := rc.requests(path)
	if n < 1 || n > len(got) {
		return fmt.Errorf("%s has %d requests, not a request %d", path, len(got), n)
	}
	rc.read = &got[n-1]
	w.body, w.header = rc.read.body, rc.read.header
	return nil
}

func (w *world) readRequest() (*webhookRequest, error) {
	rc, err := w.receiver()
	if err != nil {
		return nil, err
	}
	if rc.read == nil {
		return nil, fmt.Errorf("no webhook request was read")
	}
	return rc.read, nil
}

// webhookShape checks the envelope's domain and event type and the body's
// shape against the domain's documented fixture: the same keys in the
// same order and the same JSON types.
func (w *world) webhookShape(domain, eventType string) error {
	r, err := w.readRequest()
	if err != nil {
		return err
	}
	var env struct {
		Domain    string `json:"domain"`
		EventType string `json:"event_type"`
	}
	if err := json.Unmarshal(r.body, &env); err != nil {
		return fmt.Errorf("the webhook body is not JSON: %w: %s", err, r.body)
	}
	if env.Domain != domain || env.EventType != eventType {
		return fmt.Errorf("the webhook is %s %s, want %s %s", env.Domain, env.EventType, domain, eventType)
	}
	fx, err := deliverytest.For(domain, eventType)
	if err != nil {
		return err
	}
	if err := deliverytest.Shape(fx.Payload, r.body); err != nil {
		return fmt.Errorf("%w: %s", err, r.body)
	}
	return nil
}

func (w *world) webhookSigned(secret string) error {
	return w.webhookAuth(secret, true)
}

func (w *world) webhookPlainSecret(secret string) error {
	return w.webhookAuth(secret, false)
}

func (w *world) webhookAuth(secret string, signed bool) error {
	r, err := w.readRequest()
	if err != nil {
		return err
	}
	got := r.header.Get("X-JFrog-Event-Auth")
	if err := deliverytest.Verify(secret, r.body, got, signed); err != nil {
		return fmt.Errorf("X-JFrog-Event-Auth %q: %w", got, err)
	}
	return nil
}

func (w *world) webhookHeaderAbsent(name string) error {
	r, err := w.readRequest()
	if err != nil {
		return err
	}
	if v := r.header.Values(name); len(v) != 0 {
		return fmt.Errorf("the webhook request has %s %q", name, v)
	}
	return nil
}

func (w *world) webhookHeaderIs(name, want string) error {
	r, err := w.readRequest()
	if err != nil {
		return err
	}
	if got := r.header.Get(name); got != want {
		return fmt.Errorf("%s is %q, want %q", name, got, want)
	}
	return nil
}

func (w *world) webhookMethod(want string) error {
	r, err := w.readRequest()
	if err != nil {
		return err
	}
	if r.method != want {
		return fmt.Errorf("the webhook request was a %s, want %s", r.method, want)
	}
	return nil
}

func (w *world) webhookBodyContains(want string) error {
	r, err := w.readRequest()
	if err != nil {
		return err
	}
	if !strings.Contains(string(r.body), w.expand(want)) {
		return fmt.Errorf("the webhook body lacks %q: %s", want, r.body)
	}
	return nil
}

// webhookSameBody checks that a retry sent the document it first sent.
func (w *world) webhookSameBody(a, b int, path string) error {
	rc, err := w.receiver()
	if err != nil {
		return err
	}
	got := rc.requests(path)
	if a < 1 || b < 1 || a > len(got) || b > len(got) {
		return fmt.Errorf("%s has %d requests", path, len(got))
	}
	if string(got[a-1].body) != string(got[b-1].body) {
		return fmt.Errorf("requests %d and %d differ:\n%s\n%s", a, b, got[a-1].body, got[b-1].body)
	}
	return nil
}

// troubleshootingRecords reads the stored records of subscription, which
// are JSON objects, one per line.
func (w *world) troubleshootingRecords(subscription string) ([]map[string]any, error) {
	if err := w.getAsAdmin("/event/api/v1/troubleshooting?subscription=" + subscription + "&start=0&count=50"); err != nil {
		return nil, err
	}
	if w.status != http.StatusOK {
		return nil, fmt.Errorf("troubleshooting answered %d: %s", w.status, w.body)
	}
	var out []map[string]any
	for line := range strings.SplitSeq(strings.TrimSpace(string(w.body)), "\n") {
		if line == "" {
			continue
		}
		var v map[string]any
		if err := json.Unmarshal([]byte(line), &v); err != nil {
			return nil, fmt.Errorf("a troubleshooting record is not JSON: %w: %s", err, line)
		}
		out = append(out, v)
	}
	return out, nil
}

// troubleshootingEventually waits for subscription's records, since one is
// written after the receiver has answered.
func (w *world) troubleshootingEventually(seconds int, subscription string, n, status int) error {
	deadline := time.Now().Add(time.Duration(seconds) * time.Second)
	for {
		records, err := w.troubleshootingRecords(subscription)
		if err != nil {
			return err
		}
		if len(records) == n {
			for _, r := range records {
				resp, _ := r["response"].(map[string]any)
				event, _ := r["event"].(map[string]any)
				if got, _ := resp["status"].(float64); int(got) != status || event["subscription_key"] != subscription {
					return fmt.Errorf("record %v, want status %d of %s", r, status, subscription)
				}
			}
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%s has %d troubleshooting records, want %d: %s", subscription, len(records), n, w.body)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func (w *world) troubleshootingNone(subscription string) error {
	records, err := w.troubleshootingRecords(subscription)
	if err != nil {
		return err
	}
	if len(records) != 0 {
		return fmt.Errorf("%s has troubleshooting records %v", subscription, records)
	}
	return nil
}
