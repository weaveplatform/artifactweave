package selection

import "testing"

func TestUnitFolderOfIsRepositoryRelative(t *testing.T) {
	for path, want := range map[string]string{
		"com/acme/app/1.0/app-1.0.jar": "com/acme/app/1.0",
		"/releases/app.tgz":            "releases",
		"root.bin":                     "",
	} {
		if got := FolderOf(path); got != want {
			t.Errorf("FolderOf(%q) = %q; want %q", path, got, want)
		}
	}
}

// The table follows "Create a Cleanup Policy" [D]: releases/* starts with
// releases/, */production ends with /production, no star is an exact match.
func TestUnitFolderPatternsFollowDocumentedMatching(t *testing.T) {
	for name, tc := range map[string]struct {
		included, excluded []string
		folder             string
		excludedHit, inc   bool
	}{
		"no lists":                 {folder: "any/where", inc: true},
		"exact":                    {included: []string{"com/example/releases"}, folder: "com/example/releases", inc: true},
		"exact is not a prefix":    {included: []string{"com/example"}, folder: "com/example/releases"},
		"prefix":                   {included: []string{"releases/*"}, folder: "releases/app/1.0", inc: true},
		"prefix needs the slash":   {included: []string{"releases/*"}, folder: "releases"},
		"suffix":                   {included: []string{"*/production"}, folder: "team/a/production", inc: true},
		"suffix is anchored":       {included: []string{"*/production"}, folder: "production/team"},
		"trimmed entry":            {included: []string{"  releases/*  "}, folder: "releases/x", inc: true},
		"lone star is no filter":   {included: []string{"*"}, folder: "", inc: true},
		"double star is no filter": {included: []string{"**"}, folder: "", inc: true},
		"any entry matches":        {included: []string{"a/*", "b/*"}, folder: "b/c", inc: true},
		"regex is literal":         {included: []string{"rel.ases/*"}, folder: "releases/x"},
		"exclusion matches":        {excluded: []string{"*/snapshots"}, folder: "libs/snapshots", excludedHit: true, inc: true},
		"exclusion and inclusion":  {included: []string{"libs/*"}, excluded: []string{"*/snapshots"}, folder: "libs/snapshots", excludedHit: true, inc: true},
	} {
		t.Run(name, func(t *testing.T) {
			f := NewFolders(tc.included, tc.excluded)
			if got := f.Excluded(tc.folder); got != tc.excludedHit {
				t.Fatalf("excluded = %v; want %v", got, tc.excludedHit)
			}
			if got := f.Included(tc.folder); got != tc.inc {
				t.Fatalf("included = %v; want %v", got, tc.inc)
			}
		})
	}
	if NewFolders(nil, nil).Active() || NewFolders([]string{"*"}, nil).Active() || !NewFolders(nil, []string{"x"}).Active() {
		t.Fatal("folder rules reported the wrong lead requirement")
	}
}
