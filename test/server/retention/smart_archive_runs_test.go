package retention_test

import (
	"encoding/json"
	"net/http"
	"strconv"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	artgen "github.com/weaveplatform/artifactweave/internal/platform/gen/artifactory"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
	"github.com/weaveplatform/artifactweave/internal/retention/core/port"
	"github.com/weaveplatform/artifactweave/test/server/support"
)

const smartArchiveRunRoutes = smartArchivePolicies + "/runs"

func TestAccSmartArchiveControlRoutes(t *testing.T) {
	t.Run("global_controls_keep_project_scope", func(t *testing.T) {
		w := newWorld(t, inmem.New())
		w.smartControlScopes()
	})
	t.Run("keyed_replay_is_bound_to_original_policy_and_dry_run", func(t *testing.T) {
		w := newWorld(t, inmem.New())
		w.smartReplayPolicyLifetime()
	})
}

func (w policyWorld) enableSmartPolicy(key, project, user string) string {
	w.t.Helper()
	path := smartArchivePolicies + "/" + key
	w.request(http.MethodPost, path, user, smartArchiveBody(key, project, false), http.StatusCreated)
	w.request(http.MethodPost, path+"/enablement", user, `{"enabled":true}`, http.StatusOK)
	return path
}

func (w policyWorld) smartControlScopes() {
	t := w.t
	t.Helper()
	ctx := t.Context()
	const globalKey, localKey = "global-bulk", "project-bulk"
	global := w.enableSmartPolicy(globalKey, "", "admin")
	project := w.enableSmartPolicy(localKey, "alpha", "cleanup-owner")
	runs, ok := w.store.(port.ArchiveRunPersistence)
	if !ok {
		t.Fatal("fixture does not persist archive runs")
	}
	owner := storekit.Get[model.ArchiveScheduleOwner](t)(runs.ArchiveRuns().ScheduleOwner(ctx, model.ArchiveSmartV2, localKey))
	for _, bad := range []string{"dryRun=%ZZ", "dryRun=true&dryRun=false"} {
		w.request(http.MethodPut, global+"/run?"+bad, "admin", "", http.StatusBadRequest)
	}
	globalID := smartTriggerID(t, w.request(http.MethodPut, global+"/run?dryRun=true", "admin", "", http.StatusOK).Body.Bytes())
	projectID := smartTriggerID(t, w.request(http.MethodPut, project+"/run?dryRun=true", "cleanup-owner", "", http.StatusOK).Body.Bytes())
	w.request(http.MethodPut, project+"/run?dryRun=true", "cleanup-owner", "", http.StatusBadRequest)
	disable := smartArchivePolicies + "/forceDisableAll"
	stopAll := smartArchiveRunRoutes + "/forceStopAll"
	w.request(http.MethodPut, disable, "cleanup-owner", "", http.StatusForbidden)
	w.request(http.MethodPut, stopAll, "cleanup-owner", "", http.StatusForbidden)
	w.request(http.MethodPut, disable, "admin", "", http.StatusOK)
	w.request(http.MethodPut, global+"/run?dryRun=true", "admin", "", http.StatusBadRequest)
	storekit.Same(t, "project schedule after global disable", owner,
		storekit.Get[model.ArchiveScheduleOwner](t)(runs.ArchiveRuns().ScheduleOwner(ctx, model.ArchiveSmartV2, localKey)))
	_, err := runs.ArchiveRuns().ScheduleOwner(ctx, model.ArchiveSmartV2, globalKey)
	storekit.WantErr(t, err, kernel.ErrNotFound)
	if got := storekit.Get[model.ArchiveRunState](t)(runs.ArchiveRuns().Run(ctx, globalID)); got.Stop {
		t.Fatal("disablement stopped admitted work")
	}

	w.request(http.MethodPut, stopAll, "admin", "", http.StatusAccepted)
	if got := storekit.Get[model.ArchiveRunState](t)(runs.ArchiveRuns().Run(ctx, globalID)); !got.Stop {
		t.Fatal("bulk stop did not persist global stop intent")
	}
	if got := storekit.Get[model.ArchiveRunState](t)(runs.ArchiveRuns().Run(ctx, projectID)); got.Stop {
		t.Fatal("bulk stop persisted a stop for a project run")
	}
	single := smartArchiveRunRoutes + "/" + strconv.FormatInt(projectID, 10)
	w.request(http.MethodPut, single, "cleanup-owner", `{"action":"pause"}`, http.StatusBadRequest)
	w.request(http.MethodPut, single, "cleanup-owner", `{"action":"stop"}`, http.StatusAccepted)
	if got := storekit.Get[model.ArchiveRunState](t)(runs.ArchiveRuns().Run(ctx, projectID)); !got.Stop {
		t.Fatal("single stop did not persist project stop intent")
	}
}

func (w policyWorld) smartReplayPolicyLifetime() {
	t := w.t
	t.Helper()
	key := "replay-lifetime"
	policy := w.enableSmartPolicy(key, "", "admin")
	headers := support.Basic("admin", "pw")
	headers["Idempotency-Key"] = `"original"`
	keyed := func(query string, want int) []byte {
		t.Helper()
		rec := support.Do(t, w.h, http.MethodPut, policy+"/run"+query, headers, "")
		if rec.Code != want {
			t.Fatalf("trigger%s returned %d, want %d: %s", query, rec.Code, want, rec.Body)
		}
		return rec.Body.Bytes()
	}
	id := smartTriggerID(t, keyed("", http.StatusOK))
	keyed("?dryRun=true", http.StatusUnprocessableEntity)
	keyed("?dryRun=%ZZ", http.StatusBadRequest)
	w.request(http.MethodPut, smartArchivePolicies+"/forceDisableAll", "admin", "", http.StatusOK)
	storekit.Same(t, "replayed trigger ID", id, smartTriggerID(t, keyed("?dryRun=false", http.StatusOK)))
	w.request(http.MethodDelete, policy, "admin", "", http.StatusOK)
	keyed("", http.StatusNotFound)
	w.enableSmartPolicy(key, "", "admin")
	keyed("", http.StatusNotFound)
	rows, _, err := w.store.Archive().Executions(t.Context(), port.ExecutionFilter{
		PolicyFamily: model.ArchiveSmartV2, PolicyKey: key, Kind: model.ExecutionArchive,
	}, kernel.Page{})
	storekit.Must(t, err)
	if len(rows) != 1 || rows[0].ID != id || rows[0].State != model.ExecutionFailed {
		t.Fatalf("unexpected executions after keyed replays: %+v", rows)
	}
}

func smartTriggerID(t *testing.T, data []byte) int64 {
	t.Helper()
	var run artgen.ArchiveRunTriggered
	storekit.Must(t, json.Unmarshal(data, &run))
	if run.TriggerId == nil || *run.TriggerId <= 0 {
		t.Fatalf("invalid smart archive trigger ID: %s", data)
	}
	return int64(*run.TriggerId)
}
