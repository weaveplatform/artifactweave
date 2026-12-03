package releaseshttp

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	distributiongen "github.com/weaveplatform/artifactweave/internal/platform/gen/distribution"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/releases/core/distribution"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	bundlesigning "github.com/weaveplatform/artifactweave/internal/releases/core/signing"
)

// maintenanceCalls calls each maintenance operation and dynamic
// distribution with a well-formed request.
func maintenanceCalls(s DistributionAPI) map[string]func(context.Context) (any, error) {
	return map[string]func(context.Context) (any, error){
		"dynamic": func(ctx context.Context) (any, error) {
			return s.DistributeDynamicReleaseBundleV1(ctx, distributiongen.DistributeDynamicReleaseBundleV1RequestObject{
				Body: &distributiongen.DynamicDistributionRequest{
					DistributionRules: []distributiongen.DistributionRule{{SiteName: httpkit.PtrTo("*")}},
				},
			})
		},
		"lastDays": func(ctx context.Context) (any, error) {
			return s.DistributeByLastDays(ctx, distributiongen.DistributeByLastDaysRequestObject{
				Body: &distributiongen.DistributeByLastDaysRequest{Date: "2026-12-01", LastNumberOfDays: 1, EdgeName: "lisbon"},
			})
		},
		"token": func(ctx context.Context) (any, error) {
			return s.GenerateMaintenanceExecutionToken(ctx,
				distributiongen.GenerateMaintenanceExecutionTokenRequestObject{ActionType: "STOP_ALL"})
		},
		"execute": func(ctx context.Context) (any, error) {
			return s.ExecuteMaintenanceAction(ctx, distributiongen.ExecuteMaintenanceActionRequestObject{
				ActionType: "STOP_ALL", Body: httpkit.PtrTo("x"),
			})
		},
		"stuck": func(ctx context.Context) (any, error) {
			return s.GetStuckDistributions(ctx, distributiongen.GetStuckDistributionsRequestObject{})
		},
	}
}

// TestUnitMaintenanceOperationsRefused: without the distributor each
// operation answers 501; anonymous is refused with 401 and a user who is
// not an administrator with 403; without creation a dynamic distribution
// answers 501, as signing does.
func TestUnitMaintenanceOperationsRefused(t *testing.T) {
	for name, call := range maintenanceCalls(DistributionAPI{}) {
		_, err := call(as(t.Context(), admin))
		t.Run(name, func(t *testing.T) { wantStatus(t, err, http.StatusNotImplemented) })
	}
	s, _, _ := distAPI(t)
	for name, call := range maintenanceCalls(s) {
		t.Run(name, func(t *testing.T) {
			_, err := call(as(t.Context(), anonymous))
			wantStatus(t, err, http.StatusUnauthorized)
			if name == "dynamic" {
				return
			}
			_, err = call(as(t.Context(), user))
			wantStatus(t, err, http.StatusForbidden)
		})
	}
	_, err := maintenanceCalls(s)["dynamic"](as(t.Context(), admin))
	wantStatus(t, err, http.StatusNotImplemented)
	s.Distributor.CreateSigned = func(context.Context, string, string, string, model.BundleSpec, string) error { return nil }
	_, err = maintenanceCalls(s)["dynamic"](as(t.Context(), user))
	wantStatus(t, err, http.StatusForbidden)
}

