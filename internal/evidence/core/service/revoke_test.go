package service_test

import (
	"context"
	"errors"
	"reflect"
	"strconv"
	"testing"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/api/accessapitest"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	evidenceapi "github.com/weaveplatform/artifactweave/internal/evidence/api"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/facts"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/port"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/service"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/verify"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

// eve may revoke evidence anywhere in libs-local, and create none.
func eve() context.Context {
	return as("eve", grant{accessapi.ResourceArtifact, "libs-local", "", revoke})
}

// flaky is a store whose records fail the calls named in fail, and every
// search from the one numbered failSearchFrom on, counted from 1.
type flaky struct {
	port.Store
	fail           map[string]bool
	searches       int
	failSearchFrom int
}

func (f *flaky) EvidenceRecords() port.EvidenceStore {
	return flakyRecords{f.Store.EvidenceRecords(), f}
}

type flakyRecords struct {
	port.EvidenceStore
	f *flaky
}

func (r flakyRecords) Search(ctx context.Context, q evidenceapi.Query, p kernel.Page) ([]evidenceapi.Evidence, string, error) {
	r.f.searches++
	if r.f.failSearchFrom > 0 && r.f.searches >= r.f.failSearchFrom {
		return nil, "", errBoom
	}
	return r.EvidenceStore.Search(ctx, q, p)
}

func (r flakyRecords) Revoke(ctx context.Context, id, by string, at time.Time) error {
	if r.f.fail["revoke"] {
		return errBoom
	}
	return r.EvidenceStore.Revoke(ctx, id, by, at)
}

func (r flakyRecords) ByID(ctx context.Context, id string) (evidenceapi.Evidence, error) {
	if r.f.fail["byid"] {
		return evidenceapi.Evidence{}, errBoom
	}
	return r.EvidenceStore.ByID(ctx, id)
}

func (r flakyRecords) Reactivate(ctx context.Context, id string, v evidenceapi.Verdict) error {
	if r.f.fail["reactivate"] {
		return errBoom
	}
	return r.EvidenceStore.Reactivate(ctx, id, v)
}

// stored is the record with id as the store holds it.
func (w *world) stored(id string) evidenceapi.Evidence {
	w.t.Helper()
	e, err := w.st.EvidenceRecords().ByID(context.Background(), id)
	if err != nil {
		w.t.Fatal(err)
	}
	return e
}

// rebuilt is the record the properties of e's file describe.
func (w *world) rebuilt(e evidenceapi.Evidence) evidenceapi.Evidence {
	w.t.Helper()
	file, ok := w.files.stored[e.Subject.Repository+"/"+e.Path]
	if !ok {
		w.t.Fatalf("no file is stored at %s", e.Path)
	}
	got, err := facts.RecordOf(e.Subject.Repository, e.Path, e.SHA256, e.Size, file.Properties)
	if err != nil {
		w.t.Fatal(err)
	}
	return got
}

// at sets the service's clock.
func (w *world) at(now time.Time) { w.svc.Now = func() time.Time { return now } }

// TestUnitRevoke: a revocation records who revoked the evidence and when,
// in the record and on the file, and changes nothing else, the verdict
// included; a read stops returning the evidence unless it asks for
// revoked evidence. A second revocation keeps the first; a name that
// names no evidence changes nothing; evidence of content since
// overwritten is revoked too; a virtual repository resolves to its member;
// and a record whose file is gone is revoked all the same.
func TestUnitRevoke(t *testing.T) {
	w := newWorld(t)
	first, err := w.create(alice(), "libs-local", subjectPath, w.signed())
	if err != nil {
		t.Fatal(err)
	}
	second, err := w.create(alice(), "libs-local", subjectPath, w.envelope(statement(sha("content"), `,"stage":"qa"`), "signer", ""))
	if err != nil {
		t.Fatal(err)
	}
	third, err := w.create(alice(), "libs-local", subjectPath, w.envelope(statement(sha("content"), `,"stage":"prod"`), "signer", ""))
	if err != nil {
		t.Fatal(err)
	}
	if !first.Verdict.Verified() || first.Name == second.Name {
		t.Fatalf("the fixture: %+v and %q", first.Verdict, second.Name)
	}

	later := clock.Add(time.Hour)
	w.at(later)
	// The slashes around the path are the request's, not the subject's.
	if err := w.svc.Revoke(eve(), "libs-local", "/"+subjectPath+"/", first.Name); err != nil {
		t.Fatal(err)
	}
	want := first
	want.RevokedAt, want.RevokedBy = later, "eve"
	if got := w.stored(first.ID); !reflect.DeepEqual(got, want) {
		t.Errorf("the revoked record\n%+v, want\n%+v", got, want)
	}
	if got := w.rebuilt(first); !reflect.DeepEqual(got, want) {
		t.Errorf("the revoked file describes\n%+v, want\n%+v", got, want)
	}
	for _, other := range []evidenceapi.Evidence{second, third} {
		if got := w.stored(other.ID); !reflect.DeepEqual(got, other) || !reflect.DeepEqual(w.rebuilt(other), other) {
			t.Errorf("the revocation changed another record: %+v", got)
		}
	}
	ids := func(includeRevoked bool) []string {
		t.Helper()
		found, err := w.svc.BySubject(alice(), "libs-local", subjectPath, service.SubjectQuery{IncludeRevoked: includeRevoked})
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]bool{}
		for _, e := range found {
			out[e.ID] = true
		}
		var list []string
		for _, e := range []evidenceapi.Evidence{first, second, third} {
			if out[e.ID] {
				list = append(list, e.Name)
			}
		}
		return list
	}
	if got := ids(false); !reflect.DeepEqual(got, []string{second.Name, third.Name}) {
		t.Errorf("a read after the revocation: %v, want the two active records", got)
	}
	if got := ids(true); !reflect.DeepEqual(got, []string{first.Name, second.Name, third.Name}) {
		t.Errorf("a read that asks for revoked evidence: %v, want all three", got)
	}

	// Again, by another user at another time: the first revocation stays.
	w.at(later.Add(time.Hour))
	mallory := as("mallory", grant{accessapi.ResourceArtifact, "libs-local", "", revoke})
	if err := w.svc.Revoke(mallory, "libs-local", subjectPath, first.Name); err != nil {
		t.Fatal(err)
	}
	if got := w.stored(first.ID); !reflect.DeepEqual(got, want) || !reflect.DeepEqual(w.rebuilt(first), want) {
		t.Errorf("a second revocation changed the record: %+v", got)
	}
	// A name that names no evidence, and the name of another path's.
	for _, c := range [][2]string{{subjectPath, "none.json"}, {"org/other.jar", second.Name}, {"org", second.Name}} {
		if err := w.svc.Revoke(eve(), "libs-local", c[0], c[1]); err != nil {
			t.Errorf("revoking %s of %s: %v, want no error", c[1], c[0], err)
		}
	}
	if got := ids(false); !reflect.DeepEqual(got, []string{second.Name, third.Name}) {
		t.Errorf("after revoking names that name nothing: %v", got)
	}

	// Overwritten: the record is about content the path no longer holds.
	w.file("libs-local", subjectPath, "newer content")
	if err := w.svc.Revoke(eve(), "libs-local", subjectPath, second.Name); err != nil {
		t.Fatal(err)
	}
	if got := w.stored(second.ID); !got.RevokedAt.Equal(later.Add(time.Hour)) || got.RevokedBy != "eve" {
		t.Errorf("evidence of overwritten content: revoked at %v by %q", got.RevokedAt, got.RevokedBy)
	}
	w.file("libs-local", subjectPath, "content")
	if got := ids(false); !reflect.DeepEqual(got, []string{third.Name}) {
		t.Errorf("with the content back: %v, want the one record never revoked", got)
	}

	// Through the virtual repository, with the evidence file gone.
	delete(w.files.stored, "libs-local/"+third.Path)
	if err := w.svc.Revoke(eve(), "virt", subjectPath, third.Name); err != nil {
		t.Fatal(err)
	}
	if got := w.stored(third.ID); got.RevokedAt.IsZero() || got.RevokedBy != "eve" {
		t.Errorf("revoked through the virtual repository: %+v", got)
	}
}

