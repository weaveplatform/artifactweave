package evidencehttp

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/attest"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	evidencegen "github.com/weaveplatform/artifactweave/internal/platform/gen/evidence"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

// leadOf answers one package version's lead and no other.
type leadOf struct {
	asked string
	lead  artifactsapi.LeadFile
}

func (l leadOf) LeadFile(_ context.Context, repository, name, version string) (artifactsapi.LeadFile, error) {
	if got := repository + " " + name + " " + version; got != l.asked {
		return artifactsapi.LeadFile{}, fmt.Errorf("lead of %s: %w", got, kernel.ErrNotFound)
	}
	return l.lead, nil
}

// runOf answers one build run's document and no other.
type runOf struct {
	asked   string
	subject artifactsapi.EvidenceSubject
}

func (b runOf) BuildSubject(_ context.Context, project, name, number, started string) (artifactsapi.EvidenceSubject, error) {
	if got := project + " " + name + " " + number + " " + started; got != b.asked {
		return artifactsapi.EvidenceSubject{}, fmt.Errorf("run %s: %w", got, kernel.ErrNotFound)
	}
	return b.subject, nil
}

func (runOf) BuildRepository(string) string { return "artifactory-build-info" }

func prepareBody(subject evidencegen.SubjectInput) *evidencegen.PrepareEvidenceJSONRequestBody {
	return &evidencegen.PrepareEvidenceJSONRequestBody{
		Predicate: json.RawMessage(`{"approved":true}`), PredicateType: "https://slsa.dev/provenance/v1", Subject: subject,
	}
}

// refusalOf is the status and message of err, which must be an API error.
func refusalOf(t *testing.T, err error) (int, string) {
	t.Helper()
	var typed *apierror.Error
	if !errors.As(err, &typed) {
		t.Errorf("%v is not an API error", err)
		return 0, ""
	}
	return typed.Status, typed.Message
}

