package releaseshttp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	fedapi "github.com/weaveplatform/artifactweave/internal/federation/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	distributiongen "github.com/weaveplatform/artifactweave/internal/platform/gen/distribution"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/platform/tx/memtx"
	relinmem "github.com/weaveplatform/artifactweave/internal/releases/adapters/inmem"
	releasesapi "github.com/weaveplatform/artifactweave/internal/releases/api"
	"github.com/weaveplatform/artifactweave/internal/releases/core/distribution"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/port"
	bundlesigning "github.com/weaveplatform/artifactweave/internal/releases/core/signing"
)

// oneEdge is a single edge, Lisbon.
type oneEdge struct{}

var lisbonEdge = fedapi.DistributionPeer{
	InstanceID: "jfrt@lisbon", SiteName: "lisbon", CityName: "Lisbon", CountryCode: "PT", EdgeRole: true,
}

func (oneEdge) Edges(context.Context) ([]fedapi.DistributionPeer, error) {
	return []fedapi.DistributionPeer{lisbonEdge}, nil
}

func (oneEdge) Edge(context.Context, string) (fedapi.DistributionPeer, error) { return lisbonEdge, nil }

func (oneEdge) Self(context.Context) (fedapi.DistributionPeer, error) {
	return fedapi.DistributionPeer{InstanceID: instanceID, SiteName: "source"}, nil
}

// nullTransport accepts every call; Progress reports nothing sent.
type nullTransport struct{}

func (nullTransport) Open(_ context.Context, tracker int64, edge string, _ int) (string, error) {
	return fmt.Sprintf("distribution:%d:%s", tracker, edge), nil
}
func (nullTransport) Append(context.Context, string, releasesapi.Entry) error { return nil }
func (nullTransport) Wake(context.Context, string) error                      { return nil }
func (nullTransport) Cancel(context.Context, string) error                    { return nil }
func (nullTransport) Progress(context.Context, string) (int64, int64, error)  { return 0, 0, nil }
func (nullTransport) Close(context.Context, string) error                     { return nil }
func (nullTransport) Diverged(context.Context, string) (bool, error)          { return false, nil }
func (nullTransport) Abandon(context.Context, string) error                   { return nil }

// distAPI is the API over a store holding the signed version app/1 and the
// open version app/open.
func distAPI(t *testing.T) (DistributionAPI, port.Store, *distribution.Distributor) {
	t.Helper()
	st := relinmem.New(memtx.New())
	arts := []model.BundleArtifact{{
		SourcePath: "libs/a.bin", TargetPath: "dist/a.bin", Size: 3,
		Checksums: kernel.Checksums{SHA256: strings.Repeat("c", 64)},
	}}
	signed := model.ReleaseBundle{Name: "app", Version: "1", State: model.BundleSigned, Origin: model.BundleSource, CreatedBy: "creator"}
	signed.ManifestSHA256 = bundlesigning.Digest(bundlesigning.Canonical(signed, arts))
	for _, b := range []model.ReleaseBundle{
		signed, {Name: "app", Version: "open", State: model.BundleOpen, Origin: model.BundleSource},
	} {
		if err := st.Bundles().Create(t.Context(), b, arts); err != nil {
			t.Fatal(err)
		}
	}
	d := &distribution.Distributor{Store: st, Peers: oneEdge{}, Transport: nullTransport{}, InstanceID: instanceID}
	return DistributionAPI{Distributor: d}, st, d
}

