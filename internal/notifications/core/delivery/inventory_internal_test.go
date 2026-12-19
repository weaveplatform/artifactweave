package delivery

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/notifications/core/model"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/repopath"
)

// inventoryRow is a row of a capability inventory kind file, with the
// fields this check reads. It is decoded here, not through
// internal/devtools/capabilityinventory, because a module imports nothing
// outside the shared tiers (internal/layout, row 16); that package's checker
// owns the file's full schema.
type inventoryRow struct {
	Subject  string              `json:"subject"`
	Runtime  string              `json:"runtime"`
	Gap      string              `json:"gap"`
	Evidence []inventoryEvidence `json:"evidence"`
	Attrs    map[string]string   `json:"attrs"`
}

// inventoryEvidence is one evidence entry of an inventory row.
type inventoryEvidence struct {
	Path   string `json:"path"`
	Anchor string `json:"anchor"`
}

// The runtime values the check compares, as the inventory schema spells
// them.
const (
	runtimeDelivered = "delivered"
	runtimePartial   = "partial"
	runtimeAbsent    = "absent"
)

// webhookEventsInventory is the capability inventory's webhook-event file.
const webhookEventsInventory = "docs/implementation/capability-inventory/webhook-events.json"

// eventPair is one domain and event type a subscription may name. An empty
// eventType is a domain that accepts any name, inventoried as one row.
type eventPair struct {
	domain    model.WebhookDomain
	eventType string
}

func (p eventPair) subject() string {
	if p.eventType == "" {
		return string(p.domain)
	}
	return string(p.domain) + "/" + p.eventType
}

// acceptedPairs reads every pair the model accepts.
func acceptedPairs() []eventPair {
	var pairs []eventPair
	for _, d := range model.WebhookDomains() {
		types := model.WebhookEventTypes(d)
		if types == nil {
			pairs = append(pairs, eventPair{domain: d})
		}
		for _, et := range types {
			pairs = append(pairs, eventPair{domain: d, eventType: et})
		}
	}
	return pairs
}

// eventInventoryProblems compares the inventory's webhook-event rows with
// the pairs the model accepts and the topics the engine delivers: one row
// per accepted pair and none for another; a pair a topic delivers is
// delivered, its evidence a test whose file names the event type as a
// string, or partial with a gap, and names the topic in attrs.topic; a pair
// no topic delivers is absent; a topic delivers only an accepted pair. root
// is the repository root evidence paths resolve against. It returns the
// problems, each naming the pair, and the rows counted by runtime.
func eventInventoryProblems(
	accepted []eventPair, delivers map[string]topic, rows []inventoryRow, root string,
) ([]string, map[string]int) {
	var problems []string
	report := func(subject, format string, args ...any) {
		problems = append(problems, subject+": "+fmt.Sprintf(format, args...))
	}
	listed, open := map[string]bool{}, map[model.WebhookDomain]bool{}
	for _, p := range accepted {
		listed[p.subject()] = true
		open[p.domain] = open[p.domain] || p.eventType == ""
	}
	// byTopic holds the topic and event type that deliver each subject.
	type delivery struct{ name, eventType string }
	byTopic := map[string]delivery{}
	for _, name := range slices.Sorted(maps.Keys(delivers)) {
		t := delivers[name]
		p := eventPair{domain: t.domain, eventType: t.eventType}
		if open[t.domain] {
			p.eventType = ""
		}
		if !listed[p.subject()] {
			report(eventPair{domain: t.domain, eventType: t.eventType}.subject(),
				"topic %s delivers a pair the model does not accept", name)
			continue
		}
		byTopic[p.subject()] = delivery{name: name, eventType: t.eventType}
	}
	counts := map[string]int{}
	bySubject := map[string]inventoryRow{}
	for _, r := range rows {
		if _, dup := bySubject[r.Subject]; dup {
			report(r.Subject, "two rows in %s", webhookEventsInventory)
		}
		bySubject[r.Subject] = r
		counts[r.Runtime]++
		if !listed[r.Subject] {
			report(r.Subject, "has a row in %s and the model does not accept it", webhookEventsInventory)
		}
	}
	for _, p := range accepted {
		subject := p.subject()
		r, ok := bySubject[subject]
		if !ok {
			report(subject, "the model accepts it and %s has no row", webhookEventsInventory)
			continue
		}
		d, delivered := byTopic[subject]
		if !delivered {
			if r.Runtime != runtimeAbsent {
				report(subject, "no topic delivers it; the row is %s, want absent", r.Runtime)
			}
			continue
		}
		switch r.Runtime {
		case runtimeDelivered:
			if len(r.Evidence) == 0 {
				report(subject, "delivered row names no delivery test")
			}
			for _, e := range r.Evidence {
				body, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(e.Path)))
				if err != nil || !strings.Contains(string(body), `"`+d.eventType+`"`) {
					report(subject, "delivery test %s does not name the event type %q", e.Path, d.eventType)
				}
			}
		case runtimePartial:
			// The gap that a partial row needs is INV-01's rule.
		default:
			report(subject, "topic %s delivers it; the row is %s, want delivered or partial", d.name, r.Runtime)
		}
		if r.Attrs["topic"] != d.name {
			report(subject, "attrs.topic is %q, want the topic that delivers it, %q", r.Attrs["topic"], d.name)
		}
	}
	slices.Sort(problems)
	return problems, counts
}

