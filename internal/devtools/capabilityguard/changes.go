package capabilityguard

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/weaveplatform/artifactweave/internal/devtools/capabilityinventory"
)

// ChangesFile is the name of the change log in the inventory directory.
const ChangesFile = "changes.json"

// The kinds of change that need a record.
const (
	ChangeMoved      = "moved"
	ChangeReaccepted = "reaccepted"
	ChangeReopened   = "reopened"
	ChangeRemoved    = "removed"
	ChangeRenamed    = "renamed"
	ChangeRehomed    = "rehomed"
	ChangeRegressed  = "regressed"
)

// Change is one record of the change log: why a change that could make a
// capability disappear was made, and where the evidence is. The fields are in
// the order the canonical form writes them.
type Change struct {
	// Subject is a gap ID, or the "<kind> <subject>" of a row.
	Subject string `json:"subject"`
	// Change is one of the seven kinds.
	Change string `json:"change"`
	// From and To are the values the kind's row of changeForms names; a
	// field the kind omits is absent.
	From string `json:"from,omitempty"`
	To   string `json:"to,omitempty"`
	// Reason says why, in the project's own words.
	Reason string `json:"reason"`
	// Evidence is a repository path, optionally followed by #fragment.
	Evidence string `json:"evidence"`
}

// changeForm says what a record of one kind carries.
type changeForm struct {
	// gap says the subject is a gap ID; otherwise it is a row.
	gap      bool
	from, to bool
}

// changeForms is the record table of the schema reference's section
// "Changing a row or a gap: when a change record is required".
var changeForms = map[string]changeForm{
	ChangeMoved:      {gap: true, from: true, to: true},
	ChangeReaccepted: {gap: true, from: true, to: true},
	ChangeReopened:   {gap: true},
	ChangeRemoved:    {},
	ChangeRenamed:    {to: true},
	ChangeRehomed:    {from: true, to: true},
	ChangeRegressed:  {from: true, to: true},
}

var gapIDForm = regexp.MustCompile(`^GAP-[A-Z]{2,8}-[0-9]{4}$`)

// changeLog is the form of changes.json. Records stay raw until each is
// decoded on its own, so that a fault names its record.
type changeLog struct {
	Schema  int               `json:"schema"`
	Changes []json.RawMessage `json:"changes"`
}

// ReadChanges reads the change log at path and checks its form only: it
// looks at neither inventory and not at the file system beyond the file. It
// returns the records it could decode with every problem; a record is named
// by its position, counted from 1.
func ReadChanges(path string) ([]Change, []capabilityinventory.Problem) {
	data, err := os.ReadFile(path)
	if err != nil {
		reason := err.Error()
		var pathErr *fs.PathError
		if errors.As(err, &pathErr) {
			// Without the operating system's path, the problem is the same
			// on every machine.
			reason = pathErr.Err.Error()
		}
		return nil, []capabilityinventory.Problem{{File: ChangesFile, Message: "cannot be read: " + reason}}
	}
	return ParseChanges(data)
}

// ParseChanges is ReadChanges for content already read, such as the log at
// the merge base.
func ParseChanges(data []byte) ([]Change, []capabilityinventory.Problem) {
	var problems []capabilityinventory.Problem
	report := func(format string, args ...any) {
		problems = append(problems, capabilityinventory.Problem{File: ChangesFile, Message: fmt.Sprintf(format, args...)})
	}
	var log changeLog
	if err := decodeStrict(data, &log); err != nil {
		report("does not decode: %s", err)
		return nil, problems
	}
	if log.Schema != capabilityinventory.SchemaVersion {
		report("schema must be %d", capabilityinventory.SchemaVersion)
	}
	changes := make([]Change, 0, len(log.Changes))
	for i, raw := range log.Changes {
		var c Change
		if err := decodeStrict(raw, &c); err != nil {
			report("record %d: does not decode: %s", i+1, err)
			// The record keeps its place, so the later ones keep their
			// numbers and the append-only rule still sees it.
			changes = append(changes, Change{})
			continue
		}
		changes = append(changes, c)
		for _, fault := range changeFaults(c) {
			report("record %d: %s", i+1, fault)
		}
	}
	if len(problems) == 0 && !bytes.Equal(data, canonicalChanges(changes)) {
		report("is not in canonical form: two-space indent, the keys subject, change, from, to, reason, evidence, one trailing newline")
	}
	return changes, problems
}

