package repos

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

var (
	// ErrGateOutsideWrites is a repository gate asked by a call that is not
	// running under GateWrites. Every repository write runs in a metadata
	// transaction, where baseline rule 13 forbids a worker: a worker runs
	// in a helper process for up to 20 s, and every writer queued behind
	// the transaction's locks would wait for it. GateWrites asks the gate
	// between two passes instead; this error proves that for each call
	// site, so a change that asks the gate elsewhere fails its tests
	// rather than slowing every writer in production.
	ErrGateOutsideWrites = errors.New("repos: a repository gate was asked outside GateWrites")

	errGateUnsettled = errors.New("repos: the repository change kept changing under its gate")
)

// maxGatePasses bounds GateWrites: a pass after the first finds the
// changes as the gate approved them unless the configuration they were
// built from changed in between, which twice in a row is not worth
// chasing. HOOK-08's token gate (access/core/token) uses the same bound.
const maxGatePasses = 3

// Change is one repository change a gate decides: Config is the
// configuration in its validated, stored form (decision 0003), after
// PrepareCreate or Merge; Stored is an update's stored configuration, and
// a delete's Config is the stored configuration it removes.
type Change struct {
	Action string
	Config repo.Config
	Stored *repo.Config
}

// The context marks of GateWrites.
type (
	deferGateKey   struct{}
	settledGateKey struct{}
)

// deferredGate is what GateChanges returns inside GateWrites's pass: the
// requests the gate must decide outside the transaction, which this error
// rolls back.
type deferredGate struct {
	reqs []artifactsapi.GateRequest
	sums []string
}

func (e *deferredGate) Error() string {
	return "repos: the repository gate runs after this transaction"
}

// GateWrites runs fn, a unit of work that changes repositories inside a
// metadata transaction, with the BEFORE_REPO_* workers asked outside that
// transaction (baseline rule 13), as HOOK-08's GateCreates does for
// tokens. Without a gate fn runs once. Otherwise GateChanges, inside fn,
// returns an error that rolls fn's transaction back with nothing written
// whenever a worker wants a change; the gate decides those changes, and fn
// runs again knowing the decision, so the second GateChanges lets the
// same changes through without asking again. Changes that come out
// differently the second time, because the stored configuration changed
// in between, are asked about again. A refusal is the gate's
// *artifactsapi.GateRefusal; a warning is added to ctx's carrier.
func GateWrites[T any](ctx context.Context, gate artifactsapi.Gate, fn func(context.Context) (T, error)) (T, error) {
	if gate == nil {
		return fn(ctx)
	}
	var zero T
	settled := map[string]bool{}
	inner := context.WithValue(ctx, deferGateKey{}, true)
	for range maxGatePasses {
		out, err := fn(inner)
		var pending *deferredGate
		if !errors.As(err, &pending) {
			return out, err
		}
		if err := decide(ctx, gate, pending.reqs); err != nil {
			return zero, err
		}
		settled = maps.Clone(settled)
		for _, sum := range pending.sums {
			settled[sum] = true
		}
		inner = context.WithValue(inner, settledGateKey{}, settled)
	}
	return zero, errGateUnsettled
}

// Wanted reports whether gate's index holds an enabled worker of action
// that could match one of keys: a map lookup per key, so a caller can
// skip reading configurations nobody would be asked about.
func Wanted(gate artifactsapi.Gate, action string, keys ...string) bool {
	if gate == nil {
		return false
	}
	return slices.ContainsFunc(keys, func(k string) bool { return gate.Wants(action, k, "") })
}

