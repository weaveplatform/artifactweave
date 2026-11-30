package federationhttp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/federation/api"
	"github.com/weaveplatform/artifactweave/internal/federation/core/pairing"
	"github.com/weaveplatform/artifactweave/internal/federation/core/topology"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	pfedgen "github.com/weaveplatform/artifactweave/internal/platform/gen/pfed"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/baseurl"
)

type followerReader struct {
	jpds []api.JPD
	err  error
}

func (r *followerReader) Followers(context.Context) ([]api.JPD, error) { return r.jpds, r.err }

func (r *followerReader) Follower(_ context.Context, id string) (api.JPD, error) {
	if r.err != nil {
		return api.JPD{}, r.err
	}
	for _, j := range r.jpds {
		if j.FollowerID == id {
			return j, nil
		}
	}
	return api.JPD{}, topology.ErrNoFollower
}

// followerPairing records each call as "<op> <id> <base> <token> <self>".
type followerPairing struct {
	calls []string
	err   error
}

func (p *followerPairing) AddFollower(_ context.Context, id, base, token, self string) error {
	p.calls = append(p.calls, fmt.Sprintf("add %s %s %s %s", id, base, token, self))
	return p.err
}

func (p *followerPairing) UpdateFollower(_ context.Context, id, base, token, self string) error {
	p.calls = append(p.calls, fmt.Sprintf("update %s %s %s %s", id, base, token, self))
	return p.err
}

func (p *followerPairing) RemoveFollower(_ context.Context, id string) error {
	p.calls = append(p.calls, "remove "+id)
	return p.err
}

var follower = api.JPD{
	ID: "jfrt@b", FollowerID: "berlin", Name: "berlin", URL: "https://b.example", Status: api.JPDOnline,
}

// requestContext is the context of a request whose base URL is base.
func requestContext(t *testing.T, base string) context.Context {
	t.Helper()
	var ctx context.Context
	baseurl.Middleware(base)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		ctx = r.Context()
	})).ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil))
	return ctx
}

func wire(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestUnitPfedFollowersWire: the follower operations pass what the request
// carries to the pairing service with the base URL this instance pairs as,
// and answer the spec's shapes from the JPD view.
func TestUnitPfedFollowersWire(t *testing.T) {
	reader, pair := &followerReader{jpds: []api.JPD{follower}}, &followerPairing{}
	a := PfedAPI{Followers: reader, Pairing: pair}
	ctx := requestContext(t, "https://request.example")

	list, err := a.ListFollowerJpds(ctx, pfedgen.ListFollowerJpdsRequestObject{})
	if err != nil || wire(t, list) != `[{"id":"berlin","url":"https://b.example"}]` {
		t.Fatalf("list: %s, %v", wire(t, list), err)
	}
	tok, url := "tok", "https://b.example/"
	added, err := a.AddFollowerJpd(ctx, pfedgen.AddFollowerJpdRequestObject{
		Body: &pfedgen.CreateJpdRequest{Id: "berlin", Url: url, PairingToken: &tok},
	})
	if err != nil || wire(t, added) != `{"id":"berlin","url":"https://b.example"}` {
		t.Fatalf("add: %s, %v", wire(t, added), err)
	}
	if _, ok := added.(pfedgen.AddFollowerJpd201JSONResponse); !ok {
		t.Errorf("add answers %T", added)
	}
	got, err := a.GetFollowerJpd(ctx, pfedgen.GetFollowerJpdRequestObject{Id: "berlin"})
	if err != nil || wire(t, got) != `{"url":"https://b.example"}` {
		t.Fatalf("get: %s, %v", wire(t, got), err)
	}
	if res, err := a.UpdateFollowerJpd(ctx, pfedgen.UpdateFollowerJpdRequestObject{
		Id: "berlin", Body: &pfedgen.UpdateJpdRequest{Url: url, PairingToken: &tok},
	}); err != nil || res != (pfedgen.UpdateFollowerJpd204Response{}) {
		t.Fatalf("update: %v, %v", res, err)
	}
	if res, err := a.DeleteFollowerJpd(ctx, pfedgen.DeleteFollowerJpdRequestObject{Id: "berlin"}); err != nil ||
		res != (pfedgen.DeleteFollowerJpd204Response{}) {
		t.Fatalf("delete: %v, %v", res, err)
	}
	// A body that is absent passes empty fields on, which the pairing
	// service refuses after it checked the caller.
	if _, err := a.UpdateFollowerJpd(ctx, pfedgen.UpdateFollowerJpdRequestObject{Id: "berlin"}); err != nil {
		t.Fatal(err)
	}
	federated := a
	federated.FederatedBase = func(context.Context) (string, error) { return "https://federated.example", nil }
	if _, err := federated.DeleteFollowerJpd(ctx, pfedgen.DeleteFollowerJpdRequestObject{Id: "berlin"}); err != nil {
		t.Fatal(err)
	}
	if _, err := federated.AddFollowerJpd(ctx, pfedgen.AddFollowerJpdRequestObject{
		Body: &pfedgen.CreateJpdRequest{Id: "berlin", Url: url, PairingToken: &tok},
	}); err != nil {
		t.Fatal(err)
	}
	unset := a
	unset.FederatedBase = func(context.Context) (string, error) { return "", nil }
	if _, err := unset.UpdateFollowerJpd(ctx, pfedgen.UpdateFollowerJpdRequestObject{Id: "berlin"}); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"add berlin https://b.example/ tok https://request.example",
		"update berlin https://b.example/ tok https://request.example",
		"remove berlin",
		"update berlin   https://request.example",
		"remove berlin",
		"add berlin https://b.example/ tok https://federated.example",
		"update berlin   https://request.example",
	}
	if fmt.Sprint(pair.calls) != fmt.Sprint(want) {
		t.Errorf("calls\n%q\nwant\n%q", pair.calls, want)
	}
	empty, err := PfedAPI{Followers: &followerReader{}, Pairing: pair}.ListFollowerJpds(ctx, pfedgen.ListFollowerJpdsRequestObject{})
	if err != nil || wire(t, empty) != "[]" {
		t.Errorf("no followers: %s, %v", wire(t, empty), err)
	}
}

