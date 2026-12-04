package retentionhttp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	artgen "github.com/weaveplatform/artifactweave/internal/platform/gen/artifactory"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/retention/core/archive"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
)

// ArchivePoliciesAPI implements the policy administration operations for both archive families.
type ArchivePoliciesAPI struct{ Policies *archive.Policies }

func archivePolicyError(ctx context.Context, err error) error {
	var response *apierror.Error
	switch {
	case err == nil:
		return nil
	case errors.As(err, &response):
		return err
	case errors.Is(err, kernel.ErrInvalid):
		return apierror.New(http.StatusBadRequest, err.Error())
	case errors.Is(err, kernel.ErrConflict):
		return apierror.New(http.StatusConflict, "Archive policy already exists")
	case errors.Is(err, kernel.ErrNotFound):
		return apierror.New(http.StatusNotFound, "Archive policy not found")
	default:
		httpkit.NoteCause(ctx, err)
		return apierror.New(http.StatusInternalServerError, "internal error")
	}
}

// KeepsArchivePolicyBody retains extension fields and distinguishes a missing
// enabled flag from an explicit false in request types that use bool.
func KeepsArchivePolicyBody(r *http.Request) bool {
	if r.Method != http.MethodPost && r.Method != http.MethodPut {
		return false
	}
	const smart = "/artifactory/api/archive/v2/packages/policies/"
	for _, prefix := range []string{smart, "/artifactory/api/retention/archive/policies/"} {
		if rest, ok := strings.CutPrefix(r.URL.Path, prefix); ok && rest != "" {
			if prefix != smart && rest == "convertToAql" && r.Method == http.MethodPost {
				return false
			}
			key, suffix, slash := strings.Cut(rest, "/")
			if !slash || (prefix == smart && key != "" && suffix == "enablement" && r.Method == http.MethodPost) {
				return true
			}
		}
	}
	return false
}

func (s ArchivePoliciesAPI) service(ctx context.Context) (*archive.Policies, error) {
	if s.Policies == nil {
		return nil, apierror.ErrNotImplemented
	}
	if _, err := kernel.RequireAuthenticated(ctx); err != nil {
		return nil, fmt.Errorf("archive policy caller: %w", err)
	}
	return s.Policies, nil
}

// CreateArchivePolicy creates a legacy cold-storage policy.
func (s ArchivePoliciesAPI) CreateArchivePolicy(ctx context.Context, req artgen.CreateArchivePolicyRequestObject) (artgen.CreateArchivePolicyResponseObject, error) {
	return s.writeLegacy(ctx, req.PolicyKey, req.Body, http.StatusCreated)
}

// UpdateArchivePolicy updates a legacy cold-storage policy.
func (s ArchivePoliciesAPI) UpdateArchivePolicy(ctx context.Context, req artgen.UpdateArchivePolicyRequestObject) (artgen.UpdateArchivePolicyResponseObject, error) {
	return s.writeLegacy(ctx, req.PolicyKey, req.Body, http.StatusOK)
}

func (s ArchivePoliciesAPI) writeLegacy(ctx context.Context, key string, body *artgen.ArchivePolicyRequest, code int) (archivePolicyReply, error) {
	svc, err := s.service(ctx)
	if err != nil {
		return archivePolicyReply{}, err
	}
	if body == nil {
		return archivePolicyReply{}, httpkit.BadRequestf("an archive policy body is required")
	}
	p, err := legacyArchiveInput(*body, httpkit.RawBody(ctx))
	if err != nil {
		return archivePolicyReply{}, archivePolicyError(ctx, err)
	}
	status, err := writeArchivePolicy(ctx, svc, key, p, code)
	if err != nil {
		return archivePolicyReply{}, archivePolicyError(ctx, err)
	}
	out, err := legacyPolicyWire(status)
	return archivePolicyReply{status: code, body: out}, archivePolicyError(ctx, err)
}

func legacyPolicyWire(status archive.PolicyStatus) (map[string]any, error) {
	return legacyArchiveWire(status.ArchivePolicy, status.LastRun, archiveMillis(status.NextRun))
}

// GetArchivePolicy reads the legacy definition and actual run state.
func (s ArchivePoliciesAPI) GetArchivePolicy(ctx context.Context, req artgen.GetArchivePolicyRequestObject) (artgen.GetArchivePolicyResponseObject, error) {
	svc, err := s.service(ctx)
	if err != nil {
		return nil, err
	}
	status, err := svc.Get(ctx, model.ArchiveRetentionV1, req.PolicyKey)
	if err != nil {
		return nil, archivePolicyError(ctx, err)
	}
	out, err := legacyPolicyWire(status)
	return archivePolicyReply{status: http.StatusOK, body: out}, archivePolicyError(ctx, err)
}