// TestUnitRevokeRefusals: who may not revoke, and that the answer is the
// same whether or not the evidence, or the file, exists. Nothing is
// revoked by a refused request.
func TestUnitRevokeRefusals(t *testing.T) {
	w := newWorld(t)
	e, err := w.create(alice(), "libs-local", subjectPath, w.signed())
	if err != nil {
		t.Fatal(err)
	}
	w.files.invalid["virt/dir"] = true
	w.file("libs-local", "private/app.jar", "content")
	w.files.located["virt/private/app.jar"] = w.files.subjects["libs-local/private/app.jar"]
	orgOnly := as("olga", grant{accessapi.ResourceArtifact, "libs-local", "org/", revoke})
	anonymous := accessapi.WithCaller(context.Background(), kernel.Principal{Name: "anonymous", Anonymous: true}, decider())

	for name, c := range map[string]struct {
		ctx       context.Context
		key, path string
		status    int
		text      string
	}{
		"an unknown repository":                        {eve(), "nowhere", subjectPath, 404, "Repository nowhere not found"},
		"an unknown repository, without rights":        {as("nobody"), "nowhere", subjectPath, 404, "Repository nowhere not found"},
		"a remote repository, without rights":          {eve(), "up", subjectPath, 403, "Forbidden"},
		"the cache of a repository that is not remote": {eve(), "libs-local-cache", subjectPath, 404, "Repository libs-local-cache not found"},
		"Read and Annotate without Delete":             {alice(), "libs-local", subjectPath, 403, "Forbidden"},
		"Read alone":                                   {as("bob", grant{accessapi.ResourceArtifact, "libs-local", "", read}), "libs-local", subjectPath, 403, "Forbidden"},
		"Delete without Read":                          {as("dan", grant{accessapi.ResourceArtifact, "libs-local", "", accessapi.ActionDelete}), "libs-local", subjectPath, 403, "Forbidden"},
		"no rights":                                    {as("nobody"), "libs-local", subjectPath, 403, "Forbidden"},
		"no rights, a missing file":                    {as("nobody"), "libs-local", "org/none.jar", 403, "Forbidden"},
		"rights in the build section":                  {as("bea", grant{accessapi.ResourceBuild, "libs-local", "", revoke}), "libs-local", subjectPath, 403, "Forbidden"},
		"rights on another path":                       {orgOnly, "libs-local", "private/app.jar", 403, "Forbidden"},
		"anonymous":                                    {anonymous, "libs-local", subjectPath, 401, "Authentication is required"},
		"a virtual repository, no member holds it":     {eve(), "virt", "org/none.jar", 403, "Forbidden"},
		"a virtual repository, a folder":               {eve(), "virt", "dir", 403, "Forbidden"},
		"a virtual repository, unreadable there":       {orgOnly, "virt", "private/app.jar", 403, "Forbidden"},
		"a virtual repository, without Delete":         {alice(), "virt", subjectPath, 403, "Forbidden"},
		"a virtual repository, anonymous":              {anonymous, "virt", "org/none.jar", 401, "Authentication is required"},
	} {
		err := w.svc.Revoke(c.ctx, c.key, c.path, e.Name)
		wantRefusal(t, name, err, c.status, c.text)
		if errors.Is(err, service.ErrNotPropagated) {
			t.Errorf("%s: answered as a failed write", name)
		}
	}
	// The same refusal for a name that names evidence and one that does not.
	a, b := w.svc.Revoke(as("nobody"), "libs-local", subjectPath, e.Name), w.svc.Revoke(as("nobody"), "libs-local", subjectPath, "none.json")
	if !errors.Is(a, kernel.ErrForbidden) || !errors.Is(b, kernel.ErrForbidden) {
		t.Errorf("without rights: %v for stored evidence and %v for none, want the same refusal", a, b)
	}

	if err := w.svc.Revoke(context.Background(), "libs-local", subjectPath, e.Name); !errors.Is(err, kernel.ErrUnauthenticated) {
		t.Errorf("without a caller: %v", err)
	}
	// The build section decides in a build-info repository.
	builder := as("bea", grant{accessapi.ResourceBuild, "artifactory-build-info", "", revoke})
	if err := w.svc.Revoke(builder, "artifactory-build-info", "app/1-2.json", "none.json"); err != nil {
		t.Errorf("a build's rights in the build-info repository: %v", err)
	}
	artifacts := as("art", grant{accessapi.ResourceArtifact, "artifactory-build-info", "", revoke})
	wantRefusal(t, "artifact rights in the build-info repository",
		w.svc.Revoke(artifacts, "artifactory-build-info", "app/1-2.json", "none.json"), 403, "Forbidden")

	// The rights went between the request's admission and its transaction.
	w.current = decider()
	err = w.svc.Revoke(eve(), "libs-local", subjectPath, e.Name)
	wantRefusal(t, "a permission removed during the request", err, 403, "Forbidden")
	if errors.Is(err, service.ErrNotPropagated) {
		t.Error("a permission removed during the request answered as a failed write")
	}
	w.current = nil

	// Reads that fail before the transaction are the server's fault, and
	// not the 503: nothing was to be written yet.
	w.repos.fail["libs-local"] = errBoom
	for _, key := range []string{"libs-local", "virt"} {
		if err := w.svc.Revoke(eve(), key, subjectPath, e.Name); !errors.Is(err, errBoom) || errors.Is(err, service.ErrNotPropagated) {
			t.Errorf("a failing repository read through %s: %v", key, err)
		}
	}
	w.repos.fail = map[string]error{}
	w.files.fail["locate"] = errBoom
	if err := w.svc.Revoke(eve(), "virt", subjectPath, e.Name); !errors.Is(err, errBoom) || errors.Is(err, service.ErrNotPropagated) {
		t.Errorf("a failing look for the virtual repository's file: %v", err)
	}
	w.files.fail = map[string]error{}

	// An edge node refuses before anything else, whoever asks for whatever.
	w.svc.EdgeRole = true
	for _, ctx := range []context.Context{eve(), as("nobody"), context.Background()} {
		for _, key := range []string{"libs-local", "nowhere"} {
			wantRefusal(t, "an edge node", w.svc.Revoke(ctx, key, subjectPath, e.Name), 403, "Evidence cannot be changed on an edge node")
		}
	}
	w.svc.EdgeRole = false

	if got := w.stored(e.ID); !reflect.DeepEqual(got, e) || !reflect.DeepEqual(w.rebuilt(e), e) {
		t.Errorf("the refusals changed the record: %+v", got)
	}
}

