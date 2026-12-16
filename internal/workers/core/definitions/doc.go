// Package definitions saves, reads, lists and deletes worker definitions:
// the logic behind the Workers API's seven worker operations.
//
// # Role
//
// workers module, core layer. adapters/http maps the v1 and v2 requests to
// Save and the reads to Definition; EXE-03 (schedules) and EXE-01 (caches)
// register Observers.
//
// # Inputs
//
//   - A Save, with nil for each field the request did not send; a key and
//     the projectKey query for Get and Delete; an action and the projectKey
//     query for List.
//   - The caller's principal and access Decider in the context.
//   - Deps: the workers Store, a port.Compiler, accessapi.Projects to check
//     a project exists, and a clock.
//
// # Outputs
//
//   - Service with Create, Update, Get, List and Delete, and Observe, which
//     registers an Observer for committed changes.
//   - Definition: a stored worker with its properties and its secrets'
//     keys, never their values.
//   - Errors: refusals matching model.ErrInvalidWorker (400) whose message
//     names the field, kernel.ErrConflict for a key that exists (400 on the
//     wire, as the spec says), kernel.ErrNotFound, and the typed 401 and
//     403.
//
// # Invariants
//
//   - The caller is authorised before anything is read: platform
//     administrators may manage definitions in any project and project
//     administrators may manage definitions only with
//     the project named (the body's projectKey on a save, the query's on a
//     read or delete), and only on that project's workers. A worker outside
//     the project named answers not found (baseline rule 12). A source change
//     also requires full execution scope and, for a project administrator,
//     the recorded creator; any platform administrator may change it, as
//     7.x's Update Worker asks only for Platform Admin (#2505).
//   - The action must be in the catalogue, an alias included; it is stored
//     as sent. The filter follows the action's filterType and
//     mandatoryFilter (baseline rule 6), the mandatory member being required
//     only while the worker is enabled. A schedule is a five-field cron in
//     an IANA timezone, UTC when none is sent.
//   - Every save of a source compiles it, a base64: source decoded first,
//     before the transaction; a source that does not compile is refused
//     with the compiler's message and nothing is stored. The source is
//     stored as sent, so a read returns it byte for byte.
//   - A save writes the row, its secrets and its properties in one
//     transaction; secret values go only through PutSecret, which seals
//     them, and no error names one. Secrets and properties merge in the
//     order sent.
//   - Observers run after the change commits, outside its transaction.
//
// # References
//
//   - Decision 0026, Compilation and Secrets:
//     docs/research/decisions/0026-workers-runtime.md.
//   - Decision 0017: docs/research/decisions/0017-sealed-columns-and-master-key.md.
//   - Research 17, Worker definition: docs/research/17-undocumented-shapes.md.
//   - Spec: api/src/worker/paths-workers.yaml.
//   - Pinned client: jfrog-cli-platform-services b4948e3a2cb1,
//     commands/deploy_cmd.go, commands/common/cmd_commons.go
//     (PrepareSecretsUpdate) and commands/common/manifest.go.
//   - https://github.com/weaveplatform/artifactweave/issues/2249 (API-03).
//
// # Status
//
// P18 OBS-06 forgets a worker's last peak heap after a deletion commits.
//
// Implemented P17 (API-03). EXE-01 (#2253) exported PlainSource, so the
// engine decodes a test's base64 code as a save does. #2301 needs no code
// here: the catalogue made BEFORE_REPO_CREATE's repository filter
// mandatory, so the filter rule above refuses an enabled one without it.
//
// SEC-14 restricted source changes to the recorded creator acting with full
// execution scope; #2505 lets any platform administrator change them too.
//
// # Testing
//
// definitions_test.go, over the in-memory store with a fake compiler: every
// validation rule, the merge of secrets and properties, the alias stored as
// sent, project authorisation, and observers called only after a commit.
package definitions
