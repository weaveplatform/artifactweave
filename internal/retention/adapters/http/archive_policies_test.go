package retentionhttp

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	artgen "github.com/weaveplatform/artifactweave/internal/platform/gen/artifactory"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/platform/tx/memtx"
	"github.com/weaveplatform/artifactweave/internal/retention/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/retention/core/archive"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
)

func TestUnitArchivePolicyBodyRetentionIsLimitedToPolicyWrites(t *testing.T) {
	t.Parallel()
	const legacy = "/artifactory/api/retention/archive/policies"
	const smart = "/artifactory/api/archive/v2/packages/policies"
	for _, tc := range []struct {
		method, path string
		keep         bool
	}{
		{"POST", legacy + "/policy", true},
		{"PUT", smart + "/policy", true},
		{"POST", smart + "/policy/enablement", true},
		{"POST", legacy + "/convertToAql", false},
		{"POST", legacy + "/policy/trigger", false},
		{"PUT", smart + "/policy/enablement", false},
		{"GET", smart + "/policy", false},
	} {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			if got := KeepsArchivePolicyBody(httptest.NewRequest(tc.method, tc.path, nil)); got != tc.keep {
				t.Fatalf("keep body = %t, want %t", got, tc.keep)
			}
		})
	}
}

func TestUnitArchivePolicyRejectsMissingAndInvalidWireFields(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, raw, message string
	}{
		{"null policy object", "null", "expected a JSON object"},
		{"missing enabled", `{"key":"legacy","searchCriteriaForm":{}}`, "enabled is required"},
		{"null enabled", `{"key":"legacy","enabled":null,"searchCriteriaForm":{}}`, "enabled is required"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var body artgen.ArchivePolicyRequest
			if err := json.Unmarshal([]byte(tc.raw), &body); err != nil {
				t.Fatal(err)
			}
			_, err := legacyArchiveInput(body, []byte(tc.raw))
			if !errors.Is(err, kernel.ErrInvalid) || !strings.Contains(err.Error(), tc.message) {
				t.Fatalf("legacy policy input returned %v, want %q", err, tc.message)
			}
		})
	}
	for _, tc := range []struct {
		name, raw, message string
	}{
		{"null policy object", "null", "expected a JSON object"},
		{"missing package pattern", `{"key":"smart","searchCriteria":{"packageTypes":["npm"],"repos":["**"]}}`, "exactly one included package"},
		{"project policy cannot select other projects", `{"key":"smart","projectKey":"alpha","searchCriteria":{"packageTypes":["npm"],"repos":["**"],"includedPackages":["**"],"includedProjects":["beta"]}}`, "only global policies can select projects"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var body artgen.SmartArchivingPolicy
			if err := json.Unmarshal([]byte(tc.raw), &body); err != nil {
				t.Fatal(err)
			}
			_, err := smartArchiveInput(body, []byte(tc.raw))
			if !errors.Is(err, kernel.ErrInvalid) || !strings.Contains(err.Error(), tc.message) {
				t.Fatalf("smart policy input returned %v, want %q", err, tc.message)
			}
		})
	}
}

func TestUnitArchivePolicyLegacyWirePreservesBareFormAndOptionalFields(t *testing.T) {
	t.Parallel()
	a := ArchivePoliciesAPI{Policies: &archive.Policies{
		Store: inmem.New(memtx.New()), Authorize: func(context.Context) (archive.Authority, error) {
			return fullPolicy{}, nil
		},
	}}
	ctx := kernel.WithPrincipal(t.Context(), kernel.Principal{Name: "admin", Admin: true})
	stored := model.ArchivePolicy{
		Key: "legacy-wire", Family: model.ArchiveRetentionV1, Description: "retire packages",
		DurationMinutes: 45, ExpirationMonths: 2, SkipTrashcan: true,
		Criteria: []byte(`{"futureField":9007199254740993}`),
	}
	if err := a.Policies.Store.Archive().CreatePolicy(ctx, stored); err != nil {
		t.Fatal(err)
	}
	reply, err := a.GetArchivePolicy(ctx, artgen.GetArchivePolicyRequestObject{PolicyKey: stored.Key})
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	if err := reply.VisitGetArchivePolicyResponse(w); err != nil {
		t.Fatal(err)
	}
	const want = `{"description":"retire packages","durationInMinutes":45,"enabled":false,"expirationTimeInMonths":2,"key":"legacy-wire","searchCriteriaForm":{"futureField":9007199254740993},"skipTrashcan":true}`
	if w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != want {
		t.Fatalf("legacy response = %d %s, want %s", w.Code, w.Body, want)
	}

	const raw = `{"key":"legacy-wire","enabled":false,"searchCriteriaForm":{},"aqlQuery":null}`
	var input artgen.ArchivePolicyRequest
	if err := json.Unmarshal([]byte(raw), &input); err != nil {
		t.Fatal(err)
	}
	got, err := legacyArchiveInput(input, []byte(raw))
	if err != nil || string(got.Criteria) != `{"searchCriteriaForm":{}}` {
		t.Fatalf("a null alternative should not become part of the stored selection: %s, %v", got.Criteria, err)
	}
	input.CronExp = "0 0 11 * * ?"
	if _, err := a.UpdateArchivePolicy(ctx, artgen.UpdateArchivePolicyRequestObject{PolicyKey: stored.Key, Body: &input}); err != nil {
		t.Fatalf("typed request without preserved raw JSON: %v", err)
	}
}

