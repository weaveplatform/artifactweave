package releaseshttp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	lifecyclegen "github.com/weaveplatform/artifactweave/internal/platform/gen/lifecycle"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/port"
)

var errStore = errors.New("the store is unavailable")

// armed fails the calls a test arms of a store's reads: fail maps a
// method's name to the one call of it, counted from 1, that fails.
type armed struct {
	port.Store
	fail  map[string]int
	calls map[string]int
}

func (s *armed) hit(method string) error {
	s.calls[method]++
	if s.calls[method] == s.fail[method] {
		return fmt.Errorf("%s: %w", method, errStore)
	}
	return nil
}

func (s *armed) Versions() port.VersionStore { return armedVersions{s.Store.Versions(), s} }

func (s *armed) VersionFiles() port.VersionFileStore { return armedFiles{s.Store.VersionFiles(), s} }

type armedVersions struct {
	port.VersionStore
	s *armed
}

func (v armedVersions) Get(ctx context.Context, k model.VersionKey) (model.Version, error) {
	if err := v.s.hit("Get"); err != nil {
		return model.Version{}, err
	}
	return v.VersionStore.Get(ctx, k) //nolint:wrapcheck // the store's own error
}

func (v armedVersions) List(ctx context.Context, q port.VersionQuery) ([]model.Version, int, error) {
	if err := v.s.hit("List"); err != nil {
		return nil, 0, err
	}
	return v.VersionStore.List(ctx, q) //nolint:wrapcheck // the store's own error
}

func (v armedVersions) Names(ctx context.Context, repository string, statuses []model.VersionStatus) ([]string, error) {
	if err := v.s.hit("Names"); err != nil {
		return nil, err
	}
	return v.VersionStore.Names(ctx, repository, statuses) //nolint:wrapcheck // the store's own error
}

func (v armedVersions) Groups(ctx context.Context, q port.GroupQuery) ([]model.VersionGroup, int, error) {
	if err := v.s.hit("Groups"); err != nil {
		return nil, 0, err
	}
	return v.VersionStore.Groups(ctx, q) //nolint:wrapcheck // the store's own error
}

type armedFiles struct {
	port.VersionFileStore
	s *armed
}

func (f armedFiles) List(ctx context.Context, k model.VersionKey, w port.Window) ([]model.VersionFile, int, error) {
	if err := f.s.hit("Files"); err != nil {
		return nil, 0, err
	}
	return f.VersionFileStore.List(ctx, k, w) //nolint:wrapcheck // the store's own error
}

func (f armedFiles) Containing(ctx context.Context, repository, sha256, sourceRepository, path string) ([]model.VersionKey, error) {
	if err := f.s.hit("Containing"); err != nil {
		return nil, err
	}
	return f.VersionFileStore.Containing(ctx, repository, sha256, sourceRepository, path) //nolint:wrapcheck // the store's own error
}

// unreadable is a repository reader that fails.
type unreadable struct{}

func (unreadable) Get(context.Context, string) (repo.Config, error) { return repo.Config{}, errStore }

