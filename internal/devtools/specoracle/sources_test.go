package specoracle

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
)

// validSources has one row of each status and one root of each kind, in the
// order the file must keep.
const validSources = `{
  "sources": [
    {"slug": "artifactory-a", "index": "https://docs.jfrog.com/artifactory/reference/a/llms.txt", "project": "artifactory", "status": "fetched", "checked": "2026-12-19"},
    {"slug": "catalog", "project": "security", "status": "unpublished", "reason": "no reference family", "reference": "https://docs.jfrog.com/security/docs/catalog", "phases": ["P26"], "checked": "2026-12-19"},
    {"slug": "security-b", "index": "https://docs.jfrog.com/security/reference/b/llms.txt", "project": "security", "status": "fetched", "phases": ["P26", "P9b"], "checked": "2026-12-19"},
    {"slug": "security-c", "index": "https://docs.jfrog.com/security/reference/c/llms.txt", "project": "security", "status": "prose-only", "reason": "lists one overview page", "checked": "2026-12-19"},
    {"slug": "security-d", "index": "https://docs.jfrog.com/security/reference/d/llms.txt", "project": "security", "status": "duplicate", "covered_by": "security-b", "reason": "every operation is another family's", "checked": "2026-12-19"}
  ],
  "roots": [
    {"prefix": "/artifactory", "product": "Artifactory", "spec": "artifactory"},
    {"prefix": "/xray", "product": "Xray", "phases": ["P26", "P27"]}
  ]
}
`

