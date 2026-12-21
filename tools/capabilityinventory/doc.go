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
//   - -sync <KIND>, to create and refresh the rows of a kind from its source:
//     formats reads docs/implementation/package-format-inventory.json and
//     the client recipes under the root; operations reads the API ledger,
//     api/oracle-inventory.json and api/parity-baseline.json.
//   - With -check: the unmapped lists of the directory, the API ledger, the
//     parity baseline and the production Go source under the root, which the
//     guards of internal/devtools/capabilityguard read; the change log
//     changes.json; and -base <commit>, the commit whose inventory, change
//     log and lists the head's are compared with, read through git show. An
//     empty or absent -base skips only those comparisons.
//   - -write-unmapped <LIST>, to rewrite an unmapped list: gaps or clients.
//   - -provider-schema <FILE> with -provider-versions
//     artifactory=<v>,platform=<v>,project=<v>: the output of terraform
//     providers schema -json for the pinned providers, which
//     test/terraform/run.sh passes. A mode of its own; it takes no -base.
//   - -jf-commands <PATH>: the jf binary to walk, which the acceptance job's
//     step "JFrog CLI command inventory" passes as $ARTIFACTWEAVE_JF_BIN. A
//     mode of its own; it takes no -base.
//
// # Outputs
//
//   - Without -check or -next: the JSON files of the directory rewritten in
//     canonical form and the Markdown, docs/implementation/capability-gaps.md
//     by default (-output), with the generated tables of the deviations
//     register and the capability roadmap under the root; then the
//     inventory's problems, if any.
//   - With -check: nothing is written; one problem per line on standard
//     error and exit status 1 when the inventory breaks a rule of its schema,
//     a file is not in canonical form, the committed Markdown or a generated
//     table of the register or the roadmap differs, a
//     guard finds an item with no mapped row and no list key, a row
//     contradicts its source, a list key is stale, a change record has an
//     invalid form or, against -base, a list grew, a gap was deleted, a
//     change that needs a record has none or the change log was edited.
//     Without a commit to compare with, one line says the comparisons with
//     the base were skipped.
//   - With -provider-schema: sources/provider-schema.json under the root
//     rewritten as the providers' resource and data source names; with
//     -check nothing is written and a list that differs is a problem with
//     its diff. No inventory rule and no guard runs.
//   - With -jf-commands: sources/jf-commands.json in the directory rewritten
//     as the binary's command paths and aliases; with -check nothing is
//     written and each path that is new, gone or has other aliases is a
//     problem, with how to regenerate. No inventory rule and no guard runs.
//   - With -write-unmapped: unmapped-<LIST>.json rewritten in canonical form
//     as the items with no mapped row. It is for the pull request that
//     introduces or shrinks a list; CI never passes it.
//   - With -next: the next free ID of the area on standard output, such as
//     GAP-ACC-0001.
//   - With -sync: the kind's file and the rest of the directory rewritten in
//     canonical form, and nothing checked; make capability-inventory-sync
//     runs the command without flags next.
//
// # References
//
//   - docs/implementation/capability-inventory/README.md, the schema
//     reference.
//   - Decision 0042:
//     docs/research/decisions/0042-capability-scope-and-supersession.md.
//   - https://github.com/weaveplatform/artifactweave/issues/2535
//   - https://github.com/weaveplatform/artifactweave/issues/2538
//   - https://github.com/weaveplatform/artifactweave/issues/2544
//   - https://github.com/weaveplatform/artifactweave/issues/2545
//   - https://github.com/weaveplatform/artifactweave/issues/2546
//   - https://github.com/weaveplatform/artifactweave/issues/2547
//   - https://github.com/weaveplatform/artifactweave/issues/2555
//   - docs/testing/ci.md, "Capability inventory guards".
//
// # Status
//
// Implemented P20 (#2535, INV-01; #2538, INV-05 adds -sync formats and
// rules F1 to F5; #2544, GRD-01 adds the gap guard, -base and
// -write-unmapped; #2545, GRD-02 adds the change guard; #2546, GRD-03 adds
// the client guard and -provider-schema; #2547, INV-02a adds -sync
// operations and gives the rewrite the guards' lists as -check has them;
// #2555, INV-06b adds -jf-commands). A
// row may lack the gap its runtime requires only while a guard's unmapped
// list names it.
package main
