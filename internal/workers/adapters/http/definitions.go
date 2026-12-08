package workershttp

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	workergen "github.com/weaveplatform/artifactweave/internal/platform/gen/worker"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/workers/core/definitions"
	"github.com/weaveplatform/artifactweave/internal/workers/core/model"
)

// The seven worker operations (API-03). Every answer the pinned clients
// read is fixed (baseline rule 4): v1 create 201 and update 200, v2 create
// 201 and update 204, all without a body; delete 204; get 404 when absent;
// a duplicate key 400. Errors use the Access envelope the /worker prefix
// selects, whose 404 has no key field, so `jf worker deploy` reads it as a
// worker that does not exist (cmd_worker_api.go FetchWorkerDetails).

// definitionsServed answers 501 unless the module serves definitions.
func (s WorkersAPI) definitionsServed() error {
	if err := s.served(); err != nil {
		return err
	}
	if s.Definitions == nil {
		return apierror.ErrNotImplemented
	}
	return nil
}

// definitionError maps a definitions error to its answer: a refusal of the
// definition 400 with its message, which names the field and never a
// secret's value; a key that exists 400, as the spec says; a worker that is
// not there 404. The typed 401 and 403 keep their status, and anything else
// is a server fault whose cause only the access log sees.
func definitionError(ctx context.Context, key string, err error) error {
	var typed *apierror.Error
	switch {
	case errors.As(err, &typed):
		return err
	case errors.Is(err, definitions.ErrInChain):
		return apierror.New(http.StatusConflict, definitions.ErrInChain.Msg)
	case errors.Is(err, model.ErrInvalidWorker):
		// The client is told what is wrong, not the sentinel or any context
		// a layer wrapped around it.
		msg := err.Error()
		if _, after, ok := strings.Cut(msg, model.ErrInvalidWorker.Error()+": "); ok {
			msg = after
		}
		return apierror.New(http.StatusBadRequest, msg)
	case errors.Is(err, kernel.ErrConflict):
		return apierror.New(http.StatusBadRequest, "Worker '"+key+"' already exists")
	case errors.Is(err, kernel.ErrNotFound):
		return apierror.New(http.StatusNotFound, "Worker '"+key+"' not found")
	default:
		httpkit.NoteCause(ctx, err)
		return apierror.New(http.StatusInternalServerError, "internal error")
	}
}

// GetWorkers lists one scope's workers, wrapped as {"workers": [...]}
// (baseline rule 3).
func (s WorkersAPI) GetWorkers(
	ctx context.Context,
	req workergen.GetWorkersRequestObject,
) (workergen.GetWorkersResponseObject, error) {
	if err := s.definitionsServed(); err != nil {
		return nil, err
	}
	list, err := s.Definitions.List(ctx, httpkit.Deref(req.Params.Action), httpkit.Deref(req.Params.ProjectKey))
	if err != nil {
		return nil, definitionError(ctx, "", err)
	}
	out := workergen.GetWorkers200JSONResponse{Workers: make([]workergen.Worker, 0, len(list))}
	for _, d := range list {
		out.Workers = append(out.Workers, workerOut(d))
	}
	return out, nil
}

// GetWorker returns one worker, without its secrets' values or its version.
func (s WorkersAPI) GetWorker(
	ctx context.Context,
	req workergen.GetWorkerRequestObject,
) (workergen.GetWorkerResponseObject, error) {
	if err := s.definitionsServed(); err != nil {
		return nil, err
	}
	d, err := s.Definitions.Get(ctx, req.WorkerKey, httpkit.Deref(req.Params.ProjectKey))
	if err != nil {
		return nil, definitionError(ctx, req.WorkerKey, err)
	}
	return workergen.GetWorker200JSONResponse(workerOut(d)), nil
}

// DeleteWorker removes a worker; one that belongs to a Chain is 409,
// "Worker belongs to a Chain" (deleteworker.md).
func (s WorkersAPI) DeleteWorker(
	ctx context.Context,
	req workergen.DeleteWorkerRequestObject,
) (workergen.DeleteWorkerResponseObject, error) {
	if err := s.definitionsServed(); err != nil {
		return nil, err
	}
	if err := s.Definitions.Delete(ctx, req.WorkerKey, httpkit.Deref(req.Params.ProjectKey)); err != nil {
		return nil, definitionError(ctx, req.WorkerKey, err)
	}
	return workergen.DeleteWorker204Response{}, nil
}

