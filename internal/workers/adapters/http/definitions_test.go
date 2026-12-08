package workershttp

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/api/accessapitest"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	workergen "github.com/weaveplatform/artifactweave/internal/platform/gen/worker"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/platform/tx/memtx"
	wrkinmem "github.com/weaveplatform/artifactweave/internal/workers/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/workers/core/definitions"
	"github.com/weaveplatform/artifactweave/internal/workers/core/model"
)

// passCompiler compiles any source but one holding "SYNTAX".
type passCompiler struct{}

func (passCompiler) Compile(_ context.Context, source string) (model.Program, error) {
	if strings.Contains(source, "SYNTAX") {
		return model.Program{}, model.CompileErrors{{Line: 1, Column: 1, Message: "unexpected SYNTAX"}}
	}
	return model.Program{Hash: "h"}, nil
}

func withDefinitions() WorkersAPI {
	s := served()
	s.Definitions = definitions.New(definitions.Deps{
		Store: wrkinmem.New(memtx.New()), Compiler: passCompiler{},
		Projects: &accessapitest.Projects{Projects: map[string]accessapitest.Project{"p1": {}}},
	})
	return s
}

func asJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func decode[T any](t *testing.T, doc string) *T {
	t.Helper()
	var v T
	if err := json.Unmarshal([]byte(doc), &v); err != nil {
		t.Fatal(err)
	}
	return &v
}

// TestUnitDefinitionsWithoutService: without definitions, as before API-03
// and in a router built without the module, the seven operations answer
// 501.
func TestUnitDefinitionsWithoutService(t *testing.T) {
	for name, s := range map[string]WorkersAPI{"zero": {}, "no definitions": served()} {
		ctx := admin(t.Context())
		errs := map[string]error{}
		_, errs["GetWorkers"] = s.GetWorkers(ctx, workergen.GetWorkersRequestObject{})
		_, errs["GetWorker"] = s.GetWorker(ctx, workergen.GetWorkerRequestObject{WorkerKey: "w"})
		_, errs["DeleteWorker"] = s.DeleteWorker(ctx, workergen.DeleteWorkerRequestObject{WorkerKey: "w"})
		_, errs["CreateWorker"] = s.CreateWorker(ctx, workergen.CreateWorkerRequestObject{})
		_, errs["UpdateWorker"] = s.UpdateWorker(ctx, workergen.UpdateWorkerRequestObject{})
		_, errs["CreateWorkerV2"] = s.CreateWorkerV2(ctx, workergen.CreateWorkerV2RequestObject{})
		_, errs["UpdateWorkerV2"] = s.UpdateWorkerV2(ctx, workergen.UpdateWorkerV2RequestObject{})
		for op, err := range errs {
			t.Run(name+"/"+op, func(t *testing.T) { wantStatus(t, err, http.StatusNotImplemented) })
		}
	}
}