// decodeStrict reads one JSON value and rejects unknown keys and anything
// after the value.
func decodeStrict(data []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err //nolint:wrapcheck // the decoder's text is the whole of a problem's reason
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errTrailingData
	}
	return nil
}

// canonicalChanges returns the canonical bytes of a change log. Records stay
// in file order: the log is append-only, so sorting would rewrite history.
func canonicalChanges(changes []Change) []byte {
	if changes == nil {
		changes = []Change{}
	}
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	// Strings and an int cannot fail to encode.
	_ = enc.Encode(struct {
		Schema  int      `json:"schema"`
		Changes []Change `json:"changes"`
	}{capabilityinventory.SchemaVersion, changes})
	return out.Bytes()
}

// changeFaults returns what is wrong with the form of one record.
func changeFaults(c Change) []string {
	var faults []string
	form, known := changeForms[c.Change]
	if !known {
		faults = append(faults, fmt.Sprintf("unknown change %q", c.Change))
	}
	kind, subject, _ := strings.Cut(c.Subject, " ")
	isGap := gapIDForm.MatchString(c.Subject)
	isRow := subject != "" && registeredKind(kind)
	switch {
	case !isGap && !isRow:
		faults = append(faults, fmt.Sprintf("subject %q is neither a gap ID nor \"<kind> <subject>\" of a registered kind", c.Subject))
	case known && form.gap && !isGap:
		faults = append(faults, fmt.Sprintf("a %q record's subject is a gap ID, not %q", c.Change, c.Subject))
	case known && !form.gap && !isRow:
		faults = append(faults, fmt.Sprintf("a %q record's subject is a row's \"<kind> <subject>\", not %q", c.Change, c.Subject))
	}
	if known {
		for _, field := range []struct {
			name     string
			value    string
			required bool
		}{{"from", c.From, form.from}, {"to", c.To, form.to}} {
			switch {
			case field.required && field.value == "":
				faults = append(faults, fmt.Sprintf("a %q record requires %s", c.Change, field.name))
			case !field.required && field.value != "":
				faults = append(faults, fmt.Sprintf("a %q record carries no %s", c.Change, field.name))
			}
		}
	}
	if strings.TrimSpace(c.Reason) == "" {
		faults = append(faults, "reason is empty")
	}
	if file, _, _ := strings.Cut(c.Evidence, "#"); strings.TrimSpace(c.Evidence) == "" {
		faults = append(faults, "evidence is empty")
	} else if file == "." || !fs.ValidPath(file) {
		faults = append(faults, fmt.Sprintf("evidence %q is not a repository path", c.Evidence))
	}
	return faults
}

func registeredKind(name string) bool {
	return slices.ContainsFunc(capabilityinventory.Kinds, func(k capabilityinventory.Kind) bool { return k.Name == name })
}

// CheckChanges is the change guard as the command calls it: the form of the
// log at path always, and the comparison with the base only when compare is
// true (BaseMode). base and baseLog are the inventory and the log at the
// merge base, head the inventory at the head, and root the repository root a
// new record's evidence is resolved against.
func CheckChanges(
	compare bool,
	root, path string,
	base, head capabilityinventory.Inventory,
	baseLog []Change,
) []capabilityinventory.Problem {
	headLog, problems := ReadChanges(path)
	if compare {
		problems = append(problems, ChangeProblems(root, base, head, baseLog, headLog)...)
	}
	return sorted(problems)
}

// detected is one change between base and head that needs a record.
type detected struct {
	file string
	// subject, change, from and to are what a record must equal.
	subject, change, from, to string
	// message is the problem when no record explains the change.
	message string
}

// ChangeProblems compares the inventory at the head with the one at the
// merge base: the log is append-only; a gap is never deleted, whatever
// records exist; each of the six changes that could make a capability
// disappear needs a record; and each record that is new against the base
// explains a change of this comparison and names evidence that exists under
// root. A record already at the base is not checked again: the change it
// explained is no longer between base and head.
func ChangeProblems(
	root string,
	base, head capabilityinventory.Inventory,
	baseLog, headLog []Change,
) []capabilityinventory.Problem {
	var problems []capabilityinventory.Problem
	report := func(file, message string) {
		problems = append(problems, capabilityinventory.Problem{File: file, Message: message})
	}
	for i, record := range baseLog {
		kept := false
		if i < len(headLog) {
			kept = headLog[i] == record
		}
		if !kept {
			report(ChangesFile, "record "+strconv.Itoa(i+1)+" was removed or edited")
		}
	}
	// The records new against the base, by their number in the head's log.
	fresh := map[int]Change{}
	for i := len(baseLog); i < len(headLog); i++ {
		fresh[i+1] = headLog[i]
	}

	changes := gapChanges(base, head, report)
	changes = append(changes, rowChanges(base, head)...)
	explains := map[int]bool{}
	for _, d := range changes {
		explained := false
		for n, record := range fresh {
			if d.explainedBy(record, base, head) {
				explained, explains[n] = true, true
			}
		}
		if !explained {
			report(d.file, d.message)
		}
	}
	for n, record := range fresh {
		if !explains[n] {
			report(ChangesFile, "record "+strconv.Itoa(n)+" explains no change in this pull request")
		}
		file, _, _ := strings.Cut(record.Evidence, "#")
		if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(file))); file == "" || err != nil {
			report(ChangesFile, "record "+strconv.Itoa(n)+": evidence path "+file+" does not exist")
		}
	}
	return sorted(problems)
}

