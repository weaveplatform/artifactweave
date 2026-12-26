package peer_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"

	peeradapter "github.com/weaveplatform/artifactweave/internal/federation/adapters/peer"
	"github.com/weaveplatform/artifactweave/internal/federation/core/federated"
	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	corepeer "github.com/weaveplatform/artifactweave/internal/federation/core/peer"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	peergen "github.com/weaveplatform/artifactweave/internal/platform/gen/peer"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/middleware"
)

type receiver struct {
	err  error
	got  string
	from string
	// stamp and forced are what the configuration arrived under; held is
	// the stamp Apply answers.
	stamp  model.ConfigStamp
	forced bool
	held   model.ConfigStamp
}

func (r *receiver) Apply(
	_ context.Context, caller model.Peer, key string, _ map[string]any, stamp model.ConfigStamp, forced bool,
) (model.ConfigStamp, error) {
	r.got, r.from, r.stamp, r.forced = key, caller.InstanceID, stamp, forced
	return r.held, r.err
}

// PUT /repositories/{repoKey} answers the receiver's outcome as the peer
// API documents it (#1930).
func TestUnitRepositoryServerAnswers(t *testing.T) {
	ctx := corepeer.WithCaller(t.Context(), model.Peer{InstanceID: "b"})
	body := &peergen.PutRepositoryConfigurationJSONRequestBody{Stream: "repo:fed", Configuration: map[string]any{"rclass": "federated"}}
	rcv := &receiver{}
	srv := peeradapter.RepositoryServer{Receiver: rcv}
	resp, err := srv.PutRepositoryConfiguration(ctx, peergen.PutRepositoryConfigurationRequestObject{RepoKey: "fed", Body: body})
	if _, ok := resp.(peergen.PutRepositoryConfiguration204Response); err != nil || !ok || rcv.got != "fed" || rcv.from != "b" {
		t.Fatalf("applied: %T %v %+v", resp, err, rcv)
	}
	for _, tc := range []struct {
		err    error
		status int
	}{
		{&federated.RefusalError{Message: "no"}, http.StatusBadRequest},
		{federated.ErrNotFederatedPeer, http.StatusForbidden},
		{federated.ErrOtherRepository, http.StatusConflict},
	} {
		rcv.err = tc.err
		_, err := srv.PutRepositoryConfiguration(ctx, peergen.PutRepositoryConfigurationRequestObject{RepoKey: "fed", Body: body})
		var e *apierror.Error
		if !errors.As(err, &e) || e.Status != tc.status {
			t.Errorf("%v answered %v, want %d", tc.err, err, tc.status)
		}
	}
	rcv.err = kernel.ErrStore
	if _, err := srv.PutRepositoryConfiguration(ctx, peergen.PutRepositoryConfigurationRequestObject{RepoKey: "fed", Body: body}); !errors.Is(err, kernel.ErrStore) {
		t.Errorf("store failure: %v", err)
	}
	var e *apierror.Error
	if _, err := srv.PutRepositoryConfiguration(ctx, peergen.PutRepositoryConfigurationRequestObject{RepoKey: "fed"}); !errors.As(err, &e) || e.Status != http.StatusBadRequest {
		t.Errorf("no body: %v", err)
	}
	if _, err := srv.PutRepositoryConfiguration(
		t.Context(),
		peergen.PutRepositoryConfigurationRequestObject{RepoKey: "fed", Body: body},
	); !errors.As(err, &e) ||
		e.Status != http.StatusUnauthorized {
		t.Errorf("unsigned: %v", err)
	}
}

type repositoryAPI struct {
	peergen.UnimplementedStrict
	s peeradapter.RepositoryServer
}

func (a repositoryAPI) PutRepositoryConfiguration(
	ctx context.Context,
	r peergen.PutRepositoryConfigurationRequestObject,
) (peergen.PutRepositoryConfigurationResponseObject, error) {
	return a.s.PutRepositoryConfiguration(ctx, r)
}

// configRemote is a peer serving rcv behind the signed transport, and the
// ConfigRemote that calls it.
func configRemote(t *testing.T, rcv *receiver) (*remote, peeradapter.ConfigRemote) {
	t.Helper()
	rm := newRemote(t)
	r := chi.NewRouter()
	opts := peergen.StrictHTTPServerOptions{
		RequestErrorHandlerFunc:  middleware.BindingError(http.StatusBadRequest),
		ResponseErrorHandlerFunc: middleware.BindingError(http.StatusInternalServerError),
	}
	peergen.HandlerWithOptions(
		peergen.NewStrictHandlerWithOptions(repositoryAPI{s: peeradapter.RepositoryServer{Receiver: rcv}}, nil, opts),
		peergen.ChiServerOptions{
			BaseURL: peeradapter.Prefix, BaseRouter: r,
			ErrorHandlerFunc: middleware.BindingError(http.StatusBadRequest),
		},
	)
	rm.handler = r.ServeHTTP
	return rm, peeradapter.ConfigRemote{Factory: rm.factory(t, peeradapter.ClientOptions{Attempts: 1})}
}

