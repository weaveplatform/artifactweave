package observe

import (
	"slices"
)

const overflowLabel = "otel_metric_overflow"

// AllowedLabels documents the bound on each permitted label's cardinality.
var AllowedLabels = map[string]string{
	"family": "seven outbound TLS client families",
	"reason": "three outbound TLS refusal reasons",
	"index":  "positions in the configured CRL files",
	// OBS-04
	"type":    "configured repository classes or storage-view types",
	"package": "supported repository package types",
	// OBS-03
	"service":      "mounted service prefixes or other",
	"method":       "standard HTTP methods or OTHER",
	"status":       "HTTP response codes or aborted",
	"status_class": "HTTP response classes or aborted",
	// OBS-02, persistent work queue and histogram boundaries.
	"kind":    "work kinds are code constants",
	"state":   "work queue states are code constants",
	"outcome": "work run and garbage collection outcomes are code constants",
	"le":      "bucket boundaries are fixed by the instrument",
	// OBS-09
	overflowLabel: "reserved for the SDK overflow aggregate with the fixed value true",
}

// CheckLabels returns the sorted distinct label names outside the exposition
// allow-list, which includes the exporter's reserved overflow label.
func CheckLabels(families interface{ Labels() []string }) []string {
	var unknown []string
	for _, label := range families.Labels() {
		if _, ok := AllowedLabels[label]; !ok {
			unknown = append(unknown, label)
		}
	}
	slices.Sort(unknown)
	return slices.Compact(unknown)
}
