package token

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/port"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// fakeGate is a token gate whose answers a test sets. It records every
// call and whether the store held a transaction open on its context, which
// a gate must never be asked inside (baseline rule 13).
type fakeGate struct {
	db *inmem.Store

	mu       sync.Mutex
	wants    map[string]bool
	answer   accessapi.TokenDecision
	err      error
	creates  []accessapi.TokenGateRequest
	revokes  []accessapi.TokenGateRequest
	expiries [][]accessapi.GatedToken
	asked    []string
	inTx     int
	// expiryErr fails BeforeExpiry.
	expiryErr error
}

func newFakeGate(db *inmem.Store, actions ...string) *fakeGate {
	g := &fakeGate{db: db, wants: map[string]bool{}}
	for _, a := range actions {
		g.wants[a] = true
	}
	return g
}

func (g *fakeGate) Wants(action string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.asked = append(g.asked, action)
	return g.wants[action]
}

func (g *fakeGate) decide(ctx context.Context, list *[]accessapi.TokenGateRequest, req accessapi.TokenGateRequest) (accessapi.TokenDecision, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.db.InTx(ctx) {
		g.inTx++
	}
	*list = append(*list, req)
	return g.answer, g.err
}

func (g *fakeGate) BeforeCreate(ctx context.Context, req accessapi.TokenGateRequest) (accessapi.TokenDecision, error) {
	return g.decide(ctx, &g.creates, req)
}

func (g *fakeGate) BeforeRevoke(ctx context.Context, req accessapi.TokenGateRequest) (accessapi.TokenDecision, error) {
	return g.decide(ctx, &g.revokes, req)
}

func (g *fakeGate) BeforeExpiry(ctx context.Context, tokens []accessapi.GatedToken) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.db.InTx(ctx) {
		// The runs must commit with the marks.
		g.inTx--
	}
	g.expiries = append(g.expiries, tokens)
	return g.expiryErr
}

func gated(t *testing.T, actions ...string) (*Service, *inmem.Store, *clock, *fakeGate) {
	t.Helper()
	s, db, c := world(t)
	g := newFakeGate(db, actions...)
	s.SetGate(g, nil)
	return s, db, c, g
}

func storedTokens(t *testing.T, db *inmem.Store) []string {
	t.Helper()
	recs, _, err := db.Tokens().List(context.Background(), port.TokenFilter{}, kernel.Page{})
	if err != nil {
		t.Fatal(err)
	}
	ids := make([]string, 0, len(recs))
	for _, r := range recs {
		ids = append(ids, r.ID)
	}
	return ids
}

func callerCtx() context.Context {
	return kernel.WithPrincipal(context.Background(), kernel.Principal{Name: "admin", Admin: true, TokenID: "tok-1"})
}

// TestUnitCreateGateRefusesAfterValidation: the gate is asked only for a
// request that passed validation, sees the token as it would be stored,
// and a refusal stores nothing and answers the worker's message.
func TestUnitCreateGateRefusesAfterValidation(t *testing.T) {
	s, db, _, g := gated(t, accessapi.ActionBeforeCreateToken)
	g.answer = accessapi.TokenDecision{Outcome: accessapi.TokenRefuse, Message: "no admin tokens", Worker: "w1"}

	// Refused by validation first: the gate never runs.
	never := time.Duration(0)
	if _, err := s.Issue(callerCtx(), Request{Username: "alice", ExpiresIn: &never}); !errors.Is(err, ErrNeverExpiresAdminOnly) {
		t.Fatalf("never-expiring token for a non-admin: %v", err)
	}
	if _, err := s.Issue(callerCtx(), Request{Username: "a/b"}); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("bad user name: %v", err)
	}
	if len(g.creates) != 0 {
		t.Fatalf("gate asked for %d invalid requests", len(g.creates))
	}

	scope, _ := kernel.ParseScope("applied-permissions/admin")
	_, err := s.Issue(callerCtx(), Request{
		Username: "alice", Scope: scope, ExpiresIn: dur(time.Hour), Refreshable: true,
		Audience: "jfrt@* jfac@*", Description: "ci", ProjectKey: "proj", IncludeReference: true, ByAdmin: true,
	})
	var refusal *accessapi.TokenRefusal
	if !errors.As(err, &refusal) || refusal.Message != "no admin tokens" || refusal.Worker != "w1" ||
		!errors.Is(err, accessapi.ErrTokenRefused) || !errors.Is(err, kernel.ErrForbidden) {
		t.Fatalf("refused issue = %v", err)
	}
	if ids := storedTokens(t, db); len(ids) != 0 {
		t.Fatalf("a refused token was stored: %v", ids)
	}
	if len(g.creates) != 1 {
		t.Fatalf("gate asked %d times", len(g.creates))
	}
	req := g.creates[0]
	want := accessapi.TokenSpec{
		Subject: s.Issuer() + "/users/alice", Owner: s.Issuer(), Scope: []string{"applied-permissions/admin"},
		Audience: []string{"jfrt@*", "jfac@*"}, ExpiresIn: 3600, Refreshable: true, Description: "ci",
		IncludeReferenceToken: true,
	}
	if req.TokenSpec == nil || fmt.Sprint(*req.TokenSpec) != fmt.Sprint(want) || req.Token != nil {
		t.Fatalf("tokenSpec = %+v, want %+v", req.TokenSpec, want)
	}
	if req.UserContext != (accessapi.TokenUserContext{ID: "admin", IsToken: true, Realm: "internal"}) ||
		req.ProjectKey != "proj" || req.Principal.Name != "admin" {
		t.Fatalf("request = %+v", req)
	}
}

