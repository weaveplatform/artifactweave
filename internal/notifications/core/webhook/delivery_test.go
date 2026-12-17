package webhook_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/notifications/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/notifications/core/delivery"
	"github.com/weaveplatform/artifactweave/internal/notifications/core/model"
	"github.com/weaveplatform/artifactweave/internal/notifications/core/webhook"
	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
	"github.com/weaveplatform/artifactweave/internal/platform/tx/memtx"
)

type recordingTester struct {
	err   error
	sent  []model.WebhookSubscription
	actor outbox.Actor
}

func (r *recordingTester) Test(_ context.Context, w model.WebhookSubscription, actor outbox.Actor) error {
	r.sent, r.actor = append(r.sent, w), actor
	return r.err
}

// projectOnly allows every project but "hidden".
type projectOnly struct{ fullWebhookPolicy }

func (projectOnly) Allows(project, _ string) bool { return project != "hidden" }

func admin(st *inmem.Store, tester webhook.Tester) webhook.Administration {
	return webhook.Administration{
		Service: webhook.Service{Store: st},
		Authorize: func(context.Context, kernel.ScopeActions) (webhook.Policy, error) {
			return projectOnly{}, nil
		},
		Tester:          tester,
		Troubleshooting: true,
	}
}

func TestUnitWebhookAdministrationTest(t *testing.T) {
	st := inmem.New(memtx.New())
	tester := &recordingTester{}
	a := admin(st, tester)
	ctx := kernel.WithPrincipal(t.Context(), kernel.Principal{Name: "alice", Realm: "internal"})
	if err := a.Test(ctx, validInput()); err != nil {
		t.Fatal(err)
	}
	if len(tester.sent) != 1 || tester.sent[0].Key != validInput().Key || tester.actor.Name != "alice" {
		t.Fatalf("sent %+v as %+v", tester.sent, tester.actor)
	}
	if _, err := st.Webhooks().Get(t.Context(), validInput().Key); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("a test stored its subscription: %v", err)
	}
	hidden := validInput()
	project := "hidden"
	hidden.ProjectKey = &project
	if err := a.Test(ctx, hidden); !errors.Is(err, kernel.ErrForbidden) {
		t.Errorf("hidden project: %v", err)
	}
	bad := validInput()
	bad.EventTypes = []string{"pushed"}
	if err := a.Test(ctx, bad); !errors.Is(err, kernel.ErrInvalid) || len(tester.sent) != 1 {
		t.Errorf("invalid input: %v", err)
	}
	tester.err = &delivery.TestFailure{Reason: "the receiver answered 500"}
	var failure *delivery.TestFailure
	if err := a.Test(ctx, validInput()); !errors.As(err, &failure) {
		t.Errorf("failure: %v", err)
	}
	if err := admin(st, nil).Test(ctx, validInput()); !errors.Is(err, kernel.ErrStore) {
		t.Errorf("no tester: %v", err)
	}
}

