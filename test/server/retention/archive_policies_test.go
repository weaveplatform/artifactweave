package retention_test

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	appsql "github.com/weaveplatform/artifactweave/internal/app/adapters/sql"
	artmodel "github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/platform/crypt"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/dialect"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
)

const (
	legacyArchivePolicies = "/artifactory/api/retention/archive/policies"
	smartArchivePolicies  = "/artifactory/api/archive/v2/packages/policies"
)

func legacyArchiveBody(key, selection string) string {
	return fmt.Sprintf(`{"key":%q,"enabled":true,"cronExp":"0 0 2 * * ?",%s}`, key, selection)
}

func smartArchiveBody(key, project string, enabled bool) string {
	return fmt.Sprintf(`{
		"key":%q,"projectKey":%q,"enabled":%t,"cronExp":"0 0 2 * * ?",
		"futurePolicyField":{"value":9007199254740993},
		"searchCriteria":{"packageTypes":["npm"],"repos":["**"],"includedPackages":["**"],"futureCriteriaField":42}
	}`, key, project, enabled)
}

func TestAccArchivePolicyRoutes(t *testing.T) {
	archivePolicyRoutes(newWorld(t, inmem.New()))
}

func TestAccArchivePolicySQLRoutes(t *testing.T) {
	keys, err := crypt.New(bytes.Repeat([]byte{7}, 32))
	if err != nil {
		t.Fatal(err)
	}
	sqltest.RunModule(t, appsql.Modules(), func(s *dialect.Store) *appsql.Store {
		return appsql.New(s.DB(), s.Dialect(), keys)
	}, func(t *testing.T, open func(*testing.T) *appsql.Store) {
		archivePolicyRoutes(newWorld(t, open(t)))
	}, sqltest.WithPostgres(), sqltest.WithKeyring(keys))
}

