package capabilityinventory

import "regexp"

// SchemaVersion is the only value of "schema" a file may carry. It stays 1
// while the project is pre-release: no reader for an older form is kept.
const SchemaVersion = 1

// GapsFile is the name of the gap register in the inventory directory.
const GapsFile = "gaps.json"

// The values of a row's "schema" field: whether a committed machine contract
// declares the item.
const (
	SchemaPresent       = "present"
	SchemaAbsent        = "absent"
	SchemaDivergent     = "divergent"
	SchemaNotApplicable = "not-applicable"
)

// The values of a row's "runtime" field: what the server does.
const (
	RuntimeDelivered = "delivered"
	RuntimePartial   = "partial"
	RuntimeStub      = "stub"
	RuntimeRefused   = "refused"
	RuntimeAbsent    = "absent"
	RuntimeInert     = "inert"
	RuntimeBinding   = "binding"
)

// OriginOracle is the value of an operation row's "origin" attribute: the
// row's subject is a key of JFrog's catalogue that no spec declares.
const OriginOracle = "oracle"

// OriginResearch is the value of an operation row's "origin" attribute for
// an operation or contract known from JFrog's documentation, release notes or
// client source that neither a spec nor the catalogue holds.
const OriginResearch = "research"

// The values of an operation row's "applicability" attribute: whether the
// latest Artifactory 7.x serves the contract a decision handed to P20.
const (
	ApplicabilityServed         = "served"
	ApplicabilitySuperseded     = "superseded"
	ApplicabilityNotEstablished = "not-established"
)

// The values of a gap's "status" field.
const (
	StatusOpen   = "open"
	StatusClosed = "closed"
)

// SchemaValues lists the values of a row's "schema" field in the order the
// schema reference gives them.
var SchemaValues = []string{SchemaPresent, SchemaAbsent, SchemaDivergent, SchemaNotApplicable}

// RuntimeValues lists the values of a row's "runtime" field in the order the
// schema reference and the generated counts table give them.
var RuntimeValues = []string{
	RuntimeDelivered,
	RuntimePartial,
	RuntimeStub,
	RuntimeRefused,
	RuntimeAbsent,
	RuntimeInert,
	RuntimeBinding,
}

// Inventory is the decoded inventory directory: the gap register and the
// kind files that are present. A kind with no file has no entry in Files and
// no rows.
type Inventory struct {
	// Gaps is the content of gaps.json.
	Gaps GapFile
	// Files holds each kind file that Load decoded, keyed by the name of the
	// kind the file table gives its file name, not by the file's own "kind"
	// value, so a file that states the wrong kind is still validated.
	Files map[string]KindFile
}

// KindFile is one kind's row file.
type KindFile struct {
	Schema int    `json:"schema"`
	Kind   string `json:"kind"`
	Rows   []Row  `json:"rows"`
	// ReviewedNotes is a kind-level field of the kinds whose ReviewedNotes
	// flag is on: the stored-only notes of the documents that need no row.
	ReviewedNotes []ReviewedNote `json:"reviewed_notes,omitempty"`
	// ReviewedLimitations is the kind-level list of a kind whose table entry
	// sets ReviewedLimitations: the recorded limitations that are no gap.
	ReviewedLimitations []ReviewedLimitation `json:"reviewed_limitations,omitempty"`
	// LocalOnly is the kind-level list of a kind whose table entry sets
	// LocalOnly: the jf commands that make no server call and have no row.
	LocalOnly []LocalOnly `json:"local_only,omitempty"`
}

// ReviewedLimitation is a recorded client limitation that is not a gap: a
// usage note or a constraint of the client itself, with the reason in one
// line. Ref is a limitation reference, LimitationRef's form.
type ReviewedLimitation struct {
	Ref    string `json:"ref"`
	Reason string `json:"reason"`
}

// ReviewedNote is a document line that says something is stored or accepted
// without effect and that no row accounts for, with the reason. Identifier
// is the backticked name on the line the entry covers; without it the entry
// covers the line's phrase.
type ReviewedNote struct {
	Path       string `json:"path"`
	Phrase     string `json:"phrase"`
	Identifier string `json:"identifier,omitempty"`
	Reason     string `json:"reason"`
}

