package capabilityinventory

import (
	"cmp"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// planPath is the plan whose phase headings a gap's phase resolves against.
const planPath = "docs/implementation/plan.md"

var (
	areaKey = regexp.MustCompile(`^[A-Z]{2,8}$`)
	// gapID splits an ID into its area and number without judging either, so
	// an unknown area and a number that is not four digits are separate
	// problems.
	gapID       = regexp.MustCompile(`^GAP-([^-]*)-(.*)$`)
	gapNumber   = regexp.MustCompile(`^[0-9]{4}$`)
	phaseHeader = regexp.MustCompile(`(?m)^## (P[0-9]+[a-z]?): `)
	// acceptanceRoots are the directories a gap's acceptance test may lie
	// under: the ones that hold acceptance scenarios and TestAcc tests.
	acceptanceRoots = []string{"test/", "internal/", "pkg/", "api/"}
)

// resolver resolves an evidence anchor in a file whose path has its suffix.
// resolve returns an empty string when the anchor names a proof in body, and
// otherwise what is wrong. unit is the kind's unit_evidence flag.
type resolver struct {
	suffix string
	// exact makes suffix the whole path, for a proof that is one file.
	exact   bool
	resolve func(body []byte, anchor string, unit bool) string
}

// resolvers is the table of evidence forms, keyed by path suffix. A ticket
// that needs another form of proof adds one entry.
var resolvers = []resolver{
	{suffix: ".feature", resolve: resolveScenario},
	{suffix: "_test.go", resolve: resolveGoTest},
	// A block of a Terraform scenario, for a provider-resource row (INV-07).
	{suffix: ".tf", resolve: resolveTerraform},
	// Temporary, until API-01 (#2394) gives every such row a per-operation
	// proof and removes this entry.
	{suffix: LedgerPath, exact: true, resolve: resolveLedger},
}

// LedgerPath is the API ledger, which the ledger resolver and the operations
// sync read. internal/app's TestAccAPIReliabilityLedger keeps it equal to
// what the router serves.
const LedgerPath = "docs/research/api-reliability/operations.json"

// The ledger states of a spec operation, as internal/app's ledger test
// writes them.
const (
	LedgerImplemented = "implemented"
	LedgerOverride    = "partial: handwritten override of generated operation"
	LedgerNative      = "partial: native dispatch; supported modes follow the contract"
	LedgerLimited     = "partial: handler enforces the contract's limitations"
	LedgerStub        = "stub: 501"
)

// ledgerRow is the part of a ledger row the inventory reads.
type ledgerRow struct {
	Route       string `json:"route"`
	Spec        string `json:"spec"`
	OperationID string `json:"operation_id"`
	State       string `json:"state"`
	Handler     string `json:"handler"`
}

// resolveLedger resolves a route of the API ledger whose state is one the
// ledger's own tests hold to the router: implemented, which
// TestAccUnimplementedOperationsAnswer501 and
// TestAccStatusTableCoversImplemented keep true, and the hand-written
// override of a generated operation. It resolves no other state: a native
// dispatcher's supported modes are not something the ledger knows.
func resolveLedger(body []byte, anchor string, _ bool) string {
	states, ok := ledgerStates(body)
	return ledgerProblem(states, ok, anchor)
}

// ledgerStates returns the state of every route of the ledger in body, and
// false when body does not decode.
func ledgerStates(body []byte) (map[string]string, bool) {
	var rows []ledgerRow
	if err := json.Unmarshal(body, &rows); err != nil {
		return nil, false
	}
	states := make(map[string]string, len(rows))
	for _, r := range rows {
		states[r.Route] = r.State
	}
	return states, true
}

func ledgerProblem(states map[string]string, decoded bool, anchor string) string {
	state, found := states[anchor]
	switch {
	case !decoded:
		return "does not decode as the API ledger"
	case !found:
		return fmt.Sprintf("no ledger route %q", anchor)
	case state != LedgerImplemented && state != LedgerOverride:
		return fmt.Sprintf("route %q is in ledger state %q, which is not evidence of delivery", anchor, state)
	}
	return ""
}

// Validate applies every rule of the schema reference to inv and returns
// every problem, sorted by file, then subject, then message; it never stops
// at the first. root is the repository root that evidence, contract and
// acceptance paths and docs/implementation/plan.md are resolved against; when
// the package format inventory exists under it, rules F1 to F5 also apply.
// listed is a guard's unmapped list: a row whose runtime requires a gap and
// has none is not a problem when listed accepts it. A nil listed accepts
// nothing.
func Validate(inv Inventory, root string, listed func(kind, subject string) bool) []Problem {
	v := &validator{inv: inv, root: root, listed: listed, gaps: map[string]Gap{}, cited: map[string]bool{}}
	if plan, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(planPath))); err == nil {
		v.phases = map[string]bool{}
		for _, m := range phaseHeader.FindAllSubmatch(plan, -1) {
			v.phases[string(m[1])] = true
		}
	}
	v.gapFile()
	for _, k := range Kinds {
		if file, ok := inv.Files[k.Name]; ok {
			v.kindFile(k, file)
		}
	}
	v.formatRules()
	v.clientWorkflowRules()
	v.providerRows()
	for _, g := range inv.Gaps.Gaps {
		if g.Status == StatusOpen && !v.cited[g.ID] {
			v.report(GapsFile, g.ID, "open gap is cited by no row")
		}
	}
	sortProblems(v.problems)
	return v.problems
}

