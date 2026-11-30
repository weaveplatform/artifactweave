package topology

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/internal/federation/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/tx"
)

// SourceGroup is the one connection group key a 7.x platform federation
// takes: the controller is the source, and the group lists its followers.
const SourceGroup = "source-jpd"

// CurationEntities are the entity types 7.x's createFederation requires,
// each once (the Curation Federation reference, "Fixed entity types (must
// all be included as-is)"). artifactweave stores them as configuration
// only; P27 moves the Curation data they name (decision 0025).
var CurationEntities = []string{
	"catalog.customLabels",
	"xray.curationCondition",
	"xray.curationPkgType",
	"xray.curationPolicy",
}

// Errors of the pfed federation operations, which /pfed answers 404 and
// 409; what it answers 400 is a *FederationRefusal.
var (
	// ErrNoFederation is a federation id no federation holds.
	ErrNoFederation = fmt.Errorf("no such platform federation: %w", kernel.ErrNotFound)
	// ErrFederationExists is a name another federation holds.
	ErrFederationExists = fmt.Errorf("platform federation name taken: %w", kernel.ErrConflict)
)

// FederationRefusal is a federation createFederation refuses (400), with
// the reason pfed reports.
type FederationRefusal struct{ Reason string }

func (r *FederationRefusal) Error() string { return "invalid platform federation: " + r.Reason }

// Unwrap makes a refusal a kernel.ErrInvalid.
func (r *FederationRefusal) Unwrap() error { return kernel.ErrInvalid }

func refuseFederation(format string, args ...any) error {
	return &FederationRefusal{Reason: fmt.Sprintf(format, args...)}
}

// FederationStore is what the federations read and write: the peer
// records, whose follower ids connection groups name, and the stored
// federations, in one unit of work.
type FederationStore interface {
	tx.Runner
	Peers() port.PeerStore
	Platform() port.PlatformStore
}

// Federations serves pfed's platform federations (decision 0025,
// "Platform federations"): named connection groups of follower JPDs and
// the Curation entity types they cover, stored as configuration. No data
// moves until P27, so a federation is a partial foundation.
type Federations struct {
	Store FederationStore
	// Authorize refuses a caller who is not currently an administrator;
	// every operation calls it first.
	Authorize func(ctx context.Context) error
	// Rand defaults to crypto/rand; it draws federation ids.
	Rand io.Reader
}

// NewFederation is createFederation's body. A nil group, as against an
// empty one, is a group whose target_jpd_ids was left out.
type NewFederation struct {
	Name        string
	Description string
	Groups      map[string][]string
	Entities    []string
}

// idBytes is the random part of a federation id: 7.x documents ids like
// fed-abc123, which the server generates, so only the prefix is kept.
const idBytes = 8

// Create stores f as a new federation (POST /pfed/api/v1/federations):
// the name is required and unique (ErrFederationExists), the connection
// groups are exactly source-jpd listing distinct follower ids, and the
// entities are the four Curation types, each once; anything else is a
// *FederationRefusal. The followers are checked in the transaction that
// stores the federation, against the same peer records removing a
// follower changes.
func (s Federations) Create(ctx context.Context, f NewFederation) (model.PlatformFederation, error) {
	if err := s.admit(ctx); err != nil {
		return model.PlatformFederation{}, err
	}
	targets, err := validFederation(f)
	if err != nil {
		return model.PlatformFederation{}, err
	}
	out := model.PlatformFederation{
		Name:             f.Name,
		Description:      f.Description,
		ConnectionGroups: map[string][]string{SourceGroup: targets},
		Entities:         slices.Clone(f.Entities),
	}
	err = s.Store.Tx(ctx, func(ctx context.Context) error {
		if err := s.followersExist(ctx, targets); err != nil {
			return err
		}
		all, err := s.Store.Platform().Federations(ctx)
		if err != nil {
			return fmt.Errorf("list platform federations: %w", err)
		}
		if slices.ContainsFunc(all, func(o model.PlatformFederation) bool { return o.Name == f.Name }) {
			return fmt.Errorf("%w: %s", ErrFederationExists, f.Name)
		}
		if out.ID, err = s.newID(all); err != nil {
			return err
		}
		// The unique index on name settles a concurrent create the list
		// above could not see; its conflict is the same answer.
		if err := s.Store.Platform().PutFederation(ctx, out); err != nil {
			if errors.Is(err, kernel.ErrConflict) {
				return fmt.Errorf("%w: %s", ErrFederationExists, f.Name)
			}
			return fmt.Errorf("store platform federation %s: %w", f.Name, err)
		}
		return nil
	})
	if err != nil {
		return model.PlatformFederation{}, err //nolint:wrapcheck // the transaction's own errors are wrapped
	}
	return out, nil
}

