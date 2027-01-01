package releaseshttp

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"testing"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/api/accessapitest"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	lifecyclegen "github.com/weaveplatform/artifactweave/internal/platform/gen/lifecycle"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

// deletion is a delete of the promotion of the world's version created at
// created, as the path carries it.
func deletion(created string, params lifecyclegen.DeletePromotionParams) lifecyclegen.DeletePromotionRequestObject {
	return lifecyclegen.DeletePromotionRequestObject{Name: "app", Version: "1.0.0", Created: created, Params: params}
}

// rollback is a rollback of the world's version with body, "" for none.
func rollback(t *testing.T, body string, params lifecyclegen.RollbackPromotionParams) lifecyclegen.RollbackPromotionRequestObject {
	t.Helper()
	req := lifecyclegen.RollbackPromotionRequestObject{Name: "app", Version: "1.0.0", Params: params}
	if body != "" {
		var decoded lifecyclegen.RollbackPromotionJSONRequestBody
		if err := json.Unmarshal([]byte(body), &decoded); err != nil {
			t.Fatalf("decode %s: %v", body, err)
		}
		req.Body = &decoded
	}
	return req
}

// plainAnswer is the status and the body of a generated answer.
func plainAnswer(t *testing.T, visit visitor) (int, string) {
	t.Helper()
	rec := httptest.NewRecorder()
	if err := visit(rec); err != nil {
		t.Fatal(err)
	}
	return rec.Code, rec.Body.String()
}

// TestUnitLifecycleRemovalWithoutService: a delete and a rollback are not
// implemented in a process that has no promotion service.
func TestUnitLifecycleRemovalWithoutService(t *testing.T) {
	var api LifecycleAPI
	if _, err := api.DeletePromotion(adminCaller(t), deletion("1", lifecyclegen.DeletePromotionParams{})); !errors.Is(err, apierror.ErrNotImplemented) {
		t.Errorf("a delete without a service: %v", err)
	}
	_, err := api.RollbackPromotion(adminCaller(t), rollback(t, "", lifecyclegen.RollbackPromotionParams{}))
	if !errors.Is(err, apierror.ErrNotImplemented) {
		t.Errorf("a rollback without a service: %v", err)
	}
}

// TestUnitLifecycleDeletePromotion: a delete answers 200 with no body, and
// 204 only when the request sent async=false; the promotion and its files
// are gone before either. The permission is asked before the creation
// time's form, which is the route's 404 before any record is looked for.
func TestUnitLifecycleDeletePromotion(t *testing.T) {
	w := newPromotions(t)
	ctx := adminCaller(t)
	yes, no := true, false
	type params = lifecyclegen.DeletePromotionParams

	for name, c := range map[string]struct {
		params params
		status int
	}{
		"async left out": {params{}, http.StatusOK},
		"async=true":     {params{Async: &yes}, http.StatusOK},
		"async=false":    {params{Async: &no}, http.StatusNoContent},
	} {
		created := strconv.FormatInt(w.promoted(t, "DEV"), 10)
		if w.items.files["dev-local/x/f.txt"] != "one" {
			t.Fatalf("%s: the promotion placed %v", name, w.items.files)
		}
		w.items.pruned = nil
		got, err := w.api.DeletePromotion(ctx, deletion(created, c.params))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if status, body := plainAnswer(t, got.VisitDeletePromotionResponse); status != c.status || body != "" {
			t.Fatalf("%s: %d %q, want %d with no body", name, status, body, c.status)
		}
		if len(w.items.files) != 0 || !slices.Equal(w.items.pruned, []string{"dev-local/x"}) {
			t.Fatalf("%s: the delete left %v and pruned %v", name, w.items.files, w.items.pruned)
		}
		// It is gone: a second delete finds nothing.
		_, err = w.api.DeletePromotion(ctx, deletion(created, c.params))
		wantAnswer(t, err, http.StatusNotFound,
			"Promotion record not found, repository: release-bundles-v2, name: app, version: 1.0.0, created: "+created)
	}

	created := strconv.FormatInt(w.promoted(t, "DEV"), 10)
	_, err := w.api.DeletePromotion(ctx, deletion("yesterday", params{}))
	wantAnswer(t, err, http.StatusNotFound, "Not Found")
	project := "alpha"
	_, err = w.api.DeletePromotion(ctx, deletion(created, params{Project: &project}))
	wantAnswer(t, err, http.StatusNotFound,
		"Promotion record not found, repository: alpha-release-bundles-v2, name: app, version: 1.0.0, created: "+created)
	repository := "beta-release-bundles-v2"
	_, err = w.api.DeletePromotion(ctx, deletion(created, params{Project: &project, RepositoryKey: &repository}))
	wantAnswer(t, err, http.StatusNotFound,
		"Promotion record not found, repository: beta-release-bundles-v2, name: app, version: 1.0.0, created: "+created)

	// The permission comes first: a caller without it learns neither
	// whether the promotion exists nor whether its time is one.
	nobody := accessapi.WithCaller(t.Context(), kernel.Principal{Name: "bob"}, &accessapitest.Decider{})
	for _, at := range []string{created, "1", "yesterday"} {
		_, err = w.api.DeletePromotion(nobody, deletion(at, params{}))
		wantAnswer(t, err, http.StatusForbidden, "No permission to delete a Release Bundle in path: release-bundles-v2/app")
		anonymous := accessapi.WithCaller(t.Context(), kernel.Anonymous, &accessapitest.Decider{})
		if _, err := w.api.DeletePromotion(anonymous, deletion(at, params{})); !errors.Is(err, kernel.ErrUnauthenticated) {
			t.Errorf("a delete of %s by nobody: %v", at, err)
		}
		if _, err := w.api.DeletePromotion(t.Context(), deletion(at, params{})); !errors.Is(err, kernel.ErrUnauthenticated) {
			t.Errorf("a delete of %s without a caller: %v", at, err)
		}
	}
	if w.items.files["dev-local/x/f.txt"] != "one" {
		t.Fatalf("a refused delete left %v", w.items.files)
	}

	w.store.fail["Get"] = true
	_, err = w.api.DeletePromotion(ctx, deletion(created, params{}))
	wantAnswer(t, err, http.StatusInternalServerError, "internal error")
	if w.items.files["dev-local/x/f.txt"] != "one" {
		t.Fatalf("a failed delete left %v", w.items.files)
	}
}