// GateChanges asks gate about changes, which the caller is about to write
// in the transaction ctx carries, once each change is validated and
// authorised and before anything is written (baseline rule 12). It must
// run under GateWrites: it returns nil when no worker wants any change or
// GateWrites already decided them, and otherwise rolls the pass back so
// that GateWrites asks outside the transaction. The payload, a
// RepositoryPayload, is built only for a change a worker wants.
func GateChanges(ctx context.Context, gate artifactsapi.Gate, changes []Change) error {
	if gate == nil {
		return nil
	}
	p, _ := kernel.FromContext(ctx)
	settled, _ := ctx.Value(settledGateKey{}).(map[string]bool)
	pending := &deferredGate{}
	for _, c := range changes {
		if !gate.Wants(c.Action, c.Config.Key, "") {
			continue
		}
		payload := ChangePayload(p, c)
		raw, err := json.Marshal(payload)
		if err != nil {
			return fmt.Errorf("encode the %s payload of %s: %w", c.Action, c.Config.Key, err)
		}
		sum := sha256.Sum256(append([]byte(c.Action+"\n"), raw...))
		key := hex.EncodeToString(sum[:])
		if settled[key] {
			continue
		}
		pending.reqs = append(pending.reqs, artifactsapi.GateRequest{
			Action: c.Action, RepoKey: c.Config.Key, Principal: p, Payload: payload,
		})
		pending.sums = append(pending.sums, key)
	}
	if len(pending.reqs) == 0 {
		return nil
	}
	if deferred, _ := ctx.Value(deferGateKey{}).(bool); !deferred {
		return fmt.Errorf("%w: %s for %s", ErrGateOutsideWrites, pending.reqs[0].Action, pending.reqs[0].RepoKey)
	}
	return pending
}

// refusedTexts are the refusals of a worker that sent no message, naming
// the repository and the worker [I], as the item gates' do.
var refusedTexts = map[string]string{
	artifactsapi.ActionBeforeRepoCreate: "Creation of repository '%s' was refused by worker '%s'",
	artifactsapi.ActionBeforeRepoUpdate: "Update of repository '%s' was refused by worker '%s'",
	artifactsapi.ActionBeforeRepoDelete: "Deletion of repository '%s' was refused by worker '%s'",
}

// decide runs gate for each of reqs, in the request's order, outside any
// transaction. The first refusal refuses every change of the request,
// as JFrog's batch create, update and delete abort the whole batch on one
// STOP, and the rest are not asked. A warning is added to ctx's carrier.
// A gate that cannot decide lets its change proceed, as a failing worker
// does [I] (HOOK-01).
func decide(ctx context.Context, gate artifactsapi.Gate, reqs []artifactsapi.GateRequest) error {
	for _, req := range reqs {
		d, err := gate.Before(ctx, req)
		if err != nil {
			continue
		}
		switch d.Outcome {
		case artifactsapi.GateRefuse:
			if d.Message == "" {
				d.Message = fmt.Sprintf(refusedTexts[req.Action], req.RepoKey, d.Worker)
			}
			return d.Refusal(req.Action) //nolint:wrapcheck // the *GateRefusal each API answers in its envelope
		case artifactsapi.GateWarn:
			artifactsapi.AddGateWarning(ctx, d.Message)
		}
	}
	return nil
}

// ChangePayload is c's worker input, for the caller p: config for a
// create, changeAttributes for an update, neither for a delete.
func ChangePayload(p kernel.Principal, c Change) artifactsapi.RepositoryPayload {
	user := artifactsapi.NewRepoUserContext(p)
	out := artifactsapi.RepositoryPayload{
		Context:     artifactsapi.RepoEventContext{Actor: user.ID},
		Metadata:    artifactsapi.NewRepoMetadata(c.Config),
		UserContext: user,
		Class:       c.Config.Class,
	}
	switch c.Action {
	case artifactsapi.ActionBeforeRepoCreate:
		config := repo.Full(c.Config)
		out.Config = &config
	case artifactsapi.ActionBeforeRepoUpdate:
		var stored repo.Config
		if c.Stored != nil {
			stored = *c.Stored
		}
		changes := ChangeAttributes(stored, c.Config)
		out.ChangeAttributes = &changes
	}
	return out
}
