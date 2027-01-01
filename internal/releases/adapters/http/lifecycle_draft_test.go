package releaseshttp

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/api/accessapitest"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	lifecyclegen "github.com/weaveplatform/artifactweave/internal/platform/gen/lifecycle"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/releases/core/bundlev2"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
)

// updateRequest is an update with body decoded as the generated server
// decodes it.
func updateRequest(t *testing.T, body string, params lifecyclegen.UpdateBundleVersionParams) lifecyclegen.UpdateBundleVersionRequestObject {
	t.Helper()
	var decoded lifecyclegen.UpdateBundleVersionJSONRequestBody
	if err := json.Unmarshal([]byte(body), &decoded); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	return lifecyclegen.UpdateBundleVersionRequestObject{Params: params, Body: &decoded}
}

// written is the status and the JSON object a response writes.
func written(t *testing.T, visit func(http.ResponseWriter) error) (int, map[string]any) {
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

const (
	draftCreate = `{"release_bundle_name":"app","release_bundle_version":"1.0.0","draft":true,` + fromArtifact + `}`
	addSecond   = `{"release_bundle_name":"app","release_bundle_version":"1.0.0","add_sources":[` +
		`{"source_type":"artifacts","artifacts":[{"path":"libs-local/app/b.txt"}]}]}`
	fixedNow = "2026-12-30T19:24:33.091Z"
)

// TestUnitLifecycleDraft: a create with draft true answers draft true; an
// update answers 200 with the captured body, the count only when the
// request waited or was a dry run, and does not read the signing header; a
// finalize answers 200 with the captured body and leaves the version
// signed and without its unsigned document. A version that is no draft is
// refused by each operation in its own captured words, an unknown one with
// the captured 404, and an unknown pair at finalize with its 404.
func TestUnitLifecycleDraft(t *testing.T) {
	type params = lifecyclegen.UpdateBundleVersionParams
	api, store, ports := newBundles(t)
	ports.more = map[string]string{"libs-local/app/b.txt": "sha-b"}
	ctx := adminCaller(t)
	yes, no, nope := true, false, "nope"
	key := model.VersionKey{Repository: "release-bundles-v2", Name: "app", Version: "1.0.0"}
	named := map[string]any{"repository_key": "release-bundles-v2", "release_bundle_name": "app", "release_bundle_version": "1.0.0"}
	with := func(more map[string]any) map[string]any {
		out := map[string]any{}
		for k, v := range named {
			out[k] = v
		}
		for k, v := range more {
			out[k] = v
		}
		return out
	}

	created, err := api.CreateBundleVersion(ctx, createRequest(t, draftCreate, lifecyclegen.CreateBundleVersionParams{Async: &no}))
	if err != nil {
		t.Fatal(err)
	}
	if status, body := written(t, created.VisitCreateBundleVersionResponse); status != 201 ||
		!reflect.DeepEqual(body, with(map[string]any{"draft": true, "created": fixedNow})) {
		t.Fatalf("a draft's create answered %d %v", status, body)
	}
	if v, err := store.Versions().Get(t.Context(), key); err != nil || !v.Draft() {
		t.Fatalf("the draft is recorded %+v (%v)", v, err)
	}

	for name, c := range map[string]struct {
		params params
		want   map[string]any
	}{
		"a dry run":            {params{DryRun: &yes}, with(map[string]any{"draft": true, "updated": fixedNow, "added_artifacts_count": float64(1)})},
		"a dry run that waits": {params{DryRun: &yes, Async: &no}, with(map[string]any{"draft": true, "updated": fixedNow, "added_artifacts_count": float64(1)})},
	} {
		got, err := api.UpdateBundleVersion(ctx, updateRequest(t, addSecond, c.params))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if status, body := written(t, got.VisitUpdateBundleVersionResponse); status != 200 || !reflect.DeepEqual(body, c.want) {
			t.Fatalf("%s answered %d %v, want %v", name, status, body, c.want)
		}
		if v, err := store.Versions().Get(t.Context(), key); err != nil || v.ArtifactCount != 1 {
			t.Fatalf("%s left %+v (%v)", name, v, err)
		}
	}
	// The header names a pair that is not there, and is not read.
	updated, err := api.UpdateBundleVersion(ctx, updateRequest(t, addSecond, params{Async: &no, XJFrogSigningKeyName: &nope}))
	if err != nil {
		t.Fatal(err)
	}
	if status, body := written(t, updated.VisitUpdateBundleVersionResponse); status != 200 ||
		!reflect.DeepEqual(body, with(map[string]any{"draft": true, "updated": fixedNow, "added_artifacts_count": float64(1)})) {
		t.Fatalf("an update that waits answered %d %v", status, body)
	}
	if v, err := store.Versions().Get(t.Context(), key); err != nil || v.ArtifactCount != 2 || !v.Draft() {
		t.Fatalf("after the update the draft is %+v (%v)", v, err)
	}
	// The same file again, by default: no count in the answer.
	updated, err = api.UpdateBundleVersion(ctx, updateRequest(t, addSecond, params{}))
	if err != nil {
		t.Fatal(err)
	}
	if status, body := written(t, updated.VisitUpdateBundleVersionResponse); status != 200 ||
		!reflect.DeepEqual(body, with(map[string]any{"draft": true, "updated": fixedNow})) {
		t.Fatalf("an update by default answered %d %v", status, body)
	}
	updated, err = api.UpdateBundleVersion(ctx, updateRequest(t, addSecond, params{Async: &no}))
	if err != nil {
		t.Fatal(err)
	}
	if _, body := written(t, updated.VisitUpdateBundleVersionResponse); body["added_artifacts_count"] != float64(0) {
		t.Fatalf("an update that adds nothing answered %v", body)
	}

	const (
		unknown   = "Record not found, repository: release-bundles-v2, name: app, version: 9"
		notUpdate = "Only draft Release Bundles can be updated"
		notFinal  = "Only draft Release Bundles can be finalized"
	)
	absent := strings.Replace(addSecond, "1.0.0", "9", 1)
	_, err = api.UpdateBundleVersion(ctx, updateRequest(t, absent, params{}))
	wantAnswer(t, err, http.StatusNotFound, unknown)
	_, err = api.FinalizeBundleVersion(ctx, lifecyclegen.FinalizeBundleVersionRequestObject{Name: "app", Version: "9"})
	wantAnswer(t, err, http.StatusNotFound, unknown)
	_, err = api.FinalizeBundleVersion(ctx, lifecyclegen.FinalizeBundleVersionRequestObject{
		Name: "app", Version: "1.0.0", Params: lifecyclegen.FinalizeBundleVersionParams{XJFrogSigningKeyName: &nope},
	})
	wantAnswer(t, err, http.StatusNotFound, "Key-pair nope not found")
	if v, err := store.Versions().Get(t.Context(), key); err != nil || !v.Draft() {
		t.Fatalf("after a finalize for an unknown pair the draft is %+v (%v)", v, err)
	}

	finalized, err := api.FinalizeBundleVersion(ctx, lifecyclegen.FinalizeBundleVersionRequestObject{
		Name: "app", Version: "1.0.0", Params: lifecyclegen.FinalizeBundleVersionParams{Async: &no},
	})
	if err != nil {
		t.Fatal(err)
	}
	status, body := written(t, finalized.VisitFinalizeBundleVersionResponse)
	at, _ := body["updated"].(string)
	if _, err := time.Parse(createdLayout, at); err != nil || status != 200 || len(body) != 4 || body["repository_key"] != "release-bundles-v2" ||
		body["release_bundle_name"] != "app" || body["release_bundle_version"] != "1.0.0" {
		t.Fatalf("a finalize answered %d %v (%v)", status, body, err)
	}
	v, err := store.Versions().Get(t.Context(), key)
	if err != nil || v.Status != model.VersionCompleted || v.KeyName != model.DefaultKeyName || v.ManifestSHA256 == "" {
		t.Fatalf("the finalized version is %+v (%v)", v, err)
	}
	if _, signed := ports.content[key.Repository+"/"+key.ManifestPath()]; !signed {
		t.Fatalf("the finalized version has no signed statement; put %q", ports.put)
	}
	if _, kept := ports.content[key.Repository+"/"+key.DraftPath()]; kept {
		t.Fatal("the finalized version kept its unsigned document")
	}
	_, err = api.FinalizeBundleVersion(ctx, lifecyclegen.FinalizeBundleVersionRequestObject{Name: "app", Version: "1.0.0"})
	wantAnswer(t, err, http.StatusForbidden, notFinal)
	_, err = api.UpdateBundleVersion(ctx, updateRequest(t, addSecond, params{}))
	wantAnswer(t, err, http.StatusForbidden, notUpdate)

	// A finalize by default answers once the version is signed.
	second := strings.Replace(draftCreate, "1.0.0", "2.0.0", 1)
	if _, err = api.CreateBundleVersion(ctx, createRequest(t, second, lifecyclegen.CreateBundleVersionParams{})); err != nil {
		t.Fatal(err)
	}
	finalized, err = api.FinalizeBundleVersion(ctx, lifecyclegen.FinalizeBundleVersionRequestObject{Name: "app", Version: "2.0.0"})
	if err != nil {
		t.Fatal(err)
	}
	if status, body := written(t, finalized.VisitFinalizeBundleVersionResponse); status != 200 || body["updated"] != fixedNow {
		t.Fatalf("a finalize by default answered %d %v", status, body)
	}
	key.Version = "2.0.0"
	if v, err := store.Versions().Get(t.Context(), key); err != nil || v.Status != model.VersionStarted {
		t.Fatalf("after a finalize by default the version is %+v (%v)", v, err)
	}
}

// TestUnitLifecycleDraftForm: each refusal of an update's form has its
// status and text and comes before the caller's permission is asked; what
// a form may be reaches the permission check, which refuses a caller
// without Create for an update and a finalize alike, and a request without
// a caller with 401. Without the service both are not implemented.
func TestUnitLifecycleDraftForm(t *testing.T) {
	type params = lifecyclegen.UpdateBundleVersionParams
	resolution := func(s string) params {
		r := lifecyclegen.UpdateBundleVersionParamsConflictResolution(s)
		return params{ConflictResolution: &r}
	}
	const (
		parse     = "An error has occurred while attempting to parse the sent JSON"
		noSources = "Bad request: ['Missing or empty 'add_sources' field']"
	)
	// A caller who holds nothing, and a service that fails if it is reached.
	nobody := accessapi.WithCaller(t.Context(), kernel.Principal{Name: "bob"}, &accessapitest.Decider{})
	api := LifecycleAPI{Bundles: &bundlev2.Service{}}
	filtered := func(member string, n int) string {
		return `{"release_bundle_name":"app","release_bundle_version":"1.0.0","filters":{"` + member + `":[` + strings.Repeat("{},", n-1) + `{}]},` +
			`"add_sources":[{"source_type":"aql","aql":"q"}]}`
	}
	for name, c := range map[string]struct {
		body   string
		params params
		status int
		text   string
	}{
		"no name":                   {`{"release_bundle_version":"1","add_sources":[{"source_type":"aql","aql":"q"}]}`, params{}, 400, "Bad request: [`The 'release_bundle_name' must be non-null`]"},
		"no version":                {`{"release_bundle_name":"app","add_sources":[{"source_type":"aql","aql":"q"}]}`, params{}, 400, "Bad request: [`The 'release_bundle_version' must be non-null`]"},
		"no name and no version":    {`{"add_sources":[{"source_type":"aql","aql":"q"}]}`, params{}, 400, "Bad request: [`The 'release_bundle_version' must be non-null`, `The 'release_bundle_name' must be non-null`]"},
		"nothing at all":            {`{}`, params{}, 400, "Bad request: [`The 'release_bundle_version' must be non-null`, `The 'release_bundle_name' must be non-null`]"},
		"no sources":                {`{"release_bundle_name":"app","release_bundle_version":"1"}`, params{}, 400, noSources},
		"an empty list of sources":  {`{"release_bundle_name":"app","release_bundle_version":"1","add_sources":[]}`, params{}, 400, noSources},
		"filters without sources":   {`{"release_bundle_name":"app","release_bundle_version":"1","filters":{"included":[{"path":"**"}]}}`, params{}, 400, noSources},
		"an unknown source type":    {`{"release_bundle_name":"app","release_bundle_version":"1","add_sources":[{"source_type":"files"}]}`, params{}, 400, "Bad request: [`Supported values for 'source_type': {aql, builds, artifacts, release_bundles, packages}`]"},
		"a blank query":             {`{"release_bundle_name":"app","release_bundle_version":"1","add_sources":[{"source_type":"aql","aql":" "}]}`, params{}, 400, "Bad request: [`The 'aql' must be non-blank`]"},
		"too many included filters": {filtered("included", 51), params{}, 400, "Bad request: [`The 'included' must not contain more than 50 items`]"},
		"too many excluded filters": {filtered("excluded", 51), params{}, 400, "Bad request: [`The 'excluded' must not contain more than 50 items`]"},
		"an unknown conflict resolution": {
			addSecond, resolution("zz"), 400,
			"Bad request: [`Supported values for the 'conflict_resolution' parameter include {automatic, manual}`]",
		},
	} {
		_, err := api.UpdateBundleVersion(nobody, updateRequest(t, c.body, c.params))
		var typed *apierror.Error
		if !errors.As(err, &typed) || typed.Status != c.status || typed.Message != c.text {
			t.Errorf("%s: %v, want %d %q", name, err, c.status, c.text)
		}
	}
	_, err := api.UpdateBundleVersion(nobody, lifecyclegen.UpdateBundleVersionRequestObject{})
	wantAnswer(t, err, http.StatusBadRequest, parse)

	for name, c := range map[string]struct {
		body   string
		params params
	}{
		"one source":    {addSecond, params{}},
		"automatic":     {addSecond, resolution("automatic")},
		"manual":        {addSecond, resolution("manual")},
		"fifty filters": {filtered("excluded", 50), params{}},
		"every source type": {`{"release_bundle_name":"app","release_bundle_version":"1","add_sources":[
			{"source_type":"aql","aql":"q"},{"source_type":"artifacts","artifacts":[{"path":"r/p"}]},
			{"source_type":"builds","builds":[{"build_name":"b","build_number":"1"}]},
			{"source_type":"packages","packages":[{"package_name":"p","package_version":"1","package_type":"npm","repository_key":"r"}]},
			{"source_type":"release_bundles","release_bundles":[{"release_bundle_name":"a","release_bundle_version":"1"}]}]}`, params{}},
	} {
		_, err := api.UpdateBundleVersion(nobody, updateRequest(t, c.body, c.params))
		if !errors.Is(err, kernel.ErrForbidden) {
			t.Errorf("%s: %v, want the permission's refusal", name, err)
		}
	}
	finalize := lifecyclegen.FinalizeBundleVersionRequestObject{Name: "app", Version: "1.0.0"}
	if _, err := api.FinalizeBundleVersion(nobody, finalize); !errors.Is(err, kernel.ErrForbidden) {
		t.Errorf("a finalize by a caller without Create: %v", err)
	}
	for name, ctx := range map[string]context.Context{
		"no caller": t.Context(),
		"anonymous": accessapi.WithCaller(t.Context(), kernel.Anonymous, &accessapitest.Decider{}),
	} {
		if _, err := api.UpdateBundleVersion(ctx, updateRequest(t, addSecond, params{})); !errors.Is(err, kernel.ErrUnauthenticated) {
			t.Errorf("an update with %s: %v, want 401", name, err)
		}
		if _, err := api.FinalizeBundleVersion(ctx, finalize); !errors.Is(err, kernel.ErrUnauthenticated) {
			t.Errorf("a finalize with %s: %v, want 401", name, err)
		}
	}
	_, err = LifecycleAPI{}.UpdateBundleVersion(adminCaller(t), updateRequest(t, addSecond, params{}))
	wantAnswer(t, err, http.StatusNotImplemented, "")
	_, err = LifecycleAPI{}.FinalizeBundleVersion(adminCaller(t), finalize)
	wantAnswer(t, err, http.StatusNotImplemented, "")

	// A source filter keeps the members it was sent with, an empty one too.
	sent := `{"included":[{"package_type":"generic","package_name":"","sha256":"abc"},{}],"excluded":[{"path":"**/q"}]}`
	var decoded lifecyclegen.BundleSourceFilters
	if err := json.Unmarshal([]byte(sent), &decoded); err != nil {
		t.Fatal(err)
	}
	filters, err := sourceFilters(&decoded)
	if err != nil {
		t.Fatal(err)
	}
	kept, err := json.Marshal(filters)
	if err != nil || string(kept) != sent {
		t.Fatalf("the filters are kept as %s (%v), want %s", kept, err, sent)
	}
	if none, err := sourceFilters(nil); err != nil || !none.Empty() {
		t.Fatalf("no filters = %+v, %v", none, err)
	}
}
