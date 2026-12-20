package capabilityinventory

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// DeviationsFile is the classification of the deviations register in the
// inventory directory. It is not a kind file: it holds one entry per
// register row, capability-limiting or not, and the numbers no row may take.
const DeviationsFile = "deviations.json"

// RegisterPath is the deviations register, relative to the repository root.
const RegisterPath = "docs/implementation/deviations.md"

// The disposition of a capability-limiting deviation.
const (
	DispositionGap         = "gap"
	DispositionReplacement = "replacement"
)

// retiredSection is the register's section of numbers that no longer have a
// row; every other "##" section holding DV rows is one of its tables.
const retiredSection = "Retired numbers"

// The markers of the generated table in the register's opening.
const (
	regionBegin = "<!-- capability-inventory:begin deviation-limits -->"
	regionEnd   = "<!-- capability-inventory:end deviation-limits -->"
)

// registerCells is the number of cells of a register row: ID, Artifactory,
// artifactweave, Why, Client impact and Source (§ "Adding an entry").
const registerCells = 6

// evidenceMarks are the labels research gives a source (docs/research/README.md).
var evidenceMarks = []string{"[S]", "[D]", "[KB]", "[J]", "[I]"}

var (
	deviationID   = regexp.MustCompile(`^DV-[0-9]{3}$`)
	deviationRef  = regexp.MustCompile(`DV-[0-9]+`)
	isoDate       = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}$`)
	errNoRegister = errors.New("the deviations register and its classification must both exist")
)

// DeviationFile is deviations.json. The fields are in the order the
// canonical form writes them.
type DeviationFile struct {
	Schema int `json:"schema"`
	// NextID is the number the next register row takes.
	NextID  int                `json:"next_id"`
	Retired []RetiredDeviation `json:"retired"`
	// Skipped are the [first, last] ranges of numbers below NextID that never
	// had a row; listing them is what refuses their reuse.
	Skipped [][2]int       `json:"skipped"`
	Rows    []DeviationRow `json:"rows"`
}

// RetiredDeviation is a number whose row was removed, and the issue or pull
// request that retired it.
type RetiredDeviation struct {
	ID string `json:"id"`
	By string `json:"by"`
}

// DeviationRow classifies one register row. LimitsCapability is a pointer so
// that a missing value is told apart from false.
type DeviationRow struct {
	ID               string       `json:"id"`
	Section          string       `json:"section"`
	LimitsCapability *bool        `json:"limits_capability"`
	Reason           string       `json:"reason"`
	Disposition      string       `json:"disposition,omitempty"`
	Gap              string       `json:"gap,omitempty"`
	Replacement      *Replacement `json:"replacement,omitempty"`
}

// Replacement is the newer interface that covers a limited capability's use
// case, with the evidence for it and the path a user takes to it.
type Replacement struct {
	Name      string                `json:"name"`
	Evidence  []ReplacementEvidence `json:"evidence"`
	Migration string                `json:"migration"`
}

// ReplacementEvidence is one source for a replacement: where it is, its
// research mark, the date it was read and what it states.
type ReplacementEvidence struct {
	URL     string `json:"url"`
	Mark    string `json:"mark"`
	Checked string `json:"checked"`
	States  string `json:"states"`
}

// Register is what the register's Markdown states: the rows of its tables,
// the retired numbers, and the generated table between the markers.
type Register struct {
	Live    []RegisterRow
	Retired []RegisterRow
	// Region is the text between the markers; HasRegion says both markers
	// are present, in order.
	Region    string
	HasRegion bool
}

// RegisterRow is one DV row of the register: its first cell, its section
// and how many cells it has.
type RegisterRow struct {
	ID      string
	Section string
	Cells   int
}

// readRegister reads the register's Markdown. A DV row before the first "##"
// heading belongs to the generated table and is not a register row.
func readRegister(md []byte) Register {
	text := strings.ReplaceAll(string(md), "\r\n", "\n")
	var reg Register
	if _, rest, ok := strings.Cut(text, regionBegin+"\n"); ok {
		if region, _, ok := strings.Cut(rest, regionEnd); ok {
			reg.Region, reg.HasRegion = region, true
		}
	}
	section := ""
	for line := range strings.Lines(text) {
		line = strings.TrimRight(line, "\n")
		if heading, ok := strings.CutPrefix(line, "## "); ok {
			section = strings.TrimSpace(heading)
			continue
		}
		if section == "" || !strings.HasPrefix(line, "| DV-") {
			continue
		}
		cells := strings.Split(strings.TrimSuffix(strings.TrimPrefix(line, "| "), " |"), " | ")
		row := RegisterRow{ID: strings.TrimSpace(cells[0]), Section: section, Cells: len(cells)}
		if section == retiredSection {
			reg.Retired = append(reg.Retired, row)
		} else {
			reg.Live = append(reg.Live, row)
		}
	}
	return reg
}

// known returns the live and retired IDs the register states.
func (reg Register) known() map[string]bool {
	ids := map[string]bool{}
	for _, r := range slices.Concat(reg.Live, reg.Retired) {
		ids[r.ID] = true
	}
	return ids
}

// decodeDeviations decodes deviations.json strictly.
func decodeDeviations(data []byte) (DeviationFile, error) {
	var f DeviationFile
	if err := decode(data, &f, true); err != nil {
		return DeviationFile{}, fmt.Errorf("%s does not decode: %w", DeviationsFile, err)
	}
	return f, nil
}

// canonicalDeviations returns the canonical bytes of deviations.json: two-space
// indent, rows by ID, retired by ID, skipped ranges ascending, empty lists
// written [], and one trailing newline.
func canonicalDeviations(f DeviationFile) []byte {
	f.Rows = slices.Clone(f.Rows)
	slices.SortStableFunc(f.Rows, func(a, b DeviationRow) int { return strings.Compare(a.ID, b.ID) })
	f.Retired = slices.Clone(f.Retired)
	slices.SortStableFunc(f.Retired, func(a, b RetiredDeviation) int { return strings.Compare(a.ID, b.ID) })
	f.Skipped = slices.Clone(f.Skipped)
	slices.SortStableFunc(f.Skipped, func(a, b [2]int) int { return a[0] - b[0] })
	f.Rows = cmpOrEmpty(f.Rows)
	f.Retired = cmpOrEmpty(f.Retired)
	f.Skipped = cmpOrEmpty(f.Skipped)
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	// The value holds only strings, numbers, booleans and lists of them.
	_ = enc.Encode(f)
	return out.Bytes()
}

// cmpOrEmpty returns s, or an empty list for nil, so the canonical form
// writes [] rather than null.
func cmpOrEmpty[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

// number returns the number of a well-formed DV ID.
func number(id string) int {
	n, _ := strconv.Atoi(strings.TrimPrefix(id, "DV-"))
	return n
}

// registerProblems checks the register's rows and the classification against
// each other: six cells and a well-formed ID on every row, no ID twice, the
// same live and retired sets in both, and every number below next_id exactly
// one of live, retired or skipped.
func registerProblems(reg Register, f DeviationFile) []Problem {
	var problems []Problem
	md := func(id, format string, args ...any) {
		problems = append(problems, Problem{File: RegisterPath, Subject: id, Message: fmt.Sprintf(format, args...)})
	}
	js := func(id, format string, args ...any) {
		problems = append(problems, Problem{File: DeviationsFile, Subject: id, Message: fmt.Sprintf(format, args...)})
	}
	if f.Schema != SchemaVersion {
		js("", "schema must be %d", SchemaVersion)
	}
	seen := map[string]bool{}
	for _, r := range slices.Concat(reg.Live, reg.Retired) {
		if !deviationID.MatchString(r.ID) {
			md(r.ID, "ID must have the form DV-NNN")
		}
		if seen[r.ID] {
			md(r.ID, "ID occurs twice; a number is never reused")
		}
		seen[r.ID] = true
	}
	for _, r := range reg.Live {
		if r.Cells != registerCells {
			md(r.ID, "row has %d cells, want %d: ID, Artifactory, artifactweave, Why, Client impact, Source", r.Cells, registerCells)
		}
	}
	live := map[string]bool{}
	for _, r := range reg.Live {
		live[r.ID] = true
	}
	classified := map[string]bool{}
	for _, r := range f.Rows {
		if classified[r.ID] {
			js(r.ID, "row occurs twice")
		}
		classified[r.ID] = true
		if !live[r.ID] {
			js(r.ID, "row classifies an ID with no row in the register's tables")
		}
	}
	for _, r := range reg.Live {
		if !classified[r.ID] {
			js(r.ID, "register row has no row in %s", DeviationsFile)
		}
	}
	retired := map[string]bool{}
	for _, r := range f.Retired {
		retired[r.ID] = true
		if strings.TrimSpace(r.By) == "" {
			js(r.ID, "retired number names nothing that retired it")
		}
	}
	mdRetired := map[string]bool{}
	for _, r := range reg.Retired {
		mdRetired[r.ID] = true
		if !retired[r.ID] {
			js(r.ID, "retired in the register's %q and not in retired", retiredSection)
		}
	}
	for _, r := range f.Retired {
		if !mdRetired[r.ID] {
			md(r.ID, "retired in %s and not in the section %q", DeviationsFile, retiredSection)
		}
	}
	// Every number below next_id is exactly one of live, retired or skipped,
	// and none is at or above it.
	uses := map[int][]string{}
	for id := range live {
		uses[number(id)] = append(uses[number(id)], "live")
	}
	for id := range retired {
		uses[number(id)] = append(uses[number(id)], "retired")
	}
	for _, s := range f.Skipped {
		if s[0] < 1 || s[0] > s[1] {
			js("", "skipped range [%d, %d] is not a range of numbers from 1", s[0], s[1])
			continue
		}
		for n := s[0]; n <= s[1]; n++ {
			uses[n] = append(uses[n], "skipped")
		}
	}
	for n := 1; n < f.NextID; n++ {
		id := fmt.Sprintf("DV-%03d", n)
		switch u := uses[n]; len(u) {
		case 0:
			js(id, "number below next_id %d is neither live, retired nor skipped", f.NextID)
		case 1:
		default:
			slices.Sort(u)
			js(id, "number is %s at once; a retired or skipped number is never used again", strings.Join(u, " and "))
		}
	}
	for n := range uses {
		if n >= f.NextID {
			js(fmt.Sprintf("DV-%03d", n), "number is not below next_id %d; a new row takes next_id and increments it", f.NextID)
		}
	}
	sortProblems(problems)
	return problems
}

// dispositionProblems checks each classification: limits_capability and a
// reason on every row; on a capability-limiting row, a gap that is open in
// gaps.json and cited by the deviation row of the same ID, or a replacement
// with its name, evidence and migration; nothing of either on another row.
// The deviation kind's rows and the gap dispositions are the same set.
func dispositionProblems(f DeviationFile, inv Inventory) []Problem {
	var problems []Problem
	report := func(file, id, format string, args ...any) {
		problems = append(problems, Problem{File: file, Subject: id, Message: fmt.Sprintf(format, args...)})
	}
	open := map[string]Gap{}
	for _, g := range inv.Gaps.Gaps {
		if g.Status == StatusOpen {
			open[g.ID] = g
		}
	}
	limitsRows := map[string]Row{}
	for _, r := range inv.Files["deviation"].Rows {
		limitsRows[r.Subject] = r
	}
	gapRows := map[string]bool{}
	for _, r := range f.Rows {
		if r.LimitsCapability == nil {
			report(DeviationsFile, r.ID, "limits_capability is absent; it is true or false")
		}
		if strings.TrimSpace(r.Reason) == "" {
			report(DeviationsFile, r.ID, "reason is empty")
		}
		limits := r.LimitsCapability != nil && *r.LimitsCapability
		if !limits {
			if r.Disposition != "" || r.Gap != "" || r.Replacement != nil {
				report(DeviationsFile, r.ID, "a row that limits no capability has no disposition")
			}
			continue
		}
		switch r.Disposition {
		case DispositionGap:
			gapRows[r.ID] = true
			if _, ok := open[r.Gap]; !ok {
				report(DeviationsFile, r.ID, "disposition gap names %q, which is not an open gap in %s", r.Gap, GapsFile)
			}
			if lr, ok := limitsRows[r.ID]; !ok {
				report(DeviationsFile, r.ID, "disposition gap has no row in deviation-limits.json")
			} else if lr.Gap != r.Gap {
				report(DeviationsFile, r.ID, "deviation-limits.json cites %q, the classification %q", lr.Gap, r.Gap)
			}
			if r.Replacement != nil {
				report(DeviationsFile, r.ID, "disposition gap carries a replacement")
			}
		case DispositionReplacement:
			replacementProblems(r, report)
			if r.Gap != "" {
				report(DeviationsFile, r.ID, "disposition replacement cites a gap")
			}
		default:
			report(DeviationsFile, r.ID, "limits a capability and has no disposition: gap or replacement")
		}
	}
	for subject := range limitsRows {
		if !gapRows[subject] {
			report("deviation-limits.json", subject, "row has no capability-limiting classification with disposition gap in %s", DeviationsFile)
		}
	}
	sortProblems(problems)
	return problems
}

func replacementProblems(r DeviationRow, report func(file, id, format string, args ...any)) {
	rep := r.Replacement
	if rep == nil || strings.TrimSpace(rep.Name) == "" || strings.TrimSpace(rep.Migration) == "" || len(rep.Evidence) == 0 {
		report(DeviationsFile, r.ID, "disposition replacement needs replacement.name, replacement.evidence and replacement.migration")
		return
	}
	for i, e := range rep.Evidence {
		if strings.TrimSpace(e.URL) == "" || !slices.Contains(evidenceMarks, e.Mark) ||
			!isoDate.MatchString(e.Checked) || strings.TrimSpace(e.States) == "" {
			report(DeviationsFile, r.ID,
				"replacement evidence %d needs a url, a mark of %s, a checked date YYYY-MM-DD and what it states",
				i, strings.Join(evidenceMarks, " "))
		}
	}
}

// referenceRoots are the directories whose files the reference walk reads;
// the Markdown files of the repository root are read too.
var referenceRoots = []string{"api", "cmd", "deploy", "docs", "internal", "pkg", "test", "tools"}

// referenceSkips are the directories the walk passes over: version control,
// the specification cache, dependencies, and this package, whose tests build
// IDs that must not resolve.
var referenceSkips = []string{".git", ".specoracle", "node_modules"}

const selfDir = "internal/devtools/capabilityinventory"

// referenceProblems walks the working tree at root and returns a problem,
// naming the file and the ID, for each DV ID cited that known does not hold.
// It reads files as bytes, passes over binary files, and names files with
// forward slashes, so every OS gives the same answer.
func referenceProblems(root string, known map[string]bool) []Problem {
	var problems []Problem
	check := func(rel string) {
		data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		// A NUL byte in the first block is how git, too, tells a binary file.
		if err != nil || bytes.IndexByte(data[:min(len(data), 8000)], 0) >= 0 {
			return
		}
		seen := map[string]bool{}
		for _, ref := range deviationRef.FindAll(data, -1) {
			id := string(ref)
			if !known[id] && !seen[id] {
				seen[id] = true
				problems = append(problems, Problem{File: rel, Subject: id, Message: "cites a DV number that is neither live nor retired in " + RegisterPath})
			}
		}
	}
	entries, _ := os.ReadDir(root)
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".md") {
			check(e.Name())
		}
	}
	for _, top := range referenceRoots {
		_ = filepath.WalkDir(filepath.Join(root, top), func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				// A root the checkout lacks has nothing to cite.
				return nil //nolint:nilerr // see above
			}
			rel, _ := filepath.Rel(root, p)
			rel = filepath.ToSlash(rel)
			if d.IsDir() {
				if slices.Contains(referenceSkips, d.Name()) || rel == selfDir {
					return filepath.SkipDir
				}
				return nil
			}
			if d.Type().IsRegular() {
				check(rel)
			}
			return nil
		})
	}
	sortProblems(problems)
	return problems
}

// renderDeviationLimits returns the generated table of the register's
// opening: one row per capability-limiting classification, ascending, with
// its gap and the gap's phase, or its replacement.
func renderDeviationLimits(f DeviationFile, gaps GapFile) string {
	phase := map[string]string{}
	for _, g := range gaps.Gaps {
		phase[g.ID] = g.Phase
	}
	rows := slices.Clone(f.Rows)
	slices.SortStableFunc(rows, func(a, b DeviationRow) int { return strings.Compare(a.ID, b.ID) })
	var b strings.Builder
	b.WriteString("| ID | Disposition | Gap or replacement | Phase |\n|---|---|---|---|\n")
	for _, r := range rows {
		if r.LimitsCapability == nil || !*r.LimitsCapability {
			continue
		}
		switch {
		case r.Disposition == DispositionReplacement && r.Replacement != nil:
			fmt.Fprintf(&b, "| %s | replacement | %s | none |\n", r.ID, cell(r.Replacement.Name))
		default:
			fmt.Fprintf(&b, "| %s | %s | %s | %s |\n", r.ID, cell(r.Disposition), r.Gap, phase[r.Gap])
		}
	}
	return b.String()
}

// registerInputs reads the register and the classification. present is false
// when neither exists, as in a repository that keeps no register.
func registerInputs(dir, root string) (md []byte, f DeviationFile, present bool, err error) {
	md, mdErr := os.ReadFile(filepath.Join(root, filepath.FromSlash(RegisterPath)))
	data, jsErr := os.ReadFile(filepath.Join(dir, DeviationsFile))
	if mdErr != nil && jsErr != nil {
		return nil, DeviationFile{}, false, nil
	}
	if mdErr != nil || jsErr != nil {
		return nil, DeviationFile{}, true, errNoRegister
	}
	f, err = decodeDeviations(data)
	return md, f, true, err
}

// CheckDeviations applies every register rule to the register at root and
// the classification and deviation rows in dir: the register's agreement
// with deviations.json, the references across the working tree, the
// dispositions, the canonical form of deviations.json and the drift of the
// generated table. A repository with neither file has nothing to check.
func CheckDeviations(dir, root string) []Problem {
	md, f, present, err := registerInputs(dir, root)
	if !present {
		return nil
	}
	if err != nil {
		return []Problem{{File: DeviationsFile, Message: err.Error()}}
	}
	inv, _ := Load(dir)
	reg := readRegister(md)
	problems := slices.Concat(
		registerProblems(reg, f),
		dispositionProblems(f, inv),
		referenceProblems(root, reg.known()),
	)
	if data, _ := os.ReadFile(filepath.Join(dir, DeviationsFile)); !bytes.Equal(data, canonicalDeviations(f)) {
		problems = append(problems, Problem{File: DeviationsFile, Message: notCanonical})
	}
	if !reg.HasRegion || reg.Region != renderDeviationLimits(f, inv.Gaps) {
		problems = append(problems, Problem{File: RegisterPath, Message: "the generated table of deviation limits " + stale})
	}
	sortProblems(problems)
	return problems
}

// writeDeviations rewrites deviations.json in canonical form and the
// register's generated table, when the repository keeps a register.
func writeDeviations(dir, root string, gaps GapFile) error {
	md, f, present, err := registerInputs(dir, root)
	if !present || err != nil {
		// Check reports a missing or undecodable file; nothing is written
		// from it.
		return nil
	}
	if err := os.WriteFile(filepath.Join(dir, DeviationsFile), canonicalDeviations(f), 0o600); err != nil {
		return fmt.Errorf("write %s: %w", DeviationsFile, err)
	}
	reg := readRegister(md)
	if !reg.HasRegion {
		return nil
	}
	text := strings.ReplaceAll(string(md), "\r\n", "\n")
	before, rest, _ := strings.Cut(text, regionBegin+"\n")
	_, after, _ := strings.Cut(rest, regionEnd)
	out := before + regionBegin + "\n" + renderDeviationLimits(f, gaps) + regionEnd + after
	if err := os.WriteFile(filepath.Join(root, filepath.FromSlash(RegisterPath)), []byte(out), 0o600); err != nil {
		return fmt.Errorf("write %s: %w", RegisterPath, err)
	}
	return nil
}