// TestUnitCreateGateDefaultRefusal: a STOP without a message names the
// worker.
func TestUnitCreateGateDefaultRefusal(t *testing.T) {
	s, _, _, g := gated(t, accessapi.ActionBeforeCreateToken)
	g.answer = accessapi.TokenDecision{Outcome: accessapi.TokenRefuse, Worker: "w1"}
	_, err := s.Issue(context.Background(), Request{Username: "alice"})
	if err == nil || err.Error() != "Token creation was refused by worker 'w1'" {
		t.Fatalf("issue = %v", err)
	}
}

// TestUnitCreateGateProceedsAndWarns: PROCEED and WARN store the token as
// it would be stored without a gate; a gate that cannot decide lets it
// through too (fail-open).
func TestUnitCreateGateProceedsAndWarns(t *testing.T) {
	for name, set := range map[string]func(*fakeGate){
		"proceed": func(*fakeGate) {},
		"warn": func(g *fakeGate) {
			g.answer = accessapi.TokenDecision{Outcome: accessapi.TokenWarn, Message: "careful"}
		},
		"undecided": func(g *fakeGate) { g.err = errors.New("helper gone") },
	} {
		t.Run(name, func(t *testing.T) {
			s, db, _, g := gated(t, accessapi.ActionBeforeCreateToken)
			set(g)
			plain, _, _, _ := gated(t)
			scope, _ := kernel.ParseScope("applied-permissions/groups:readers")
			r := Request{Username: "alice", Scope: scope, ExpiresIn: dur(2 * time.Hour), Audience: "jfrt@*", ByAdmin: true}
			got := issue(t, s, r)
			bare := issue(t, plain, r)
			if got.Record.Scope.String() != bare.Record.Scope.String() || got.Record.Audience != bare.Record.Audience ||
				!got.Record.ExpiresAt.Equal(bare.Record.ExpiresAt) || got.ExpiresIn != bare.ExpiresIn {
				t.Fatalf("gated %+v differs from ungated %+v", got.Record, bare.Record)
			}
			if ids := storedTokens(t, db); len(ids) != 1 || len(g.creates) != 1 {
				t.Fatalf("stored %v after %d gate calls", ids, len(g.creates))
			}
		})
	}
}

// TestUnitCreateGateSkips: no gate call for a context marked
// WithoutTokenGate, for the encrypted password, for a registry token, or
// when no worker wants the action; then the gate is asked only Wants.
func TestUnitCreateGateSkips(t *testing.T) {
	s, db, _, g := gated(t)
	issue(t, s, Request{Username: "alice"})
	if len(g.asked) != 1 || g.asked[0] != accessapi.ActionBeforeCreateToken {
		t.Fatalf("asked %v", g.asked)
	}
	g.wants[accessapi.ActionBeforeCreateToken] = true
	g.answer = accessapi.TokenDecision{Outcome: accessapi.TokenRefuse, Message: "no"}
	if _, err := s.Issue(accessapi.WithoutTokenGate(context.Background()), Request{Username: "bob"}); err != nil {
		t.Fatalf("marked issue: %v", err)
	}
	if _, err := s.EncryptedPassword(context.Background(), "carol"); err != nil {
		t.Fatalf("encrypted password: %v", err)
	}
	if _, err := s.IssueRegistry(context.Background(), RegistryRequest{
		Username: "dave", ExpiresIn: time.Minute, Identity: kernel.IdentityStored,
	}); err != nil {
		t.Fatalf("registry token: %v", err)
	}
	if len(g.creates) != 0 {
		t.Fatalf("gate ran %d times", len(g.creates))
	}
	if n := len(storedTokens(t, db)); n != 3 {
		t.Fatalf("%d tokens stored, want 3", n)
	}
}

