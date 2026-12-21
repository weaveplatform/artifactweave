// Package capabilityguard holds the guards that compare the capability
// inventory with what the repository does and with its own previous state:
// every place where artifactweave answers "not here" needs an inventory row
// that says who owns it, and a change that could make a capability disappear
// needs a committed record.
//
// # Role
//
// devtools layer: the guard library behind tools/capabilityinventory, which
// the Select CI tests job of the quality gate runs with -check on every pull
// request; never linked into the server binary. It imports the inventory
// library internal/devtools/capabilityinventory and the standard library, and
// no module or internal/app. It is static: it starts no server and no
// container, and behaves the same on every OS.
//
// # Inputs
//
//   - The API ledger, docs/research/api-reliability/operations.json: the
//     routes whose state begins "stub", and the routes of the two handlers of
//     the products artifactweave does not implement.
//   - The parity baseline, api/parity-baseline.json: its missing keys and the
//     findings of its divergent keys. Only keys and finding strings are read,
//     never the oracle's cache.
//   - Hand-written production Go source under cmd/, internal/ and pkg/, parsed
//     and not built: tests, *.gen.go, internal/platform/gen, internal/devtools
//     and testdata are left out.
//   - The decoded inventory (capabilityinventory.Inventory).
//   - The unmapped lists of the inventory directory, unmapped-<name>.json for
//     each name of ListNames, at the head and, for Growth, at the merge base.
//   - The provider name list sources/provider-schema.json of the inventory
//     directory, the .tf files under deploy/artifactweave/terraform, the
//     package format inventory and the client recipes, for the client guard;
//     and the output of terraform providers schema -json, for the reducer.
//   - The change log of the inventory directory, changes.json, at the head
//     and at the merge base, and the inventory at the merge base.
//
// # Outputs
//
//   - GapItems: the live set of the gap guard, one Item for each stub,
//     product refusal, product absence, missing route, parity exception and
//     refusal site.
//   - Check: every problem of the gap guard, in the inventory's Problem form
//     and order.
//   - Unmapped: the keys of the items with no mapped row, the content of a
//     list.
//   - Listed: the predicate capabilityinventory.Validate takes.
//   - ReadLists, ParseList, WriteList and ListFile: the lists read strictly
//     and written in canonical form.
//   - Growth: a problem for each key a list gained against the merge base.
//   - ReadChanges and ParseChanges: the change log decoded strictly, with
//     the problems of its form.
//   - ChangeProblems: the problems of the head against the merge base: an
//     edited log, a deleted gap, a change with no record, a new record that
//     explains nothing or names evidence that does not exist.
//   - CheckChanges: the two together, as the command calls them.
//   - ReadClientSources, ClientItems and CheckClients: the client guard's
//     sources, its live set (provider resources, provider data sources and
//     client operations) and its problems.
//   - ReduceProviderSchema, ReadProviderSchema, WriteProviderSchema,
//     ProviderSchemaDrift and DeclaredTypes: the name list reduced from the
//     providers' schema, read strictly, written, compared, and the types the
//     scenarios declare.
//   - BaseMode: whether -base asks for the comparisons with the base, and the
//     notice to print when it does not.
//
// # Invariants
//
//   - The guard trusts the ledger. That is safe because
//     TestAccAPIReliabilityLedger fails when the file differs from the router
//     or when a spec's x-tier: stub disagrees with what is served, and any
//     change under internal/app or api/ selects the full profile, which runs
//     it. So the guard reads neither x-tier nor the generated
//     unimplemented.gen.go, where every operation looks like a stub, and
//     starts no router.
//   - An item is mapped only by a row that capabilityinventory.Row.Mapped
//     accepts: it cites an open gap, or is delivered or binding. A row that
//     merely exists is not enough.
//   - An unmapped list only shrinks: a key is never added after the pull
//     request that registers the list, and a key whose item is mapped, or is
//     gone and has no row, must be removed. A key whose item the merge base
//     itself derives unmapped is not added by the pull request: it catches
//     up a list that was stale at the base, and Growth accepts it.
//   - A gap is never deleted and its ID never reused: no record excuses a
//     gap the head lacks, and a gap whose phase or acceptance test changed
//     needs a record, which is what a reused number looks like.
//   - The change log is append-only, and a record is checked against its
//     change and its evidence only in the pull request that adds it.
//   - The name list holds names, versions and a deprecation flag only; the
//     providers' schema is read as data and never committed.
//   - A provider resource is delivered only when a scenario applies it, and a
//     client operation only when its recipe claims it for that class. Publish
//     to a remote repository is the one cell excluded by rule.
//   - A refusal subject names a function, not a line, so reformatting or a
//     second 501 in the same function changes nothing; renaming the function
//     reports the old row and the new function.
//   - Keys hold spaces, braces and colons and are compared as exact strings.
//
// # References
//
//   - docs/testing/ci.md, "Capability inventory guards".
//   - docs/implementation/capability-inventory/README.md, "Unmapped lists".
//   - Decision 0042:
//     docs/research/decisions/0042-capability-scope-and-supersession.md.
//   - docs/implementation/capability-inventory/README.md, "Changing a row or
//     a gap: when a change record is required".
//   - https://github.com/weaveplatform/artifactweave/issues/2544
//   - https://github.com/weaveplatform/artifactweave/issues/2545
//   - https://github.com/weaveplatform/artifactweave/issues/2546
//
// # Status
//
// Implemented P20 (#2544, GRD-01): the gap guard, the unmapped lists and the
// comparison with the merge base. P20 (#2545, GRD-02): the change guard and
// the change log. P20 (#2546, GRD-03): the client guard and the provider name
// list. P20 (#2549, INV-02b): a stub item whose route is the second chi
// pattern of a stub spec operation accepts a binding row. P20 (#2556,
// INV-03): notRefusals names the four functions that read or build an
// upstream's 501.
//
// # Testing
//
//   - TestUnitGapItemsReadEverySource: the six item kinds from fixtures, and
//     what the refusal detector leaves out.
//   - TestUnitGapGuardRejects: one case for each rule of the gap guard.
//   - TestUnitGapGuardPassesOnTheRepository: the committed inventory and list
//     pass, the live set holds every stub of the ledger, and every entry of
//     the exclusion table matches a function the detector reports.
//   - TestUnitUnmappedListsMayOnlyShrink, TestUnitUnmappedListForm: growth
//     against the base, unregistered lists, and the strict list form.
//   - TestUnitBaseMode: the three values of -base.
//   - TestUnitChangeGuardRequiresARecord,
//     TestUnitChangeGuardNeverAcceptsADeletedGap,
//     TestUnitChangeGuardAllowsSelfExplainingChanges: the six changes that
//     need a record, the one no record excuses, and the ones that need none.
//   - TestUnitChangeRecordsHaveAValidForm, TestUnitChangeRecordsAreAppendOnly,
//     TestUnitChangeGuardChecksNewRecordsOnly: the log's form, its history
//     and which records are held to a change.
//   - TestUnitProviderSchemaReduces, TestUnitProviderSchemaFileIsStrict,
//     TestUnitProviderSchemaDrift, TestUnitDeclaredTypes: the name list from
//     a fixture schema, its strict form, its drift, and the scenarios' types.
//   - TestUnitClientItemsReadEverySource, TestUnitClientGuardRejects,
//     TestUnitClientGuardPassesOnTheRepository: the client guard's items,
//     one case for each rule, and the committed sources and list.
//   - TestUnitChangeGuardSkipsWithoutABase,
//     TestUnitChangeGuardPassesOnTheRepository: the form check alone without
//     a base, and the committed log.
package capabilityguard