// clientStatus is jfrog-client-go's DistributionStatusResponse at the
// commit jf 2.131.0 pins (utils/distribution/distribute.go), which jf ds
// rbd --sync decodes the tracker read into, wrapped in an array.
type clientStatus struct {
	ID                json.Number `json:"distribution_id"`
	FriendlyID        json.Number `json:"distribution_friendly_id,omitempty"`
	Type              string      `json:"type,omitempty"`
	Name              string      `json:"release_bundle_name,omitempty"`
	Version           string      `json:"release_bundle_version,omitempty"`
	Status            string      `json:"status,omitempty"`
	DistributionRules []struct {
		SiteName     string   `json:"site_name,omitempty"`
		CityName     string   `json:"city_name,omitempty"`
		CountryCodes []string `json:"country_codes,omitempty"`
		Priority     string   `json:"priority,omitempty"`
	} `json:"distribution_rules,omitempty"`
	Sites []struct {
		Status            string `json:"status,omitempty"`
		Error             string `json:"general_error,omitempty"`
		TargetArtifactory struct {
			ServiceID string `json:"service_id"`
			Name      string `json:"name"`
			Type      string `json:"type"`
		} `json:"target_artifactory,omitempty"`
		TotalFiles       json.Number `json:"total_files,omitempty"`
		TotalBytes       json.Number `json:"total_bytes,omitempty"`
		DistributedBytes json.Number `json:"distributed_bytes,omitempty"`
		DistributedFiles json.Number `json:"distributed_files,omitempty"`
		FileErrors       []string    `json:"file_errors,omitempty"`
		FilesInProgress  []string    `json:"files_in_progress,omitempty"`
	} `json:"sites,omitempty"`
}

// trackerRead reads tracker id of app/1 as jfrog-client-go does: the body
// wrapped in an array and decoded into its struct, and as a document.
func trackerRead(t *testing.T, s DistributionAPI, p kernel.Principal, id int64) (clientStatus, map[string]any, string) {
	t.Helper()
	resp, err := s.GetDistributionStatusDetailsByReleaseBundleV1TrackerId(as(t.Context(), p),
		distributiongen.GetDistributionStatusDetailsByReleaseBundleV1TrackerIdRequestObject{
			ReleaseBundleName: "app", ReleaseBundleVersion: "1", DistributionTracker: id,
		})
	if err != nil {
		t.Fatal(err)
	}
	raw := body(t, resp.VisitGetDistributionStatusDetailsByReleaseBundleV1TrackerIdResponse).Body.String()
	var parsed []clientStatus
	if err := json.Unmarshal([]byte("["+raw+"]"), &parsed); err != nil || len(parsed) != 1 {
		t.Fatalf("jfrog-client-go's shape: %v in %s", err, raw)
	}
	var doc map[string]any
	if err := json.Unmarshal([]byte(raw), &doc); err != nil {
		t.Fatal(err)
	}
	return parsed[0], doc, raw
}

// TestUnitDistributionOperationsWithoutService: without the distributor
// each operation answers 501, and anonymous is refused with 401.
func TestUnitDistributionOperationsWithoutService(t *testing.T) {
	var s DistributionAPI
	for _, call := range distributionCalls(s) {
		_, err := call(as(t.Context(), admin))
		wantStatus(t, err, http.StatusNotImplemented)
	}
	s, _, _ = distAPI(t)
	for _, call := range distributionCalls(s) {
		_, err := call(as(t.Context(), anonymous))
		wantStatus(t, err, http.StatusUnauthorized)
	}
}

