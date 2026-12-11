package operationshttp

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/api/accessapitest"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	artgen "github.com/weaveplatform/artifactweave/internal/platform/gen/artifactory"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/middleware"
	"github.com/weaveplatform/artifactweave/internal/platform/observe"
)

func TestUnitMetricsWriteFailure(t *testing.T) {
	tel, err := observe.New(observe.Options{Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := tel.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	api := NewMetrics(tel, nil, slog.New(slog.NewTextHandler(&logs, nil)))
	ctx := accessapi.WithCaller(t.Context(), kernel.Principal{Name: "admin"}, &accessapitest.Decider{Admin: true})
	resp, err := api.GetOpenMetricsForArtifactory(ctx, artgen.GetOpenMetricsForArtifactoryRequestObject{})
	if resp != nil || err == nil {
		t.Fatalf("response %v, error %v", resp, err)
	}
	rec := httptest.NewRecorder()
	middleware.BindingError(http.StatusInternalServerError)(rec, httptest.NewRequestWithContext(ctx, http.MethodGet, "/artifactory/api/v1/metrics", nil), err)
	if rec.Code != 500 || strings.TrimSpace(rec.Body.String()) != `{"errors":[{"message":"internal error","status":500}]}` {
		t.Fatalf("HTTP %d: %s", rec.Code, rec.Body)
	}
	if strings.Count(logs.String(), "level=ERROR") != 1 {
		t.Fatalf("error log: %s", &logs)
	}
}

func TestUnitMetricsAuthorization(t *testing.T) {
	const name = "fixture"
	request := artgen.GetOpenMetricsForArtifactoryRequestObject{}
	principal := kernel.Principal{Name: name}
	ctx := kernel.WithPrincipal(t.Context(), principal)
	api := NewMetrics(nil, nil, nil)
	if _, err := api.GetOpenMetricsForArtifactory(t.Context(), request); !errors.Is(err, kernel.ErrUnauthenticated) {
		t.Fatal(err)
	}
	if _, err := api.GetOpenMetricsForArtifactory(ctx, request); !errors.Is(err, kernel.ErrForbidden) {
		t.Fatal(err)
	}
	var fault error
	api.authorizer = &accessapitest.Authorizer{DecideFunc: func(_ context.Context, subject accessapi.Subject, _ bool) (accessapi.Decider, error) {
		if subject.Name != name {
			t.Fatalf("subject %v", subject)
		}
		return &accessapitest.Decider{SystemFunc: func(area string, want kernel.ScopeActions) bool { return area == "metrics" && want == kernel.ScopeRead }}, fault
	}}
	resp, err := api.GetOpenMetricsForArtifactory(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	if err := resp.VisitGetOpenMetricsForArtifactoryResponse(rec); err != nil || rec.Code != 200 || rec.Body.Len() != 0 || rec.Header().Get("Content-Type") != observe.ContentType {
		t.Fatalf("%v %d %v %s", err, rec.Code, rec.Header(), rec.Body)
	}
	fault = errors.New("fixture")
	if _, err := api.GetOpenMetricsForArtifactory(ctx, request); err == nil || err.Error() != "internal error" {
		t.Fatal(err)
	}
}
