package capabilityinventory

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// The roadmap's row files in the inventory directory. They are not kind
// files: a roadmap row is a planning line of capability-roadmap.md, which
// the gaps cite, not an item a gap is about.
const (
	RoadmapFile       = "roadmap.json"
	SupersessionsFile = "supersessions.json"
)

// RoadmapPath is the capability roadmap, relative to the repository root.
const RoadmapPath = "docs/implementation/capability-roadmap.md"

// formatInventoryPath is the package format inventory the class rule reads.
const formatInventoryPath = "docs/implementation/package-format-inventory.json"

// The tables of capability-roadmap.md that the inventory renders. The first
// four hold CAP rows, the last the SUP rows of the supersession register.
const (
	TableDelivered    = "delivered"
	TableOwnership    = "ownership"
	TableTypeClass    = "type-class"
	TableNewType      = "new-type"
	TableSupersession = "supersession"
)

var (
	capID = regexp.MustCompile(`^CAP-[0-9]{4}$`)
	supID = regexp.MustCompile(`^SUP-[0-9]{2}$`)
	// buildStatusRow is a row of the plan's Build status table: its first
	// cell starts with the phase name.
	buildStatusRow = regexp.MustCompile(`(?m)^\| (P[0-9]+[a-z]?) `)
)

// RoadmapRows is roadmap.json: the rows of the four capability tables. The
// fields are in the order the canonical form writes them.
type RoadmapRows struct {
	Schema int `json:"schema"`
	// NextID is the number the next row takes; Retired the IDs withdrawn,
	// which no row may take again.
	NextID  int          `json:"next_id"`
	Retired []string     `json:"retired"`
	Rows    []RoadmapRow `json:"rows"`
}

// RoadmapRow is one row of a capability table: its cells as the roadmap
// shows them, every phase its owner cell names, and for a type row the
// package types as the format inventory spells them.
type RoadmapRow struct {
	ID     string   `json:"id"`
	Table  string   `json:"table"`
	Cells  []string `json:"cells"`
	Phases []string `json:"phases"`
	Types  []string `json:"types,omitempty"`
}

// SupersessionRows is supersessions.json: the rows of the supersession
// register.
type SupersessionRows struct {
	Schema  int               `json:"schema"`
	NextID  int               `json:"next_id"`
	Retired []string          `json:"retired"`
	Rows    []SupersessionRow `json:"rows"`
}

// SupersessionRow is one row of the supersession register.
type SupersessionRow struct {
	ID    string   `json:"id"`
	Cells []string `json:"cells"`
}

// roadmapLayout is one generated table: its marker name, the header cells
// after ID, and whether it ends with the Gaps count.
type roadmapLayout struct {
	name   string
	header []string
	gaps   bool
}

// roadmapLayouts are the generated tables in the roadmap's order. The header
// cells are the roadmap's own; a row has one cell per header cell.
var roadmapLayouts = []roadmapLayout{
	{TableDelivered, []string{"Capability", "Owner and completion boundary"}, true},
	{TableOwnership, []string{"Capability / gap", "Current boundary", "Owning phase"}, true},
	{TableTypeClass, []string{"Public type(s)", "Accepted classes", "Native behavior owner"}, true},
	{TableNewType, []string{"New type", "Documented class target", "Native status and handoff"}, true},
	{TableSupersession, []string{"Older interface", "Replacement and evidence", "Planned treatment"}, false},
}

func layoutOf(table string) (roadmapLayout, bool) {
	i := slices.IndexFunc(roadmapLayouts, func(l roadmapLayout) bool { return l.name == table })
	if i < 0 {
		return roadmapLayout{}, false
	}
	return roadmapLayouts[i], true
}

func beginMarker(table string) string { return "<!-- capability-inventory:begin " + table + " -->" }
func endMarker(table string) string   { return "<!-- capability-inventory:end " + table + " -->" }

// roadmapInputs are the three files the roadmap rules read.
type roadmapInputs struct {
	md   string
	rows RoadmapRows
	sups SupersessionRows
	// raw holds the bytes of the two JSON files, for the canonical form.
	raw map[string][]byte
}

