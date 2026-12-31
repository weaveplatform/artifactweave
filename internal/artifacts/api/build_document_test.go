package api

import (
	"testing"
	"time"
)

// TestUnitBuildOfDocument: a build-info document's path gives the build's
// name and number with the CLI's escapes reversed, a number keeps its own
// hyphens, and a path that is no document's gives nothing.
func TestUnitBuildOfDocument(t *testing.T) {
	for _, tc := range []struct{ path, name, number string }{
		{"app/42-1700000000000.json", "app", "42"},
		{"/app/42-1700000000000.json", "app", "42"},
		{"my app/1.0-rc-1-1700000000000.json", "my app", "1.0-rc-1"},
		{"team%2Fapp/a%3Ab%3Bc-17.json", "team/app", "a:b;c"},
		{"a%5Cb%7Cc%2Ad%3Fe%22f%25g/1-2.json", `a\b|c*d?e'f%g`, "1"},
		{"a%2F%20b/n%20%2Fm-5.json", "a/ b", "n /m"},
	} {
		name, number, ok := BuildOfDocument(tc.path)
		if !ok || name != tc.name || number != tc.number {
			t.Errorf("BuildOfDocument(%q) = %q, %q, %v; want %q, %q", tc.path, name, number, ok, tc.name, tc.number)
		}
	}
	for _, path := range []string{
		"", "app", "app/42.json", "app/42-1700000000000.txt", "app/42-.json", "app/42-17x.json",
		"app/sub/42-17.json", "app/-17.json", "/42-17.json", "app%2/42-17.json", "app%41/42-17.json",
		"app/4%-17.json", "app/%2", "app/42-17.json/more",
	} {
		if name, number, ok := BuildOfDocument(path); ok {
			t.Errorf("BuildOfDocument(%q) = %q, %q; want no build", path, name, number)
		}
	}
}

// TestUnitBuildDocumentPath: the path of a run's document is its encoded
// name, its encoded number and its start in milliseconds, and
// BuildOfDocument reads the name and number back, for white space, a slash
// beside a space and each character AQL treats specially.
func TestUnitBuildDocumentPath(t *testing.T) {
	started := time.Date(2026, 12, 30, 19, 20, 0, 0, time.UTC)
	const millis = "1798658400000"
	for _, tc := range []struct{ name, number, want string }{
		{"example", "1", "example/1-" + millis + ".json"},
		{"team/app", "1.0-rc-1", "team%2Fapp/1.0-rc-1-" + millis + ".json"},
		{"a / b", "n /m", "a%20%2F%20b/n%20%2Fm-" + millis + ".json"},
		{`a\b|c*d?e'f:g;h%i`, "7", "a%5Cb%7Cc%2Ad%3Fe%22f%3Ag%3Bh%25i/7-" + millis + ".json"},
		{"two  words", "x/ y", "two  words/x%2F%20y-" + millis + ".json"},
	} {
		got := BuildDocumentPath(tc.name, tc.number, started)
		if got != tc.want {
			t.Errorf("BuildDocumentPath(%q, %q) = %q, want %q", tc.name, tc.number, got, tc.want)
		}
		name, number, ok := BuildOfDocument(got)
		if !ok || name != tc.name || number != tc.number {
			t.Errorf("BuildOfDocument(%q) = %q, %q, %v; want %q, %q", got, name, number, ok, tc.name, tc.number)
		}
	}
	// Every white-space rune is written as a space, which is what reads back.
	tabbed := BuildDocumentPath("a\tb", "1\n2", started)
	if name, number, ok := BuildOfDocument(tabbed); !ok || name != "a b" || number != "1 2" {
		t.Errorf("BuildOfDocument(%q) = %q, %q, %v", tabbed, name, number, ok)
	}
}
