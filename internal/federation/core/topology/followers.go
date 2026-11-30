package topology

import (
	"cmp"
	"context"
	"fmt"
	"slices"

	"github.com/weaveplatform/artifactweave/internal/federation/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// ErrNoFollower reports a follower id no JPD holds.
var ErrNoFollower = fmt.Errorf("no such follower JPD: %w", kernel.ErrNotFound)

// Followers returns the follower JPDs this instance added through pfed,
// ordered by follower id, to a caller Authorize admits (GET
// /pfed/api/v1/jpd). They are JPDs like any other, read through the same
// view, so pfed and Grid never disagree about one.
func (s Service) Followers(ctx context.Context) ([]api.JPD, error) {
	if err := s.admit(ctx); err != nil {
		return nil, err
	}
	return s.followers(ctx)
}

func (s Service) followers(ctx context.Context) ([]api.JPD, error) {
	all, err := s.JPDs(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]api.JPD, 0, len(all))
	for _, j := range all {
		if j.FollowerID != "" {
			out = append(out, j)
		}
	}
	slices.SortFunc(out, func(a, b api.JPD) int { return cmp.Compare(a.FollowerID, b.FollowerID) })
	return out, nil
}

// Follower returns follower JPD id to a caller Authorize admits (GET
// /pfed/api/v1/jpd/{id}); ErrNoFollower when no JPD holds the id. A
// federation's connection groups name followers by this id, so it is also
// how a connection group is checked to name only followers.
func (s Service) Follower(ctx context.Context, id string) (api.JPD, error) {
	all, err := s.Followers(ctx)
	if err != nil {
		return api.JPD{}, err
	}
	if i := slices.IndexFunc(all, func(j api.JPD) bool { return j.FollowerID == id }); i >= 0 {
		return all[i], nil
	}
	return api.JPD{}, fmt.Errorf("%w: %s", ErrNoFollower, id)
}

// admit refuses a caller Authorize does not admit, and every caller when
// there is no Authorize.
func (s Service) admit(ctx context.Context) error {
	if s.Authorize == nil {
		return fmt.Errorf("JPD authority unavailable: %w", kernel.ErrStore)
	}
	return s.Authorize(ctx)
}