// TestUnitCreateGateNeverInsideTransaction: Issue refuses to ask a gate
// inside a transaction; GateCreates asks it between two passes, outside,
// and the second pass stores the token without asking again.
func TestUnitCreateGateNeverInsideTransaction(t *testing.T) {
	s, db, _, g := gated(t, accessapi.ActionBeforeCreateToken)
	err := db.Tx(context.Background(), func(ctx context.Context) error {
		_, err := s.Issue(ctx, Request{Username: "alice"})
		return err
	})
	if !errors.Is(err, ErrGateInTransaction) {
		t.Fatalf("issue in a transaction = %v", err)
	}
	passes := 0
	var issued Issued
	err = s.GateCreates(context.Background(), func(ctx context.Context) error {
		passes++
		return db.Tx(ctx, func(ctx context.Context) error {
			var err error
			issued, err = s.Issue(ctx, Request{Username: "alice"})
			return err
		})
	})
	if err != nil || passes != 2 || len(g.creates) != 1 || g.inTx != 0 {
		t.Fatalf("GateCreates = %v after %d passes, %d gate calls, %d in a transaction", err, passes, len(g.creates), g.inTx)
	}
	if ids := storedTokens(t, db); len(ids) != 1 || ids[0] != issued.Record.ID {
		t.Fatalf("stored %v, issued %s", ids, issued.Record.ID)
	}

	g.answer = accessapi.TokenDecision{Outcome: accessapi.TokenRefuse, Message: "no"}
	err = s.GateCreates(context.Background(), func(ctx context.Context) error {
		return db.Tx(ctx, func(ctx context.Context) error {
			_, err := s.Issue(ctx, Request{Username: "bob"})
			return err
		})
	})
	if !errors.Is(err, accessapi.ErrTokenRefused) || len(storedTokens(t, db)) != 1 {
		t.Fatalf("refused GateCreates = %v, stored %v", err, storedTokens(t, db))
	}

	// Without a worker the work runs once, as without the call.
	g.wants = map[string]bool{}
	passes = 0
	if err := s.GateCreates(context.Background(), func(context.Context) error { passes++; return nil }); err != nil || passes != 1 {
		t.Fatalf("ungated GateCreates = %v after %d passes", err, passes)
	}
}

// TestUnitCreateGateAsksAgainForABroaderToken: a second pass that would
// store another token than the one approved asks again; one cut shorter by
// the clock is the token approved.
func TestUnitCreateGateAsksAgainForABroaderToken(t *testing.T) {
	s, db, c, g := gated(t, accessapi.ActionBeforeCreateToken)
	names := []string{"alice", "bob", "carol", "dave"}
	passes := 0
	err := s.GateCreates(context.Background(), func(ctx context.Context) error {
		name := names[passes]
		passes++
		return db.Tx(ctx, func(ctx context.Context) error {
			_, err := s.Issue(ctx, Request{Username: name})
			return err
		})
	})
	if !errors.Is(err, errGateUnsettled) || passes != maxGatePasses || len(g.creates) != maxGatePasses {
		t.Fatalf("GateCreates = %v after %d passes and %d gate calls", err, passes, len(g.creates))
	}

	g.creates = nil
	notAfter := c.now().Add(time.Hour)
	passes = 0
	err = s.GateCreates(context.Background(), func(ctx context.Context) error {
		passes++
		c.add(2 * time.Second)
		return db.Tx(ctx, func(ctx context.Context) error {
			_, err := s.Issue(ctx, Request{Username: "erin", NotAfter: notAfter})
			return err
		})
	})
	if err != nil || passes != 2 || len(g.creates) != 1 {
		t.Fatalf("NotAfter GateCreates = %v after %d passes and %d gate calls", err, passes, len(g.creates))
	}
}