// TestUnitEveryWebhookEventHasAProducerOrAGap checks the committed
// webhook-event rows against the model and topics, then rejects each
// synthetic case naming its pair.
func TestUnitEveryWebhookEventHasAProducerOrAGap(t *testing.T) {
	t.Run("synthetic input", eventInventoryCases)

	var file struct {
		Rows []inventoryRow `json:"rows"`
	}
	if err := json.Unmarshal(repopath.Read(t, webhookEventsInventory), &file); err != nil {
		t.Fatal(err)
	}
	pairs := acceptedPairs()
	problems, counts := eventInventoryProblems(pairs, topics, file.Rows, repopath.Root(t))
	for _, p := range problems {
		t.Error(p)
	}
	t.Logf("pairs=%d delivered=%d partial=%d absent=%d", len(pairs),
		counts[runtimeDelivered], counts[runtimePartial],
		counts[runtimeAbsent])
}

func eventInventoryCases(t *testing.T) {
	root := t.TempDir()
	testFile := "internal/app/delivery_test.go"
	path := filepath.Join(root, filepath.FromSlash(testFile))
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("package app\n\nvar fired = []string{\"deployed\"}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	accepted := []eventPair{
		{model.DomainArtifact, "deployed"},
		{model.DomainArtifact, "copied"},
		{model.DomainArtifactLifecycle, "archive"},
		{model.DomainCuration, ""},
	}
	delivers := map[string]topic{
		"artifact.deployed": {domain: model.DomainArtifact, eventType: "deployed"},
		"artifact.copied":   {domain: model.DomainArtifact, eventType: "copied"},
	}
	rows := func() []inventoryRow {
		return []inventoryRow{
			{
				Subject: "artifact/deployed", Runtime: runtimeDelivered,
				Evidence: []inventoryEvidence{{Path: testFile, Anchor: "TestAccDelivery"}},
				Attrs:    map[string]string{"topic": "artifact.deployed"},
			},
			{
				Subject: "artifact/copied", Runtime: runtimePartial, Gap: "GAP-EVENT-0001",
				Attrs: map[string]string{"topic": "artifact.copied"},
			},
			{Subject: "artifact_lifecycle/archive", Runtime: runtimeAbsent, Gap: "GAP-EVENT-0002"},
			{Subject: "curation", Runtime: runtimeAbsent, Gap: "GAP-EVENT-0003"},
		}
	}
	got, counts := eventInventoryProblems(accepted, delivers, rows(), root)
	if len(got) != 0 || counts[runtimeAbsent] != 2 {
		t.Fatalf("agreeing input: %q, counts %v", got, counts)
	}
	with := func(extra map[string]topic) map[string]topic {
		out := maps.Clone(delivers)
		maps.Copy(out, extra)
		return out
	}
	cases := []struct {
		name     string
		accepted []eventPair
		delivers map[string]topic
		rows     func() []inventoryRow
		want     string
	}{
		{
			name:     "an accepted event type with no row",
			accepted: append(slices.Clone(accepted), eventPair{model.DomainArtifact, "cached"}),
			delivers: delivers,
			rows:     rows,
			want:     "artifact/cached: the model accepts it",
		},
		{
			name:     "a topic whose pair's row is absent",
			accepted: accepted,
			delivers: with(map[string]topic{
				"artifact.archived": {domain: model.DomainArtifactLifecycle, eventType: "archive"},
			}),
			rows: rows,
			want: "artifact_lifecycle/archive: topic artifact.archived delivers it; the row is absent",
		},
		{
			name:     "a topic for a pair the model rejects",
			accepted: accepted,
			delivers: with(map[string]topic{"artifact.renamed": {domain: model.DomainArtifact, eventType: "renamed"}}),
			rows:     rows,
			want:     "artifact/renamed: topic artifact.renamed delivers a pair the model does not accept",
		},
		{
			name:     "a delivered row whose test file lacks the event type",
			accepted: accepted,
			delivers: delivers,
			rows: func() []inventoryRow {
				r := rows()
				r[1].Runtime, r[1].Gap = runtimeDelivered, ""
				r[1].Evidence = []inventoryEvidence{{Path: testFile, Anchor: "TestAccDelivery"}}
				return r
			},
			want: `artifact/copied: delivery test internal/app/delivery_test.go does not name the event type "copied"`,
		},
		{
			name:     "a delivered row with no evidence",
			accepted: accepted,
			delivers: delivers,
			rows: func() []inventoryRow {
				r := rows()
				r[0].Evidence = nil
				return r
			},
			want: "artifact/deployed: delivered row names no delivery test",
		},
		{
			name:     "a delivered row naming another topic",
			accepted: accepted,
			delivers: delivers,
			rows: func() []inventoryRow {
				r := rows()
				r[0].Attrs["topic"] = "artifact.copied"
				return r
			},
			want: `artifact/deployed: attrs.topic is "artifact.copied"`,
		},
		{
			name:     "an absent row a topic does not deliver, written delivered",
			accepted: accepted,
			delivers: delivers,
			rows: func() []inventoryRow {
				r := rows()
				r[2].Runtime = runtimeDelivered
				return r
			},
			want: "artifact_lifecycle/archive: no topic delivers it; the row is delivered",
		},
		{
			name:     "a row for a pair the model does not accept",
			accepted: accepted,
			delivers: delivers,
			rows: func() []inventoryRow {
				return append(rows(), inventoryRow{Subject: "artifact/renamed", Runtime: runtimeAbsent})
			},
			want: "artifact/renamed: has a row",
		},
		{
			name:     "two rows for one pair",
			accepted: accepted,
			delivers: delivers,
			rows:     func() []inventoryRow { return append(rows(), rows()[3]) },
			want:     "curation: two rows",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, _ := eventInventoryProblems(tc.accepted, tc.delivers, tc.rows(), root)
			if !slices.ContainsFunc(got, func(p string) bool { return strings.HasPrefix(p, tc.want) }) {
				t.Fatalf("no problem starts %q; got %q", tc.want, got)
			}
		})
	}
	// A topic of a domain that accepts any name delivers its one row.
	open := with(map[string]topic{"curation.blocked": {domain: model.DomainCuration, eventType: "blocked"}})
	r := rows()
	r[3] = inventoryRow{
		Subject: "curation", Runtime: runtimePartial, Gap: "GAP-EVENT-0003",
		Attrs: map[string]string{"topic": "curation.blocked"},
	}
	if got, _ := eventInventoryProblems(accepted, open, r, root); len(got) != 0 {
		t.Errorf("open domain with a topic: %q", got)
	}
}
