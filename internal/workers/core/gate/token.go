package gate

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
	"github.com/weaveplatform/artifactweave/internal/workers/core/afteraction"
	"github.com/weaveplatform/artifactweave/internal/workers/core/execute"
	"github.com/weaveplatform/artifactweave/internal/workers/core/model"
)

// errNoQueue is BeforeExpiry without a work queue to stage its runs on.
var errNoQueue = errors.New("gate: token expiry runs need a work queue")

// maxExpiryData bounds one BEFORE_TOKEN_EXPIRY run's input: half the work
// queue's item limit, as afteraction.Dispatch allows, since the item
// wraps it. That also keeps it far below the 100 KiB a worker takes in.
const maxExpiryData = work.MaxWorkPayload / 2

// TokenGate is the workers module's accessapi.TokenGate (HOOK-08) over
// the gate's index of enabled workers: Wants answers from memory,
// BeforeCreate and BeforeRevoke run the matching workers synchronously,
// and BeforeExpiry stages afteraction.Kind work items in the caller's
// transaction for the work queue to run later.
type TokenGate struct {
	g *Gate
	// queue stages BeforeExpiry's runs; nil refuses them.
	queue afteraction.Queue
}

var _ accessapi.TokenGate = (*TokenGate)(nil)

// Tokens returns the token gate over g's index, staging expiry runs on
// queue.
func (g *Gate) Tokens(queue afteraction.Queue) *TokenGate {
	return &TokenGate{g: g, queue: queue}
}

// Wants reports whether an enabled, unblocked worker of action exists.
// It reads no store and starts no helper, so a token no worker wants
// costs a map lookup.
func (t *TokenGate) Wants(action string) bool {
	now := t.g.d.Now()
	for _, e := range t.g.ix.Load().byAction[action] {
		if !e.w.Blocked(now) {
			return true
		}
	}
	return false
}

// selects reports whether worker w runs for a token of projectKey: a
// global worker for every token, a project worker for its project's
// alone [I].
func selects(w model.Worker, projectKey string) bool {
	return w.ProjectKey == "" || w.ProjectKey == projectKey
}

// BeforeCreate runs the BEFORE_CREATE_TOKEN workers.
func (t *TokenGate) BeforeCreate(ctx context.Context, req accessapi.TokenGateRequest) (accessapi.TokenDecision, error) {
	return t.before(ctx, accessapi.ActionBeforeCreateToken, req)
}

// BeforeRevoke runs the BEFORE_REVOKE_TOKEN workers.
func (t *TokenGate) BeforeRevoke(ctx context.Context, req accessapi.TokenGateRequest) (accessapi.TokenDecision, error) {
	return t.before(ctx, accessapi.ActionBeforeRevokeToken, req)
}

// before runs every worker of action that selects req's token, in key
// order, and combines their answers as Gate.Before does: the first STOP
// refuses, WARN messages accumulate, and a worker that fails, is blocked
// or is on the call chain does not refuse [I]. Only the status and the
// message are read: whatever else a worker returns, a changed tokenSpec
// or scope included, never reaches the token (baseline rule 12). A WARN
// is also added to the request's X-JFrog-Worker-Warning carrier
// (artifacts/api), which the router writes on every write request's
// answer.
func (t *TokenGate) before(
	ctx context.Context, action string, req accessapi.TokenGateRequest,
) (accessapi.TokenDecision, error) {
	decision := accessapi.TokenDecision{}
	var payload json.RawMessage
	var warnings []string
	for _, e := range t.g.ix.Load().byAction[action] {
		if !selects(e.w, req.ProjectKey) {
			continue
		}
		if payload == nil {
			b, err := json.Marshal(req)
			if err != nil {
				return decision, fmt.Errorf("encode the %s payload: %w", action, err)
			}
			payload = b
		}
		out, err := t.g.d.Runner.Run(ctx, e.w, model.TriggerEvent, payload, execute.RunOptions{
			TriggeredBy: req.Principal.Name,
		})
		switch {
		case err != nil && ctx.Err() != nil:
			return decision, fmt.Errorf("run worker %s: %w", e.w.Key, err)
		case err != nil:
			t.g.d.Log.WarnContext(ctx, "before-action worker did not decide; the operation proceeds",
				"worker", e.w.Key, "action", action, "trace_id", out.TraceID, "error", err)
			continue
		case out.Failed():
			t.g.d.Log.WarnContext(ctx, "before-action worker failed; the operation proceeds",
				"worker", e.w.Key, "action", action, "trace_id", out.TraceID,
				"error_code", out.ErrorCode, "error", out.ErrorMessage)
			continue
		}
		switch out.Decision {
		case model.Stop:
			return accessapi.TokenDecision{Outcome: accessapi.TokenRefuse, Message: out.Message, Worker: e.w.Key}, nil
		case model.Warn:
			msg := out.Message
			if msg == "" {
				msg = fmt.Sprintf("Worker '%s' returned a warning", e.w.Key)
			}
			warnings = append(warnings, msg)
		}
	}
	if len(warnings) > 0 {
		decision.Outcome, decision.Message = accessapi.TokenWarn, strings.Join(warnings, "; ")
		artapi.AddGateWarning(ctx, decision.Message)
	}
	return decision, nil
}

