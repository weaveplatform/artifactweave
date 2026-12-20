// Package capabilityinventory reads, checks and renders the capability
// inventory: the committed, machine-readable record of what artifactweave
// does about every capability in scope, and the register of the gaps.
//
// # Role
//
// devtools layer: the library behind tools/capabilityinventory, which the
// Select CI tests job of the quality gate runs with -check on every pull
// request; never linked into the server binary. It imports only the standard
// library, and no module or internal/app, so the tests of any package can
// import it without a cycle.
//
// # Inputs
//
//   - The inventory directory, docs/implementation/capability-inventory by
//     default: gaps.json (GapFile), one row file per kind (KindFile, named
//     by Kinds; an absent file is zero rows), and the files the file table
//     Files accepts without owning (README.md, unmapped-*.json, changes.json
//     and everything under sources/).
//   - The repository root, for the paths that evidence, a gap's contract
//     and a closed gap's acceptance test name, and for the phase headings of
//     docs/implementation/plan.md.
//   - A guard's listed predicate (Validate): the rows its unmapped list
//     excuses from citing a gap.
//   - The package format inventory,
//     docs/implementation/package-format-inventory.json, and the client
//     recipes, docs/client-recipes/src/<type>.json, under the root: the
//     registered format and class pairs that rules F1 to F5 and the formats
//     sync read. Both are decoded leniently, since their tools own them.
//
// # Outputs
//
//   - Load: the decoded Inventory, with a Problem for an unknown file, a
//     file that does not decode strictly, a gap with no depends_on key and a
//     file that is not in canonical form.
//   - Validate: every Problem of every rule of the schema reference, sorted;
//     it never stops at the first.
//   - Canonical and Write: the canonical bytes of an inventory file, and the
//     directory rewritten in that form.
//   - Render: the review surface, docs/implementation/capability-gaps.md.
//   - Check: Load, Validate with the caller's predicate and the drift of the
//     committed Markdown, for the command's -check.
//   - Generate: the directory rewritten and the Markdown written, for the
//     command without -check; nothing is written from a partial read.
//   - NextID: the next free gap ID of an area.
//   - Sync: the rows of one kind created and refreshed from that kind's
//     source (SyncFormats: the format-class rows), for the command's -sync.
//   - Row.Mapped and Inventory.Row: the one definition of a mapped row, and
//     the lookup the guards share.
//
// # Invariants
//
//   - Schema parity is not runtime readiness: a row states "schema" and
//     "runtime" apart, and only evidence that names an existing acceptance
//     scenario or TestAcc function makes a row delivered. A TestUnit
//     function counts only for a kind whose unit_evidence flag is on; none
//     is.
//   - A gap has exactly one owning phase, and the plan has a heading for it.
//   - Within an area the gap numbers are 0001 to N with no hole, so an ID
//     cannot be freed and reused inside the file. Deleting the highest and
//     reusing its number is visible only against the merge base (GRD-02).
//   - A guard's unmapped list, through listed, is the only way for a row to
//     lack the gap its runtime requires. No flag or comment relaxes a rule.
//   - A registered format and class pair is delivered only on the evidence
//     of a native client using a repository of that class, in a file the
//     format's own guards watch (F5). Sync never changes a decision: it sets
//     runtime and evidence only on a row it creates, and never deletes one.
//   - Problems and the generated Markdown use forward slashes and hold no
//     date and no commit, so they are the same on every OS and every run.
//
// # References
//
//   - docs/implementation/capability-inventory/README.md, the schema
//     reference.
//   - Decision 0042:
//     docs/research/decisions/0042-capability-scope-and-supersession.md.
//   - docs/implementation/definition-of-done.md, "Every phase", item 5.
//   - https://github.com/weaveplatform/artifactweave/issues/2535
//   - https://github.com/weaveplatform/artifactweave/issues/2538
//
// # Status
//
// Implemented P20 (#2535, INV-01): the schema, the gap IDs and the checker.
// P20 (#2538, INV-05): the format-class rows, rules F1 to F5, the client and
// recipe attributes and the formats sync. P20 (#2544, GRD-01): Check takes the
// guards' listed predicate; the guards against other sources and the
// comparison with the merge base are internal/devtools/capabilityguard. The
// other rows arrive with the other P20 tickets.
//
// # Testing
//
//   - TestUnitValidateAcceptsACompleteInventory: a complete inventory, with
//     the files the table accepts without owning and one listed row, has no
//     problem.
//   - TestUnitValidateRejects: one case for each rule of the schema, F1 to
//     F5 included.
//   - TestUnitFormatRulesReadTheirSources: the format rules without the
//     format inventory, with an unreadable source and with no recipe.
//   - TestUnitSyncFormatsDefaults, TestUnitSyncFormatsKeepsDecisions,
//     TestUnitSyncErrors: the sync's defaults, its second run, the decisions
//     and unregistered rows it keeps, and what it refuses to rewrite.
//   - TestUnitValidateReportsEveryProblem: every fault is reported, sorted.
//   - TestUnitRenderAndDrift: the Markdown's counts, schema-only line and
//     register, and Check's drift.
//   - TestUnitNextID: the next ID of a used, an empty and an unknown area.
//   - TestUnitCommittedInventoryIsValid: Check passes on the committed
//     inventory.
//   - TestUnitMappedAndRow, TestUnitKindTable, TestUnitEvidenceForms,
//     TestUnitLoadProblems, TestUnitGenerate: the shared definitions, the
//     kind table's patterns, the other evidence and read failures, and the
//     rewrite.
package capabilityinventory