// sortProblems sorts by file, then subject, then message.
func sortProblems(problems []Problem) {
	slices.SortFunc(problems, func(a, b Problem) int {
		return cmp.Or(
			strings.Compare(a.File, b.File),
			strings.Compare(a.Subject, b.Subject),
			strings.Compare(a.Message, b.Message),
		)
	})
}

type validator struct {
	inv    Inventory
	root   string
	listed func(kind, subject string) bool
	// phases holds every phase with a heading in the plan; nil when the plan
	// cannot be read, so no phase resolves.
	phases map[string]bool
	// gaps holds the gaps by ID; cited the IDs a row cites.
	gaps     map[string]Gap
	cited    map[string]bool
	problems []Problem
	// ledger holds the decoded API ledger once the first row names it as
	// evidence: several hundred rows do, and the file is large.
	ledger        map[string]string
	ledgerDecoded bool
	ledgerRead    bool
	// register holds the IDs of the deviation register's rows once a
	// parity-exception row names one.
	register map[string]bool
}

func (v *validator) report(file, subject, format string, args ...any) {
	v.problems = append(v.problems, Problem{File: file, Subject: subject, Message: fmt.Sprintf(format, args...)})
}

// gapSubject names a gap in a problem: its ID, or its position when it has
// none.
func gapSubject(i int, id string) string {
	if id == "" {
		return "gaps[" + strconv.Itoa(i) + "]"
	}
	return id
}

func (v *validator) gapFile() {
	file := v.inv.Gaps
	if file.Schema != SchemaVersion {
		v.report(GapsFile, "", "schema must be %d", SchemaVersion)
	}
	for _, area := range slices.Sorted(maps.Keys(file.Areas)) {
		if !areaKey.MatchString(area) {
			v.report(GapsFile, area, "area key must match [A-Z]{2,8}")
		}
	}
	numbers := map[string][]int{}
	for i, g := range file.Gaps {
		subject := gapSubject(i, g.ID)
		if _, dup := v.gaps[g.ID]; dup {
			v.report(GapsFile, subject, "duplicate gap ID")
			continue
		}
		v.gaps[g.ID] = g
		if area, n, ok := v.gapID(subject, g.ID); ok {
			numbers[area] = append(numbers[area], n)
		}
	}
	for _, area := range slices.Sorted(maps.Keys(numbers)) {
		slices.Sort(numbers[area])
		for i, n := range numbers[area] {
			if n != i+1 {
				// Contiguity is what makes "never reused" checkable without
				// history: inside the file a number cannot be freed.
				v.report(
					GapsFile,
					fmt.Sprintf("GAP-%s-%04d", area, n),
					"numbering of area %s has a hole: GAP-%s-%04d is missing",
					area, area, i+1,
				)
				break
			}
		}
	}
	for i, g := range file.Gaps {
		v.gap(gapSubject(i, g.ID), g)
	}
}

// gapID checks the form of a gap ID and returns its area and number when
// both are sound.
func (v *validator) gapID(subject, id string) (area string, n int, ok bool) {
	m := gapID.FindStringSubmatch(id)
	if m == nil {
		v.report(GapsFile, subject, "gap ID must have the form GAP-<AREA>-<NNNN>")
		return "", 0, false
	}
	ok = true
	if _, known := v.inv.Gaps.Areas[m[1]]; !known {
		v.report(GapsFile, subject, "gap ID names unknown area %q; an area is a key of areas", m[1])
		ok = false
	}
	if !gapNumber.MatchString(m[2]) {
		v.report(GapsFile, subject, "gap ID number %q must be four digits", m[2])
		return "", 0, false
	}
	n, _ = strconv.Atoi(m[2])
	return m[1], n, ok
}

