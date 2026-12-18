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

func TestUnitNormalizeFoldersTrimsAndDropsRepeats(t *testing.T) {
	if got := NormalizeFolders(nil); got != nil {
		t.Fatalf("nil list became %q", got)
	}
	got := NormalizeFolders([]string{" releases/* ", "releases/*", "", "team/*"})
	want := []string{"releases/*", "", "team/*"}
	if len(got) != len(want) {
		t.Fatalf("NormalizeFolders = %q; want %q", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("NormalizeFolders = %q; want %q", got, want)
		}
	}
}

// The limits follow "Create a Cleanup Policy" [D]: up to ten entries per list,
// a wildcard only at the start or the end, and no **.
func TestUnitValidateFoldersRefusesUndocumentedPatterns(t *testing.T) {
	eleven := make([]string, MaxFolderPaths+1)
	for i := range eleven {
		eleven[i] = string(rune('a' + i))
	}
	for name, tc := range map[string]struct {
		included, excluded []string
		message            string
	}{
		"ten entries":     {included: eleven[:MaxFolderPaths]},
		"edge wildcards":  {included: []string{"*/production", "releases/*", "*team*"}, excluded: []string{"*"}},
		"too many":        {excluded: eleven, message: "excludedFolderPaths accepts at most 10 entries"},
		"empty entry":     {included: []string{""}, message: "includedFolderPaths entries must be nonempty paths"},
		"control":         {excluded: []string{"a\tb"}, message: "excludedFolderPaths entries must be nonempty paths"},
		"invalid utf-8":   {included: []string{"\xff"}, message: "includedFolderPaths entries must be nonempty paths"},
		"inner wildcard":  {included: []string{"a/*/b"}, message: "includedFolderPaths accepts a wildcard only at the start or the end of an entry, and not **"},
		"double wildcard": {excluded: []string{"releases/**"}, message: "excludedFolderPaths accepts a wildcard only at the start or the end of an entry, and not **"},
		"in both lists":   {included: []string{"a", "b"}, excluded: []string{"b"}, message: `includedFolderPaths and excludedFolderPaths cannot both contain "b"`},
	} {
		t.Run(name, func(t *testing.T) {
			err := ValidateFolders(tc.included, tc.excluded)
			switch {
			case tc.message == "" && err != nil:
				t.Fatalf("refused: %v", err)
			case tc.message != "" && (err == nil || err.Error() != tc.message):
				t.Fatalf("error %v; want %q", err, tc.message)
			}
		})
	}
}