// readRoadmapInputs reads the roadmap and its two row files. present is
// false when none of the three exists, as in a repository that keeps no
// roadmap; otherwise every one that is missing or does not decode strictly
// is a problem.
func readRoadmapInputs(dir, root string) (in roadmapInputs, present bool, problems []Problem) {
	md, mdErr := os.ReadFile(filepath.Join(root, filepath.FromSlash(RoadmapPath)))
	in.raw = map[string][]byte{}
	var missing []string
	if mdErr != nil {
		missing = append(missing, RoadmapPath)
	}
	in.md = strings.ReplaceAll(string(md), "\r\n", "\n")
	for name, v := range map[string]any{RoadmapFile: &in.rows, SupersessionsFile: &in.sups} {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			missing = append(missing, name)
			continue
		}
		in.raw[name] = data
		if err := decode(data, v, true); err != nil {
			problems = append(problems, Problem{File: name, Message: "does not decode: " + err.Error()})
		}
	}
	if len(missing) == 3 {
		return in, false, nil
	}
	for _, name := range missing {
		problems = append(problems, Problem{
			File:    name,
			Message: fmt.Sprintf("is missing; %s, %s and %s are kept together", RoadmapPath, RoadmapFile, SupersessionsFile),
		})
	}
	return in, true, problems
}

// canonicalRoadmap returns the canonical bytes of a roadmap row file:
// two-space indent, the rows in file order, which is the render order and
// never sorted, retired sorted, empty lists written [], and one trailing
// newline.
func canonicalRoadmap(v any) []byte {
	switch f := v.(type) {
	case RoadmapRows:
		f.Rows = slices.Clone(f.Rows)
		f.Retired = cmpOrEmpty(slices.Sorted(slices.Values(f.Retired)))
		f.Rows = cmpOrEmpty(f.Rows)
		for i := range f.Rows {
			f.Rows[i].Cells = cmpOrEmpty(f.Rows[i].Cells)
			f.Rows[i].Phases = cmpOrEmpty(f.Rows[i].Phases)
		}
		v = f
	case SupersessionRows:
		f.Retired = cmpOrEmpty(slices.Sorted(slices.Values(f.Retired)))
		f.Rows = cmpOrEmpty(f.Rows)
		v = f
	}
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	// Cells hold links and code spans with & and <; escaping them would make
	// the file unreadable in review.
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	// The value holds only strings, numbers and lists of them.
	_ = enc.Encode(v)
	return out.Bytes()
}

// renderRoadmapTable returns the named table, header, separator and rows,
// as the text between its markers. gaps counts the gaps citing each row.
func renderRoadmapTable(l roadmapLayout, in roadmapInputs, gaps map[string]int) string {
	var b strings.Builder
	header := slices.Concat([]string{"ID"}, l.header)
	if l.gaps {
		header = append(header, "Gaps")
	}
	b.WriteString("| " + strings.Join(header, " | ") + " |\n")
	b.WriteString(strings.Repeat("|---", len(header)) + "|\n")
	write := func(id string, cells []string, count string) {
		parts := []string{id}
		for _, c := range cells {
			parts = append(parts, cell(c))
		}
		if l.gaps {
			parts = append(parts, count)
		}
		b.WriteString("| " + strings.Join(parts, " | ") + " |\n")
	}
	if l.name == TableSupersession {
		for _, r := range in.sups.Rows {
			write(r.ID, r.Cells, "")
		}
		return b.String()
	}
	for _, r := range in.rows.Rows {
		if r.Table == l.name {
			write(r.ID, r.Cells, strconv.Itoa(gaps[r.ID]))
		}
	}
	return b.String()
}

// gapCounts returns, by roadmap row, the number of gaps that cite it.
func gapCounts(gaps GapFile) map[string]int {
	n := map[string]int{}
	for _, g := range gaps.Gaps {
		if g.RoadmapRow != "" {
			n[g.RoadmapRow]++
		}
	}
	return n
}

