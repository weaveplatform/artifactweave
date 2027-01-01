package service_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/attest"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/service"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

// leads is the artifacts module's lead files, by
// "<repository>/<name>/<version>"; err answers before found.
type leads struct {
	found map[string]artifactsapi.LeadFile
	err   map[string]error
}

func (l leads) LeadFile(_ context.Context, repository, name, version string) (artifactsapi.LeadFile, error) {
	key := repository + "/" + name + "/" + version
	if err := l.err[key]; err != nil {
		return artifactsapi.LeadFile{}, err
	}
	lead, ok := l.found[key]
	if !ok {
		return artifactsapi.LeadFile{}, fmt.Errorf("lead of %s: %w", key, kernel.ErrNotFound)
	}
	return lead, nil
}

// builds is the artifacts module's build subjects, by
// "<project>/<name>/<number>/<started>"; err answers before found.
type builds struct {
	found map[string]artifactsapi.EvidenceSubject
	err   map[string]error
}

func (b builds) BuildSubject(_ context.Context, project, name, number, started string) (artifactsapi.EvidenceSubject, error) {
	key := project + "/" + name + "/" + number + "/" + started
	if err := b.err[key]; err != nil {
		return artifactsapi.EvidenceSubject{}, err
	}
	subject, ok := b.found[key]
	if !ok {
		return artifactsapi.EvidenceSubject{}, fmt.Errorf("run %s: %w", key, kernel.ErrNotFound)
	}
	return subject, nil
}

func (builds) BuildRepository(string) string { return buildRepo }

const (
	leadPath     = "pkg/1.0/pkg.bin"
	documentPath = "my%2Fapp/1-1700000000000.json"
	buildRepo    = "artifactory-build-info"
)

// prepareWorld is newWorld with a package pkg 1.0 of libs-local, whose
// lead is pkg/1.0/pkg.bin, and run 1 of the build my/app.
func prepareWorld(t *testing.T) (*world, *leads, *builds) {
	t.Helper()
	w := newWorld(t)
	w.file("libs-local", leadPath, "the package")
	document := w.file(buildRepo, documentPath, "the build")
	l := &leads{err: map[string]error{}, found: map[string]artifactsapi.LeadFile{
		"libs-local/pkg/1.0": {Repository: "libs-local", Path: leadPath},
		"virt/pkg/1.0":       {Repository: "libs-local", Path: leadPath},
	}}
	b := &builds{err: map[string]error{}, found: map[string]artifactsapi.EvidenceSubject{
		"/my/app/1/": document, "p1/my/app/1/1700000000": document,
	}}
	w.svc.Leads, w.svc.Builds = l, b
	return w, l, b
}

// reader may read everything in libs-local and every build.
func prepareReader() context.Context {
	return as("rhea",
		grant{accessapi.ResourceArtifact, "libs-local", "", read},
		grant{accessapi.ResourceBuild, buildRepo, "", read})
}

func ofArtifact(repoPath string) service.PrepareRequest {
	return service.PrepareRequest{
		SubjectType: "artifact", RepoPath: repoPath, PredicateType: slsa, Predicate: json.RawMessage(`{"builder":"ci"}`),
	}
}

func ofPackage(repository, name, version string) service.PrepareRequest {
	return service.PrepareRequest{
		SubjectType: "package", PackageRepo: repository, PackageName: name, PackageVersion: version,
		PredicateType: slsa, Predicate: json.RawMessage(`{"builder":"ci"}`),
	}
}

func ofBuild(project, name, number, started string) service.PrepareRequest {
	return service.PrepareRequest{
		SubjectType: "build", ProjectKey: project, BuildName: name, BuildNumber: number, BuildTimestamp: started,
		PredicateType: slsa, Predicate: json.RawMessage(`{"builder":"ci"}`),
	}
}