// TestUnitRevokeNotPropagated: a revocation that cannot be written is the
// 503 with its code, wrapping the store's failure, wherever the write
// fails; the record stays active.
func TestUnitRevokeNotPropagated(t *testing.T) {
	w := newWorld(t)
	e, err := w.create(alice(), "libs-local", subjectPath, w.signed())
	if err != nil {
		t.Fatal(err)
	}
	check := func(name string, err error) {
		t.Helper()
		var typed *apierror.Error
		if !errors.Is(err, service.ErrNotPropagated) || !errors.Is(err, errBoom) || !errors.As(err, &typed) ||
			typed.Status != 503 || typed.Code != "REVOCATION_NOT_PROPAGATED" ||
			typed.Message != "The revocation was not stored; try again." || typed.RetryAfterSeconds != 1 {
			t.Errorf("%s: %v, want the 503 around the store's failure", name, err)
		}
		if got := w.stored(e.ID); !got.RevokedAt.IsZero() {
			t.Errorf("%s: the record is revoked: %+v", name, got)
		}
	}
	for _, call := range []string{"revoke", "byid"} {
		w.svc.Store = &flaky{Store: w.st, fail: map[string]bool{call: true}}
		check("a failing record "+call, w.svc.Revoke(eve(), "libs-local", subjectPath, e.Name))
	}
	w.svc.Store = &flaky{Store: w.st, failSearchFrom: 1}
	check("a failing search", w.svc.Revoke(eve(), "libs-local", subjectPath, e.Name))
	w.svc.Store = w.st
	for _, call := range []string{"open", "properties"} {
		w.files.fail = map[string]error{call: errBoom}
		check("a failing file "+call, w.svc.Revoke(eve(), "libs-local", subjectPath, e.Name))
	}
	w.files.fail = map[string]error{}
	if file := w.files.stored["libs-local/"+e.Path]; len(file.Properties[facts.Revocation]) != 0 {
		t.Errorf("a failed revocation wrote the file: %v", file.Properties)
	}

	// The authority cannot be read inside the transaction.
	authorizer := w.svc.Authority.Authorizer
	w.svc.Authority.Authorizer = &accessapitest.Authorizer{
		DecideFunc: func(context.Context, accessapi.Subject, bool) (accessapi.Decider, error) { return nil, errBoom },
	}
	check("a failing authority read", w.svc.Revoke(eve(), "libs-local", subjectPath, e.Name))
	w.svc.Authority.Authorizer = authorizer

	if err := w.svc.Revoke(eve(), "libs-local", subjectPath, e.Name); err != nil {
		t.Fatalf("the same request once the store answers: %v", err)
	}
	if got := w.stored(e.ID); got.RevokedAt.IsZero() {
		t.Error("the retried revocation revoked nothing")
	}
}

