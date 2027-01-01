package releaseshttp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/api/accessapitest"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	lifecyclegen "github.com/weaveplatform/artifactweave/internal/platform/gen/lifecycle"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/releases/core/bundlev2"
	"github.com/weaveplatform/artifactweave/internal/releases/core/lifecycle"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/port"
)

// promotionItems is the artifacts module as a promotion uses it: what each
// path holds, by "<repository>/<path>".
type promotionItems struct {
	artifactsapi.BundleItems
	files  map[string]string
	pruned []string
}

func (p *promotionItems) Put(_ context.Context, in artifactsapi.BundlePut) error {
	p.files[in.Repository+"/"+in.Path] = in.SHA256
	return nil
}

func (p *promotionItems) SHA256(_ context.Context, repository, path string) (string, error) {
	sha, ok := p.files[repository+"/"+path]
	if !ok {
		return "", kernel.ErrNotFound
	}
	return sha, nil
}

func (p *promotionItems) SetProperties(context.Context, string, string, map[string][]string) error {
	return nil
}

func (p *promotionItems) Delete(_ context.Context, repository, path string) error {
	delete(p.files, repository+"/"+path)
	return nil
}

func (p *promotionItems) PruneFolder(_ context.Context, repository, path string) error {
	p.pruned = append(p.pruned, repository+"/"+path)
	return nil
}

// promotionStages is one lifecycle for every project: DEV, then PROD.
type promotionStages struct{ accessapi.Stages }

func (promotionStages) Lifecycle(context.Context, string) (accessapi.Lifecycle, error) {
	return accessapi.Lifecycle{ReleaseStage: "PROD", PromoteStages: []string{"DEV"}}, nil
}

// promotionRepositories is a generic repository at each stage.
type promotionRepositories struct{}

func (promotionRepositories) List(context.Context, artifactsapi.RepoFilter) ([]repo.Config, error) {
	return []repo.Config{
		{Key: "dev-local", Class: repo.Local, PackageType: repo.Generic, Environments: []string{"DEV"}},
		{Key: "prod-local", Class: repo.Local, PackageType: repo.Generic, Environments: []string{"PROD"}},
	}, nil
}

// noKeys holds no key pair, so every promotion is of the default one.
type noKeys struct{}

func (noKeys) Keypair(context.Context, string) (accessapi.Keypair, error) {
	return accessapi.Keypair{}, kernel.ErrNotFound
}

func (noKeys) Certificate(context.Context, string) (accessapi.Certificate, error) {
	return accessapi.Certificate{}, kernel.ErrNotFound
}

// brokenPromotions fails the reads a test names: "List", "Get", "Files" and
// "Protecting" of the promotions, and "Versions" for the list of versions.
type brokenPromotions struct {
	port.Store
	fail map[string]bool
}

func (s *brokenPromotions) hit(read string) error {
	if s.fail[read] {
		return fmt.Errorf("%s: %w", read, errStore)
	}
	return nil
}

func (s *brokenPromotions) Promotions() port.PromotionStore {
	return brokenPromotionStore{s.Store.Promotions(), s}
}

func (s *brokenPromotions) Versions() port.VersionStore {
	return brokenVersionList{s.Store.Versions(), s}
}

type brokenPromotionStore struct {
	port.PromotionStore
	s *brokenPromotions
}

func (p brokenPromotionStore) List(ctx context.Context, q port.PromotionQuery) ([]model.Promotion, int, error) {
	if err := p.s.hit("List"); err != nil {
		return nil, 0, err
	}
	return p.PromotionStore.List(ctx, q) //nolint:wrapcheck // the store's own error
}

func (p brokenPromotionStore) Get(ctx context.Context, k model.VersionKey, created time.Time) (model.Promotion, error) {
	if err := p.s.hit("Get"); err != nil {
		return model.Promotion{}, err
	}
	return p.PromotionStore.Get(ctx, k, created) //nolint:wrapcheck // the store's own error
}

func (p brokenPromotionStore) Files(
	ctx context.Context, k model.VersionKey, created time.Time, w port.Window,
) ([]model.PromotedFile, int, error) {
	if err := p.s.hit("Files"); err != nil {
		return nil, 0, err
	}
	return p.PromotionStore.Files(ctx, k, created, w) //nolint:wrapcheck // the store's own error
}

func (p brokenPromotionStore) Protecting(ctx context.Context, repository, path string) ([]model.Promotion, error) {
	if err := p.s.hit("Protecting"); err != nil {
		return nil, err
	}
	return p.PromotionStore.Protecting(ctx, repository, path) //nolint:wrapcheck // the store's own error
}

type brokenVersionList struct {
	port.VersionStore
	s *brokenPromotions
}

func (v brokenVersionList) List(ctx context.Context, q port.VersionQuery) ([]model.Version, int, error) {
	if err := v.s.hit("Versions"); err != nil {
		return nil, 0, err
	}
	return v.VersionStore.List(ctx, q) //nolint:wrapcheck // the store's own error
}

// promotionWorld is the handlers over a promotion service that works: a
// memory store that holds app 1.0.0, COMPLETED with one generic file, a
// clock the test moves, and the fakes above.
type promotionWorld struct {
	api   LifecycleAPI
	store *brokenPromotions
	items *promotionItems
	clock time.Time
}

var promotionKey = model.VersionKey{Repository: model.DefaultRepository, Name: "app", Version: "1.0.0"}

