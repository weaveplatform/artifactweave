// Command capabilityinventory checks the capability inventory, rewrites it in
// canonical form and generates the reviewable gap register from it.
//
// # Role
//
// Command, with the repository tooling under tools/: not part of the server
// binary. The work is internal/devtools/capabilityinventory. The Select CI
// tests job of the quality gate runs it with -check on every pull request,
// whatever profile the job selects; make capability-inventory runs it
// without.
//
// # Inputs
//
//   - The inventory directory, docs/implementation/capability-inventory by
//     default (-dir): the gap register gaps.json and one row file per kind.
//   - The repository root, . by default (-root), which the paths in the
//     inventory and docs/implementation/plan.md are resolved against.
//   - -next <AREA>, to ask for the next free gap ID of an area.
//
// # Outputs
//
//   - Without -check or -next: the JSON files of the directory rewritten in
//     canonical form and the Markdown, docs/implementation/capability-gaps.md
//     by default (-output); then the inventory's problems, if any.
//   - With -check: nothing is written; one problem per line on standard
//     error and exit status 1 when the inventory breaks a rule of its schema,
//     a file is not in canonical form or the committed Markdown differs.
//   - With -next: the next free ID of the area on standard output, such as
//     GAP-ACC-0001.
//
// # References
//
//   - docs/implementation/capability-inventory/README.md, the schema
//     reference.
//   - Decision 0042:
//     docs/research/decisions/0042-capability-scope-and-supersession.md.
//   - https://github.com/weaveplatform/artifactweave/issues/2535
//
// # Status
//
// Implemented P20 (#2535, INV-01). The check is strict: it accepts no row
// without the gap its runtime requires. The guards against the router, the
// specs and the client fixtures, and their unmapped lists, join the same
// command with GRD-01 and GRD-03.
package main