// TestUnitRevokePages: more evidence under one name than one page of the
// store holds is all revoked, and a create that looks for its document
// among as many revoked copies finds the newest.
func TestUnitRevokePages(t *testing.T) {
	w := newWorld(t)
	body := w.signed()
	const copies = kernel.MaxLimit + 1
	for i := range copies {
		if err := w.st.EvidenceRecords().Create(context.Background(), evidenceapi.Evidence{
			ID:      "copy-" + strconv.Itoa(i),
			Subject: evidenceapi.Subject{Type: evidenceapi.SubjectArtifact, Repository: "libs-local", Path: subjectPath, SHA256: sha("content")},
			Name:    "same.json", Path: ".evidence/a/b/same.json", SHA256: sha(string(body)),
			CreatedAt: clock.Add(time.Duration(i) * time.Second),
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.svc.Revoke(eve(), "libs-local", subjectPath, "same.json"); err != nil {
		t.Fatal(err)
	}
	all, _, err := w.st.EvidenceRecords().Search(context.Background(), evidenceapi.Query{}, kernel.Page{Limit: 1})
	if err != nil || len(all) != 0 {
		t.Fatalf("after revoking %d records, active ones remain: %v, %v", copies, all, err)
	}
	// The document posted again reactivates the newest of them.
	w.files.stored["libs-local/.evidence/a/b/same.json"] = artifactsapi.EvidenceFile{}
	got, err := w.create(alice(), "libs-local", subjectPath, body)
	newest := "copy-" + strconv.Itoa(copies-1)
	if err != nil || got.ID != newest || !got.RevokedAt.IsZero() {
		t.Fatalf("the document posted again: %+v, %v; want %s reactivated", got, err, newest)
	}
	// One active copy among the revoked ones is a duplicate, wherever in
	// the list it is.
	_, err = w.create(alice(), "libs-local", subjectPath, body)
	wantRefusal(t, "the document while one copy is active", err, 409, "already holds this evidence")
}

// TestUnitReactivate: the document of revoked evidence, posted again to
// its subject, reactivates the record under its id with the verdict of
// this upload. The record's creation time, creator and attachment stay,
// no file is written, and the attachment's source need not exist any
// more. A key no longer trusted turns verified false, and one trusted
// again turns it true.
func TestUnitReactivate(t *testing.T) {
	w := newWorld(t)
	w.file("libs-local", "scan.pdf", "report")
	body := w.envelope(statement(sha("content"), ""), "signer",
		`,"attachments":[{"repository":"libs-local","path":"scan.pdf","sha256":"`+sha("report")+`"}]`)
	first, err := w.create(alice(), "libs-local", subjectPath, body)
	if err != nil || !first.Verdict.Verified() || len(first.Attachments) != 1 {
		t.Fatalf("the fixture: %+v, %v", first, err)
	}
	if err := w.svc.Revoke(eve(), "libs-local", subjectPath, first.Name); err != nil {
		t.Fatal(err)
	}
	puts := len(w.files.puts)

	// The client deleted the attachment's source after the first upload,
	// and the key is no longer trusted.
	delete(w.files.subjects, "libs-local/scan.pdf")
	trusted := w.svc.Judge
	w.svc.Judge = verify.Judge{Keys: keys{}}
	later := clock.Add(time.Hour)
	w.at(later)
	carl := as("carl", grant{accessapi.ResourceArtifact, "libs-local", "", create})
	got, err := w.create(carl, "libs-local", subjectPath, body)
	if err != nil {
		t.Fatal(err)
	}
	want := first
	want.Verdict = evidenceapi.Verdict{
		Signature: evidenceapi.SignatureUnchecked, KeyAlias: "signer", Reason: evidenceapi.ReasonUnknownKey, DecidedAt: later,
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("reactivated\n%+v, want the first record with a new verdict\n%+v", got, want)
	}
	if stored := w.stored(first.ID); !reflect.DeepEqual(stored, want) || !reflect.DeepEqual(w.rebuilt(first), want) {
		t.Errorf("the reactivated record is stored as\n%+v, and its file describes\n%+v", stored, w.rebuilt(first))
	}
	if got.Verdict.Verified() {
		t.Error("evidence whose key is no longer trusted reads as verified")
	}
	if len(w.records()) != 1 || len(w.files.puts) != puts {
		t.Errorf("the reactivation stored %d records and %d new files", len(w.records()), len(w.files.puts)-puts)
	}

	// Active again, so the same document is a duplicate.
	_, err = w.create(alice(), "libs-local", subjectPath, body)
	wantRefusal(t, "the document while it is active", err, 409, "already holds this evidence")

	// Revoked again, and posted with the key trusted again.
	if err := w.svc.Revoke(eve(), "libs-local", subjectPath, first.Name); err != nil {
		t.Fatal(err)
	}
	w.svc.Judge = trusted
	again, err := w.create(alice(), "libs-local", subjectPath, body)
	if err != nil || again.ID != first.ID || !again.Verdict.Verified() || !again.RevokedAt.IsZero() ||
		!again.CreatedAt.Equal(first.CreatedAt) || again.CreatedBy != "alice" {
		t.Errorf("reactivated with the key trusted again: %+v, %v", again, err)
	}
	if stored := w.stored(first.ID); !stored.Verdict.Verified() || !reflect.DeepEqual(w.rebuilt(first), stored) {
		t.Errorf("the record after the second reactivation: %+v", stored)
	}

	// A document that was never stored still has its attachment checked.
	other := w.envelope(statement(sha("content"), `,"stage":"qa"`), "signer",
		`,"attachments":[{"repository":"libs-local","path":"scan.pdf","sha256":"`+sha("report")+`"}]`)
	_, err = w.create(alice(), "libs-local", subjectPath, other)
	wantRefusal(t, "a new document whose attachment's source is gone", err, 400, "the attachment is not a file")
}

// TestUnitReactivateFailures: a reactivation whose record or file cannot
// be written fails the create; so does a look for the document that
// fails inside the transaction; and a revoked copy that is gone by the
// time the subject is locked is answered as a subject that changed,
// because the attachment of a new record was never checked.
func TestUnitReactivateFailures(t *testing.T) {
	w := newWorld(t)
	body := w.signed()
	first, err := w.create(alice(), "libs-local", subjectPath, body)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.svc.Revoke(eve(), "libs-local", subjectPath, first.Name); err != nil {
		t.Fatal(err)
	}
	revoked := w.stored(first.ID)

	w.svc.Store = &flaky{Store: w.st, fail: map[string]bool{"reactivate": true}}
	if _, err := w.create(alice(), "libs-local", subjectPath, body); !errors.Is(err, errBoom) {
		t.Errorf("a failing record reactivation: %v", err)
	}
	// The first search, before the transaction, answers; the second, under
	// the lock, does not.
	w.svc.Store = &flaky{Store: w.st, failSearchFrom: 2}
	if _, err := w.create(alice(), "libs-local", subjectPath, body); !errors.Is(err, errBoom) {
		t.Errorf("a failing look for the document under the lock: %v", err)
	}
	w.svc.Store = &flaky{Store: w.st, failSearchFrom: 1}
	if _, err := w.create(alice(), "libs-local", subjectPath, body); !errors.Is(err, errBoom) {
		t.Errorf("a failing look for the document before the transaction: %v", err)
	}
	w.svc.Store = w.st
	w.files.fail["properties"] = errBoom
	if _, err := w.create(alice(), "libs-local", subjectPath, body); !errors.Is(err, errBoom) {
		t.Errorf("a failing file property write: %v", err)
	}
	w.files.fail = map[string]error{}
	// The in-memory store rolled each failure back.
	if got := w.stored(first.ID); !reflect.DeepEqual(got, revoked) {
		t.Errorf("the failed reactivations left\n%+v, want\n%+v", got, revoked)
	}

	// The revoked copy goes between the create's first look and its lock.
	// The delete joins the create's transaction, so the refusal undoes it.
	w.files.onLock = func(ctx context.Context) {
		if err := w.st.EvidenceRecords().Delete(ctx, first.ID); err != nil {
			t.Fatal(err)
		}
	}
	_, err = w.create(alice(), "libs-local", subjectPath, body)
	wantRefusal(t, "a revoked copy that went during the request", err, 409, "changed during the request")
	w.files.onLock = nil
	if got := w.records(); len(got) != 1 || !reflect.DeepEqual(got[0], revoked) {
		t.Errorf("the refused create left %+v, want the revoked record alone", got)
	}
}
