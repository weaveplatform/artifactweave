package federationhttp

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/federation/api"
	"github.com/weaveplatform/artifactweave/internal/federation/core/topology"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	gridgen "github.com/weaveplatform/artifactweave/internal/platform/gen/grid"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

// topologies records what each call received and answers t or err.
type topologies struct {
	in    topology.TopologyInput
	patch topology.TopologyPatch
	key   string
	force bool
	t     api.GridTopology
	err   error
}

func (f *topologies) ListTopologies(context.Context) (topology.TopologyList, error) {
	return topology.TopologyList{Topologies: []api.GridTopology{f.t}, Eligible: 3}, f.err
}

func (f *topologies) GetTopology(_ context.Context, key string) (api.GridTopology, error) {
	f.key = key
	return f.t, f.err
}

func (f *topologies) CreateTopology(_ context.Context, in topology.TopologyInput) (api.GridTopology, error) {
	f.in = in
	return f.t, f.err
}

func (f *topologies) UpdateTopology(_ context.Context, key string, p topology.TopologyPatch, force bool) (api.GridTopology, error) {
	f.key, f.patch, f.force = key, p, force
	return f.t, f.err
}

func (f *topologies) DeleteTopology(_ context.Context, key string) error {
	f.key = key
	return f.err
}

var euGrid = api.GridTopology{
	Key: "eu", Name: "EU", Created: time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC),
	Modified: time.Date(2026, 11, 30, 13, 0, 0, 0, time.UTC),
	Sites: []api.GridSite{
		{
			Name: "Berlin", JPDID: "jfrt@b", Location: api.JPDLocation{CityName: "Berlin", CountryCode: "DE"},
			Status: api.SiteDisconnected, StatusDescription: "The peer has not answered a status read",
		},
		{Name: "jfrt@a", JPDID: "jfrt@a", Local: true, Status: api.SiteConnected},
	},
}

const euWire = `{"created":"2026-11-30T12:00:00Z","description":"","key":"eu","modified":"2026-11-30T13:00:00Z","name":"EU",` +
	`"sites":[{"is_current":false,"jpd_id":"jfrt@b","location":{"city_name":"Berlin","country_code":"DE"},` +
	`"site_name":"Berlin","status":"Disconnected","status_description":"The peer has not answered a status read"},` +
	`{"is_current":true,"jpd_id":"jfrt@a","location":{"city_name":"","country_code":""},` +
	`"site_name":"jfrt@a","status":"Connected","status_description":""}]}`