// GetAllArchivePolicies lists legacy definitions and their run state.
func (s ArchivePoliciesAPI) GetAllArchivePolicies(ctx context.Context, _ artgen.GetAllArchivePoliciesRequestObject) (artgen.GetAllArchivePoliciesResponseObject, error) {
	svc, err := s.service(ctx)
	if err != nil {
		return nil, err
	}
	all, err := svc.List(ctx, model.ArchiveRetentionV1, archive.ListOptions{})
	if err != nil {
		return nil, archivePolicyError(ctx, err)
	}
	out := make([]map[string]any, 0, len(all))
	for _, status := range all {
		row, err := legacyPolicyWire(status)
		if err != nil {
			return nil, archivePolicyError(ctx, err)
		}
		out = append(out, row)
	}
	return archivePolicyReply{status: http.StatusOK, body: out}, nil
}

// DeleteArchivePolicy removes only the legacy policy configuration.
func (s ArchivePoliciesAPI) DeleteArchivePolicy(ctx context.Context, req artgen.DeleteArchivePolicyRequestObject) (artgen.DeleteArchivePolicyResponseObject, error) {
	svc, err := s.service(ctx)
	if err != nil {
		return nil, err
	}
	if err := svc.Delete(ctx, model.ArchiveRetentionV1, req.PolicyKey); err != nil {
		return nil, archivePolicyError(ctx, err)
	}
	return artgen.DeleteArchivePolicy200TextResponse("Archive policy deleted"), nil
}

// CreateSmartArchivingPolicy creates a disabled smart definition.
func (s ArchivePoliciesAPI) CreateSmartArchivingPolicy(
	ctx context.Context,
	req artgen.CreateSmartArchivingPolicyRequestObject,
) (artgen.CreateSmartArchivingPolicyResponseObject, error) {
	return s.writeSmart(ctx, req.PolicyKey, req.Body, http.StatusCreated)
}

// UpdateSmartArchivingPolicy replaces the smart configuration.
func (s ArchivePoliciesAPI) UpdateSmartArchivingPolicy(
	ctx context.Context,
	req artgen.UpdateSmartArchivingPolicyRequestObject,
) (artgen.UpdateSmartArchivingPolicyResponseObject, error) {
	return s.writeSmart(ctx, req.PolicyKey, req.Body, http.StatusOK)
}

func (s ArchivePoliciesAPI) writeSmart(ctx context.Context, key string, body *artgen.SmartArchivingPolicy, code int) (archivePolicyReply, error) {
	svc, err := s.service(ctx)
	if err != nil {
		return archivePolicyReply{}, err
	}
	if body == nil {
		return archivePolicyReply{}, httpkit.BadRequestf("an archive policy body is required")
	}
	p, err := smartArchiveInput(*body, httpkit.RawBody(ctx))
	if err != nil {
		return archivePolicyReply{}, archivePolicyError(ctx, err)
	}
	status, err := writeArchivePolicy(ctx, svc, key, p, code)
	if err != nil {
		return archivePolicyReply{}, archivePolicyError(ctx, err)
	}
	out, err := smartArchiveWire(status.ArchivePolicy)
	return archivePolicyReply{status: code, body: out}, archivePolicyError(ctx, err)
}

func writeArchivePolicy(ctx context.Context, svc *archive.Policies, key string, p model.ArchivePolicy, code int) (archive.PolicyStatus, error) {
	var status archive.PolicyStatus
	var err error
	if code == http.StatusCreated {
		status, err = svc.Create(ctx, key, p)
	} else {
		status, err = svc.Update(ctx, key, p)
	}
	if err != nil {
		return archive.PolicyStatus{}, fmt.Errorf("write archive policy: %w", err)
	}
	return status, nil
}

// GetSmartArchivingPolicy reads an authorized smart definition.
func (s ArchivePoliciesAPI) GetSmartArchivingPolicy(ctx context.Context, req artgen.GetSmartArchivingPolicyRequestObject) (artgen.GetSmartArchivingPolicyResponseObject, error) {
	svc, err := s.service(ctx)
	if err != nil {
		return nil, err
	}
	status, err := svc.Get(ctx, model.ArchiveSmartV2, req.PolicyKey)
	if err != nil {
		return nil, archivePolicyError(ctx, err)
	}
	out, err := smartArchiveWire(status.ArchivePolicy)
	return archivePolicyReply{status: http.StatusOK, body: out}, archivePolicyError(ctx, err)
}

// GetAllSmartArchivingPolicies lists the caller's explicitly requested scope.
func (s ArchivePoliciesAPI) GetAllSmartArchivingPolicies(
	ctx context.Context,
	req artgen.GetAllSmartArchivingPoliciesRequestObject,
) (artgen.GetAllSmartArchivingPoliciesResponseObject, error) {
	svc, err := s.service(ctx)
	if err != nil {
		return nil, err
	}
	all, err := svc.List(ctx, model.ArchiveSmartV2, archive.ListOptions{ProjectKey: httpkit.Deref(req.Params.ProjectKey)})
	if err != nil {
		return nil, archivePolicyError(ctx, err)
	}
	out := make([]map[string]any, 0, len(all))
	for _, status := range all {
		row, err := smartArchiveWire(status.ArchivePolicy)
		if err != nil {
			return nil, archivePolicyError(ctx, err)
		}
		out = append(out, row)
	}
	return archivePolicyReply{status: http.StatusOK, body: out}, nil
}

