package model_test

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/notifications/core/model"
)

func TestUnitWebhookDomains(t *testing.T) {
	got := model.WebhookDomains()
	if len(got) != 15 || !slices.IsSorted(got) {
		t.Fatalf("WebhookDomains() = %v, want the 15 domains sorted", got)
	}
	// Each listed domain accepts its own event types, or any name when it
	// lists none.
	for _, d := range got {
		types := model.WebhookEventTypes(d)
		if types == nil {
			types = []string{"anything"}
		}
		if err := model.ValidateEventTypes(d, types); err != nil {
			t.Errorf("%s: %v", d, err)
		}
	}
	if !slices.Contains(got, model.DomainCuration) || !slices.Contains(got, model.DomainAppTrust) {
		t.Errorf("WebhookDomains() = %v lacks curation or app_trust", got)
	}
}

func TestUnitWebhookEventTypesReader(t *testing.T) {
	got := model.WebhookEventTypes(model.DomainArtifact)
	if want := []string{"deployed", "deleted", "moved", "copied", "cached"}; !slices.Equal(got, want) {
		t.Fatalf("WebhookEventTypes(artifact) = %v, want %v", got, want)
	}
	// A copy: changing it changes nothing ValidateEventTypes accepts.
	got[0] = "changed"
	if again := model.WebhookEventTypes(model.DomainArtifact); again[0] != "deployed" {
		t.Errorf("the reader returned the model's own slice: %v", again)
	}
	if err := model.ValidateEventTypes(model.DomainArtifact, []string{"changed"}); err == nil {
		t.Error("a change to the returned slice reached ValidateEventTypes")
	}
	if n := len(model.WebhookEventTypes(model.DomainAppTrust)); n != 24 {
		t.Errorf("app_trust has %d event types, want 24", n)
	}
	for _, d := range []model.WebhookDomain{model.DomainCuration, "unknown"} {
		if got := model.WebhookEventTypes(d); got != nil {
			t.Errorf("WebhookEventTypes(%s) = %v, want nil", d, got)
		}
	}
}

func TestUnitWebhookEventTypes(t *testing.T) {
	ok := []struct {
		d     model.WebhookDomain
		types []string
	}{
		{model.DomainArtifact, []string{"deployed", "cached"}},
		{model.DomainReleaseBundleV2, []string{"release_bundle_v2_started"}},
		{model.DomainAppTrust, []string{"entry_gate_evaluation_started", "release_failed"}},
		{model.DomainCuration, []string{"anything"}},
	}
	for _, c := range ok {
		if err := model.ValidateEventTypes(c.d, c.types); err != nil {
			t.Errorf("%s %v: %v", c.d, c.types, err)
		}
	}
	bad := []struct {
		d     model.WebhookDomain
		types []string
	}{
		{"unknown", []string{"x"}},
		{model.DomainArtifact, nil},
		{model.DomainArtifact, []string{"pushed"}},
		{model.DomainReleaseBundleV2, []string{"started"}},
		{model.DomainCuration, []string{""}},
		{model.DomainAppTrust, []string{"anything"}},
	}
	for _, c := range bad {
		if err := model.ValidateEventTypes(
			c.d,
			c.types,
		); !errors.Is(
			err,
			model.ErrInvalidEventType,
		) {
			t.Errorf("%s %v: %v", c.d, c.types, err)
		}
	}
	h := model.WebhookHandler{
		Type: model.HandlerWebhook, URL: "u", Secret: "s",
		Secrets: []model.NamedSecret{{Name: "n", Value: "v"}},
	}
	raw, err := json.Marshal(h)
	if err != nil || strings.Contains(string(raw), `"s"`) || strings.Contains(string(raw), `"v"`) {
		t.Errorf("secrets leaked into the document: %s %v", raw, err)
	}
}
