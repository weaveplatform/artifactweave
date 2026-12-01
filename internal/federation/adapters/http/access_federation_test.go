package federationhttp

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/federation/core/accessfed"
	"github.com/weaveplatform/artifactweave/internal/federation/core/federated"
	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	accessgen "github.com/weaveplatform/artifactweave/internal/platform/gen/access"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

// accessTargets records what the operations pass and answers with its
// fields; each err refuses the call it names.
type accessTargets struct {
	targets  []model.AccessFederationTarget
	peer     model.Peer
	outcome  accessfed.BroadcastOutcome
	admit    error
	peerErr  error
	urlsErr  error
	err      error
	validate error

	registered []model.AccessFederationTarget
	patches    []accessfed.Patch
	calls      []string
}

func (s *accessTargets) Admit(context.Context) error { return s.admit }

func (s *accessTargets) List(context.Context) ([]model.AccessFederationTarget, error) {
	return s.targets, s.err
}

func (s *accessTargets) Get(_ context.Context, name string) (model.AccessFederationTarget, error) {
	s.calls = append(s.calls, "get "+name)
	if s.err != nil {
		return model.AccessFederationTarget{}, s.err
	}
	return s.targets[0], nil
}

func (s *accessTargets) Register(_ context.Context, t model.AccessFederationTarget) (model.AccessFederationTarget, error) {
	s.registered = append(s.registered, t)
	return t, s.err
}

func (s *accessTargets) Patch(_ context.Context, name string, p accessfed.Patch) (model.AccessFederationTarget, error) {
	s.calls = append(s.calls, "patch "+name)
	s.patches = append(s.patches, p)
	if s.err != nil {
		return model.AccessFederationTarget{}, s.err
	}
	return s.targets[0], nil
}

func (s *accessTargets) Delete(_ context.Context, name string) error {
	s.calls = append(s.calls, "delete "+name)
	return s.err
}

func (s *accessTargets) Validate(_ context.Context, peer string) error {
	s.calls = append(s.calls, "validate "+peer)
	return s.validate
}

func (s *accessTargets) Broadcast(_ context.Context, name string) (accessfed.BroadcastOutcome, error) {
	s.calls = append(s.calls, "broadcast "+name)
	return s.outcome, s.err
}

func (s *accessTargets) Peer(_ context.Context, url string) (model.Peer, error) {
	s.calls = append(s.calls, "peer "+url)
	return s.peer, s.peerErr
}

func (s *accessTargets) URLs(context.Context) (map[string]string, error) {
	return map[string]string{s.peer.InstanceID: accessfed.AccessURL(s.peer.BaseURL)}, s.urlsErr
}

var (
	berlinPeer   = model.Peer{InstanceID: "jfrt@b", BaseURL: "https://berlin.example"}
	berlinTarget = model.AccessFederationTarget{
		Name: "berlin", PeerInstanceID: "jfrt@b", Active: true, ForceOverride: true,
		Entities:     []model.FederatedEntity{model.EntityUsers, model.EntityProjects},
		GroupFilters: model.PatternFilter{Include: []string{"dev*"}},
	}
)

const berlinWire = `{"active":true,"entities":["users","projects"],` +
	`"group_filters":{"exclude_patterns":[],"include_patterns":["dev*"]},"name":"berlin",` +
	`"permission_filters":{"exclude_patterns":[],"include_patterns":[]},"url":"https://berlin.example/access"}`

func ptr[T any](v T) *T { return &v }

