package capabilityinventory

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/platform/testkit/repopath"
)

// storedPhrases are the phrases by which a document says that something is
// accepted or stored without effect. They are matched case-insensitively.
var storedPhrases = []string{
	"accepted and stored",
	"stored only",
	"stored-only",
	"accepted and ignored",
	"stored/inert",
	"persists but",
	"stored but not used",
	"stored but not returned",
	"nothing acts on it",
}

// storedNoteSources are the files scanned beside docs/**/*.md: the model's
// own comment on its inert fields.
var storedNoteSources = []string{"internal/artifacts/api/repo/repo.go"}

// skipped are the documents the scan leaves out: the API ledger's research,
// whose state texts are the operation kind's, and the two generated pages
// that repeat the gaps' own text.
func skipped(rel string) bool {
	return strings.HasPrefix(rel, "docs/research/api-reliability/") || rel == gapsMarkdown || rel == PhaseGapsPath
}

// noteLine is one line that matches a phrase.
type noteLine struct {
	path, text, phrase string
	line               int
	identifiers        []string
}

var (
	backticked = regexp.MustCompile("`([^`]+)`")
	// identifier is a backticked name a row could account for: a field, an
	// action, a path. A JSON literal or a number is a value, not a name.
	identifier = regexp.MustCompile(`^[A-Za-z_./][A-Za-z0-9_./{}-]*$`)
	// jsonLiterals look like names but are the values a note quotes, such
	// as a default of `false`.
	jsonLiterals = []string{"true", "false", "null"}
)

// scanNoteLines returns every line of the scanned files that holds a phrase,
// with its backticked identifiers. Windows checks Markdown out with CRLF.
func scanNoteLines(t *testing.T, root string) []noteLine {
	t.Helper()
	var files []string
	err := filepath.WalkDir(filepath.Join(root, "docs"), func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		rel = filepath.ToSlash(rel)
		if !d.IsDir() && strings.HasSuffix(rel, ".md") && !skipped(rel) {
			files = append(files, rel)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	files = append(files, storedNoteSources...)
	var out []noteLine
	for _, rel := range files {
		data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n")
		for i, text := range lines {
			if l, ok := matchNote(rel, i+1, text); ok {
				out = append(out, l)
			}
		}
	}
	return out
}

// matchNote returns the note a line makes, if it holds a phrase.
func matchNote(path string, line int, text string) (noteLine, bool) {
	lower := strings.ToLower(text)
	i := slices.IndexFunc(storedPhrases, func(p string) bool { return strings.Contains(lower, p) })
	if i < 0 {
		return noteLine{}, false
	}
	l := noteLine{path: path, text: text, phrase: storedPhrases[i], line: line}
	for _, m := range backticked.FindAllStringSubmatch(text, -1) {
		if identifier.MatchString(m[1]) && !slices.Contains(jsonLiterals, m[1]) && !slices.Contains(l.identifiers, m[1]) {
			l.identifiers = append(l.identifiers, m[1])
		}
	}
	return l, true
}

// accounts reports whether a row's subject accounts for a backticked name:
// the name is the subject's item, without its kind prefix and scope, or the
// item's last dotted segment, or the path of a request row's item.
func accounts(subject, name string) bool {
	_, item, ok := strings.Cut(subject, "/")
	if !ok {
		return false
	}
	item, _, _ = strings.Cut(item, "@")
	return item == name || item[strings.LastIndex(item, ".")+1:] == name || strings.HasSuffix(item, " "+name)
}

// storedNoteProblems checks every matching line against the rows and the
// reviewed notes: each backticked identifier is accounted for by a row or a
// reviewed note of its path, a line without one is reviewed by path and
// phrase, and a reviewed note whose line is gone is stale.
func storedNoteProblems(lines []noteLine, rows []Row, reviewed []ReviewedNote) []string {
	var problems []string
	used := make([]bool, len(reviewed))
	review := func(l noteLine, id string) bool {
		found := false
		for i, n := range reviewed {
			if n.Path == l.path && strings.EqualFold(n.Phrase, l.phrase) && n.Identifier == id {
				used[i], found = true, true
			}
		}
		return found
	}
	for _, l := range lines {
		if len(l.identifiers) == 0 {
			if !review(l, "") {
				problems = append(problems, fmt.Sprintf("%s:%d: %q has no backticked identifier and no reviewed note", l.path, l.line, l.phrase))
			}
			continue
		}
		for _, id := range l.identifiers {
			if slices.ContainsFunc(rows, func(r Row) bool { return accounts(r.Subject, id) }) {
				continue
			}
			if !review(l, id) {
				problems = append(problems, fmt.Sprintf("%s:%d: %q: `%s` has no row and no reviewed note", l.path, l.line, l.phrase, id))
			}
		}
	}
	for i, n := range reviewed {
		if !used[i] {
			problems = append(problems, fmt.Sprintf("reviewed note %s %q %q: no line of %s holds it", n.Path, n.Phrase, n.Identifier, n.Path))
		}
	}
	return problems
}

func TestUnitStoredOnlyNotesAreMapped(t *testing.T) {
	t.Run("rejects", func(t *testing.T) {
		note := func(text string) noteLine {
			l, ok := matchNote("docs/research/x.md", 7, text)
			if !ok {
				t.Fatalf("%q matches no phrase", text)
			}
			return l
		}
		rows := []Row{{Subject: "repository/xrayIndex"}}
		for _, tc := range []struct {
			name     string
			lines    []noteLine
			reviewed []ReviewedNote
			want     string
		}{
			{
				name:  "a backticked identifier no row has",
				lines: []noteLine{note("`xrayIndex` and `newFlag` are accepted and stored only.")},
				want:  "docs/research/x.md:7: \"accepted and stored\": `newFlag` has no row",
			},
			{
				name:  "a line without an identifier that no reviewed note covers",
				lines: []noteLine{note("The rest are stored-only.")},
				want:  "docs/research/x.md:7: \"stored-only\" has no backticked identifier",
			},
			{
				name:     "a reviewed note whose line is gone",
				reviewed: []ReviewedNote{{Path: "docs/research/x.md", Phrase: "stored only", Identifier: "gone", Reason: "r"}},
				want:     `reviewed note docs/research/x.md "stored only" "gone"`,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				got := storedNoteProblems(tc.lines, rows, tc.reviewed)
				if !slices.ContainsFunc(got, func(p string) bool { return strings.Contains(p, tc.want) }) {
					t.Fatalf("no problem contains %q; got %q", tc.want, got)
				}
			})
		}
	})

	root := repopath.Root(t)
	inv, loaded := Load(repopath.Path(t, inventoryDir))
	for _, p := range loaded {
		t.Error(p)
	}
	file, ok := inv.Files["inert-field"]
	if !ok {
		t.Fatalf("%s/inert-fields.json is missing", inventoryDir)
	}
	lines := scanNoteLines(t, root)
	for _, p := range storedNoteProblems(lines, file.Rows, file.ReviewedNotes) {
		t.Error(p)
	}
	t.Logf("notes=%d", len(lines))
}
