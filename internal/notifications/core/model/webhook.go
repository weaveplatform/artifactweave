package model

import (
	"errors"
	"fmt"
	"slices"
	"time"
)

// ErrInvalidEventType reports an event type the domain does not define.
var ErrInvalidEventType = errors.New("invalid webhook event type")

// WebhookDomain is the event family a subscription listens to.
type WebhookDomain string

// Webhook domains (research 07).
const (
	DomainArtifact                 WebhookDomain = "artifact"
	DomainArtifactProperty         WebhookDomain = "artifact_property"
	DomainDocker                   WebhookDomain = "docker"
	DomainBuild                    WebhookDomain = "build"
	DomainUser                     WebhookDomain = "user"
	DomainReleaseBundle            WebhookDomain = "release_bundle"
	DomainDistribution             WebhookDomain = "distribution"
	DomainArtifactoryReleaseBundle WebhookDomain = "artifactory_release_bundle"
	DomainDestination              WebhookDomain = "destination"
	DomainReleaseBundleV2          WebhookDomain = "release_bundle_v2"
	DomainReleaseBundleV2Promotion WebhookDomain = "release_bundle_v2_promotion"
	DomainArtifactLifecycle        WebhookDomain = "artifact_lifecycle"
	DomainXrayScanStatus           WebhookDomain = "xray_scan_status"
	DomainAppTrust                 WebhookDomain = "app_trust"
	DomainCuration                 WebhookDomain = "curation"
)

// webhookEventTypes lists each domain's event types as JFrog names them. The
// Terraform provider validates these client-side and expects them echoed
// verbatim. Curation's entry is nil: its documented samples carry no
// event_type, so any non-empty name is stored as given [I].
var webhookEventTypes = map[WebhookDomain][]string{
	DomainArtifact:         {"deployed", "deleted", "moved", "copied", "cached"},
	DomainArtifactProperty: {"added", "deleted"},
	DomainDocker:           {"pushed", "deleted", "promoted"},
	DomainBuild:            {"uploaded", "deleted", "promoted"},
	DomainUser:             {"locked"},
	DomainReleaseBundle:    {"created", "signed", "deleted"},
	DomainDistribution: {
		"distribute_started",
		"distribute_completed",
		"distribute_aborted",
		"distribute_failed",
		"delete_started",
		"delete_completed",
		"delete_failed",
	},
	DomainArtifactoryReleaseBundle: {
		"received",
		"delete_started",
		"delete_completed",
		"delete_failed",
	},
	DomainDestination: {
		"received",
		"delete_started",
		"delete_completed",
		"delete_failed",
	},
	DomainReleaseBundleV2: {
		"release_bundle_v2_started",
		"release_bundle_v2_failed",
		"release_bundle_v2_completed",
	},
	DomainReleaseBundleV2Promotion: {
		"release_bundle_v2_promotion_started",
		"release_bundle_v2_promotion_failed",
		"release_bundle_v2_promotion_completed",
	},
	DomainArtifactLifecycle: {"archive", "restore"},
	DomainXrayScanStatus:    {"done", "failed", "partial", "not_supported"},
	// The event types page's AppTrust section [D].
	DomainAppTrust: {
		"entry_gate_evaluation_started",
		"entry_gate_evaluation_validation_passed",
		"entry_gate_evaluation_validation_failed",
		"exit_gate_evaluation_started",
		"exit_gate_evaluation_validation_passed",
		"exit_gate_evaluation_validation_failed",
		"application_creation_started",
		"application_creation_completed",
		"application_creation_failed",
		"application_update_started",
		"application_update_completed",
		"application_update_failed",
		"application_deletion_started",
		"application_deletion_completed",
		"application_deletion_failed",
		"version_creation_started",
		"version_creation_completed",
		"version_creation_failed",
		"version_promotion_started",
		"version_promotion_completed",
		"version_promotion_failed",
		"release_started",
		"release_completed",
		"release_failed",
	},
	DomainCuration: nil,
}

// WebhookDomains returns every domain a subscription may name, sorted.
func WebhookDomains() []WebhookDomain {
	out := make([]WebhookDomain, 0, len(webhookEventTypes))
	for d := range webhookEventTypes {
		out = append(out, d)
	}
	slices.Sort(out)
	return out
}

// WebhookEventTypes returns a copy of the event types the domain defines, in
// the order JFrog lists them; nil for a domain that accepts any non-empty
// name (curation) and for an unknown domain. It is a copy so that the
// capability inventory's check can read the list and no caller can change
// what ValidateEventTypes accepts.
func WebhookEventTypes(d WebhookDomain) []string {
	return slices.Clone(webhookEventTypes[d])
}