func (v *validator) gap(subject string, g Gap) {
	for _, field := range []struct{ name, value string }{
		{"title", g.Title}, {"current", g.Current}, {"phase", g.Phase},
	} {
		if strings.TrimSpace(field.value) == "" {
			v.report(GapsFile, subject, "%s is empty", field.name)
		}
	}
	if len(g.Contract) == 0 {
		v.report(GapsFile, subject, "contract is empty; a gap cites at least one contract source")
	}
	for _, entry := range g.Contract {
		v.contract(subject, entry)
	}
	if strings.TrimSpace(g.Phase) != "" && !v.phases[g.Phase] {
		v.report(GapsFile, subject, "owning phase %q has no heading \"## %s: \" in %s", g.Phase, g.Phase, planPath)
	}
	for _, dep := range g.DependsOn {
		switch {
		case !strings.HasPrefix(dep, "GAP-"):
			if !v.phases[dep] {
				v.report(GapsFile, subject, "depends_on names phase %q, which has no heading in %s", dep, planPath)
			}
		case dep == g.ID:
			v.report(GapsFile, subject, "gap depends on itself")
		default:
			if _, known := v.gaps[dep]; !known {
				v.report(GapsFile, subject, "depends_on names unknown gap %q", dep)
			}
		}
	}
	if cycle := v.cycle(g.ID); cycle != nil {
		v.report(GapsFile, subject, "dependency cycle: %s", strings.Join(cycle, " -> "))
	}
	v.acceptance(subject, g)
}

// cycle returns a dependency path from the gap back to itself through at
// least one other gap, or nil. A gap that names itself is reported apart.
func (v *validator) cycle(id string) []string {
	seen := map[string]bool{}
	var walk func(at string, trail []string) []string
	walk = func(at string, trail []string) []string {
		for _, dep := range v.gaps[at].DependsOn {
			if dep == at {
				continue
			}
			if dep == id {
				return append(trail, dep)
			}
			if _, known := v.gaps[dep]; !known || seen[dep] {
				continue
			}
			seen[dep] = true
			if found := walk(dep, append(slices.Clone(trail), dep)); found != nil {
				return found
			}
		}
		return nil
	}
	return walk(id, []string{id})
}

func (v *validator) contract(subject, entry string) {
	if strings.HasPrefix(entry, "https://") {
		if u, err := url.Parse(entry); err == nil && u.Host != "" {
			return
		}
	}
	file, _, _ := strings.Cut(entry, "#")
	if strings.Contains(entry, "://") || !repoPath(file) {
		v.report(GapsFile, subject, "contract %q is neither an https:// URL nor a repository path", entry)
		return
	}
	if !v.exists(file) {
		v.report(GapsFile, subject, "contract path %q does not exist", file)
	}
}

func (v *validator) acceptance(subject string, g Gap) {
	a := g.Acceptance
	sound := true
	// A provider gap closes when a Terraform scenario applies the resource,
	// so a scenario file is an acceptance path too (INV-07).
	scenario := repoPath(a.Path) && strings.HasPrefix(a.Path, scenarioDir) && strings.HasSuffix(a.Path, ".tf")
	if !scenario && (!repoPath(a.Path) || !slices.ContainsFunc(acceptanceRoots, func(r string) bool { return strings.HasPrefix(a.Path, r) })) {
		v.report(GapsFile, subject, "acceptance path %q must lie under test/, internal/, pkg/ or api/, or be a .tf file under %s", a.Path, scenarioDir)
		sound = false
	}
	if !scenario && !strings.HasSuffix(a.Path, ".feature") && !strings.HasSuffix(a.Path, "_test.go") {
		v.report(GapsFile, subject, "acceptance path %q must end .feature or _test.go, or be a .tf file under %s", a.Path, scenarioDir)
		sound = false
	}
	// An open gap's test need not exist, but it must be named: a gap with no
	// anchor names no test that would close it.
	if strings.TrimSpace(a.Anchor) == "" {
		v.report(GapsFile, subject, "acceptance anchor is empty; it names the scenario or TestAcc function that will prove the gap closed")
		sound = false
	}
	if strings.TrimSpace(a.Proves) == "" {
		v.report(GapsFile, subject, "acceptance proves is empty; it says what the test proves")
	}
	switch g.Status {
	case StatusOpen:
		if g.ClosedBy != 0 {
			v.report(GapsFile, subject, "open gap carries closed_by")
		}
	case StatusClosed:
		if g.ClosedBy <= 0 {
			v.report(GapsFile, subject, "closed gap needs closed_by, the number of the pull request that delivered it")
		}
		// While a gap is open its test need not exist. Once it is closed the
		// test is the proof, so it must resolve as evidence does.
		if sound {
			if problem := v.resolve(a.Path, a.Anchor, false); problem != "" {
				v.report(GapsFile, subject, "closed gap's acceptance test does not resolve: %s", problem)
			}
		}
	default:
		v.report(GapsFile, subject, "unknown status %q; it is open or closed", g.Status)
	}
}

