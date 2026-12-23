package topology

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/federation/core/federated"
	"github.com/weaveplatform/artifactweave/internal/federation/core/pairing"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// Linking is the Linked and Follow collaborators of Service over
// repository configuration, which artifacts/api owns (decision 0044).
type Linking struct {
	// Repositories is nil when the module was built without the artifacts
	// contract; no repository can then link a topology.
	Repositories artifactsapi.Repositories
	// Membership builds the membership service as the module stands when
	// Follow runs. Its error means the store keeps no federated members.
	Membership func() (federated.Membership, error)
}

// Follow gives every federated repository linking topology key the
// members its sites now make, in the topology update's transaction, and
// queues configSync to them, as a member list changed through the
// repositories API is sent (decision 0025, "Topology-linked
// repositories"). A member it drops is forgotten by the stream engine
// (Membership.Dropped). A site its repositories cannot take as a member,
// such as a JPD not paired for federated-repo, refuses the update with the
// repository's reason.
func (l Linking) Follow(ctx context.Context, key string) error {
	if l.Repositories == nil {
		return nil
	}
	ms, err := l.Membership()
	if err != nil {
		// A store without membership holds no federated members to keep.
		return nil //nolint:nilerr // see above
	}
	all, err := l.Repositories.List(ctx, artifactsapi.RepoFilter{})
	if err != nil {
		return fmt.Errorf("list repositories: %w", err)
	}
	for _, c := range all {
		if c.GridTopologyID != key || c.Class != repo.Federated {
			continue
		}
		before := slices.Clone(c.Members)
		if err := ms.Admit(ctx, &c); err != nil {
			return followRefusal(c.Key, err)
		}
		if sameMemberList(before, c.Members) {
			continue
		}
		if err := l.Repositories.Update(ctx, c); err != nil {
			return fmt.Errorf("update repository %s: %w", c.Key, err)
		}
		if err := ms.Reconcile(ctx, c, true); err != nil {
			return followRefusal(c.Key, err)
		}
	}
	return nil
}

// followRefusal turns a membership refusal into the topology update's 400.
func followRefusal(repoKey string, err error) error {
	var refusal *federated.RefusalError
	if errors.As(err, &refusal) {
		return &Error{Kind: kernel.ErrInvalid, Message: fmt.Sprintf(
			"Repository '%s' cannot take the topology's sites as members: %s", repoKey, refusal.Message)}
	}
	return err
}

// sameMemberList reports whether two stored member lists are equal, an
// unset enabled flag reading as true as it is stored.
func sameMemberList(a, b []repo.Member) bool {
	return slices.EqualFunc(a, b, func(x, y repo.Member) bool {
		return x.URL == y.URL && x.Mode == y.Mode &&
			(x.Enabled == nil || x.Enabled.Bool()) == (y.Enabled == nil || y.Enabled.Bool())
	})
}

// Linked returns the keys of the repositories whose gridTopologyId is key,
// read through artifacts/api, the owner of repository configuration
// (decision 0044). Without that contract no repository can link a topology.
func (l Linking) Linked(ctx context.Context, key string) ([]string, error) {
	if l.Repositories == nil {
		return nil, nil
	}
	all, err := l.Repositories.List(ctx, artifactsapi.RepoFilter{})
	if err != nil {
		return nil, fmt.Errorf("list repositories: %w", err)
	}
	var out []string
	for _, c := range all {
		if c.GridTopologyID == key {
			out = append(out, c.Key)
		}
	}
	return out, nil
}

// StaleAfterInterval is the pairing service's stale window for the probe
// interval the module holds now, read when a status is derived because the
// interval may be set after the service is built; an unset interval is the
// default.
func StaleAfterInterval(interval time.Duration) time.Duration {
	if interval <= 0 {
		interval = pairing.DefaultProbeInterval
	}
	return pairing.StaleAfterProbes(interval)
}
