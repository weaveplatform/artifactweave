package observe

import (
	"slices"
)

const overflowLabel = "otel_metric_overflow"

// AllowedLabels documents the bound on each permitted label's cardinality.
var AllowedLabels = map[string]string{
	"family": "seven outbound TLS client families",
	"index":  "positions in the configured CRL files",
	// OBS-04
	"type":    "configured repository classes or storage-view types",
	"package": "supported repository package types",
	// OBS-03
	"service":      "mounted service prefixes or other",
	"method":       "standard HTTP methods or OTHER",
	"status":       "HTTP response codes or aborted",
	"status_class": "HTTP response classes or aborted",
	// OBS-06
	"worker":   "saved workers and one unsaved bucket",
	"action":   "worker catalogue actions or other",
	"trigger":  "worker trigger constants or other",
	"decision": "before-action gate decisions",
	"reason":   "six worker skip reasons and three outbound TLS refusal reasons",
	// OBS-02, OBS-04 and OBS-06
	"kind":    "work and registered schedule kinds or other",
	"state":   "work queue and worker states",
	"outcome": "work, garbage collection, schedule and worker run outcomes",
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