// TestUnitDynamicDistributionAnswer: 202 with the tracker id, the edges and
// the generated name and version; the untyped queries reach the creation
// in the create body's shape; queries the creation refuses answer 400.
func TestUnitDynamicDistributionAnswer(t *testing.T) {
	s, st, d := distAPI(t)
	var spec model.BundleSpec
	d.CreateSigned = func(ctx context.Context, name, version, _ string, got model.BundleSpec, _ string) error {
		if len(got.Queries) == 0 {
			return &distribution.Refusal{Kind: kernel.ErrInvalid, Msg: "spec.queries must hold at least one query"}
		}
		spec = got
		b, err := st.Bundles().Get(ctx, "app", "1")
		if err != nil {
			return err
		}
		arts, err := st.Bundles().Artifacts(ctx, "app", "1")
		if err != nil {
			return err
		}
		b.Name, b.Version = name, version
		b.ManifestSHA256 = bundlesigning.Digest(bundlesigning.Canonical(b, arts))
		return st.Bundles().Create(ctx, b, arts)
	}
	var raw distributiongen.DynamicDistributionRequest
	if err := json.Unmarshal([]byte(`{"distribution_rules":[{"site_name":"lisbon"}],"spec":{"project_key":"p",`+
		`"queries":[{"aql":"items.find()","query_name":"q1","mappings":[{"input":"(.*)","output":"dist/$1"}],`+
		`"added_props":[{"key":"k","values":["v"]}]}]}}`), &raw); err != nil {
		t.Fatal(err)
	}
	resp, err := s.DistributeDynamicReleaseBundleV1(as(t.Context(), admin),
		distributiongen.DistributeDynamicReleaseBundleV1RequestObject{Body: &raw})
	if err != nil {
		t.Fatal(err)
	}
	rec := body(t, resp.VisitDistributeDynamicReleaseBundleV1Response)
	var got struct {
		ID      int64  `json:"id"`
		Name    string `json:"name"`
		Version string `json:"version"`
		Sites   []struct {
			Name string `json:"name"`
		} `json:"sites"`
	}
	if rec.Code != http.StatusAccepted || json.Unmarshal(rec.Body.Bytes(), &got) != nil || got.ID <= 0 ||
		got.Name != distribution.DynamicName(got.ID) || got.Version != "1" || len(got.Sites) != 1 || got.Sites[0].Name != "lisbon" {
		t.Fatalf("answer %d %s", rec.Code, rec.Body)
	}
	q := spec.Queries[0]
	if q.AQL != "items.find()" || q.Name != "q1" || len(q.Mappings) != 1 || q.Mappings[0].Output != "dist/$1" ||
		len(q.AddedProps) != 1 || q.AddedProps[0].Values[0] != "v" {
		t.Fatalf("spec %+v", spec)
	}

	_, err = s.DistributeDynamicReleaseBundleV1(as(t.Context(), admin), distributiongen.DistributeDynamicReleaseBundleV1RequestObject{
		Body: &distributiongen.DynamicDistributionRequest{DistributionRules: []distributiongen.DistributionRule{{}}},
	})
	wantStatus(t, err, http.StatusBadRequest)
	_, err = dynamicSpec([]any{map[string]any{"aql": 3}})
	wantStatus(t, err, http.StatusBadRequest)
}