// TestUnitAccessFederationWire: the operations read the wire's lowercase
// entity names and filters, default a registration to 7.x's four types,
// active, resolve the URL to its peer, and answer every target with its
// peer's Access URL and never force_override.
func TestUnitAccessFederationWire(t *testing.T) {
	ctx := t.Context()
	s := &accessTargets{targets: []model.AccessFederationTarget{berlinTarget}, peer: berlinPeer}
	a := AccessFederationAPI{Targets: s}

	list, err := a.GetAllAccessFederations(ctx, accessgen.GetAllAccessFederationsRequestObject{})
	if err != nil || wire(t, list) != `{"targets":[`+berlinWire+`]}` {
		t.Fatalf("list: %s, %v", wire(t, list), err)
	}
	got, err := a.GetAccessFederation(ctx, accessgen.GetAccessFederationRequestObject{ServerName: "berlin"})
	if err != nil || wire(t, got) != berlinWire {
		t.Fatalf("get: %s, %v", wire(t, got), err)
	}

	created, err := a.RegisterAccessFederation(ctx, accessgen.RegisterAccessFederationRequestObject{
		Body: &accessgen.FederationTargetCreate{Name: "b2", Url: "https://berlin.example/access"},
	})
	if err != nil || wire(t, created) != `{"active":true,"entities":["users","groups","permissions","tokens"],`+
		`"group_filters":{"exclude_patterns":[],"include_patterns":[]},"name":"b2",`+
		`"permission_filters":{"exclude_patterns":[],"include_patterns":[]},"url":"https://berlin.example/access"}` {
		t.Fatalf("register with defaults: %s, %v", wire(t, created), err)
	}
	if r := s.registered[0]; r.PeerInstanceID != "jfrt@b" || r.ForceOverride || !r.Active {
		t.Errorf("registered %+v", r)
	}
	entities := []accessgen.FederationTargetCreateEntities{"environments", "tokens"}
	if _, err := a.RegisterAccessFederation(ctx, accessgen.RegisterAccessFederationRequestObject{
		Body: &accessgen.FederationTargetCreate{
			Name: "b3", Url: "https://berlin.example/access", Active: ptr(false), ForceOverride: ptr(true),
			Entities:          &entities,
			PermissionFilters: &accessgen.PatternFilter{IncludePatterns: &[]string{"p*"}, ExcludePatterns: &[]string{"px"}},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if r := s.registered[1]; !r.ForceOverride || r.Active || fmt.Sprint(r.Entities) != "[ENVIRONMENTS TOKENS]" ||
		fmt.Sprint(r.PermissionFilters) != "{[p*] [px]}" {
		t.Errorf("registered %+v", r)
	}

	updEntities := []accessgen.FederationTargetUpdateEntities{"groups"}
	updated, err := a.UpdateAccessFederation(ctx, accessgen.UpdateAccessFederationRequestObject{
		ServerName: "berlin",
		ApplicationMergePatchPlusJSONBody: &accessgen.FederationTargetUpdate{
			Active: ptr(false), Entities: &updEntities, Name: ptr("berlin"), Url: ptr("https://berlin.example/access"),
			GroupFilters:      &accessgen.PatternFilter{ExcludePatterns: &[]string{"ops*"}},
			PermissionFilters: &accessgen.PatternFilter{},
		},
	})
	if err != nil || wire(t, updated) != berlinWire {
		t.Fatalf("update: %s, %v", wire(t, updated), err)
	}
	p := s.patches[0]
	if !(*p.Active == false && fmt.Sprint(*p.Entities) == "[GROUPS]" && *p.Name == "berlin" &&
		fmt.Sprint(*p.GroupFilters) == "{[] [ops*]}" && fmt.Sprint(*p.PermissionFilters) == "{[] []}") {
		t.Errorf("patch %+v", p)
	}
	if _, err := a.UpdateAccessFederation(ctx, accessgen.UpdateAccessFederationRequestObject{
		ServerName: "berlin", JSONBody: &accessgen.FederationTargetUpdate{},
	}); err != nil || s.patches[1] != (accessfed.Patch{}) {
		t.Errorf("an empty patch: %+v, %v", s.patches[1], err)
	}

	if out, err := a.DeleteAccessFederation(ctx, accessgen.DeleteAccessFederationRequestObject{ServerName: "berlin"}); err != nil ||
		out != (accessgen.DeleteAccessFederation204Response{}) {
		t.Errorf("delete: %v, %v", out, err)
	}
	if out, err := a.ValidateFederationTarget(ctx, accessgen.ValidateFederationTargetRequestObject{
		Body: &accessgen.FederationValidateRequest{Url: "https://berlin.example/access"},
	}); err != nil || out != (accessgen.ValidateFederationTarget204Response{}) {
		t.Errorf("validate: %v, %v", out, err)
	}
	for outcome, want := range map[accessfed.BroadcastOutcome]any{
		accessfed.BroadcastQueued:     accessgen.FullBroadcastAccessFederation202Response{},
		accessfed.BroadcastSent:       accessgen.FullBroadcastAccessFederation204Response{},
		accessfed.BroadcastCurrent:    accessgen.FullBroadcastAccessFederation304Response{},
		accessfed.BroadcastIneligible: accessgen.FullBroadcastAccessFederation304Response{},
	} {
		s.outcome = outcome
		out, err := a.FullBroadcastAccessFederation(ctx, accessgen.FullBroadcastAccessFederationRequestObject{ServerName: "berlin"})
		if err != nil || out != want {
			t.Errorf("broadcast %v: %T, %v", outcome, out, err)
		}
	}
	// A target whose peer was unpaired since has no url.
	s.peer = model.Peer{}
	if got, err := a.GetAccessFederation(ctx, accessgen.GetAccessFederationRequestObject{ServerName: "berlin"}); err != nil ||
		wire(t, got) != `{"active":true,"entities":["users","projects"],"group_filters":{"exclude_patterns":[],"include_patterns":["dev*"]},`+
			`"name":"berlin","permission_filters":{"exclude_patterns":[],"include_patterns":[]}}` {
		t.Errorf("a target without its peer: %s, %v", wire(t, got), err)
	}
}

// refusal returns err's status and message, or fails.
func refusal(t *testing.T, err error) (int, string) {
	t.Helper()
	var e *apierror.Error
	if !errors.As(err, &e) {
		t.Fatalf("%v is not an API error", err)
	}
	return e.Status, e.Message
}

// TestUnitAccessFederationRefusals: each refusal answers its status in the
// access envelope, the caller first, before a body or name is read.
func TestUnitAccessFederationRefusals(t *testing.T) {
	ctx := t.Context()
	url := "https://nowhere.example/access"
	body := &accessgen.FederationTargetCreate{Name: "t", Url: url}
	robots := []accessgen.FederationTargetCreateEntities{"robots"}
	upper := []accessgen.FederationTargetCreateEntities{"USERS"}
	twice := []accessgen.FederationTargetUpdateEntities{"users", "users"}
	type call func(a AccessFederationAPI) error
	register := func(b *accessgen.FederationTargetCreate) call {
		return func(a AccessFederationAPI) error {
			_, err := a.RegisterAccessFederation(ctx, accessgen.RegisterAccessFederationRequestObject{Body: b})
			return err
		}
	}
	validate := func(b *accessgen.FederationValidateRequest) call {
		return func(a AccessFederationAPI) error {
			_, err := a.ValidateFederationTarget(ctx, accessgen.ValidateFederationTargetRequestObject{Body: b})
			return err
		}
	}
	get := func(name string) call {
		return func(a AccessFederationAPI) error {
			_, err := a.GetAccessFederation(ctx, accessgen.GetAccessFederationRequestObject{ServerName: name})
			return err
		}
	}
	update := func(name string, b *accessgen.FederationTargetUpdate) call {
		return func(a AccessFederationAPI) error {
			_, err := a.UpdateAccessFederation(ctx, accessgen.UpdateAccessFederationRequestObject{ServerName: name, JSONBody: b})
			return err
		}
	}
	del := func(name string) call {
		return func(a AccessFederationAPI) error {
			_, err := a.DeleteAccessFederation(ctx, accessgen.DeleteAccessFederationRequestObject{ServerName: name})
			return err
		}
	}
	broadcast := func(name string) call {
		return func(a AccessFederationAPI) error {
			_, err := a.FullBroadcastAccessFederation(ctx, accessgen.FullBroadcastAccessFederationRequestObject{ServerName: name})
			return err
		}
	}
	list := func(a AccessFederationAPI) error {
		_, err := a.GetAllAccessFederations(ctx, accessgen.GetAllAccessFederationsRequestObject{})
		return err
	}
	boom := errors.New("boom")
	for _, c := range []struct {
		name    string
		s       accessTargets
		call    call
		status  int
		message string
	}{
		{"register forbidden", accessTargets{admit: kernel.ErrForbidden}, register(nil), 403, "Forbidden"},
		{"register no body", accessTargets{}, register(nil), 400, "A JSON request body is required"},
		{"register no name", accessTargets{}, register(&accessgen.FederationTargetCreate{Url: url}), 400, "name is required"},
		{"register no url", accessTargets{}, register(&accessgen.FederationTargetCreate{Name: "t"}), 400, "url is required"},
		{
			"register unknown entity",
			accessTargets{},
			register(&accessgen.FederationTargetCreate{Name: "t", Url: url, Entities: &robots}), 400,
			`entities: "robots" is not one of users, groups, permissions, tokens, projects, environments`,
		},
		{
			"register upper case entity",
			accessTargets{},
			register(&accessgen.FederationTargetCreate{Name: "t", Url: url, Entities: &upper}), 400,
			`entities: "USERS" is not one of users, groups, permissions, tokens, projects, environments`,
		},
		{
			"register unpaired",
			accessTargets{peerErr: accessfed.ErrUnpaired},
			register(body), 400,
			"No peer paired with this instance for access-federation has the URL " + url,
		},
		{"register peer read fails", accessTargets{peerErr: boom}, register(body), 500, "internal error"},
		{
			"register taken",
			accessTargets{err: kernel.ErrConflict},
			register(body), 409,
			"A federation target named t, or for the same peer, already exists",
		},
		{
			"register unpaired since",
			accessTargets{err: accessfed.ErrUnpaired},
			register(body), 400,
			"The peer of federation target t is not paired for access-federation",
		},
		{"register invalid", accessTargets{err: kernel.ErrInvalid}, register(body), 400, "Invalid federation target t"},
		{"validate unauthenticated", accessTargets{admit: kernel.ErrUnauthenticated}, validate(nil), 401, "Authentication is required"},
		{"validate no body", accessTargets{}, validate(nil), 400, "url is required"},
		{"validate blank url", accessTargets{}, validate(&accessgen.FederationValidateRequest{Url: " "}), 400, "url is required"},
		{
			"validate unpaired here",
			accessTargets{peerErr: accessfed.ErrUnpaired},
			validate(&accessgen.FederationValidateRequest{Url: url}), 400,
			"No peer paired with this instance for access-federation has the URL " + url,
		},
		{
			"validate unpaired there",
			accessTargets{peer: berlinPeer, validate: accessfed.ErrUnpaired},
			validate(&accessgen.FederationValidateRequest{Url: url}), 400,
			"The peer at " + url + " does not hold an access-federation pairing with this instance",
		},
		{
			"validate unreachable",
			accessTargets{peer: berlinPeer, validate: fmt.Errorf("%w: eof", federated.ErrUnavailable)},
			validate(&accessgen.FederationValidateRequest{Url: url}), 400,
			"The peer at " + url + " did not answer a signed status read",
		},
		{
			"validate fails",
			accessTargets{peer: berlinPeer, validate: kernel.ErrStore},
			validate(&accessgen.FederationValidateRequest{Url: url}), 500, "internal error",
		},
		{"list forbidden", accessTargets{err: kernel.ErrForbidden}, list, 403, "Forbidden"},
		{"list urls fail", accessTargets{urlsErr: boom}, list, 500, "internal error"},
		{"get forbidden before a blank name", accessTargets{admit: kernel.ErrForbidden}, get(""), 403, "Forbidden"},
		{"get blank", accessTargets{}, get(" "), 400, "Server name is blank"},
		{"get absent", accessTargets{err: kernel.ErrNotFound}, get("x"), 404, "Federation target x not found"},
		{
			"get urls fail",
			accessTargets{targets: []model.AccessFederationTarget{berlinTarget}, urlsErr: boom},
			get("berlin"), 500, "internal error",
		},
		{"update blank", accessTargets{}, update("", &accessgen.FederationTargetUpdate{}), 400, "Server name is blank"},
		{"update no body", accessTargets{}, update("x", nil), 400, "A JSON request body is required"},
		{
			"update repeated entity",
			accessTargets{},
			update("x", &accessgen.FederationTargetUpdate{Entities: &twice}), 400,
			`entities: "users" is listed more than once`,
		},
		{
			"update renamed",
			accessTargets{err: accessfed.ErrNameFixed},
			update("x", &accessgen.FederationTargetUpdate{}), 400,
			"The name of federation target x cannot be changed",
		},
		{
			"update moved",
			accessTargets{err: accessfed.ErrURLFixed},
			update("x", &accessgen.FederationTargetUpdate{}), 400,
			"The url of federation target x cannot be changed",
		},
		{
			"update absent",
			accessTargets{err: kernel.ErrNotFound},
			update("x", &accessgen.FederationTargetUpdate{}), 404,
			"Federation target x not found",
		},
		{
			"update urls fail",
			accessTargets{targets: []model.AccessFederationTarget{berlinTarget}, urlsErr: boom},
			update("berlin", &accessgen.FederationTargetUpdate{}), 500, "internal error",
		},
		{"delete blank", accessTargets{}, del(""), 400, "Server name is blank"},
		{"delete absent", accessTargets{err: kernel.ErrNotFound}, del("x"), 404, "Federation target x not found"},
		{"broadcast blank", accessTargets{}, broadcast(""), 400, "Server name is blank"},
		{"broadcast absent", accessTargets{err: kernel.ErrNotFound}, broadcast("x"), 404, "Federation target x not found"},
		{
			"broadcast unpaired",
			accessTargets{err: accessfed.ErrUnpaired},
			broadcast("x"), 400,
			"The peer of federation target x is not paired for access-federation",
		},
		{
			"broadcast refused",
			accessTargets{err: fmt.Errorf("full broadcast: %w", &federated.RemoteRefusal{Status: 409, Message: "busy"})},
			broadcast("x"), 400, "Federation target x refused the full broadcast (409): busy",
		},
		{"broadcast fails", accessTargets{err: boom}, broadcast("x"), 500, "internal error"},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := c.s
			status, message := refusal(t, c.call(AccessFederationAPI{Targets: &s}))
			if status != c.status || message != c.message {
				t.Errorf("%d %q, want %d %q", status, message, c.status, c.message)
			}
			if c.s.admit != nil && len(s.calls)+len(s.registered) != 0 {
				t.Errorf("a refused caller reached %v", s.calls)
			}
		})
	}
}

// TestUnitAccessFederationUnserved: without the target service every
// operation keeps the generated 501.
func TestUnitAccessFederationUnserved(t *testing.T) {
	ctx := t.Context()
	var a AccessFederationAPI
	for name, err := range map[string]error{
		"list": func() error {
			_, err := a.GetAllAccessFederations(ctx, accessgen.GetAllAccessFederationsRequestObject{})
			return err
		}(),
		"register": func() error {
			_, err := a.RegisterAccessFederation(ctx, accessgen.RegisterAccessFederationRequestObject{})
			return err
		}(),
		"validate": func() error {
			_, err := a.ValidateFederationTarget(ctx, accessgen.ValidateFederationTargetRequestObject{})
			return err
		}(),
		"get": func() error {
			_, err := a.GetAccessFederation(ctx, accessgen.GetAccessFederationRequestObject{})
			return err
		}(),
		"update": func() error {
			_, err := a.UpdateAccessFederation(ctx, accessgen.UpdateAccessFederationRequestObject{})
			return err
		}(),
		"delete": func() error {
			_, err := a.DeleteAccessFederation(ctx, accessgen.DeleteAccessFederationRequestObject{})
			return err
		}(),
		"broadcast": func() error {
			_, err := a.FullBroadcastAccessFederation(ctx, accessgen.FullBroadcastAccessFederationRequestObject{})
			return err
		}(),
	} {
		if !errors.Is(err, apierror.ErrNotImplemented) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if status, _ := refusal(t, apierror.ErrNotImplemented); status != http.StatusNotImplemented {
		t.Errorf("501 stub answers %d", status)
	}
}
