// Package capabilityguard holds the guards that compare the capability
// inventory with what the repository does: every place where artifactweave
// answers "not here" needs an inventory row that says who owns it.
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
//     gone and has no row, must be removed.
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
//   - https://github.com/weaveplatform/artifactweave/issues/2544
//
// # Status
//
// Implemented P20 (#2544, GRD-01): the gap guard, the unmapped lists and the
// comparison with the merge base. The change guard (GRD-02) and the client
// guard (GRD-03) join this package.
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
package capabilityguard