// Row is one inventory row: an item of its kind, whether a committed contract
// declares it, and what the server does about it. The fields are in the order
// the canonical form writes them.
type Row struct {
	Subject   string            `json:"subject"`
	Schema    string            `json:"schema"`
	Runtime   string            `json:"runtime"`
	Gap       string            `json:"gap,omitempty"`
	Evidence  []Evidence        `json:"evidence,omitempty"`
	CoveredBy []string          `json:"covered_by,omitempty"`
	Attrs     map[string]string `json:"attrs,omitempty"`
	Note      string            `json:"note,omitempty"`
}

// Evidence names a test that proves a row: a repository path and the scenario
// title or test function in it.
type Evidence struct {
	Path   string `json:"path"`
	Anchor string `json:"anchor"`
}

// GapFile is the gap register, gaps.json.
type GapFile struct {
	Schema int               `json:"schema"`
	Areas  map[string]string `json:"areas"`
	Gaps   []Gap             `json:"gaps"`
}

// Gap is one recorded gap. The fields are in the order the canonical form
// writes them. DependsOn is never nil in the canonical form: Load reports a
// gap object with no depends_on key, and Canonical writes [] for none.
type Gap struct {
	ID         string     `json:"id"`
	Title      string     `json:"title"`
	Current    string     `json:"current"`
	Contract   []string   `json:"contract"`
	Phase      string     `json:"phase"`
	RoadmapRow string     `json:"roadmap_row,omitempty"`
	DependsOn  []string   `json:"depends_on"`
	Acceptance Acceptance `json:"acceptance"`
	Status     string     `json:"status"`
	ClosedBy   int        `json:"closed_by,omitempty"`
}

// Acceptance names the test that will prove a gap closed and says what it
// proves.
type Acceptance struct {
	Path   string `json:"path"`
	Anchor string `json:"anchor"`
	Proves string `json:"proves"`
}

// Problem is one fault of the inventory. File is a slash-separated name: a
// file of the inventory directory, or the generated Markdown for drift.
// A format rule that cannot read its sources reports under formats.json.
// Subject is the row subject or gap ID the fault belongs to, empty for a
// fault of the file as a whole.
type Problem struct {
	File    string
	Subject string
	Message string
}

// String returns "<file>: <subject or id>: <message>", without the middle
// part for a fault of the file as a whole.
func (p Problem) String() string {
	if p.Subject == "" {
		return p.File + ": " + p.Message
	}
	return p.File + ": " + p.Subject + ": " + p.Message
}

// Kind is one entry of the kind table.
type Kind struct {
	// Name is the value of a kind file's "kind".
	Name string
	// File is the kind's file name in the inventory directory.
	File string
	// Subject is the pattern every subject of the kind matches.
	Subject *regexp.Regexp
	// SubjectForm states Subject in words, for the problem a subject that
	// does not match is reported with.
	SubjectForm string
	// Attrs lists the attribute names a row of the kind may carry.
	Attrs []string
	// AttrRuntimes limits an attribute of Attrs to rows with one of the
	// listed runtime values; an attribute it does not name may appear on a
	// row with any runtime.
	AttrRuntimes map[string][]string
	// AttrValues limits an attribute of Attrs to the listed values; an
	// attribute it does not name may hold any value.
	AttrValues map[string][]string
	// AttrForms holds, for an attribute of Attrs, the form its value must
	// match.
	AttrForms map[string]*regexp.Regexp
	// Binding says whether a row of the kind may have runtime "binding".
	Binding bool
	// UnitEvidence is the unit_evidence flag: whether a TestUnit function
	// resolves as evidence for the kind, beside TestAcc functions.
	UnitEvidence bool
	// ReviewedNotes says whether the kind's file may hold the kind-level
	// field reviewed_notes.
	ReviewedNotes bool
	// RuntimeSubjects limits a runtime value to the rows whose subject
	// matches; a runtime it does not name may appear on any subject.
	RuntimeSubjects map[string]SubjectLimit
	// ReviewedLimitations says whether the kind's file may carry the
	// kind-level field reviewed_limitations.
	ReviewedLimitations bool
	// LocalOnly says whether the kind's file may carry the kind-level field
	// local_only.
	LocalOnly bool
}

// SubjectLimit is the subject pattern a runtime value is limited to, with
// the form in words for the problem a row outside it is reported with.
type SubjectLimit struct {
	Subject *regexp.Regexp
	Form    string
}