// TestUnitConfigurationStampOnTheWire sends a configuration through the
// signed transport and holds what crosses it (#2711): the stamp and the
// force reach the receiver as sent, a member that sends no stamp arrives
// unstamped, and the stamp a member answers a forced send with comes back.
func TestUnitConfigurationStampOnTheWire(t *testing.T) {
	rcv := &receiver{}
	rm, cr := configRemote(t, rcv)
	cfg := map[string]any{"rclass": "federated"}
	var sent http.Header
	rm.before = func(_ http.ResponseWriter, r *http.Request) bool {
		sent = r.Header.Clone()
		return false
	}
	put := func(stamp model.ConfigStamp, forced bool) (model.ConfigStamp, error) {
		t.Helper()
		return cr.PutConfiguration(t.Context(), rm.peer, "fed", "repo:fed", cfg, stamp, forced)
	}

	stamp := model.ConfigStamp{Counter: 7, Origin: callerID}
	if held, err := put(stamp, false); err != nil || held != (model.ConfigStamp{}) {
		t.Fatalf("stamped: held %+v, %v", held, err)
	}
	if rcv.got != "fed" || rcv.stamp != stamp || rcv.forced {
		t.Fatalf("stamped: received %+v", rcv)
	}
	if _, ok := sent[corepeer.HeaderConfigForce]; ok {
		t.Errorf("an unforced send carries %s: %v", corepeer.HeaderConfigForce, sent)
	}

	// No stamp is no header, which is what a member that predates stamps
	// sends; the receiver reads it as counter 0.
	if _, err := put(model.ConfigStamp{}, false); err != nil {
		t.Fatal(err)
	}
	if rcv.stamp != (model.ConfigStamp{}) || len(sent.Values(corepeer.HeaderConfigCounter))+len(sent.Values(corepeer.HeaderConfigOrigin)) != 0 {
		t.Fatalf("unstamped: received %+v, sent %v", rcv.stamp, sent)
	}

	// A forced send the member declines comes back with the member's stamp.
	rcv.held = model.ConfigStamp{Counter: 9, Origin: serverID}
	held, err := put(stamp, true)
	if err != nil || held != rcv.held || !rcv.forced || rcv.stamp != stamp {
		t.Fatalf("forced: held %+v, %v, received %+v", held, err, rcv)
	}
	rcv.held = model.ConfigStamp{}

	for name, tc := range map[string]struct {
		err  error
		want int
	}{
		"refused":   {&federated.RefusalError{Message: "no"}, http.StatusBadRequest},
		"forbidden": {federated.ErrNotFederatedPeer, http.StatusForbidden},
		"conflict":  {federated.ErrOtherRepository, http.StatusConflict},
	} {
		rcv.err = tc.err
		_, err := put(stamp, false)
		var refusal *federated.RemoteRefusal
		if !errors.As(err, &refusal) || refusal.Status != tc.want {
			t.Errorf("%s: %v, want a %d refusal", name, err, tc.want)
		}
	}
	rcv.err = nil

	nokey := rm.peer
	nokey.PublicKey = nil
	if _, err := cr.PutConfiguration(t.Context(), nokey, "fed", "repo:fed", cfg, stamp, false); !errors.Is(err, federated.ErrUnavailable) {
		t.Fatalf("no key: %v", err)
	}
}

