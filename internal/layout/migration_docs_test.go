package layout

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/platform/testkit/repopath"
)

// migrationStreams is how many migration streams the repository has: a
// module's stream that the search below misses must fail, not pass unread.
const migrationStreams = 9

// TestUnitMigrationDocsListTheirTables: the comment of a migrations package
// is where a reader learns which tables a module owns, and a new migration
// does not touch it, so six of the eight had gone stale (#2734, #2743).
func TestUnitMigrationDocsListTheirTables(t *testing.T) {
	root := repopath.Root(t)
	var dirs []string
	for _, pattern := range []string{
		"internal/*/adapters/sql/migrations", "internal/platform/store/sql/migrations",
	} {
		found, err := filepath.Glob(filepath.Join(root, filepath.FromSlash(pattern)))
		if err != nil {
			t.Fatal(err)
		}
		dirs = append(dirs, found...)
	}
	if len(dirs) != migrationStreams {
		t.Fatalf("found %d migration streams, want %d: %q", len(dirs), migrationStreams, dirs)
	}
	for _, dir := range dirs {
		for _, p := range checkMigrationDoc(dir) {
			rel, err := filepath.Rel(root, dir)
			if err != nil {
				t.Fatal(err)
			}
			t.Errorf("%s/doc.go: %s", filepath.ToSlash(rel), p)
		}
	}
}

func TestUnitMigrationDocsRuleDetectsViolations(t *testing.T) {
	const conforming = "//   - The stream owns 2 tables, which no other stream creates or references:\n//     jobs and\n//     job_runs.\n"
	for _, tc := range []struct {
		name, doc string
		postgres  string // a further PostgreSQL migration
		sqlite    string // a further SQLite migration
		want      string // the one problem expected, or empty for none
	}{
		{name: "conforming", doc: conforming},
		{name: "no list", doc: "//   - Nothing.\n", want: "no \"The stream owns N tables\""},
		{
			name: "wrong count", doc: strings.Replace(conforming, "owns 2", "owns 3", 1),
			want: "says 3 tables on postgres; the migrations leave 2",
		},
		{
			name: "missing table", doc: strings.Replace(conforming, "jobs and", "jobs", 1),
			postgres: "-- +up\nCREATE TABLE job_locks (id INT);\n-- +down\nDROP TABLE job_locks;\n",
			want:     "does not name job_locks",
		},
		{
			name: "table no migration leaves", doc: strings.Replace(conforming, "job_runs", "job_runs, job_old", 1),
			want: "names job_old, which no migration leaves",
		},
		{
			name: "table named with a digit", doc: strings.Replace(
				strings.Replace(conforming, "owns 2", "owns 3", 1), "job_runs", "job_runs, job_v2_locks", 1),
			postgres: "-- +up\nCREATE TABLE job_v2_locks (id INT);\n-- +down\nDROP TABLE job_v2_locks;\n",
			sqlite:   "-- +up\nCREATE TABLE job_v2_locks (id INT);\n-- +down\nDROP TABLE job_v2_locks;\n",
		},
		{
			name: "digit table no migration leaves", doc: strings.Replace(conforming, "job_runs", "job_runs, job_v2_old", 1),
			want: "names job_v2_old, which no migration leaves",
		},
		{
			name: "one count per store", doc: strings.Replace(
				strings.Replace(conforming, "owns 2 tables", "owns 3 tables on PostgreSQL and 2 on SQLite", 1),
				"job_runs", "job_runs, job_locks and the function job_take", 1),
			postgres: "-- +up\nCREATE TABLE job_locks (id INT);\nCREATE FUNCTION job_take(\n-- +down\nDROP TABLE job_locks;\n",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			// The second migration rebuilds a table and drops another, and its
			// down section creates one: none of those is a table of its own.
			for _, store := range migrationStores {
				write(t, filepath.Join(dir, store, "0001_baseline.sql"),
					"-- +up\nCREATE TABLE jobs (id INT);\nCREATE TABLE runs (id INT);\nCREATE TABLE gone (id INT);\n-- +down\n")
				write(t, filepath.Join(dir, store, "0002_rebuild.sql"),
					"-- +up\nALTER TABLE jobs RENAME TO jobs_old;\nCREATE TABLE jobs (id BIGINT);\nDROP TABLE jobs_old;\n"+
						"ALTER TABLE runs RENAME TO job_runs;\nDROP TABLE IF EXISTS gone;\n-- +down\nCREATE TABLE gone (id INT);\n")
			}
			if tc.postgres != "" {
				write(t, filepath.Join(dir, "postgres", "0003_more.sql"), tc.postgres)
			}
			if tc.sqlite != "" {
				write(t, filepath.Join(dir, "sqlite", "0003_more.sql"), tc.sqlite)
			}
			write(t, filepath.Join(dir, "doc.go"), "// Package migrations.\n//\n"+tc.doc+"//\n// # References\npackage migrations\n")
			problems := checkMigrationDoc(dir)
			if tc.want == "" && problems != nil {
				t.Fatalf("problems in a conforming stream: %q", problems)
			}
			if tc.want != "" && !slices.ContainsFunc(problems, func(p string) bool { return strings.Contains(p, tc.want) }) {
				t.Fatalf("problems = %q; want one containing %q", problems, tc.want)
			}
		})
	}
}