func newPromotions(t *testing.T) *promotionWorld {
	t.Helper()
	api, raw, ports := newBundles(t)
	w := &promotionWorld{
		store: &brokenPromotions{Store: raw, fail: map[string]bool{}},
		items: &promotionItems{files: map[string]string{}},
		clock: time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC),
	}
	promoter := lifecycle.Promoter{
		Store: w.store, Items: w.items, Stages: promotionStages{}, Repositories: promotionRepositories{},
	}
	api.Promotions = &lifecycle.Service{
		Store: w.store, Items: w.items, Authority: api.Authority, Stages: promotionStages{},
		Repositories: promotionRepositories{}, Signer: bundlev2.Signer{Keys: noKeys{}}, Work: ports,
		Promoter: promoter, InstanceID: "jfrt@unit", Now: func() time.Time { return w.clock },
	}
	w.api = api
	created := w.clock.Add(-time.Hour)
	if err := raw.Versions().Create(t.Context(), model.Version{
		Key: promotionKey, Origin: model.BundleSource, Status: model.VersionCompleted, ServiceID: "jfrt@unit",
		CreatedBy: "admin", Created: created, Updated: created, ArtifactCount: 1, ReleaseStatus: model.PreRelease,
	}); err != nil {
		t.Fatal(err)
	}
	if err := raw.VersionFiles().Add(t.Context(), promotionKey, []model.VersionFile{{
		PackageType: "generic", Path: "x/f.txt", SourceRepository: "libs-local", SHA256: "one", Size: 3, Role: "STANDALONE",
	}}); err != nil {
		t.Fatal(err)
	}
	return w
}

// promote is a promotion of the world's version with body and params.
func promote(t *testing.T, body string, params lifecyclegen.CreatePromotionParams) lifecyclegen.CreatePromotionRequestObject {
	t.Helper()
	var decoded lifecyclegen.CreatePromotionJSONRequestBody
	if err := json.Unmarshal([]byte(body), &decoded); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	return lifecyclegen.CreatePromotionRequestObject{Name: "app", Version: "1.0.0", Params: params, Body: &decoded}
}

// promoted promotes the world's version to stage a second later than the
// last, waiting for it, and returns its creation time in milliseconds.
func (w *promotionWorld) promoted(t *testing.T, stage string) int64 {
	t.Helper()
	w.clock = w.clock.Add(time.Second)
	wait := false
	_, err := w.api.CreatePromotion(adminCaller(t), promote(t, `{"stage":"`+stage+`"}`, lifecyclegen.CreatePromotionParams{Async: &wait}))
	if err != nil {
		t.Fatalf("promote to %s: %v", stage, err)
	}
	return w.clock.UnixMilli()
}

// visitor is a generated answer, which writes itself.
type visitor func(http.ResponseWriter) error

// answered is the status and the JSON body of a generated answer.
func answered(t *testing.T, visit visitor) (int, map[string]any) {
	t.Helper()
	rec := httptest.NewRecorder()
	if err := visit(rec); err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode %s: %v", rec.Body, err)
	}
	return rec.Code, body
}

func wire(at time.Time) string { return at.UTC().Format("2006-01-02T15:04:05.000Z") }

// TestUnitLifecyclePromotionsWithoutService: each operation of PRO-01 is
// still not implemented in a process that has no promotion service.
func TestUnitLifecyclePromotionsWithoutService(t *testing.T) {
	ctx := adminCaller(t)
	var api LifecycleAPI
	for name, call := range map[string]func() error{
		"promote": func() error {
			_, err := api.CreatePromotion(ctx, lifecyclegen.CreatePromotionRequestObject{})
			return err
		},
		"the promotions of a name": func() error {
			_, err := api.GetPromotions(ctx, lifecyclegen.GetPromotionsRequestObject{})
			return err
		},
		"the promotions of a version": func() error {
			_, err := api.GetPromotionsByVersion(ctx, lifecyclegen.GetPromotionsByVersionRequestObject{})
			return err
		},
		"a promotion": func() error {
			_, err := api.GetPromotionDetails(ctx, lifecyclegen.GetPromotionDetailsRequestObject{})
			return err
		},
		"a promotion's status": func() error {
			_, err := api.GetPromotionStatus(ctx, lifecyclegen.GetPromotionStatusRequestObject{})
			return err
		},
		"the versions at a stage": func() error {
			_, err := api.GetBundlesByEnvironment(ctx, lifecyclegen.GetBundlesByEnvironmentRequestObject{})
			return err
		},
	} {
		if err := call(); !errors.Is(err, apierror.ErrNotImplemented) {
			t.Errorf("%s without a service: %v", name, err)
		}
	}
	rec := httptest.NewRecorder()
	api.GetPromotionsByArtifact(rec, httptest.NewRequest(http.MethodGet, promotionPrefix+"libs-local/a.txt", nil))
	if rec.Code != http.StatusNotImplemented {
		t.Errorf("the promotions at a path without a service: %d %s", rec.Code, rec.Body)
	}
}

