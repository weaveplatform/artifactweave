package token

import (
	"context"
	"fmt"
	"strings"

	"github.com/weaveplatform/artifactweave/internal/platform/instance"
)

// PrepareClone is the token service's part of `artifactweave instance
// clone`, in the transaction ctx carries; the service must have been built
// over the clone's new identity. It drops every token key imported from a
// peer with its validity setting, and rotates the signing key: the copy and
// the original would otherwise hold one private key, and either could mint
// a token from a pre-clone credential that the other accepts. The inherited
// key retires as any rotation retires it, so the tokens issued before the
// backup keep verifying. The OnRotate hooks do not run: they share the new
// key with peers, and a clone has none.
//
// Rotate is not called because it takes rotateMu outside any transaction;
// the clone command is the only caller here and runs nothing else.
func (s *Service) PrepareClone(ctx context.Context, r *instance.CloneReport) error {
	all, err := s.st.Keys().SigningKeys(ctx)
	if err != nil {
		return fmt.Errorf("token: signing keys: %w", err)
	}
	peers := map[string]bool{}
	var imported int64
	for _, k := range all {
		rest, ok := strings.CutPrefix(k.Alias, federatedPrefix)
		// The alias ends in -<kid>, and a kid holds no dash (kidPattern).
		if i := strings.LastIndexByte(rest, '-'); ok && i > 0 {
			peers[rest[:i]] = true
			imported++
		}
	}
	settings, err := s.st.Settings().Keys(ctx)
	if err != nil {
		return fmt.Errorf("token: settings: %w", err)
	}
	for _, key := range settings {
		if peer, ok := strings.CutPrefix(key, federatedSetting); ok && peer != "" {
			peers[peer] = true
		}
	}
	for peer := range peers {
		if err := s.dropPeerKeys(ctx, peer, nil); err != nil {
			return err
		}
	}
	r.Count(instance.CloneDiscarded, "token keys from peers", imported)
	if err := s.rotate(ctx); err != nil {
		return err
	}
	r.Count(instance.CloneChanged, "token signing keys rotated", 1)
	return nil
}
