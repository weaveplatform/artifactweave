package federation

import (
	"context"
	"log/slog"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
)

// EdgeReport logs, at an edge's start, what the edge keeps and blocks:
// each stored replication, which runs neither on its schedule nor on
// request, and each federated repository, which stays readable and
// neither sends nor applies changes (decision 0023: configuration that
// predates the role stays stored, is blocked at use and never stops the
// start). Off an edge it does nothing. It only reports, so a store it
// cannot read is a warning of its own, never a failed start. log nil is
// slog.Default().
func (m *Module) EdgeReport(ctx context.Context, log *slog.Logger) {
	if !m.deps.Distribution.EdgeRole {
		return
	}
	if log == nil {
		log = slog.Default()
	}
	replications, err := m.deps.Store.Replications().List(ctx)
	if err != nil {
		log.WarnContext(ctx, "edge: cannot list replications", "err", err)
	}
	for _, r := range replications {
		log.WarnContext(ctx, "edge: replication kept but not run", "repository", r.RepoKey, "url", r.URL)
	}
	if m.deps.Repositories == nil {
		return
	}
	federated, err := m.deps.Repositories.List(ctx, artifactsapi.RepoFilter{Class: repo.Federated})
	if err != nil {
		log.WarnContext(ctx, "edge: cannot list federated repositories", "err", err)
	}
	for _, c := range federated {
		log.WarnContext(ctx, "edge: federated repository kept read-only; it neither sends nor applies changes",
			"repository", c.Key)
	}
}