// TestUnitLifecyclePromoteForm: each refusal of a promotion's form has its
// status and text and comes before the service is reached, in the order a
// client sees them; and each form a request may have reaches the service
// as it was sent.
func TestUnitLifecyclePromoteForm(t *testing.T) {
	type params = lifecyclegen.CreatePromotionParams
	operation := func(s string) params {
		op := lifecyclegen.CreatePromotionParamsOperation(s)
		return params{Operation: &op}
	}
	var api LifecycleAPI
	for name, c := range map[string]struct {
		body   string
		params params
		text   string
	}{
		"an operation that is none":        {`{"stage":"DEV"}`, operation("link"), "Invalid promotion operation type: link"},
		"an operation in capitals":         {`{"stage":"DEV"}`, operation("COPY"), "Invalid promotion operation type: COPY"},
		"the operation before the stage":   {`{}`, operation("link"), "Invalid promotion operation type: link"},
		"an authorisation that is none":    {`{"stage":"DEV","promotion_authorization_type":"mine"}`, params{}, "Bad request: [`Supported value for 'promotionAuthorizationType' are: {undefined, app_trust_authorized_promotion}`]"},
		"the authorisation before a stage": {`{"promotion_authorization_type":"mine"}`, params{}, "Bad request: [`Supported value for 'promotionAuthorizationType' are: {undefined, app_trust_authorized_promotion}`]"},
		"an AppTrust authorisation":        {`{"stage":"DEV","promotion_authorization_type":"app_trust_authorized_promotion"}`, params{}, "AppTrust authorized promotions are not supported yet (planned for P25)"},
		"no stage":                         {`{}`, params{}, "Parameter stage must be provided"},
		"an empty stage":                   {`{"stage":"","environment":""}`, params{}, "Parameter stage must be provided"},
	} {
		_, err := api.promoteRequest(promote(t, c.body, c.params))
		var typed *apierror.Error
		if !errors.As(err, &typed) || typed.Status != http.StatusBadRequest || typed.Message != c.text {
			t.Errorf("%s: %v, want 400 %q", name, err, c.text)
		}
	}
	if _, err := api.promoteRequest(lifecyclegen.CreatePromotionRequestObject{Name: "app", Version: "1.0.0"}); !errors.Is(err, errMalformedJSON) {
		t.Errorf("a promotion without a body: %v", err)
	}

	yes, no := true, false
	str := func(s string) *string { return &s }
	plain := lifecycle.PromoteRequest{Key: promotionKey, Stage: "DEV", Operation: model.PromotionCopy}
	with := func(change func(*lifecycle.PromoteRequest)) lifecycle.PromoteRequest {
		r := plain
		change(&r)
		return r
	}
	move, empty := operation("move"), operation("")
	for name, c := range map[string]struct {
		body   string
		params params
		want   lifecycle.PromoteRequest
	}{
		"a stage":                       {`{"stage":"DEV"}`, params{}, plain},
		"an environment":                {`{"environment":"DEV"}`, params{}, plain},
		"both, the stage winning":       {`{"stage":"DEV","environment":"QA"}`, params{}, plain},
		"an empty stage beside one":     {`{"stage":"","environment":"DEV"}`, params{}, plain},
		"an operation left empty":       {`{"stage":"DEV"}`, empty, plain},
		"a move":                        {`{"stage":"DEV"}`, move, with(func(r *lifecycle.PromoteRequest) { r.Operation = model.PromotionMove })},
		"waiting":                       {`{"stage":"DEV"}`, params{Async: &no}, with(func(r *lifecycle.PromoteRequest) { r.Sync = true })},
		"not waiting":                   {`{"stage":"DEV"}`, params{Async: &yes}, plain},
		"the authorisation JFrog names": {`{"stage":"DEV","promotion_authorization_type":"undefined"}`, params{}, plain},
		"a project": {`{"stage":"DEV"}`, params{Project: str("alpha")}, with(func(r *lifecycle.PromoteRequest) {
			r.Key.Repository = "alpha-release-bundles-v2"
		})},
		"a repository over a project": {`{"stage":"DEV"}`, params{Project: str("alpha"), RepositoryKey: str("beta-release-bundles-v2")}, with(func(r *lifecycle.PromoteRequest) {
			r.Key.Repository = "beta-release-bundles-v2"
		})},
		"a key pair": {`{"stage":"DEV"}`, params{XJFrogSigningKeyName: str("release")}, with(func(r *lifecycle.PromoteRequest) {
			r.KeyName = "release"
		})},
		// A strategy is not judged here: the service refuses one that is
		// none, with a record.
		"every member": {
			`{"stage":"DEV","overwrite_strategy":"sometimes","included_repository_keys":["a"],` +
				`"excluded_repository_keys":["b","c"],"included_source_paths":["x/**"],"excluded_source_paths":["**/*.md"],` +
				`"artifact_additional_properties":[{"key":"k","values":["1","2"]},{"key":"empty"}]}`,
			params{},
			with(func(r *lifecycle.PromoteRequest) {
				r.OverwriteStrategy = "sometimes"
				r.IncludedRepositories, r.ExcludedRepositories = []string{"a"}, []string{"b", "c"}
				r.IncludedSourcePaths, r.ExcludedSourcePaths = []string{"x/**"}, []string{"**/*.md"}
				r.Properties = []model.Property{{Key: "k", Values: []string{"1", "2"}}, {Key: "empty"}}
			}),
		},
	} {
		got, err := api.promoteRequest(promote(t, c.body, c.params))
		if err != nil || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %+v, %v, want %+v", name, got, err, c.want)
		}
	}
}