// TestUnitRefreshGated: a refresh creates a token, so the creation gate
// decides it, outside the refresh's transaction; a refusal keeps the old
// token and its refresh token.
func TestUnitRefreshGated(t *testing.T) {
	s, db, _, g := gated(t)
	old := issue(t, s, Request{Username: "alice", Refreshable: true})
	g.wants[accessapi.ActionBeforeCreateToken] = true
	g.answer = accessapi.TokenDecision{Outcome: accessapi.TokenRefuse, Message: "no refresh"}
	if _, err := s.Refresh(context.Background(), old.RefreshToken); !errors.Is(err, accessapi.ErrTokenRefused) {
		t.Fatalf("refused refresh = %v", err)
	}
	if ids := storedTokens(t, db); len(ids) != 1 || ids[0] != old.Record.ID || g.inTx != 0 {
		t.Fatalf("after a refused refresh: %v, %d gate calls in a transaction", ids, g.inTx)
	}
	g.answer = accessapi.TokenDecision{}
	fresh, err := s.Refresh(context.Background(), old.RefreshToken)
	if err != nil {
		t.Fatal(err)
	}
	if ids := storedTokens(t, db); len(ids) != 1 || ids[0] != fresh.Record.ID || len(g.revokes) != 0 {
		t.Fatalf("after a refresh: %v, %d revoke gate calls", ids, len(g.revokes))
	}
}

