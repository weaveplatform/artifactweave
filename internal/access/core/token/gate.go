package token

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

var (
	// ErrGateInTransaction is a token gate asked while the store holds a
	// metadata transaction open on ctx. Baseline rule 13 forbids it: a
	// worker runs in a helper process for up to 20 s, and every writer
	// queued behind the transaction's locks would wait for it. A caller
	// that issues inside a transaction runs it through GateCreates, which
	// asks the gate between two passes; the check proves that for each
	// call site, so a change that moves a gate inside a transaction fails
	// its tests rather than slowing every writer in production.
	ErrGateInTransaction = errors.New("token: a token gate was asked inside a metadata transaction")
	// ErrGateDeferred is what Issue returns inside GateCreates when a
	// worker must decide the token first: the transaction it runs in rolls
	// back, and GateCreates asks the gate outside it. A caller that maps
	// Issue's errors passes it through unchanged.
	ErrGateDeferred = errors.New("token: the creation gate runs after this transaction")

	errGateUnsettled = errors.New("token: the token kept changing under its creation gate")
)

// maxGatePasses bounds GateCreates: each pass after the first finds the
// token as the gate approved it unless the state it was built from
// changed in between, which twice in a row is not worth chasing.
const maxGatePasses = 3

// gateBox holds the registered gate, so the service swaps one pointer.
type gateBox struct {
	g   accessapi.TokenGate
	log *slog.Logger
}

// SetGate registers the token gate (HOOK-08) that creation, revocation
// and the expiry sweep consult, and the logger a WARN decision is noted
// on; internal/app registers the workers module's through the access
// module before the server listens. Nil removes it: every operation then
// proceeds as without workers.
func (s *Service) SetGate(g accessapi.TokenGate, log *slog.Logger) {
	if g == nil {
		s.gate.Store(nil)
		return
	}
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	s.gate.Store(&gateBox{g: g, log: log})
}

// wants returns the gate when action's workers could run for ctx: nil
// without a gate, for an operation marked accessapi.WithoutTokenGate, and
// when no enabled worker has the action. It asks only the gate's
// in-memory index, so a token no worker wants costs no store read.
func (s *Service) wants(ctx context.Context, action string) *gateBox {
	b := s.gate.Load()
	if b == nil || accessapi.TokenGateSkipped(ctx) || !b.g.Wants(action) {
		return nil
	}
	return b
}

// inTx reports whether ctx is inside one of the store's transactions;
// both composite stores tell.
func (s *Service) inTx(ctx context.Context) bool {
	probe, ok := s.st.(interface{ InTx(context.Context) bool })
	return ok && probe.InTx(ctx)
}

// The context marks of GateCreates.
type (
	deferGateKey struct{}
	gatedSpecKey struct{}
)

// deferredGate is ErrGateDeferred with the request the gate must decide.
type deferredGate struct {
	req accessapi.TokenGateRequest
}

func (e *deferredGate) Error() string { return ErrGateDeferred.Error() }

func (e *deferredGate) Is(target error) bool { return target == ErrGateDeferred }

// GateCreates runs fn, a unit of work that issues a token inside a
// metadata transaction, with BEFORE_CREATE_TOKEN asked outside that
// transaction (baseline rule 13). Without a worker that wants the action
// fn runs once, as it would without the call. Otherwise Issue, inside
// fn, validates the token and then fails with ErrGateDeferred, which
// rolls fn's transaction back with nothing written; the gate decides the
// token it described, and fn runs again with that decision, so the second
// Issue stores the token without asking again. Should the token come out
// differently the second time, broader or for someone else, the gate is
// asked again. A refusal is the gate's *accessapi.TokenRefusal.
func (s *Service) GateCreates(ctx context.Context, fn func(context.Context) error) error {
	if s.wants(ctx, accessapi.ActionBeforeCreateToken) == nil {
		return fn(ctx)
	}
	inner := context.WithValue(ctx, deferGateKey{}, true)
	for range maxGatePasses {
		err := fn(inner)
		var pending *deferredGate
		if !errors.As(err, &pending) {
			return err
		}
		if err := s.decideCreate(ctx, pending.req); err != nil {
			return err
		}
		spec := *pending.req.TokenSpec
		inner = context.WithValue(inner, gatedSpecKey{}, &spec)
	}
	return errGateUnsettled
}

// gateCreate asks BEFORE_CREATE_TOKEN about the validated token rec, with
// lifetime expiresIn, before anything is written. The worker's answer can
// only refuse or warn: scope, lifetime, audience and every other field
// are rec's, never the worker's (baseline rule 12).
func (s *Service) gateCreate(
	ctx context.Context, r Request, rec model.Token, expiresIn time.Duration,
) error {
	if s.wants(ctx, accessapi.ActionBeforeCreateToken) == nil {
		return nil
	}
	spec := accessapi.TokenSpec{
		Subject: rec.Subject, Owner: s.issuer, Scope: scopeStrings(rec.Scope),
		Audience: strings.Fields(rec.Audience), ExpiresIn: int64(expiresIn / time.Second),
		Refreshable: rec.Refreshable, Description: rec.Description,
		IncludeReferenceToken: r.IncludeReference || r.Purpose != "",
	}
	if gated, ok := ctx.Value(gatedSpecKey{}).(*accessapi.TokenSpec); ok && covers(*gated, spec) {
		return nil
	}
	p, _ := kernel.FromContext(ctx)
	req := accessapi.TokenGateRequest{
		TokenSpec: &spec, UserContext: userContext(p, r.Username), Principal: p, ProjectKey: rec.ProjectKey,
	}
	if deferred, _ := ctx.Value(deferGateKey{}).(bool); deferred {
		return &deferredGate{req: req}
	}
	if s.inTx(ctx) {
		return fmt.Errorf("%w: %s for %s", ErrGateInTransaction, accessapi.ActionBeforeCreateToken, rec.Subject)
	}
	return s.decideCreate(ctx, req)
}

