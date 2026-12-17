package notificationshttp

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/weaveplatform/artifactweave/internal/notifications/core/delivery"
	"github.com/weaveplatform/artifactweave/internal/notifications/core/model"
	"github.com/weaveplatform/artifactweave/internal/notifications/core/webhook"
	eventgen "github.com/weaveplatform/artifactweave/internal/platform/gen/event"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

// TestWebhookSubscription answers 200 when the receiver accepted the sample
// event with a 2xx status, and 400 otherwise (owner decision 6).
func (s SubscriptionsAPI) TestWebhookSubscription(
	ctx context.Context,
	req eventgen.TestWebhookSubscriptionRequestObject,
) (eventgen.TestWebhookSubscriptionResponseObject, error) {
	if s.Subscriptions.Service.Store == nil {
		return nil, apierror.ErrNotImplemented
	}
	in, err := createInput(req.Body)
	if err != nil {
		return nil, subscriptionError(ctx, err)
	}
	err = s.Subscriptions.Test(ctx, in)
	var failure *delivery.TestFailure
	if errors.As(err, &failure) {
		return nil, apierror.New(http.StatusBadRequest, failure.Error())
	}
	if err != nil {
		return nil, subscriptionError(ctx, err)
	}
	return eventgen.TestWebhookSubscription200Response{}, nil
}

// UpdateWebhookSubscriptionSecret replaces one named secret's value.
func (s SubscriptionsAPI) UpdateWebhookSubscriptionSecret(
	ctx context.Context,
	req eventgen.UpdateWebhookSubscriptionSecretRequestObject,
) (eventgen.UpdateWebhookSubscriptionSecretResponseObject, error) {
	if s.Subscriptions.Service.Store == nil {
		return nil, apierror.ErrNotImplemented
	}
	if req.Body == nil {
		return nil, apierror.New(http.StatusBadRequest, "a secret value is required")
	}
	if err := s.Subscriptions.SetSecret(ctx, req.Key, req.Name, *req.Body); err != nil {
		return nil, subscriptionError(ctx, err)
	}
	return eventgen.UpdateWebhookSubscriptionSecret204Response{}, nil
}

// pollEvery is how often a live troubleshooting stream reads new records.
const pollEvery = time.Second

// headKey marks a HEAD of the troubleshooting stream.
type headKey struct{}

// Middleware tells StreamWebhookTroubleshooting that a request is a HEAD,
// which the strict handler does not pass on. A HEAD answers the GET's
// status and headers and ends, where the GET of a live stream would hold
// the connection open until the client leaves.
func Middleware(f eventgen.StrictHandlerFunc, operationID string) eventgen.StrictHandlerFunc {
	if operationID != "StreamWebhookTroubleshooting" {
		return f
	}
	return func(ctx context.Context, w http.ResponseWriter, r *http.Request, req any) (any, error) {
		if r.Method == http.MethodHead {
			ctx = context.WithValue(ctx, headKey{}, true)
		}
		return f(ctx, w, r, req)
	}
}

// StreamWebhookTroubleshooting answers the documented three modes: no
// start streams new records live; start alone sends the stored records
// from start and then streams; start with end or count sends the matching
// stored records and ends [D].
func (s SubscriptionsAPI) StreamWebhookTroubleshooting(
	ctx context.Context,
	req eventgen.StreamWebhookTroubleshootingRequestObject,
) (eventgen.StreamWebhookTroubleshootingResponseObject, error) {
	if s.Subscriptions.Service.Store == nil {
		return nil, apierror.ErrNotImplemented
	}
	p := req.Params
	if p.Start == nil && (p.End != nil || p.Count != nil) {
		return nil, apierror.New(http.StatusBadRequest, "end and count require start")
	}
	if p.Count != nil && *p.Count < 1 {
		return nil, apierror.New(http.StatusBadRequest, "count must be at least 1")
	}
	q := webhook.RecordQuery{Subscription: httpkit.Deref(p.Subscription), Target: httpkit.Deref(p.Target)}
	if p.Start != nil && *p.Start > 0 {
		q.From = time.UnixMilli(*p.Start)
	}
	if p.End != nil {
		q.To = time.UnixMilli(*p.End)
	}
	if p.Count != nil {
		q.Limit = *p.Count
	}
	// The first read authorizes before any byte is written, so a refused
	// caller gets 401 or 403, not an empty 200 stream.
	first, last, err := s.Subscriptions.Records(ctx, q)
	if err != nil {
		return nil, subscriptionError(ctx, err)
	}
	if p.Start == nil {
		// Live only: what is already stored is not sent.
		first = nil
	}
	live := p.Start == nil || p.End == nil && p.Count == nil
	// With troubleshooting off no record will arrive, so a live stream
	// ends at once with none [I].
	if head, _ := ctx.Value(headKey{}).(bool); head || !s.Subscriptions.Troubleshooting {
		first, live = nil, false
	}
	return troubleshootingStream{ctx: ctx, admin: s.Subscriptions, query: q, first: first, last: last, live: live}, nil
}

// troubleshootingStream writes records as separate JSON objects, one per
// line (owner decision 7), flushing each.
type troubleshootingStream struct {
	ctx   context.Context //nolint:containedctx // the stream outlives the handler's return
	admin webhook.Administration
	query webhook.RecordQuery
	first []model.WebhookDelivery
	last  int64
	live  bool
}

// VisitStreamWebhookTroubleshootingResponse ends when the client leaves,
// when the caller loses authority, or, bounded, after the stored records.
func (t troubleshootingStream) VisitStreamWebhookTroubleshootingResponse(w http.ResponseWriter) error {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	flush := http.NewResponseController(w)
	enc := json.NewEncoder(w)
	write := func(records []model.WebhookDelivery) error {
		for _, d := range records {
			if err := enc.Encode(delivery.RecordOf(d)); err != nil {
				return err //nolint:wrapcheck // the client went away
			}
		}
		_ = flush.Flush()
		return nil
	}
	if err := write(t.first); err != nil || !t.live {
		return err
	}
	q := t.query
	q.AfterID = t.last
	tick := time.NewTicker(pollEvery)
	defer tick.Stop()
	for {
		select {
		case <-t.ctx.Done():
			return nil
		case <-tick.C:
		}
		records, last, err := t.admin.Records(t.ctx, q)
		if err != nil {
			// The status is sent: a lost authority or a stopping server
			// ends the stream.
			return nil
		}
		q.AfterID = last
		if err := write(records); err != nil {
			return err
		}
	}
}
