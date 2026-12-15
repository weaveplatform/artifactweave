package workershttp

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/api/accessapitest"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	workergen "github.com/weaveplatform/artifactweave/internal/platform/gen/worker"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	workersapi "github.com/weaveplatform/artifactweave/internal/workers/api"
	"github.com/weaveplatform/artifactweave/internal/workers/core/catalogue"
	"github.com/weaveplatform/artifactweave/internal/workers/core/model"
)

// The callers the handlers tell apart, each with the decider the router's
// authentication would have bound: a platform administrator, the
// administrator of project p1, a user who administers nothing, and
// anonymous.
var (
	admin   = caller(kernel.Principal{Name: "admin", Admin: true}, &accessapitest.Decider{Admin: true})
	p1Admin = caller(kernel.Principal{Name: "pa"}, &accessapitest.Decider{
		ManagesProjectFunc: func(key string, op accessapi.ProjectOperation) bool {
			return key == "p1" && op == accessapi.ProjectManage
		},
	})
	user      = caller(kernel.Principal{Name: "user"}, &accessapitest.Decider{})
	anonymous = caller(kernel.Principal{Name: "anonymous", Anonymous: true}, &accessapitest.Decider{})
)

func caller(p kernel.Principal, d accessapi.Decider) func(context.Context) context.Context {
	return func(ctx context.Context) context.Context { return accessapi.WithCaller(ctx, p, d) }
}

func ready(context.Context) error { return nil }

func served() WorkersAPI {
	return WorkersAPI{Ready: ready, Limits: workersapi.DefaultLimits()}
}

func wantStatus(t *testing.T, err error, want int) {
	t.Helper()
	var typed *apierror.Error
	if !errors.As(err, &typed) || typed.Status != want {
		t.Fatalf("error %v, want status %d", err, want)
	}
}

func ptr(s string) *string { return &s }

// TestUnitWorkersAPIWithoutModule: the zero value, which a router built
// without the module mounts, answers 501 for each operation it holds.
func TestUnitWorkersAPIWithoutModule(t *testing.T) {
	var s WorkersAPI
	ctx := admin(t.Context())
	_, err := s.CheckWorkersLiveness(ctx, workergen.CheckWorkersLivenessRequestObject{})
	wantStatus(t, err, http.StatusNotImplemented)
	_, err = s.CheckWorkersReadiness(ctx, workergen.CheckWorkersReadinessRequestObject{})
	wantStatus(t, err, http.StatusNotImplemented)
	_, err = s.GetWorkerActions(ctx, workergen.GetWorkerActionsRequestObject{})
	wantStatus(t, err, http.StatusNotImplemented)
	_, err = s.GetWorkerActionsMetadata(ctx, workergen.GetWorkerActionsMetadataRequestObject{})
	wantStatus(t, err, http.StatusNotImplemented)
	_, err = s.GetWorkerScaffoldTsConfig(ctx, workergen.GetWorkerScaffoldTsConfigRequestObject{})
	wantStatus(t, err, http.StatusNotImplemented)
	_, err = s.GetWorkerOptions(ctx, workergen.GetWorkerOptionsRequestObject{})
	wantStatus(t, err, http.StatusNotImplemented)
}

// TestUnitWorkersProbes: liveness answers OK whoever asks, readiness OK while
// the module is ready and 503 otherwise; authentication skips both.
func TestUnitWorkersProbes(t *testing.T) {
	t.Run("draining", func(t *testing.T) {
		s := served()
		s.Draining = func() bool { return true }
		s.Ready = func(context.Context) error {
			t.Fatal("readiness queried the module while draining")
			return nil
		}
		_, err := s.CheckWorkersReadiness(t.Context(), workergen.CheckWorkersReadinessRequestObject{})
		wantStatus(t, err, http.StatusServiceUnavailable)
		if err.Error() != "workers are not ready" {
			t.Errorf("readiness: %v", err)
		}
		live, err := s.CheckWorkersLiveness(t.Context(), workergen.CheckWorkersLivenessRequestObject{})
		if err != nil || live != workergen.CheckWorkersLiveness200TextResponse("OK") {
			t.Fatalf("liveness %v %v", live, err)
		}
	})
	s := served()
	ctx := t.Context()
	live, err := s.CheckWorkersLiveness(ctx, workergen.CheckWorkersLivenessRequestObject{})
	if err != nil || live != workergen.CheckWorkersLiveness200TextResponse("OK") {
		t.Fatalf("liveness %v %v", live, err)
	}
	rd, err := s.CheckWorkersReadiness(ctx, workergen.CheckWorkersReadinessRequestObject{})
	if err != nil || rd != workergen.CheckWorkersReadiness200TextResponse("OK") {
		t.Fatalf("readiness %v %v", rd, err)
	}
	s.Ready = func(context.Context) error { return errors.New("store closed") }
	_, err = s.CheckWorkersReadiness(ctx, workergen.CheckWorkersReadinessRequestObject{})
	wantStatus(t, err, http.StatusServiceUnavailable)
	if err.Error() != "workers are not ready" {
		t.Errorf("the 503 says %q; the cause belongs in the log", err)
	}
	for _, c := range []struct {
		method, path string
		probe        bool
	}{
		{http.MethodGet, livenessPath, true},
		{http.MethodGet, readinessPath, true},
		{http.MethodHead, livenessPath, false},
		{http.MethodGet, "/worker/api/v1/actions", false},
	} {
		if got := ProbeRequest(httptest.NewRequest(c.method, c.path, nil)); got != c.probe {
			t.Errorf("ProbeRequest(%s %s) = %t", c.method, c.path, got)
		}
	}
}