// DeleteSmartArchivingPolicy removes only an idle smart policy configuration.
func (s ArchivePoliciesAPI) DeleteSmartArchivingPolicy(
	ctx context.Context,
	req artgen.DeleteSmartArchivingPolicyRequestObject,
) (artgen.DeleteSmartArchivingPolicyResponseObject, error) {
	svc, err := s.service(ctx)
	if err != nil {
		return nil, err
	}
	if err := svc.Delete(ctx, model.ArchiveSmartV2, req.PolicyKey); err != nil {
		return nil, archivePolicyError(ctx, err)
	}
	return artgen.DeleteSmartArchivingPolicy200Response{}, nil
}

// EnableDisableSmartArchivingPolicy changes the stored eligibility value.
func (s ArchivePoliciesAPI) EnableDisableSmartArchivingPolicy(
	ctx context.Context,
	req artgen.EnableDisableSmartArchivingPolicyRequestObject,
) (artgen.EnableDisableSmartArchivingPolicyResponseObject, error) {
	svc, err := s.service(ctx)
	if err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, httpkit.BadRequestf("an enablement body is required")
	}
	doc, err := archiveDocument(httpkit.RawBody(ctx), *req.Body)
	if err != nil || !doc.present("enabled") {
		return nil, httpkit.BadRequestf("enabled is required")
	}
	if err := svc.Enable(ctx, req.PolicyKey, req.Body.Enabled); err != nil {
		return nil, archivePolicyError(ctx, err)
	}
	return artgen.EnableDisableSmartArchivingPolicy200Response{}, nil
}

// ViewSmartArchivingPolicies projects the last and next runs of visible policies.
func (s ArchivePoliciesAPI) ViewSmartArchivingPolicies(
	ctx context.Context,
	req artgen.ViewSmartArchivingPoliciesRequestObject,
) (artgen.ViewSmartArchivingPoliciesResponseObject, error) {
	svc, err := s.service(ctx)
	if err != nil {
		return nil, err
	}
	q := archive.ListOptions{View: true, Key: httpkit.Deref(req.Params.PolicyKey)}
	for item := range strings.SplitSeq(httpkit.Deref(req.Params.ItemTypes), ",") {
		if item = strings.TrimSpace(item); item != "" {
			q.ItemTypes = append(q.ItemTypes, item)
		}
	}
	all, err := svc.List(ctx, model.ArchiveSmartV2, q)
	if err != nil {
		return nil, archivePolicyError(ctx, err)
	}
	out := make([]map[string]any, 0, len(all))
	for _, p := range all {
		row := map[string]any{"policyName": p.Key, "enabled": p.Enabled, "itemType": "package"}
		if next := archiveMillis(p.NextRun); next != nil {
			row["nextRunTime"] = *next
		}
		if run := p.LastRun; run != nil {
			data := map[string]any{"status": run.State, "dryRun": run.DryRun}
			if start := archiveMillis(run.Started); start != nil {
				data["lastRunTime"] = *start
			}
			row["lastRunData"] = data
		}
		out = append(out, row)
	}
	return archivePolicyReply{status: http.StatusOK, body: map[string]any{"policies": out}}, nil
}

func archiveMillis(t time.Time) *int64 {
	if t.IsZero() {
		return nil
	}
	return httpkit.PtrTo(t.UnixMilli())
}

// archivePolicyReply retains extensions that the generated closed structs discard.
type archivePolicyReply struct {
	status int
	body   any
}

func (r archivePolicyReply) write(w http.ResponseWriter) error {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(r.status)
	if err := json.NewEncoder(w).Encode(r.body); err != nil {
		return fmt.Errorf("encode archive policy response: %w", err)
	}
	return nil
}

func (r archivePolicyReply) VisitCreateArchivePolicyResponse(w http.ResponseWriter) error {
	return r.write(w)
}

func (r archivePolicyReply) VisitUpdateArchivePolicyResponse(w http.ResponseWriter) error {
	return r.write(w)
}

func (r archivePolicyReply) VisitGetArchivePolicyResponse(w http.ResponseWriter) error {
	return r.write(w)
}

func (r archivePolicyReply) VisitGetAllArchivePoliciesResponse(w http.ResponseWriter) error {
	return r.write(w)
}

func (r archivePolicyReply) VisitCreateSmartArchivingPolicyResponse(w http.ResponseWriter) error {
	return r.write(w)
}

func (r archivePolicyReply) VisitUpdateSmartArchivingPolicyResponse(w http.ResponseWriter) error {
	return r.write(w)
}

func (r archivePolicyReply) VisitGetSmartArchivingPolicyResponse(w http.ResponseWriter) error {
	return r.write(w)
}

func (r archivePolicyReply) VisitGetAllSmartArchivingPoliciesResponse(w http.ResponseWriter) error {
	return r.write(w)
}

func (r archivePolicyReply) VisitViewSmartArchivingPoliciesResponse(w http.ResponseWriter) error {
	return r.write(w)
}
