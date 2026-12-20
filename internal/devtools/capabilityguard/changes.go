package capabilityguard

import "github.com/weaveplatform/artifactweave/internal/devtools/capabilityinventory"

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

// ReadChanges reads the change log at path and checks its form only.
func ReadChanges(string) ([]Change, []capabilityinventory.Problem) { return nil, nil }

// CheckChanges is the change guard as the command calls it.
func CheckChanges(bool, string, string, capabilityinventory.Inventory, capabilityinventory.Inventory, []Change) []capabilityinventory.Problem {
	return nil
}

// ChangeProblems compares the inventory at the head with the one at the
// merge base.
func ChangeProblems(string, capabilityinventory.Inventory, capabilityinventory.Inventory, []Change, []Change) []capabilityinventory.Problem {
	return nil
}