// TestUnitWorkersActionNames: v1/actions lists the 43 canonical names,
// sorted, to a platform administrator, and refuses everyone else, a project
// administrator included.
func TestUnitWorkersActionNames(t *testing.T) {
	s := served()
	res, err := s.GetWorkerActions(admin(t.Context()), workergen.GetWorkerActionsRequestObject{})
	if err != nil {
		t.Fatal(err)
	}
	names := []string(res.(workergen.GetWorkerActions200JSONResponse))
	if len(names) != 43 || !slices.IsSorted(names) || slices.Contains(names, "AFTER_SAVE") {
		t.Fatalf("%d names: %v", len(names), names)
	}
	for _, c := range []struct {
		name string
		as   func(context.Context) context.Context
		want int
	}{
		{"project administrator", p1Admin, http.StatusForbidden},
		{"user", user, http.StatusForbidden},
		{"anonymous", anonymous, http.StatusUnauthorized},
	} {
		_, err := s.GetWorkerActions(c.as(t.Context()), workergen.GetWorkerActionsRequestObject{})
		if wantErr(err, c.want) {
			t.Errorf("%s: %v, want %d", c.name, err, c.want)
		}
	}
	// Without a decider only the principal's own flag grants anything.
	_, err = s.GetWorkerActions(kernel.WithPrincipal(t.Context(), kernel.Principal{Name: "admin", Admin: true}),
		workergen.GetWorkerActionsRequestObject{})
	if err != nil {
		t.Errorf("administrator without a decider: %v", err)
	}
	_, err = s.GetWorkerActions(t.Context(), workergen.GetWorkerActionsRequestObject{})
	wantStatus(t, err, http.StatusUnauthorized)
}

func wantErr(err error, status int) bool {
	var typed *apierror.Error
	return !errors.As(err, &typed) || typed.Status != status
}

// TestUnitWorkersActionMetadata: v2/actions describes all 43 actions to a
// platform administrator, with or without a project; the actions a project
// worker may use to that project's administrator; and refuses the
// administrator of another project, one who names no project, a user and
// anonymous. Each entry carries the catalogue's facts, and leaves out the
// filter members of an action that takes no filter.
func TestUnitWorkersActionMetadata(t *testing.T) {
	s := served()
	list := func(as func(context.Context) context.Context, projectKey *string) ([]workergen.ActionMetadata, error) {
		res, err := s.GetWorkerActionsMetadata(as(t.Context()),
			workergen.GetWorkerActionsMetadataRequestObject{Params: workergen.GetWorkerActionsMetadataParams{ProjectKey: projectKey}})
		if err != nil {
			return nil, err
		}
		return res.(workergen.GetWorkerActionsMetadata200JSONResponse), nil
	}
	all, err := list(admin, nil)
	if err != nil || len(all) != 43 {
		t.Fatalf("administrator: %d entries, %v", len(all), err)
	}
	if withProject, err := list(admin, ptr("p1")); err != nil || len(withProject) != 43 {
		t.Fatalf("administrator naming a project: %d entries, %v", len(withProject), err)
	}
	for i, a := range catalogue.All() {
		m := all[i]
		if *m.Action.Name != a.Name || *m.Action.Application != string(a.Application) ||
			*m.Async != a.Async || *m.SupportProjects != a.SupportProjects || *m.WikiUrl != "" ||
			*m.SampleCode != a.SampleCode || *m.SamplePayload != a.SamplePayload ||
			*m.TypesDefinitions != a.TypesDefinitions || *m.Description != a.Description {
			t.Errorf("%s: entry %+v", a.Name, m)
		}
		switch {
		case a.FilterType == catalogue.FilterNone && (m.FilterType != nil || m.MandatoryFilter != nil):
			t.Errorf("%s takes no filter, but the entry names one", a.Name)
		case a.FilterType != catalogue.FilterNone &&
			(m.FilterType == nil || string(*m.FilterType) != string(a.FilterType) || *m.MandatoryFilter != a.MandatoryFilter):
			t.Errorf("%s: filter %v %v, want %s %t", a.Name, m.FilterType, m.MandatoryFilter, a.FilterType, a.MandatoryFilter)
		case (m.ExecutionRequestType == nil) != (a.ExecutionRequestType == ""):
			t.Errorf("%s: executionRequestType %v", a.Name, m.ExecutionRequestType)
		}
	}
	projectList, err := list(p1Admin, ptr("p1"))
	if err != nil {
		t.Fatal(err)
	}
	if len(projectList) != 39 {
		t.Errorf("project administrator: %d entries, want the 39 with supportProjects", len(projectList))
	}
	for _, m := range projectList {
		if !*m.SupportProjects {
			t.Errorf("project administrator sees %s", *m.Action.Name)
		}
	}
	for _, c := range []struct {
		name       string
		as         func(context.Context) context.Context
		projectKey *string
		want       int
	}{
		{"another project's administrator", p1Admin, ptr("p2"), http.StatusForbidden},
		{"project administrator without projectKey", p1Admin, nil, http.StatusForbidden},
		{"project administrator with an empty projectKey", p1Admin, ptr(""), http.StatusForbidden},
		{"user", user, ptr("p1"), http.StatusForbidden},
		{"anonymous", anonymous, ptr("p1"), http.StatusUnauthorized},
	} {
		if _, err := list(c.as, c.projectKey); wantErr(err, c.want) {
			t.Errorf("%s: %v, want %d", c.name, err, c.want)
		}
	}
}