// readAPI is the handlers over a store that holds app 1.0.0, COMPLETED and
// with one file, and that fails the calls in fail.
func readAPI(t *testing.T, fail map[string]int) LifecycleAPI {
	t.Helper()
	api, store, _ := newBundles(t)
	k := model.VersionKey{Repository: model.DefaultRepository, Name: "app", Version: "1.0.0"}
	at := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	if err := store.Versions().Create(t.Context(), model.Version{
		Key: k, Origin: model.BundleSource, Status: model.VersionCompleted, ServiceID: "jfrt@unit", CreatedBy: "admin",
		Created: at, Updated: at, ArtifactCount: 1, ReleaseStatus: model.PreRelease,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.VersionFiles().Add(t.Context(), k, []model.VersionFile{{
		PackageType: "generic", Path: "x/f.txt", SourceRepository: "libs-local", SHA256: "one", Size: 3, Role: "STANDALONE",
		PackageName: "f", PackageVersion: "1",
	}}); err != nil {
		t.Fatal(err)
	}
	api.Bundles.Store = &armed{Store: store, fail: fail, calls: map[string]int{}}
	return api
}

// TestUnitLifecycleReadsWithoutService: each operation of RB-04 is still
// not implemented in a process that has no release bundle v2 service.
func TestUnitLifecycleReadsWithoutService(t *testing.T) {
	ctx := adminCaller(t)
	var api LifecycleAPI
	for name, call := range map[string]func() error{
		"the record": func() error {
			_, err := api.GetBundleVersion(ctx, lifecyclegen.GetBundleVersionRequestObject{})
			return err
		},
		"the latest": func() error {
			_, err := api.GetBundleVersionLatest(ctx, lifecyclegen.GetBundleVersionLatestRequestObject{})
			return err
		},
		"existence": func() error {
			_, err := api.GetBundleVersionExistence(ctx, lifecyclegen.GetBundleVersionExistenceRequestObject{})
			return err
		},
		"the versions": func() error {
			_, err := api.GetBundleVersions(ctx, lifecyclegen.GetBundleVersionsRequestObject{})
			return err
		},
		"the names": func() error {
			_, err := api.GetBundleNames(ctx, lifecyclegen.GetBundleNamesRequestObject{})
			return err
		},
		"the groups": func() error {
			_, err := api.GetBundleGroups(ctx, lifecyclegen.GetBundleGroupsRequestObject{})
			return err
		},
		"the search": func() error {
			_, err := api.GetBundlesByArtifact(ctx, lifecyclegen.GetBundlesByArtifactRequestObject{})
			return err
		},
		"the tag": func() error { _, err := api.SetBundleTag(ctx, lifecyclegen.SetBundleTagRequestObject{}); return err },
		"the tag's end": func() error {
			_, err := api.DeleteBundleTag(ctx, lifecyclegen.DeleteBundleTagRequestObject{})
			return err
		},
	} {
		if err := call(); !errors.Is(err, apierror.ErrNotImplemented) {
			t.Errorf("%s without a service: %v", name, err)
		}
	}
}

// TestUnitLifecycleReadFaults: a store, or a repository reader, that fails
// is a server error of each read that names no cause, never an empty list
// or a version that is not there.
func TestUnitLifecycleReadFaults(t *testing.T) {
	ctx := adminCaller(t)
	one, sha := 1, "one"
	for name, c := range map[string]struct {
		fail map[string]int
		call func(LifecycleAPI) error
	}{
		"the record": {map[string]int{"Get": 1}, func(api LifecycleAPI) error {
			_, err := api.GetBundleVersion(ctx, lifecyclegen.GetBundleVersionRequestObject{Name: "app", Version: "1.0.0"})
			return err
		}},
		"the record's count": {map[string]int{"Files": 1}, func(api LifecycleAPI) error {
			_, err := api.GetBundleVersion(ctx, lifecyclegen.GetBundleVersionRequestObject{Name: "app", Version: "1.0.0"})
			return err
		}},
		"the record's first files": {map[string]int{"Files": 2}, func(api LifecycleAPI) error {
			_, err := api.GetBundleVersion(ctx, lifecyclegen.GetBundleVersionRequestObject{Name: "app", Version: "1.0.0"})
			return err
		}},
		"a window of the record's files": {map[string]int{"Files": 1}, func(api LifecycleAPI) error {
			_, err := api.GetBundleVersion(ctx, lifecyclegen.GetBundleVersionRequestObject{
				Name: "app", Version: "1.0.0", Params: lifecyclegen.GetBundleVersionParams{Limit: &one},
			})
			return err
		}},
		"the latest version": {map[string]int{"List": 1}, func(api LifecycleAPI) error {
			_, err := api.GetBundleVersionLatest(ctx, lifecyclegen.GetBundleVersionLatestRequestObject{Name: "app"})
			return err
		}},
		"the latest version's files": {map[string]int{"Files": 1}, func(api LifecycleAPI) error {
			_, err := api.GetBundleVersionLatest(ctx, lifecyclegen.GetBundleVersionLatestRequestObject{Name: "app"})
			return err
		}},
		"existence": {map[string]int{"Get": 1}, func(api LifecycleAPI) error {
			_, err := api.GetBundleVersionExistence(ctx, lifecyclegen.GetBundleVersionExistenceRequestObject{Name: "app", Version: "1.0.0"})
			return err
		}},
		"the versions": {map[string]int{"List": 1}, func(api LifecycleAPI) error {
			_, err := api.GetBundleVersions(ctx, lifecyclegen.GetBundleVersionsRequestObject{Name: "app"})
			return err
		}},
		"the scope of the names": {map[string]int{"Names": 1}, func(api LifecycleAPI) error {
			_, err := api.GetBundleNames(ctx, lifecyclegen.GetBundleNamesRequestObject{})
			return err
		}},
		"the names": {map[string]int{"Names": 2}, func(api LifecycleAPI) error {
			_, err := api.GetBundleNames(ctx, lifecyclegen.GetBundleNamesRequestObject{})
			return err
		}},
		"the project of the names": {nil, func(api LifecycleAPI) error {
			api.Bundles.Repositories = unreadable{}
			_, err := api.GetBundleNames(ctx, lifecyclegen.GetBundleNamesRequestObject{})
			return err
		}},
		"the scope of the groups": {map[string]int{"Names": 1}, func(api LifecycleAPI) error {
			_, err := api.GetBundleGroups(ctx, lifecyclegen.GetBundleGroupsRequestObject{})
			return err
		}},
		"the groups": {map[string]int{"Groups": 1}, func(api LifecycleAPI) error {
			_, err := api.GetBundleGroups(ctx, lifecyclegen.GetBundleGroupsRequestObject{})
			return err
		}},
		"the project of the groups": {nil, func(api LifecycleAPI) error {
			api.Bundles.Repositories = unreadable{}
			_, err := api.GetBundleGroups(ctx, lifecyclegen.GetBundleGroupsRequestObject{})
			return err
		}},
		"the scope of the search": {map[string]int{"Names": 1}, func(api LifecycleAPI) error {
			_, err := api.GetBundlesByArtifact(ctx, lifecyclegen.GetBundlesByArtifactRequestObject{
				Params: lifecyclegen.GetBundlesByArtifactParams{Sha256: &sha},
			})
			return err
		}},
		"the search": {map[string]int{"Containing": 1}, func(api LifecycleAPI) error {
			_, err := api.GetBundlesByArtifact(ctx, lifecyclegen.GetBundlesByArtifactRequestObject{
				Params: lifecyclegen.GetBundlesByArtifactParams{Sha256: &sha},
			})
			return err
		}},
		"the tag": {map[string]int{"Get": 1}, func(api LifecycleAPI) error {
			_, err := api.SetBundleTag(ctx, lifecyclegen.SetBundleTagRequestObject{
				Name: "app", Version: "1.0.0", Body: &lifecyclegen.SetBundleTagJSONRequestBody{Tag: &sha},
			})
			return err
		}},
		"the tag's removal": {map[string]int{"Get": 1}, func(api LifecycleAPI) error {
			_, err := api.DeleteBundleTag(ctx, lifecyclegen.DeleteBundleTagRequestObject{Name: "app", Version: "1.0.0"})
			return err
		}},
	} {
		t.Run(name, func(t *testing.T) {
			wantAnswer(t, c.call(readAPI(t, c.fail)), http.StatusInternalServerError, "internal error")
		})
	}

	// A tag set that reached the handler without a body is the parse error.
	_, err := readAPI(t, nil).SetBundleTag(ctx, lifecyclegen.SetBundleTagRequestObject{Name: "app", Version: "1.0.0"})
	wantAnswer(t, err, http.StatusBadRequest, "An error has occurred while attempting to parse the sent JSON")
}

// sameJSON fails unless rec is 200 with a body that is the JSON value want.
func sameJSON(t *testing.T, step string, rec *httptest.ResponseRecorder, want string) {
	t.Helper()
	var got, wanted any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("%s: decode %s: %v", step, rec.Body, err)
	}
	if err := json.Unmarshal([]byte(want), &wanted); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusOK || !reflect.DeepEqual(got, wanted) {
		t.Fatalf("%s: %d %s, want %s", step, rec.Code, rec.Body, want)
	}
}

// TestUnitLifecycleReadAnswers: the record read writes the same document
// with a window and without one, the read of the latest version writes it
// too, and a file of a package source names its package.
func TestUnitLifecycleReadAnswers(t *testing.T) {
	ctx := adminCaller(t)
	api := readAPI(t, nil)
	want := fmt.Sprintf(`{"artifacts":[{"checksum":"one","package_name":"f","package_type":"generic","package_version":"1",`+
		`"path":"x/f.txt","properties":[],"size":3,"source_repository_key":"libs-local"}],"created":"2026-03-01T12:00:00.000Z",`+
		`"created_by":"admin","created_millis":%d,"service_id":"jfrt@unit","total_artifacts_count":1}`,
		time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC).UnixMilli())
	limit := 5
	for name, params := range map[string]lifecyclegen.GetBundleVersionParams{"every file": {}, "a window": {Limit: &limit}} {
		res, err := api.GetBundleVersion(ctx, lifecyclegen.GetBundleVersionRequestObject{Name: "app", Version: "1.0.0", Params: params})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		rec := httptest.NewRecorder()
		if err := res.VisitGetBundleVersionResponse(rec); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		sameJSON(t, name, rec, want)
	}
	res, err := api.GetBundleVersionLatest(ctx, lifecyclegen.GetBundleVersionLatestRequestObject{Name: "app"})
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	if err := res.VisitGetBundleVersionLatestResponse(rec); err != nil {
		t.Fatal(err)
	}
	sameJSON(t, "the latest version", rec, want)
}