// TestUnitPrepareRoute: the answer carries the route to post to, the
// statement as the envelope's payload and its payload type, the request's
// attachment with its digest, and the pre-authentication encoding only
// when the request asks for it. Every member of the request reaches the
// service by its own name.
func TestUnitPrepareRoute(t *testing.T) {
	api, _, admin := subjectAPI(t)
	ctx := admin(t.Context())
	file := artifactsapi.EvidenceSubject{
		Repository: "libs-local", Class: repo.Local, Path: "org/app.jar", SHA256: hexSHA(subjectContent), Size: int64(len(subjectContent)),
	}
	api.Service.Leads = leadOf{asked: "pkgs pkg 1.0", lead: artifactsapi.LeadFile{Repository: "libs-local", Path: "org/app.jar"}}
	api.Service.Builds = runOf{asked: "p1 app 7 1700000000", subject: file}
	prepare := func(body *evidencegen.PrepareEvidenceJSONRequestBody, pae string) (evidencegen.PrepareEvidence200JSONResponse, error) {
		t.Helper()
		req := evidencegen.PrepareEvidenceRequestObject{Body: body}
		if pae != "" {
			req.Params.IncludePae = httpkit.PtrTo(evidencegen.PrepareEvidenceParamsIncludePae(pae))
		}
		res, err := api.PrepareEvidence(ctx, req)
		if err != nil {
			return evidencegen.PrepareEvidence200JSONResponse{}, err
		}
		return res.(evidencegen.PrepareEvidence200JSONResponse), nil //nolint:forcetypeassert // the one success response
	}

	artifact := evidencegen.SubjectInput{SubjectType: "artifact", RepoPath: httpkit.PtrTo("libs-local/org/app.jar")}
	body := prepareBody(artifact)
	body.Markdown, body.ProviderId = httpkit.PtrTo("# ok"), httpkit.PtrTo("ci")
	body.Attachments = &[]evidencegen.AttachmentInput{{Repository: "libs-local", Path: "org/app.jar"}}
	res, err := prepare(body, "")
	if err != nil {
		t.Fatal(err)
	}
	wantPayload := `{"_type":"https://in-toto.io/Statement/v1","subject":[{"digest":{"sha256":"` + hexSHA(subjectContent) + `"}}],` +
		`"predicateType":"https://slsa.dev/provenance/v1","predicate":{"approved":true},` +
		`"createdAt":"2026-03-01T12:00:00.000Z","createdBy":"admin","markdown":"# ok",` +
		`"attachments":[{"name":"app.jar","sha256":"` + hexSHA(subjectContent) + `"}]}`
	rendered, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	wantBody := `{"attachments":[{"path":"org/app.jar","repository":"libs-local","sha256":"` + hexSHA(subjectContent) + `"}],` +
		`"dsse_payload":"` + base64.StdEncoding.EncodeToString([]byte(wantPayload)) + `","dsse_payload_type":"application/vnd.in-toto+json",` +
		`"post_url":"/evidence/api/v1/subject/libs-local/org/app.jar?providerId=ci"}`
	if string(rendered) != wantBody {
		t.Errorf("the answer\n%s, want\n%s", rendered, wantBody)
	}
	rec := httptest.NewRecorder()
	if err := res.VisitPrepareEvidenceResponse(rec); err != nil || rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "application/json" {
		t.Errorf("the answer is written as %d %q, %v", rec.Code, rec.Header().Get("Content-Type"), err)
	}

	// The pre-authentication encoding, only when asked for.
	for pae, want := range map[string]bool{"": false, "false": false, "true": true} {
		res, err := prepare(prepareBody(artifact), pae)
		if err != nil {
			t.Errorf("include_pae=%q: %v", pae, err)
			continue
		}
		if (res.PreAuthenticationEncoding != nil) != want || res.Attachments != nil {
			t.Errorf("include_pae=%q: encoding %v, attachments %v", pae, res.PreAuthenticationEncoding, res.Attachments)
		}
		if want && *res.PreAuthenticationEncoding != base64.StdEncoding.EncodeToString(attest.PAE(attest.PayloadType, *res.DssePayload)) {
			t.Errorf("the pre-authentication encoding is not that of the payload: %s", *res.PreAuthenticationEncoding)
		}
	}
	for _, pae := range []string{"maybe", "TRUE", "1"} {
		_, err := prepare(prepareBody(artifact), pae)
		if status, message := refusalOf(t, err); status != http.StatusBadRequest || message != "include_pae is not a boolean" {
			t.Errorf("include_pae=%q: %v", pae, err)
		}
	}

	// The members of a package and of a build.
	for name, subject := range map[string]evidencegen.SubjectInput{
		"a package": {
			SubjectType: "package", PackageRepo: httpkit.PtrTo("pkgs"), PackageName: httpkit.PtrTo("pkg"), PackageVersion: httpkit.PtrTo("1.0"),
		},
		"a build": {
			SubjectType: "build", BuildName: httpkit.PtrTo("app"), BuildNumber: httpkit.PtrTo("7"), BuildTimestamp: httpkit.PtrTo("1700000000"),
		},
	} {
		body := prepareBody(subject)
		body.ProjectKey = httpkit.PtrTo("p1")
		res, err := prepare(body, "")
		if err != nil || *res.PostUrl != "/evidence/api/v1/subject/libs-local/org/app.jar" || *res.DssePayloadType != attest.PayloadType {
			t.Errorf("%s: %+v, %v", name, res, err)
		}
	}

	// The members of an entity: its scopes are the body's, not the subject's.
	entity := evidencegen.SubjectInput{SubjectType: "entity", EntityType: httpkit.PtrTo("sbom"), EntityId: httpkit.PtrTo("app-1")}
	body = prepareBody(entity)
	body.EntityRepo = httpkit.PtrTo("libs-local")
	if res, err := prepare(body, ""); err != nil || *res.PostUrl != "/evidence/api/v1/entity/sbom/app-1?repo=libs-local" {
		t.Errorf("an entity: %+v, %v", res, err)
	}
	for key, scope := range map[string]func(*evidencegen.PrepareEvidenceJSONRequestBody){
		"sbom-entity":      func(*evidencegen.PrepareEvidenceJSONRequestBody) {},
		"p1-sbom-entity":   func(b *evidencegen.PrepareEvidenceJSONRequestBody) { b.ProjectKey = httpkit.PtrTo("p1") },
		"shop-sbom-entity": func(b *evidencegen.PrepareEvidenceJSONRequestBody) { b.ApplicationKey = httpkit.PtrTo("shop") },
	} {
		body := prepareBody(entity)
		scope(body)
		_, err := prepare(body, "")
		if status, message := refusalOf(t, err); status != http.StatusNotFound || message != "Repository "+key+" not found" {
			t.Errorf("an entity of %s: %v", key, err)
		}
	}
}