var (
	migrationStores = []string{"postgres", "sqlite"}

	// ownsTables is the count a stream's comment opens its list with: one
	// for both stores, or PostgreSQL's and then SQLite's.
	ownsTables = regexp.MustCompile(`The stream owns (\d+) tables(?: on PostgreSQL and (\d+) on SQLite)?`)
	// docName is a name in the list that cannot be an English word. A digit
	// may follow an underscore's letter, as in release_bundle_v2_files.
	docName = regexp.MustCompile(`[a-z]+(?:_[a-z0-9]+)+`)
	// tableChange is a statement that changes which tables or functions exist.
	tableChange = regexp.MustCompile(
		`(?im)^\s*(?:(CREATE|DROP) (TABLE|FUNCTION) (?:IF (?:NOT )?EXISTS )?(\w+)|ALTER TABLE (\w+) RENAME TO (\w+))`)
)

// checkMigrationDoc returns every way the comment of the migrations package
// at dir disagrees with the tables its migrations leave on each store.
func checkMigrationDoc(dir string) []string {
	source, err := os.ReadFile(filepath.Join(dir, "doc.go"))
	if err != nil {
		return []string{err.Error()}
	}
	at := ownsTables.FindStringSubmatchIndex(string(source))
	if at == nil {
		return []string{`no "The stream owns N tables" in the package comment`}
	}
	// The list ends with its bullet: at the next one, or at a blank line.
	list := string(source)[at[0]:]
	for _, end := range []string{"\n//   - ", "\n//\n"} {
		list, _, _ = strings.Cut(list, end)
	}
	counts := ownsTables.FindStringSubmatch(list)
	stated := map[string]string{"postgres": counts[1], "sqlite": counts[1]}
	if counts[2] != "" {
		stated["sqlite"] = counts[2]
	}

	var problems []string
	tables, functions := map[string]bool{}, map[string]bool{}
	for _, store := range migrationStores {
		left, made, err := migratedTables(filepath.Join(dir, store))
		if err != nil {
			return append(problems, err.Error())
		}
		if stated[store] != strconv.Itoa(len(left)) {
			problems = append(problems, fmt.Sprintf("says %s tables on %s; the migrations leave %d", stated[store], store, len(left)))
		}
		for name := range left {
			tables[name] = true
		}
		for name := range made {
			functions[name] = true
		}
	}
	for name := range tables {
		if !regexp.MustCompile(`\b` + regexp.QuoteMeta(name) + `\b`).MatchString(list) {
			problems = append(problems, "does not name "+name)
		}
	}
	for _, name := range docName.FindAllString(list, -1) {
		if !tables[name] && !functions[name] {
			problems = append(problems, "names "+name+", which no migration leaves")
		}
	}
	slices.Sort(problems)
	return slices.Compact(problems)
}

// migratedTables returns the tables and the functions that the up sections
// of the migrations in dir leave, applied in version order.
func migratedTables(dir string) (tables, functions map[string]bool, err error) {
	files, err := filepath.Glob(filepath.Join(dir, "*.sql"))
	if err != nil {
		return nil, nil, fmt.Errorf("migrations: %w", err)
	}
	if len(files) == 0 {
		return nil, nil, fmt.Errorf("no migrations in %s", dir)
	}
	slices.Sort(files)
	tables, functions = map[string]bool{}, map[string]bool{}
	for _, file := range files {
		source, err := os.ReadFile(file)
		if err != nil {
			return nil, nil, fmt.Errorf("migrations: %w", err)
		}
		up, _, _ := strings.Cut(string(source), "-- +down")
		for _, m := range tableChange.FindAllStringSubmatch(up, -1) {
			if m[4] != "" {
				delete(tables, m[4])
				tables[m[5]] = true
				continue
			}
			set := tables
			if strings.EqualFold(m[2], "FUNCTION") {
				set = functions
			}
			if strings.EqualFold(m[1], "CREATE") {
				set[m[3]] = true
			} else {
				delete(set, m[3])
			}
		}
	}
	return tables, functions, nil
}