// TestUnitMaintenanceAnswers: the token answer carries the token, which
// execute takes as its plain-text body once: a dry run by default, 202
// with the action's report; a second use answers 400. The stuck list and
// the redistribution answer in the spec's shapes.
func TestUnitMaintenanceAnswers(t *testing.T) {
	s, _, d := distAPI(t)
	ctx := as(t.Context(), admin)
	// A job queued two hours ago with nothing acknowledged is stuck.
	d.Now = func() time.Time { return time.Now().Add(-2 * time.Hour) }
	if _, err := d.Distribute(ctx, admin, "app", "1", distribution.Request{
		Rules: []model.DistributionRule{{SiteName: "lisbon"}},
	}); err != nil {
		t.Fatal(err)
	}
	d.Now = nil

	resp, err := s.GetStuckDistributions(ctx, distributiongen.GetStuckDistributionsRequestObject{})
	if err != nil {
		t.Fatal(err)
	}
	rec := body(t, resp.VisitGetStuckDistributionsResponse)
	if !strings.Contains(rec.Body.String(), `"releaseBundlesSchema":"RBV1"`) || !strings.Contains(rec.Body.String(), `"status":"QUEUED"`) ||
		!strings.Contains(rec.Body.String(), `"bundleName":"app"`) {
		t.Fatalf("stuck %s", rec.Body)
	}

	token := func(action string) string {
		t.Helper()
		resp, err := s.GenerateMaintenanceExecutionToken(ctx,
			distributiongen.GenerateMaintenanceExecutionTokenRequestObject{
				ActionType: distributiongen.GenerateMaintenanceExecutionTokenParamsActionType(action),
			})
		if err != nil {
			t.Fatal(err)
		}
		var got struct{ Token string }
		rec := body(t, resp.VisitGenerateMaintenanceExecutionTokenResponse)
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &got) != nil || len(got.Token) < 40 {
			t.Fatalf("token %d %s", rec.Code, rec.Body)
		}
		return got.Token
	}
	execute := func(action, tok string, dry *bool) (string, error) {
		t.Helper()
		resp, err := s.ExecuteMaintenanceAction(ctx, distributiongen.ExecuteMaintenanceActionRequestObject{
			ActionType: distributiongen.ExecuteMaintenanceActionParamsActionType(action),
			Params:     distributiongen.ExecuteMaintenanceActionParams{DryRun: dry}, Body: &tok,
		})
		if err != nil {
			return "", err
		}
		rec := body(t, resp.VisitExecuteMaintenanceActionResponse)
		if rec.Code != http.StatusAccepted {
			t.Fatalf("execute %d %s", rec.Code, rec.Body)
		}
		return rec.Body.String(), nil
	}

	unlock := token("UNLOCK_STUCK")
	got, err := execute("UNLOCK_STUCK", unlock, nil)
	if err != nil || !strings.Contains(got, `"unlocked":false`) || !strings.Contains(got, `"distributionFriendlyId":1`) {
		t.Fatalf("dry unlock %s, %v", got, err)
	}
	_, err = execute("UNLOCK_STUCK", unlock, nil)
	wantStatus(t, err, http.StatusBadRequest)

	stop := token("STOP_ALL")
	_, err = execute("UNLOCK_STUCK", stop, nil)
	wantStatus(t, err, http.StatusBadRequest)
	got, err = execute("STOP_ALL", stop, httpkit.PtrTo(false))
	if err != nil || got != `{"tasksQueueFlushed":true,"trackersDbInfo":{"affectedEdgeTrackerArtifacts":1,"affectedEdgeTrackers":1,"affectedTrackers":1}}`+"\n" {
		t.Fatalf("stop all %q, %v", got, err)
	}
	_, err = execute("RESTART", stop, nil)
	wantStatus(t, err, http.StatusBadRequest)
	_, err = s.GenerateMaintenanceExecutionToken(ctx,
		distributiongen.GenerateMaintenanceExecutionTokenRequestObject{ActionType: "RESTART"})
	wantStatus(t, err, http.StatusBadRequest)

	// The stopped distribution completed nowhere, so there is nothing to
	// redistribute; an unknown edge is refused.
	resp2, err := s.DistributeByLastDays(ctx, distributiongen.DistributeByLastDaysRequestObject{
		Body: &distributiongen.DistributeByLastDaysRequest{
			Date: time.Now().UTC().Format(time.DateOnly), LastNumberOfDays: 7, EdgeName: "lisbon",
			Priority: httpkit.PtrTo(distributiongen.DistributionPriorityLevel("low")),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if rec := body(t, resp2.VisitDistributeByLastDaysResponse); rec.Body.String() != `{"totalTriggered":0,"triggered":[]}`+"\n" {
		t.Fatalf("redistribution %s", rec.Body)
	}
	_, err = s.DistributeByLastDays(ctx, distributiongen.DistributeByLastDaysRequestObject{
		Body: &distributiongen.DistributeByLastDaysRequest{Date: "2026-12-01", LastNumberOfDays: 1, EdgeName: "paris"},
	})
	wantStatus(t, err, http.StatusBadRequest)
}