// TestUnitRevokeGate: the gate runs before the delete with the stored
// token; a refusal keeps the token valid; a token that cannot be revoked,
// and a marked context, run no worker; a transaction refuses the gate.
func TestUnitRevokeGate(t *testing.T) {
	s, db, _, g := gated(t)
	tok := issue(t, s, Request{Username: "alice", ForceRevocable: true, Description: "ci", ProjectKey: ""})
	short := issue(t, s, Request{Username: "alice", ExpiresIn: dur(time.Minute)})
	g.wants[accessapi.ActionBeforeRevokeToken] = true
	g.answer = accessapi.TokenDecision{Outcome: accessapi.TokenRefuse, Message: "keep it"}

	for name, revoke := range map[string]func() error{
		"id":    func() error { return s.Revoke(callerCtx(), tok.Record.ID) },
		"value": func() error { return s.RevokeValue(callerCtx(), tok.AccessToken) },
	} {
		if err := revoke(); !errors.Is(err, accessapi.ErrTokenRefused) || err.Error() != "keep it" {
			t.Fatalf("refused revoke by %s = %v", name, err)
		}
		if _, err := s.Verify(context.Background(), tok.AccessToken); err != nil {
			t.Fatalf("token after a refused revoke by %s: %v", name, err)
		}
	}
	got := g.revokes[0]
	if got.Token == nil || got.TokenSpec != nil || got.Token.ID != tok.Record.ID || got.Token.Type != "generic" ||
		got.Token.Username != "alice" || got.Token.Owner != s.Issuer() || got.Token.Description != "ci" ||
		got.Token.Scope != "applied-permissions/user" || got.Token.ExpirationTime != tok.Record.ExpiresAt.Unix() ||
		got.UserContext.ID != "admin" {
		t.Fatalf("revoke request = %+v %+v", got, got.Token)
	}

	if err := s.Revoke(callerCtx(), short.Record.ID); !errors.Is(err, accessapi.ErrNotRevocable) || len(g.revokes) != 2 {
		t.Fatalf("non-revocable = %v after %d gate calls", err, len(g.revokes))
	}
	err := db.Tx(context.Background(), func(ctx context.Context) error { return s.Revoke(ctx, tok.Record.ID) })
	if !errors.Is(err, ErrGateInTransaction) {
		t.Fatalf("revoke in a transaction = %v", err)
	}
	g.answer = accessapi.TokenDecision{Outcome: accessapi.TokenWarn, Message: "bye"}
	if err := s.Revoke(callerCtx(), tok.Record.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Verify(context.Background(), tok.AccessToken); err == nil {
		t.Fatal("token valid after a warned revoke")
	}
	other := issue(t, s, Request{Username: "bob", ForceRevocable: true})
	before := len(g.revokes)
	if err := s.Revoke(accessapi.WithoutTokenGate(context.Background()), other.Record.ID); err != nil || len(g.revokes) != before {
		t.Fatalf("marked revoke = %v after %d gate calls", err, len(g.revokes)-before)
	}
}

// countingStore counts the token store reads, for the sweep with no
// worker.
type countingStore struct {
	*inmem.Store
	tokens int
}

func (c *countingStore) Tokens() port.TokenStore { c.tokens++; return c.Store.Tokens() }

// TestUnitSweepExpiry: tokens expiring within 24 hours are announced once
// across sweeps, in batches of at most ExpiryBatch, each marked in the
// transaction the gate stages its runs in; later, never-expiring and
// already-announced tokens are not.
func TestUnitSweepExpiry(t *testing.T) {
	s, db, c, g := gated(t)
	const due = 2*ExpiryBatch + 50
	for i := range due {
		issue(t, s, Request{Username: fmt.Sprintf("u%03d", i), ExpiresIn: dur(time.Duration(i+1) * time.Minute)})
	}
	later := issue(t, s, Request{Username: "later", ExpiresIn: dur(ExpiryWindow + time.Hour)})
	never := time.Duration(0)
	issue(t, s, Request{Username: "never", ExpiresIn: &never, ByAdmin: true})

	// No worker: nothing is read.
	counting := &countingStore{Store: db}
	quiet := newService(t, counting, c)
	quiet.SetGate(g, nil)
	counting.tokens = 0
	if n, err := quiet.SweepExpiry(context.Background(), nil); n != 0 || err != nil || counting.tokens != 0 {
		t.Fatalf("sweep without a worker: %d %v, %d token store reads", n, err, counting.tokens)
	}

	g.wants[accessapi.ActionBeforeTokenExpiry] = true
	fenced := 0
	n, err := s.SweepExpiry(context.Background(), func(context.Context) error { fenced++; return nil })
	if err != nil || n != due {
		t.Fatalf("sweep = %d %v, want %d", n, err, due)
	}
	seen := map[string]bool{}
	for _, batch := range g.expiries {
		if len(batch) == 0 || len(batch) > ExpiryBatch {
			t.Fatalf("batch of %d", len(batch))
		}
		for _, tok := range batch {
			if seen[tok.ID] || tok.ID == later.Record.ID || tok.ExpirationTime == 0 {
				t.Fatalf("token %s announced wrongly", tok.ID)
			}
			seen[tok.ID] = true
		}
	}
	if len(seen) != due || g.inTx != 0 || fenced != len(g.expiries) {
		t.Fatalf("%d announced, %d outside a transaction, %d fences for %d batches", len(seen), -g.inTx, fenced, len(g.expiries))
	}
	batches := len(g.expiries)
	if n, err := s.SweepExpiry(context.Background(), nil); n != 0 || err != nil || len(g.expiries) != batches {
		t.Fatalf("second sweep = %d %v", n, err)
	}
	// An hour on, the later token is within the window.
	c.add(2 * time.Hour)
	if n, err := s.SweepExpiry(context.Background(), nil); n != 1 || err != nil {
		t.Fatalf("sweep an hour on = %d %v", n, err)
	}
	if last := g.expiries[len(g.expiries)-1]; len(last) != 1 || last[0].ID != later.Record.ID {
		t.Fatalf("last batch %+v", last)
	}
}

// TestUnitSweepExpiryRollsBack: a batch whose runs cannot be staged keeps
// its tokens unannounced, for the next sweep.
func TestUnitSweepExpiryRollsBack(t *testing.T) {
	s, _, _, g := gated(t, accessapi.ActionBeforeTokenExpiry)
	issue(t, s, Request{Username: "alice", ExpiresIn: dur(time.Hour)})
	g.expiryErr = errors.New("queue full")
	if _, err := s.SweepExpiry(context.Background(), nil); err == nil || !strings.Contains(err.Error(), "queue full") {
		t.Fatalf("sweep = %v", err)
	}
	g.expiryErr = nil
	if n, err := s.SweepExpiry(context.Background(), nil); n != 1 || err != nil {
		t.Fatalf("sweep after a failure = %d %v", n, err)
	}
}

// TestUnitCovers: a token approved by the gate stands for one that is the
// same but lives no longer.
func TestUnitCovers(t *testing.T) {
	base := accessapi.TokenSpec{Subject: "s", Scope: []string{"a"}, ExpiresIn: 100}
	for _, c := range []struct {
		gated, spec int64
		want        bool
	}{{100, 100, true}, {100, 98, true}, {100, 101, false}, {100, 0, false}, {0, 0, true}, {0, 50, true}} {
		g, sp := base, base
		g.ExpiresIn, sp.ExpiresIn = c.gated, c.spec
		if got := covers(g, sp); got != c.want {
			t.Errorf("covers(%d, %d) = %t", c.gated, c.spec, got)
		}
	}
	other := base
	other.Scope = []string{"a", "b"}
	if covers(base, other) {
		t.Error("a broader scope is covered")
	}
}
