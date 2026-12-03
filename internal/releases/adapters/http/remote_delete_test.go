package releaseshttp

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	distributiongen "github.com/weaveplatform/artifactweave/internal/platform/gen/distribution"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	releasesapi "github.com/weaveplatform/artifactweave/internal/releases/api"
)

// TestUnitRemoteDeleteFlow: a remote delete's dry run answers 200 with the
// edges holding the version, its request 202 with the delete tracker's id,
// which reads type delete_release_bundle_version; with on_success delete
// the version goes once the edge completes, after which the version's
// distribution read answers 404 while the tracker read still answers.
func TestUnitRemoteDeleteFlow(t *testing.T) {
	s, st, d := distAPI(t)
	ctx := as(t.Context(), admin)
	d.RemoveSource = st.Bundles().Delete
	resp, err := s.DistributeReleaseBundleV1Version(ctx, distributiongen.DistributeReleaseBundleV1VersionRequestObject{
		ReleaseBundleName: "app", ReleaseBundleVersion: "1",
		Body: &distributiongen.DistributionRequest{DistributionRules: &[]distributiongen.DistributionRule{{}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	dist := *resp.(distributiongen.DistributeReleaseBundleV1Version202JSONResponse).Id
	if err := d.Received(t.Context(), "jfrt@lisbon", fmt.Sprintf("distribution:%d:jfrt@lisbon", dist),
		releasesapi.StatusEntry{V: 1, Status: releasesapi.StatusCompleted}); err != nil {
		t.Fatal(err)
	}
	del := func(dry bool, onSuccess string) *httptest.ResponseRecorder {
		t.Helper()
		req := &distributiongen.DeleteReleaseBundleRequest{DryRun: httpkit.PtrTo(dry)}
		if onSuccess != "" {
			req.OnSuccess = httpkit.PtrTo(distributiongen.DeleteReleaseBundleRequestOnSuccess(onSuccess))
		}
		resp, err := s.DeleteReleaseBundleV1VersionFromDistributionEdges(ctx,
			distributiongen.DeleteReleaseBundleV1VersionFromDistributionEdgesRequestObject{
				ReleaseBundleName: "app", ReleaseBundleVersion: "1", Body: req,
			})
		if err != nil {
			t.Fatal(err)
		}
		return body(t, resp.VisitDeleteReleaseBundleV1VersionFromDistributionEdgesResponse)
	}
	if rec := del(true, ""); rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), `"id"`) ||
		!strings.Contains(rec.Body.String(), `"service_id":"jfrt@lisbon"`) {
		t.Fatalf("dry run: %d %s", rec.Code, rec.Body)
	}
	rec := del(false, "delete")
	var created struct {
		ID json.Number `json:"id"`
	}
	if rec.Code != http.StatusAccepted || json.Unmarshal(rec.Body.Bytes(), &created) != nil || created.ID == "" {
		t.Fatalf("delete: %d %s", rec.Code, rec.Body)
	}
	id, _ := created.ID.Int64()
	if got, _, _ := trackerRead(t, s, admin, id); got.Type != wireDelete || got.Status != "In queue" || got.FriendlyID != "2" {
		t.Fatalf("delete tracker: %+v", got)
	}
	version := func() error {
		_, err := s.GetDistributionStatusDetailsByReleaseBundleV1Version(ctx,
			distributiongen.GetDistributionStatusDetailsByReleaseBundleV1VersionRequestObject{
				ReleaseBundleName: "app", ReleaseBundleVersion: "1",
			})
		return err
	}
	if err := version(); err != nil {
		t.Fatalf("the version read while the version exists: %v", err)
	}
	if err := d.Received(t.Context(), "jfrt@lisbon", fmt.Sprintf("distribution:%d:jfrt@lisbon", id),
		releasesapi.StatusEntry{V: 1, Status: releasesapi.StatusCompleted}); err != nil {
		t.Fatal(err)
	}
	err = version()
	wantStatus(t, err, http.StatusNotFound)
	if !strings.Contains(err.Error(), "Release bundle app/1 does not exist") {
		t.Fatalf("404: %v", err)
	}
	if got, _, _ := trackerRead(t, s, admin, id); got.Status != "Completed" || got.Type != wireDelete {
		t.Fatalf("the tracker after the version went: %+v", got)
	}
}

// TestUnitRemoteDeleteRefusals: each remote delete refusal's status and
// message.
func TestUnitRemoteDeleteRefusals(t *testing.T) {
	s, _, _ := distAPI(t)
	del := func(p kernel.Principal, version string, req distributiongen.DeleteReleaseBundleRequest) error {
		_, err := s.DeleteReleaseBundleV1VersionFromDistributionEdges(as(t.Context(), p),
			distributiongen.DeleteReleaseBundleV1VersionFromDistributionEdgesRequestObject{
				ReleaseBundleName: "app", ReleaseBundleVersion: version, Body: &req,
			})
		return err
	}
	all := &[]distributiongen.DistributionRule{{}}
	for _, c := range []struct {
		err  error
		want int
		text string
	}{
		{del(admin, "9", distributiongen.DeleteReleaseBundleRequest{}), http.StatusNotFound, "app/9 does not exist"},
		{del(admin, "open", distributiongen.DeleteReleaseBundleRequest{}), http.StatusBadRequest, "is not signed"},
		{del(admin, "1", distributiongen.DeleteReleaseBundleRequest{}), http.StatusBadRequest, "distributed to no edge"},
		{del(admin, "1", distributiongen.DeleteReleaseBundleRequest{
			DistributionRules: all, OnSuccess: httpkit.PtrTo(distributiongen.DeleteReleaseBundleRequestOnSuccess("archive")),
		}), http.StatusBadRequest, `on_success "archive" is not keep or delete`},
		{del(user, "1", distributiongen.DeleteReleaseBundleRequest{DistributionRules: all}), http.StatusForbidden, ""},
	} {
		wantStatus(t, c.err, c.want)
		if c.text != "" && !strings.Contains(c.err.Error(), c.text) {
			t.Errorf("%v, want %q", c.err, c.text)
		}
	}
}