// TestUnitConfigurationStampTamperedOnTheWire is a party on the path
// changing the stamp (#2711). In a request it is refused before the
// receiver sees it, since a raised counter would make an old configuration
// win on every member. In an answer the sender refuses the answer, since it
// would stamp its own configuration above a counter no member holds.
func TestUnitConfigurationStampTamperedOnTheWire(t *testing.T) {
	stamp := model.ConfigStamp{Counter: 7, Origin: callerID}
	cfg := map[string]any{"rclass": "federated"}
	for name, before := range map[string]func(*http.Request){
		"a raised counter":         func(r *http.Request) { r.Header.Set(corepeer.HeaderConfigCounter, "9000") },
		"another origin":           func(r *http.Request) { r.Header.Set(corepeer.HeaderConfigOrigin, "jfrt@zzz") },
		"force added":              func(r *http.Request) { r.Header.Set(corepeer.HeaderConfigForce, "true") },
		"the stamp of another put": func(r *http.Request) { r.Header.Set(corepeer.HeaderConfigCounter, "6") },
	} {
		t.Run("request/"+name, func(t *testing.T) {
			rcv := &receiver{}
			rm, cr := configRemote(t, rcv)
			rm.before = func(_ http.ResponseWriter, r *http.Request) bool {
				before(r)
				return false
			}
			held, err := cr.PutConfiguration(t.Context(), rm.peer, "fed", "repo:fed", cfg, stamp, false)
			if !errors.Is(err, federated.ErrUnavailable) || held != (model.ConfigStamp{}) || rcv.got != "" {
				t.Fatalf("held %+v, %v, received %+v", held, err, rcv)
			}
		})
	}
	for name, tamper := range map[string]func(*httptest.ResponseRecorder){
		"a raised counter": func(r *httptest.ResponseRecorder) { r.Header().Set(corepeer.HeaderConfigCounter, "9000") },
		"another origin":   func(r *httptest.ResponseRecorder) { r.Header().Set(corepeer.HeaderConfigOrigin, "jfrt@zzz") },
	} {
		t.Run("answer/"+name, func(t *testing.T) {
			rcv := &receiver{held: model.ConfigStamp{Counter: 9, Origin: serverID}}
			rm, cr := configRemote(t, rcv)
			rm.tamper = tamper
			held, err := cr.PutConfiguration(t.Context(), rm.peer, "fed", "repo:fed", cfg, stamp, true)
			if !errors.Is(err, federated.ErrUnavailable) || held != (model.ConfigStamp{}) {
				t.Fatalf("held %+v, %v", held, err)
			}
		})
	}
	// A stamp added to an answer that was signed without one.
	rcv := &receiver{}
	rm, cr := configRemote(t, rcv)
	rm.tamper = func(r *httptest.ResponseRecorder) {
		r.Header().Set(corepeer.HeaderConfigCounter, "9000")
		r.Header().Set(corepeer.HeaderConfigOrigin, "jfrt@zzz")
	}
	held, err := cr.PutConfiguration(t.Context(), rm.peer, "fed", "repo:fed", cfg, stamp, true)
	if !errors.Is(err, federated.ErrUnavailable) || held != (model.ConfigStamp{}) {
		t.Fatalf("added stamp: held %+v, %v", held, err)
	}
}

// TestUnitRepositoryServerStamp reads the stamp headers as the peer API
// documents them, and answers the stamp held only when the receiver gives
// one.
func TestUnitRepositoryServerStamp(t *testing.T) {
	ctx := corepeer.WithCaller(t.Context(), model.Peer{InstanceID: "b"})
	body := &peergen.PutRepositoryConfigurationJSONRequestBody{Stream: "repo:fed", Configuration: map[string]any{"rclass": "federated"}}
	rcv := &receiver{}
	srv := peeradapter.RepositoryServer{Receiver: rcv}
	counter, origin, force := int64(3), "jfrt@b", true
	put := func(p peergen.PutRepositoryConfigurationParams) peergen.PutRepositoryConfiguration204Response {
		t.Helper()
		resp, err := srv.PutRepositoryConfiguration(ctx, peergen.PutRepositoryConfigurationRequestObject{RepoKey: "fed", Params: p, Body: body})
		answer, ok := resp.(peergen.PutRepositoryConfiguration204Response)
		if err != nil || !ok {
			t.Fatalf("answer: %T %v", resp, err)
		}
		return answer
	}
	answer := put(peergen.PutRepositoryConfigurationParams{ArtifactweaveConfigCounter: &counter, ArtifactweaveConfigOrigin: &origin})
	if rcv.stamp != (model.ConfigStamp{Counter: 3, Origin: "jfrt@b"}) || rcv.forced || answer.Headers.ArtifactweaveConfigCounter != nil {
		t.Fatalf("stamped: %+v, answer %+v", rcv, answer)
	}
	if put(peergen.PutRepositoryConfigurationParams{}); rcv.stamp != (model.ConfigStamp{}) || rcv.forced {
		t.Fatalf("unstamped: %+v", rcv)
	}
	rcv.held = model.ConfigStamp{Counter: 9, Origin: "jfrt@a"}
	answer = put(peergen.PutRepositoryConfigurationParams{
		ArtifactweaveConfigCounter: &counter, ArtifactweaveConfigOrigin: &origin, ArtifactweaveConfigForce: &force,
	})
	if !rcv.forced || answer.Headers.ArtifactweaveConfigCounter == nil || *answer.Headers.ArtifactweaveConfigCounter != 9 ||
		answer.Headers.ArtifactweaveConfigOrigin == nil || *answer.Headers.ArtifactweaveConfigOrigin != "jfrt@a" {
		t.Fatalf("forced: %+v, answer %+v", rcv, answer)
	}
}
