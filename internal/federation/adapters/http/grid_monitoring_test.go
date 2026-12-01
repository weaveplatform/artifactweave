package federationhttp

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/federation/core/topology"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	gridgen "github.com/weaveplatform/artifactweave/internal/platform/gen/grid"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

// monitor records what each call received and answers its fields or err.
type monitor struct {
	key, typ, id string
	q            topology.EntityQuery
	w            topology.Window
	system       bool
	page         topology.EntityPage
	summary      topology.Summary
	entity       topology.MonitoredEntity
	err          error
}

func (m *monitor) Entities(_ context.Context, key string, q topology.EntityQuery) (topology.EntityPage, error) {
	m.key, m.q = key, q
	return m.page, m.err
}

func (m *monitor) Summary(_ context.Context, key string, w topology.Window, system bool) (topology.Summary, error) {
	m.key, m.w, m.system = key, w, system
	return m.summary, m.err
}

func (m *monitor) Entity(_ context.Context, key, typ, id string) (topology.MonitoredEntity, error) {
	m.key, m.typ, m.id = key, typ, id
	return m.entity, m.err
}

var (
	changed = time.Date(2026, 12, 1, 9, 30, 0, 123456789, time.UTC)
	ana     = topology.MonitoredEntity{Type: "users", ID: "ana", Targets: []topology.TargetStatus{
		{Source: "jfrt@a", SourceName: "A", Target: "jfrt@b", TargetName: "B", Status: topology.StatusSuccess, Modified: changed},
		{Source: "jfrt@a", SourceName: "A", Target: "jfrt@c", TargetName: "C", Status: topology.StatusFailure, Description: "refused"},
	}}
)

const anaTargets = `[{"modified":"2026-12-01T09:30:00.123Z","source_jpd_id":"jfrt@a","source_site_name":"A","status":"success",` +
	`"target_jpd_id":"jfrt@b","target_site_name":"B"},` +
	`{"source_jpd_id":"jfrt@a","source_site_name":"A","status":"failure","status_description":"refused",` +
	`"target_jpd_id":"jfrt@c","target_site_name":"C"}]`

// TestUnitGridMonitoringWire passes each request's parameters to the
// service and writes the spec's shapes.
func TestUnitGridMonitoringWire(t *testing.T) {
	m := &monitor{
		page:    topology.EntityPage{Entities: []topology.MonitoredEntity{ana}, Next: "next", Total: 4},
		summary: topology.Summary{At: changed, Types: []topology.TypeCounts{{Type: "users", Failure: 1, InProgress: 2, Success: 3}}},
		entity:  ana,
	}
	g := GridAPI{Monitoring: m}
	ctx := t.Context()
	status := gridgen.GetMonitoringEntityListParamsStatus("FAILURE")
	sources, targets, search, token, size := "jfrt@a, ,jfrt@b", "", "a", "tok", 7
	after, before := changed.Add(-time.Hour), changed
	list, err := g.GetMonitoringEntityList(ctx, gridgen.GetMonitoringEntityListRequestObject{
		Key: "sites", Params: gridgen.GetMonitoringEntityListParams{
			EntityType: "users", Status: &status, SourceJpds: &sources, TargetJpds: &targets, Search: &search,
			ModifiedAfter: &after, ModifiedBefore: &before, PageSize: &size, PageToken: &token,
		},
	})
	if got := wire(t, list); err != nil || got != `{"entities":[{"entity_id":"ana","entity_type":"users","targets":`+anaTargets+`}],"next_page_token":"next","total_count":4}` {
		t.Errorf("list %s, %v", got, err)
	}
	want := topology.EntityQuery{
		Type: "users", Status: "FAILURE", Sources: []string{"jfrt@a", "jfrt@b"}, Search: "a",
		Window: topology.Window{After: &after, Before: &before}, PageSize: 7, PageToken: "tok",
	}
	if m.key != "sites" || !reflect.DeepEqual(m.q, want) {
		t.Errorf("query %+v", m.q)
	}
	zero := 0
	if _, err := g.GetMonitoringEntityList(ctx, gridgen.GetMonitoringEntityListRequestObject{
		Key: "sites", Params: gridgen.GetMonitoringEntityListParams{EntityType: "users", PageSize: &zero},
	}); err != nil || m.q.PageSize != -1 || m.q.Sources != nil || m.q.Status != "" {
		t.Errorf("page_size 0 is refused, not the default: %+v, %v", m.q, err)
	}

	show := true
	summary, err := g.GetMonitoringSummary(ctx, gridgen.GetMonitoringSummaryRequestObject{
		Key: "sites", Params: gridgen.GetMonitoringSummaryParams{ModifiedAfter: &after, ShowSystemEntities: &show},
	})
	const summaryWire = `{"entity_types":[{"counts":{"failure":1,"in_progress":2,"success":3},"entity_type":"users"}],` +
		`"timestamp":"2026-12-01T09:30:00.123456789Z"}`
	if got := wire(t, summary); err != nil || got != summaryWire {
		t.Errorf("summary %s, %v", got, err)
	}
	if !m.system || m.w.After != &after || m.w.Before != nil {
		t.Errorf("summary window %+v system %v", m.w, m.system)
	}

	detail, err := g.GetMonitoringEntityDetail(ctx, gridgen.GetMonitoringEntityDetailRequestObject{
		Key: "sites", EntityType: "users", EntityId: "ana",
	})
	if got := wire(t, detail); err != nil || got != `{"entity_id":"ana","entity_type":"users","targets":`+anaTargets+`}` {
		t.Errorf("detail %s, %v", got, err)
	}
	if m.typ != "users" || m.id != "ana" {
		t.Errorf("detail asked for %s %s", m.typ, m.id)
	}
}

// TestUnitGridMonitoringErrors maps refusals to their statuses, and keeps
// the 501 without a monitor.
func TestUnitGridMonitoringErrors(t *testing.T) {
	ctx := t.Context()
	for kind, want := range map[error]int{
		kernel.ErrInvalid: http.StatusBadRequest, kernel.ErrNotFound: http.StatusNotFound,
	} {
		g := GridAPI{Monitoring: &monitor{err: &topology.Error{Kind: kind, Message: "no"}}}
		for name, err := range map[string]error{
			"list":    second(g.GetMonitoringEntityList(ctx, gridgen.GetMonitoringEntityListRequestObject{})),
			"summary": second(g.GetMonitoringSummary(ctx, gridgen.GetMonitoringSummaryRequestObject{})),
			"detail":  second(g.GetMonitoringEntityDetail(ctx, gridgen.GetMonitoringEntityDetailRequestObject{})),
		} {
			var e *apierror.Error
			if !errors.As(err, &e) || e.Status != want || e.Message != "no" {
				t.Errorf("%s %v: %v, want %d", name, kind, err, want)
			}
		}
	}
	var g GridAPI
	for name, err := range map[string]error{
		"list":    second(g.GetMonitoringEntityList(ctx, gridgen.GetMonitoringEntityListRequestObject{})),
		"summary": second(g.GetMonitoringSummary(ctx, gridgen.GetMonitoringSummaryRequestObject{})),
		"detail":  second(g.GetMonitoringEntityDetail(ctx, gridgen.GetMonitoringEntityDetailRequestObject{})),
	} {
		if !errors.Is(err, apierror.ErrNotImplemented) {
			t.Errorf("%s without a monitor: %v", name, err)
		}
	}
}
