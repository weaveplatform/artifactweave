package workershttp

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	workergen "github.com/weaveplatform/artifactweave/internal/platform/gen/worker"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/workers/core/model"
	"github.com/weaveplatform/artifactweave/internal/workers/core/runs"
)

// logsField is where a test sent with debug=true carries its console
// lines in the result [I]: JFrog's result admits additional properties and
// names none.
const logsField = "logs"

// ExecuteWorkerTestGeneric runs unsaved code with the given action and
// input, for a platform administrator.
func (s WorkersAPI) ExecuteWorkerTestGeneric(
	ctx context.Context,
	req workergen.ExecuteWorkerTestGenericRequestObject,
) (workergen.ExecuteWorkerTestGenericResponseObject, error) {
	if err := s.runsServed(); err != nil {
		return nil, err
	}
	in, err := testIn(req.Body, "", "", "", httpkit.Deref(req.Params.Debug))
	if err != nil {
		return nil, err
	}
	res, err := s.Runs.Test(ctx, in)
	if err != nil {
		return nil, runError(ctx, err)
	}
	return workergen.ExecuteWorkerTestGeneric200JSONResponse(testResult(res)), nil
}

// ExecuteWorkerTest runs code as the worker the path names, or as unsaved
// code when no worker has that key.
func (s WorkersAPI) ExecuteWorkerTest(
	ctx context.Context,
	req workergen.ExecuteWorkerTestRequestObject,
) (workergen.ExecuteWorkerTestResponseObject, error) {
	if err := s.runsServed(); err != nil {
		return nil, err
	}
	in, err := testIn(req.Body, req.WorkerKey, httpkit.Deref(req.Params.ProjectKey), "", httpkit.Deref(req.Params.Debug))
	if err != nil {
		return nil, err
	}
	res, err := s.Runs.Test(ctx, in)
	if err != nil {
		return nil, runError(ctx, err)
	}
	return workergen.ExecuteWorkerTest200JSONResponse(testResult(res)), nil
}

// ExecuteWorkerTestV2 is ExecuteWorkerTest with the action named as
// {application, name} [J].
func (s WorkersAPI) ExecuteWorkerTestV2(
	ctx context.Context,
	req workergen.ExecuteWorkerTestV2RequestObject,
) (workergen.ExecuteWorkerTestV2ResponseObject, error) {
	if err := s.runsServed(); err != nil {
		return nil, err
	}
	var v1 *workergen.WorkerTestRequest
	application := ""
	if b := req.Body; b != nil {
		v1 = &workergen.WorkerTestRequest{
			Action: string(b.Action.Name), Code: b.Code, Data: b.Data,
			StagedSecrets: b.StagedSecrets, StagedProperties: b.StagedProperties,
		}
		application = string(b.Action.Application)
	}
	in, err := testIn(v1, req.WorkerKey, httpkit.Deref(req.Params.ProjectKey), application, httpkit.Deref(req.Params.Debug))
	if err != nil {
		return nil, err
	}
	res, err := s.Runs.Test(ctx, in)
	if err != nil {
		return nil, runError(ctx, err)
	}
	return workergen.ExecuteWorkerTestV2200JSONResponse(testResult(res)), nil
}

// testIn is a test request as the service takes it. A body whose data is
// absent or null leaves Data nil, which the service refuses.
func testIn(b *workergen.WorkerTestRequest, key, project, application string, debug bool) (runs.TestRequest, error) {
	in := runs.TestRequest{Key: key, Project: project, Application: application, Debug: debug}
	if b == nil {
		return in, nil
	}
	in.Action, in.Code, in.Chain = b.Action, b.Code, b.ChainKey
	in.StagedSecrets, in.StagedProperties = secretsIn(b.StagedSecrets), propertiesIn(b.StagedProperties)
	if b.Data != nil {
		data, err := json.Marshal(b.Data)
		if err != nil {
			return in, apierror.New(http.StatusBadRequest, "data is not a JSON object")
		}
		in.Data = data
	}
	return in, nil
}

// testResult is a test's outcome keyed by its action in lower camel case,
// an alias under its canonical name's key: a success as executionResult,
// a script error with STATUS_FAIL and its errorCode and message, and the
// console lines when the test asked for them.
func testResult(res runs.TestResult) workergen.WorkerTestResult {
	out := res.Outcome
	r := executionResult(out)
	if out.Failed() {
		r = workergen.WorkerExecutionResult{
			ExecutionStatus: httpkit.PtrTo(model.StatusFailure),
			ErrorCode:       httpkit.PtrTo(workergen.WorkerExecutionResultErrorCode(out.ErrorCode)),
			ErrorMessage:    httpkit.PtrTo(out.ErrorMessage),
		}
	}
	if out.Logs != nil {
		r.AdditionalProperties = map[string]any{logsField: out.Logs}
	}
	return workergen.WorkerTestResult{resultKey(res.Action.Name): r}
}

// resultKey is the key a test result answers action under: its name in
// lower camel case, BEFORE_DOWNLOAD as beforeDownload [D].
func resultKey(action string) string {
	var b strings.Builder
	for i, word := range strings.Split(strings.ToLower(action), "_") {
		if i > 0 && word != "" {
			word = strings.ToUpper(word[:1]) + word[1:]
		}
		b.WriteString(word)
	}
	return b.String()
}
