package federationhttp

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/internal/federation/core/topology"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	pfedgen "github.com/weaveplatform/artifactweave/internal/platform/gen/pfed"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

// federationManager records the federation it is given and answers fed.
type federationManager struct {
	created []topology.NewFederation
	calls   []string
	feds    []model.PlatformFederation
	err     error
}

func (m *federationManager) Create(_ context.Context, f topology.NewFederation) (model.PlatformFederation, error) {
	m.created = append(m.created, f)
	if m.err != nil {
		return model.PlatformFederation{}, m.err
	}
	return m.feds[0], nil
}

func (m *federationManager) List(context.Context) ([]model.PlatformFederation, error) {
	return m.feds, m.err
}

func (m *federationManager) Get(_ context.Context, id string) (model.PlatformFederation, error) {
	m.calls = append(m.calls, "get "+id)
	if m.err != nil {
		return model.PlatformFederation{}, m.err
	}
	return m.feds[0], nil
}

func (m *federationManager) Delete(_ context.Context, id string) error {
	m.calls = append(m.calls, "delete "+id)
	return m.err
}

var curation = model.PlatformFederation{
	ID: "fed-1", Name: "curation", Description: "edges",
	ConnectionGroups: map[string][]string{"source-jpd": {"berlin", "cardiff"}},
	Entities:         []string{"catalog.customLabels", "xray.curationCondition", "xray.curationPkgType", "xray.curationPolicy"},
}

const curationWire = `{"connection_groups":{"source-jpd":{"target_jpd_ids":["berlin","cardiff"]}},` +
	`"description":"edges","entities":[{"type":"catalog.customLabels"},{"type":"xray.curationCondition"},` +
	`{"type":"xray.curationPkgType"},{"type":"xray.curationPolicy"}],"id":"fed-1","name":"curation"}`

// TestUnitPfedFederationsWire: the federation operations pass the body's
// fields on as they are, a missing follower list as nil, and answer the
// spec's shapes, every field present.
func TestUnitPfedFederationsWire(t *testing.T) {
	ctx := t.Context()
	m := &federationManager{feds: []model.PlatformFederation{curation}}
	a := PfedAPI{Federations: m}

	list, err := a.ListFederations(ctx, pfedgen.ListFederationsRequestObject{})
	if err != nil || wire(t, list) != `[{"id":"fed-1","name":"curation"}]` {
		t.Fatalf("list: %s, %v", wire(t, list), err)
	}
	desc := "edges"
	created, err := a.CreateFederation(ctx, pfedgen.CreateFederationRequestObject{Body: &pfedgen.CreateFederationRequest{
		Name: "curation", Description: &desc,
		ConnectionGroups: map[string]pfedgen.ConnectionGroup{
			"source-jpd": {TargetJpdIds: []string{"berlin", "cardiff"}},
			"eu":         {},
		},
		Entities: []pfedgen.EntityConfig{{Type: pfedgen.XrayCurationPolicy}, {Type: "users"}},
	}})
	if err != nil || wire(t, created) != curationWire {
		t.Fatalf("create: %s, %v", wire(t, created), err)
	}
	if _, ok := created.(pfedgen.CreateFederation201JSONResponse); !ok {
		t.Errorf("create answers %T", created)
	}
	in := m.created[0]
	if in.Name != "curation" || in.Description != "edges" || fmt.Sprint(in.Groups) != "map[eu:[] source-jpd:[berlin cardiff]]" ||
		in.Groups["eu"] != nil || fmt.Sprint(in.Entities) != "[xray.curationPolicy users]" {
		t.Errorf("passed on %+v", in)
	}
	// An absent body passes nothing on, which the service refuses after it
	// checked the caller.
	if _, err := a.CreateFederation(ctx, pfedgen.CreateFederationRequestObject{}); err != nil {
		t.Fatal(err)
	}
	if in := m.created[1]; in.Name != "" || in.Groups != nil || in.Entities != nil {
		t.Errorf("an absent body passed on %+v", in)
	}

	got, err := a.GetFederation(ctx, pfedgen.GetFederationRequestObject{Id: "fed-1"})
	if err != nil || wire(t, got) != curationWire {
		t.Fatalf("get: %s, %v", wire(t, got), err)
	}
	if res, err := a.DeleteFederation(ctx, pfedgen.DeleteFederationRequestObject{Id: "fed-1"}); err != nil ||
		res != (pfedgen.DeleteFederation204Response{}) {
		t.Fatalf("delete: %v, %v", res, err)
	}
	if fmt.Sprint(m.calls) != "[get fed-1 delete fed-1]" {
		t.Errorf("calls %v", m.calls)
	}

	// A federation whose followers were all removed shows an empty list,
	// and one without a description an empty one.
	bare := model.PlatformFederation{ID: "fed-2", Name: "bare", ConnectionGroups: map[string][]string{"source-jpd": nil}}
	got, err = PfedAPI{Federations: &federationManager{feds: []model.PlatformFederation{bare}}}.GetFederation(
		ctx, pfedgen.GetFederationRequestObject{Id: "fed-2"})
	if err != nil || wire(t, got) !=
		`{"connection_groups":{"source-jpd":{"target_jpd_ids":[]}},"description":"","entities":[],"id":"fed-2","name":"bare"}` {
		t.Errorf("bare: %s, %v", wire(t, got), err)
	}
	empty, err := PfedAPI{Federations: &federationManager{}}.ListFederations(ctx, pfedgen.ListFederationsRequestObject{})
	if err != nil || wire(t, empty) != "[]" {
		t.Errorf("no federations: %s, %v", wire(t, empty), err)
	}
}

