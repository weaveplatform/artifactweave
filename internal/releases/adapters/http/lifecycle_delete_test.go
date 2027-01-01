package releaseshttp

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/api/accessapitest"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	lifecyclegen "github.com/weaveplatform/artifactweave/internal/platform/gen/lifecycle"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
	"github.com/weaveplatform/artifactweave/internal/releases/core/bundlev2"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
)

// TestUnitLifecycleDelete: a delete answers 200 with no body and leaves the
// version DELETING for the queue, or 204 with the version gone when it was
// asked to wait; the deleted list answers the captured members, its window
// and its total; a restore answers 201 with the captured body and the time
// the version was first created. A second delete, a restore beside a live
// version and a restore of nothing are refused in the captured words.
func TestUnitLifecycleDelete(t *testing.T) {
	api, store, ports := newBundles(t)
	ctx := adminCaller(t)
	no := false
	key := model.VersionKey{Repository: "release-bundles-v2", Name: "app", Version: "1.0.0"}
	const (
		notFound = "Record not found, repository: release-bundles-v2, name: app, version: 1.0.0"
		exists   = "Release Bundle version already exists: release-bundles-v2/app/1.0.0"
	)
	record := lifecyclegen.DeleteBundleVersionRequestObject{Name: "app", Version: "1.0.0"}
	waited := record
	waited.Params.Async = &no
	restore := lifecyclegen.RestoreBundleVersionRequestObject{Name: "app", Version: "1.0.0"}
	deleted := func(ctx context.Context, step string, want ...map[string]any) {
		t.Helper()
		got, err := api.GetDeletedBundles(ctx, lifecyclegen.GetDeletedBundlesRequestObject{})
		if err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		entries := make([]any, 0, len(want))
		for _, entry := range want {
			entries = append(entries, entry)
		}
		body := map[string]any{"release_bundles": entries, "total": float64(len(want)), "limit": float64(10), "offset": float64(0)}
		if status, answer := written(t, got.VisitGetDeletedBundlesResponse); status != 200 || !reflect.DeepEqual(answer, body) {
			t.Fatalf("%s: the deleted list answered %d %v, want %v", step, status, answer, body)
		}
	}
	entry := map[string]any{
		"repository_key": "release-bundles-v2", "release_bundle_name": "app", "release_bundle_version": "1.0.0",
		"deleted_by": "admin", "deleted_at": fixedNow,
	}
	status := func(step string) model.VersionStatus {
		t.Helper()
		v, err := store.Versions().Get(t.Context(), key)
		if err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		return v.Status
	}

	if _, err := api.CreateBundleVersion(ctx, createRequest(t, validCreate, lifecyclegen.CreateBundleVersionParams{Async: &no})); err != nil {
		t.Fatal(err)
	}
	if got := status("the create"); got != model.VersionCompleted {
		t.Fatalf("the version was created %s", got)
	}
	_, err := api.RestoreBundleVersion(ctx, restore)
	wantAnswer(t, err, http.StatusConflict, exists)
	deleted(ctx, "before a delete")

	// By default the request is answered at once and the queue deletes.
	queued := len(ports.queued)
	got, err := api.DeleteBundleVersion(ctx, record)
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	if err := got.VisitDeleteBundleVersionResponse(rec); err != nil || rec.Code != 200 || rec.Body.Len() != 0 {
		t.Fatalf("a delete answered %d %q (%v)", rec.Code, rec.Body, err)
	}
	if got := status("the delete"); got != model.VersionDeleting || len(ports.queued) != queued+1 || ports.queued[queued] != key.String() {
		t.Fatalf("after the delete the version is %s and the queue holds %q", got, ports.queued)
	}
	for _, again := range []lifecyclegen.DeleteBundleVersionRequestObject{record, waited} {
		_, err = api.DeleteBundleVersion(ctx, again)
		wantAnswer(t, err, http.StatusConflict, "Release Bundle release-bundles-v2/app/1.0.0 cannot be deleted in status DELETING")
	}
	deleted(ctx, "while the version is DELETING")
	item := work.WorkItem{
		Kind: bundlev2.DeleteKind, Key: key.String(),
		Payload: []byte(`{"repository":"release-bundles-v2","name":"app","version":"1.0.0","by":"admin","status":"COMPLETED"}`),
	}
	if err := api.Bundles.Deleter.Run(ctx, item); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Versions().Get(t.Context(), key); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("after the queue's run the version reads %v", err)
	}
	deleted(ctx, "after the delete", entry)
	// A caller who may read nothing sees no entry.
	nobody := accessapi.WithCaller(t.Context(), kernel.Principal{Name: "bob"}, &accessapitest.Decider{})
	deleted(nobody, "for a caller without Read")
	_, err = api.DeleteBundleVersion(ctx, record)
	wantAnswer(t, err, http.StatusNotFound, notFound)

	restored, err := api.RestoreBundleVersion(ctx, restore)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"repository_key": "release-bundles-v2", "release_bundle_name": "app", "release_bundle_version": "1.0.0", "created": fixedNow,
	}
	if code, body := written(t, restored.VisitRestoreBundleVersionResponse); code != 201 || !reflect.DeepEqual(body, want) {
		t.Fatalf("a restore answered %d %v, want %v", code, body, want)
	}
	if got := status("the restore"); got != model.VersionCompleted || len(ports.held) != 0 {
		t.Fatalf("after the restore the version is %s and the holds %v", got, ports.held)
	}
	deleted(ctx, "after the restore")
	_, err = api.RestoreBundleVersion(ctx, restore)
	wantAnswer(t, err, http.StatusConflict, exists)

	// A delete that waits answers 204 with the version gone.
	got, err = api.DeleteBundleVersion(ctx, waited)
	if err != nil {
		t.Fatal(err)
	}
	rec = httptest.NewRecorder()
	if err := got.VisitDeleteBundleVersionResponse(rec); err != nil || rec.Code != 204 || rec.Body.Len() != 0 {
		t.Fatalf("a delete that waits answered %d %q (%v)", rec.Code, rec.Body, err)
	}
	if _, err := store.Versions().Get(t.Context(), key); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("after a delete that waits the version reads %v", err)
	}
	deleted(ctx, "after the second delete", entry)
	_, err = api.DeleteBundleVersion(ctx, waited)
	wantAnswer(t, err, http.StatusNotFound, notFound)

	// The storing repository is the one the query names.
	other := "alpha-release-bundles-v2"
	elsewhere := restore
	elsewhere.Params.RepositoryKey = &other
	_, err = api.RestoreBundleVersion(ctx, elsewhere)
	wantAnswer(t, err, http.StatusNotFound, "No deleted Release Bundle to restore: alpha-release-bundles-v2/app/1.0.0")
	gone := record
	gone.Params.RepositoryKey = &other
	_, err = api.DeleteBundleVersion(ctx, gone)
	wantAnswer(t, err, http.StatusNotFound, "Record not found, repository: alpha-release-bundles-v2, name: app, version: 1.0.0")
	there, err := api.GetDeletedBundles(ctx, lifecyclegen.GetDeletedBundlesRequestObject{
		Params: lifecyclegen.GetDeletedBundlesParams{RepositoryKey: &other},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, body := written(t, there.VisitGetDeletedBundlesResponse); body["total"] != float64(0) {
		t.Fatalf("the deleted list of another repository answered %v", body)
	}

	// A fault of the store is a server error that names no cause.
	broken := api
	service := *api.Bundles
	service.Store = failingVersions{store}
	broken.Bundles = &service
	_, err = broken.RestoreBundleVersion(ctx, restore)
	wantAnswer(t, err, http.StatusInternalServerError, "internal error")
}

// TestUnitLifecycleDeleteForm: the deleted list refuses an order, a limit
// and an offset it does not take in the captured words, before it asks who
// calls, and takes each order it documents. A delete needs Delete on the
// bundle and a restore Create, each asked before anything is looked up, so
// a caller without it is refused for any name; the three need a user.
// Without the service they are not implemented.
func TestUnitLifecycleDeleteForm(t *testing.T) {
	type params = lifecyclegen.GetDeletedBundlesParams
	api, _, _ := newBundles(t)
	order := func(s string) params {
		o := lifecyclegen.GetDeletedBundlesParamsOrderBy(s)
		return params{OrderBy: &o}
	}
	zero, below, above, most, yes := 0, -1, 1001, 1000, true
	for name, c := range map[string]struct {
		params params
		text   string
	}{
		"an unknown order": {order("created"), "Bad request: [`Supported values for the 'order_by' parameter include {deleted_at, name, version}`]"},
		"no limit":         {params{Limit: &zero}, "Bad request: [`The 'limit' parameter must be a positive number`]"},
		"a limit below":    {params{Limit: &below}, "Bad request: [`The 'limit' parameter must be a positive number`]"},
		"a limit above":    {params{Limit: &above}, "Bad request: [`The 'limit' parameter must be less than or equal to 1000`]"},
		"an offset below":  {params{Offset: &below}, "Bad request: [`The 'offset' parameter must be a positive number or zero`]"},
	} {
		_, err := api.GetDeletedBundles(t.Context(), lifecyclegen.GetDeletedBundlesRequestObject{Params: c.params})
		if err == nil {
			t.Fatalf("%s was accepted", name)
		}
		wantAnswer(t, err, http.StatusBadRequest, c.text)
	}
	for name, p := range map[string]params{
		"by the deletion":  order("deleted_at"),
		"by name":          order("name"),
		"by version":       order("version"),
		"ascending":        {OrderBy: order("name").OrderBy, OrderAsc: &yes},
		"the widest limit": {Limit: &most, Offset: &most},
	} {
		got, err := api.GetDeletedBundles(adminCaller(t), lifecyclegen.GetDeletedBundlesRequestObject{Params: p})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if status, body := written(t, got.VisitGetDeletedBundlesResponse); status != 200 || body["total"] != float64(0) {
			t.Fatalf("%s answered %d %v", name, status, body)
		}
	}

	// A caller who holds nothing, and a service that fails if it is reached.
	nobody := accessapi.WithCaller(t.Context(), kernel.Principal{Name: "bob"}, &accessapitest.Decider{})
	api = LifecycleAPI{Bundles: &bundlev2.Service{}}
	record := lifecyclegen.DeleteBundleVersionRequestObject{Name: "app", Version: "1.0.0"}
	restore := lifecyclegen.RestoreBundleVersionRequestObject{Name: "app", Version: "1.0.0"}
	if _, err := api.DeleteBundleVersion(nobody, record); !errors.Is(err, kernel.ErrForbidden) {
		t.Errorf("a delete by a caller without Delete: %v", err)
	}
	if _, err := api.RestoreBundleVersion(nobody, restore); !errors.Is(err, kernel.ErrForbidden) {
		t.Errorf("a restore by a caller without Create: %v", err)
	}
	for name, ctx := range map[string]context.Context{
		"no caller": t.Context(),
		"anonymous": accessapi.WithCaller(t.Context(), kernel.Anonymous, &accessapitest.Decider{}),
	} {
		if _, err := api.DeleteBundleVersion(ctx, record); !errors.Is(err, kernel.ErrUnauthenticated) {
			t.Errorf("a delete with %s: %v, want 401", name, err)
		}
		if _, err := api.RestoreBundleVersion(ctx, restore); !errors.Is(err, kernel.ErrUnauthenticated) {
			t.Errorf("a restore with %s: %v, want 401", name, err)
		}
		if _, err := api.GetDeletedBundles(ctx, lifecyclegen.GetDeletedBundlesRequestObject{}); !errors.Is(err, kernel.ErrUnauthenticated) {
			t.Errorf("the deleted list with %s: %v, want 401", name, err)
		}
	}

	_, err := LifecycleAPI{}.DeleteBundleVersion(adminCaller(t), record)
	wantAnswer(t, err, http.StatusNotImplemented, "")
	_, err = LifecycleAPI{}.RestoreBundleVersion(adminCaller(t), restore)
	wantAnswer(t, err, http.StatusNotImplemented, "")
	_, err = LifecycleAPI{}.GetDeletedBundles(adminCaller(t), lifecyclegen.GetDeletedBundlesRequestObject{})
	wantAnswer(t, err, http.StatusNotImplemented, "")
}

// TestUnitLifecycleDeleteBindingError: a delete whose async is no boolean,
// and one whose body is not JSON, are refused while the request is bound
// in the words a create's are. Another parameter's error, a body that is
// too large, the removal of a tag and the deleted list reach the next
// handler unchanged.
func TestUnitLifecycleDeleteBindingError(t *testing.T) {
	var seen error
	handler := CreateBindingError(func(_ http.ResponseWriter, _ *http.Request, err error) { seen = err })
	const path = "/lifecycle/api/v2/release_bundle/records/app/1.0.0"
	record := func() *http.Request { return httptest.NewRequest(http.MethodDelete, path+"?async=perhaps", nil) }
	decode := fmt.Errorf("can't decode JSON body: %w", errors.New("unexpected end of JSON input"))
	format := func(name string) error {
		return &lifecyclegen.InvalidParamFormatError{ParamName: name, Err: errors.New("not a boolean")}
	}
	handler(httptest.NewRecorder(), record(), format("async"))
	wantAnswer(t, seen, http.StatusBadRequest, "Bad request: [`The 'async' must be true or false`]")
	handler(httptest.NewRecorder(), record(), decode)
	wantAnswer(t, seen, http.StatusBadRequest, "An error has occurred while attempting to parse the sent JSON")
	handler(httptest.NewRecorder(), httptest.NewRequest(http.MethodDelete, path+"/", nil), format("async"))
	wantAnswer(t, seen, http.StatusBadRequest, "Bad request: [`The 'async' must be true or false`]")
	for name, err := range map[string]error{
		"another parameter": format("is_remote_delete_by_distribution"),
		"a body too large":  fmt.Errorf("can't decode JSON body: %w", &http.MaxBytesError{Limit: 1}),
		"another failure":   errors.New("another failure"),
	} {
		handler(httptest.NewRecorder(), record(), err)
		if !errors.Is(seen, err) || errors.Is(seen, errMalformedJSON) {
			t.Errorf("%s: %v reached the next handler as %v", name, err, seen)
		}
	}
	for name, r := range map[string]*http.Request{
		"the removal of a tag":        httptest.NewRequest(http.MethodDelete, path+"/tag", nil),
		"the deleted list":            httptest.NewRequest(http.MethodGet, "/lifecycle/api/v2/release_bundle/records/deleted", nil),
		"the versions of a name":      httptest.NewRequest(http.MethodDelete, "/lifecycle/api/v2/release_bundle/records/app", nil),
		"another service's record":    httptest.NewRequest(http.MethodDelete, "/lifecycle/api/v2/promotion/records/app/1.0.0", nil),
		"the record by another verb":  httptest.NewRequest(http.MethodGet, path, nil),
		"a restore of the version":    httptest.NewRequest(http.MethodPost, path+"/restore", nil),
		"a promotion of the version":  httptest.NewRequest(http.MethodDelete, path+"/1700000000000", nil),
		"a path that only holds them": httptest.NewRequest(http.MethodDelete, "/lifecycle/api/v2/release_bundle/recordsx/app/1", nil),
	} {
		for _, err := range []error{decode, format("async")} {
			handler(httptest.NewRecorder(), r, err)
			if !errors.Is(seen, err) || errors.Is(seen, errMalformedJSON) {
				t.Errorf("%s: %v reached the next handler as %v", name, err, seen)
			}
		}
	}
}