// TestUnitPfedFollowerErrors renders each error in pfed's envelope with the
// spec's status: refusals 400 with their reason, authority refusals as
// they are, an unknown id 404, a taken one 409, anything else a 500 that
// hides its cause; and keeps the 501 without a view or pairing service.
func TestUnitPfedFollowerErrors(t *testing.T) {
	ctx := t.Context()
	for _, c := range []struct {
		name    string
		err     error
		status  int
		message string
	}{
		{"refusal", &pairing.Refusal{Reason: "The pairing token was already used"}, 400, "The pairing token was already used"},
		{"unauthenticated", kernel.ErrUnauthenticated, 401, "Authentication is required"},
		{"forbidden", fmt.Errorf("pairing administrator: %w", kernel.ErrForbidden), 403, "Forbidden"},
		{"unknown", pairing.ErrNoFollower, 404, "No follower JPD has id berlin"},
		{"taken", pairing.ErrFollowerExists, 409, "A follower JPD with id berlin already exists"},
		{"store conflict", fmt.Errorf("record peer: %w", kernel.ErrConflict), 409, "A follower JPD with id berlin already exists"},
		{"follows", pairing.ErrAlreadyFollower, 409, "The instance is already a follower JPD under another id"},
		{"store", errors.New("database is down"), 500, "internal error"},
		{"typed 500", apierror.New(http.StatusServiceUnavailable, "secret detail"), 500, "internal error"},
	} {
		t.Run(c.name, func(t *testing.T) {
			a := PfedAPI{Followers: &followerReader{jpds: []api.JPD{follower}}, Pairing: &followerPairing{err: c.err}}
			_, err := a.DeleteFollowerJpd(ctx, pfedgen.DeleteFollowerJpdRequestObject{Id: "berlin"})
			var typed *apierror.Error
			if !errors.As(err, &typed) || typed.Status != c.status || typed.Message != c.message {
				t.Fatalf("error %v, want %d %q", err, c.status, c.message)
			}
		})
	}

	broken := PfedAPI{Followers: &followerReader{err: errors.New("down")}, Pairing: &followerPairing{}}
	var typed *apierror.Error
	if _, err := broken.ListFollowerJpds(ctx, pfedgen.ListFollowerJpdsRequestObject{}); !errors.As(err, &typed) || typed.Status != 500 {
		t.Errorf("list: %v", err)
	}
	if _, err := broken.GetFollowerJpd(ctx, pfedgen.GetFollowerJpdRequestObject{Id: "x"}); !errors.As(err, &typed) || typed.Status != 500 {
		t.Errorf("get: %v", err)
	}
	// The follower was added, but reading it back failed.
	if _, err := broken.AddFollowerJpd(ctx, pfedgen.AddFollowerJpdRequestObject{}); !errors.As(err, &typed) || typed.Status != 500 {
		t.Errorf("add read back: %v", err)
	}
	failing := PfedAPI{Followers: &followerReader{}, Pairing: &followerPairing{err: pairing.ErrNoFollower}}
	if _, err := failing.UpdateFollowerJpd(ctx, pfedgen.UpdateFollowerJpdRequestObject{Id: "x"}); !errors.As(err, &typed) || typed.Status != 404 {
		t.Errorf("update: %v", err)
	}
	if _, err := failing.AddFollowerJpd(ctx, pfedgen.AddFollowerJpdRequestObject{}); !errors.As(err, &typed) || typed.Status != 404 {
		t.Errorf("add: %v", err)
	}
	baseFails := PfedAPI{
		Followers: &followerReader{}, Pairing: &followerPairing{},
		FederatedBase: func(context.Context) (string, error) { return "", errors.New("config down") },
	}
	if _, err := baseFails.AddFollowerJpd(ctx, pfedgen.AddFollowerJpdRequestObject{}); !errors.As(err, &typed) || typed.Status != 500 {
		t.Errorf("add without a base URL: %v", err)
	}

	none := PfedAPI{}
	for i, err := range []error{
		func() error {
			_, err := none.ListFollowerJpds(ctx, pfedgen.ListFollowerJpdsRequestObject{})
			return err
		}(),
		func() error { _, err := none.AddFollowerJpd(ctx, pfedgen.AddFollowerJpdRequestObject{}); return err }(),
		func() error { _, err := none.GetFollowerJpd(ctx, pfedgen.GetFollowerJpdRequestObject{}); return err }(),
		func() error {
			_, err := none.UpdateFollowerJpd(ctx, pfedgen.UpdateFollowerJpdRequestObject{})
			return err
		}(),
		func() error {
			_, err := none.DeleteFollowerJpd(ctx, pfedgen.DeleteFollowerJpdRequestObject{})
			return err
		}(),
	} {
		if !errors.Is(err, apierror.ErrNotImplemented) {
			t.Errorf("operation %d without a view: %v", i, err)
		}
	}
}
