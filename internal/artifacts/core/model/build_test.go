package model

import (
	"testing"
	"time"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
)

func TestUnitEncodeBuildInfoSegment(t *testing.T) {
	// Expected values follow jfrog-client-go's encodeForBuildInfoRepository,
	// including its %22 for an apostrophe.
	for in, want := range map[string]string{
		"app":              "app",
		"team/app":         "team%2Fapp",
		`a\b|c*d?e`:        "a%5Cb%7Cc%2Ad%3Fe",
		"it's":             "it%22s",
		"a:b;c%d":          "a%3Ab%3Bc%25d",
		"a / b":            "a%20%2F%20b",
		"a\t/\nb":          "a%20%2F%20b",
		"two  words":       "two  words",
		"x /y":             "x%20%2Fy",
		"x/ y":             "x%2F%20y",
		"1.2.3-rc+build.4": "1.2.3-rc+build.4",
	} {
		if got := EncodeBuildInfoSegment(in); got != want {
			t.Errorf("EncodeBuildInfoSegment(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestUnitBuildDocumentPathReadsBack: artifacts/api's BuildOfDocument is
// the reverse of the encoding DocumentItem writes, for every character the
// encoding escapes, in the name and in the number.
func TestUnitBuildDocumentPathReadsBack(t *testing.T) {
	names := []string{
		"app", "team/app", `a\b|c*d?e`, "it's", "a:b;c%d", "a / b", "two  words", "x /y", "x/ y",
		"1.2.3-rc+build.4", "%2F", "-",
	}
	for _, name := range names {
		for _, number := range names {
			_, full := Build{Name: name, Number: number, Started: time.UnixMilli(1700000000123)}.DocumentItem()
			gotName, gotNumber, ok := artapi.BuildOfDocument(full)
			if !ok || gotName != name || gotNumber != number {
				t.Errorf("BuildOfDocument(%q) = %q, %q, %v; want %q, %q", full, gotName, gotNumber, ok, name, number)
			}
		}
	}
}

func TestUnitBuildInfoRepo(t *testing.T) {
	for in, want := range map[string]string{
		"":        "artifactory-build-info",
		"default": "artifactory-build-info",
		"proj":    "proj-build-info",
		"a:b":     "a%3Ab-build-info",
	} {
		if got := BuildInfoRepo(in); got != want {
			t.Errorf("BuildInfoRepo(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestUnitBuildDocumentItem(t *testing.T) {
	started := time.Date(2026, 10, 15, 9, 30, 0, 123_456_789, time.UTC)
	b := Build{ProjectKey: "proj", Name: "team/app", Number: "1.0 / rc", Started: started}
	repo, full := b.DocumentItem()
	if repo != "proj-build-info" {
		t.Errorf("repo = %q", repo)
	}
	if want := "team%2Fapp/1.0%20%2F%20rc-1792056600123.json"; full != want {
		t.Errorf("path = %q, want %q", full, want)
	}
}

func TestUnitBuildRun(t *testing.T) {
	at := time.Unix(1_700_000_000, 0).UTC()
	b := Build{
		ID: 7, ProjectKey: "p", Name: "n", Number: "3", Started: at, Created: at.Add(time.Second),
		URL: "https://ci", Document: []byte("{}"),
	}
	want := BuildRun{
		ID:         7,
		ProjectKey: "p",
		Name:       "n",
		Number:     "3",
		Started:    at,
		Created:    at.Add(time.Second),
	}
	if got := b.Run(); got != want {
		t.Fatalf("Run() = %+v, want %+v", got, want)
	}
}

// TestUnitBuildDocumentPathMatchesDocumentItem: artifacts/api's
// BuildDocumentPath, which a module outside artifacts names a document by,
// is the path DocumentItem stores it at, for names with white space, a slash
// beside a space and each character AQL treats specially.
func TestUnitBuildDocumentPathMatchesDocumentItem(t *testing.T) {
	started := time.Date(2026, 12, 30, 19, 20, 0, 987_000_000, time.UTC)
	names := []string{
		"app", "two  words", "a\tb\nc", "a / b", "x /y", "x/ y", `a\b`, "a|b", "a*b", "a?b", "it's", "a:b", "a;b", "a%b",
	}
	for _, name := range names {
		for _, number := range names {
			_, want := Build{ProjectKey: "proj", Name: name, Number: number, Started: started}.DocumentItem()
			if got := artapi.BuildDocumentPath(name, number, started); got != want {
				t.Errorf("BuildDocumentPath(%q, %q) = %q, DocumentItem gives %q", name, number, got, want)
			}
			if want != EncodeBuildInfoSegment(name)+"/"+EncodeBuildInfoSegment(number)+"-1798658400987.json" {
				t.Errorf("DocumentItem(%q, %q) = %q", name, number, want)
			}
		}
	}
}