// regionOf returns the text between the markers of table in md, and whether
// both markers are there in order.
func regionOf(md, table string) (string, bool) {
	_, rest, ok := strings.Cut(md, beginMarker(table)+"\n")
	if !ok {
		return "", false
	}
	text, _, ok := strings.Cut(rest, endMarker(table))
	return text, ok
}

// rowIDOf returns the ID in the first cell of a table line, or "".
func rowIDOf(line string) string {
	first, _, _ := strings.Cut(strings.TrimPrefix(line, "| "), " |")
	if capID.MatchString(first) || supID.MatchString(first) {
		return first
	}
	return ""
}

// driftProblems compares each table between its markers with its rendering
// and names the table and the first row that differs.
func driftProblems(in roadmapInputs, gaps map[string]int) []Problem {
	var problems []Problem
	for _, l := range roadmapLayouts {
		want := renderRoadmapTable(l, in, gaps)
		got, ok := regionOf(in.md, l.name)
		if !ok {
			problems = append(problems, Problem{
				File:    RoadmapPath,
				Message: fmt.Sprintf("table %s has no markers %s and %s", l.name, beginMarker(l.name), endMarker(l.name)),
			})
			continue
		}
		if got == want {
			continue
		}
		wantLines, gotLines := strings.Split(want, "\n"), strings.Split(got, "\n")
		for i := range max(len(wantLines), len(gotLines)) {
			w, g := lineAt(wantLines, i), lineAt(gotLines, i)
			if w == g {
				continue
			}
			id := cmpOr(rowIDOf(w), rowIDOf(g))
			problems = append(problems, Problem{
				File:    RoadmapPath,
				Subject: id,
				Message: fmt.Sprintf("table %s differs from its rendering at line %d; run make capability-inventory", l.name, i+1),
			})
			break
		}
	}
	return problems
}

func lineAt(lines []string, i int) string {
	if i < len(lines) {
		return lines[i]
	}
	return ""
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// planPhases returns the phases of the plan's Build status table, or nil
// when the plan or the table cannot be read, so that no phase resolves.
func planPhases(root string) map[string]bool {
	plan, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(planPath)))
	if err != nil {
		return nil
	}
	text := strings.ReplaceAll(string(plan), "\r\n", "\n")
	_, section, ok := strings.Cut(text, "\n## Build status\n")
	if !ok {
		return nil
	}
	section, _, _ = strings.Cut(section, "\n## ")
	phases := map[string]bool{}
	for _, m := range buildStatusRow.FindAllStringSubmatch(section, -1) {
		phases[m[1]] = true
	}
	return phases
}

// idProblems applies the ID rules to one row file: the form, no ID twice,
// none retired, and next_id above every assigned and retired number.
func idProblems(file, prefix string, form *regexp.Regexp, schema, nextID int, retired, ids []string) []Problem {
	var problems []Problem
	report := func(id, format string, args ...any) {
		problems = append(problems, Problem{File: file, Subject: id, Message: fmt.Sprintf(format, args...)})
	}
	if schema != SchemaVersion {
		report("", "schema must be %d", SchemaVersion)
	}
	highest := 0
	number := func(id string) {
		n, _ := strconv.Atoi(strings.TrimPrefix(id, prefix))
		highest = max(highest, n)
	}
	for _, id := range retired {
		if !form.MatchString(id) {
			report(id, "retired ID must have the form %sN", prefix)
		}
		number(id)
	}
	seen := map[string]bool{}
	for _, id := range ids {
		if !form.MatchString(id) {
			report(id, "ID must have the form %s", form)
		}
		if seen[id] {
			report(id, "ID occurs twice; an ID is assigned once")
		}
		seen[id] = true
		if slices.Contains(retired, id) {
			report(id, "ID is retired; an ID is never reused")
		}
		number(id)
	}
	if nextID <= highest {
		report("", "next_id %d is not above the highest assigned or retired number %d", nextID, highest)
	}
	return problems
}

