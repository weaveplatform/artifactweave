package gate

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
	"github.com/weaveplatform/artifactweave/internal/workers/core/afteraction"
	"github.com/weaveplatform/artifactweave/internal/workers/core/model"
	"github.com/weaveplatform/artifactweave/internal/workers/core/port"
)

// fakeQueue records what BeforeExpiry stages.
type fakeQueue struct {
	mu    sync.Mutex
	items map[string][]byte
	err   error
}

func (q *fakeQueue) Enqueue(_ context.Context, kind, key string, payload []byte) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.err != nil {
		return q.err
	}
	if kind != afteraction.Kind {
		return fmt.Errorf("kind %q", kind)
	}
	if q.items == nil {
		q.items = map[string][]byte{}
	}
	q.items[key] = payload
	return nil
}

// saveToken stores an enabled worker of action key, of project when one
// is given.
func saveToken(t *testing.T, st port.Store, key, action, project string, mods ...func(*model.Worker)) {
	t.Helper()
	save(t, st, key, model.WorkerFilter{}, append([]func(*model.Worker){func(w *model.Worker) {
		w.Action, w.ProjectKey = model.WorkerAction(action), project
	}}, mods...)...)
}

func tokenGate(t *testing.T, st port.Store, runner Runner, q afteraction.Queue, log *slog.Logger) *TokenGate {
	t.Helper()
	g := New(Deps{Store: st, Runner: runner, Log: log})
	if err := g.Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	return g.Tokens(q)
}

func createRequest(project string) accessapi.TokenGateRequest {
	return accessapi.TokenGateRequest{
		TokenSpec: &accessapi.TokenSpec{
			Subject: "jfac@x/users/alice", Owner: "jfac@x", Scope: []string{"applied-permissions/admin"},
			Audience: []string{"*@*"}, ExpiresIn: 0,
		},
		UserContext: accessapi.TokenUserContext{ID: "admin", Realm: "internal"},
		Principal:   kernel.Principal{Name: "admin"}, ProjectKey: project,
	}
}

// TestUnitTokenGateWants: Wants answers from the index alone, for an
// enabled and unblocked worker of the action.
func TestUnitTokenGateWants(t *testing.T) {
	st := newStore()
	saveToken(t, st, "create", accessapi.ActionBeforeCreateToken, "")
	saveToken(t, st, "blocked", accessapi.ActionBeforeRevokeToken, "", func(w *model.Worker) {
		w.BlockedUntil = time.Now().Add(time.Hour)
	})
	saveToken(t, st, "off", accessapi.ActionBeforeTokenExpiry, "", func(w *model.Worker) { w.Enabled = false })
	g := tokenGate(t, st, &fakeRunner{}, nil, nil)
	for action, want := range map[string]bool{
		accessapi.ActionBeforeCreateToken: true,
		accessapi.ActionBeforeRevokeToken: false,
		accessapi.ActionBeforeTokenExpiry: false,
		"BEFORE_DOWNLOAD":                 false,
	} {
		if got := g.Wants(action); got != want {
			t.Errorf("Wants(%s) = %t", action, got)
		}
	}
}

// TestUnitTokenGateStatusFamilies: the decisions the engine normalised
// from CREATE_TOKEN_* and REVOKE_TOKEN_* (strings or numbers) combine as
// the artifact gate's do: the first STOP refuses with its message, WARNs
// join and reach the request's warning header, a failure proceeds and is
// logged with the worker and the trace id, and a project worker runs only
// for its project's tokens.
func TestUnitTokenGateStatusFamilies(t *testing.T) {
	st := newStore()
	for _, k := range []string{"a-warn", "b-fail", "c-warn", "d-stop"} {
		saveToken(t, st, k, accessapi.ActionBeforeCreateToken, "")
	}
	saveToken(t, st, "p-other", accessapi.ActionBeforeCreateToken, "other")
	saveToken(t, st, "r-stop", accessapi.ActionBeforeRevokeToken, "")
	runner := &fakeRunner{answers: map[string]func() (model.Outcome, error){
		"a-warn": func() (model.Outcome, error) {
			return model.Outcome{Decision: model.Warn, Message: "one", Ran: true}, nil
		},
		"b-fail": func() (model.Outcome, error) {
			return model.Outcome{ErrorCode: model.CodeScriptError, TraceID: "t-b", Ran: true}, nil
		},
		"c-warn": func() (model.Outcome, error) { return model.Outcome{Decision: model.Warn, Ran: true}, nil },
		"d-stop": func() (model.Outcome, error) {
			return model.Outcome{Decision: model.Stop, Message: "no admin tokens", Ran: true}, nil
		},
		"r-stop": func() (model.Outcome, error) { return model.Outcome{Decision: model.Stop, Ran: true}, nil },
	}}
	var logs bytes.Buffer
	g := tokenGate(t, st, runner, nil, slog.New(slog.NewTextHandler(&logs, nil)))

	d, err := g.BeforeCreate(t.Context(), createRequest(""))
	if err != nil || d.Outcome != accessapi.TokenRefuse || d.Message != "no admin tokens" || d.Worker != "d-stop" {
		t.Fatalf("create: %+v %v", d, err)
	}
	if strings.Join(runner.ran, ",") != "a-warn,b-fail,c-warn,d-stop" {
		t.Fatalf("ran %v", runner.ran)
	}
	if !strings.Contains(logs.String(), "worker=b-fail") || !strings.Contains(logs.String(), "trace_id=t-b") {
		t.Fatalf("failure not logged: %s", logs.String())
	}
	var payload map[string]json.RawMessage
	if json.Unmarshal(runner.payload, &payload) != nil || payload["tokenSpec"] == nil || payload["userContext"] == nil ||
		payload["token"] != nil || len(payload) != 2 {
		t.Fatalf("payload %s", runner.payload)
	}

	// Without the STOP, the warnings join and reach the warning carrier.
	runner.answers["d-stop"] = func() (model.Outcome, error) { return model.Outcome{Decision: model.Proceed, Ran: true}, nil }
	runner.ran = nil
	ctx := artapi.WithGateWarnings(t.Context())
	d, err = g.BeforeCreate(ctx, createRequest("proj"))
	if err != nil || d.Outcome != accessapi.TokenWarn || d.Message != "one; Worker 'c-warn' returned a warning" {
		t.Fatalf("warn: %+v %v", d, err)
	}
	if got := artapi.GateWarnings(ctx); len(got) != 1 || got[0] != d.Message {
		t.Fatalf("warnings %v", got)
	}
	if strings.Contains(strings.Join(runner.ran, ","), "p-other") {
		t.Fatalf("another project's worker ran: %v", runner.ran)
	}

	d, err = g.BeforeRevoke(t.Context(), accessapi.TokenGateRequest{Token: &accessapi.GatedToken{ID: "t1"}})
	if err != nil || d.Outcome != accessapi.TokenRefuse || d.Worker != "r-stop" {
		t.Fatalf("revoke: %+v %v", d, err)
	}

	// A cancelled request is an error, not a decision.
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	runner.answers["a-warn"] = func() (model.Outcome, error) { return model.Outcome{}, context.Canceled }
	if _, err := g.BeforeCreate(cancelled, createRequest("")); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled: %v", err)
	}
}