// ValidateEventTypes checks that every event type belongs to the domain.
func ValidateEventTypes(d WebhookDomain, types []string) error {
	known, ok := webhookEventTypes[d]
	if !ok {
		return fmt.Errorf("%w: unknown domain %q", ErrInvalidEventType, d)
	}
	if len(types) == 0 {
		return fmt.Errorf("%w: no event types for %q", ErrInvalidEventType, d)
	}
	for _, t := range types {
		if t == "" || (known != nil && !slices.Contains(known, t)) {
			return fmt.Errorf("%w: %q is not a %s event", ErrInvalidEventType, t, d)
		}
	}
	return nil
}

// WebhookCriteria select which events of the domain fire. Stored with the
// subscription as one document.
type WebhookCriteria struct {
	// Extra preserves unknown vendor criteria verbatim. It is configuration
	// echo only; a producer/delivery owner must opt into any matching meaning.
	Extra                        map[string]any      `json:"extra,omitempty"`
	AnyLocal                     bool                `json:"any_local,omitempty"`
	AnyRemote                    bool                `json:"any_remote,omitempty"`
	AnyFederated                 bool                `json:"any_federated,omitempty"`
	AnyBuild                     bool                `json:"any_build,omitempty"`
	AnyReleaseBundle             bool                `json:"any_release_bundle,omitempty"`
	RepoKeys                     []string            `json:"repo_keys,omitempty"`
	SelectedBuilds               []string            `json:"selected_builds,omitempty"`
	IncludePatterns              []string            `json:"include_patterns,omitempty"`
	ExcludePatterns              []string            `json:"exclude_patterns,omitempty"`
	RegisteredReleaseBundleNames []string            `json:"registered_release_bundle_names,omitempty"`
	SelectedReleaseBundles       map[string][]string `json:"selected_release_bundles,omitempty"`
	SelectedEnvironments         []string            `json:"selected_environments,omitempty"`
	ApplicationKeys              []string            `json:"application_keys,omitempty"`
	Stages                       []string            `json:"stages,omitempty"`
}

// HandlerType is the delivery mechanism of a webhook handler.
type HandlerType string

// Handler types.
const (
	HandlerWebhook       HandlerType = "webhook"
	HandlerCustomWebhook HandlerType = "custom-webhook"
)

// Header is one HTTP header a handler adds.
type Header struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// NamedSecret is a custom webhook secret. The value is sealed in its own
// table (decision 0017) and never written into the document.
type NamedSecret struct {
	Name  string `json:"name"`
	Value string `json:"-"`
}

// WebhookHandler delivers an event. Secret is sealed like NamedSecret.Value.
type WebhookHandler struct {
	Type                HandlerType   `json:"type"`
	URL                 string        `json:"url"`
	Proxy               string        `json:"proxy,omitempty"`
	Secret              string        `json:"-"`
	UseSecretForSigning bool          `json:"use_secret_for_signing,omitempty"`
	Headers             []Header      `json:"headers,omitempty"`
	Method              string        `json:"method,omitempty"`
	Payload             string        `json:"payload,omitempty"`
	Secrets             []NamedSecret `json:"secrets,omitempty"`
}

// WebhookSubscription is one subscription. Key and ProjectKey are immutable.
type WebhookSubscription struct {
	Key         string
	ProjectKey  string
	Description string
	Enabled     bool
	Debug       bool
	Domain      WebhookDomain
	EventTypes  []string
	Criteria    WebhookCriteria
	Handlers    []WebhookHandler
	Created     time.Time
	Updated     time.Time
}

// WebhookDelivery is one troubleshooting record: the handling of one event
// for one subscription, its attempts included (OBS-03). Request, Response
// and Event are the record's request, response and event objects as JSON,
// secrets already masked. ProjectKey is the subscription's, read with the
// record and never stored with it.
type WebhookDelivery struct {
	ID          int64
	WebhookKey  string
	ProjectKey  string
	Domain      WebhookDomain
	EventID     string
	EventType   string
	AttemptedAt time.Time
	Status      int
	Elapsed     time.Duration
	Errors      []string
	Request     []byte
	Response    []byte
	Event       []byte
}

// PendingDelivery is one event a subscription still owes its receiver
// (OBS-02). ID orders a subscription's events. DeliveryKey is the bus's
// events.DeliveryKey. Started is when the first attempt began; Attempts
// and Errors count and describe the attempts made so far. Event is the
// event's facts as JSON, kept with the row.
type PendingDelivery struct {
	ID          int64
	WebhookKey  string
	DeliveryKey string
	EventID     string
	Created     time.Time
	Started     time.Time
	Attempts    int
	Errors      []string
	Event       []byte
}
