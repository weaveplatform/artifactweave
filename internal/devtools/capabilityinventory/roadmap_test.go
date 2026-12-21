package capabilityinventory

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/platform/testkit/repopath"
)

const (
	roadmapMarkdown  = "docs/implementation/capability-roadmap.md"
	roadmapJSON      = inventoryDir + "/roadmap.json"
	supersessionJSON = inventoryDir + "/supersessions.json"
	formatInventory  = "docs/implementation/package-format-inventory.json"
	deviationsMD     = "docs/implementation/deviations.md"
)

// roadmapTables are the five generated regions of the roadmap, in the order
// the roadmap holds them.
var roadmapTables = []string{"delivered", "ownership", "type-class", "new-type", "supersession"}

// testRoadmap is the tests' own reading of roadmap.json and
// supersessions.json, decoded apart from the library's types so the two are
// checked against each other.
type testRoadmap struct {
	Schema  int              `json:"schema"`
	NextID  int              `json:"next_id"`
	Retired []string         `json:"retired"`
	Rows    []testRoadmapRow `json:"rows"`
}

type testRoadmapRow struct {
	ID     string   `json:"id"`
	Table  string   `json:"table"`
	Cells  []string `json:"cells"`
	Phases []string `json:"phases"`
	Types  []string `json:"types"`
}

func readTestRoadmap(t *testing.T, root, rel string) testRoadmap {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
	if err != nil {
		t.Fatal(err)
	}
	var f testRoadmap
	if err := json.Unmarshal(data, &f); err != nil {
		t.Fatalf("%s: %v", rel, err)
	}
	return f
}

// buildStatusPhases returns the phases of the plan's Build status table.
func buildStatusPhases(t *testing.T) map[string]bool {
	t.Helper()
	plan := strings.ReplaceAll(string(repopath.Read(t, planPath)), "\r\n", "\n")
	_, section, ok := strings.Cut(plan, "\n## Build status\n")
	if !ok {
		t.Fatalf("%s has no Build status section", planPath)
	}
	section, _, _ = strings.Cut(section, "\n## ")
	phases := map[string]bool{}
	for _, m := range regexp.MustCompile(`(?m)^\| (P[0-9]+[a-z]?) `).FindAllStringSubmatch(section, -1) {
		phases[m[1]] = true
	}
	if len(phases) == 0 {
		t.Fatalf("%s: the Build status table names no phase", planPath)
	}
	return phases
}

func TestUnitRoadmapRowsHaveStableIDs(t *testing.T) {
	root := repopath.Root(t)
	phases := buildStatusPhases(t)
	tables := []string{"delivered", "ownership", "type-class", "new-type"}
	for _, c := range []struct {
		rel     string
		form    *regexp.Regexp
		prefix  string
		capRows bool
	}{
		{roadmapJSON, regexp.MustCompile(`^CAP-[0-9]{4}$`), "CAP-", true},
		{supersessionJSON, regexp.MustCompile(`^SUP-[0-9]{2}$`), "SUP-", false},
	} {
		f := readTestRoadmap(t, root, c.rel)
		if f.Schema != 1 {
			t.Errorf("%s: schema %d, want 1", c.rel, f.Schema)
		}
		if len(f.Rows) == 0 {
			t.Errorf("%s has no rows", c.rel)
		}
		highest := 0
		number := func(id string) int {
			n, _ := strconv.Atoi(strings.TrimPrefix(id, c.prefix))
			highest = max(highest, n)
			return n
		}
		seen := map[string]bool{}
		for _, id := range f.Retired {
			if !c.form.MatchString(id) {
				t.Errorf("%s: retired %q does not have the form %s", c.rel, id, c.form)
			}
			number(id)
		}
		for _, r := range f.Rows {
			if !c.form.MatchString(r.ID) {
				t.Errorf("%s: %q does not have the form %s", c.rel, r.ID, c.form)
			}
			if seen[r.ID] {
				t.Errorf("%s: %s occurs twice", c.rel, r.ID)
			}
			seen[r.ID] = true
			if slices.Contains(f.Retired, r.ID) {
				t.Errorf("%s: %s is retired and still assigned", c.rel, r.ID)
			}
			number(r.ID)
			if !c.capRows {
				continue
			}
			if !slices.Contains(tables, r.Table) {
				t.Errorf("%s: %s: table %q is not one of %v", c.rel, r.ID, r.Table, tables)
			}
			if len(r.Phases) == 0 {
				t.Errorf("%s: %s names no phase", c.rel, r.ID)
			}
			for _, p := range r.Phases {
				if !phases[p] {
					t.Errorf("%s: %s: phase %q is not a phase of the plan's Build status", c.rel, r.ID, p)
				}
			}
		}
		if f.NextID <= highest {
			t.Errorf("%s: next_id %d is not above the highest assigned or retired number %d", c.rel, f.NextID, highest)
		}
	}
}

