package signing

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	fedapi "github.com/weaveplatform/artifactweave/internal/federation/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// Report messages for the outcomes that reach no edge.
const (
	MessageNoEdge = "there is no edge to propagate to"
	MessageNoKey  = "no signing key matched"
)

// maxConcurrentPushes bounds the edges pushed to at once, so a large estate
// neither waits on each edge's timeout in turn nor opens a connection to
// every edge together.
const maxConcurrentPushes = 8

// EdgePropagator is the Propagator over federation's edge listing and its
// signed trusted key push (decision 0023, "Trusted keys"; KEY-04). Every
// edge, a peer paired for distribution that reported edge_role, receives
// the public halves of the selected keys in one request. Nil Edges or Push
// is a source with no edge.
type EdgePropagator struct {
	Keys  accessapi.BundleSigningKeys
	Edges fedapi.DistributionPeers
	Push  fedapi.TrustedKeyPush
	// Log receives each failed push with its cause, which the report
	// reduces to a reason; nil logs nothing.
	Log *slog.Logger
}

var _ Propagator = EdgePropagator{}

// Propagate pushes the keys with aliases to every edge and reports one
// detail per edge and key. Aliases with no key are skipped; when none is
// left the status is NO_GPG_KEY_TO_PROPAGATE. The status is SUCCESS when
// every edge took the keys, PARTIAL_SUCCESS when some did, and FAILURE
// when none did or there is no edge. Only a store fault is an error: an
// edge's failure is its detail, and the message names each failed edge
// with its reason (unreachable, refused, conflict) and never a key.
func (p EdgePropagator) Propagate(ctx context.Context, aliases []string) (Report, error) {
	keys, err := p.publicKeys(ctx, aliases)
	if err != nil {
		return Report{}, err
	}
	if len(keys) == 0 {
		return Report{Status: StatusNoKey, Message: MessageNoKey}, nil
	}
	edges, err := p.edges(ctx)
	if err != nil {
		return Report{}, err
	}
	if len(edges) == 0 || p.Push == nil {
		return Report{Status: StatusFailure, Message: MessageNoEdge}, nil
	}
	reasons := make([]error, len(edges))
	var wg sync.WaitGroup
	slots := make(chan struct{}, maxConcurrentPushes)
	for i, e := range edges {
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			reasons[i] = p.Push.Push(ctx, e.InstanceID, keys)
			if reasons[i] != nil && p.Log != nil {
				p.Log.WarnContext(ctx, "propagate signing keys to an edge", "edge", e.InstanceID, "error", reasons[i])
			}
		})
	}
	wg.Wait()
	return report(edges, keys, reasons), nil
}

// publicKeys returns the public halves of the keys with aliases, skipping
// an alias with no key. Nothing else of a key is read into the result.
func (p EdgePropagator) publicKeys(ctx context.Context, aliases []string) ([]fedapi.PublicKey, error) {
	if p.Keys == nil {
		return nil, nil
	}
	var out []fedapi.PublicKey
	seen := map[string]bool{}
	for _, alias := range aliases {
		if seen[alias] {
			continue
		}
		seen[alias] = true
		k, err := p.Keys.Get(ctx, alias)
		switch {
		case errors.Is(err, kernel.ErrNotFound):
			continue
		case err != nil:
			return nil, fmt.Errorf("signing: read key %q: %w", alias, err)
		}
		out = append(out, fedapi.PublicKey{Alias: k.Alias, PublicKey: k.PublicKey})
	}
	return out, nil
}

// edges returns the peers that reported edge_role, none without Edges.
func (p EdgePropagator) edges(ctx context.Context) ([]fedapi.DistributionPeer, error) {
	if p.Edges == nil {
		return nil, nil
	}
	all, err := p.Edges.Edges(ctx)
	if err != nil {
		return nil, fmt.Errorf("signing: list edges: %w", err)
	}
	out := all[:0:0]
	for _, e := range all {
		if e.EdgeRole {
			out = append(out, e)
		}
	}
	return out, nil
}

// report aggregates the pushes: reasons[i] is edges[i]'s outcome.
func report(edges []fedapi.DistributionPeer, keys []fedapi.PublicKey, reasons []error) Report {
	r := Report{Details: make([]ReportDetail, 0, len(edges)*len(keys))}
	var failed []string
	for i, e := range edges {
		status := StatusSuccess
		if reasons[i] != nil {
			status = StatusFailure
			failed = append(failed, fmt.Sprintf("%s (%s)", e.SiteName, reasonClass(reasons[i])))
		}
		for _, k := range keys {
			r.Details = append(r.Details, ReportDetail{JPDID: e.InstanceID, Name: e.SiteName, KeyAlias: k.Alias, Status: status})
		}
	}
	switch {
	case len(failed) == 0:
		r.Status = StatusSuccess
	case len(failed) == len(edges):
		r.Status = StatusFailure
	default:
		r.Status = StatusPartialSuccess
	}
	if len(failed) > 0 {
		r.Message = fmt.Sprintf("propagation failed on %d of %d edges: %s", len(failed), len(edges), strings.Join(failed, ", "))
	}
	return r
}

// reasonClass names why a push failed. The class is all the report says:
// the push error's own text, with addresses and statuses, stays out of the
// answer.
func reasonClass(err error) string {
	switch {
	case errors.Is(err, fedapi.ErrPeerConflict):
		return "conflict: the edge trusts another key under the alias"
	case errors.Is(err, fedapi.ErrPeerRefused):
		return "refused"
	case errors.Is(err, kernel.ErrNotFound):
		return "no longer an edge"
	default:
		return "unreachable"
	}
}