// TestUnitReadSources: the catalogue is hand-edited by every ticket that adds
// a family, so each file-local mistake is refused with the row it is in. The
// rules that need Indexes, the inventory or api/src are
// tools/specoracle's TestUnitSourceCatalogue.
func TestUnitReadSources(t *testing.T) {
	write := func(t *testing.T, body string) string {
		t.Helper()
		path := filepath.Join(t.TempDir(), "oracle-sources.json")
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}

	got, err := ReadSources(write(t, validSources))
	if err != nil {
		t.Fatalf("a valid catalogue was refused: %v", err)
	}
	want := Sources{
		Sources: []Source{
			{
				Slug:    "artifactory-a",
				Index:   "https://docs.jfrog.com/artifactory/reference/a/llms.txt",
				Project: "artifactory", Status: "fetched", Checked: "2026-12-19",
			},
			{
				Slug: "catalog", Project: "security", Status: "unpublished",
				Reason:    "no reference family",
				Reference: "https://docs.jfrog.com/security/docs/catalog",
				Phases:    []string{"P26"}, Checked: "2026-12-19",
			},
			{
				Slug:    "security-b",
				Index:   "https://docs.jfrog.com/security/reference/b/llms.txt",
				Project: "security", Status: "fetched",
				Phases: []string{"P26", "P9b"}, Checked: "2026-12-19",
			},
			{
				Slug:    "security-c",
				Index:   "https://docs.jfrog.com/security/reference/c/llms.txt",
				Project: "security", Status: "prose-only",
				Reason: "lists one overview page", Checked: "2026-12-19",
			},
			{
				Slug:    "security-d",
				Index:   "https://docs.jfrog.com/security/reference/d/llms.txt",
				Project: "security", Status: "duplicate", CoveredBy: "security-b",
				Reason: "every operation is another family's", Checked: "2026-12-19",
			},
		},
		Roots: []Root{
			{Prefix: "/artifactory", Product: "Artifactory", Spec: "artifactory"},
			{Prefix: "/xray", Product: "Xray", Phases: []string{"P26", "P27"}},
		},
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("the catalogue did not round-trip (-want +got):\n%s", diff)
	}
	if diff := cmp.Diff(
		[]string{
			"https://docs.jfrog.com/artifactory/reference/a/llms.txt",
			"https://docs.jfrog.com/security/reference/b/llms.txt",
		},
		got.Indexes("fetched"),
	); diff != "" {
		t.Errorf("Indexes(fetched) (-want +got):\n%s", diff)
	}
	if got := got.Indexes("unpublished"); len(got) != 0 {
		t.Errorf("Indexes(unpublished) = %v, want none: such a row has no index", got)
	}

	// Catalogued is every row with an index, whatever its status: a
	// prose-only or duplicate row also answers for a family the site lists.
	if diff := cmp.Diff(
		[]string{
			"https://docs.jfrog.com/artifactory/reference/a/llms.txt",
			"https://docs.jfrog.com/security/reference/b/llms.txt",
			"https://docs.jfrog.com/security/reference/c/llms.txt",
			"https://docs.jfrog.com/security/reference/d/llms.txt",
		},
		got.Catalogued(),
	); diff != "" {
		t.Errorf("Catalogued (-want +got):\n%s", diff)
	}

	if _, err := ReadSources(filepath.Join(t.TempDir(), "absent.json")); err == nil ||
		!strings.Contains(err.Error(), "absent.json") {
		t.Errorf("a missing file = %v, want an error naming it", err)
	}

	const (
		rowA = `{"slug": "artifactory-a", "index": "https://docs.jfrog.com/artifactory/reference/a/llms.txt", "project": "artifactory", "status": "fetched", "checked": "2026-12-19"}`
		rowB = `{"slug": "security-b", "index": "https://docs.jfrog.com/security/reference/b/llms.txt", "project": "security", "status": "fetched", "checked": "2026-12-19"}`
		root = `{"prefix": "/artifactory", "product": "Artifactory", "spec": "artifactory"}`
		xray = `{"prefix": "/xray", "product": "Xray", "phases": ["P26"]}`
	)
	file := func(sources, roots string) string {
		return `{"sources": [` + sources + `], "roots": [` + roots + `]}`
	}
	for _, tc := range []struct {
		name, body, want string
	}{
		{
			"an unknown top-level field",
			`{"sources": [], "roots": [], "families": []}`,
			`"families"`,
		},
		{
			"an unknown field of a row",
			file(strings.Replace(rowA, `"checked"`, `"owner": "x", "checked"`, 1), root),
			`"owner"`,
		},
		{"not JSON", `{"sources": [`, "oracle-sources.json"},
		{"sources out of order", file(rowB+","+rowA, root), "artifactory-a"},
		{"roots out of order", file(rowA, xray+","+root), "/artifactory"},
		{"a repeated slug", file(rowA+","+rowA, root), "artifactory-a"},
		{
			"a repeated index",
			file(rowA+","+strings.Replace(rowA, `"artifactory-a"`, `"artifactory-b"`, 1), root),
			"artifactory-b",
		},
		{"a repeated prefix", file(rowA, root+","+root), "/artifactory"},
		{
			"an unknown status",
			file(strings.Replace(rowA, `"fetched"`, `"stubbed"`, 1), root),
			`artifactory-a: status "stubbed"`,
		},
		{
			"a checked that is not a date",
			file(strings.Replace(rowA, `"2026-12-19"`, `"19 December"`, 1), root),
			`artifactory-a: checked "19 December"`,
		},
		{
			"a checked that is no day of the calendar",
			file(strings.Replace(rowA, `"2026-12-19"`, `"2026-13-40"`, 1), root),
			`artifactory-a: checked "2026-13-40"`,
		},
		{
			"a phase of the wrong form in a source",
			file(strings.Replace(rowA, `"checked"`, `"phases": ["p26"], "checked"`, 1), root),
			`artifactory-a: phase "p26"`,
		},
		{
			"a phase of the wrong form in a root",
			file(rowA, strings.Replace(xray, `"P26"`, `"P26-27"`, 1)),
			`/xray: phase "P26-27"`,
		},
		{
			"a slug that is not its index's",
			file(strings.Replace(rowA, `"artifactory-a"`, `"artifactory-0"`, 1), root),
			`artifactory-0: slug`,
		},
		{
			"an empty project",
			file(strings.Replace(rowA, `"project": "artifactory"`, `"project": ""`, 1), root),
			`artifactory-a: project ""`,
		},
		{
			"a project of the wrong form",
			file(strings.Replace(rowA, `"project": "artifactory"`, `"project": "Artifactory"`, 1), root),
			`artifactory-a: project "Artifactory"`,
		},
		{
			"a project that is not its index's first segment",
			file(strings.Replace(rowA, `"project": "artifactory"`, `"project": "security"`, 1), root),
			`artifactory-a: project "security"`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ReadSources(write(t, tc.body))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("ReadSources = %v, want an error containing %q", err, tc.want)
			}
		})
	}
}
