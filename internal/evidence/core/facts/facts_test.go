package facts_test

import (
	"errors"
	"maps"
	"reflect"
	"testing"
	"time"

	evidenceapi "github.com/weaveplatform/artifactweave/internal/evidence/api"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/facts"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/register"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

const (
	subjectSHA = "8f434346648f6b96df89dda901c5176b10a6d83961dd3c1ac88b59b2dc327aa4"
	docSHA     = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	attSHA     = "fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210"
)

// full is a record with every field the properties carry.
func full() evidenceapi.Evidence {
	folder := register.Folder("org/app.jar", subjectSHA)
	doc := folder + "/sbom-1774941164937-01234567.json"
	at := time.Date(2026, 3, 1, 12, 0, 0, 123456000, time.UTC)
	return evidenceapi.Evidence{
		ID: register.ID("libs-local", doc),
		Subject: evidenceapi.Subject{
			Type: evidenceapi.SubjectPackage, Repository: "libs-local", Path: "org/app.jar", SHA256: subjectSHA,
			Name: "app", Version: "1.0", EntityType: "package-version", EntityID: "app:1.0",
			Project: "proj", Application: "shop",
		},
		Name: "sbom-1774941164937-01234567.json", Path: doc, SHA256: docSHA, Size: 321,
		PredicateType: "https://cyclonedx.org/bom/v1.4", PredicateSlug: "bom", PredicateCategory: "Workflow",
		ProviderID: "scanner", Stage: "PROD", CreatedAt: at, CreatedBy: "alice",
		Generated: true,
		Attachments: []evidenceapi.Attachment{{
			Name: "report.pdf", SHA256: attSHA, Type: "application/pdf",
			Path: register.AttachmentPath(folder, attSHA, "report.pdf"),
		}},
		Verdict: evidenceapi.Verdict{
			Signature: evidenceapi.SignatureValid, KeyAlias: "signer", KeyFingerprint: "fp", SignerRule: "rule",
			CertificateIssuer: "issuer", CertificateSubject: "subject", TrustRootDigest: "root",
			Reason: evidenceapi.ReasonSignerNotTrusted, DecidedAt: at.Add(time.Second),
		},
	}
}

func TestUnitFactsRoundTrip(t *testing.T) {
	few := full()
	few.Subject = evidenceapi.Subject{
		Type: evidenceapi.SubjectArtifact, Repository: "libs-local", Path: "org/app.jar", SHA256: subjectSHA,
	}
	few.PredicateCategory, few.ProviderID, few.Stage, few.CreatedBy, few.Attachments = "", "", "", "", nil
	few.Generated = false
	// A verdict that was never decided keeps the zero time.
	few.Verdict = evidenceapi.Verdict{Signature: evidenceapi.SignatureUnchecked, Reason: evidenceapi.ReasonNoKeyID}
	for name, e := range map[string]evidenceapi.Evidence{"every field": full(), "few fields": few} {
		props := facts.Of(e)
		if got := props[facts.Subject]; !reflect.DeepEqual(got, []string{"org/app.jar"}) {
			t.Errorf("%s: %s = %q, want the subject's path alone", name, facts.Subject, got)
		}
		if len(props) != 3 {
			t.Errorf("%s: properties %v, want the subject, the record and the verdict", name, props)
		}
		got, err := facts.RecordOf(e.Subject.Repository, e.Path, e.SHA256, e.Size, props)
		if err != nil || !reflect.DeepEqual(got, e) {
			t.Errorf("%s: rebuilt\n%+v, %v; want\n%+v", name, got, err, e)
		}
	}
	// A time in another zone is written, and read back, in UTC.
	zoned := full()
	zoned.CreatedAt = zoned.CreatedAt.In(time.FixedZone("east", 3600))
	got, err := facts.RecordOf("libs-local", zoned.Path, zoned.SHA256, zoned.Size, facts.Of(zoned))
	if err != nil || !reflect.DeepEqual(got, full()) {
		t.Errorf("zoned: rebuilt %+v, %v", got, err)
	}

	if got := facts.OfAttachment("org/app.jar"); !reflect.DeepEqual(got, map[string][]string{facts.Subject: {"org/app.jar"}}) {
		t.Errorf("OfAttachment = %v", got)
	}
}

func TestUnitFactsRefusals(t *testing.T) {
	e := full()
	for name, change := range map[string]func(path *string, props map[string][]string){
		"no subject":            func(_ *string, p map[string][]string) { delete(p, facts.Subject) },
		"two subjects":          func(_ *string, p map[string][]string) { p[facts.Subject] = []string{"a", "b"} },
		"an empty subject":      func(_ *string, p map[string][]string) { p[facts.Subject] = []string{""} },
		"no record":             func(_ *string, p map[string][]string) { delete(p, facts.Record) },
		"a malformed record":    func(_ *string, p map[string][]string) { p[facts.Record] = []string{"{"} },
		"no verdict":            func(_ *string, p map[string][]string) { delete(p, facts.Verdict) },
		"a malformed verdict":   func(_ *string, p map[string][]string) { p[facts.Verdict] = []string{`{"decided_at":1}`} },
		"a path outside":        func(path *string, _ map[string][]string) { *path = "org/app.jar" },
		"a path too shallow":    func(path *string, _ map[string][]string) { *path = ".evidence/aa/doc.json" },
		"an attachment's path":  func(path *string, _ map[string][]string) { *path = e.Attachments[0].Path },
		"a folder for a path":   func(path *string, _ map[string][]string) { *path = ".evidence/aa/bb/" },
		"another folder's path": func(path *string, _ map[string][]string) { *path = "other/aa/bb/doc.json" },
	} {
		props, path := maps.Clone(facts.Of(e)), e.Path
		change(&path, props)
		if _, err := facts.RecordOf("libs-local", path, e.SHA256, e.Size, props); !errors.Is(err, kernel.ErrInvalid) {
			t.Errorf("%s: %v, want kernel.ErrInvalid", name, err)
		}
	}
}

// TestUnitFactsRevocation: a revoked record's properties carry who revoked
// it and when, and read back as the record; a revocation set on a
// document's properties revokes what they describe and changes neither
// the record nor the verdict; a reactivation replaces the verdict and
// removes the revocation; and a revocation that does not parse, is
// repeated or names no time is refused.
func TestUnitFactsRevocation(t *testing.T) {
	active := full()
	at := time.Date(2026, 4, 2, 8, 30, 0, 0, time.FixedZone("east", 3600))
	revoked := full()
	revoked.RevokedAt, revoked.RevokedBy = at.UTC(), "bob"

	props := facts.Of(revoked)
	if len(props) != 4 || len(props[facts.Revocation]) != 1 {
		t.Fatalf("a revoked record's properties: %v", props)
	}
	got, err := facts.RecordOf("libs-local", revoked.Path, revoked.SHA256, revoked.Size, props)
	if err != nil || !reflect.DeepEqual(got, revoked) {
		t.Errorf("rebuilt\n%+v, %v; want\n%+v", got, err, revoked)
	}

	// What a revocation writes onto the document of active evidence.
	set := facts.OfRevocation("bob", at)
	if len(set) != 1 || !reflect.DeepEqual(set[facts.Revocation], props[facts.Revocation]) {
		t.Errorf("OfRevocation = %v, want only %v", set, props[facts.Revocation])
	}
	stored := facts.Of(active)
	maps.Copy(stored, set)
	got, err = facts.RecordOf("libs-local", active.Path, active.SHA256, active.Size, stored)
	if err != nil || !reflect.DeepEqual(got, revoked) {
		t.Errorf("after a revocation: rebuilt\n%+v, %v; want\n%+v", got, err, revoked)
	}
	// A revocation by no one named still revokes.
	maps.Copy(stored, facts.OfRevocation("", at))
	if got, err := facts.RecordOf("libs-local", active.Path, active.SHA256, active.Size, stored); err != nil ||
		!got.RevokedAt.Equal(at) || got.RevokedBy != "" {
		t.Errorf("a revocation without a name: %+v, %v", got, err)
	}

	// What a reactivation writes: the new verdict, and an empty list,
	// which removes the revocation.
	again := evidenceapi.Verdict{
		Signature: evidenceapi.SignatureUnchecked, KeyAlias: "other", Reason: evidenceapi.ReasonUnknownKey,
		DecidedAt: at.UTC().Add(time.Hour),
	}
	set = facts.OfReactivation(again)
	if len(set) != 2 || len(set[facts.Verdict]) != 1 || set[facts.Revocation] == nil || len(set[facts.Revocation]) != 0 {
		t.Fatalf("OfReactivation = %#v, want a verdict and an empty revocation", set)
	}
	maps.Copy(stored, set)
	want := full()
	want.Verdict = again
	got, err = facts.RecordOf("libs-local", active.Path, active.SHA256, active.Size, stored)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("after a reactivation: rebuilt\n%+v, %v; want\n%+v", got, err, want)
	}

	for name, value := range map[string][]string{
		"malformed":  {"{"},
		"repeated":   {`{"revoked_at":"2026-04-02T07:30:00Z"}`, `{"revoked_at":"2026-04-02T07:30:00Z"}`},
		"empty":      {""},
		"no time":    {`{"revoked_by":"bob"}`},
		"not a time": {`{"revoked_by":"bob","revoked_at":7}`},
	} {
		bad := facts.Of(active)
		bad[facts.Revocation] = value
		if _, err := facts.RecordOf("libs-local", active.Path, active.SHA256, active.Size, bad); !errors.Is(err, kernel.ErrInvalid) {
			t.Errorf("a %s revocation: %v, want kernel.ErrInvalid", name, err)
		}
	}
}

