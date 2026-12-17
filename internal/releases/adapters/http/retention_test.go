package releaseshttp

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	artgen "github.com/weaveplatform/artifactweave/internal/platform/gen/artifactory"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/releases/core/bundlev1"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/retention"
)

var retentionStart = time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)

// retentionAPI serves retention over a fresh store holding app/1 to app/3,
// a day apart and app/1 the oldest.
func retentionAPI(t *testing.T) (ReleaseBundlesAPI, *inmem.Store) {
	t.Helper()
	db := inmem.New()
	for i, v := range []string{"1", "2", "3"} {
		b := model.ReleaseBundle{Name: "app", Version: v, State: model.BundleOpen, Created: retentionStart.AddDate(0, 0, i-3)}
		if err := db.Bundles().Create(t.Context(), b, nil); err != nil {
			t.Fatal(err)
		}
	}
	svc := &retention.Service{Store: db, Now: func() time.Time { return retentionStart }}
	return ReleaseBundlesAPI{Retention: svc}, db
}

type keepEntry = struct {
	BundleName    string `json:"bundle_name"`
	BundleVersion string `json:"bundle_version"`
}

// visit writes a strict response and returns its recorder.
func visit(t *testing.T, write func(http.ResponseWriter) error) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	if err := write(rec); err != nil {
		t.Fatal(err)
	}
	return rec
}

// TestUnitRetentionWithoutService: a router without the module answers 501.
func TestUnitRetentionWithoutService(t *testing.T) {
	var s ReleaseBundlesAPI
	_, err := s.GetRetentionPolicyConfiguration(as(t.Context(), admin), artgen.GetRetentionPolicyConfigurationRequestObject{})
	wantStatus(t, err, http.StatusNotImplemented)
}

// TestUnitRetentionAdministratorsOnly: every operation refuses a user with
// 403 and an anonymous caller with 401 before it reads anything.
func TestUnitRetentionAdministratorsOnly(t *testing.T) {
	s, _ := retentionAPI(t)
	for _, c := range []struct {
		p    kernel.Principal
		want int
	}{{user, http.StatusForbidden}, {anonymous, http.StatusUnauthorized}} {
		ctx := as(t.Context(), c.p)
		calls := map[string]error{}
		_, calls["get config"] = s.GetRetentionPolicyConfiguration(ctx, artgen.GetRetentionPolicyConfigurationRequestObject{})
		_, calls["set config"] = s.SetRetentionPolicyConfiguration(ctx, artgen.SetRetentionPolicyConfigurationRequestObject{})
		_, calls["get enable"] = s.QueryStatusOfRetentionService(ctx, artgen.QueryStatusOfRetentionServiceRequestObject{})
		_, calls["set enable"] = s.SetRetentionPoliciesToEnabled(ctx, artgen.SetRetentionPoliciesToEnabledRequestObject{})
		_, calls["keep"] = s.MarkReleaseBundlesToKeepOrDontKeep(ctx, artgen.MarkReleaseBundlesToKeepOrDontKeepRequestObject{})
		_, calls["report"] = s.GetConfiguredRetentionPoliciesList(ctx, artgen.GetConfiguredRetentionPoliciesListRequestObject{})
		_, calls["delete"] = s.DeleteReleaseBundles(ctx, artgen.DeleteReleaseBundlesRequestObject{})
		_, calls["audit"] = s.GetRetentionOperationsHistory(ctx, artgen.GetRetentionOperationsHistoryRequestObject{})
		for op, err := range calls {
			if got := statusOf(t, err); got != c.want {
				t.Errorf("%s as %s: %d, want %d", op, c.p.Name, got, c.want)
			}
		}
	}
}