// explainedBy reports whether the record explains the change: its subject,
// change, from and to equal the change's. A removed row is also explained by
// a "renamed" record whose to is a row the head has and the base had not.
func (d detected) explainedBy(record Change, base, head capabilityinventory.Inventory) bool {
	if record.Subject != d.subject {
		return false
	}
	if d.change == ChangeRemoved && record.Change == ChangeRenamed {
		kind, subject, _ := strings.Cut(record.To, " ")
		_, after := head.Row(kind, subject)
		_, before := base.Row(kind, subject)
		return after && !before
	}
	return record.Change == d.change && record.From == d.from && record.To == d.to
}

// gapChanges reports each gap the head deleted, which no record excuses, and
// returns the gap changes that need a record. Gaps are matched by ID.
func gapChanges(base, head capabilityinventory.Inventory, report func(file, message string)) []detected {
	after := map[string]capabilityinventory.Gap{}
	for _, g := range head.Gaps.Gaps {
		after[g.ID] = g
	}
	var changes []detected
	need := func(id, change, from, to, message string) {
		changes = append(changes, detected{
			file: capabilityinventory.GapsFile, subject: id, change: change, from: from, to: to,
			message: id + " " + message + " \"" + change + "\" record",
		})
	}
	for _, was := range base.Gaps.Gaps {
		is, kept := after[was.ID]
		if !kept {
			// The inventory's own checker cannot see "delete the last gap
			// and give its number to another"; against the base it is a
			// missing ID, or a gap whose phase and test changed.
			report(capabilityinventory.GapsFile, was.ID+" was deleted; a gap is closed, never removed")
			continue
		}
		if was.Phase != is.Phase {
			need(was.ID, ChangeMoved, was.Phase, is.Phase, "moved from "+was.Phase+" to "+is.Phase+" without a")
		}
		if was.Acceptance.Path != is.Acceptance.Path || was.Acceptance.Anchor != is.Acceptance.Anchor {
			need(
				was.ID, ChangeReaccepted,
				was.Acceptance.Path+"#"+was.Acceptance.Anchor, is.Acceptance.Path+"#"+is.Acceptance.Anchor,
				"changed its acceptance test without a",
			)
		}
		if was.Status == capabilityinventory.StatusClosed && is.Status == capabilityinventory.StatusOpen {
			need(was.ID, ChangeReopened, "", "", "was reopened without a")
		}
	}
	return changes
}

// rowChanges returns the row changes that need a record. Rows are matched by
// kind and subject; a kind file the base lacks contributes only additions.
func rowChanges(base, head capabilityinventory.Inventory) []detected {
	var changes []detected
	for _, k := range capabilityinventory.Kinds {
		for _, was := range base.Files[k.Name].Rows {
			key := k.Name + " " + was.Subject
			need := func(change, from, to, message string) {
				changes = append(changes, detected{
					file: k.File, subject: key, change: change, from: from, to: to,
					message: key + " " + message + " \"" + change + "\" record",
				})
			}
			is, kept := head.Row(k.Name, was.Subject)
			if !kept {
				need(ChangeRemoved, "", "", "was removed without a")
				continue
			}
			if was.Gap != "" && is.Gap != "" && was.Gap != is.Gap {
				need(ChangeRehomed, was.Gap, is.Gap, "moved from "+was.Gap+" to "+is.Gap+" without a")
			}
			if was.Runtime == capabilityinventory.RuntimeDelivered && is.Runtime != capabilityinventory.RuntimeDelivered {
				need(ChangeRegressed, was.Runtime, is.Runtime, "is no longer delivered, without a")
			}
		}
	}
	return changes
}