// distributionCalls calls each of the eight operations on app/1.
func distributionCalls(s DistributionAPI) map[string]func(context.Context) (any, error) {
	return map[string]func(context.Context) (any, error){
		"delete": func(ctx context.Context) (any, error) {
			return s.DeleteReleaseBundleV1VersionFromDistributionEdges(ctx,
				distributiongen.DeleteReleaseBundleV1VersionFromDistributionEdgesRequestObject{
					ReleaseBundleName: "app", ReleaseBundleVersion: "1", Body: &distributiongen.DeleteReleaseBundleRequest{},
				})
		},
		"distribute": func(ctx context.Context) (any, error) {
			return s.DistributeReleaseBundleV1Version(ctx, distributiongen.DistributeReleaseBundleV1VersionRequestObject{
				ReleaseBundleName: "app", ReleaseBundleVersion: "1", Body: &distributiongen.DistributionRequest{},
			})
		},
		"abort": func(ctx context.Context) (any, error) {
			return s.AbortReleaseBundleV1Distribution(ctx, distributiongen.AbortReleaseBundleV1DistributionRequestObject{
				ReleaseBundleName: "app", ReleaseBundleVersion: "1",
			})
		},
		"edge_nodes": func(ctx context.Context) (any, error) {
			return s.GetDistributionEdgeNodes(ctx, distributiongen.GetDistributionEdgeNodesRequestObject{})
		},
		"all": func(ctx context.Context) (any, error) {
			return s.GetDistributionStatusDetails(ctx, distributiongen.GetDistributionStatusDetailsRequestObject{})
		},
		"name": func(ctx context.Context) (any, error) {
			return s.GetDistributionStatusDetailsByReleaseBundleV1Name(ctx,
				distributiongen.GetDistributionStatusDetailsByReleaseBundleV1NameRequestObject{ReleaseBundleName: "app"})
		},
		"version": func(ctx context.Context) (any, error) {
			return s.GetDistributionStatusDetailsByReleaseBundleV1Version(ctx,
				distributiongen.GetDistributionStatusDetailsByReleaseBundleV1VersionRequestObject{
					ReleaseBundleName: "app", ReleaseBundleVersion: "1",
				})
		},
		"tracker": func(ctx context.Context) (any, error) {
			return s.GetDistributionStatusDetailsByReleaseBundleV1TrackerId(ctx,
				distributiongen.GetDistributionStatusDetailsByReleaseBundleV1TrackerIdRequestObject{
					ReleaseBundleName: "app", ReleaseBundleVersion: "1", DistributionTracker: 1,
				})
		},
	}
}