// roadmapRepo copies the roadmap, its inventory directory and the files the
// roadmap rules read into a new repository root, and returns the root, the
// inventory directory and the generated gaps Markdown path. A Windows
// checkout gives Markdown CRLF line ends; the copies are LF, as the library
// writes them.
func roadmapRepo(t *testing.T) (root, dir, output string) {
	t.Helper()
	root = t.TempDir()
	for _, rel := range []string{roadmapMarkdown, planPath, formatInventory, deviationsMD} {
		writeFile(t, root, rel, strings.ReplaceAll(string(repopath.Read(t, rel)), "\r\n", "\n"))
	}
	entries, err := os.ReadDir(repopath.Path(t, inventoryDir))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if !e.IsDir() {
			writeFile(t, root, inventoryDir+"/"+e.Name(), string(repopath.Read(t, inventoryDir+"/"+e.Name())))
		}
	}
	if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(roadmapJSON))); err != nil {
		t.Fatalf("%s: %v", roadmapJSON, err)
	}
	return root, filepath.Join(root, filepath.FromSlash(inventoryDir)), filepath.Join(root, filepath.FromSlash(gapsMarkdown))
}

// region returns the text between the markers of the named table, and
// whether both markers are there in order.
func region(md, table string) (string, bool) {
	_, rest, ok := strings.Cut(md, "<!-- capability-inventory:begin "+table+" -->\n")
	if !ok {
		return "", false
	}
	text, _, ok := strings.Cut(rest, "<!-- capability-inventory:end "+table+" -->")
	return text, ok
}

func TestUnitRoadmapTablesGenerated(t *testing.T) {
	root, dir, output := roadmapRepo(t)
	if _, err := Generate(dir, output, root, nil); err != nil {
		t.Fatal(err)
	}
	rendered, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(roadmapMarkdown)))
	if err != nil {
		t.Fatal(err)
	}
	committed := strings.ReplaceAll(string(repopath.Read(t, roadmapMarkdown)), "\r\n", "\n")
	for _, table := range roadmapTables {
		want, ok := region(string(rendered), table)
		if !ok {
			t.Errorf("table %s: the rendering has no markers", table)
			continue
		}
		got, ok := region(committed, table)
		if !ok {
			t.Errorf("table %s: %s has no capability-inventory markers for it", table, roadmapMarkdown)
			continue
		}
		if got == want {
			continue
		}
		wantLines, gotLines := strings.Split(want, "\n"), strings.Split(got, "\n")
		for i := range max(len(wantLines), len(gotLines)) {
			w, g := line(wantLines, i), line(gotLines, i)
			if w != g {
				t.Errorf("table %s differs at row %s:\n committed %q\n rendered  %q", table, firstCell(w+g), g, w)
				break
			}
		}
	}
}

func line(lines []string, i int) string {
	if i < len(lines) {
		return lines[i]
	}
	return ""
}

// firstCell returns the first ID-shaped cell text of a table line.
func firstCell(s string) string {
	if m := regexp.MustCompile(`(CAP-[0-9]{4}|SUP-[0-9]{2})`).FindString(s); m != "" {
		return m
	}
	return strconv.Quote(s)
}

