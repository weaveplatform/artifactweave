package delivery

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/weaveplatform/artifactweave/internal/notifications/core/model"
)

// Record is one troubleshooting record in the documented format: one
// event's handling for one subscription, its attempts included [D]
// (Webhooks Troubleshooting, "Webhooks Troubleshooting Data Format").
// Response is absent when no answer arrived [I].
type Record struct {
	Timestamp     int64           `json:"timestamp"`
	ElapsedMillis int64           `json:"elapsed_millis"`
	Errors        []string        `json:"errors"`
	Request       RecordRequest   `json:"request"`
	Response      *RecordResponse `json:"response,omitempty"`
	Event         RecordEvent     `json:"event"`
}

// RecordRequest is the last request sent, its secrets masked.
type RecordRequest struct {
	Method           string            `json:"method"`
	URL              string            `json:"url"`
	Headers          map[string]string `json:"headers"`
	Payload          string            `json:"payload"`
	RetriesAttempted int               `json:"retries_attempted"`
}

// RecordResponse is the last answer received.
type RecordResponse struct {
	Status  int               `json:"status"`
	Headers map[string]string `json:"headers"`
	Body    string            `json:"body"`
}

// RecordEvent is the event handled; Data is its data object as a JSON
// string [D].
type RecordEvent struct {
	ID              string `json:"id"`
	SubscriptionKey string `json:"subscription_key"`
	Domain          string `json:"domain"`
	EventType       string `json:"event_type"`
	Data            string `json:"data"`
	Source          string `json:"source"`
}

// The documented error of an answer the receiver did not accept [D]; the
// prefix also starts a transport or content error's text [I].
const (
	errorPrefix      = "error executing webhook: "
	unexpectedStatus = errorPrefix + "unexpected HTTP response status"
)

func headerMap(h http.Header, mask func(string) string) map[string]string {
	out := make(map[string]string, len(h))
	for name, values := range h {
		out[name] = mask(strings.Join(values, ","))
	}
	return out
}

// handling is the state of one event's handling, from which its record is
// built.
type handling struct {
	key      string
	eventID  string
	facts    Facts
	origin   Origin
	started  time.Time
	attempts int
	errors   []string
	request  Request
	response *Response
	pending  int64
}

func (h handling) pendingID() int64 { return h.pending }

// stored is the troubleshooting record of h as the store keeps it.
func (h handling) stored(now time.Time) model.WebhookDelivery {
	r := h.request
	rec := RecordRequest{
		Method: r.Method, URL: r.Mask(r.URL), Headers: headerMap(r.Header, r.Mask), Payload: r.Mask(string(r.Body)),
		RetriesAttempted: max(0, h.attempts-1),
	}
	if rec.Method == "" {
		rec.Headers = map[string]string{}
	}
	request, _ := json.Marshal(rec)
	var response []byte
	status := 0
	if h.response != nil {
		status = h.response.Status
		response, _ = json.Marshal(RecordResponse{
			Status: h.response.Status, Headers: headerMap(h.response.Header, r.Mask), Body: r.Mask(string(h.response.Body)),
		})
	}
	event, _ := json.Marshal(RecordEvent{
		ID: h.eventID, SubscriptionKey: h.key, Domain: string(h.facts.Domain), EventType: h.facts.EventType,
		Data: string(h.facts.Data), Source: h.origin.Source(),
	})
	errs := h.errors
	if errs == nil {
		errs = []string{}
	}
	return model.WebhookDelivery{
		WebhookKey: h.key, Domain: h.facts.Domain, EventID: h.eventID, EventType: h.facts.EventType,
		AttemptedAt: h.started, Status: status, Elapsed: now.Sub(h.started), Errors: errs,
		Request: request, Response: response, Event: event,
	}
}

// RecordOf is the documented record of a stored one.
func RecordOf(d model.WebhookDelivery) Record {
	r := Record{
		Timestamp: d.AttemptedAt.UnixMilli(), ElapsedMillis: d.Elapsed.Milliseconds(), Errors: d.Errors,
	}
	if r.Errors == nil {
		r.Errors = []string{}
	}
	_ = json.Unmarshal(d.Request, &r.Request)
	_ = json.Unmarshal(d.Event, &r.Event)
	if len(d.Response) > 0 {
		r.Response = &RecordResponse{}
		_ = json.Unmarshal(d.Response, r.Response)
	}
	return r
}