// TestUnitLifecyclePromoteAnswers: a promotion that waits answers 201 and
// one that does not 200, both with the captured body, in which every
// member is present. A refusal of the service keeps its status and text; a
// missing permission is 401 without a user; a fault is a server error that
// names no cause.
func TestUnitLifecyclePromoteAnswers(t *testing.T) {
	w := newPromotions(t)
	ctx := adminCaller(t)
	yes, no := true, false
	body := func(source string, created time.Time, included, excluded, properties []any) map[string]any {
		return map[string]any{
			"repository_key": "release-bundles-v2", "release_bundle_name": "app", "release_bundle_version": "1.0.0",
			"environment": "DEV", "stage": "DEV", "included_repository_keys": included, "excluded_repository_keys": excluded,
			"artifact_additional_properties": properties, "created": wire(created), "created_millis": float64(created.UnixMilli()),
			"source_environment": source,
		}
	}
	got, err := w.api.CreatePromotion(ctx, promote(t, `{"stage":"DEV"}`, lifecyclegen.CreatePromotionParams{Async: &no}))
	if err != nil {
		t.Fatal(err)
	}
	status, answer := answered(t, got.VisitCreatePromotionResponse)
	if want := body("", w.clock, []any{"dev-local"}, []any{}, []any{}); status != http.StatusCreated || !reflect.DeepEqual(answer, want) {
		t.Fatalf("a promotion that waits: %d %v, want 201 %v", status, answer, want)
	}
	if w.items.files["dev-local/x/f.txt"] != "one" {
		t.Fatalf("after a promotion that waits the target holds %v", w.items.files)
	}

	w.clock = w.clock.Add(time.Minute)
	for name, params := range map[string]lifecyclegen.CreatePromotionParams{
		"async left out": {}, "async=true": {Async: &yes},
	} {
		got, err = w.api.CreatePromotion(ctx, promote(t,
			`{"environment":"DEV","excluded_repository_keys":["nowhere"],"artifact_additional_properties":[{"key":"k","values":["v"]}]}`, params))
		if err != nil {
			t.Fatal(err)
		}
		status, answer = answered(t, got.VisitCreatePromotionResponse)
		want := body("DEV", w.clock, []any{"dev-local"}, []any{"nowhere"},
			[]any{map[string]any{"key": "k", "values": []any{"v"}}})
		if status != http.StatusOK || !reflect.DeepEqual(answer, want) {
			t.Fatalf("a promotion with %s: %d %v, want 200 %v", name, status, answer, want)
		}
		w.clock = w.clock.Add(time.Minute)
	}

	_, err = w.api.CreatePromotion(ctx, promote(t, `{"stage":"QA"}`, lifecyclegen.CreatePromotionParams{}))
	wantAnswer(t, err, http.StatusBadRequest, "Stage: QA is not a part of project: default lifecycle")
	_, err = w.api.CreatePromotion(ctx, promote(t, `{"stage":"DEV","overwrite_strategy":"sometimes"}`, lifecyclegen.CreatePromotionParams{}))
	wantAnswer(t, err, http.StatusBadRequest, "Invalid promotion overwrite strategy type was provided: sometimes")
	request := promote(t, `{"stage":"DEV"}`, lifecyclegen.CreatePromotionParams{})
	request.Version = "9"
	_, err = w.api.CreatePromotion(ctx, request)
	wantAnswer(t, err, http.StatusNotFound, "Record not found, repository: release-bundles-v2, name: app, version: 9")

	// The same refusal for a version that exists and one that does not.
	nobody := accessapi.WithCaller(t.Context(), kernel.Principal{Name: "bob"}, &accessapitest.Decider{})
	for _, version := range []string{"1.0.0", "9"} {
		request.Version = version
		_, err = w.api.CreatePromotion(nobody, request)
		wantAnswer(t, err, http.StatusForbidden, "No permission to read a Release Bundle in path: release-bundles-v2/app")
		for name, ctx := range map[string]context.Context{
			"no caller": t.Context(),
			"anonymous": accessapi.WithCaller(t.Context(), kernel.Anonymous, &accessapitest.Decider{}),
		} {
			if _, err := w.api.CreatePromotion(ctx, request); !errors.Is(err, kernel.ErrUnauthenticated) {
				t.Errorf("a promotion of %s with %s: %v", version, name, err)
			}
		}
	}

	request.Version = "1.0.0"
	w.store.fail["Get"] = true
	_, err = w.api.CreatePromotion(ctx, request)
	wantAnswer(t, err, http.StatusInternalServerError, "internal error")
}