// TestUnitDefinitionsV1RoundTrip: a v1 definition reads back field for
// field: false switches and empty lists as sent, the secrets as keys
// alone, the properties with their values, and no version.
func TestUnitDefinitionsV1RoundTrip(t *testing.T) {
	s := withDefinitions()
	ctx := admin(t.Context())
	body := decode[workergen.WorkerCreateRequest](t, `{
		"key": "w", "action": "BEFORE_DOWNLOAD", "description": "d", "enabled": true, "debug": true,
		"shared": true, "sourceCode": "export default 1",
		"filterCriteria": {"artifactFilterCriteria": {"repoKeys": [], "anyLocal": false, "anyRemote": true,
			"includePatterns": ["**/*.jar"]}},
		"secrets": [{"key": "token", "value": "s3cret"}],
		"properties": [{"key": "team", "value": "build"}, {"key": "env", "value": "prod"}]
	}`)
	res, err := s.CreateWorker(ctx, workergen.CreateWorkerRequestObject{Body: body})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := res.(workergen.CreateWorker201Response); !ok {
		t.Fatalf("create answered %T", res)
	}
	got, err := s.GetWorker(ctx, workergen.GetWorkerRequestObject{WorkerKey: "w"})
	if err != nil {
		t.Fatal(err)
	}
	want := `{"action":"BEFORE_DOWNLOAD","debug":true,"description":"d","enabled":true,` +
		`"filterCriteria":{"artifactFilterCriteria":{"anyLocal":false,"anyRemote":true,` +
		`"includePatterns":["**/*.jar"],"repoKeys":[]}},"key":"w",` +
		`"projectKey":"","properties":[{"key":"env","value":"prod"},{"key":"team","value":"build"}],` +
		`"secrets":[{"key":"token"}],"shared":true,"sourceCode":"export default 1"}`
	if doc := asJSON(t, got); doc != want {
		t.Fatalf("read\n%s\nwant\n%s", doc, want)
	}
	if strings.Contains(asJSON(t, got), "s3cret") {
		t.Fatal("a read returned a secret's value")
	}

	// A v1 update answers 200 and keeps what it does not send.
	update := decode[workergen.WorkerUpdateRequest](t, `{"key": "w", "action": "BEFORE_DOWNLOAD",
		"enabled": false, "filterCriteria": {}, "properties": [{"key": "env", "markedForRemoval": true}]}`)
	up, err := s.UpdateWorker(ctx, workergen.UpdateWorkerRequestObject{Body: update})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := up.(workergen.UpdateWorker200Response); !ok {
		t.Fatalf("update answered %T", up)
	}
	got, err = s.GetWorker(ctx, workergen.GetWorkerRequestObject{WorkerKey: "w"})
	if err != nil {
		t.Fatal(err)
	}
	w := workergen.Worker(got.(workergen.GetWorker200JSONResponse))
	if *w.Enabled || *w.Description != "d" || len(*w.Properties) != 1 || asJSON(t, w.FilterCriteria) != "{}" {
		t.Fatalf("after update %s", asJSON(t, w))
	}
}

// TestUnitDefinitionsV2AndList: the v2 operations take {application,
// name} and a version, answer 201 and 204, and the list wraps the scope's
// workers as {"workers": [...]}, filtered by action.
func TestUnitDefinitionsV2AndList(t *testing.T) {
	s := withDefinitions()
	ctx := admin(t.Context())
	create := decode[workergen.WorkerCreateRequestV2](t, `{
		"key": "sched", "action": {"application": "worker", "name": "SCHEDULED_EVENT"}, "enabled": true,
		"sourceCode": "export default 1", "projectKey": "",
		"filterCriteria": {"schedule": {"cron": "0 * * * *"}},
		"secrets": null, "version": {"versionNumber": "1.0.0", "commitSha": "abc", "description": "first"}
	}`)
	res, err := s.CreateWorkerV2(ctx, workergen.CreateWorkerV2RequestObject{Body: create})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := res.(workergen.CreateWorkerV2201Response); !ok {
		t.Fatalf("create answered %T", res)
	}
	if _, err := s.CreateWorkerV2(ctx, workergen.CreateWorkerV2RequestObject{Body: create}); err == nil ||
		!strings.Contains(err.Error(), "Worker 'sched' already exists") {
		t.Fatalf("duplicate = %v", err)
	} else {
		wantStatus(t, err, http.StatusBadRequest)
	}
	update := decode[workergen.WorkerUpdateRequestV2](t, `{"key": "sched",
		"action": {"application": "worker", "name": "SCHEDULED_EVENT"},
		"filterCriteria": {"schedule": {"cron": "*/5 * * * *", "timezone": "Europe/London"}}}`)
	up, err := s.UpdateWorkerV2(ctx, workergen.UpdateWorkerV2RequestObject{Body: update})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := up.(workergen.UpdateWorkerV2204Response); !ok {
		t.Fatalf("update answered %T", up)
	}
	wrong := decode[workergen.WorkerCreateRequestV2](t, `{"key": "x",
		"action": {"application": "artifactory", "name": "SCHEDULED_EVENT"}, "enabled": false,
		"sourceCode": "export default 1"}`)
	_, err = s.CreateWorkerV2(ctx, workergen.CreateWorkerV2RequestObject{Body: wrong})
	wantStatus(t, err, http.StatusBadRequest)
	if strings.HasPrefix(err.Error(), "invalid worker") {
		t.Errorf("the message keeps the sentinel's prefix: %q", err)
	}

	list, err := s.GetWorkers(ctx, workergen.GetWorkersRequestObject{})
	if err != nil {
		t.Fatal(err)
	}
	doc := asJSON(t, list)
	if !strings.HasPrefix(doc, `{"workers":[{"action":"SCHEDULED_EVENT",`) ||
		!strings.Contains(doc, `"filterCriteria":{"schedule":{"cron":"*/5 * * * *","timezone":"Europe/London"}}`) ||
		strings.Contains(doc, "version") || strings.Contains(doc, "1.0.0") {
		t.Fatalf("list %s", doc)
	}
	empty, err := s.GetWorkers(ctx, workergen.GetWorkersRequestObject{
		Params: workergen.GetWorkersParams{Action: ptr("BEFORE_DOWNLOAD")},
	})
	if err != nil || asJSON(t, empty) != `{"workers":[]}` {
		t.Fatalf("filtered list %s, %v", asJSON(t, empty), err)
	}
	_, err = s.GetWorkers(user(t.Context()), workergen.GetWorkersRequestObject{})
	wantStatus(t, err, http.StatusForbidden)

	del, err := s.DeleteWorker(ctx, workergen.DeleteWorkerRequestObject{WorkerKey: "sched"})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := del.(workergen.DeleteWorker204Response); !ok {
		t.Fatalf("delete answered %T", del)
	}
	_, err = s.DeleteWorker(ctx, workergen.DeleteWorkerRequestObject{WorkerKey: "sched"})
	wantStatus(t, err, http.StatusNotFound)
	_, err = s.GetWorker(ctx, workergen.GetWorkerRequestObject{WorkerKey: "sched"})
	wantStatus(t, err, http.StatusNotFound)
	if !strings.Contains(err.Error(), "Worker 'sched' not found") {
		t.Fatalf("404 says %q", err)
	}
}