// CreateWorker saves a v1 definition, whose action is a name.
func (s WorkersAPI) CreateWorker(
	ctx context.Context,
	req workergen.CreateWorkerRequestObject,
) (workergen.CreateWorkerResponseObject, error) {
	if err := s.definitionsServed(); err != nil {
		return nil, err
	}
	b := req.Body
	in := definitions.Save{
		Key: b.Key, Action: httpkit.PtrTo(string(b.Action)), Description: b.Description,
		Enabled: httpkit.PtrTo(b.Enabled), Debug: b.Debug, Shared: b.Shared,
		SourceCode: httpkit.PtrTo(b.SourceCode), Filter: filterIn(b.FilterCriteria),
		Secrets: secretsIn(b.Secrets), Properties: propertiesIn(b.Properties), ProjectKey: b.ProjectKey,
		QueryProject: httpkit.Deref(req.Params.ProjectKey),
	}
	if err := s.Definitions.Create(ctx, in); err != nil {
		return nil, definitionError(ctx, b.Key, err)
	}
	return workergen.CreateWorker201Response{}, nil
}

// UpdateWorker changes a worker from a v1 definition.
func (s WorkersAPI) UpdateWorker(
	ctx context.Context,
	req workergen.UpdateWorkerRequestObject,
) (workergen.UpdateWorkerResponseObject, error) {
	if err := s.definitionsServed(); err != nil {
		return nil, err
	}
	b := req.Body
	in := definitions.Save{
		Key: b.Key, Description: b.Description, Enabled: b.Enabled, Debug: b.Debug, Shared: b.Shared,
		SourceCode: b.SourceCode, Filter: filterIn(b.FilterCriteria), Secrets: secretsIn(b.Secrets),
		Properties: propertiesIn(b.Properties), ProjectKey: b.ProjectKey,
	}
	if b.Action != nil {
		in.Action = httpkit.PtrTo(string(*b.Action))
	}
	if err := s.Definitions.Update(ctx, in); err != nil {
		return nil, definitionError(ctx, b.Key, err)
	}
	return workergen.UpdateWorker200Response{}, nil
}

// CreateWorkerV2 saves a v2 definition: the action is {application, name},
// and the application must be the catalogue's for it.
func (s WorkersAPI) CreateWorkerV2(
	ctx context.Context,
	req workergen.CreateWorkerV2RequestObject,
) (workergen.CreateWorkerV2ResponseObject, error) {
	if err := s.definitionsServed(); err != nil {
		return nil, err
	}
	b := req.Body
	in := definitions.Save{
		Key: b.Key, Action: httpkit.PtrTo(string(b.Action.Name)),
		Application: httpkit.PtrTo(string(b.Action.Application)), Description: b.Description,
		Enabled: httpkit.PtrTo(b.Enabled), Debug: b.Debug, SourceCode: httpkit.PtrTo(b.SourceCode),
		Filter: filterIn(b.FilterCriteria), Secrets: secretsIn(b.Secrets),
		Properties: propertiesIn(b.Properties), ProjectKey: b.ProjectKey, Version: versionIn(b.Version),
		QueryProject: httpkit.Deref(req.Params.ProjectKey),
	}
	if err := s.Definitions.Create(ctx, in); err != nil {
		return nil, definitionError(ctx, b.Key, err)
	}
	return workergen.CreateWorkerV2201Response{}, nil
}

// UpdateWorkerV2 changes a worker from a v2 definition.
func (s WorkersAPI) UpdateWorkerV2(
	ctx context.Context,
	req workergen.UpdateWorkerV2RequestObject,
) (workergen.UpdateWorkerV2ResponseObject, error) {
	if err := s.definitionsServed(); err != nil {
		return nil, err
	}
	b := req.Body
	in := definitions.Save{
		Key: b.Key, Description: b.Description, Enabled: b.Enabled, Debug: b.Debug,
		SourceCode: b.SourceCode, Filter: filterIn(b.FilterCriteria), Secrets: secretsIn(b.Secrets),
		Properties: propertiesIn(b.Properties), ProjectKey: b.ProjectKey, Version: versionIn(b.Version),
	}
	if a := b.Action; a != nil {
		in.Action, in.Application = httpkit.PtrTo(string(a.Name)), httpkit.PtrTo(string(a.Application))
	}
	if err := s.Definitions.Update(ctx, in); err != nil {
		return nil, definitionError(ctx, b.Key, err)
	}
	return workergen.UpdateWorkerV2204Response{}, nil
}

// list keeps a list's three states: nil when it was not sent, and a
// non-nil slice, empty included, when it was.
func list(p *[]string) []string {
	if p == nil {
		return nil
	}
	return append([]string{}, *p...)
}

// listOut is list's inverse: an absent list stays absent and an empty one
// is sent as [].
func listOut(l []string) *[]string {
	if l == nil {
		return nil
	}
	return &l
}