// expiryRequest is BEFORE_TOKEN_EXPIRY's input: the tokens about to
// expire, and the system's user context, since no user asked [I].
//
//nolint:tagliatelle // the names of JFrog's worker payloads (the catalogue's samples)
type expiryRequest struct {
	Tokens      []accessapi.GatedToken     `json:"tokens"`
	UserContext accessapi.TokenUserContext `json:"userContext"`
}

// BeforeExpiry stages one run of each enabled BEFORE_TOKEN_EXPIRY worker
// for the tokens it selects, in ctx's transaction: one afteraction.Kind
// item per worker and batch, which the work queue runs later outside any
// transaction (baseline rule 13). A batch whose input would pass
// maxExpiryData is split, so every run's payload fits the queue's item. A
// token whose description alone is too large for a run is left out, with
// a WARN line.
func (t *TokenGate) BeforeExpiry(ctx context.Context, tokens []accessapi.GatedToken) error {
	list := t.g.ix.Load().byAction[accessapi.ActionBeforeTokenExpiry]
	if len(list) == 0 || len(tokens) == 0 {
		return nil
	}
	if t.queue == nil {
		return errNoQueue
	}
	now := t.g.d.Now()
	for _, e := range list {
		var mine []accessapi.GatedToken
		for _, tok := range tokens {
			if selects(e.w, tok.ProjectKey) {
				mine = append(mine, tok)
			}
		}
		batches, err := t.expiryBatches(ctx, e.w.Key, mine)
		if err != nil {
			return err
		}
		for _, data := range batches {
			raw, err := json.Marshal(afteraction.Item{
				Worker: e.w.Key, Action: accessapi.ActionBeforeTokenExpiry, Data: data,
				TriggeredBy: accessapi.SystemUserContext.ID, At: now,
			})
			if err != nil {
				return fmt.Errorf("encode the token expiry run: %w", err)
			}
			if err := t.queue.Enqueue(ctx, afteraction.Kind, e.w.Key+"/expiry-"+randomKey(), raw); err != nil {
				return fmt.Errorf("queue worker %s for %s: %w", e.w.Key, accessapi.ActionBeforeTokenExpiry, err)
			}
		}
	}
	return nil
}

// expiryBatches encodes tokens as BEFORE_TOKEN_EXPIRY inputs of at most
// maxExpiryData bytes each, in order.
func (t *TokenGate) expiryBatches(ctx context.Context, worker string, tokens []accessapi.GatedToken) ([]json.RawMessage, error) {
	var out []json.RawMessage
	encode := func(batch []accessapi.GatedToken) (json.RawMessage, error) {
		b, err := json.Marshal(expiryRequest{Tokens: batch, UserContext: accessapi.SystemUserContext})
		if err != nil {
			return nil, fmt.Errorf("encode the token expiry payload: %w", err)
		}
		return b, nil
	}
	var batch []accessapi.GatedToken
	var last json.RawMessage
	for _, tok := range tokens {
		next, err := encode(append(batch, tok))
		if err != nil {
			return nil, err
		}
		if len(next) <= maxExpiryData {
			batch, last = append(batch, tok), next
			continue
		}
		if len(batch) > 0 {
			out = append(out, last)
		}
		alone, err := encode([]accessapi.GatedToken{tok})
		if err != nil {
			return nil, err
		}
		if len(alone) > maxExpiryData {
			t.g.d.Log.WarnContext(ctx, "token too large for a BEFORE_TOKEN_EXPIRY run; left out",
				"worker", worker, "token_id", tok.ID, "bytes", len(alone))
			batch, last = nil, nil
			continue
		}
		batch, last = []accessapi.GatedToken{tok}, alone
	}
	if len(batch) > 0 {
		out = append(out, last)
	}
	return out, nil
}

// randomKey keys one staged run, so two sweeps' runs never coalesce.
func randomKey() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