// TestUnitWorkersScaffoldTsConfig: the TypeScript settings target the level
// the transpiler compiles to, and are authorised as v2/actions is.
func TestUnitWorkersScaffoldTsConfig(t *testing.T) {
	s := served()
	for _, c := range []struct {
		name       string
		as         func(context.Context) context.Context
		projectKey *string
	}{{"administrator", admin, nil}, {"project administrator", p1Admin, ptr("p1")}} {
		res, err := s.GetWorkerScaffoldTsConfig(c.as(t.Context()),
			workergen.GetWorkerScaffoldTsConfigRequestObject{Params: workergen.GetWorkerScaffoldTsConfigParams{ProjectKey: c.projectKey}})
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		got := encode(t, res)
		want := `{"compilerOptions":{"lib":["ES2022"],"module":"ES2022","noEmit":true,"skipLibCheck":true,` +
			`"strict":true,"target":"ES2022"},"exclude":["node_modules"],"include":["**/*.ts"]}`
		if got != want {
			t.Fatalf("%s: %s\nwant %s", c.name, got, want)
		}
	}
	if model.ScriptTarget != "ES2022" {
		t.Fatalf("ScriptTarget %q", model.ScriptTarget)
	}
	_, err := s.GetWorkerScaffoldTsConfig(p1Admin(t.Context()),
		workergen.GetWorkerScaffoldTsConfigRequestObject{Params: workergen.GetWorkerScaffoldTsConfigParams{ProjectKey: ptr("p2")}})
	wantStatus(t, err, http.StatusForbidden)
	_, err = s.GetWorkerScaffoldTsConfig(anonymous(t.Context()), workergen.GetWorkerScaffoldTsConfigRequestObject{})
	wantStatus(t, err, http.StatusUnauthorized)
}

// TestUnitWorkersOptions: the options document, its maxCodeChars following
// workers.source_limit, authorised as v2/actions is.
func TestUnitWorkersOptions(t *testing.T) {
	s := served()
	s.Limits.SourceLimit = 2500
	res, err := s.GetWorkerOptions(p1Admin(t.Context()),
		workergen.GetWorkerOptionsRequestObject{Params: workergen.GetWorkerOptionsParams{ProjectKey: ptr("p1")}})
	if err != nil {
		t.Fatal(err)
	}
	want := `{"edition":{"maxCodeChars":2500,"maxVersionCommitShaChars":128,"maxVersionDescriptionChars":256,` +
		`"maxVersionNumberChars":64},"isFeedbackEnabled":false,"isHistoryEnabled":true,"isTutorialAvailable":false,` +
		`"minArtifactoryVersionForProjectSupport":"7.95.0","shouldEncodeSourceCodeInBase64":false}`
	if got := encode(t, res); got != want {
		t.Fatalf("options %s\nwant %s", got, want)
	}
	_, err = s.GetWorkerOptions(user(t.Context()), workergen.GetWorkerOptionsRequestObject{})
	wantStatus(t, err, http.StatusForbidden)
	_, err = s.GetWorkerOptions(anonymous(t.Context()), workergen.GetWorkerOptionsRequestObject{})
	wantStatus(t, err, http.StatusUnauthorized)
}

// encode returns a JSON response's body, as the generated server encodes it,
// with its keys sorted.
func encode(t *testing.T, res any) string {
	t.Helper()
	raw, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatalf("%s: %v", raw, err)
	}
	out, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}