// TestUnitDistributionFlow: a dry run answers 200 with the selection, a
// distribution 202 with the tracker id; the tracker read parses in
// jfrog-client-go's shape and holds edge_nodes; the edge's status
// completes it; abort answers 202, then 204, and an aborted job reads
// Failed with "Distribution aborted", never Aborted.
func TestUnitDistributionFlow(t *testing.T) {
	s, _, d := distAPI(t)
	ctx := as(t.Context(), admin)
	high := distributiongen.DistributionPriorityLevel("high")
	req := func(dry bool) distributiongen.DistributeReleaseBundleV1VersionRequestObject {
		return distributiongen.DistributeReleaseBundleV1VersionRequestObject{
			ReleaseBundleName: "app", ReleaseBundleVersion: "1", Body: &distributiongen.DistributionRequest{
				DryRun: httpkit.PtrTo(dry), Priority: httpkit.PtrTo(distributiongen.DistributionPriorityLevel("low")),
				DistributionRules: &[]distributiongen.DistributionRule{{SiteName: httpkit.PtrTo("*"), Priority: &high}},
			},
		}
	}
	resp, err := s.DistributeReleaseBundleV1Version(ctx, req(true))
	if err != nil {
		t.Fatal(err)
	}
	rec := body(t, resp.VisitDistributeReleaseBundleV1VersionResponse)
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), `"id"`) ||
		!strings.Contains(rec.Body.String(), `"service_id":"jfrt@lisbon"`) || !strings.Contains(rec.Body.String(), `"type":"edge"`) {
		t.Fatalf("dry run: %d %s", rec.Code, rec.Body)
	}
	resp, err = s.DistributeReleaseBundleV1Version(ctx, req(false))
	if err != nil {
		t.Fatal(err)
	}
	rec = body(t, resp.VisitDistributeReleaseBundleV1VersionResponse)
	var created struct {
		ID    json.Number `json:"id"`
		Sites []struct {
			ServiceID string `json:"service_id"`
		} `json:"sites"`
	}
	if rec.Code != http.StatusAccepted || json.Unmarshal(rec.Body.Bytes(), &created) != nil || len(created.Sites) != 1 {
		t.Fatalf("distribute: %d %s", rec.Code, rec.Body)
	}
	id, err := created.ID.Int64()
	if err != nil || id <= 0 {
		t.Fatalf("tracker id %q", created.ID)
	}

	got, doc, _ := trackerRead(t, s, admin, id)
	if got.ID.String() != created.ID.String() || got.FriendlyID != "1" || got.Type != "distribute" || got.Status != "In queue" ||
		got.Name != "app" || got.Version != "1" || len(got.Sites) != 1 || got.Sites[0].Status != "In queue" ||
		got.Sites[0].TargetArtifactory.ServiceID != "jfrt@lisbon" || got.Sites[0].TargetArtifactory.Type != "edge" ||
		got.Sites[0].TotalFiles != "1" || got.Sites[0].TotalBytes != "3" || got.DistributionRules[0].Priority != "high" {
		t.Fatalf("client shape: %+v", got)
	}
	nodes, _ := doc["edge_nodes"].([]any)
	node, _ := nodes[0].(map[string]any)
	if len(nodes) != 1 || node["service_id"] != "jfrt@lisbon" || node["name"] != "lisbon" || node["status"] != "In queue" ||
		node["priority"] != "high" || doc["priority"] != "low" || doc["distributed_by"] != "admin" || doc["created_by"] != "creator" ||
		doc["started"] == nil || doc["start_time"] == nil || doc["finish_time"] != nil {
		t.Fatalf("DistributionProgress fields: %v", doc)
	}

	stream := fmt.Sprintf("distribution:%d:jfrt@lisbon", id)
	if err := d.Received(t.Context(), "jfrt@lisbon", stream, releasesapi.StatusEntry{
		V: 1, Status: releasesapi.StatusCompleted, TotalFiles: 1, TotalBytes: 3, DistributedFiles: 1, DistributedBytes: 3,
	}); err != nil {
		t.Fatal(err)
	}
	if got, doc, _ := trackerRead(t, s, admin, id); got.Status != "Completed" || got.Sites[0].DistributedFiles != "1" || doc["finish_time"] == nil {
		t.Fatalf("completed: %+v", got)
	}

	// A second distribution, aborted while queued.
	resp, err = s.DistributeReleaseBundleV1Version(ctx, req(false))
	if err != nil {
		t.Fatal(err)
	}
	rec = body(t, resp.VisitDistributeReleaseBundleV1VersionResponse)
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	second, _ := created.ID.Int64()
	abort := distributiongen.AbortReleaseBundleV1DistributionRequestObject{ReleaseBundleName: "app", ReleaseBundleVersion: "1"}
	aresp, err := s.AbortReleaseBundleV1Distribution(ctx, abort)
	if err != nil {
		t.Fatal(err)
	}
	if rec := body(t, aresp.VisitAbortReleaseBundleV1DistributionResponse); rec.Code != http.StatusAccepted ||
		!strings.Contains(rec.Body.String(), `"service_id":"jfrt@lisbon"`) {
		t.Fatalf("abort: %d %s", rec.Code, rec.Body)
	}
	aresp, err = s.AbortReleaseBundleV1Distribution(ctx, abort)
	if err != nil {
		t.Fatal(err)
	}
	if rec := body(t, aresp.VisitAbortReleaseBundleV1DistributionResponse); rec.Code != http.StatusNoContent {
		t.Fatalf("second abort: %d", rec.Code)
	}
	got, _, raw := trackerRead(t, s, admin, second)
	if got.Status != "Failed" || got.Sites[0].Status != "Failed" || got.Sites[0].Error != model.GeneralAborted || strings.Contains(raw, "Aborted") {
		t.Fatalf("aborted: %s", raw)
	}

	// The lists answer the older object per tracker, newest first.
	lresp, err := s.GetDistributionStatusDetailsByReleaseBundleV1Version(ctx,
		distributiongen.GetDistributionStatusDetailsByReleaseBundleV1VersionRequestObject{ReleaseBundleName: "app", ReleaseBundleVersion: "1"})
	if err != nil {
		t.Fatal(err)
	}
	rec = body(t, lresp.VisitGetDistributionStatusDetailsByReleaseBundleV1VersionResponse)
	var list []clientStatus
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil || len(list) != 2 || list[0].Status != "Failed" ||
		list[1].Status != "Completed" || strings.Contains(rec.Body.String(), "edge_nodes") {
		t.Fatalf("version list: %v %s", err, rec.Body)
	}
	for _, call := range []func() (int, error){
		func() (int, error) {
			r, err := s.GetDistributionStatusDetails(ctx, distributiongen.GetDistributionStatusDetailsRequestObject{})
			if err != nil {
				return 0, err
			}
			return len(r.(distributiongen.GetDistributionStatusDetails200JSONResponse)), nil
		},
		func() (int, error) {
			r, err := s.GetDistributionStatusDetailsByReleaseBundleV1Name(ctx,
				distributiongen.GetDistributionStatusDetailsByReleaseBundleV1NameRequestObject{ReleaseBundleName: "app"})
			if err != nil {
				return 0, err
			}
			return len(r.(distributiongen.GetDistributionStatusDetailsByReleaseBundleV1Name200JSONResponse)), nil
		},
	} {
		if n, err := call(); err != nil || n != 2 {
			t.Fatalf("list: %d %v", n, err)
		}
	}
}