// TestUnitFactsClaim: a document that has no verdict yet, as one a
// federated member sent has none, reads as everything else it says of
// itself, a verdict it was sent with is not read, and the verdict this
// member then decides completes it to the record a create would have
// written. The property is the one the artifacts module never sends.
func TestUnitFactsClaim(t *testing.T) {
	e := full()
	e.RevokedBy, e.RevokedAt = "bob", time.Date(2026, 3, 2, 9, 0, 0, 0, time.UTC)
	props := facts.Of(e)
	maps.Copy(props, facts.OfRevocation("bob", e.RevokedAt))
	want := e
	want.Verdict = evidenceapi.Verdict{}
	for name, verdict := range map[string][]string{
		"no verdict": nil, "a verdict that does not parse": {"{"}, "the sender's verdict": props[facts.Verdict],
	} {
		sent := maps.Clone(props)
		delete(sent, facts.Verdict)
		if verdict != nil {
			sent[facts.Verdict] = verdict
		}
		got, err := facts.ClaimOf("libs-local", e.Path, e.SHA256, e.Size, sent)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s: the claim is\n%+v, %v\nwant\n%+v", name, got, err, want)
		}
	}
	judged := maps.Clone(props)
	delete(judged, facts.Verdict)
	if _, err := facts.RecordOf("libs-local", e.Path, e.SHA256, e.Size, judged); !errors.Is(err, kernel.ErrInvalid) {
		t.Errorf("a record without a verdict: %v", err)
	}
	maps.Copy(judged, facts.OfVerdict(e.Verdict))
	if len(facts.OfVerdict(e.Verdict)) != 1 {
		t.Errorf("the verdict is written as %v, want the one property", facts.OfVerdict(e.Verdict))
	}
	if got, err := facts.RecordOf("libs-local", e.Path, e.SHA256, e.Size, judged); err != nil || !reflect.DeepEqual(got, e) {
		t.Errorf("the judged record is\n%+v, %v\nwant\n%+v", got, err, e)
	}
	if _, err := facts.ClaimOf("libs-local", "org/app.jar", e.SHA256, e.Size, props); !errors.Is(err, kernel.ErrInvalid) {
		t.Errorf("a claim outside the evidence folder: %v", err)
	}
	if facts.Verdict != "evidence.verdict" {
		t.Errorf("the verdict property is %q", facts.Verdict)
	}
}