// covers reports whether a token the gate approved as gated stands for
// spec: the same in every field but a lifetime no longer than the one
// approved, as a NotAfter cut shortens it with each second that passes.
func covers(gated, spec accessapi.TokenSpec) bool {
	lifetimeOK := spec.ExpiresIn == gated.ExpiresIn ||
		(gated.ExpiresIn == 0 || spec.ExpiresIn > 0 && spec.ExpiresIn <= gated.ExpiresIn)
	gated.ExpiresIn, spec.ExpiresIn = 0, 0
	return lifetimeOK && gated.Subject == spec.Subject && gated.Owner == spec.Owner &&
		slices.Equal(gated.Scope, spec.Scope) && slices.Equal(gated.Audience, spec.Audience) &&
		gated.Refreshable == spec.Refreshable && gated.Description == spec.Description &&
		gated.IncludeReferenceToken == spec.IncludeReferenceToken
}

// decideCreate runs the creation gate for req outside any transaction.
func (s *Service) decideCreate(ctx context.Context, req accessapi.TokenGateRequest) error {
	b := s.wants(ctx, accessapi.ActionBeforeCreateToken)
	if b == nil {
		// The workers went while the first pass ran.
		return nil
	}
	d, err := b.g.BeforeCreate(ctx, req)
	return b.apply(ctx, accessapi.ActionBeforeCreateToken, d, err, "Token creation was refused by worker '%s'")
}

// gateRevoke asks BEFORE_REVOKE_TOKEN about the stored token rec before
// it is deleted.
func (s *Service) gateRevoke(ctx context.Context, rec model.Token) error {
	b := s.wants(ctx, accessapi.ActionBeforeRevokeToken)
	if b == nil {
		return nil
	}
	if s.inTx(ctx) {
		return fmt.Errorf("%w: %s of %s", ErrGateInTransaction, accessapi.ActionBeforeRevokeToken, rec.ID)
	}
	p, _ := kernel.FromContext(ctx)
	gated := GatedToken(rec)
	d, err := b.g.BeforeRevoke(ctx, accessapi.TokenGateRequest{
		Token: &gated, UserContext: userContext(p, gated.Username), Principal: p, ProjectKey: rec.ProjectKey,
	})
	return b.apply(ctx, accessapi.ActionBeforeRevokeToken, d, err, "Token revocation was refused by worker '%s'")
}

// apply turns a gate's answer into the operation's: a refusal is a
// *accessapi.TokenRefusal, with refused naming the worker when it sent no
// message [I]; a warning is noted and the operation proceeds; a gate that
// could not decide lets it proceed, as a failing worker does [I]
// (HOOK-01). The workers gate adds a warning to the request's
// X-JFrog-Worker-Warning itself.
func (b *gateBox) apply(
	ctx context.Context, action string, d accessapi.TokenDecision, err error, refused string,
) error {
	if err != nil {
		b.log.WarnContext(ctx, "token gate did not decide; the operation proceeds", "action", action, "error", err)
		return nil
	}
	switch d.Outcome {
	case accessapi.TokenRefuse:
		msg := d.Message
		if msg == "" {
			msg = fmt.Sprintf(refused, d.Worker)
		}
		return &accessapi.TokenRefusal{Action: action, Worker: d.Worker, Message: msg}
	case accessapi.TokenWarn:
		b.log.InfoContext(ctx, "token worker warned; the operation proceeds", "action", action, "message", d.Message)
	}
	return nil
}

// GatedToken describes the stored token rec as the token workers see it
// (the catalogue's Token): never its secrets. The type is generic for
// every token [I], and the owner is the service that issued it.
func GatedToken(rec model.Token) accessapi.GatedToken {
	out := accessapi.GatedToken{
		ID: rec.ID, Subject: rec.Subject, Scope: rec.Scope.String(), Audience: rec.Audience,
		Created: rec.IssuedAt.Unix(), Type: accessapi.TokenTypeGeneric, Description: rec.Description,
		ProjectKey: rec.ProjectKey,
	}
	if !rec.ExpiresAt.IsZero() {
		out.ExpirationTime = rec.ExpiresAt.Unix()
	}
	if sub, err := model.ParseSubject(rec.Subject); err == nil {
		out.Owner, out.Username = sub.ServiceID, sub.Name
	}
	return out
}

// userContext is who asks for a token operation: the request's caller,
// or for a request no user authenticated (an OIDC exchange, a refresh
// grant without credentials) the token's own user [I].
func userContext(p kernel.Principal, username string) accessapi.TokenUserContext {
	if p.Name == "" || p.Anonymous {
		return accessapi.TokenUserContext{ID: username, Realm: "internal"}
	}
	return accessapi.TokenUserContext{ID: p.Name, IsToken: p.TokenID != "", Realm: "internal"}
}

func scopeStrings(sc kernel.Scope) []string {
	out := make([]string, 0, len(sc.Entries))
	for _, e := range sc.Entries {
		out = append(out, e.String())
	}
	return out
}