// TestUnitDefinitionsProjects: the projectKey query reaches the service:
// a project administrator lists, reads and deletes their project's workers
// with it, and the update operations scope by the body's projectKey.
func TestUnitDefinitionsProjects(t *testing.T) {
	s := withDefinitions()
	pa := p1Admin(t.Context())
	project := ptr("p1")
	body := decode[workergen.WorkerCreateRequest](t, `{"key": "pw", "action": "AFTER_CREATE",
		"enabled": false, "sourceCode": "export default 1", "projectKey": "p1"}`)
	if _, err := s.CreateWorker(pa, workergen.CreateWorkerRequestObject{
		Body: body, Params: workergen.CreateWorkerParams{ProjectKey: project},
	}); err != nil {
		t.Fatal(err)
	}
	_, err := s.CreateWorker(pa, workergen.CreateWorkerRequestObject{
		Body: body, Params: workergen.CreateWorkerParams{ProjectKey: ptr("p2")},
	})
	wantStatus(t, err, http.StatusForbidden)
	list, err := s.GetWorkers(pa, workergen.GetWorkersRequestObject{
		Params: workergen.GetWorkersParams{ProjectKey: project},
	})
	if err != nil || len(list.(workergen.GetWorkers200JSONResponse).Workers) != 1 {
		t.Fatalf("list %v, %v", list, err)
	}
	got, err := s.GetWorker(pa, workergen.GetWorkerRequestObject{
		WorkerKey: "pw", Params: workergen.GetWorkerParams{ProjectKey: project},
	})
	if err != nil || *workergen.Worker(got.(workergen.GetWorker200JSONResponse)).ProjectKey != "p1" {
		t.Fatalf("get %v, %v", got, err)
	}
	_, err = s.UpdateWorker(pa, workergen.UpdateWorkerRequestObject{
		Body: &workergen.WorkerUpdateRequest{Key: "pw", Description: ptr("x")},
	})
	wantStatus(t, err, http.StatusForbidden)
	if _, err := s.UpdateWorkerV2(pa, workergen.UpdateWorkerV2RequestObject{
		Body: &workergen.WorkerUpdateRequestV2{Key: "pw", ProjectKey: project, SourceCode: ptr("SYNTAX")},
	}); err == nil || !strings.Contains(err.Error(), "1:1: unexpected SYNTAX") {
		t.Fatalf("uncompilable update = %v", err)
	}
	if _, err := s.DeleteWorker(pa, workergen.DeleteWorkerRequestObject{
		WorkerKey: "pw", Params: workergen.DeleteWorkerParams{ProjectKey: project},
	}); err != nil {
		t.Fatal(err)
	}
}