func TestUnitArchivePolicyListReportsCorruptStoredDocuments(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		policy model.ArchivePolicy
		list   func(ArchivePoliciesAPI, context.Context) error
	}{
		{"malformed legacy criteria", model.ArchivePolicy{Family: model.ArchiveRetentionV1, Criteria: []byte("[]")}, func(a ArchivePoliciesAPI, ctx context.Context) error {
			_, err := a.GetAllArchivePolicies(ctx, artgen.GetAllArchivePoliciesRequestObject{})
			return err
		}},
		{"malformed smart criteria", model.ArchivePolicy{Family: model.ArchiveSmartV2, Criteria: []byte("[]")}, func(a ArchivePoliciesAPI, ctx context.Context) error {
			_, err := a.GetAllSmartArchivingPolicies(ctx, artgen.GetAllSmartArchivingPoliciesRequestObject{})
			return err
		}},
		{"malformed smart extensions", model.ArchivePolicy{Family: model.ArchiveSmartV2, Extensions: []byte("null")}, func(a ArchivePoliciesAPI, ctx context.Context) error {
			_, err := a.GetAllSmartArchivingPolicies(ctx, artgen.GetAllSmartArchivingPoliciesRequestObject{})
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			db := inmem.New(memtx.New())
			a := ArchivePoliciesAPI{Policies: &archive.Policies{
				Store: db, Authorize: func(context.Context) (archive.Authority, error) { return fullPolicy{}, nil },
			}}
			var logged error
			ctx := httpkit.WithCause(kernel.WithPrincipal(t.Context(), kernel.Principal{Name: "admin", Admin: true}), &logged)
			p := tc.policy
			p.Key = "corrupt-policy"
			if err := db.Archive().CreatePolicy(ctx, p); err != nil {
				t.Fatal(err)
			}
			err := tc.list(a, ctx)
			var response *apierror.Error
			if !errors.As(err, &response) || response.Status != http.StatusInternalServerError ||
				response.Message != "internal error" || !errors.Is(logged, kernel.ErrStore) {
				t.Fatalf("corrupt document response = %v, logged cause = %v", err, logged)
			}
		})
	}
}

func TestUnitArchivePolicyWriteRequiresBoundRequestBody(t *testing.T) {
	t.Parallel()
	a := ArchivePoliciesAPI{Policies: &archive.Policies{}}
	ctx := kernel.WithPrincipal(t.Context(), kernel.Principal{Name: "admin", Admin: true})
	_, legacy := a.CreateArchivePolicy(ctx, artgen.CreateArchivePolicyRequestObject{})
	_, smart := a.CreateSmartArchivingPolicy(ctx, artgen.CreateSmartArchivingPolicyRequestObject{})
	_, enable := a.EnableDisableSmartArchivingPolicy(ctx, artgen.EnableDisableSmartArchivingPolicyRequestObject{})
	for _, err := range []error{legacy, smart, enable} {
		var response *apierror.Error
		if !errors.As(err, &response) || response.Status != http.StatusBadRequest {
			t.Fatalf("missing request body returned %v", err)
		}
	}
	if _, err := (ArchivePoliciesAPI{}).GetArchivePolicy(ctx, artgen.GetArchivePolicyRequestObject{}); !errors.Is(err, apierror.ErrNotImplemented) {
		t.Fatalf("archive endpoint without policy service returned %v", err)
	}
}