// rowProblems checks each CAP row's table, cells, phases and types, and
// each SUP row's cells.
func rowProblems(in roadmapInputs, phases map[string]bool) []Problem {
	var problems []Problem
	report := func(file, id, format string, args ...any) {
		problems = append(problems, Problem{File: file, Subject: id, Message: fmt.Sprintf(format, args...)})
	}
	for _, r := range in.rows.Rows {
		l, ok := layoutOf(r.Table)
		if !ok || r.Table == TableSupersession {
			report(RoadmapFile, r.ID, "table %q is not one of %s, %s, %s or %s", r.Table, TableDelivered, TableOwnership, TableTypeClass, TableNewType)
			continue
		}
		if len(r.Cells) != len(l.header) {
			report(RoadmapFile, r.ID, "row has %d cells, want %d: %s", len(r.Cells), len(l.header), strings.Join(l.header, ", "))
		}
		if len(r.Phases) == 0 {
			report(RoadmapFile, r.ID, "phases is empty; a row names every phase its owner cell names")
		}
		for _, p := range r.Phases {
			if !phases[p] {
				report(RoadmapFile, r.ID, "phase %q is not a phase of the Build status table of %s", p, planPath)
			}
		}
		typeRow := r.Table == TableTypeClass || r.Table == TableNewType
		switch {
		case typeRow && len(r.Types) == 0:
			report(RoadmapFile, r.ID, "a %s row names its package types", r.Table)
		case !typeRow && len(r.Types) != 0:
			report(RoadmapFile, r.ID, "a %s row names no package type", r.Table)
		}
	}
	l, _ := layoutOf(TableSupersession)
	for _, r := range in.sups.Rows {
		if len(r.Cells) != len(l.header) {
			report(SupersessionsFile, r.ID, "row has %d cells, want %d: %s", len(r.Cells), len(l.header), strings.Join(l.header, ", "))
		}
	}
	return problems
}

// joinProblems checks that every gap cites an existing CAP row whose phases
// hold the gap's owning phase.
func joinProblems(rows RoadmapRows, gaps GapFile) []Problem {
	byID := map[string]RoadmapRow{}
	for _, r := range rows.Rows {
		byID[r.ID] = r
	}
	var problems []Problem
	report := func(id, format string, args ...any) {
		problems = append(problems, Problem{File: GapsFile, Subject: id, Message: fmt.Sprintf(format, args...)})
	}
	for _, g := range gaps.Gaps {
		switch r, ok := byID[g.RoadmapRow]; {
		case g.RoadmapRow == "":
			report(g.ID, "roadmap_row is absent; every gap names the %s row it belongs to", RoadmapFile)
		case !capID.MatchString(g.RoadmapRow):
			report(g.ID, "roadmap_row %q must have the form CAP-NNNN", g.RoadmapRow)
		case !ok:
			report(g.ID, "roadmap_row %s is not a row of %s", g.RoadmapRow, RoadmapFile)
		case !slices.Contains(r.Phases, g.Phase):
			report(g.ID, "phase %s is not one of the phases %v of its roadmap row %s", g.Phase, r.Phases, g.RoadmapRow)
		}
	}
	return problems
}