// TestUnitLifecycleTagBindingError: a tag set whose body the generated
// server could not decode gets the parse error a create gets; a body too
// large, a typed refusal and an error of another kind pass unchanged, as
// does the same error on the tag's removal.
func TestUnitLifecycleTagBindingError(t *testing.T) {
	var seen error
	handler := CreateBindingError(func(_ http.ResponseWriter, _ *http.Request, err error) { seen = err })
	const path = "/lifecycle/api/v2/release_bundle/records/app/1/tag"
	decode := fmt.Errorf("can't decode JSON body: %w", errors.New("unexpected end of JSON input"))
	handler(httptest.NewRecorder(), httptest.NewRequest(http.MethodPut, path, nil), decode)
	wantAnswer(t, seen, http.StatusBadRequest, "An error has occurred while attempting to parse the sent JSON")
	for name, err := range map[string]error{
		"a body too large": fmt.Errorf("can't decode JSON body: %w", &http.MaxBytesError{Limit: 1}),
		"a body too slow":  fmt.Errorf("can't decode JSON body: %w", &httpkit.BodyTimeoutError{After: time.Second}),
		"a typed refusal":  fmt.Errorf("can't decode JSON body: %w", apierror.New(http.StatusTeapot, "typed")),
		"another failure":  errors.New("another failure"),
	} {
		handler(httptest.NewRecorder(), httptest.NewRequest(http.MethodPut, path, nil), err)
		if !errors.Is(seen, err) || errors.Is(seen, errMalformedJSON) {
			t.Errorf("%s: %v reached the next handler as %v", name, err, seen)
		}
	}
	for name, r := range map[string]*http.Request{
		"the removal":          httptest.NewRequest(http.MethodDelete, path, nil),
		"a path that ends so":  httptest.NewRequest(http.MethodPut, "/lifecycle/api/v2/promotion/records/app/1/tag", nil),
		"a path that holds it": httptest.NewRequest(http.MethodPut, path+"/more", nil),
	} {
		handler(httptest.NewRecorder(), r, decode)
		if !errors.Is(seen, decode) || errors.Is(seen, errMalformedJSON) {
			t.Errorf("%s: the error reached the next handler as %v", name, seen)
		}
	}
}