// Kinds is the kind table: every kind a row file may hold, with its file,
// subject pattern, allowed attribute names, whether binding is allowed and
// its unit_evidence flag. The table in the directory's README.md repeats it
// and is edited together with it.
var Kinds = []Kind{
	{
		Name: "operation",
		File: "operations.json",
		// The API ledger's route strings and the oracle inventory's keys both
		// have this form; neither holds a space inside the path.
		Subject:     regexp.MustCompile(`^[A-Z]+ /\S*$`),
		SubjectForm: "<METHOD> <path>",
		// The operations sync writes the first six. spec, operation_id and
		// ledger_state copy the ledger row of a spec operation; oracle_key is
		// that operation's key in JFrog's catalogue, when it has one; origin
		// marks a row whose subject is a catalogue key that no spec declares,
		// or one that research found and neither a spec nor the catalogue
		// holds; handler, with ledger_state, copies the ledger row of a route
		// that no spec declares. A person writes the other six: the source
		// class of a research row, and the hand-off answer of a contract a
		// decision handed to P20 (rules in researchAttrs).
		Attrs: []string{
			"applicability", "applicability_evidence", "handler", "handoff", "ledger_state", "operation_id",
			"oracle_key", "origin", "question", "replacement", "source_class", "spec",
		},
		AttrValues: map[string][]string{
			"origin":                 {OriginOracle, OriginResearch},
			"applicability":          {ApplicabilityServed, ApplicabilitySuperseded, ApplicabilityNotEstablished},
			"source_class":           sourceClasses,
			"applicability_evidence": sourceClasses,
		},
		AttrForms: map[string]*regexp.Regexp{
			"handoff": regexp.MustCompile(`^[0-9]{4}$`),
			// The comment on #216 that asks P19 the question; the issue
			// itself until that comment is posted.
			"question": regexp.MustCompile(`^https://github\.com/weaveplatform/artifactweave/issues/216(#issuecomment-[0-9]+)?$`),
		},
		Binding: true,
	},
	{
		Name: "refusal",
		File: "refusals.json",
		Subject: regexp.MustCompile(
			`^[^\s#]+\.go#(package|[A-Za-z_]\w*|\(\*?[A-Za-z_]\w*\)\.[A-Za-z_]\w*)$`,
		),
		SubjectForm: "<path of a .go file>#<Func, (Recv).Method or package>",
		// status is the HTTP status the client receives from the function's
		// refusal. A person reads it from the function: the detector reports
		// the function only, and no guard compares the value.
		Attrs:     []string{"status"},
		AttrForms: map[string]*regexp.Regexp{"status": regexp.MustCompile(`^[0-9]{3}$`)},
		Binding:   true,
	},
	{
		Name:        "parity-exception",
		File:        "parity.json",
		Subject:     regexp.MustCompile(`^[A-Z]+ /\S* :: \S(.*\S)?$`),
		SubjectForm: "<oracle key> :: <finding>",
		// operation is the subject of the operation row the finding is
		// about; deviation is the DV row that records a deliberate
		// difference.
		Attrs:     []string{"deviation", "operation"},
		AttrForms: map[string]*regexp.Regexp{"deviation": regexp.MustCompile(`^DV-[0-9]+$`)},
	},
	{
		Name:        "format-class",
		File:        "formats.json",
		Subject:     regexp.MustCompile(`^[a-z0-9]+/[LRVF]$`),
		SubjectForm: "<package type>/<L, R, V or F>",
		// client is the format inventory's client; recipe says which of the
		// recipe's publish and install classes name the pair's class.
		Attrs: []string{"client", "recipe"},
	},
	{
		Name: "client-workflow",
		File: "client-workflows.json",
		// A publish or install cell of the format inventory, which the client
		// guard checks, a recorded client limitation that is a gap, named by
		// a lower-case slug, or a command of the pinned jf, its path with
		// slashes (jf/rt/upload). A jf name may be mixed case
		// (Install-PSResource).
		Subject: regexp.MustCompile(
			`^([a-z0-9]+/([LRVF]/(publish|install)|limitation/[a-z0-9]+(-[a-z0-9]+)*)|jf(/[A-Za-z0-9][A-Za-z0-9_.-]*)+)$`,
		),
		SubjectForm: "<package type>/<L, R, V or F>/<publish or install>, <package type>/limitation/<slug>, " +
			"or jf/<segment>(/<segment>)*",
		// recipe is the type's recipe source, client the format inventory's
		// client and limitation a sentence reference (LimitationRef);
		// jf_version, required on a jf row, is the version of the command
		// list the row was mapped from.
		Attrs:               []string{"client", "jf_version", "limitation", "recipe"},
		ReviewedLimitations: true,
		LocalOnly:           true,
	},
	{
		Name: "provider-resource",
		File: "provider-resources.json",
		// The names are the providers' own: lower case, digits and "_". A
		// provider that is not pinned has one row of its own, named as the
		// registry names it (mission-control).
		Subject:     regexp.MustCompile(`^jfrog/([a-z0-9]+/(resource|data)/[a-z0-9_]+|[a-z0-9]+(-[a-z0-9]+)*)$`),
		SubjectForm: "jfrog/<provider>/<resource or data>/<name>, or jfrog/<provider>",
		// checker is the test/terraform/check-*.py that pins the resource,
		// deprecated marks a name the provider's schema deprecates, and
		// resource, on a data source, is the subject of its resource's row.
		Attrs:      []string{"checker", "deprecated", "resource"},
		AttrValues: map[string][]string{"deprecated": {"true"}},
	},
	{
		Name: "inert-field",
		File: "inert-fields.json",
		// A repository field path is its JSON name, dotted for a nested
		// field; a scoped row names the class, and may name a package type,
		// where the field is inert while the base row is delivered.
		Subject: regexp.MustCompile(`^(repository/[A-Za-z][A-Za-z0-9]*(\.[A-Za-z][A-Za-z0-9]*)*` +
			`(@(local|remote|virtual|federated)(/[a-z0-9]+)?)?` +
			`|(build-info|worker)/[A-Za-z][A-Za-z0-9_.]*` +
			`|request/[A-Z]+ /\S*` +
			`|descriptor/[A-Za-z][A-Za-z0-9]*(\.[A-Za-z][A-Za-z0-9]*)*)$`),
		SubjectForm: "repository/<field path>[@<class>[/<package type>]], build-info/<field>, " +
			"worker/<field>, request/<METHOD> <path>, descriptor/<section> or descriptor/<section>.<field path>",
		// reader is the code that acts on a delivered field, or derives a
		// derived one; disposition marks a field the code derives and never
		// stores; evidence_class is the class of the intended behaviour's
		// source; source says whether JFrog's XSD, its YAML pages or both
		// define a descriptor section or field.
		Attrs:        []string{"disposition", "evidence_class", "reader", "source"},
		AttrRuntimes: map[string][]string{"disposition": {RuntimeDelivered}, "reader": {RuntimeDelivered}},
		AttrValues: map[string][]string{
			"disposition":    {"derived"},
			"evidence_class": {"S", "D", "KB", "J", "I"},
			"source":         {"xsd", "yaml", "both"},
		},
		AttrForms: map[string]*regexp.Regexp{
			"reader": regexp.MustCompile(`^[^\s#]+\.go#([A-Za-z_]\w*|\(\*?[A-Za-z_]\w*\)\.[A-Za-z_]\w*)$`),
		},
		// The claim is narrow, that a reader changes behaviour when the field
		// changes, and the tests that show it are mostly package tests.
		UnitEvidence:  true,
		ReviewedNotes: true,
		// Only the descriptor parser answers 400 for a name it does not
		// apply; a repository field it does not act on is stored, not
		// refused.
		RuntimeSubjects: map[string]SubjectLimit{RuntimeRefused: {
			Subject: regexp.MustCompile(`^descriptor/`),
			Form:    "descriptor/<section> or descriptor/<section>.<field path>",
		}},
	},
	{
		Name: "worker-action",
		File: "worker-actions.json",
		// The catalogue's spelling, aliases included.
		Subject:     regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`),
		SubjectForm: "<ACTION NAME>, upper case with underscores",
		// ticket and scenario name the hook ticket of the action matrix
		// (internal/workers/action_producers.json) and its jf scenario;
		// phase is the matrix's receiving phase of a name with no producer.
		Attrs:        []string{"phase", "scenario", "ticket"},
		AttrRuntimes: map[string][]string{"phase": {RuntimeAbsent}},
		// Two of the matrix's 44 producer tests are unit tests: the hook
		// sits below any route a TestAcc function can reach.
		UnitEvidence: true,
	},
	{
		Name: "webhook-event",
		File: "webhook-events.json",
		// A domain that accepts any event type is one row of its own.
		Subject:     regexp.MustCompile(`^[a-z][a-z0-9_]*(/[a-z][a-z0-9_]*)?$`),
		SubjectForm: "<domain>/<event_type>, or <domain> for a domain that accepts any name",
		// topic is the module topic the delivery engine delivers the pair
		// from, so only a delivered or partial row has one.
		Attrs:        []string{"topic"},
		AttrRuntimes: map[string][]string{"topic": {RuntimeDelivered, RuntimePartial}},
	},
	{
		Name: consumerKind,
		File: "consumers.json",
		// A contract row's subject is the id api/nonrest-contracts.json gives
		// it, verbatim; a UI route's is the API ledger's route form.
		Subject: regexp.MustCompile(`^((graphql-field|mcp-tool|plugin-point|plugin-variable)/[a-z0-9][a-z0-9-]*/[^\s/]+` +
			`|ui/[A-Z]+ /\S*)$`),
		SubjectForm: "graphql-field/<group>/<name>, mcp-tool/<group>/<name>, plugin-point/<group>/<name>, " +
			"plugin-variable/<group>/<name> (a contract id of api/nonrest-contracts.json) or ui/<METHOD> <path>",
		// package is the placeholder package that will serve the consumer,
		// calls an MCP tool's calls, replacement a plugin point's candidate
		// Workers action, caller the consumer of a /ui/ route the ledger
		// lacks, and proof_phase the phase a served tool's proof waits for.
		Attrs: []string{"caller", "calls", "package", "proof_phase", "replacement"},
		// Only a tool whose every call is served waits on a later phase for
		// its proof: P41's client qualification.
		AttrValues: map[string][]string{"proof_phase": {"P41"}},
	},
	{
		// One row per capability-limiting deviation whose disposition is a
		// gap: these rows are what cite the DEV gaps. deviations.json holds
		// the classification of every deviation.
		Name:        "deviation",
		File:        "deviation-limits.json",
		Subject:     regexp.MustCompile(`^DV-[0-9]{3}$`),
		SubjectForm: "DV-NNN",
	},
}

// The forms a file of the inventory directory can have; Load treats a file
// by the form the file table gives it.
const (
	// FormProse is a file Load accepts without reading.
	FormProse = "prose"
	// FormGaps is the gap register, decoded strictly as a GapFile.
	FormGaps = "gaps"
	// FormJSON is a file another ticket owns the shape of: Load requires
	// valid JSON and nothing more.
	FormJSON = "json"
)

// FileEntry is one entry of the file table.
type FileEntry struct {
	// Name is a file name in the inventory directory, a path.Match pattern
	// over one, or a directory name ending "/" that covers every file under
	// that directory.
	Name string
	// Form is FormProse, FormGaps or FormJSON.
	Form string
}

// Files is the file table: what the inventory directory may hold beside the
// kind files, which Kinds names. Any other file fails the check until the
// ticket that adds it registers it here.
var Files = []FileEntry{
	{Name: "README.md", Form: FormProse},
	{Name: GapsFile, Form: FormGaps},
	{Name: "unmapped-*.json", Form: FormJSON},
	{Name: "changes.json", Form: FormJSON},
	// The classification of the deviations register; CheckDeviations
	// decodes it strictly and owns its rules.
	{Name: DeviationsFile, Form: FormJSON},
	// The pinned jf's command list, which WalkJF writes and the acceptance
	// job checks against the binary; listed apart from sources/ so a rename
	// of it is a change to this table.
	{Name: JFCommandsFile, Form: FormJSON},
	// The providers of the Terraform Registry's jfrog namespace, which
	// TestUnitEveryJFrogProviderIsOwned holds the provider-level rows to.
	{Name: JFrogProvidersFile, Form: FormJSON},
	// The roadmap's rows, which CheckRoadmap decodes strictly and the gaps
	// cite by roadmap_row.
	{Name: RoadmapFile, Form: FormJSON},
	{Name: SupersessionsFile, Form: FormJSON},
	{Name: "sources/", Form: FormJSON},
}

// Row returns the row of the given kind with the given subject, and whether
// the inventory has one.
func (inv Inventory) Row(kind, subject string) (Row, bool) {
	for _, r := range inv.Files[kind].Rows {
		if r.Subject == subject {
			return r, true
		}
	}
	return Row{}, false
}

// Mapped reports whether the row is mapped: it cites an open gap of gaps, or
// is delivered or binding. A row that merely exists is not mapped. This is
// the one definition the guards share.
func (r Row) Mapped(gaps GapFile) bool {
	if r.Runtime == RuntimeDelivered || r.Runtime == RuntimeBinding {
		return true
	}
	if r.Gap == "" {
		return false
	}
	for _, g := range gaps.Gaps {
		if g.ID == r.Gap {
			return g.Status == StatusOpen
		}
	}
	return false
}
