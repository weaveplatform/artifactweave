package peers

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/federation/core/accessfed"
	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
)

// AccessFederation is the instance's Access Federation target service over
// its store, without the administrator check or a peer client: a scenario
// reads with it what the REST operations do not answer, such as whether a
// target is paused, and a full broadcast it asks for is queued for the
// running server to send.
func (in *Instance) AccessFederation(t testing.TB) *accessfed.Targets {
	t.Helper()
	return &accessfed.Targets{Store: in.openStore(t)}
}

// Queued reports whether the instance holds work of kind and key that is
// still to run, pending or leased; parked or finished work is not.
func (in *Instance) Queued(t testing.TB, kind, key string) bool {
	t.Helper()
	it, err := in.openStore(t).WorkQueue().Get(t.Context(), kind, key)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		return false
	case err != nil:
		t.Fatal(err)
	}
	return it.State != work.WorkParked
}

// BetweenRuns reports that no run of the work of kind and key is in flight
// and that, if the work is still there, one has already ended: whatever a
// run began with before the scenario's last step has been sent or given up,
// and the next run reads the store afresh. A scenario that lifts a cut
// waits for this first, or a request still retrying against the cut could
// deliver what its run read before that step.
func (in *Instance) BetweenRuns(t testing.TB, kind, key string) bool {
	t.Helper()
	it, err := in.openStore(t).WorkQueue().Get(t.Context(), kind, key)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		return true
	case err != nil:
		t.Fatal(err)
	}
	return it.State == work.WorkPending && it.Attempts > 0
}

// AccessStreamHead is the last sequence the instance appended to its access
// stream, 0 before its first: an applied change that was echoed would
// raise it.
func (in *Instance) AccessStreamHead(t testing.TB) int64 {
	t.Helper()
	st := in.openStore(t)
	id, err := st.Instance().ID(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	seq, err := st.Outbox().LastSeq(t.Context(), id, model.AccessStream)
	if err != nil {
		t.Fatal(err)
	}
	return seq
}

// HeldIdentityChanges lists the identity changes the instance holds from
// origin: pending a reference, or kept out as a conflict.
func (in *Instance) HeldIdentityChanges(t testing.TB, origin string) []model.HeldIdentityChange {
	t.Helper()
	held, err := in.openStore(t).Platform().HeldIdentityChanges(t.Context(), origin)
	if err != nil {
		t.Fatal(err)
	}
	return held
}

// AccessEvents reads the instance's module events of the named topics, in
// the order they committed, as DeploymentHistory reads deployments: through
// the consumer Start registers before the scenario writes, which nothing
// acknowledges, so every event of the scenario stays readable.
func (in *Instance) AccessEvents(t testing.TB, topics ...string) []outbox.Event {
	t.Helper()
	origin := in.Identity(t).InstanceID
	events, _, err := in.openStore(t).Events().Next(t.Context(), origin, bundleEventsConsumer, kernel.MaxLimit)
	if err != nil || len(events) == kernel.MaxLimit {
		t.Fatalf("peers: incomplete module events of %s: %v", in.Name, err)
	}
	var out []outbox.Event
	for _, e := range events {
		if slices.Contains(topics, e.Topic) {
			out = append(out, e)
		}
	}
	return out
}

// MintFor issues a token for user through the instance's own server, as
// its administrator does, and returns the token's id and value. The server
// writes the record, so the write runs in the instance's process with its
// feed and its root middleware, which a token issued through the
// scenario's own store handle would bypass.
func (in *Instance) MintFor(t testing.TB, user string) (id, value string) {
	t.Helper()
	// A password mints no token over the Access API while
	// token.allow_basic_auth is off, its default.
	admin, err := in.Access(t).API().Tokens.Issue(t.Context(), accessapi.TokenRequest{Username: AdminUser})
	if err != nil {
		t.Fatalf("peers: %s issues its administrator a token: %v", in.Name, err)
	}
	body, err := json.Marshal(map[string]string{"username": user, "scope": "applied-permissions/user"})
	if err != nil {
		t.Fatal(err)
	}
	status, _, data := in.DoHeader(t, http.MethodPost, "/access/api/v1/tokens", string(body),
		http.Header{"Authorization": {"Bearer " + admin.AccessToken}, "Content-Type": {"application/json"}})
	var out struct {
		ID    string `json:"token_id"`
		Value string `json:"access_token"`
	}
	if err := json.Unmarshal([]byte(data), &out); status != http.StatusOK || err != nil || out.ID == "" || out.Value == "" {
		t.Fatalf("peers: %s mints a token for %s: status %d", in.Name, user, status)
	}
	return out.ID, out.Value
}

// User reads the instance's stored user name; ok is false while it holds
// none.
func (in *Instance) User(t testing.TB, name string) (accesstest.User, bool) {
	t.Helper()
	u, err := in.openStore(t).Users().Get(t.Context(), name)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		return accesstest.User{}, false
	case err != nil:
		t.Fatalf("peers: read %s's user %s: %v", in.Name, name, err)
	}
	return u, true
}