// TestUnitDistributionRefusals: each refusal's status and message, in the
// Distribution envelope the router renders.
func TestUnitDistributionRefusals(t *testing.T) {
	s, _, _ := distAPI(t)
	ctx := as(t.Context(), admin)
	distribute := func(version string, body distributiongen.DistributionRequest) error {
		_, err := s.DistributeReleaseBundleV1Version(ctx, distributiongen.DistributeReleaseBundleV1VersionRequestObject{
			ReleaseBundleName: "app", ReleaseBundleVersion: version, Body: &body,
		})
		return err
	}
	all := &[]distributiongen.DistributionRule{{}}
	cases := []struct {
		name string
		err  error
		want int
		text string
	}{
		{"unknown version", distribute("9", distributiongen.DistributionRequest{DistributionRules: all}), http.StatusNotFound, "app/9 does not exist"},
		{"open version", distribute("open", distributiongen.DistributionRequest{DistributionRules: all}), http.StatusBadRequest, "is not signed"},
		{"no edge", distribute("1", distributiongen.DistributionRequest{}), http.StatusBadRequest, "select no edge"},
		{"priority", distribute("1", distributiongen.DistributionRequest{
			DistributionRules: all,
			Priority:          httpkit.PtrTo(distributiongen.DistributionPriorityLevel("urgent")),
		}), http.StatusBadRequest, "urgent"},
		{"user", func() error {
			_, err := s.DistributeReleaseBundleV1Version(as(t.Context(), user), distributiongen.DistributeReleaseBundleV1VersionRequestObject{
				ReleaseBundleName: "app", ReleaseBundleVersion: "9", Body: &distributiongen.DistributionRequest{},
			})
			return err
		}(), http.StatusForbidden, ""},
		{"abort unknown", func() error {
			_, err := s.AbortReleaseBundleV1Distribution(ctx, distributiongen.AbortReleaseBundleV1DistributionRequestObject{
				ReleaseBundleName: "app", ReleaseBundleVersion: "9",
			})
			return err
		}(), http.StatusNotFound, "app/9"},
		{"tracker unknown", func() error {
			_, err := s.GetDistributionStatusDetailsByReleaseBundleV1TrackerId(ctx,
				distributiongen.GetDistributionStatusDetailsByReleaseBundleV1TrackerIdRequestObject{
					ReleaseBundleName: "app", ReleaseBundleVersion: "1", DistributionTracker: 5,
				})
			return err
		}(), http.StatusNotFound, "tracker 5"},
		{"version list unknown", func() error {
			_, err := s.GetDistributionStatusDetailsByReleaseBundleV1Version(ctx,
				distributiongen.GetDistributionStatusDetailsByReleaseBundleV1VersionRequestObject{
					ReleaseBundleName: "app", ReleaseBundleVersion: "9",
				})
			return err
		}(), http.StatusNotFound, "app/9"},
		{"negative limit", func() error {
			_, err := s.GetDistributionEdgeNodes(ctx, distributiongen.GetDistributionEdgeNodesRequestObject{
				Params: distributiongen.GetDistributionEdgeNodesParams{Limit: httpkit.PtrTo(-1)},
			})
			return err
		}(), http.StatusBadRequest, "negative"},
	}
	for _, c := range cases {
		wantStatus(t, c.err, c.want)
		if c.text != "" && !strings.Contains(c.err.Error(), c.text) {
			t.Errorf("%s: %v, want %q", c.name, c.err, c.text)
		}
	}
}