func TestUnitWebhookAdministrationSetSecret(t *testing.T) {
	st := inmem.New(memtx.New())
	a := admin(st, nil)
	ctx := t.Context()
	token, other := "old", "keep"
	custom := validInput()
	custom.Key = "custom"
	custom.Handlers = []webhook.HandlerInput{{
		Type: model.HandlerCustomWebhook, URL: "https://receiver.example/{{.secrets.token}}",
		Secrets: []webhook.NamedSecretInput{{Name: "token", Value: &token}, {Name: "other", Value: &other}},
	}}
	if _, err := a.Create(ctx, custom); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Create(ctx, validInput()); err != nil {
		t.Fatal(err)
	}
	if err := a.SetSecret(ctx, "custom", "token", "new"); err != nil {
		t.Fatal(err)
	}
	w, err := st.Webhooks().Get(ctx, "custom")
	if err != nil || w.Handlers[0].Secrets[0].Value != "new" || w.Handlers[0].Secrets[1].Value != "keep" {
		t.Fatalf("stored %+v, %v", w.Handlers, err)
	}
	for name, c := range map[string]struct {
		key, secret, value string
		want               error
	}{
		"unknown subscription": {"none", "token", "v", kernel.ErrNotFound},
		"unknown secret":       {"custom", "nope", "v", kernel.ErrNotFound},
		"predefined handler":   {validInput().Key, "token", "v", kernel.ErrInvalid},
		"too big":              {"custom", "token", string(make([]byte, delivery.MaxSecretBytes)), kernel.ErrInvalid},
	} {
		if err := a.SetSecret(ctx, c.key, c.secret, c.value); !errors.Is(err, c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	hidden := validInput()
	hidden.Key = "hid"
	project := "hidden"
	hidden.ProjectKey = &project
	if _, err := (webhook.Service{Store: st}).Create(ctx, hidden); err != nil {
		t.Fatal(err)
	}
	if err := a.SetSecret(ctx, "hid", "token", "v"); !errors.Is(err, kernel.ErrForbidden) {
		t.Errorf("hidden project: %v", err)
	}
}

func TestUnitWebhookAdministrationRecords(t *testing.T) {
	st := inmem.New(memtx.New())
	a := admin(st, nil)
	ctx := t.Context()
	svc := webhook.Service{Store: st}
	for _, key := range []string{"vis", "hid"} {
		in := validInput()
		in.Key = key
		if key == "hid" {
			project := "hidden"
			in.ProjectKey = &project
		}
		if _, err := svc.Create(ctx, in); err != nil {
			t.Fatal(err)
		}
	}
	add := func(key, url string) {
		req, _ := json.Marshal(delivery.RecordRequest{URL: url})
		if _, err := st.Webhooks().AddDelivery(ctx, model.WebhookDelivery{
			WebhookKey: key, Domain: model.DomainArtifact, AttemptedAt: time.Unix(60, 0), Request: req,
		}); err != nil {
			t.Fatal(err)
		}
	}
	for range 600 {
		add("vis", "https://hooks.github.com/x")
	}
	add("hid", "https://hooks.github.com/y")
	add("vis", "https://other.example/z")
	all, last, err := a.Records(ctx, webhook.RecordQuery{})
	if err != nil || len(all) != 601 || last != all[len(all)-1].ID {
		t.Fatalf("records %d, last %d, %v", len(all), last, err)
	}
	github, _, _ := a.Records(ctx, webhook.RecordQuery{Target: "github.com"})
	if len(github) != 600 {
		t.Errorf("target filter %d", len(github))
	}
	two, at, _ := a.Records(ctx, webhook.RecordQuery{Limit: 2})
	if len(two) != 2 || at != two[1].ID {
		t.Errorf("limit %d at %d", len(two), at)
	}
	rest, _, _ := a.Records(ctx, webhook.RecordQuery{AfterID: at})
	if len(rest) != 599 {
		t.Errorf("after %d: %d", at, len(rest))
	}
	window, _, _ := a.Records(ctx, webhook.RecordQuery{From: time.Unix(120, 0)})
	if len(window) != 0 {
		t.Errorf("window %d", len(window))
	}
}

// With troubleshooting off the caller is still authorized, and no record
// is read, whatever the store holds.
func TestUnitWebhookAdministrationRecordsOff(t *testing.T) {
	st := inmem.New(memtx.New())
	ctx := t.Context()
	if _, err := (webhook.Service{Store: st}).Create(ctx, validInput()); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Webhooks().AddDelivery(ctx, model.WebhookDelivery{
		WebhookKey: validInput().Key, Domain: model.DomainArtifact, AttemptedAt: time.Unix(60, 0), Request: []byte(`{}`),
	}); err != nil {
		t.Fatal(err)
	}
	a := admin(st, nil)
	a.Troubleshooting = false
	if got, last, err := a.Records(ctx, webhook.RecordQuery{}); err != nil || len(got) != 0 || last != 0 {
		t.Fatalf("records with troubleshooting off: %d, %d, %v", len(got), last, err)
	}
	a.Authorize = func(context.Context, kernel.ScopeActions) (webhook.Policy, error) { return noWebhookPolicy{}, nil }
	if _, _, err := a.Records(ctx, webhook.RecordQuery{}); !errors.Is(err, kernel.ErrForbidden) {
		t.Fatalf("an unauthorized caller with troubleshooting off: %v", err)
	}
}
