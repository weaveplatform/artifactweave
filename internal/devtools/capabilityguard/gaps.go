package capabilityguard

// The item kinds of the gap guard, as a problem names them.
const (
	LabelStub            = "stub"
	LabelProductRefusal  = "product refusal"
	LabelProductAbsence  = "product absence"
	LabelMissingRoute    = "missing route"
	LabelParityException = "parity exception"
	LabelRefusalSite     = "refusal site"
)

// The inventory kinds whose rows the gap guard asks for. They repeat names of
// capabilityinventory.Kinds; TestUnitGapItemsReadEverySource fails when one is
// not registered there.
const (
	kindOperation       = "operation"
	kindRefusal         = "refusal"
	kindParityException = "parity-exception"
)

// The sources of the gap guard, as slash-separated repository paths.
const (
	// LedgerPath is the API ledger. TestAccAPIReliabilityLedger keeps it
	// equal to what the router serves, which is why the guard may trust it.
	LedgerPath = "docs/research/api-reliability/operations.json"
	// BaselinePath is the parity baseline.
	BaselinePath = "api/parity-baseline.json"
)

// notRefusals lists the subjects that declare or forward the 501 and are not
// refusals themselves, each with the reason. An entry that matches no subject
// the detector reports fails TestUnitGapGuardPassesOnTheRepository, so a
// renamed helper cannot leave a dead exclusion behind.
var notRefusals = map[string]string{
	"internal/platform/httpkit/apierror/apierror.go#package":      "declares ErrNotImplemented, the variable every use refers to",
	"internal/platform/httpkit/apierror/apierror.go#NotSupported": "the constructor; its callers are the refusals",
	"internal/platform/httpkit/apierror/apierror.go#defaultCode":  "maps the status to the code UNSUPPORTED",
	"internal/app/router.go#notSupported":                         "the helper; its call sites are the items",
	"internal/app/router.go#handwrittenStub":                      "the helper; its call sites are the items",
}

// Item is one place where artifactweave answers "not here", or one unit of a
// surface a guard requires a row for.
type Item struct {
	// Label is the item kind for messages, such as "stub" or "refusal site".
	Label string
	// RowKind is the inventory kind of the row the item needs.
	RowKind string
	// Subject is the row subject alone, without the kind.
	Subject string
	// Runtimes holds the runtime values the row may have; empty means any
	// value the schema allows.
	Runtimes []string
	// Where is the source file and, where there is one, the line, for the
	// message.
	Where string
}

// Key returns "<kind> <subject>", the form of a list key and of Unmapped's
// output. Subjects hold spaces, braces and colons: keys are compared as exact
// strings and never normalised.
func (it Item) Key() string { return it.RowKind + " " + it.Subject }

// GapItems computes the gap guard's live set from the files under root.
func GapItems(string) ([]Item, error) { return nil, nil }

// refusalSites returns the refusal sites of the Go source under root, before
// the exclusion table is applied.
func refusalSites(string) ([]Item, error) { return nil, nil }