// validFederation checks f's fields and returns the source group's
// follower ids.
func validFederation(f NewFederation) ([]string, error) {
	if strings.TrimSpace(f.Name) == "" {
		return nil, refuseFederation("name is required")
	}
	targets, ok := f.Groups[SourceGroup]
	if len(f.Groups) != 1 || !ok {
		return nil, refuseFederation("connection_groups must contain exactly one key, %s", SourceGroup)
	}
	if targets == nil {
		return nil, refuseFederation("connection_groups.%s.target_jpd_ids is required", SourceGroup)
	}
	seen := make(map[string]bool, len(targets))
	for _, id := range targets {
		if seen[id] {
			return nil, refuseFederation("target_jpd_ids lists follower JPD %s more than once", id)
		}
		seen[id] = true
	}
	if !curationEntities(f.Entities) {
		return nil, refuseFederation("entities must list %s, each once", strings.Join(CurationEntities, ", "))
	}
	return slices.Clone(targets), nil
}

// curationEntities reports whether types are the four Curation types,
// each once, in any order.
func curationEntities(types []string) bool {
	sorted := slices.Sorted(slices.Values(types))
	return slices.Equal(sorted, CurationEntities)
}

// followersExist refuses an id that names no follower.
func (s Federations) followersExist(ctx context.Context, ids []string) error {
	peers, err := s.Store.Peers().List(ctx, port.PeerFilter{UseCase: model.UsePlatformFederation})
	if err != nil {
		return fmt.Errorf("list follower peers: %w", err)
	}
	for _, id := range ids {
		// A follower's own record of its controller holds no follower id,
		// so "" must not match it.
		if id == "" || !slices.ContainsFunc(peers, func(p model.Peer) bool { return p.FollowerID == id }) {
			return refuseFederation("No follower JPD has id %s", id)
		}
	}
	return nil
}

// newID draws a federation id no stored federation holds.
func (s Federations) newID(all []model.PlatformFederation) (string, error) {
	r := s.Rand
	if r == nil {
		r = rand.Reader
	}
	for {
		b := make([]byte, idBytes)
		if _, err := io.ReadFull(r, b); err != nil {
			return "", fmt.Errorf("draw platform federation id: %w", err)
		}
		id := "fed-" + hex.EncodeToString(b)
		if !slices.ContainsFunc(all, func(o model.PlatformFederation) bool { return o.ID == id }) {
			return id, nil
		}
	}
}

// List returns every federation ordered by name (GET
// /pfed/api/v1/federations).
func (s Federations) List(ctx context.Context) ([]model.PlatformFederation, error) {
	if err := s.admit(ctx); err != nil {
		return nil, err
	}
	all, err := s.Store.Platform().Federations(ctx)
	if err != nil {
		return nil, fmt.Errorf("list platform federations: %w", err)
	}
	slices.SortFunc(all, func(a, b model.PlatformFederation) int {
		return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.ID, b.ID))
	})
	return all, nil
}

// Get returns federation id (GET /pfed/api/v1/federations/{id});
// ErrNoFederation when none has it.
func (s Federations) Get(ctx context.Context, id string) (model.PlatformFederation, error) {
	if err := s.admit(ctx); err != nil {
		return model.PlatformFederation{}, err
	}
	f, err := s.Store.Platform().Federation(ctx, id)
	if errors.Is(err, kernel.ErrNotFound) {
		return model.PlatformFederation{}, fmt.Errorf("%w: %s", ErrNoFederation, id)
	}
	if err != nil {
		return model.PlatformFederation{}, fmt.Errorf("read platform federation %s: %w", id, err)
	}
	return f, nil
}

// Delete removes federation id (DELETE /pfed/api/v1/federations/{id}); its
// followers stay added and paired. ErrNoFederation when none has it.
func (s Federations) Delete(ctx context.Context, id string) error {
	if err := s.admit(ctx); err != nil {
		return err
	}
	err := s.Store.Platform().DeleteFederation(ctx, id)
	if errors.Is(err, kernel.ErrNotFound) {
		return fmt.Errorf("%w: %s", ErrNoFederation, id)
	}
	if err != nil {
		return fmt.Errorf("delete platform federation %s: %w", id, err)
	}
	return nil
}

// admit refuses a caller Authorize does not admit, and every caller when
// there is no Authorize.
func (s Federations) admit(ctx context.Context) error {
	if s.Authorize == nil {
		return fmt.Errorf("platform federation authority unavailable: %w", kernel.ErrStore)
	}
	return s.Authorize(ctx)
}