// TestUnitTokenGateExpiryStagesRuns: BeforeExpiry runs no worker; it
// stages one workers.run-after item per worker and batch, a project
// worker's holding its project's tokens alone, each under the queue's item
// limit and carrying the system user context.
func TestUnitTokenGateExpiryStagesRuns(t *testing.T) {
	st := newStore()
	saveToken(t, st, "global", accessapi.ActionBeforeTokenExpiry, "")
	saveToken(t, st, "proj", accessapi.ActionBeforeTokenExpiry, "p1")
	runner := &fakeRunner{}
	q := &fakeQueue{}
	g := tokenGate(t, st, runner, q, nil)
	var tokens []accessapi.GatedToken
	for i := range 100 {
		tok := accessapi.GatedToken{
			ID: fmt.Sprintf("t%03d", i), Subject: "jfac@x/users/u", Scope: "applied-permissions/user",
			Type: "generic", Description: strings.Repeat("d", 400),
		}
		if i%10 == 0 {
			tok.ProjectKey = "p1"
		}
		tokens = append(tokens, tok)
	}
	// One token too large for any run is left out.
	tokens = append(tokens, accessapi.GatedToken{ID: "huge", Description: strings.Repeat("x", work.MaxWorkPayload)})
	if err := g.BeforeExpiry(t.Context(), tokens); err != nil {
		t.Fatal(err)
	}
	if len(runner.ran) != 0 {
		t.Fatalf("workers ran: %v", runner.ran)
	}
	got := map[string][]string{}
	for key, raw := range q.items {
		if len(raw) > work.MaxWorkPayload {
			t.Fatalf("item %s of %d bytes", key, len(raw))
		}
		var it afteraction.Item
		if err := json.Unmarshal(raw, &it); err != nil {
			t.Fatal(err)
		}
		var in struct {
			Tokens      []accessapi.GatedToken     `json:"tokens"`
			UserContext accessapi.TokenUserContext `json:"userContext"`
		}
		if err := json.Unmarshal(it.Data, &in); err != nil {
			t.Fatal(err)
		}
		if it.Action != accessapi.ActionBeforeTokenExpiry || !strings.HasPrefix(key, it.Worker+"/expiry-") ||
			in.UserContext != accessapi.SystemUserContext || it.TriggeredBy != "system" {
			t.Fatalf("item %s: %+v %+v", key, it, in.UserContext)
		}
		for _, tok := range in.Tokens {
			got[it.Worker] = append(got[it.Worker], tok.ID)
		}
	}
	if len(got["global"]) != 100 || len(got["proj"]) != 10 {
		t.Fatalf("global %d tokens, proj %d", len(got["global"]), len(got["proj"]))
	}
	if len(q.items) < 3 {
		t.Fatalf("%d items: the global worker's 100 tokens should not fit one", len(q.items))
	}

	q.err = errors.New("queue down")
	if err := g.BeforeExpiry(t.Context(), tokens[:1]); err == nil {
		t.Fatal("queue failure not returned")
	}
	if err := (&TokenGate{g: g.g}).BeforeExpiry(t.Context(), tokens[:1]); !errors.Is(err, errNoQueue) {
		t.Fatalf("no queue: %v", err)
	}
	if err := g.BeforeExpiry(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
}

// BenchmarkUnitTokenWantsWithoutWorkers keeps the hot path of every token
// creation, a login's included, to a map lookup when no token worker
// exists.
func BenchmarkUnitTokenWantsWithoutWorkers(b *testing.B) {
	st := newStore()
	g := New(Deps{Store: st, Runner: &fakeRunner{}})
	if err := g.Refresh(context.Background()); err != nil {
		b.Fatal(err)
	}
	tg := g.Tokens(nil)
	b.ReportAllocs()
	for b.Loop() {
		if tg.Wants(accessapi.ActionBeforeCreateToken) {
			b.Fatal("wants")
		}
	}
}