// TestUnitRetentionConfigurationWire: the configuration reads and writes
// under num_of_versions_to_keep_per_release_bundle, a partial write keeps
// the rest, a bad value is 400, and enable reads and writes {enable}.
func TestUnitRetentionConfigurationWire(t *testing.T) {
	s, _ := retentionAPI(t)
	ctx := as(t.Context(), admin)
	var body artgen.SetRetentionPolicyConfigurationJSONRequestBody
	if err := json.Unmarshal([]byte(`{"num_of_versions_to_keep_per_release_bundle":3,"max_days_to_keep":30,
		"cron_pattern":"0 0 2 * * ?","automatic":true}`), &body); err != nil {
		t.Fatal(err)
	}
	_, err := s.SetRetentionPolicyConfiguration(ctx, artgen.SetRetentionPolicyConfigurationRequestObject{Body: &body})
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.SetRetentionPolicyConfiguration(ctx, artgen.SetRetentionPolicyConfigurationRequestObject{
		Body: &artgen.SetRetentionPolicyConfigurationJSONRequestBody{MaxDeletionsPerBackgroundRun: httpkit.PtrTo(10)},
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.GetRetentionPolicyConfiguration(ctx, artgen.GetRetentionPolicyConfigurationRequestObject{})
	if err != nil {
		t.Fatal(err)
	}
	rec := visit(t, got.(artgen.GetRetentionPolicyConfiguration200JSONResponse).VisitGetRetentionPolicyConfigurationResponse)
	want := `{"automatic":true,"cron_pattern":"0 0 2 * * ?","max_days_to_keep":30,` +
		`"max_deletions_per_background_run":10,"num_of_versions_to_keep_per_release_bundle":3}` + "\n"
	if rec.Body.String() != want {
		t.Fatalf("config = %s, want %s", rec.Body, want)
	}
	for _, b := range []artgen.SetRetentionPolicyConfigurationJSONRequestBody{
		{MaxDaysToKeep: httpkit.PtrTo(-1)}, {CronPattern: httpkit.PtrTo("every day")},
	} {
		_, err := s.SetRetentionPolicyConfiguration(ctx, artgen.SetRetentionPolicyConfigurationRequestObject{Body: &b})
		wantStatus(t, err, http.StatusBadRequest)
	}

	enabled := func() string {
		t.Helper()
		got, err := s.QueryStatusOfRetentionService(ctx, artgen.QueryStatusOfRetentionServiceRequestObject{})
		if err != nil {
			t.Fatal(err)
		}
		return visit(t, got.(artgen.QueryStatusOfRetentionService200JSONResponse).VisitQueryStatusOfRetentionServiceResponse).Body.String()
	}
	if got := enabled(); got != `{"enable":false}`+"\n" {
		t.Fatalf("enable = %s", got)
	}
	_, err = s.SetRetentionPoliciesToEnabled(ctx, artgen.SetRetentionPoliciesToEnabledRequestObject{
		Body: &artgen.SetRetentionPoliciesToEnabledJSONRequestBody{Enable: true},
	})
	if err != nil || enabled() != `{"enable":true}`+"\n" {
		t.Fatalf("enable = %v, %s", err, enabled())
	}
	// The binder reads a missing enable as false; the raw body says it is
	// missing, so retention stays enabled.
	for raw, want := range map[string]int{`{}`: http.StatusBadRequest, `{`: http.StatusBadRequest} {
		_, err = s.SetRetentionPoliciesToEnabled(httpkit.WithRawBody(ctx, []byte(raw)),
			artgen.SetRetentionPoliciesToEnabledRequestObject{Body: &artgen.SetRetentionPoliciesToEnabledJSONRequestBody{}})
		wantStatus(t, err, want)
	}
	_, err = s.SetRetentionPoliciesToEnabled(ctx, artgen.SetRetentionPoliciesToEnabledRequestObject{})
	wantStatus(t, err, http.StatusBadRequest)
	_, err = s.SetRetentionPoliciesToEnabled(httpkit.WithRawBody(ctx, []byte(`{"enable":false}`)),
		artgen.SetRetentionPoliciesToEnabledRequestObject{Body: &artgen.SetRetentionPoliciesToEnabledJSONRequestBody{}})
	if err != nil || enabled() != `{"enable":false}`+"\n" {
		t.Fatalf("disable = %v, %s", err, enabled())
	}
}

// TestUnitRetentionOperations: keep, report, delete and audit answer 405
// while disabled; enabled, they mark, list with a total and a next Link,
// delete with a dry run, and page the audit.
func TestUnitRetentionOperations(t *testing.T) {
	s, db := retentionAPI(t)
	ctx := as(t.Context(), admin)
	keep := artgen.MarkReleaseBundlesToKeepOrDontKeepRequestObject{
		Body: &artgen.MarkReleaseBundlesToKeepOrDontKeepJSONRequestBody{Keep: &[]keepEntry{{"app", "1"}}},
	}
	report := artgen.GetConfiguredRetentionPoliciesListRequestObject{
		Body:   &artgen.GetConfiguredRetentionPoliciesListJSONRequestBody{Type: "MAX_VERSIONS_PER_RELEASE_BUNDLE"},
		Params: artgen.GetConfiguredRetentionPoliciesListParams{Limit: httpkit.PtrTo(1)},
	}
	del := artgen.DeleteReleaseBundlesRequestObject{Body: &artgen.DeleteReleaseBundlesJSONRequestBody{{"app", "2"}}}
	audit := artgen.GetRetentionOperationsHistoryRequestObject{
		Params: artgen.GetRetentionOperationsHistoryParams{Limit: httpkit.PtrTo(1)},
	}
	refusals := func() map[string]error {
		out := map[string]error{}
		_, out["keep"] = s.MarkReleaseBundlesToKeepOrDontKeep(ctx, keep)
		_, out["report"] = s.GetConfiguredRetentionPoliciesList(ctx, report)
		_, out["delete"] = s.DeleteReleaseBundles(ctx, del)
		_, out["audit"] = s.GetRetentionOperationsHistory(ctx, audit)
		return out
	}
	for _, err := range refusals() {
		wantStatus(t, err, http.StatusMethodNotAllowed)
	}
	if err := s.Retention.SetEnabled(ctx, true); err != nil {
		t.Fatal(err)
	}
	if err := s.Retention.UpdateConfig(ctx, retention.Update{VersionsToKeepPerReleaseBundle: httpkit.PtrTo(1)}); err != nil {
		t.Fatal(err)
	}

	if _, err := s.MarkReleaseBundlesToKeepOrDontKeep(ctx, keep); err != nil {
		t.Fatal(err)
	}
	unknown := artgen.MarkReleaseBundlesToKeepOrDontKeepRequestObject{
		Body: &artgen.MarkReleaseBundlesToKeepOrDontKeepJSONRequestBody{Unkeep: &[]keepEntry{{"app", "9"}}},
	}
	_, err := s.MarkReleaseBundlesToKeepOrDontKeep(ctx, unknown)
	wantStatus(t, err, http.StatusNotFound)

	// app/3 is the newest; app/1 is kept, so the report lists app/2 alone
	// unless kept versions are asked for.
	report.Body.IncludeKeep = httpkit.PtrTo(true)
	rctx := httpkit.WithSearchQuery(ctx, "limit=1")
	got, err := s.GetConfiguredRetentionPoliciesList(rctx, report)
	if err != nil {
		t.Fatal(err)
	}
	rec := visit(t, got.(artgen.GetConfiguredRetentionPoliciesList200JSONResponse).VisitGetConfiguredRetentionPoliciesListResponse)
	ms := retentionStart.AddDate(0, 0, -3).UnixMilli()
	want := `{"items":[{"bundle_name":"app","bundle_version":"1","creation_time":` + itoa(ms) +
		`,"distribution_time":` + itoa(ms) + `,"keep":true}],"total":2}` + "\n"
	if rec.Body.String() != want {
		t.Fatalf("report = %s, want %s", rec.Body, want)
	}
	if link := rec.Header().Get("Link"); link != `</artifactory/api/v1/bundle/retention/report?limit=1&offset=1>; rel="next"` {
		t.Fatalf("report Link = %q", link)
	}
	report.Body.Type = "NEWEST"
	_, err = s.GetConfiguredRetentionPoliciesList(ctx, report)
	wantStatus(t, err, http.StatusBadRequest)

	dry := del
	dry.Params.DryRun = httpkit.PtrTo(true)
	if _, err := s.DeleteReleaseBundles(ctx, dry); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Bundles().Get(ctx, "app", "2"); err != nil {
		t.Fatalf("a dry run deleted: %v", err)
	}
	if _, err := s.DeleteReleaseBundles(ctx, del); err != nil {
		t.Fatal(err)
	}
	_, err = s.DeleteReleaseBundles(ctx, del)
	wantStatus(t, err, http.StatusNotFound)
	_, err = s.DeleteReleaseBundles(ctx, artgen.DeleteReleaseBundlesRequestObject{})
	wantStatus(t, err, http.StatusBadRequest)

	actx := httpkit.WithSearchQuery(ctx, "limit=1&order_by=operation")
	audit.Params.OrderBy = httpkit.PtrTo(artgen.GetRetentionOperationsHistoryParamsOrderBy("operation"))
	ag, err := s.GetRetentionOperationsHistory(actx, audit)
	if err != nil {
		t.Fatal(err)
	}
	rec = visit(t, ag.(artgen.GetRetentionOperationsHistory200JSONResponse).VisitGetRetentionOperationsHistoryResponse)
	// Descending by default: KEEP sorts after DELETE.
	want = `{"items":[{"bundle_name":"app","bundle_version":"1","created":"2026-12-02T10:00:00Z",` +
		`"created_by":"admin","operation":"KEEP"}],"total":2}` + "\n"
	if rec.Body.String() != want {
		t.Fatalf("audit = %s, want %s", rec.Body, want)
	}
	if link := rec.Header().Get("Link"); link != `</artifactory/api/v1/bundle/retention/audit?limit=1&order_by=operation&offset=1>; rel="next"` {
		t.Fatalf("audit Link = %q", link)
	}
	audit.Params.Direction = httpkit.PtrTo(artgen.GetRetentionOperationsHistoryParamsDirection("up"))
	_, err = s.GetRetentionOperationsHistory(ctx, audit)
	wantStatus(t, err, http.StatusBadRequest)
}

// TestUnitRetentionKeptDirectDelete: while retention is enabled a direct
// version delete of a kept version answers 403 in the Distribution
// envelope; the Artifactory route answers 400 (TestUnitViewDeleteKept).
func TestUnitRetentionKeptDirectDelete(t *testing.T) {
	_, db := retentionAPI(t)
	ctx := as(t.Context(), admin)
	if err := db.Bundles().SetKeep(ctx, "app", "1", true); err != nil {
		t.Fatal(err)
	}
	svc := retention.Service{Store: db}
	if err := svc.SetEnabled(ctx, true); err != nil {
		t.Fatal(err)
	}
	err := (bundlev1.Service{Store: db}).Delete(ctx, "app", "1", false)
	if !errors.Is(err, bundlev1.ErrKept) {
		t.Fatal(err)
	}
	wantStatus(t, apiError(context.Background(), err), http.StatusForbidden)
}

// TestUnitRetentionKeepsRawParts: the router keeps the enable body and
// the paged reads' queries.
func TestUnitRetentionKeepsRawParts(t *testing.T) {
	for _, c := range []struct {
		method, path string
		body, query  bool
	}{
		{http.MethodPost, retentionEnablePath, true, false},
		{http.MethodGet, retentionEnablePath, false, false},
		{http.MethodPost, retentionReportPath, false, true},
		{http.MethodGet, retentionAuditPath, false, true},
		{http.MethodPost, retentionAuditPath, false, false},
	} {
		r := httptest.NewRequest(c.method, c.path, nil)
		if KeepsSettingsBody(r) != c.body || KeepsSearchQuery(r) != c.query {
			t.Errorf("%s %s: body %v, query %v", c.method, c.path, KeepsSettingsBody(r), KeepsSearchQuery(r))
		}
	}
}

func itoa(n int64) string {
	b, _ := json.Marshal(n)
	return string(b)
}