func archivePolicyRoutes(w policyWorld) {
	t := w.t
	t.Helper()
	const ownKey = "shared-policy"
	legacy := legacyArchivePolicies + "/" + ownKey
	smart := smartArchivePolicies + "/" + ownKey
	legacyBody := legacyArchiveBody(ownKey, `"searchCriteriaForm":{"futureFormField":{"x":true}},"legacyExtension":99`)
	smartBody := smartArchiveBody(ownKey, "alpha", false)
	t.Run("family identity and selection", func(t *testing.T) {
		x := w
		x.t = t
		x.request("POST", legacy, "admin", legacyBody, 201)
		x.request("POST", legacy, "admin", legacyBody, 409)
		x.request("GET", smart, "admin", "", 404)
		x.request("PUT", smart, "admin", smartBody, 404)
		x.request("DELETE", smart, "admin", "", 404)
		for _, tc := range []struct {
			name, selection string
			status          int
		}{
			{"aql", `"aqlQuery":"items.find({})"`, 201},
			{"packages", `"packageRetention":true,"packageSearchCriteriaForm":{"packageType":"npm"}`, 201},
			{"wrong mode", `"packageRetention":true,"aqlQuery":"items.find({})"`, 400},
			{"ambiguous", `"aqlQuery":"items.find({})","searchCriteriaForm":{}`, 400},
		} {
			t.Run(tc.name, func(t *testing.T) {
				key := strings.ReplaceAll(tc.name, " ", "-")
				x := x
				x.t = t
				x.request("POST", legacyArchivePolicies+"/"+key, "admin", legacyArchiveBody(key, tc.selection), tc.status)
			})
		}
		x.request("POST", smart, "cleanup-owner", smartArchiveBody(ownKey, "alpha", true), 400)
		x.request("POST", smart, "cleanup-owner", smartBody, 201)
		x.request("POST", smart, "admin", smartArchiveBody(ownKey, "beta", false), 409)
		x.request("POST", smart+"/enablement", "cleanup-owner", "{}", 400)
		x.request("POST", smart+"/enablement", "cleanup-owner", `{"enabled":true}`, 200)
		updated := x.request("PUT", smart, "cleanup-owner", smartBody, 200).Body.String()
		// No age, keep-count or included property: 7.x stores two-year ages
		// (#1770); before, the policy archived every unprotected version.
		requireArchiveBody(t, updated, `"enabled":true`, `"futureCriteriaField":42`, `"value":9007199254740993`,
			`"createdBeforeInDays":730`, `"lastDownloadedBeforeInDays":730`, `"keepLastNVersions":0`)
		x.request("POST", smartArchivePolicies+"/foreign-policy", "admin", smartArchiveBody("foreign-policy", "beta", false), 201)
		x.request("POST", smartArchivePolicies+"/global-policy", "admin", smartArchiveBody("global-policy", "", false), 201)
		x.request("GET", legacyArchivePolicies+"/foreign-policy", "admin", "", 404)
		x.request("PUT", legacyArchivePolicies+"/foreign-policy", "admin", legacyArchiveBody("foreign-policy", `"searchCriteriaForm":{}`), 404)
		x.request("DELETE", legacyArchivePolicies+"/foreign-policy", "admin", "", 404)
		x.request("DELETE", smart, "cleanup-owner", "", 200)
		x.request("DELETE", smartArchivePolicies+"/global-policy", "admin", "", 200)
		x.request("DELETE", smartArchivePolicies+"/foreign-policy", "admin", "", 200)
		x.request("DELETE", legacy, "admin", "", 200)
	})
	t.Run("authorized collections", func(t *testing.T) {
		x := w
		x.t = t
		x.request("POST", legacy, "admin", legacyBody, 201)
		x.request("POST", smart, "cleanup-owner", smartBody, 201)
		x.request("POST", smartArchivePolicies+"/foreign-policy", "admin", smartArchiveBody("foreign-policy", "beta", false), 201)
		x.request("POST", smartArchivePolicies+"/global-policy", "admin", smartArchiveBody("global-policy", "", false), 201)
		x.request("GET", smartArchivePolicies, "cleanup-owner", "", 403)
		x.request("GET", smartArchivePolicies+"?projectKey=beta", "cleanup-owner", "", 403)
		x.request("GET", smartArchivePolicies+"/foreign-policy", "cleanup-owner", "", 403)
		x.request("DELETE", smartArchivePolicies+"/foreign-policy", "cleanup-owner", "", 403)
		x.request("GET", smart, "", "", 401)
		x.request("GET", smart, "cleanup-user", "", 403)
		for _, route := range []string{smartArchivePolicies + "?projectKey=alpha", smartArchivePolicies + "/view?itemTypes=package&policyKey=policy"} {
			body := x.request("GET", route, "cleanup-owner", "", 200).Body.String()
			requireArchiveBody(t, body, ownKey)
			if strings.Contains(body, "foreign-policy") || strings.Contains(body, "global-policy") {
				t.Fatalf("collection widened project scope: %s", body)
			}
		}
		body := x.request("GET", legacyArchivePolicies, "cleanup-owner", "", 403).Body.String()
		requireArchiveBody(t, body, `"error":`, `"message":`, `"status":403`)
		body = x.request("GET", legacyArchivePolicies, "admin", "", 200).Body.String()
		requireArchiveBody(t, body, `"futureFormField":{"x":true}`, `"legacyExtension":99`, `"nextExecutionTime":`)
		x.request("PUT", legacy, "admin", legacyBody, 200)
		x.request("DELETE", smart, "cleanup-owner", "", 200)
		x.request("DELETE", legacy, "admin", "", 200)
	})
	t.Run("run state and retained archive records", func(t *testing.T) {
		x := w
		x.t = t
		x.request("POST", legacy, "admin", legacyBody, 201)
		x.request("POST", smart, "cleanup-owner", smartBody, 201)
		x.request("POST", smart+"/enablement", "cleanup-owner", `{"enabled":true}`, 200)
		ctx := t.Context()
		a := x.store.Archive()
		p, err := a.Policy(ctx, model.ArchiveSmartV2, ownKey)
		if err != nil {
			t.Fatal(err)
		}
		run, err := a.CreateExecution(ctx, model.ArchiveExecution{
			PolicyKey: p.Key, PolicyFamily: p.Family, ProjectKey: p.ProjectKey, PolicyGeneration: p.Generation,
			Kind: model.ExecutionArchive, State: model.ExecutionInProgress, Started: time.Unix(123, 0).UTC(), DryRun: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		item, err := x.store.ArchivedItems().AddItem(ctx, artmodel.ArchivedItem{
			PolicyKey: p.Key, ExecutionID: run.ID, Namespace: "cold",
			Item: artmodel.Item{RepoKey: "alpha-npm", Path: ".", Name: "archived.tgz"},
		})
		if err != nil {
			t.Fatal(err)
		}
		view := x.request("GET", smartArchivePolicies+"/view?policyKey="+ownKey, "cleanup-owner", "", 200).Body.String()
		requireArchiveBody(t, view, `"dryRun":true`, `"lastRunTime":123000`, `"status":"IN_PROGRESS"`, `"nextRunTime":`)
		legacyStatus := x.request("GET", legacy, "admin", "", 200).Body.String()
		if strings.Contains(legacyStatus, "lastRunStatus") {
			t.Fatalf("legacy response contained smart history: %s", legacyStatus)
		}
		v1, err := a.Policy(ctx, model.ArchiveRetentionV1, ownKey)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := a.CreateExecution(ctx, model.ArchiveExecution{
			PolicyKey: v1.Key, PolicyFamily: v1.Family, PolicyGeneration: v1.Generation,
			Kind: model.ExecutionArchive, State: model.ExecutionComplete,
			Started: time.Unix(100, 0).UTC(), Finished: time.Unix(101, 0).UTC(),
			Total: 2, Completed: 2, TotalBytes: 20, SuccessBytes: 20,
		}); err != nil {
			t.Fatal(err)
		}
		legacyStatus = x.request("GET", legacy, "admin", "", 200).Body.String()
		requireArchiveBody(t, legacyStatus, `"lastRunStatus":`, `"startTime":100000`, `"progressPercentage":100`, `"successByteSize":20`)
		x.request("PUT", smart, "cleanup-owner", smartBody, 400)
		x.request("DELETE", smart, "cleanup-owner", "", 400)
		run.State = model.ExecutionComplete
		if err := a.UpdateExecution(ctx, run); err != nil {
			t.Fatal(err)
		}
		x.request("DELETE", smart, "cleanup-owner", "", 200)
		if _, err := a.Execution(ctx, run.ID); err != nil {
			t.Fatalf("deletion removed history: %v", err)
		}
		if _, err := x.store.ArchivedItems().Item(ctx, item.ID); err != nil {
			t.Fatalf("deletion removed archive metadata: %v", err)
		}
		x.request("POST", smart, "cleanup-owner", smartBody, 201)
		view = x.request("GET", smartArchivePolicies+"/view?policyKey="+ownKey, "cleanup-owner", "", 200).Body.String()
		if strings.Contains(view, "lastRunData") {
			t.Fatalf("recreated policy inherited old run: %s", view)
		}
		x.request("DELETE", legacy, "admin", "", 200)
		x.request("GET", smart, "cleanup-owner", "", 200)
	})
}

func requireArchiveBody(t *testing.T, body string, fragments ...string) {
	t.Helper()
	for _, fragment := range fragments {
		if !strings.Contains(body, fragment) {
			t.Fatalf("response missing %q: %s", fragment, body)
		}
	}
}
