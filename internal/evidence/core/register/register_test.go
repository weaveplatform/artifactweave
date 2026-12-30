package register

import (
	"strings"
	"testing"
	"time"
)

func TestUnitSlug(t *testing.T) {
	for predicateType, want := range map[string]string{
		// Documented (research 46, "Signed document").
		"https://slsa.dev/provenance/v1": "slsa-provenance",
		// The general rule.
		"https://slsa.dev/provenance/v0.2":                "provenance",
		"https://jfrog.com/evidence/signature/v1":         "signature",
		"https://jfrog.com/evidence/release-bundle/v1":    "release-bundle",
		"https://in-toto.io/attestation/vulns/v0.1":       "vulns",
		"https://cyclonedx.org/bom":                       "bom",
		"https://cyclonedx.org/bom/v1.4/":                 "bom",
		"https://example.test/Test_Results/1.0":           "test-results",
		"https://example.test/a/V2/v1":                    "a",
		"https://example.test/x?kind=y#frag":              "x",
		"custom-type":                                     "custom-type",
		"team/Approval Record/v3":                         "approval-record",
		"urn:example:Code.Review":                         "urn-example-code-review",
		"https://example.test/--Odd__Name--":              "odd-name",
		"https://example.test":                            "evidence",
		"https://example.test/v1":                         "evidence",
		"https://example.test/___":                        "evidence",
		"v1":                                              "evidence",
		"":                                                "evidence",
		"://":                                             "evidence",
		"https://example.test/" + strings.Repeat("a", 80): strings.Repeat("a", 64),
		// The cut lands on a "-", which is trimmed again.
		"https://example.test/" + strings.Repeat("a-", 40): strings.Repeat("a-", 31) + "a",
	} {
		if got := Slug(predicateType); got != want {
			t.Errorf("Slug(%q) = %q, want %q", predicateType, got, want)
		}
	}
}

func TestUnitCategory(t *testing.T) {
	for slug, want := range map[string]string{
		"promotion": "Workflow", "slsa-provenance": "Workflow", "provenance": "", "signature": "", "": "",
	} {
		if got := Category(slug); got != want {
			t.Errorf("Category(%q) = %q, want %q", slug, got, want)
		}
	}
}

func TestUnitID(t *testing.T) {
	got := ID("libs-local", ".evidence/a/b/doc.json")
	if len(got) != 64 || got != hexSHA256("libs-local:.evidence/a/b/doc.json") {
		t.Errorf("ID = %q", got)
	}
	if got == ID("other-local", ".evidence/a/b/doc.json") || got == ID("libs-local", ".evidence/a/b/other.json") {
		t.Error("two documents share an id")
	}
}

func TestUnitPaths(t *testing.T) {
	const (
		subject = "8f434346648f6b96df89dda901c5176b10a6d83961dd3c1ac88b59b2dc327aa4" // sha256("hi")
		doc     = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	)
	folder := Folder("org/app.jar", subject)
	if want := ".evidence/" + hexSHA256("org/app.jar") + "/" + subject; folder != want {
		t.Errorf("Folder = %q, want %q", folder, want)
	}
	at := time.UnixMilli(1774941164937)
	if got, want := FileName("slsa-provenance", at, doc, false), "slsa-provenance-1774941164937-01234567.json"; got != want {
		t.Errorf("FileName = %q, want %q", got, want)
	}
	if got, want := FileName("sbom", at, doc, true), "sbom-1774941164937-01234567.sigstore.json"; got != want {
		t.Errorf("FileName of a bundle = %q, want %q", got, want)
	}
	want := folder + "/attachments/" + doc + "-0123456789abcdef0123456789abcdef-report.pdf"
	for _, name := range []string{"report.pdf", "dir/report.pdf", "../../report.pdf"} {
		if got := AttachmentPath(folder, doc, name); got != want {
			t.Errorf("AttachmentPath(%q) = %q, want %q", name, got, want)
		}
	}
}