func (v *validator) kindFile(k Kind, file KindFile) {
	if file.Schema != SchemaVersion {
		v.report(k.File, "", "schema must be %d", SchemaVersion)
	}
	if file.Kind != k.Name {
		v.report(k.File, "", "kind %q does not match the file, which holds kind %q", file.Kind, k.Name)
	}
	if len(file.ReviewedLimitations) != 0 && !k.ReviewedLimitations {
		v.report(k.File, "", "kind %s has no reviewed_limitations", k.Name)
	}
	if len(file.LocalOnly) != 0 && !k.LocalOnly {
		v.report(k.File, "", "kind %s has no local_only", k.Name)
	}
	seen := map[string]bool{}
	for i, r := range file.Rows {
		subject := r.Subject
		if subject == "" {
			subject = "rows[" + strconv.Itoa(i) + "]"
		}
		if seen[r.Subject] {
			v.report(k.File, subject, "duplicate subject")
		}
		seen[r.Subject] = true
		v.row(k, subject, r)
	}
}

func (v *validator) row(k Kind, subject string, r Row) {
	if !k.Subject.MatchString(r.Subject) {
		v.report(k.File, subject, "subject does not match the form of kind %s: %s", k.Name, k.SubjectForm)
	}
	if !slices.Contains(SchemaValues, r.Schema) {
		v.report(k.File, subject, "unknown schema value %q", r.Schema)
	}
	switch r.Runtime {
	case RuntimeDelivered:
		// Only a test of runtime behaviour makes a row delivered: a spec or
		// a generated stub is what the schema field records.
		if r.Gap != "" {
			v.report(k.File, subject, "delivered row cites a gap")
		}
		if len(r.Evidence) == 0 {
			v.report(k.File, subject, "delivered row has no evidence")
		}
	case RuntimeBinding:
		if !k.Binding {
			v.report(k.File, subject, "kind %s does not allow runtime binding", k.Name)
		}
		if len(r.CoveredBy) == 0 {
			v.report(k.File, subject, "binding row has no covered_by")
		}
		if r.Gap != "" {
			v.report(k.File, subject, "binding row cites a gap")
		}
		if len(r.Evidence) != 0 {
			v.report(k.File, subject, "binding row carries evidence")
		}
	case RuntimePartial, RuntimeStub, RuntimeRefused, RuntimeAbsent, RuntimeInert:
		if r.Gap == "" && (v.listed == nil || !v.listed(k.Name, r.Subject)) {
			v.report(k.File, subject, "runtime %s requires a gap", r.Runtime)
		}
	default:
		v.report(k.File, subject, "unknown runtime value %q", r.Runtime)
	}
	if r.Gap != "" {
		v.cited[r.Gap] = true
		if g, known := v.gaps[r.Gap]; !known {
			v.report(k.File, subject, "row cites unknown gap %q", r.Gap)
		} else if g.Status == StatusClosed {
			v.report(k.File, subject, "row cites closed gap %s", r.Gap)
		}
	}
	if r.Runtime != RuntimeBinding && len(r.CoveredBy) != 0 {
		v.report(k.File, subject, "covered_by is for a binding row only")
	}
	for _, ref := range r.CoveredBy {
		v.coveredBy(k, subject, ref)
	}
	for _, e := range r.Evidence {
		if problem := v.resolve(e.Path, e.Anchor, k.UnitEvidence); problem != "" {
			v.report(k.File, subject, "evidence %s", problem)
		}
	}
	v.attrs(k, subject, r)
	if k.Name == operationKind {
		v.researchAttrs(k, subject, r)
	}
	if k.Name == parityKind {
		v.parityRow(k, subject, r)
	}
	if k.Name == consumerKind {
		v.consumerRow(k, subject, r)
	}
}

