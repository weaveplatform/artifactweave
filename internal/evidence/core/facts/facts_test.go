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