// TestUnitDefinitionsRepositoryCreateFilter: an enabled BEFORE_REPO_CREATE
// worker without a repository filter, which 7.x says it must have (#2301),
// answers 400 on every save operation, and nothing is stored or changed.
func TestUnitDefinitionsRepositoryCreateFilter(t *testing.T) {
	const message = "filterCriteria.artifactFilterCriteria is required for BEFORE_REPO_CREATE"
	s := withDefinitions()
	ctx := admin(t.Context())
	saved := decode[workergen.WorkerCreateRequest](t, `{"key": "kept", "action": "BEFORE_REPO_CREATE",
		"enabled": true, "sourceCode": "export default 1",
		"filterCriteria": {"artifactFilterCriteria": {"anyLocal": true}}}`)
	if _, err := s.CreateWorker(ctx, workergen.CreateWorkerRequestObject{Body: saved}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name string
		call func() error
	}{
		{"POST v1", func() error {
			_, err := s.CreateWorker(ctx, workergen.CreateWorkerRequestObject{
				Body: decode[workergen.WorkerCreateRequest](t, `{"key": "w", "action": "BEFORE_REPO_CREATE",
					"enabled": true, "sourceCode": "export default 1"}`),
			})
			return err
		}},
		{"POST v2", func() error {
			_, err := s.CreateWorkerV2(ctx, workergen.CreateWorkerV2RequestObject{
				Body: decode[workergen.WorkerCreateRequestV2](t, `{"key": "w",
					"action": {"application": "artifactory", "name": "BEFORE_REPO_CREATE"},
					"enabled": true, "sourceCode": "export default 1", "filterCriteria": {}}`),
			})
			return err
		}},
		{"PUT v1", func() error {
			_, err := s.UpdateWorker(ctx, workergen.UpdateWorkerRequestObject{
				Body: decode[workergen.WorkerUpdateRequest](t, `{"key": "kept", "action": "BEFORE_REPO_CREATE",
					"description": "changed", "filterCriteria": {}}`),
			})
			return err
		}},
		{"PUT v2", func() error {
			_, err := s.UpdateWorkerV2(ctx, workergen.UpdateWorkerV2RequestObject{
				Body: decode[workergen.WorkerUpdateRequestV2](t, `{"key": "kept",
					"action": {"application": "artifactory", "name": "BEFORE_REPO_CREATE"},
					"description": "changed", "filterCriteria": {}}`),
			})
			return err
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			err := c.call()
			wantStatus(t, err, http.StatusBadRequest)
			if err.Error() != message {
				t.Errorf("400 says %q, want %q", err, message)
			}
			if _, err := s.GetWorker(ctx, workergen.GetWorkerRequestObject{WorkerKey: "w"}); err == nil {
				t.Error("a refused worker was stored")
			}
			got, err := s.GetWorker(ctx, workergen.GetWorkerRequestObject{WorkerKey: "kept"})
			if err != nil {
				t.Fatal(err)
			}
			w := workergen.Worker(got.(workergen.GetWorker200JSONResponse))
			if w.Description != nil && *w.Description != "" ||
				asJSON(t, w.FilterCriteria) != `{"artifactFilterCriteria":{"anyLocal":true}}` {
				t.Errorf("a refused update changed the worker: %s", asJSON(t, w))
			}
		})
	}
}

// TestUnitDefinitionError: each service error reaches the wire with its
// status, and a fault the client cannot act on is a bare 500.
func TestUnitDefinitionError(t *testing.T) {
	ctx := t.Context()
	for _, c := range []struct {
		err     error
		status  int
		message string
	}{
		{kernel.ErrForbidden, http.StatusForbidden, ""},
		{errors.Join(model.ErrInvalidWorker, errors.New("x")), http.StatusBadRequest, ""},
		{kernel.ErrConflict, http.StatusBadRequest, "Worker 'w' already exists"},
		{kernel.ErrNotFound, http.StatusNotFound, "Worker 'w' not found"},
		{errors.New("disk on fire"), http.StatusInternalServerError, "internal error"},
	} {
		err := definitionError(ctx, "w", c.err)
		var typed *apierror.Error
		if !errors.As(err, &typed) || typed.Status != c.status ||
			(c.message != "" && err.Error() != c.message) {
			t.Errorf("definitionError(%v) = %v", c.err, err)
		}
	}
}