// TestUnitLifecyclePromotionLists: the two lists answer the captured shape,
// without a scan status, with the messages only when asked for, newest
// first unless ordered otherwise, and filtered by the start of a version,
// a stage or a creator. The form is refused before the permission is
// asked, each list naming its own orders.
func TestUnitLifecyclePromotionLists(t *testing.T) {
	w := newPromotions(t)
	ctx := adminCaller(t)
	dev := w.promoted(t, "DEV")
	prod := w.promoted(t, "PROD")
	// A promotion that failed, with its message.
	w.clock = w.clock.Add(time.Second)
	_, err := w.api.CreatePromotion(ctx, promote(t, `{"stage":"DEV","overwrite_strategy":"sometimes"}`, lifecyclegen.CreatePromotionParams{}))
	wantAnswer(t, err, http.StatusBadRequest, "")
	failed := w.clock.UnixMilli()

	type byName = lifecyclegen.GetPromotionsParams
	type byVersion = lifecyclegen.GetPromotionsByVersionParams
	str := func(s string) *string { return &s }
	num := func(n int) *int { return &n }
	yes := true
	order := func(s string) *lifecyclegen.GetPromotionsParamsOrderBy {
		o := lifecyclegen.GetPromotionsParamsOrderBy(s)
		return &o
	}
	versionOrder := func(s string) *lifecyclegen.GetPromotionsByVersionParamsOrderBy {
		o := lifecyclegen.GetPromotionsByVersionParamsOrderBy(s)
		return &o
	}
	list := func(t *testing.T, ctx context.Context, p byName) (map[string]any, error) {
		t.Helper()
		got, err := w.api.GetPromotions(ctx, lifecyclegen.GetPromotionsRequestObject{Name: "app", Params: p})
		if err != nil {
			return nil, err
		}
		status, body := answered(t, got.VisitGetPromotionsResponse)
		if status != http.StatusOK {
			t.Fatalf("status %d", status)
		}
		return body, nil
	}
	// times is the creation time of each entry, in the list's order.
	times := func(body map[string]any) []int64 {
		entries, _ := body["promotions"].([]any)
		out := make([]int64, 0, len(entries))
		for _, e := range entries {
			millis, _ := e.(map[string]any)["created_millis"].(float64)
			out = append(out, int64(millis))
		}
		return out
	}

	body, err := list(t, ctx, byName{})
	if err != nil {
		t.Fatal(err)
	}
	entry := func(status, stage, source string, millis int64) map[string]any {
		return map[string]any{
			"status": status, "repository_key": "release-bundles-v2", "release_bundle_name": "app",
			"release_bundle_version": "1.0.0", "environment": stage, "stage": stage, "source_environment": source,
			"service_id": "jfrt@unit", "created_by": "admin", "created": wire(time.UnixMilli(millis)),
			"created_millis": float64(millis),
		}
	}
	want := map[string]any{
		"promotions": []any{
			entry("FAILED", "DEV", "PROD", failed), entry("COMPLETED", "PROD", "DEV", prod), entry("COMPLETED", "DEV", "", dev),
		},
		"total": float64(3), "limit": float64(1000), "offset": float64(0),
	}
	if !reflect.DeepEqual(body, want) {
		t.Fatalf("the promotions of the name: %v, want %v", body, want)
	}

	for name, c := range map[string]struct {
		params byName
		want   []int64
		total  float64
	}{
		"oldest first":           {byName{OrderAsc: &yes}, []int64{dev, prod, failed}, 3},
		"by stage":               {byName{OrderBy: order("stage"), OrderAsc: &yes}, []int64{dev, failed, prod}, 3},
		"by environment":         {byName{OrderBy: order("environment")}, []int64{prod, failed, dev}, 3},
		"by created_millis":      {byName{OrderBy: order("created_millis"), OrderAsc: &yes}, []int64{dev, prod, failed}, 3},
		"by created":             {byName{OrderBy: order("created")}, []int64{failed, prod, dev}, 3},
		"by created_by":          {byName{OrderBy: order("created_by")}, []int64{failed, prod, dev}, 3},
		"by version":             {byName{OrderBy: order("release_bundle_version")}, []int64{failed, prod, dev}, 3},
		"a window":               {byName{Offset: num(1), Limit: num(1)}, []int64{prod}, 3},
		"the start of a stage":   {byName{FilterBy: str("PR")}, []int64{prod}, 1},
		"with a star":            {byName{FilterBy: str("PR*")}, []int64{prod}, 1},
		"the start of a version": {byName{FilterBy: str("1.0")}, []int64{failed, prod, dev}, 3},
		"the start of a creator": {byName{FilterBy: str("adm")}, []int64{failed, prod, dev}, 3},
		"with regard to case":    {byName{FilterBy: str("pr")}, []int64{}, 0},
	} {
		body, err := list(t, ctx, c.params)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := times(body); !reflect.DeepEqual(got, c.want) || body["total"] != c.total {
			t.Errorf("%s: %v of %v, want %v of %v", name, got, body["total"], c.want, c.total)
		}
	}

	// The messages, only when they are asked for and only where there are
	// some.
	body, err = list(t, ctx, byName{Include: str("permissions, messages")})
	if err != nil {
		t.Fatal(err)
	}
	withMessages := entry("FAILED", "DEV", "PROD", failed)
	withMessages["messages"] = []any{map[string]any{"text": "Invalid promotion overwrite strategy type was provided: sometimes"}}
	if entries := body["promotions"].([]any); !reflect.DeepEqual(entries[0], withMessages) ||
		!reflect.DeepEqual(entries[1], entry("COMPLETED", "PROD", "DEV", prod)) {
		t.Fatalf("with the messages: %v", entries)
	}

	// The list of one version, and of a name and a version without any.
	got, err := w.api.GetPromotionsByVersion(ctx, lifecyclegen.GetPromotionsByVersionRequestObject{
		Name: "app", Version: "1.0.0", Params: byVersion{OrderBy: versionOrder("stage"), Limit: num(2)},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, body = answered(t, got.VisitGetPromotionsByVersionResponse)
	if !reflect.DeepEqual(times(body), []int64{prod, failed}) || body["total"] != float64(3) || body["limit"] != float64(2) {
		t.Fatalf("the promotions of the version: %v", body)
	}
	got, err = w.api.GetPromotionsByVersion(ctx, lifecyclegen.GetPromotionsByVersionRequestObject{Name: "app", Version: "9"})
	if err != nil {
		t.Fatal(err)
	}
	_, body = answered(t, got.VisitGetPromotionsByVersionResponse)
	empty := map[string]any{"promotions": []any{}, "total": float64(0), "limit": float64(1000), "offset": float64(0)}
	if !reflect.DeepEqual(body, empty) {
		t.Fatalf("the promotions of an unknown version: %v", body)
	}
	named, err := w.api.GetPromotions(ctx, lifecyclegen.GetPromotionsRequestObject{Name: "nothing"})
	if err != nil {
		t.Fatal(err)
	}
	if _, body = answered(t, named.VisitGetPromotionsResponse); !reflect.DeepEqual(body, empty) {
		t.Fatalf("the promotions of an unknown name: %v", body)
	}

	nobody := accessapi.WithCaller(t.Context(), kernel.Principal{Name: "bob"}, &accessapitest.Decider{})
	const (
		orders        = "Bad request: [`Supported values for the 'order_by' parameter include {created, created_millis, created_by, environment, stage, release_bundle_version}`]"
		versionOrders = "Bad request: [`Supported values for the 'order_by' parameter include {created, created_millis, created_by, environment, stage}`]"
	)
	for name, c := range map[string]struct {
		params byName
		text   string
	}{
		"an order that is none": {byName{OrderBy: order("size")}, orders},
		"a limit of none":       {byName{Limit: num(0)}, "Bad request: [`The 'limit' parameter must be a positive number`]"},
		"a limit too large":     {byName{Limit: num(1001)}, "Bad request: [`The 'limit' parameter must be less than or equal to 1000`]"},
		"an offset below none":  {byName{Offset: num(-1)}, "Bad request: [`The 'offset' parameter must be a positive number or zero`]"},
	} {
		// Before the permission: a caller who may read nothing is told too.
		for _, as := range []context.Context{ctx, nobody} {
			_, err := list(t, as, c.params)
			wantAnswer(t, err, http.StatusBadRequest, c.text)
		}
		_ = name
	}
	for _, o := range []string{"release_bundle_version", "size"} {
		_, err = w.api.GetPromotionsByVersion(nobody, lifecyclegen.GetPromotionsByVersionRequestObject{
			Name: "app", Version: "1.0.0", Params: byVersion{OrderBy: versionOrder(o)},
		})
		wantAnswer(t, err, http.StatusBadRequest, versionOrders)
	}

	// Without Read: the same refusal whether or not anything is recorded.
	for _, name := range []string{"app", "nothing"} {
		if _, err := w.api.GetPromotions(nobody, lifecyclegen.GetPromotionsRequestObject{Name: name}); !errors.Is(err, kernel.ErrForbidden) {
			t.Errorf("the promotions of %s without Read: %v", name, err)
		}
		if _, err := w.api.GetPromotions(t.Context(), lifecyclegen.GetPromotionsRequestObject{Name: name}); !errors.Is(err, kernel.ErrUnauthenticated) {
			t.Errorf("the promotions of %s without a caller: %v", name, err)
		}
		_, err := w.api.GetPromotionsByVersion(nobody, lifecyclegen.GetPromotionsByVersionRequestObject{Name: name, Version: "1.0.0"})
		if !errors.Is(err, kernel.ErrForbidden) {
			t.Errorf("the promotions of %s 1.0.0 without Read: %v", name, err)
		}
	}
	w.store.fail["List"] = true
	_, err = list(t, ctx, byName{})
	wantAnswer(t, err, http.StatusInternalServerError, "internal error")
}

// TestUnitLifecyclePromotionRecord: the read of one promotion answers its
// stage, creator, time and the target path of each file, and the status
// read its status with what it reported. Read is asked before the creation
// time is looked at; a time that is no number is the route's 404, and one
// no promotion has is each read's own.
func TestUnitLifecyclePromotionRecord(t *testing.T) {
	w := newPromotions(t)
	ctx := adminCaller(t)
	dev := w.promoted(t, "DEV")
	w.clock = w.clock.Add(time.Second)
	_, err := w.api.CreatePromotion(ctx, promote(t, `{"stage":"DEV","overwrite_strategy":"sometimes"}`, lifecyclegen.CreatePromotionParams{}))
	wantAnswer(t, err, http.StatusBadRequest, "")
	failed := w.clock.UnixMilli()

	details := func(ctx context.Context, version, created string) (lifecyclegen.GetPromotionDetailsResponseObject, error) {
		return w.api.GetPromotionDetails(ctx, lifecyclegen.GetPromotionDetailsRequestObject{Name: "app", Version: version, Created: created})
	}
	status := func(ctx context.Context, version, created string) (lifecyclegen.GetPromotionStatusResponseObject, error) {
		return w.api.GetPromotionStatus(ctx, lifecyclegen.GetPromotionStatusRequestObject{Name: "app", Version: version, Created: created})
	}
	got, err := details(ctx, "1.0.0", fmt.Sprint(dev))
	if err != nil {
		t.Fatal(err)
	}
	code, body := answered(t, got.VisitGetPromotionDetailsResponse)
	want := map[string]any{
		"environment": "DEV", "stage": "DEV", "created_by": "admin", "created": wire(time.UnixMilli(dev)),
		"created_millis": float64(dev),
		"artifacts":      []any{map[string]any{"path": "dev-local/x/f.txt", "checksum": "one", "package_type": "generic"}},
	}
	if code != http.StatusOK || !reflect.DeepEqual(body, want) {
		t.Fatalf("the promotion: %d %v, want %v", code, body, want)
	}
	got, err = details(ctx, "1.0.0", fmt.Sprint(failed))
	if err != nil {
		t.Fatal(err)
	}
	if _, body = answered(t, got.VisitGetPromotionDetailsResponse); !reflect.DeepEqual(body["artifacts"], []any{}) {
		t.Fatalf("a failed promotion lists %v", body["artifacts"])
	}

	state, err := status(ctx, "1.0.0", fmt.Sprint(dev))
	if err != nil {
		t.Fatal(err)
	}
	if _, body = answered(t, state.VisitGetPromotionStatusResponse); !reflect.DeepEqual(body, map[string]any{"status": "COMPLETED"}) {
		t.Fatalf("the status of the promotion: %v", body)
	}
	state, err = status(ctx, "1.0.0", fmt.Sprint(failed))
	if err != nil {
		t.Fatal(err)
	}
	wantFailed := map[string]any{"status": "FAILED", "messages": []any{
		map[string]any{"text": "Invalid promotion overwrite strategy type was provided: sometimes"},
	}}
	if _, body = answered(t, state.VisitGetPromotionStatusResponse); !reflect.DeepEqual(body, wantFailed) {
		t.Fatalf("the status of the failed promotion: %v", body)
	}

	unknown := dev + 1
	_, err = details(ctx, "1.0.0", fmt.Sprint(unknown))
	wantAnswer(t, err, http.StatusNotFound, fmt.Sprintf(
		"Promotion record not found, repository: release-bundles-v2, name: app, version: 1.0.0, created: %d", unknown))
	_, err = status(ctx, "1.0.0", fmt.Sprint(unknown))
	wantAnswer(t, err, http.StatusNotFound, "No audit record was found")
	_, err = status(ctx, "9", fmt.Sprint(dev))
	wantAnswer(t, err, http.StatusNotFound, "Record not found, repository: release-bundles-v2, name: app, version: 9")
	for _, created := range []string{"soon", "", "1.5", "2027-01-01T10:00:01.000Z"} {
		_, err = details(ctx, "1.0.0", created)
		wantAnswer(t, err, http.StatusNotFound, "Not Found")
		_, err = status(ctx, "1.0.0", created)
		wantAnswer(t, err, http.StatusNotFound, "Not Found")
	}

	// Without Read the answer does not depend on the version, on the
	// promotion or on the form of its time.
	nobody := accessapi.WithCaller(t.Context(), kernel.Principal{Name: "bob"}, &accessapitest.Decider{})
	for _, version := range []string{"1.0.0", "9"} {
		for _, created := range []string{fmt.Sprint(dev), fmt.Sprint(unknown), "soon"} {
			if _, err := details(nobody, version, created); !errors.Is(err, kernel.ErrForbidden) {
				t.Errorf("the promotion %s of %s without Read: %v", created, version, err)
			}
			if _, err := status(nobody, version, created); !errors.Is(err, kernel.ErrForbidden) {
				t.Errorf("the status of the promotion %s of %s without Read: %v", created, version, err)
			}
			if _, err := details(t.Context(), version, created); !errors.Is(err, kernel.ErrUnauthenticated) {
				t.Errorf("the promotion %s of %s without a caller: %v", created, version, err)
			}
			if _, err := status(t.Context(), version, created); !errors.Is(err, kernel.ErrUnauthenticated) {
				t.Errorf("the status of the promotion %s of %s without a caller: %v", created, version, err)
			}
		}
	}

	w.store.fail["Files"] = true
	_, err = details(ctx, "1.0.0", fmt.Sprint(dev))
	wantAnswer(t, err, http.StatusInternalServerError, "internal error")
	w.store.fail["Get"] = true
	_, err = details(ctx, "1.0.0", fmt.Sprint(dev))
	wantAnswer(t, err, http.StatusInternalServerError, "internal error")
	_, err = status(ctx, "1.0.0", fmt.Sprint(dev))
	wantAnswer(t, err, http.StatusInternalServerError, "internal error")
}

// TestUnitLifecyclePromotionsByStage: the versions at a stage are answered
// as an object whose offset is the request's plus the entries returned,
// with no total, to every signed-in caller and with what that caller may
// read. A limit below 1 has its own text.
func TestUnitLifecyclePromotionsByStage(t *testing.T) {
	w := newPromotions(t)
	ctx := adminCaller(t)
	dev := w.promoted(t, "DEV")
	type params = lifecyclegen.GetBundlesByEnvironmentParams
	num := func(n int) *int { return &n }
	str := func(s string) *string { return &s }
	yes := true
	read := func(t *testing.T, ctx context.Context, stage string, p params) map[string]any {
		t.Helper()
		got, err := w.api.GetBundlesByEnvironment(ctx, lifecyclegen.GetBundlesByEnvironmentRequestObject{Environment: stage, Params: p})
		if err != nil {
			t.Fatal(err)
		}
		code, body := answered(t, got.VisitGetBundlesByEnvironmentResponse)
		if code != http.StatusOK {
			t.Fatalf("status %d", code)
		}
		return body
	}
	entry := map[string]any{
		"repository_key": "release-bundles-v2", "release_bundle_name": "app", "release_bundle_version": "1.0.0",
		"environment": "DEV", "stage": "DEV", "created": wire(time.UnixMilli(dev)), "created_millis": float64(dev),
		"created_by": "admin", "project_key": "default",
	}
	none := func(offset float64) map[string]any { return map[string]any{"promotions": []any{}, "offset": offset} }
	nobody := accessapi.WithCaller(t.Context(), kernel.Principal{Name: "bob"}, &accessapitest.Decider{})
	for name, c := range map[string]struct {
		ctx   context.Context
		stage string
		p     params
		want  map[string]any
	}{
		"the stage": {ctx, "DEV", params{}, map[string]any{"promotions": []any{entry}, "offset": float64(1)}},
		"oldest first, and an order that is not read": {
			ctx, "DEV",
			params{OrderAsc: &yes, OrderBy: str("size")},
			map[string]any{"promotions": []any{entry}, "offset": float64(1)},
		},
		"past the entries":        {ctx, "DEV", params{Offset: num(1), Limit: num(5)}, none(1)},
		"another stage":           {ctx, "PROD", params{}, none(0)},
		"a stage of another case": {ctx, "dev", params{}, none(0)},
		// The project chose the storing repository, which holds nothing.
		"another project":               {ctx, "DEV", params{Project: str("alpha")}, none(0)},
		"a caller who may read nothing": {nobody, "DEV", params{}, none(0)},
	} {
		if got := read(t, c.ctx, c.stage, c.p); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
	for name, c := range map[string]struct {
		p    params
		text string
	}{
		"a limit of none":      {params{Limit: num(0)}, "Bad request: [`limit must be a positive number`]"},
		"a limit below none":   {params{Limit: num(-3)}, "Bad request: [`limit must be a positive number`]"},
		"an offset below none": {params{Offset: num(-1)}, "Bad request: [`The 'offset' parameter must be a positive number or zero`]"},
	} {
		// The form before the caller: told to a request without one too.
		for _, as := range []context.Context{ctx, t.Context()} {
			_, err := w.api.GetBundlesByEnvironment(as, lifecyclegen.GetBundlesByEnvironmentRequestObject{Environment: "DEV", Params: c.p})
			wantAnswer(t, err, http.StatusBadRequest, c.text)
		}
		_ = name
	}
	for name, as := range map[string]context.Context{
		"no caller": t.Context(),
		"anonymous": accessapi.WithCaller(t.Context(), kernel.Anonymous, &accessapitest.Decider{Admin: true}),
	} {
		_, err := w.api.GetBundlesByEnvironment(as, lifecyclegen.GetBundlesByEnvironmentRequestObject{Environment: "DEV"})
		if !errors.Is(err, kernel.ErrUnauthenticated) {
			t.Errorf("the versions at a stage with %s: %v", name, err)
		}
	}
	w.store.fail["Versions"] = true
	_, err := w.api.GetBundlesByEnvironment(ctx, lifecyclegen.GetBundlesByEnvironmentRequestObject{Environment: "DEV"})
	wantAnswer(t, err, http.StatusInternalServerError, "internal error")
}

// TestUnitLifecyclePromotionsByArtifact: the promotions that list a path
// are read through the router, at the pattern of one segment and at the
// wildcard, by the decoded path. The answer and its refusals are those of
// the versions at a stage; a path that starts with a word of another
// promotion operation is no repository's, and answers as an unknown path
// does.
func TestUnitLifecyclePromotionsByArtifact(t *testing.T) {
	w := newPromotions(t)
	dev := w.promoted(t, "DEV")
	router := chi.NewRouter()
	w.api.RegisterRoutes(router)
	get := func(as context.Context, target string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil).WithContext(as))
		return rec
	}
	ctx := adminCaller(t)
	entry := map[string]any{
		"repository_key": "release-bundles-v2", "release_bundle_name": "app", "release_bundle_version": "1.0.0",
		"environment": "DEV", "stage": "DEV", "created": wire(time.UnixMilli(dev)), "created_millis": float64(dev),
		"created_by": "admin", "project_key": "default",
	}
	listed := map[string]any{"promotions": []any{entry}, "offset": float64(1)}
	none := func(offset float64) map[string]any { return map[string]any{"promotions": []any{}, "offset": offset} }
	nobody := accessapi.WithCaller(t.Context(), kernel.Principal{Name: "bob"}, &accessapitest.Decider{})
	for name, c := range map[string]struct {
		ctx    context.Context
		target string
		want   map[string]any
	}{
		"the path":                      {ctx, "dev-local/x/f.txt", listed},
		"the path, escaped":             {ctx, "dev-local%2Fx%2Ff.txt", listed},
		"with a limit":                  {ctx, "dev-local/x/f.txt?limit=1&offset=0", listed},
		"past the entries":              {ctx, "dev-local/x/f.txt?offset=1", none(1)},
		"the default project":           {ctx, "dev-local/x/f.txt?project=default", listed},
		"another project":               {ctx, "dev-local/x/f.txt?project=alpha", none(0)},
		"another path":                  {ctx, "dev-local/x/g.txt", none(0)},
		"a folder":                      {ctx, "dev-local/x", none(0)},
		"a repository":                  {ctx, "dev-local", none(0)},
		"a caller who may read nothing": {nobody, "dev-local/x/f.txt", none(0)},
	} {
		rec := get(c.ctx, promotionPrefix+c.target)
		var body map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || rec.Code != http.StatusOK || !reflect.DeepEqual(body, c.want) {
			t.Errorf("%s: %d %s, want %v", name, rec.Code, rec.Body, c.want)
		}
	}
	for name, c := range map[string]struct {
		target, text string
	}{
		"a limit of none":          {"dev-local/x/f.txt?limit=0", "Bad request: [`limit must be a positive number`]"},
		"a limit that is a word":   {"dev-local/x/f.txt?limit=many", "Bad request: [`limit must be a positive number`]"},
		"an offset below none":     {"dev-local/x/f.txt?offset=-1", "Bad request: [`The 'offset' parameter must be a positive number or zero`]"},
		"an offset that is a word": {"dev-local/x/f.txt?offset=x", "Bad request: [`The 'offset' parameter must be a positive number or zero`]"},
	} {
		for _, as := range []context.Context{ctx, t.Context()} {
			rec := get(as, promotionPrefix+c.target)
			if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), c.text) {
				t.Errorf("%s: %d %s, want 400 %q", name, rec.Code, rec.Body, c.text)
			}
		}
	}
	for name, as := range map[string]context.Context{
		"no caller": t.Context(),
		"anonymous": accessapi.WithCaller(t.Context(), kernel.Anonymous, &accessapitest.Decider{Admin: true}),
	} {
		if rec := get(as, promotionPrefix+"dev-local/x/f.txt"); rec.Code != http.StatusUnauthorized {
			t.Errorf("the promotions at a path with %s: %d %s", name, rec.Code, rec.Body)
		}
	}
	// The words of the other promotion operations are no repositories.
	for _, target := range []string{
		"records", "records/app/1/2/3", "statuses/app/1", "rollback/app", "release-bundles-by-environment", "release-bundles-by-environment/DEV/more",
	} {
		rec := get(ctx, promotionPrefix+target)
		if rec.Code != http.StatusNotFound || rec.Body.String() != "404 page not found\n" {
			t.Errorf("%s: %d %q, want the plain 404", target, rec.Code, rec.Body)
		}
	}
	w.store.fail["Protecting"] = true
	if rec := get(ctx, promotionPrefix+"dev-local/x/f.txt"); rec.Code != http.StatusInternalServerError {
		t.Errorf("a store that fails: %d %s", rec.Code, rec.Body)
	}
}

// TestUnitLifecyclePromotionOrder: the orders each promotion list takes.
func TestUnitLifecyclePromotionOrder(t *testing.T) {
	str := func(s string) *string { return &s }
	for _, c := range []struct {
		order     *string
		byVersion bool
		want      string
		refusal   error
	}{
		{nil, false, "", nil},
		{str(""), true, "", nil},
		{str("created"), true, port.OrderCreated, nil},
		{str("created_millis"), false, port.OrderCreated, nil},
		{str("created_by"), true, port.OrderCreatedBy, nil},
		{str("environment"), true, port.OrderEnvironment, nil},
		{str("stage"), false, port.OrderEnvironment, nil},
		{str("release_bundle_version"), false, port.OrderVersion, nil},
		{str("release_bundle_version"), true, "", errVersionPromotions},
		{str("Created"), true, "", errVersionPromotions},
		{str("Created"), false, "", errPromotionOrder},
	} {
		got, err := promotionOrder(c.order, c.byVersion)
		if got != c.want || !errors.Is(err, c.refusal) || (c.refusal == nil) != (err == nil) {
			t.Errorf("order %v of a version's list %t: %q, %v", c.order, c.byVersion, got, err)
		}
	}
}