// replaceAfter replaces the first old after the first anchor in s, and fails
// the test when either is missing.
func replaceAfter(t *testing.T, s, anchor, old, repl string) string {
	t.Helper()
	i := strings.Index(s, anchor)
	if i < 0 {
		t.Fatalf("%q not found", anchor)
	}
	j := strings.Index(s[i:], old)
	if j < 0 {
		t.Fatalf("%q not found after %q", old, anchor)
	}
	return s[:i+j] + repl + s[i+j+len(old):]
}

// gapCiting returns the ID of the first gap in file order whose roadmap_row
// is one of rows, or any gap's when rows is empty.
func gapCiting(t *testing.T, gaps string, rows ...string) string {
	t.Helper()
	var file struct {
		Gaps []struct {
			ID         string `json:"id"`
			RoadmapRow string `json:"roadmap_row"`
		} `json:"gaps"`
	}
	if err := json.Unmarshal([]byte(gaps), &file); err != nil {
		t.Fatal(err)
	}
	for _, g := range file.Gaps {
		if g.RoadmapRow != "" && (len(rows) == 0 || slices.Contains(rows, g.RoadmapRow)) {
			return g.ID
		}
	}
	t.Fatalf("no gap has a roadmap_row in %v", rows)
	return ""
}

func TestUnitRoadmapCheckRejectsDrift(t *testing.T) {
	read := func(t *testing.T, root, rel string) string {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	write := func(t *testing.T, root, rel, body string) { t.Helper(); writeFile(t, root, rel, body) }
	gapsRel := inventoryDir + "/" + GapsFile
	cases := []struct {
		name string
		// regenerate rewrites the Markdown after the mutation, so that the
		// problem comes from the rule the case names and not from drift.
		regenerate bool
		mutate     func(t *testing.T, root string) (id string)
	}{
		{"id-removed", false, func(t *testing.T, root string) string {
			md := read(t, root, roadmapMarkdown)
			write(t, root, roadmapMarkdown, replaceAfter(t, md, "\n| CAP-0013 | ", "| CAP-0013 | ", "| "))
			return "CAP-0013"
		}},
		{"unknown-row", true, func(t *testing.T, root string) string {
			gaps := read(t, root, gapsRel)
			id := gapCiting(t, gaps)
			i := strings.Index(gaps, `"id": "`+id+`"`)
			loc := regexp.MustCompile(`"roadmap_row": "CAP-[0-9]{4}"`).FindStringIndex(gaps[i:])
			if loc == nil {
				t.Fatalf("%s has no roadmap_row", id)
			}
			gaps = gaps[:i+loc[0]] + `"roadmap_row": "CAP-9999"` + gaps[i+loc[1]:]
			write(t, root, gapsRel, gaps)
			return "CAP-9999"
		}},
		{"no-row", true, func(t *testing.T, root string) string {
			gaps := read(t, root, gapsRel)
			id := gapCiting(t, gaps)
			i := strings.Index(gaps, `"id": "`+id+`"`)
			loc := regexp.MustCompile(`\n\s*"roadmap_row": "CAP-[0-9]{4}",`).FindStringIndex(gaps[i:])
			if loc == nil {
				t.Fatalf("%s has no roadmap_row line", id)
			}
			write(t, root, gapsRel, gaps[:i+loc[0]]+gaps[i+loc[1]:])
			return id
		}},
		{"phase-disagrees", true, func(t *testing.T, root string) string {
			rm := readTestRoadmap(t, root, roadmapJSON)
			var p21 []string
			for _, r := range rm.Rows {
				if slices.Equal(r.Phases, []string{"P21"}) {
					p21 = append(p21, r.ID)
				}
			}
			gaps := read(t, root, gapsRel)
			id := gapCiting(t, gaps, p21...)
			write(t, root, gapsRel, replaceAfter(t, gaps, `"id": "`+id+`"`, `"phase": "P21"`, `"phase": "P38"`))
			return id
		}},
		{"retired-reused", true, func(t *testing.T, root string) string {
			rm := read(t, root, roadmapJSON)
			write(t, root, roadmapJSON, replaceAfter(t, rm, `"retired": [`, `]`, "\"CAP-0013\"]"))
			return "CAP-0013"
		}},
		{"classes-disagree", true, func(t *testing.T, root string) string {
			rm := readTestRoadmap(t, root, roadmapJSON)
			i := slices.IndexFunc(rm.Rows, func(r testRoadmapRow) bool {
				return slices.Equal(r.Types, []string{"cargo"})
			})
			if i < 0 {
				t.Fatal("no roadmap row has the types [cargo]")
			}
			if !strings.HasPrefix(rm.Rows[i].Cells[1], "L/R/F") {
				t.Fatalf("%s: classes %q, want L/R/F", rm.Rows[i].ID, rm.Rows[i].Cells[1])
			}
			data := read(t, root, roadmapJSON)
			write(t, root, roadmapJSON, replaceAfter(t, data, `"id": "`+rm.Rows[i].ID+`"`, `"L/R/F"`, `"L/R/V/F"`))
			return rm.Rows[i].ID
		}},
	}
	// baseline holds the problems of an unchanged copy: the copy lacks the
	// evidence files, so it has problems of its own that no case may count.
	baseline := func(t *testing.T) map[string]bool {
		t.Helper()
		root, dir, output := roadmapRepo(t)
		if _, err := Generate(dir, output, root, nil); err != nil {
			t.Fatal(err)
		}
		known := map[string]bool{}
		for _, p := range Check(dir, output, root, nil) {
			known[p.String()] = true
		}
		return known
	}(t)
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			root, dir, output := roadmapRepo(t)
			if _, err := Generate(dir, output, root, nil); err != nil {
				t.Fatal(err)
			}
			id := c.mutate(t, root)
			if c.regenerate {
				if _, err := Generate(dir, output, root, nil); err != nil {
					t.Fatal(err)
				}
			}
			var found []string
			for _, p := range Check(dir, output, root, nil) {
				if s := p.String(); !baseline[s] && strings.Contains(s, id) {
					found = append(found, s)
				}
			}
			if len(found) == 0 {
				t.Errorf("the check names no new problem with %s", id)
			}
			t.Log(strings.Join(found, "\n"))
		})
	}
}

