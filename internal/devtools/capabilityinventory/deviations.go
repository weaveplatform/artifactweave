package capabilityinventory

import (
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// The register checker's declarations, ahead of its rules (MAP-03, #2540).
// The register reader and the reference walk are the second test's own
// check; every other rule below reports nothing yet.

// DeviationsFile is the classification of the deviations register in the
// inventory directory.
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

var deviationRef = regexp.MustCompile(`DV-[0-9]+`)

// registerCells is the number of cells of a register row.
const registerCells = 6

// DeviationFile is deviations.json.
type DeviationFile struct {
	Schema  int                `json:"schema"`
	NextID  int                `json:"next_id"`
	Retired []RetiredDeviation `json:"retired"`
	Skipped [][2]int           `json:"skipped"`
	Rows    []DeviationRow     `json:"rows"`
}

// RetiredDeviation is a number whose row was removed.
type RetiredDeviation struct {
	ID string `json:"id"`
	By string `json:"by"`
}

// DeviationRow classifies one register row.
type DeviationRow struct {
	ID               string       `json:"id"`
	Section          string       `json:"section"`
	LimitsCapability *bool        `json:"limits_capability"`
	Reason           string       `json:"reason"`
	Disposition      string       `json:"disposition,omitempty"`
	Gap              string       `json:"gap,omitempty"`
	Replacement      *Replacement `json:"replacement,omitempty"`
}

// Replacement is the newer interface that covers a limited capability.
type Replacement struct {
	Name      string                `json:"name"`
	Evidence  []ReplacementEvidence `json:"evidence"`
	Migration string                `json:"migration"`
}

// ReplacementEvidence is one source for a replacement.
type ReplacementEvidence struct {
	URL     string `json:"url"`
	Mark    string `json:"mark"`
	Checked string `json:"checked"`
	States  string `json:"states"`
}

// Register is what the register's Markdown states.
type Register struct {
	Live      []RegisterRow
	Retired   []RegisterRow
	Region    string
	HasRegion bool
}

// RegisterRow is one DV row of the register.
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

func decodeDeviations(data []byte) (DeviationFile, error) {
	var f DeviationFile
	return f, decode(data, &f, true)
}

func canonicalDeviations(_ DeviationFile) []byte { return nil }

func registerProblems(_ Register, _ DeviationFile) []Problem { return nil }

func dispositionProblems(_ DeviationFile, _ Inventory) []Problem { return nil }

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

// CheckDeviations applies the register rules.
func CheckDeviations(_, _ string) []Problem { return nil }
