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
//     and everything under sources/), and deviations.json (DeviationFile),
//     the classification of the deviations register.
//   - roadmap.json (RoadmapRows) and supersessions.json (SupersessionRows):
//     the rows of the capability roadmap's four capability tables and of
//     its supersession register, with docs/implementation/capability-roadmap.md
//     under the root, the Build status table of the plan and the classes of
//     the package format inventory, which the roadmap rules read.
//   - The repository root, for the paths that evidence, a gap's contract
//     and a closed gap's acceptance test name, and for the phase headings of
//     docs/implementation/plan.md, the deviations register
//     docs/implementation/deviations.md, and every file the DV reference
//     walk reads.
//   - A guard's listed predicate (Validate): the rows its unmapped list
//     excuses from citing a gap.
//   - The package format inventory,
//     docs/implementation/package-format-inventory.json, and the client
//     recipes, docs/client-recipes/src/<type>.json, under the root: the
//     registered format and class pairs that rules F1 to F5, rules C1 to C7
//     and the formats sync read, and the recipes' limitation sentences.
//     Both are decoded leniently, since their tools own them.
//   - The API ledger, docs/research/api-reliability/operations.json, JFrog's
//     catalogue, api/oracle-inventory.json, and the parity baseline,
//     api/parity-baseline.json, under the root: the operations sync reads
//     all three.
//   - A jf binary (WalkJF), which it runs offline for its help pages, and
//     the committed command list sources/jf-commands.json (ReadJFCommands).
//   - The Terraform scenarios under deploy/artifactweave/terraform, whose
//     .tf files resolve a provider-resource row's evidence, and the
//     test/terraform checkers a row names.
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
//   - CheckDeviations: every register rule: the register against
//     deviations.json, the retired and skipped numbers, the dispositions of
//     capability-limiting rows, the DV references across the tree and the
//     drift of the register's generated table.
//   - CheckRoadmap: every roadmap rule: the row files' strict decoding and
//     canonical form, the CAP and SUP ID rules, each row's table, cells,
//     phases and types, the join of every gap to its row by roadmap_row, the
//     class rule and the drift of the roadmap's five generated tables.
//   - RenderPhaseGaps: docs/implementation/phase-gaps.md, one section per
//     phase P21 to P41 under the plan's title with the gaps it owns, written
//     and checked whenever the plan has a heading for every one of them.
//   - Check: Load, Validate with the caller's predicate, CheckDeviations,
//     CheckRoadmap and the drift of the committed Markdown, for the
//     command's -check.
//   - Generate: the directory rewritten, the Markdown written and the
//     register's and the roadmap's generated tables rewritten, for the
//     command without -check; nothing is written from a partial read.
//   - NextID: the next free gap ID of an area.
//   - Sync: the rows of one kind created and refreshed from that kind's
//     source (SyncFormats: the format-class rows; SyncOperations: the rows
//     of the specified and the oracle-only operations), for the command's
//     -sync.
//   - Row.Mapped and Inventory.Row: the one definition of a mapped row, and
//     the lookup the guards share.
//   - WalkJF, WriteJFCommands and JFCommandsDrift: the pinned jf's command
//     list walked from the binary, written, and compared with the committed
//     one by path; JFRowProblems: the jf rows of client-workflows.json
//     against the list and the feature files.
//   - ProviderOwnerProblems: the provider-level rows of
//     provider-resources.json against the registry's jfrog providers
//     (JFrogProviders, sources/jfrog-providers.json) and their phases.
//
// # Invariants
//
//   - Schema parity is not runtime readiness: a row states "schema" and
//     "runtime" apart, and only evidence that names an existing acceptance
//     scenario or TestAcc function makes a row delivered. A TestUnit
//     function counts only for a kind whose unit_evidence flag is on:
//     worker-action alone.
//   - A kind may limit an attribute to rows of some runtime values
//     (Kind.AttrRuntimes): a worker-action's phase is for an absent row, a
//     webhook-event's topic for a delivered or partial one.
//   - A kind may limit an attribute to some values (Kind.AttrValues): an
//     operation's origin is oracle or research.
//   - A research row is held by no spec, and a hand-off answer stands on
//     its evidence class: superseded names its replacement and
//     not-established its question on #216. The operations sync never
//     touches a research row and keeps a hand-off answer on a route no spec
//     declares.
//   - A gap has exactly one owning phase, and the plan has a heading for it,
//     and names the test that will close it: its acceptance anchor and
//     proves are never empty.
//   - The ledger is never evidence, for a row of any kind: it records what
//     the router mounts, not what it answers (API-01, #2394).
//   - Within an area the gap numbers are 0001 to N with no hole, so an ID
//     cannot be freed and reused inside the file. Deleting the highest and
//     reusing its number is visible only against the merge base (GRD-02).
//   - A guard's unmapped list, through listed, is the only way for a row to
//     lack the gap its runtime requires. No flag or comment relaxes a rule.
//   - A DV number is used once: live, retired or skipped, never two, and
//     every DV-NNN cited anywhere is live or retired. The reference walk
//     skips this package, whose tests build IDs that must not resolve.
//   - A capability-limiting deviation has an open gap or an evidenced
//     replacement; the deviation kind's rows are exactly its gaps.
//   - A registered format and class pair is delivered only on the evidence
//     of a native client using a repository of that class, in a file the
//     format's own guards watch (F5). Sync never changes a decision: it sets
//     runtime and evidence only on a row it creates, and never deletes one.
//   - A jf help page the walker cannot read is an error naming the path,
//     never an empty list, and the list is only ever written by the walk.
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
//   - https://github.com/weaveplatform/artifactweave/issues/2547
//   - https://github.com/weaveplatform/artifactweave/issues/2549
//   - https://github.com/weaveplatform/artifactweave/issues/2556
//   - https://github.com/weaveplatform/artifactweave/issues/2550
//   - https://github.com/weaveplatform/artifactweave/issues/2555
//   - https://github.com/weaveplatform/artifactweave/issues/2551
//   - https://github.com/weaveplatform/artifactweave/issues/2559
//   - https://github.com/weaveplatform/artifactweave/issues/2562
//
// # Status
//
// Implemented P20 (#2535, INV-01): the schema, the gap IDs and the checker.
// INV-09 (#2539) sets the worker-action and webhook-event kinds and adds
// their rows and EVENT gaps; the internal/workers and
// internal/notifications/core/delivery tests keep the rows equal to the
// action matrix and to the webhook model and topics. MAP-03 (#2540) adds
// deviations.json, the deviation kind and its DEV gaps, and the register
// rules. INV-05 (#2538) adds the format-class rows, rules F1 to F5, the
// client and recipe attributes and the formats sync. INV-06 (#2548) adds the
// client-workflow rows, one per publish and install cell and one per client
// limitation that is a gap, their CLIENT gaps, reviewed_limitations and
// rules C1 to C7. GRD-01 (#2544): Check
// takes the guards' listed predicate; the guards against other sources and
// the comparison with the merge base are internal/devtools/capabilityguard.
// INV-02a (#2547) adds the operation attributes, the rule that a gap's
// acceptance anchor and proves are not empty, the ledger resolver, the
// operations sync and the rows of every specified and oracle-only
// operation; Generate takes the listed predicate as Check does. INV-02b
// (#2549) adds the handler attribute and the rows of the routes no spec
// declares, which the operations sync creates as bindings to the spec
// operations they are a second chi pattern of, as refused or absent for
// the product prefixes, and otherwise for a reviewer to decide. INV-03
// (#2556) adds the refusal kind's status attribute, held to three digits
// (Kind.AttrForms), and the gaps of every stub and refusal. INV-04 (#2550)
// adds the parity sync, the operation and deviation attributes of a
// parity-exception row with their rules, and the gap of every entry of
// the parity baseline. INV-06b (#2555) adds the jf command walker, the
// committed command list, the jf/ subject form, jf_version and local_only,
// and a row or local_only entry for every command of the pinned jf.
// INV-07 (#2551) completes the provider-resource kind: the provider-level
// subject form, the checker, deprecated and resource attributes, the .tf
// evidence resolver, scenario files as acceptance paths, and a row for every
// name of the pinned providers and every unpinned jfrog provider.
// INV-10 (#2553) adds the research origin and the hand-off attributes with
// their rules, the rows of Distribution's operations outside the
// specification and of the format contracts five decisions handed to P20,
// and the two hand-written source files.
// INV-08 (#2552) sets the inert-field kind: its
// subject forms, the disposition, reader and evidence_class attributes,
// unit evidence and the kind file's reviewed_notes, with the rows of every
// repo.Config field and the FIELD gaps; TestUnitStoredOnlyNotesAreMapped
// holds the documents' stored-only notes to those rows. INV-08b (#2557)
// adds the descriptor subject forms, the source attribute, the limit of
// runtime refused to them and sources/descriptor-schema.json.
// API-01 (#2394) removes the ledger resolver: each served operation's row
// cites the test that holds its status rows, and an evidence path that is
// the ledger is a problem.
// MAP-01 (#2559) adds roadmap.json and supersessions.json, the CAP and SUP
// row IDs, the roadmap_row of every gap, and the roadmap rules that render
// the roadmap's five tables and join each gap to the row whose phases hold
// its own.
// MAP-05a (#2562) adds the generated page of each later phase's gaps.
// The other rows arrive with the other P20 tickets.
//
// # Testing
//
//   - TestUnitValidateAcceptsACompleteInventory: a complete inventory, with
//     the files the table accepts without owning and one listed row, has no
//     problem.
//   - TestUnitValidateRejects: one case for each rule of the schema, F1 to
//     F5 and C1 to C7 included.
//   - TestUnitClientWorkflowRules: a valid client-workflow file and the
//     faults of rules C2 to C7 the reject cases do not show.
//   - TestUnitJFCommandTreeWalks, TestUnitJFCommandsCheckReportsDrift: the
//     walker over a stub jf and its failures, and the drift by path.
//   - TestUnitEveryJFCommandHasARow: every command of the committed list has
//     one row or local_only entry, and its four faults.
//   - TestUnitProviderRowRules: a valid provider-resources file and the
//     faults the reject cases do not show.
//   - TestUnitProviderRowsFollowTheScenarios, TestUnitEveryJFrogProviderIsOwned,
//     TestUnitProviderNamesLeaveTheUnmappedList (external test package, as
//     they read capabilityguard): the committed provider rows against the
//     scenarios, the registry list and the client list.
//   - TestUnitClientCellsLeaveTheUnmappedList: the committed client list
//     holds no client-workflow key.
//   - TestUnitEveryRecipeLimitationIsReviewed: each recipe limitation
//     sentence is a row's limitation or a reviewed limitation.
//   - TestUnitFormatRulesReadTheirSources: the format rules without the
//     format inventory, with an unreadable source and with no recipe.
//   - TestUnitSyncFormatsDefaults, TestUnitSyncFormatsKeepsDecisions,
//     TestUnitSyncErrors: the sync's defaults, its second run, the decisions
//     and unregistered rows it keeps, and what it refuses to rewrite.
//   - TestUnitSyncOperations, TestUnitSyncOperationsKeepsDecisions,
//     TestUnitSyncOperationsSources, TestUnitSyncHandwrittenOperations,
//     TestUnitSyncParity: the operations sync's defaults and second run, the
//     decisions it keeps and the sources it refuses.
//   - TestUnitEvidenceRejectsLedgerPath: the ledger as evidence is a
//     problem for a row of any kind.
//   - TestUnitValidateReportsEveryProblem: every fault is reported, sorted.
//   - TestUnitRenderAndDrift: the Markdown's counts, schema-only line and
//     register, and Check's drift.
//   - TestUnitNextID: the next ID of a used, an empty and an unknown area.
//   - TestUnitCommittedInventoryIsValid: Check passes on the committed
//     inventory.
//   - TestUnitNoEventGapIsOwnedByAClosedPhase: no gap of a worker-action or
//     webhook-event row is owned by a phase the plan's Build status reports
//     done or qualified, a worker-action row's gap has the row's phase, and
//     the artifact_lifecycle gap is P28's.
//   - TestUnitDeviationRegisterAgrees, TestUnitDeviationReferencesResolve,
//     TestUnitDeviationLimitsHaveDisposition: the committed register and
//     classification agree, every DV reference resolves, and every
//     capability limit has a disposition, the roadmap's owned rows included.
//   - TestUnitDeviationCheckRejects, TestUnitDeviationRuleMessages,
//     TestUnitDeviationGenerate: each register mutation is rejected naming
//     its ID, each rule's message, and the rewrite of the generated table.
//   - TestUnitDistributionOperationSetIsMapped,
//     TestUnitDecisionHandoffsAreMapped, TestUnitNoDecisionHandsWorkToP20:
//     decision 0023's operation set and the five format hand-offs have rows
//     and gaps, and the six records hand no work to P20.
//   - TestUnitRoadmapRowsHaveStableIDs, TestUnitRoadmapTablesGenerated,
//     TestUnitRoadmapCheckRejectsDrift, TestUnitRoadmapRuleMessages: the
//     committed rows' IDs and phases, the committed tables against their
//     rendering, six mutations refused by ID, and each rule's other faults.
//   - TestUnitRenderPhaseGaps, TestUnitCheckPhaseGapsDrift,
//     TestUnitCommittedPhaseGapsGenerated: the page's sections and tables,
//     its drift, and the committed page against its rendering.
//   - TestUnitMappedAndRow, TestUnitKindTable, TestUnitEvidenceForms,
//     TestUnitLoadProblems, TestUnitGenerate: the shared definitions, the
//     kind table's patterns, the other evidence and read failures, and the
//     rewrite.
package capabilityinventory