// TestUnitDistributionEdgeNodes: the edges, with this instance first as
// the source when asked, and limit caps the list.
func TestUnitDistributionEdgeNodes(t *testing.T) {
	s, _, _ := distAPI(t)
	resp, err := s.GetDistributionEdgeNodes(as(t.Context(), user), distributiongen.GetDistributionEdgeNodesRequestObject{
		Params: distributiongen.GetDistributionEdgeNodesParams{IncludeSourceArtifactory: httpkit.PtrTo(true)},
	})
	if err != nil {
		t.Fatal(err)
	}
	rec := body(t, resp.VisitGetDistributionEdgeNodesResponse)
	var got struct {
		EdgeNodes []struct {
			ServiceID string `json:"service_id"`
			Name      string `json:"name"`
			Type      string `json:"type"`
		} `json:"edge_nodes"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || len(got.EdgeNodes) != 2 ||
		got.EdgeNodes[0].Type != "artifactory" || got.EdgeNodes[0].ServiceID != instanceID ||
		got.EdgeNodes[1].ServiceID != "jfrt@lisbon" || got.EdgeNodes[1].Type != "edge" {
		t.Fatalf("edge nodes: %s", rec.Body)
	}
	resp, err = s.GetDistributionEdgeNodes(as(t.Context(), user), distributiongen.GetDistributionEdgeNodesRequestObject{
		Params: distributiongen.GetDistributionEdgeNodesParams{IncludeSourceArtifactory: httpkit.PtrTo(true), Limit: httpkit.PtrTo(1)},
	})
	if err != nil {
		t.Fatal(err)
	}
	if n := len(*resp.(distributiongen.GetDistributionEdgeNodes200JSONResponse).EdgeNodes); n != 1 {
		t.Fatalf("limited to %d", n)
	}
}

// TestUnitDistributionWireNames: a remote delete tracker's type and a
// running tracker's duration.
func TestUnitDistributionWireNames(t *testing.T) {
	if trackerType(model.TrackerDelete) != wireDelete || trackerType(model.TrackerDistribute) != "distribute" {
		t.Fatal("tracker types")
	}
	v := distribution.TrackerView{Tracker: model.DistributionTracker{}, At: model.DistributionTracker{}.Created.Add(1500 * 1e6)}
	if durationOf(v) != 1500 {
		t.Fatalf("duration %d", durationOf(v))
	}
	if rulesBody(nil) != nil {
		t.Fatal("no rules")
	}
	r := (*rulesBody([]model.DistributionRule{{CityName: "Lisbon", CountryCodes: []string{"PT"}}}))[0]
	if *r.CityName != "Lisbon" || (*r.CountryCodes)[0] != "PT" || r.SiteName != nil || r.Priority != nil {
		t.Fatalf("rule %+v", r)
	}
}