// exactRefusal fails unless err is an API error of the status with exactly
// the message.
func exactRefusal(t *testing.T, name string, err error, status int, message string) {
	t.Helper()
	var typed *apierror.Error
	if !errors.As(err, &typed) || typed.Status != status || typed.Message != message {
		t.Errorf("%s: %v, want %d %q", name, err, status, message)
	}
}

// TestUnitPrepareStatement: the payload is an in-toto statement about the
// file's SHA-256, with the predicate as the client sent it, the caller and
// the time; the route to post to is the file's create route; and the
// payload, signed, is accepted by the create and verifies.
func TestUnitPrepareStatement(t *testing.T) {
	w, _, _ := prepareWorld(t)
	req := ofArtifact("libs-local/" + subjectPath)
	// White space goes; a number wider than a float and the characters an
	// HTML-safe encoder rewrites stay as sent.
	req.Predicate = json.RawMessage(` { "note" : "<b> & co", "serial": 12345678901234567890 } `)
	req.Markdown = "# <ok>"
	got, err := w.svc.Prepare(prepareReader(), req)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"_type":"https://in-toto.io/Statement/v1","subject":[{"digest":{"sha256":"` + sha("content") + `"}}],` +
		`"predicateType":"` + slsa + `","predicate":{"note":"<b> & co","serial":12345678901234567890},` +
		`"createdAt":"2026-03-01T12:00:00.000Z","createdBy":"rhea","markdown":"# <ok>"}`
	if string(got.Payload) != want {
		t.Errorf("payload\n%s, want\n%s", got.Payload, want)
	}
	if got.PostURL != "/evidence/api/v1/subject/libs-local/"+subjectPath || got.Attachments != nil {
		t.Errorf("post URL %q, attachments %v", got.PostURL, got.Attachments)
	}
	if len(w.records()) != 0 || len(w.files.puts) != 0 {
		t.Errorf("a prepare stored %d records and %d files", len(w.records()), len(w.files.puts))
	}

	// Signed and posted to the route named, by a caller who may create.
	e, err := w.create(alice(), "libs-local", strings.TrimPrefix(got.PostURL, "/evidence/api/v1/subject/libs-local/"),
		w.envelope(got.Payload, "signer", ""))
	if err != nil || !e.Verdict.Verified() || e.Subject.Path != subjectPath || e.PredicateType != slsa {
		t.Errorf("the prepared payload, signed and posted: %+v, %v", e, err)
	}

	// The clock's fraction is cut to the layout's milliseconds.
	w.at(clock.Add(1234567 * 1000))
	got, err = w.svc.Prepare(prepareReader(), ofArtifact("libs-local/"+subjectPath))
	if err != nil || !strings.Contains(string(got.Payload), `"createdAt":"2026-03-01T12:00:01.234Z"`) {
		t.Errorf("a time with a fraction: %s, %v", got.Payload, err)
	}
}

// TestUnitPrepareSubjects: an artifact is the file its path names, through
// a virtual repository the member's; a package is its lead file; a build
// is its run's document, judged in the build section. Each answer names
// the repository that stores the file, with every segment escaped, and the
// request's provider as the create's query.
func TestUnitPrepareSubjects(t *testing.T) {
	w, l, _ := prepareWorld(t)
	w.file("libs-local", "odd dir/a#b?.bin", "odd")
	// A remote repository's file is the one its cache holds (#2783).
	w.file("up", "cached.bin", "cached")
	l.found["up/far/1.0"] = artifactsapi.LeadFile{Repository: "up", Path: "cached.bin"}
	upReader := as("uma", grant{accessapi.ResourceArtifact, "up", "", read})
	digest := func(content string) string { return sha(content) }
	for _, tc := range []struct {
		name    string
		ctx     context.Context
		req     service.PrepareRequest
		url     string
		content string
	}{
		{"an artifact", prepareReader(), ofArtifact("libs-local/" + subjectPath), "libs-local/org/app.jar", "content"},
		{"an artifact, slashes around the path", prepareReader(), ofArtifact("/libs-local//" + subjectPath + "/"), "libs-local/org/app.jar", "content"},
		{"an artifact through a virtual repository", prepareReader(), ofArtifact("virt/" + subjectPath), "libs-local/org/app.jar", "content"},
		{"an artifact whose path needs escaping", prepareReader(), ofArtifact("libs-local/odd dir/a#b?.bin"), "libs-local/odd%20dir/a%23b%3F.bin", "odd"},
		{"a package", prepareReader(), ofPackage("libs-local", "pkg", "1.0"), "libs-local/" + leadPath, "the package"},
		{"a package of a virtual repository", prepareReader(), ofPackage("virt", "pkg", "1.0"), "libs-local/" + leadPath, "the package"},
		{"a cached file of a remote repository", upReader, ofArtifact("up/cached.bin"), "up/cached.bin", "cached"},
		{"a package whose lead a remote's cache holds", upReader, ofPackage("up", "far", "1.0"), "up/cached.bin", "cached"},
		{"a build", prepareReader(), ofBuild("", "my/app", "1", ""), buildRepo + "/my%252Fapp/1-1700000000000.json", "the build"},
		{"a build of a project at a time", prepareReader(), ofBuild("p1", "my/app", "1", "1700000000"), buildRepo + "/my%252Fapp/1-1700000000000.json", "the build"},
		{
			"a build, by a caller with rights on builds alone", as("bill", grant{accessapi.ResourceBuild, buildRepo, "my%2Fapp/", read}),
			ofBuild("", "my/app", "1", ""), buildRepo + "/my%252Fapp/1-1700000000000.json", "the build",
		},
	} {
		tc.req.ProviderID = "ci & co"
		// In any case, as a client may hold it.
		tc.req.SubjectSHA256 = strings.ToUpper(digest(tc.content))
		got, err := w.svc.Prepare(tc.ctx, tc.req)
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		if want := "/evidence/api/v1/subject/" + tc.url + "?providerId=ci+%26+co"; got.PostURL != want {
			t.Errorf("%s: post URL %q, want %q", tc.name, got.PostURL, want)
		}
		st, err := attest.ParseStatement(got.Payload)
		if err != nil || !reflect.DeepEqual(st.Subject, []attest.ResourceDescriptor{{Digest: map[string]string{"sha256": digest(tc.content)}}}) {
			t.Errorf("%s: the statement's subject is %+v, %v; want the file's sha256 alone", tc.name, st.Subject, err)
		}
	}
}

// TestUnitPrepareValidation: a request that lacks a member answers 400
// with one validator line for each, and one of an unknown subject type
// the captured line; subjects of later phases are refused by name
// before anything is looked up.
func TestUnitPrepareValidation(t *testing.T) {
	w, _, _ := prepareWorld(t)
	line := func(field, tag string) string {
		last := field[strings.LastIndex(field, ".")+1:]
		return "Key: 'IntotoStatementGenerateRequest." + field + "' Error:Field validation for '" + last + "' failed on the '" + tag + "' tag"
	}
	lines := func(l ...string) string { return strings.Join(l, "\n") }
	with := func(req service.PrepareRequest, change func(*service.PrepareRequest)) service.PrepareRequest {
		change(&req)
		return req
	}
	file := ofArtifact("libs-local/" + subjectPath)
	for _, tc := range []struct {
		name string
		req  service.PrepareRequest
		want string
	}{
		{"nothing", service.PrepareRequest{}, lines(
			line("Predicate", "required"), line("PredicateType", "required"), line("Subject.SubjectType", "required"))},
		// Captured from 7.x.
		{
			"an unknown subject type", with(file, func(r *service.PrepareRequest) { r.SubjectType = "nothing" }),
			"Key: 'IntotoStatementGenerateRequest.Subject.SubjectType' Error:Field validation for 'SubjectType' failed on the 'oneof' tag",
		},
		{"a subject type in another case", with(file, func(r *service.PrepareRequest) { r.SubjectType = "Artifact" }), line("Subject.SubjectType", "oneof")},
		{"no subject type", with(file, func(r *service.PrepareRequest) { r.SubjectType = "" }), line("Subject.SubjectType", "required")},
		{"no predicate", with(file, func(r *service.PrepareRequest) { r.Predicate = nil }), line("Predicate", "required")},
		{"a null predicate", with(file, func(r *service.PrepareRequest) { r.Predicate = json.RawMessage("null") }), line("Predicate", "required")},
		{"no predicate type", with(file, func(r *service.PrepareRequest) { r.PredicateType = "" }), line("PredicateType", "required")},
		{"an artifact without a path", ofArtifact(""), line("Subject.RepoPath", "required_if")},
		{
			"a build without a name or a number", ofBuild("p1", "", "", "1700000000"),
			lines(line("Subject.BuildName", "required_if"), line("Subject.BuildNumber", "required_if")),
		},
		{"a build without a number", ofBuild("", "my/app", "", ""), line("Subject.BuildNumber", "required_if")},
		{"a package without anything", ofPackage("", "", ""), lines(
			line("Subject.PackageRepo", "required_if"), line("Subject.PackageName", "required_if"), line("Subject.PackageVersion", "required_if"))},
		{"a package without a version", ofPackage("libs-local", "pkg", ""), line("Subject.PackageVersion", "required_if")},
		{
			"a package without a predicate", with(ofPackage("libs-local", "", "1.0"), func(r *service.PrepareRequest) { r.Predicate = nil }),
			lines(line("Predicate", "required"), line("Subject.PackageName", "required_if")),
		},
		{
			"a release bundle without its names", with(file, func(r *service.PrepareRequest) { r.SubjectType = "release_bundle" }),
			bundleNamesText,
		},
		{
			"a release bundle without a version", with(file, func(r *service.PrepareRequest) {
				r.SubjectType, r.ReleaseBundleName = "release_bundle", "app"
			}),
			bundleNamesText,
		},
		{
			"an application version", with(file, func(r *service.PrepareRequest) { r.SubjectType = "application_version" }),
			"Application version subjects are not supported yet (planned for P25)",
		},
		{
			"an entity without a type and an id", with(file, func(r *service.PrepareRequest) { r.SubjectType = "entity" }),
			lines(line("Subject.EntityType", "required_if"), line("Subject.EntityId", "required_if")),
		},
		// The validator's lines come before the names, whose refusal is no
		// line of it.
		{
			"a release bundle without a predicate",
			service.PrepareRequest{SubjectType: "release_bundle"},
			lines(line("Predicate", "required"), line("PredicateType", "required")),
		},
		{"two attachments", with(file, func(r *service.PrepareRequest) {
			r.Attachments = []service.PrepareAttachment{{Repository: "libs-local", Path: "a"}, {Repository: "libs-local", Path: "b"}}
		}), "the request has more than one attachment"},
		{
			"a predicate that is no object", with(file, func(r *service.PrepareRequest) { r.Predicate = json.RawMessage(`["a"]`) }),
			"the statement's predicate is not a JSON object",
		},
		{
			"a predicate that is not JSON", with(file, func(r *service.PrepareRequest) { r.Predicate = json.RawMessage(`{`) }),
			"the predicate is not a JSON object",
		},
		{
			"a predicate that repeats a member", with(file, func(r *service.PrepareRequest) { r.Predicate = json.RawMessage(`{"a":1,"a":2}`) }),
			"the statement repeats a member",
		},
		{
			"a predicate type that is not ASCII", with(file, func(r *service.PrepareRequest) { r.PredicateType = "https://exämple.test/v1" }),
			"the statement's predicateType is empty or not ASCII",
		},
	} {
		_, err := w.svc.Prepare(prepareReader(), tc.req)
		exactRefusal(t, tc.name, err, 400, tc.want)
	}
	if _, err := w.svc.Prepare(context.Background(), file); !errors.Is(err, kernel.ErrUnauthenticated) {
		t.Errorf("a prepare without a caller: %v", err)
	}
}

// TestUnitPrepareMissingAndUnreadable: a subject that does not exist and
// one the caller may not read are the same answer, for an artifact, a
// package and a build; so is a path that holds no file evidence can be
// about. A wrong subject_sha256 and a start time that is not digits are
// 400. A failure of a port is the server's, never a 404.
func TestUnitPrepareMissingAndUnreadable(t *testing.T) {
	w, l, b := prepareWorld(t)
	w.files.invalid["libs-local/org"] = true
	// A lead that the remote repository's cache no longer holds.
	l.found["up/pkg/1.0"] = artifactsapi.LeadFile{Repository: "up", Path: subjectPath}
	w.file("up", "cached.bin", "cached")
	l.found["libs-local/gone/1.0"] = artifactsapi.LeadFile{Repository: "libs-local", Path: "gone/1.0/gone.bin"}
	l.err["libs-local/typeless/1.0"] = fmt.Errorf("libs-local: %w", artifactsapi.ErrNoLeadFile)
	b.err["/my/app/1/soon"] = fmt.Errorf("started: %w", kernel.ErrInvalid)

	nobody := as("nobody")
	// Rights on artifacts in the build-info repository are not rights on
	// a build, and rights on a build's paths elsewhere are not rights on
	// a file.
	misplaced := as("mona",
		grant{accessapi.ResourceArtifact, buildRepo, "", read},
		grant{accessapi.ResourceBuild, "libs-local", "", read})
	const noFile, noSubject = "File not found: ", "subject not found"
	for _, tc := range []struct {
		name string
		ctx  context.Context
		req  service.PrepareRequest
		want string
	}{
		{"an artifact that does not exist", prepareReader(), ofArtifact("libs-local/none.bin"), noFile + "libs-local/none.bin"},
		{"an artifact that does not exist, to a caller without rights", nobody, ofArtifact("libs-local/none.bin"), noFile + "libs-local/none.bin"},
		{"an artifact the caller may not read", nobody, ofArtifact("libs-local/" + subjectPath), noFile + "libs-local/" + subjectPath},
		{"an artifact read with rights on builds", misplaced, ofArtifact("libs-local/" + subjectPath), noFile + "libs-local/" + subjectPath},
		{"an artifact the caller may not read, through a virtual repository", nobody, ofArtifact("virt/" + subjectPath), noFile + "virt/" + subjectPath},
		{"an unknown repository", prepareReader(), ofArtifact("nowhere/a.bin"), noFile + "nowhere/a.bin"},
		{"a repository key alone", prepareReader(), ofArtifact("libs-local"), noFile + "libs-local/"},
		{"a repository key and a slash", prepareReader(), ofArtifact("libs-local/"), noFile + "libs-local/"},
		{"a folder", prepareReader(), ofArtifact("libs-local/org"), noFile + "libs-local/org"},
		{"a file a remote repository has not cached", prepareReader(), ofArtifact("up/" + subjectPath), noFile + "up/" + subjectPath},
		{"a cached file the caller may not read", prepareReader(), ofArtifact("up/cached.bin"), noFile + "up/cached.bin"},
		{"a package that does not exist", prepareReader(), ofPackage("libs-local", "none", "1.0"), noSubject},
		{"a version that does not exist", prepareReader(), ofPackage("libs-local", "pkg", "2.0"), noSubject},
		{"a package type without a lead file", prepareReader(), ofPackage("libs-local", "typeless", "1.0"), noSubject},
		{"a package whose lead a remote's cache no longer holds", prepareReader(), ofPackage("up", "pkg", "1.0"), noSubject},
		{"a package whose lead is gone", prepareReader(), ofPackage("libs-local", "gone", "1.0"), noSubject},
		{"a package whose lead the caller may not read", nobody, ofPackage("libs-local", "pkg", "1.0"), noSubject},
		{"a build that does not exist", prepareReader(), ofBuild("", "none", "1", ""), noSubject},
		{"a run that does not exist", prepareReader(), ofBuild("", "my/app", "2", ""), noSubject},
		{"a build of another project", prepareReader(), ofBuild("p2", "my/app", "1", ""), noSubject},
		{"a build the caller may not read", nobody, ofBuild("", "my/app", "1", ""), noSubject},
		{"a build read with rights on artifacts", misplaced, ofBuild("", "my/app", "1", ""), noSubject},
	} {
		_, err := w.svc.Prepare(tc.ctx, tc.req)
		exactRefusal(t, tc.name, err, 404, tc.want)
	}

	wrong := ofArtifact("libs-local/" + subjectPath)
	wrong.SubjectSHA256 = sha("other content")
	_, err := w.svc.Prepare(prepareReader(), wrong)
	exactRefusal(t, "a subject_sha256 that is not the file's", err, 400, "provided subject_sha256 does not match the file's sha256")
	// The digest is compared only once the file is known to be readable.
	_, err = w.svc.Prepare(nobody, wrong)
	exactRefusal(t, "a wrong subject_sha256 for a file the caller may not read", err, 404, noFile+"libs-local/"+subjectPath)
	_, err = w.svc.Prepare(prepareReader(), ofBuild("", "my/app", "1", "soon"))
	exactRefusal(t, "a start time that is not digits", err, 400, "build_timestamp is not a number of seconds or milliseconds")

	// Faults.
	l.err["libs-local/pkg/1.0"] = errBoom
	b.err["/my/app/1/"] = errBoom
	w.files.fail["locate"] = errBoom
	for name, req := range map[string]service.PrepareRequest{
		"the files": ofArtifact("libs-local/" + subjectPath), "the lead files": ofPackage("libs-local", "pkg", "1.0"),
		"the build subjects": ofBuild("", "my/app", "1", ""),
	} {
		var typed *apierror.Error
		if _, err := w.svc.Prepare(prepareReader(), req); !errors.Is(err, errBoom) || errors.As(err, &typed) {
			t.Errorf("failing %s: %v, want the fault, untyped", name, err)
		}
	}
	delete(w.files.fail, "locate")
	w.repos.fail["libs-local"] = errBoom
	var typed *apierror.Error
	if _, err := w.svc.Prepare(prepareReader(), ofArtifact("libs-local/"+subjectPath)); !errors.Is(err, errBoom) || errors.As(err, &typed) {
		t.Errorf("a repository that cannot be read: %v, want the fault, untyped", err)
	}
	delete(w.repos.fail, "libs-local")

	// A module without the two ports serves artifacts alone.
	w.svc.Leads, w.svc.Builds = nil, nil
	for name, req := range map[string]service.PrepareRequest{
		"a package": ofPackage("libs-local", "pkg", "1.0"), "a build": ofBuild("", "my/app", "1", ""),
	} {
		if _, err := w.svc.Prepare(prepareReader(), req); !errors.Is(err, apierror.ErrNotImplemented) {
			t.Errorf("%s without its port: %v, want 501", name, err)
		}
	}
	if _, err := w.svc.Prepare(prepareReader(), ofArtifact("libs-local/"+subjectPath)); err != nil {
		t.Errorf("an artifact without the two ports: %v", err)
	}
}

// TestUnitPrepareAttachments: the request's attachment is checked as the
// create checks it, and named in the statement and in the answer with the
// file's SHA-256, which the request may leave out. One that does not
// exist, one the caller may not read and one with another digest are the
// same 400. The answer, signed and posted with its attachment, is stored
// with it.
func TestUnitPrepareAttachments(t *testing.T) {
	w, _, _ := prepareWorld(t)
	w.file("libs-local", "reports/scan.pdf", "the report")
	w.files.located["virt/reports/scan.pdf"] = w.files.subjects["libs-local/reports/scan.pdf"]
	w.file("fed-local", "closed/scan.pdf", "the report")
	base := ofArtifact("libs-local/" + subjectPath)
	with := func(at ...service.PrepareAttachment) service.PrepareRequest {
		req := base
		req.Attachments = at
		return req
	}
	for name, in := range map[string]service.PrepareAttachment{
		"without a digest":             {Repository: "libs-local", Path: "reports/scan.pdf"},
		"with its digest":              {Repository: "libs-local", Path: "reports/scan.pdf", SHA256: strings.ToUpper(sha("the report"))},
		"through a virtual repository": {Repository: "virt", Path: "reports/scan.pdf"},
	} {
		got, err := w.svc.Prepare(prepareReader(), with(in))
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		want := []service.PrepareAttachment{{Repository: in.Repository, Path: in.Path, SHA256: sha("the report")}}
		if !reflect.DeepEqual(got.Attachments, want) {
			t.Errorf("%s: the answer's attachments %+v, want %+v", name, got.Attachments, want)
		}
		st, err := attest.ParseStatement(got.Payload)
		if err != nil || !reflect.DeepEqual(st.Attachments, []attest.AttachmentRef{{Name: "scan.pdf", SHA256: sha("the report")}}) {
			t.Errorf("%s: the statement's attachments %+v, %v", name, st.Attachments, err)
		}
	}
	for name, in := range map[string]service.PrepareAttachment{
		"a file that does not exist":       {Repository: "libs-local", Path: "reports/none.pdf"},
		"a file the caller may not read":   {Repository: "fed-local", Path: "closed/scan.pdf"},
		"its digest, though unreadable":    {Repository: "fed-local", Path: "closed/scan.pdf", SHA256: sha("the report")},
		"another digest":                   {Repository: "libs-local", Path: "reports/scan.pdf", SHA256: sha("another report")},
		"a repository that does not exist": {Repository: "nowhere", Path: "reports/scan.pdf"},
		"no repository or path":            {},
	} {
		_, err := w.svc.Prepare(prepareReader(), with(in))
		exactRefusal(t, name, err, 400, "the attachment is not a file the caller can read with the sha256 the request gives")
	}

	got, err := w.svc.Prepare(prepareReader(), with(service.PrepareAttachment{Repository: "libs-local", Path: "reports/scan.pdf"}))
	if err != nil {
		t.Fatal(err)
	}
	e, err := w.create(alice(), "libs-local", subjectPath, w.envelope(got.Payload, "signer",
		`,"attachments":[{"repository":"libs-local","path":"reports/scan.pdf","sha256":"`+got.Attachments[0].SHA256+`"}]`))
	if err != nil || !e.Verdict.Verified() || len(e.Attachments) != 1 || e.Attachments[0].Name != "scan.pdf" ||
		e.Attachments[0].SHA256 != sha("the report") {
		t.Errorf("the prepared payload posted with its attachment: %+v, %v", e, err)
	}
}

// TestUnitPrepareRefusesAWithheldRepository: a file of a repository whose
// content no one may read is no subject, so its digest is not given to a
// caller whose grants still name the repository.
func TestUnitPrepareRefusesAWithheldRepository(t *testing.T) {
	w, _, _ := prepareWorld(t)
	if _, err := w.svc.Prepare(prepareReader(), ofArtifact("libs-local/"+subjectPath)); err != nil {
		t.Fatal(err)
	}
	c := w.repos.configs["libs-local"]
	c.Withheld = true
	w.repos.configs["libs-local"] = c
	if got, err := w.svc.Prepare(prepareReader(), ofArtifact("libs-local/"+subjectPath)); err == nil {
		t.Errorf("prepared %s", got.Payload)
	}
}
