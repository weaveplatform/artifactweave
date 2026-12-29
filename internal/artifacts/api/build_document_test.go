package api

import "testing"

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