func wire(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestUnitGridTopologiesWire passes each request to the service and writes
// each topology with all of its fields, empty ones included.
func TestUnitGridTopologiesWire(t *testing.T) {
	f := &topologies{t: euGrid}
	g := GridAPI{Topologies: f}
	ctx := t.Context()

	list, err := g.ListGridTopologies(ctx, gridgen.ListGridTopologiesRequestObject{})
	if got := wire(t, list); err != nil || got != `{"eligible_jpd_count":3,"topologies":[`+euWire+`],"total":1}` {
		t.Errorf("list %s, %v", got, err)
	}
	get, err := g.GetGridTopology(ctx, gridgen.GetGridTopologyRequestObject{Key: "eu"})
	if got := wire(t, get); err != nil || got != euWire || f.key != "eu" {
		t.Errorf("get %s, %v, key %q", got, err, f.key)
	}
	description := "Europe"
	created, err := g.CreateGridTopology(ctx, gridgen.CreateGridTopologyRequestObject{Body: &gridgen.CreateTopologyRequest{
		Name: "EU", Description: &description, Sites: []gridgen.SiteRequest{{SiteName: "Berlin"}, {SiteName: "jfrt@a"}},
	}})
	if _, ok := created.(gridgen.CreateGridTopology201JSONResponse); !ok || err != nil || wire(t, created) != euWire {
		t.Errorf("create %T %s, %v", created, wire(t, created), err)
	}
	if f.in.Name != "EU" || f.in.Description != "Europe" || len(f.in.Sites) != 2 || f.in.Sites[1] != "jfrt@a" {
		t.Errorf("create input %+v", f.in)
	}
	if _, err := g.CreateGridTopology(ctx, gridgen.CreateGridTopologyRequestObject{Body: &gridgen.CreateTopologyRequest{Name: "x"}}); err != nil || f.in.Description != "" {
		t.Errorf("create without a description: %+v, %v", f.in, err)
	}
	force := true
	name := "Europe"
	updated, err := g.UpdateGridTopology(ctx, gridgen.UpdateGridTopologyRequestObject{
		Key: "eu", Params: gridgen.UpdateGridTopologyParams{Force: &force},
		Body: &gridgen.UpdateTopologyRequest{Name: &name, Sites: &[]gridgen.SiteRequest{{SiteName: "jfrt@a"}}},
	})
	if _, ok := updated.(gridgen.UpdateGridTopology200JSONResponse); !ok || err != nil {
		t.Errorf("update %T, %v", updated, err)
	}
	if f.key != "eu" || !f.force || *f.patch.Name != name || f.patch.Description != nil || len(*f.patch.Sites) != 1 {
		t.Errorf("update input %q %v %+v", f.key, f.force, f.patch)
	}
	if _, err := g.UpdateGridTopology(ctx, gridgen.UpdateGridTopologyRequestObject{
		Key: "eu", Body: &gridgen.UpdateTopologyRequest{},
	}); err != nil || f.force || f.patch.Sites != nil {
		t.Errorf("plain update %v %+v, %v", f.force, f.patch, err)
	}
	deleted, err := g.DeleteGridTopology(ctx, gridgen.DeleteGridTopologyRequestObject{Key: "eu"})
	if _, ok := deleted.(gridgen.DeleteGridTopology204Response); !ok || err != nil || f.key != "eu" {
		t.Errorf("delete %T, %v", deleted, err)
	}
}

// TestUnitGridTopologyValidationBody answers a refused create or update
// with the 400 body the spec gives them: a detail per failing site.
func TestUnitGridTopologyValidationBody(t *testing.T) {
	f := &topologies{err: &topology.Error{Kind: kernel.ErrInvalid, Message: "Topology validation failed", Details: []topology.Detail{{
		SourceSite: "jfrt@a", SourceSiteName: "jfrt@a", TargetSite: "Nowhere", Status: "unknown",
		Description: "No JPD named 'Nowhere' is known to this instance",
	}}}}
	g := GridAPI{Topologies: f}
	const want = `{"code":"BAD_REQUEST","details":[{"description":"No JPD named 'Nowhere' is known to this instance",` +
		`"source_site":"jfrt@a","source_site_name":"jfrt@a","status":"unknown","target_site":"Nowhere","target_site_name":""}],` +
		`"message":"Topology validation failed"}`
	created, err := g.CreateGridTopology(t.Context(), gridgen.CreateGridTopologyRequestObject{Body: &gridgen.CreateTopologyRequest{}})
	if _, ok := created.(gridgen.CreateGridTopology400JSONResponse); !ok || err != nil || wire(t, created) != want {
		t.Errorf("create %T %s, %v", created, wire(t, created), err)
	}
	updated, err := g.UpdateGridTopology(t.Context(), gridgen.UpdateGridTopologyRequestObject{Body: &gridgen.UpdateTopologyRequest{}})
	if _, ok := updated.(gridgen.UpdateGridTopology400JSONResponse); !ok || err != nil || wire(t, updated) != want {
		t.Errorf("update %T %s, %v", updated, wire(t, updated), err)
	}
	f.err = &topology.Error{Kind: kernel.ErrInvalid, Message: "Topology name is required"}
	created, err = g.CreateGridTopology(t.Context(), gridgen.CreateGridTopologyRequestObject{Body: &gridgen.CreateTopologyRequest{}})
	if err != nil || wire(t, created) != `{"code":"BAD_REQUEST","message":"Topology name is required"}` {
		t.Errorf("without details %s, %v", wire(t, created), err)
	}
}

// TestUnitGridTopologyErrors renders refusals with their own message and
// status, hides other causes behind a 500, refuses a missing body, and
// keeps the 501 without a service.
func TestUnitGridTopologyErrors(t *testing.T) {
	for _, c := range []struct {
		name   string
		err    error
		status int
	}{
		{"not found", &topology.Error{Kind: kernel.ErrNotFound, Message: "Topology 'eu' not found"}, http.StatusNotFound},
		{"conflict", &topology.Error{Kind: kernel.ErrConflict, Message: "Topology 'eu' is linked"}, http.StatusConflict},
		{"forbidden", kernel.ErrForbidden, http.StatusForbidden},
		{"store", errors.New("database is down"), http.StatusInternalServerError},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := GridAPI{Topologies: &topologies{err: c.err}}
			ctx := t.Context()
			for op, call := range map[string]func() error{
				"list": func() error {
					_, err := g.ListGridTopologies(ctx, gridgen.ListGridTopologiesRequestObject{})
					return err
				},
				"get": func() error { _, err := g.GetGridTopology(ctx, gridgen.GetGridTopologyRequestObject{}); return err },
				"delete": func() error {
					_, err := g.DeleteGridTopology(ctx, gridgen.DeleteGridTopologyRequestObject{})
					return err
				},
				"create": func() error {
					_, err := g.CreateGridTopology(ctx, gridgen.CreateGridTopologyRequestObject{Body: &gridgen.CreateTopologyRequest{}})
					return err
				},
				"update": func() error {
					_, err := g.UpdateGridTopology(ctx, gridgen.UpdateGridTopologyRequestObject{Body: &gridgen.UpdateTopologyRequest{}})
					return err
				},
			} {
				var typed *apierror.Error
				if err := call(); !errors.As(err, &typed) || typed.Status != c.status {
					t.Errorf("%s: %v, want %d", op, err, c.status)
				} else if c.status < http.StatusInternalServerError && typed.Message != c.err.Error() {
					t.Errorf("%s: message %q", op, typed.Message)
				}
			}
		})
	}
	invalid := topologyError(t.Context(), &topology.Error{Kind: kernel.ErrInvalid, Message: "bad"})
	if typed := (*apierror.Error)(nil); !errors.As(invalid, &typed) || typed.Status != http.StatusBadRequest || typed.Message != "bad" {
		t.Errorf("invalid outside a validation body: %v", invalid)
	}

	g := GridAPI{Topologies: &topologies{}}
	if _, err := g.CreateGridTopology(t.Context(), gridgen.CreateGridTopologyRequestObject{}); !errors.Is(err, errNoBody) {
		t.Errorf("create without a body: %v", err)
	}
	if _, err := g.UpdateGridTopology(t.Context(), gridgen.UpdateGridTopologyRequestObject{}); !errors.Is(err, errNoBody) {
		t.Errorf("update without a body: %v", err)
	}
	var none GridAPI
	for op, err := range map[string]error{
		"list":   second(none.ListGridTopologies(t.Context(), gridgen.ListGridTopologiesRequestObject{})),
		"get":    second(none.GetGridTopology(t.Context(), gridgen.GetGridTopologyRequestObject{})),
		"create": second(none.CreateGridTopology(t.Context(), gridgen.CreateGridTopologyRequestObject{})),
		"update": second(none.UpdateGridTopology(t.Context(), gridgen.UpdateGridTopologyRequestObject{})),
		"delete": second(none.DeleteGridTopology(t.Context(), gridgen.DeleteGridTopologyRequestObject{})),
	} {
		if !errors.Is(err, apierror.ErrNotImplemented) {
			t.Errorf("%s without a service: %v", op, err)
		}
	}
}

func second[T any](_ T, err error) error { return err }