// consumerCall is the form of one entry of an MCP tool's calls. undocumented
// is for an endpoint JFrog does not publish, so no row can name it; a tool
// that calls no platform endpoint is written "undocumented none (<source>)".
var consumerCall = regexp.MustCompile(`^(operation|consumer|undocumented) \S.*$`)

// consumerRow applies the rules of a consumer row that reach beyond the row:
// the Workers action a replacement names, the package a row maps, and the
// API ledger, which decides whether a ui/ row is a served route (schema
// present, no caller) or one only a consumer shows (schema absent, a
// caller named).
func (v *validator) consumerRow(k Kind, subject string, r Row) {
	if rep, has := r.Attrs["replacement"]; has {
		action, ok := strings.CutPrefix(rep, "worker-action ")
		if !ok || !slices.ContainsFunc(v.inv.Files[workerActionKind].Rows, func(w Row) bool { return w.Subject == action }) {
			v.report(k.File, subject, "attribute %q is %q, which names no worker-action row", "replacement", rep)
		}
	}
	if calls, has := r.Attrs["calls"]; has {
		for call := range strings.SplitSeq(calls, "; ") {
			if !consumerCall.MatchString(call) {
				v.report(k.File, subject, "attribute %q entry %q is not operation <subject>, consumer <subject> or undocumented <description>", "calls", call)
			}
		}
	}
	if pkg, has := r.Attrs["package"]; has {
		if info, err := os.Stat(filepath.Join(v.root, filepath.FromSlash(pkg))); !strings.HasPrefix(pkg, "internal/") ||
			!repoPath(pkg) || err != nil || !info.IsDir() {
			v.report(k.File, subject, "attribute %q is %q; it is a package directory under internal/", "package", pkg)
		}
	}
	route, ui := strings.CutPrefix(r.Subject, "ui/")
	want := SchemaPresent
	if ui {
		_, listed := v.ledgerRoutes()[route]
		if _, has := r.Attrs["caller"]; has && listed {
			v.report(k.File, subject, "attribute %q is for a route the API ledger lacks", "caller")
		}
		if !listed {
			want = SchemaAbsent
		}
	}
	if r.Schema != want {
		v.report(k.File, subject, "schema is %s; a consumer row is present for a contract or a route the API ledger lists, absent otherwise", r.Schema)
	}
}

// ledgerRoutes returns the API ledger's routes with their states, read once.
func (v *validator) ledgerRoutes() map[string]string {
	// A missing ledger stays unread, so evidence that cites it still
	// reports the missing file.
	if !v.ledgerRead {
		if body, err := os.ReadFile(filepath.Join(v.root, filepath.FromSlash(LedgerPath))); err == nil {
			v.ledger, v.ledgerDecoded = ledgerStates(body)
			v.ledgerRead = true
		}
	}
	return v.ledger
}

// attrs checks a row's attributes against the kind's rules.
func (v *validator) attrs(k Kind, subject string, r Row) {
	for _, name := range slices.Sorted(maps.Keys(r.Attrs)) {
		if !slices.Contains(k.Attrs, name) {
			v.report(k.File, subject, "attribute %q is not allowed for kind %s", name, k.Name)
			continue
		}
		if runtimes, limited := k.AttrRuntimes[name]; limited && !slices.Contains(runtimes, r.Runtime) {
			v.report(k.File, subject, "attribute %q is not allowed on a row with runtime %s", name, r.Runtime)
		}
		if values, limited := k.AttrValues[name]; limited && !slices.Contains(values, r.Attrs[name]) {
			v.report(k.File, subject, "attribute %q is %q; it is %s", name, r.Attrs[name], strings.Join(values, " or "))
		}
		if form, limited := k.AttrForms[name]; limited && !form.MatchString(r.Attrs[name]) {
			v.report(k.File, subject, "attribute %q is %q; it matches %s", name, r.Attrs[name], form)
		}
	}
}

