package item

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/format"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/generic"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
)

func TestUnitArchiveReindexFencesRepositoryReplacement(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	original := storekit.Get[model.SourceIdentity](t)(w.db.RemoteCache().Source(ctx, w.loc.Key))
	body := storekit.Get[[]byte](t)(json.Marshal(archiveReindexRequest{
		Repository: original.Repository, PackageType: w.loc.PackageType,
	}))
	job := work.WorkItem{Kind: format.KindArchiveReindex, Key: w.loc.Key, Payload: body}

	published := false
	w.svc.Formats = func(repo.PackageType) format.Handler {
		return archiveReindexFormat{reindex: func(ctx context.Context, env format.Env, cfg repo.Config) error {
			// Simulate replacement after discovery, before the format takes
			// its publication transaction.
			storekit.Must(t, w.db.Repos().Delete(ctx, cfg.Key))
			storekit.Must(t, w.db.Repos().Create(ctx, cfg))
			return env.Store.Tx(ctx, func(context.Context) error {
				published = true
				return nil
			})
		}}
	}
	storekit.Must(t, w.svc.archiveReindexWork(ctx, job))
	if published {
		t.Fatal("archive reindex published into a replacement repository")
	}
}

type archiveReindexFormat struct {
	generic.Handler
	reindex func(context.Context, format.Env, repo.Config) error
}

func (h archiveReindexFormat) Reindex(ctx context.Context, env format.Env, cfg repo.Config) error {
	return h.reindex(ctx, env, cfg)
}