// TestUnitLifecycleRollbackPromotion: a rollback answers its seven members,
// the two of the stage it leaves the version at empty when there is none,
// with 200, and 201 only when the request sent async=false. The stage is
// from_stage or else from_environment, and the body is optional.
func TestUnitLifecycleRollbackPromotion(t *testing.T) {
	w := newPromotions(t)
	ctx := adminCaller(t)
	yes, no := true, false
	str := func(s string) *string { return &s }
	type params = lifecyclegen.RollbackPromotionParams
	answer := func(from, to string) map[string]any {
		return map[string]any{
			"repository_key": "release-bundles-v2", "release_bundle_name": "app", "release_bundle_version": "1.0.0",
			"rollback_from_environment": from, "rollback_from_stage": from,
			"rollback_to_environment": to, "rollback_to_stage": to,
		}
	}
	w.promoted(t, "DEV")
	w.promoted(t, "PROD")

	// Nothing of these reaches a promotion.
	_, err := w.api.RollbackPromotion(ctx, rollback(t, "", params{}))
	wantAnswer(t, err, http.StatusBadRequest, "Parameter from_stage must be provided")
	_, err = w.api.RollbackPromotion(ctx, rollback(t, `{}`, params{FromStage: str(""), FromEnvironment: str("")}))
	wantAnswer(t, err, http.StatusBadRequest, "Parameter from_stage must be provided")
	_, err = w.api.RollbackPromotion(ctx, rollback(t, "", params{FromStage: str("DEV")}))
	wantAnswer(t, err, http.StatusBadRequest,
		"Invalid rollback request for Release Bundle release-bundles-v2/app/1.0.0: the latest promotion is at the stage PROD, not DEV")
	// from_stage wins over from_environment.
	_, err = w.api.RollbackPromotion(ctx, rollback(t, "", params{FromStage: str("DEV"), FromEnvironment: str("PROD")}))
	wantAnswer(t, err, http.StatusBadRequest,
		"Invalid rollback request for Release Bundle release-bundles-v2/app/1.0.0: the latest promotion is at the stage PROD, not DEV")
	_, err = w.api.RollbackPromotion(ctx, rollback(t, `{"overwrite_strategy":"sometimes"}`, params{FromStage: str("PROD")}))
	wantAnswer(t, err, http.StatusBadRequest, "Failed to rollback from PROD Release Bundle: release-bundles-v2/app/1.0.0")
	request := rollback(t, "", params{FromStage: str("PROD")})
	request.Version = "9"
	_, err = w.api.RollbackPromotion(ctx, request)
	wantAnswer(t, err, http.StatusBadRequest, "No promotions found to rollback Release Bundle: release-bundles-v2/app/9")
	_, err = w.api.RollbackPromotion(ctx, rollback(t, "", params{FromStage: str("PROD"), Project: str("alpha")}))
	wantAnswer(t, err, http.StatusBadRequest, "No promotions found to rollback Release Bundle: alpha-release-bundles-v2/app/1.0.0")

	// The same refusal for a version that exists and one that does not,
	// and with or without a stage.
	nobody := accessapi.WithCaller(t.Context(), kernel.Principal{Name: "bob"}, &accessapitest.Decider{})
	for _, version := range []string{"1.0.0", "9"} {
		for _, p := range []params{{}, {FromStage: str("PROD")}} {
			request := rollback(t, "", p)
			request.Version = version
			_, err = w.api.RollbackPromotion(nobody, request)
			wantAnswer(t, err, http.StatusForbidden, "No permission to read a Release Bundle in path: release-bundles-v2/app")
			if _, err := w.api.RollbackPromotion(t.Context(), request); !errors.Is(err, kernel.ErrUnauthenticated) {
				t.Errorf("a rollback of %s without a caller: %v", version, err)
			}
		}
	}
	if len(w.items.files) != 2 {
		t.Fatalf("the refused rollbacks left %v", w.items.files)
	}

	got, err := w.api.RollbackPromotion(ctx, rollback(t, "", params{FromStage: str("PROD")}))
	if err != nil {
		t.Fatal(err)
	}
	status, body := answered(t, got.VisitRollbackPromotionResponse)
	if want := answer("PROD", "DEV"); status != http.StatusOK || !reflect.DeepEqual(body, want) {
		t.Fatalf("a rollback: %d %v, want 200 %v", status, body, want)
	}
	if _, left := w.items.files["prod-local/x/f.txt"]; left || w.items.files["dev-local/x/f.txt"] != "one" {
		t.Fatalf("after the rollback from PROD the targets hold %v", w.items.files)
	}

	w.promoted(t, "PROD")
	got, err = w.api.RollbackPromotion(ctx, rollback(t, `{"overwrite_strategy":"all"}`, params{FromEnvironment: str("PROD"), Async: &yes}))
	if err != nil {
		t.Fatal(err)
	}
	status, body = answered(t, got.VisitRollbackPromotionResponse)
	if want := answer("PROD", "DEV"); status != http.StatusOK || !reflect.DeepEqual(body, want) {
		t.Fatalf("a rollback with async=true: %d %v, want 200 %v", status, body, want)
	}

	got, err = w.api.RollbackPromotion(ctx, rollback(t, `{}`, params{FromStage: str("DEV"), FromEnvironment: str("PROD"), Async: &no}))
	if err != nil {
		t.Fatal(err)
	}
	status, body = answered(t, got.VisitRollbackPromotionResponse)
	if want := answer("DEV", ""); status != http.StatusCreated || !reflect.DeepEqual(body, want) {
		t.Fatalf("a rollback with async=false: %d %v, want 201 %v", status, body, want)
	}
	if len(w.items.files) != 0 {
		t.Fatalf("after the last rollback the targets hold %v", w.items.files)
	}

	w.promoted(t, "DEV")
	w.store.fail["List"] = true
	_, err = w.api.RollbackPromotion(ctx, rollback(t, "", params{FromStage: str("DEV")}))
	wantAnswer(t, err, http.StatusInternalServerError, "internal error")
}

// TestUnitLifecycleRollbackBindingError: a rollback whose body is not JSON
// is refused while it is bound, with the text a create gets, with or
// without the trailing slash; a delete of a promotion has no body to bind.
func TestUnitLifecycleRollbackBindingError(t *testing.T) {
	var seen error
	handler := CreateBindingError(func(_ http.ResponseWriter, _ *http.Request, err error) { seen = err })
	decode := fmt.Errorf("can't decode JSON body: %w", errors.New("unexpected end of JSON input"))
	for _, path := range []string{"/lifecycle/api/v2/promotion/rollback/app/1", "/lifecycle/api/v2/promotion/rollback/app/1/"} {
		handler(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, path, nil), decode)
		if !errors.Is(seen, errMalformedJSON) {
			t.Errorf("a rollback at %s that is not JSON: %v", path, seen)
		}
	}
	handler(httptest.NewRecorder(), httptest.NewRequest(http.MethodDelete, "/lifecycle/api/v2/promotion/records/app/1/2", nil), decode)
	if !errors.Is(seen, decode) || errors.Is(seen, errMalformedJSON) {
		t.Errorf("a delete reached the next handler as %v", seen)
	}
}