func filterIn(f *workergen.WorkerFilterCriteria) *definitions.Filter {
	if f == nil {
		return nil
	}
	out := &definitions.Filter{}
	if a := f.ArtifactFilterCriteria; a != nil {
		out.Artifact = model.WorkerFilter{
			Present: true, RepoKeys: list(a.RepoKeys), IncludePatterns: list(a.IncludePatterns),
			ExcludePatterns: list(a.ExcludePatterns), AnyLocal: a.AnyLocal, AnyRemote: a.AnyRemote,
			AnyFederated: a.AnyFederated,
		}
	}
	if sc := f.Schedule; sc != nil {
		out.Schedule = &model.Schedule{Cron: sc.Cron, Timezone: httpkit.Deref(sc.Timezone)}
	}
	return out
}

// filterOut is the stored filter as sent; a worker saved without one reads
// back an empty object, which the Terraform provider expects.
func filterOut(w model.Worker) *workergen.WorkerFilterCriteria {
	out := &workergen.WorkerFilterCriteria{}
	if f := w.Filter; f.Present {
		// The generated member is an anonymous struct, so its type, tags
		// included, is spelled out to assign it.
		out.ArtifactFilterCriteria = &struct {
			AnyFederated    *bool     `json:"anyFederated,omitempty"`    //nolint:tagliatelle // the generated type's names
			AnyLocal        *bool     `json:"anyLocal,omitempty"`        //nolint:tagliatelle // the generated type's names
			AnyRemote       *bool     `json:"anyRemote,omitempty"`       //nolint:tagliatelle // the generated type's names
			ExcludePatterns *[]string `json:"excludePatterns,omitempty"` //nolint:tagliatelle // the generated type's names
			IncludePatterns *[]string `json:"includePatterns,omitempty"` //nolint:tagliatelle // the generated type's names
			RepoKeys        *[]string `json:"repoKeys,omitempty"`        //nolint:tagliatelle // the generated type's names
		}{
			AnyFederated: f.AnyFederated, AnyLocal: f.AnyLocal, AnyRemote: f.AnyRemote,
			ExcludePatterns: listOut(f.ExcludePatterns), IncludePatterns: listOut(f.IncludePatterns),
			RepoKeys: listOut(f.RepoKeys),
		}
	}
	if sc := w.Schedule; sc != nil {
		out.Schedule = &struct {
			Cron     string  `json:"cron"`
			Timezone *string `json:"timezone,omitempty"`
		}{Cron: sc.Cron, Timezone: httpkit.PtrTo(sc.Timezone)}
	}
	return out
}

func secretsIn(p *[]workergen.WorkerSecret) []definitions.Entry {
	if p == nil {
		return nil
	}
	out := make([]definitions.Entry, 0, len(*p))
	for _, e := range *p {
		out = append(out, definitions.Entry{Key: e.Key, Value: e.Value, Remove: httpkit.Deref(e.MarkedForRemoval)})
	}
	return out
}

func propertiesIn(p *[]workergen.WorkerProperty) []definitions.Entry {
	if p == nil {
		return nil
	}
	out := make([]definitions.Entry, 0, len(*p))
	for _, e := range *p {
		out = append(out, definitions.Entry{Key: e.Key, Value: e.Value, Remove: httpkit.Deref(e.MarkedForRemoval)})
	}
	return out
}

func versionIn(v *workergen.WorkerVersion) *model.WorkerVersion {
	if v == nil {
		return nil
	}
	return &model.WorkerVersion{
		Number: httpkit.Deref(v.VersionNumber), CommitSha: httpkit.Deref(v.CommitSha),
		Description: httpkit.Deref(v.Description),
	}
}

// workerOut is a stored worker on the wire: every field the clients read
// back, the secrets as keys alone, chainKey only for a Chain's member, as
// "if any" reads (getworker.md), and no version, which v1 does not return
// [I].
func workerOut(d definitions.Definition) workergen.Worker {
	var chain *string
	if d.ChainKey != "" {
		chain = httpkit.PtrTo(d.ChainKey)
	}
	secrets := make([]workergen.WorkerSecret, 0, len(d.SecretKeys))
	for _, k := range d.SecretKeys {
		secrets = append(secrets, workergen.WorkerSecret{Key: k})
	}
	props := make([]workergen.WorkerProperty, 0, len(d.Properties))
	for _, k := range slices.Sorted(maps.Keys(d.Properties)) {
		props = append(props, workergen.WorkerProperty{Key: k, Value: httpkit.PtrTo(d.Properties[k])})
	}
	return workergen.Worker{
		Key: httpkit.PtrTo(d.Key), Description: httpkit.PtrTo(d.Description), Enabled: httpkit.PtrTo(d.Enabled),
		Debug: httpkit.PtrTo(d.Debug), SourceCode: httpkit.PtrTo(d.SourceCode),
		Action: httpkit.PtrTo(string(d.Action)), FilterCriteria: filterOut(d.Worker), Secrets: &secrets,
		Properties: &props, ProjectKey: httpkit.PtrTo(d.ProjectKey), Shared: httpkit.PtrTo(d.Shared),
		ChainKey: chain,
	}
}
