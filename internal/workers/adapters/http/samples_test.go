package workershttp

import (
	"context"
	"net/http"
	"testing"

	workergen "github.com/weaveplatform/artifactweave/internal/platform/gen/worker"
)

// TestUnitWorkersCodeSamples: code-samples answers JFrog's reply for a server
// with no samples source to a platform administrator, with or without a
// project, and to a project's administrator naming it; it refuses the
// administrator of another project, one who names no project, a user and
// anonymous; and the zero value answers 501.
func TestUnitWorkersCodeSamples(t *testing.T) {
	s := served()
	list := func(as func(context.Context) context.Context, projectKey *string) (workergen.ListWorkerCodeSamplesResponseObject, error) {
		return s.ListWorkerCodeSamples(as(t.Context()),
			workergen.ListWorkerCodeSamplesRequestObject{Params: workergen.ListWorkerCodeSamplesParams{ProjectKey: projectKey}})
	}
	const want = `{"data":[],"dataStatus":"unavailable","repoUrl":""}`
	for _, c := range []struct {
		name       string
		as         func(context.Context) context.Context
		projectKey *string
	}{
		{"administrator", admin, nil},
		{"administrator naming a project", admin, ptr("p1")},
		{"project administrator", p1Admin, ptr("p1")},
	} {
		res, err := list(c.as, c.projectKey)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if got := encode(t, res); got != want {
			t.Fatalf("%s: %s\nwant %s", c.name, got, want)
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
		{"user", user, ptr("p1"), http.StatusForbidden},
		{"anonymous", anonymous, nil, http.StatusUnauthorized},
	} {
		if _, err := list(c.as, c.projectKey); wantErr(err, c.want) {
			t.Errorf("%s: %v, want %d", c.name, err, c.want)
		}
	}
	var zero WorkersAPI
	_, err := zero.ListWorkerCodeSamples(admin(t.Context()), workergen.ListWorkerCodeSamplesRequestObject{})
	wantStatus(t, err, http.StatusNotImplemented)
}
