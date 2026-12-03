package model_test

import (
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
)

func TestUnitDistribution(t *testing.T) {
	if !model.BundleOpen.Editable() || model.BundleSigned.Editable() {
		t.Error("Editable")
	}
	targets := []model.DistributionTarget{
		{PeerInstanceID: "a", SiteName: "edge-london", CityName: "London", CountryCode: "GB"},
		{PeerInstanceID: "b", SiteName: "edge-paris", CityName: "Paris", CountryCode: "FR"},
		{PeerInstanceID: "c", SiteName: "core", CityName: "London", CountryCode: "GB"},
	}
	cases := []struct {
		rules []model.DistributionRule
		want  []string
	}{
		{[]model.DistributionRule{{SiteName: "edge-*"}}, []string{"a", "b"}},
		{[]model.DistributionRule{{CityName: "london"}}, []string{"a", "c"}},
		{[]model.DistributionRule{{CountryCodes: []string{"fr"}}}, []string{"b"}},
		{
			[]model.DistributionRule{{SiteName: "edge-*", CountryCodes: []string{"GB"}}},
			[]string{"a"},
		},
		{[]model.DistributionRule{{SiteName: "["}}, nil},
		{[]model.DistributionRule{{}}, []string{"a", "b", "c"}},
		{nil, nil},
	}
	for _, c := range cases {
		var got []string
		for _, tg := range model.SelectTargets(c.rules, targets) {
			got = append(got, tg.PeerInstanceID)
		}
		if diff := cmp.Diff(c.want, got); diff != "" {
			t.Errorf("%+v (-want +got):\n%s", c.rules, diff)
		}
	}
	job := func(s model.JobStatus) model.DistributionJob { return model.DistributionJob{Status: s} }
	jobs := func(s ...model.JobStatus) []model.DistributionJob {
		out := make([]model.DistributionJob, 0, len(s))
		for _, v := range s {
			out = append(out, job(v))
		}
		return out
	}
	statuses := []struct {
		jobs []model.DistributionJob
		want model.JobStatus
	}{
		{nil, model.JobNotDistributed},
		{jobs(model.JobNotDistributed), model.JobNotDistributed},
		{jobs(model.JobCompleted, model.JobCompleted), model.JobCompleted},
		{jobs(model.JobCompleted, model.JobInProgress), model.JobInProgress},
		{jobs(model.JobInQueue, model.JobInProgress), model.JobInProgress},
		{jobs(model.JobAborted, model.JobInProgress), model.JobFailed},
		{jobs(model.JobInProgress, model.JobAborted), model.JobFailed},
		{jobs(model.JobAborted, model.JobFailed), model.JobFailed},
		{jobs(model.JobCompleted, model.JobInQueue), model.JobInQueue},
		{jobs(model.JobCompleted, model.JobNotDistributed), model.JobNotDistributed},
	}
	for _, s := range statuses {
		if got := model.TrackerStatus(s.jobs); got != s.want {
			t.Errorf("%+v = %s, want %s", s.jobs, got, s.want)
		}
	}
}

// TestUnitDistributionWildcards: '*' matches any value of each rule field,
// as an omitted field does.
func TestUnitDistributionWildcards(t *testing.T) {
	target := model.DistributionTarget{PeerInstanceID: "a", SiteName: "edge-1", CityName: "Lisbon", CountryCode: "PT"}
	for _, r := range []model.DistributionRule{
		{SiteName: "*"},
		{CityName: "*"},
		{CountryCodes: []string{"*"}},
		{SiteName: "*", CityName: "*", CountryCodes: []string{"US", "*"}},
		{SiteName: "edge-?", CityName: "lisbon", CountryCodes: []string{"pt"}},
	} {
		if !r.Matches(target) {
			t.Errorf("%+v does not match %+v", r, target)
		}
	}
	for _, r := range []model.DistributionRule{
		{SiteName: "core-*"},
		{CityName: "Porto"},
		{CountryCodes: []string{"ES"}},
		{SiteName: "*", CityName: "Porto"},
	} {
		if r.Matches(target) {
			t.Errorf("%+v matches %+v", r, target)
		}
	}
}

// TestUnitDistributionPriority: a rule's priority overrides the base for
// the targets it selects, a later matching rule's overrides an earlier
// one's, the base applies to the rest, and medium is the default.
func TestUnitDistributionPriority(t *testing.T) {
	lisbon := model.DistributionTarget{SiteName: "lisbon", CountryCode: "PT"}
	paris := model.DistributionTarget{SiteName: "paris", CountryCode: "FR"}
	rules := []model.DistributionRule{
		{CountryCodes: []string{"PT"}, Priority: model.PriorityHigh},
		{SiteName: "*"},
	}
	if got := model.TargetPriority(rules, model.PriorityLow, lisbon); got != model.PriorityHigh {
		t.Errorf("lisbon: %s", got)
	}
	if got := model.TargetPriority(rules, model.PriorityLow, paris); got != model.PriorityLow {
		t.Errorf("paris: %s", got)
	}
	if got := model.TargetPriority(rules, "", paris); got != model.PriorityMedium {
		t.Errorf("default: %s", got)
	}
	// Two matching rules set a priority: the later one's wins (#2157); a
	// later rule that sets none does not reset it.
	overlap := []model.DistributionRule{
		{CountryCodes: []string{"PT"}, Priority: model.PriorityHigh},
		{SiteName: "lis*", Priority: model.PriorityLow},
		{SiteName: "paris", Priority: model.PriorityMedium},
		{SiteName: "*"},
	}
	if got := model.TargetPriority(overlap, model.PriorityMedium, lisbon); got != model.PriorityLow {
		t.Errorf("lisbon, two matching rules: %s", got)
	}
	for p, level := range map[model.DistributionPriority]int{
		model.PriorityLow: 0, model.PriorityMedium: 1, model.PriorityHigh: 2, "": 1,
	} {
		if p.Level() != level || (p != "" && model.PriorityOfLevel(level) != p) {
			t.Errorf("%q: level %d", p, p.Level())
		}
	}
	if model.PriorityOfLevel(-3) != model.PriorityLow || model.PriorityOfLevel(9) != model.PriorityHigh {
		t.Error("PriorityOfLevel out of range")
	}
	if !model.DistributionPriority("").Valid() || !model.PriorityHigh.Valid() ||
		model.DistributionPriority("urgent").Valid() {
		t.Error("Valid")
	}
	if model.PriorityLow.Or(model.PriorityHigh) != model.PriorityLow ||
		model.DistributionPriority("").Or(model.PriorityHigh) != model.PriorityHigh {
		t.Error("Or")
	}
}

// TestUnitDistributionWire: an aborted job is sent Failed with
// "Distribution aborted"; every other job is sent as stored.
func TestUnitDistributionWire(t *testing.T) {
	st, msg := model.DistributionJob{Status: model.JobAborted, GeneralError: "ignored"}.Wire()
	if st != model.JobFailed || msg != model.GeneralAborted {
		t.Errorf("aborted: %s %q", st, msg)
	}
	st, msg = model.DistributionJob{Status: model.JobFailed, GeneralError: "bad signature"}.Wire()
	if st != model.JobFailed || msg != "bad signature" {
		t.Errorf("failed: %s %q", st, msg)
	}
	for _, s := range []model.JobStatus{model.JobCompleted, model.JobFailed, model.JobAborted} {
		if !s.Final() {
			t.Errorf("%s is not final", s)
		}
	}
	if model.JobInQueue.Final() || model.JobInProgress.Final() {
		t.Error("a running job is final")
	}
}