// TestUnitRoadmapRuleMessages covers each roadmap rule's other faults: the
// files' presence, decoding and form, the ID and row rules, the join's form
// rule, the class rule's sources and the markers.
func TestUnitRoadmapRuleMessages(t *testing.T) {
	has := func(t *testing.T, problems []Problem, want ...string) {
		t.Helper()
		text := strings.Join(problemTexts(problems), "\n")
		for _, w := range want {
			if !strings.Contains(text, w) {
				t.Errorf("no problem contains %q in:\n%s", w, text)
			}
		}
	}
	t.Run("absent", func(t *testing.T) {
		if p := CheckRoadmap(t.TempDir(), t.TempDir(), GapFile{}); p != nil {
			t.Errorf("a repository without a roadmap has problems: %v", p)
		}
		if err := writeRoadmap(t.TempDir(), t.TempDir(), GapFile{}); err != nil {
			t.Error(err)
		}
	})
	t.Run("missing-and-undecodable", func(t *testing.T) {
		root, dir, _ := roadmapRepo(t)
		if err := os.Remove(filepath.Join(dir, SupersessionsFile)); err != nil {
			t.Fatal(err)
		}
		writeFile(t, root, roadmapJSON, `{"schema": 1, "unknown": true}`)
		has(t, CheckRoadmap(dir, root, GapFile{}),
			"supersessions.json: is missing",
			"roadmap.json: does not decode")
		before, _ := os.ReadFile(filepath.Join(root, filepath.FromSlash(roadmapMarkdown)))
		if err := writeRoadmap(dir, root, GapFile{}); err != nil {
			t.Fatal(err)
		}
		after, _ := os.ReadFile(filepath.Join(root, filepath.FromSlash(roadmapMarkdown)))
		if !bytes.Equal(before, after) {
			t.Error("the roadmap was rewritten from a partial read")
		}
	})
	t.Run("ids-and-rows", func(t *testing.T) {
		root, dir, _ := roadmapRepo(t)
		writeFile(t, root, roadmapJSON, `{"schema": 2, "next_id": 3, "retired": ["CAP-7"], "rows": [
  {"id": "CAP-0001", "table": "delivered", "cells": ["a"], "phases": []},
  {"id": "CAP-0001", "table": "elsewhere", "cells": [], "phases": ["P1"]},
  {"id": "CAP-0002", "table": "ownership", "cells": ["a", "b", "c"], "phases": ["P99"], "types": ["npm"]},
  {"id": "CAP-0003", "table": "type-class", "cells": ["a", "L", "c"], "phases": ["P28"]},
  {"id": "CAP-0004", "table": "type-class", "cells": ["a", "L", "c"], "phases": ["P28"], "types": ["nosuchtype"]},
  {"id": "CAP-5", "table": "supersession", "cells": [], "phases": ["P28"]}
]}`)
		writeFile(t, root, supersessionJSON, `{"schema": 1, "next_id": 1, "retired": [], "rows": [{"id": "SUP-01", "cells": ["a"]}]}`)
		gaps := GapFile{Gaps: []Gap{{ID: "GAP-X-0001", Phase: "P28", RoadmapRow: "ROW-1"}}}
		has(t, CheckRoadmap(dir, root, gaps),
			"roadmap.json: is not in canonical form",
			"roadmap.json: schema must be 1",
			"roadmap.json: CAP-7: retired ID must have the form CAP-N",
			"roadmap.json: CAP-0001: ID occurs twice",
			"roadmap.json: CAP-0001: row has 1 cells, want 2",
			"roadmap.json: CAP-0001: phases is empty",
			`roadmap.json: CAP-0001: table "elsewhere" is not one of`,
			`roadmap.json: CAP-0002: phase "P99" is not a phase`,
			"roadmap.json: CAP-0002: a ownership row names no package type",
			"roadmap.json: CAP-0003: a type-class row names its package types",
			`roadmap.json: CAP-0004: type "nosuchtype" is not a row of`,
			"roadmap.json: CAP-5: ID must have the form",
			"roadmap.json: next_id 3 is not above the highest assigned or retired number 7",
			"supersessions.json: SUP-01: row has 1 cells, want 3",
			"supersessions.json: next_id 1 is not above",
			`gaps.json: GAP-X-0001: roadmap_row "ROW-1" must have the form CAP-NNNN`,
		)
	})
	t.Run("sources-and-markers", func(t *testing.T) {
		root, dir, _ := roadmapRepo(t)
		if err := os.Remove(filepath.Join(root, filepath.FromSlash(formatInventory))); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(filepath.Join(root, filepath.FromSlash(planPath))); err != nil {
			t.Fatal(err)
		}
		md := strings.Replace(string(repopath.Read(t, roadmapMarkdown)), "<!-- capability-inventory:end new-type -->", "", 1)
		writeFile(t, root, roadmapMarkdown, strings.ReplaceAll(md, "\r\n", "\n"))
		has(t, CheckRoadmap(dir, root, GapFile{}),
			"roadmap.json: the class rule cannot read docs/implementation/package-format-inventory.json",
			"is not a phase of the Build status table",
			"docs/implementation/capability-roadmap.md: table new-type has no markers",
		)
		if err := writeRoadmap(dir, root, GapFile{}); err != nil {
			t.Fatal(err)
		}
		after, _ := os.ReadFile(filepath.Join(root, filepath.FromSlash(roadmapMarkdown)))
		if _, ok := region(string(after), "new-type"); ok {
			t.Error("a table without its end marker was given one")
		}
		if _, ok := region(string(after), "delivered"); !ok {
			t.Error("the delivered table lost its markers")
		}
	})
	t.Run("plan-without-build-status", func(t *testing.T) {
		root := t.TempDir()
		writeFile(t, root, planPath, "# Plan\n\n## P1: Something\n")
		if planPhases(root) != nil {
			t.Error("a plan without a Build status table gives phases")
		}
	})
	t.Run("row-ids", func(t *testing.T) {
		for line, want := range map[string]string{
			"| CAP-0001 | a |": "CAP-0001", "| SUP-01 | a |": "SUP-01", "| a | b |": "", "": "",
		} {
			if got := rowIDOf(line); got != want {
				t.Errorf("rowIDOf(%q) = %q, want %q", line, got, want)
			}
		}
	})
}