// TestUnitPfedFederationErrors renders each error in pfed's envelope with
// the spec's status, and keeps the 501 without a federation service.
func TestUnitPfedFederationErrors(t *testing.T) {
	ctx := t.Context()
	for _, c := range []struct {
		name    string
		err     error
		status  int
		message string
	}{
		{"refusal", &topology.FederationRefusal{Reason: "name is required"}, 400, "name is required"},
		{"unauthenticated", kernel.ErrUnauthenticated, 401, "Authentication is required"},
		{"forbidden", fmt.Errorf("pairing administrator: %w", kernel.ErrForbidden), 403, "Forbidden"},
		{"unknown", topology.ErrNoFederation, 404, "No federation has id fed-9"},
		{"taken", topology.ErrFederationExists, 409, "A federation named fed-9 already exists"},
		{"store", errors.New("database is down"), 500, "internal error"},
		{"typed 500", apierror.New(http.StatusServiceUnavailable, "secret detail"), 500, "internal error"},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := PfedAPI{Federations: &federationManager{err: c.err}}.GetFederation(
				ctx, pfedgen.GetFederationRequestObject{Id: "fed-9"})
			var typed *apierror.Error
			if !errors.As(err, &typed) || typed.Status != c.status || typed.Message != c.message {
				t.Fatalf("error %v, want %d %q", err, c.status, c.message)
			}
		})
	}

	failing := PfedAPI{Federations: &federationManager{err: topology.ErrFederationExists}}
	var typed *apierror.Error
	_, err := failing.CreateFederation(ctx, pfedgen.CreateFederationRequestObject{
		Body: &pfedgen.CreateFederationRequest{Name: "curation"},
	})
	if !errors.As(err, &typed) || typed.Status != 409 || typed.Message != "A federation named curation already exists" {
		t.Errorf("create: %v", err)
	}
	broken := PfedAPI{Federations: &federationManager{err: errors.New("down")}}
	if _, err := broken.ListFederations(ctx, pfedgen.ListFederationsRequestObject{}); !errors.As(err, &typed) || typed.Status != 500 {
		t.Errorf("list: %v", err)
	}
	if _, err := failing.DeleteFederation(ctx, pfedgen.DeleteFederationRequestObject{Id: "x"}); !errors.As(err, &typed) ||
		typed.Status != 409 {
		t.Errorf("delete: %v", err)
	}

	none := PfedAPI{}
	for i, err := range []error{
		func() error {
			_, err := none.ListFederations(ctx, pfedgen.ListFederationsRequestObject{})
			return err
		}(),
		func() error {
			_, err := none.CreateFederation(ctx, pfedgen.CreateFederationRequestObject{})
			return err
		}(),
		func() error { _, err := none.GetFederation(ctx, pfedgen.GetFederationRequestObject{}); return err }(),
		func() error {
			_, err := none.DeleteFederation(ctx, pfedgen.DeleteFederationRequestObject{})
			return err
		}(),
	} {
		if !errors.Is(err, apierror.ErrNotImplemented) {
			t.Errorf("operation %d without a service: %v", i, err)
		}
	}
}
