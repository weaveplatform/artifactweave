package sql

import (
	"context"
	"fmt"
	"strings"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/platform/instance"
)

// PrepareClone is the artifacts module's clone hook, in the transaction ctx
// carries. Archived items move from the original's archive namespace to the
// clone's: archived content is addressed by digest, so only the records
// change, and the clone can restore every archive it copied (decision 0024,
// "Namespace"). Each federated repository keeps its class and content but
// only its own member, and loses its Grid topology link: the other members
// and the topology name the original's peers, which the federation hook
// discards.
func (s *Store) PrepareClone(ctx context.Context, c instance.Clone, r *instance.CloneReport) error {
	n, err := s.Exec(ctx, "clone: move archived items",
		"UPDATE archived_items SET namespace = ? WHERE namespace = ?", c.New.NamespaceID, c.Old.NamespaceID)
	if err != nil {
		return err //nolint:wrapcheck // Exec names the operation
	}
	r.Count(instance.CloneChanged, "archived items moved to the new namespace", n)
	federated, err := s.Repos().List(ctx, port.RepoFilter{Class: repo.Federated})
	if err != nil {
		return fmt.Errorf("clone: list federated repositories: %w", err)
	}
	var alone int64
	for _, cfg := range federated {
		own := make([]repo.Member, 0, 1)
		for _, m := range cfg.Members {
			if strings.HasPrefix(m.URL, repo.SelfMemberBase+"/") {
				own = append(own, m)
			}
		}
		if len(own) == len(cfg.Members) && cfg.GridTopologyID == "" {
			continue
		}
		cfg.Members, cfg.GridTopologyID = own, ""
		if err := s.Repos().Update(ctx, cfg); err != nil {
			return fmt.Errorf("clone: leave federated repository %s alone: %w", cfg.Key, err)
		}
		alone++
	}
	r.Count(instance.CloneChanged, "federated repositories left with only their own member", alone)
	return nil
}