// researchAttrs checks the attributes of a research row and of a hand-off
// answer on an operation row. An answer stands on its evidence class, and the
// two answers that leave work open name where it goes: a replacement for
// MAP-02 to validate, or the question P19 settles by observation.
func (v *validator) researchAttrs(k Kind, subject string, r Row) {
	if _, hasSpec := r.Attrs[attrSpec]; hasSpec && r.Attrs[attrOrigin] == OriginResearch {
		v.report(k.File, subject, "attribute %q is %q on a row with attribute %q; a research row is held by no spec",
			attrOrigin, OriginResearch, attrSpec)
	}
	answer, answered := r.Attrs[attrApplicability]
	if !answered {
		return
	}
	if r.Attrs[attrApplicabilityEvidence] == "" {
		v.report(k.File, subject, "attribute %q has no attribute %q", attrApplicability, attrApplicabilityEvidence)
	}
	switch {
	case answer == ApplicabilitySuperseded && r.Attrs[attrReplacement] == "":
		v.report(k.File, subject, "applicability %s names no attribute %q", answer, attrReplacement)
	case answer == ApplicabilityNotEstablished && r.Attrs[attrQuestion] == "":
		v.report(k.File, subject, "applicability %s names no attribute %q", answer, attrQuestion)
	}
}

// coveredBy checks one "<kind> <subject>" reference of a binding row. A
// trailing * makes the subject a prefix, which must match at least one row.
func (v *validator) coveredBy(k Kind, subject, ref string) {
	kind, target, _ := strings.Cut(ref, " ")
	rows := v.inv.Files[kind].Rows
	if prefix, wild := strings.CutSuffix(target, "*"); wild {
		if !slices.ContainsFunc(rows, func(r Row) bool { return strings.HasPrefix(r.Subject, prefix) }) {
			v.report(k.File, subject, "covered_by prefix %q matches no row", ref)
		}
		return
	}
	if !slices.ContainsFunc(rows, func(r Row) bool { return r.Subject == target }) {
		v.report(k.File, subject, "covered_by %q names a row that does not exist", ref)
	}
}

// repoPath reports whether p is a slash-separated path inside the
// repository: relative, clean and not the root itself.
func repoPath(p string) bool {
	return p != "." && fs.ValidPath(p)
}

func (v *validator) exists(p string) bool {
	_, err := os.Stat(filepath.Join(v.root, filepath.FromSlash(p)))
	return err == nil
}

// resolve returns an empty string when anchor names a proof in the file at
// p, by the resolver for the path's form, and otherwise what is wrong.
func (v *validator) resolve(p, anchor string, unit bool) string {
	if !repoPath(p) {
		return fmt.Sprintf("path %q is not a repository path", p)
	}
	for _, r := range resolvers {
		if !strings.HasSuffix(p, r.suffix) || (r.exact && p != r.suffix) {
			continue
		}
		if r.suffix == LedgerPath && v.ledgerRead {
			if problem := ledgerProblem(v.ledger, v.ledgerDecoded, anchor); problem != "" {
				return p + ": " + problem
			}
			return ""
		}
		body, err := os.ReadFile(filepath.Join(v.root, filepath.FromSlash(p)))
		if err != nil {
			return fmt.Sprintf("path %q does not exist", p)
		}
		if r.suffix == LedgerPath {
			v.ledger, v.ledgerDecoded = ledgerStates(body)
			v.ledgerRead = true
		}
		if problem := r.resolve(body, anchor, unit); problem != "" {
			return p + ": " + problem
		}
		return ""
	}
	return fmt.Sprintf("path %q has no evidence form; it ends .feature, _test.go or .tf, or is the API ledger", p)
}

// resolveScenario resolves the exact title of a Scenario or Scenario Outline.
func resolveScenario(body []byte, anchor string, _ bool) string {
	for line := range strings.SplitSeq(string(body), "\n") {
		line = strings.TrimSpace(line)
		for _, prefix := range []string{"Scenario: ", "Scenario Outline: "} {
			if title, ok := strings.CutPrefix(line, prefix); ok && title == anchor {
				return ""
			}
		}
	}
	return fmt.Sprintf("no scenario titled %q", anchor)
}

// resolveGoTest resolves a top-level TestAcc function, and a TestUnit
// function when the kind's unit_evidence flag is on.
func resolveGoTest(body []byte, anchor string, unit bool) string {
	switch {
	case strings.HasPrefix(anchor, "TestUnit"):
		if !unit {
			return fmt.Sprintf("%q is a unit test, and the kind's unit_evidence flag is off", anchor)
		}
	case !strings.HasPrefix(anchor, "TestAcc"):
		return fmt.Sprintf("anchor %q must start TestAcc", anchor)
	}
	file, err := parser.ParseFile(token.NewFileSet(), "", body, parser.SkipObjectResolution)
	if err != nil {
		return "does not parse as Go"
	}
	for _, decl := range file.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil && fn.Name.Name == anchor {
			return ""
		}
	}
	return fmt.Sprintf("no top-level function %s", anchor)
}