// TestUnitPrepareRouteRefusals: the service's refusals are answered as
// they are, and without evidence files the operation answers 501.
func TestUnitPrepareRouteRefusals(t *testing.T) {
	api, _, admin := subjectAPI(t)
	ctx := admin(t.Context())
	for _, tc := range []struct {
		name    string
		subject evidencegen.SubjectInput
		status  int
		message string
	}{
		{
			"an unknown subject type",
			evidencegen.SubjectInput{SubjectType: "nothing"},
			400,
			"Key: 'IntotoStatementGenerateRequest.Subject.SubjectType' Error:Field validation for 'SubjectType' failed on the 'oneof' tag",
		},
		{
			"a file that does not exist",
			evidencegen.SubjectInput{SubjectType: "artifact", RepoPath: httpkit.PtrTo("libs-local/none.bin")},
			404,
			"File not found: libs-local/none.bin",
		},
		{"a digest that is not the file's", evidencegen.SubjectInput{
			SubjectType: "artifact", RepoPath: httpkit.PtrTo("libs-local/org/app.jar"), SubjectSha256: httpkit.PtrTo(hexSHA("other")),
		}, 400, "provided subject_sha256 does not match the file's sha256"},
		{
			"a release bundle without its names",
			evidencegen.SubjectInput{SubjectType: "release_bundle"},
			400,
			"release_bundle_name and release_bundle_version are required for release_bundle subject type",
		},
		// A service without the two ports.
		{"a package", evidencegen.SubjectInput{
			SubjectType: "package", PackageRepo: httpkit.PtrTo("pkgs"), PackageName: httpkit.PtrTo("pkg"), PackageVersion: httpkit.PtrTo("1.0"),
		}, 501, apierror.ErrNotImplemented.Message},
	} {
		_, err := api.PrepareEvidence(ctx, evidencegen.PrepareEvidenceRequestObject{Body: prepareBody(tc.subject)})
		if status, message := refusalOf(t, err); status != tc.status || message != tc.message {
			t.Errorf("%s: %v, want %d %q", tc.name, err, tc.status, tc.message)
		}
	}
	empty := &evidencegen.PrepareEvidenceJSONRequestBody{}
	_, err := api.PrepareEvidence(ctx, evidencegen.PrepareEvidenceRequestObject{Body: empty})
	if status, _ := refusalOf(t, err); status != http.StatusBadRequest {
		t.Errorf("an empty request: %v", err)
	}

	var bare EvidenceAPI
	_, err = bare.PrepareEvidence(ctx, evidencegen.PrepareEvidenceRequestObject{
		Body: empty, Params: evidencegen.PrepareEvidenceParams{IncludePae: httpkit.PtrTo(evidencegen.PrepareEvidenceParamsIncludePae("maybe"))},
	})
	if !errors.Is(err, apierror.ErrNotImplemented) {
		t.Errorf("prepare without a service: %v", err)
	}
}
