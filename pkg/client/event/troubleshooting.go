package event

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

// TroubleshootingRecord is one record of the streamWebhookTroubleshooting
// answer: the handling of one event for one subscription, its retries
// included. It is written by hand because api/oapi-client-event-overlay.yaml
// removes the 200 schema it mirrors, so oapi-codegen generates no type for
// it; its fields follow that schema in api/src/event/paths-webhooks.yaml.
type TroubleshootingRecord struct {
	// Timestamp is when the attempt was made, as Unix time in milliseconds.
	Timestamp *int64 `json:"timestamp,omitempty"`
	// ElapsedMillis is how long the attempt took, in milliseconds.
	ElapsedMillis *int `json:"elapsed_millis,omitempty"`
	// Errors are those met during the attempt; empty on success.
	Errors *[]string `json:"errors,omitempty"`
	// Event is the event that was delivered.
	Event *TroubleshootingEvent `json:"event,omitempty"`
	// Request is the outgoing request, with secrets masked.
	Request *TroubleshootingRequest `json:"request,omitempty"`
	// Response is the receiver's answer; absent when no response arrived.
	Response *TroubleshootingResponse `json:"response,omitempty"`
}

// TroubleshootingEvent is the event of a TroubleshootingRecord.
type TroubleshootingEvent struct {
	// Data is the event payload, serialised as a JSON string.
	Data *string `json:"data,omitempty"`
	// Domain is the event domain.
	Domain *string `json:"domain,omitempty"`
	// EventType is the event type.
	EventType *string `json:"event_type,omitempty"`
	// Id identifies the event; retries of one event share it.
	Id *string `json:"id,omitempty"` //nolint:revive // the generated models' spelling
	// Source is the service that raised the event.
	Source *string `json:"source,omitempty"`
	// SubscriptionKey is the subscription that delivered it.
	SubscriptionKey *string `json:"subscription_key,omitempty"`
}

// TroubleshootingRequest is the outgoing request of a TroubleshootingRecord.
type TroubleshootingRequest struct {
	// Headers are the request headers, secret-bearing values masked.
	Headers *map[string]string `json:"headers,omitempty"`
	// Method is the HTTP method.
	Method *string `json:"method,omitempty"`
	// Payload is the rendered request body.
	Payload *string `json:"payload,omitempty"`
	// RetriesAttempted is the number of retries before this attempt.
	RetriesAttempted *int `json:"retries_attempted,omitempty"`
	// Url is the target URL.
	Url *string `json:"url,omitempty"` //nolint:revive // the generated models' spelling
}

// TroubleshootingResponse is the receiver's answer in a TroubleshootingRecord.
type TroubleshootingResponse struct {
	// Body is what the receiver returned, as text, truncated to 4 KiB.
	Body *string `json:"body,omitempty"`
	// Headers are the response headers.
	Headers *map[string]string `json:"headers,omitempty"`
	// Status is the HTTP status code the receiver returned.
	Status *int `json:"status,omitempty"`
}

// ReadTroubleshootingRecords decodes a streamWebhookTroubleshooting answer:
// zero or more records, one JSON object per line. The body is not one JSON
// value, so json.Unmarshal would fail on an empty stream and on two or more
// records. r is read to its end, so pass it a bounded fetch (start with end
// or count); a live stream ends only when its connection does.
func ReadTroubleshootingRecords(r io.Reader) ([]TroubleshootingRecord, error) {
	var records []TroubleshootingRecord
	dec := json.NewDecoder(r)
	for {
		var record TroubleshootingRecord
		err := dec.Decode(&record)
		if errors.Is(err, io.EOF) {
			return records, nil
		}
		if err != nil {
			return records, fmt.Errorf("troubleshooting record %d: %w", len(records)+1, err)
		}
		records = append(records, record)
	}
}

// Records is ReadTroubleshootingRecords over the answer's Body.
func (r StreamWebhookTroubleshootingResponse) Records() ([]TroubleshootingRecord, error) {
	return ReadTroubleshootingRecords(bytes.NewReader(r.Body))
}