// classProblems checks that the classes of each type row, its second cell
// up to the first ";", are those the format inventory gives each of its
// types. "L/R/V/F" in the roadmap is "LRVF" there.
func classProblems(rows RoadmapRows, root string) []Problem {
	var problems []Problem
	report := func(id, format string, args ...any) {
		problems = append(problems, Problem{File: RoadmapFile, Subject: id, Message: fmt.Sprintf(format, args...)})
	}
	var inventory struct {
		Rows []struct {
			Type    string `json:"type"`
			Classes string `json:"classes"`
		} `json:"rows"`
	}
	data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(formatInventoryPath)))
	if err == nil {
		// The format inventory's own tool decodes it strictly.
		err = json.Unmarshal(data, &inventory)
	}
	if err != nil {
		return []Problem{{File: RoadmapFile, Message: "the class rule cannot read " + formatInventoryPath + ": " + reason(err)}}
	}
	classes := map[string]string{}
	for _, r := range inventory.Rows {
		classes[r.Type] = r.Classes
	}
	for _, r := range rows.Rows {
		if (r.Table != TableTypeClass && r.Table != TableNewType) || len(r.Cells) < 2 {
			continue
		}
		accepted, _, _ := strings.Cut(r.Cells[1], ";")
		accepted = strings.ReplaceAll(strings.TrimSpace(accepted), "/", "")
		for _, t := range r.Types {
			want, ok := classes[t]
			switch {
			case !ok:
				report(r.ID, "type %q is not a row of %s", t, formatInventoryPath)
			case want != accepted:
				report(r.ID, "classes %s of type %s differ from %s in %s", accepted, t, want, formatInventoryPath)
			}
		}
	}
	return problems
}

// CheckRoadmap applies every roadmap rule to the roadmap at root and the
// row files in dir: their strict decoding and canonical form, the ID rules,
// each row's table, cells, phases and types, the join of every gap of gaps
// to its row, the class rule, and the drift of the five generated tables. A
// repository with none of the three files has nothing to check.
func CheckRoadmap(dir, root string, gaps GapFile) []Problem {
	in, present, problems := readRoadmapInputs(dir, root)
	if !present {
		return nil
	}
	for name, v := range map[string]any{RoadmapFile: in.rows, SupersessionsFile: in.sups} {
		if data, ok := in.raw[name]; ok && !bytes.Equal(data, canonicalRoadmap(v)) {
			problems = append(problems, Problem{File: name, Message: notCanonical})
		}
	}
	capIDs := make([]string, len(in.rows.Rows))
	for i, r := range in.rows.Rows {
		capIDs[i] = r.ID
	}
	supIDs := make([]string, len(in.sups.Rows))
	for i, r := range in.sups.Rows {
		supIDs[i] = r.ID
	}
	problems = slices.Concat(
		problems,
		idProblems(RoadmapFile, "CAP-", capID, in.rows.Schema, in.rows.NextID, in.rows.Retired, capIDs),
		idProblems(SupersessionsFile, "SUP-", supID, in.sups.Schema, in.sups.NextID, in.sups.Retired, supIDs),
		rowProblems(in, planPhases(root)),
		joinProblems(in.rows, gaps),
		classProblems(in.rows, root),
		driftProblems(in, gapCounts(gaps)),
	)
	sortProblems(problems)
	return problems
}

// writeRoadmap rewrites the two row files in canonical form and the five
// generated tables of the roadmap. It writes nothing when a file is missing
// or does not decode: CheckRoadmap reports it, and a rewrite from a partial
// read would drop rows. A table without its markers is left for
// CheckRoadmap to report.
func writeRoadmap(dir, root string, gaps GapFile) error {
	in, present, problems := readRoadmapInputs(dir, root)
	if !present || len(problems) != 0 {
		return nil
	}
	for name, v := range map[string]any{RoadmapFile: in.rows, SupersessionsFile: in.sups} {
		if err := os.WriteFile(filepath.Join(dir, name), canonicalRoadmap(v), 0o600); err != nil {
			return fmt.Errorf("write %s: %w", name, err)
		}
	}
	md := in.md
	counts := gapCounts(gaps)
	for _, l := range roadmapLayouts {
		before, rest, ok := strings.Cut(md, beginMarker(l.name)+"\n")
		if !ok {
			continue
		}
		_, after, ok := strings.Cut(rest, endMarker(l.name))
		if !ok {
			continue
		}
		md = before + beginMarker(l.name) + "\n" + renderRoadmapTable(l, in, counts) + endMarker(l.name) + after
	}
	if err := os.WriteFile(filepath.Join(root, filepath.FromSlash(RoadmapPath)), []byte(md), 0o600); err != nil {
		return fmt.Errorf("write %s: %w", RoadmapPath, err)
	}
	return nil
}
