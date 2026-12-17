package sql

import (
	"context"

	"github.com/weaveplatform/artifactweave/internal/platform/instance"
)

// PrepareClone is the access module's store clone hook, in the transaction
// ctx carries: it deletes the token records that came from a peer through
// Access Federation (model.Token.Origin). Only that peer's imported key
// verifies them, and the clone keeps no peer's key, so they could never be
// used on it. Users, groups, permissions, projects and this instance's own
// tokens stay; the token service rotates the signing key and drops the
// imported keys (token.Service.PrepareClone).
func (s *Store) PrepareClone(ctx context.Context, _ instance.Clone, r *instance.CloneReport) error {
	n, err := s.Exec(ctx, "clone: discard peer tokens", "DELETE FROM tokens WHERE origin <> ''")
	if err != nil {
		return err //nolint:wrapcheck // Exec names the operation
	}
	r.Count(instance.CloneDiscarded, "tokens from peers", n)
	return nil
}
