package app

import (
	"context"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
)

// The item route's answers under a BEFORE_DOWNLOAD worker (HOOK-01). The
// gate stands in for the workers module: it refuses every download from
// gated-local, so its rows sit beside the shared fixture's without changing
// them. Authentication and read rights are decided before the gate, and a
// missing item answers 404 without asking it. The registry's 403 DENIED is
// TestAccPullRefusedByAWorker's, and the real worker's
// TestAccWorkersBeforeDownloadOverStores's.

const stGatedRepo = "gated-local"

// refuseGatedRepo refuses every download from stGatedRepo.
type refuseGatedRepo struct{}

func (refuseGatedRepo) Wants(action, repoKey, _ string) bool {
	return action == artifactsapi.ActionBeforeDownload && repoKey == stGatedRepo
}

func (refuseGatedRepo) Before(context.Context, artifactsapi.GateRequest) (artifactsapi.GateDecision, error) {
	return artifactsapi.GateDecision{Outcome: artifactsapi.GateRefuse, Message: "refused", Worker: "status"}, nil
}

var workersGateStatusPart = statusPart{
	tune: func(c *RouterConfig) { c.Gate = refuseGatedRepo{} },
	rows: func() []statusCase {
		const (
			get  = "GET /artifactory/{repoKey}/{filePath}"
			head = "HEAD /artifactory/{repoKey}/{filePath}"
			file = "/artifactory/" + stGatedRepo + "/a/file.bin"
		)
		return []statusCase{
			{get, file, "admin", "", 403},
			{head, file, "admin", "", 403},
			{get, file, "admin-token", "", 403},
			{get, file, "", "", 401},
			{get, file, "user", "", 403},
			{get, "/artifactory/" + stGatedRepo + "/a/missing.bin", "admin", "", 404},
		}
	},
	seed: func(t *testing.T, db *inmem.Store, _ blob.Store) {
		if err := db.Repos().Create(t.Context(), *repo.Defaults(&repo.Config{
			Key: stGatedRepo, Class: repo.Local, PackageType: repo.Generic,
		})); err != nil {
			t.Fatal(err)
		}
		// No blob: the gate refuses before the content is opened.
		if _, err := db.Items().Put(t.Context(), model.Item{
			RepoKey: stGatedRepo, Name: "a/file.bin",
			Actual: kernel.Checksums{SHA256: strings.Repeat("0", 64)},
		}); err != nil {
			t.Fatal(err)
		}
	},
}
