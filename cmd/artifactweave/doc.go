// Command artifactweave is the registry server and its operator commands:
// serve, migrate, config, keys, mail and version, plus the hidden
// worker-host helper the server starts to run workers.
//
// # Role
//
// Command, outside the modules. It stays a thin cobra shim: flags are parsed
// here and everything else lives in internal/ so it can be tested without a
// process.
//
// # Inputs
//
//   - Configuration from the file that --config names, the environment and
//     the flags, with flag over environment over file; internal/app/config
//     rejects unknown keys. Secrets have no flags, so they stay out of shell
//     history.
//   - The subcommand and its arguments: serve; migrate up, down and version,
//     which --module limits to one module's migration stream; config
//     validate and apply; keys rotate; mail test with its recipient;
//     version; worker-host, which takes no arguments and reads no
//     configuration, only frames on its standard input.
//   - The version, commit and build date stamped into
//     internal/platform/buildinfo at link time (the -X flags in the Makefile
//     and the release build).
//
// # Outputs
//
//   - The running server, schema migrations, a validated or applied
//     configuration descriptor, a rotated master key and a sent test mail,
//     each done by internal/app.
//   - Logs through log/slog in the configured level and format. A failed
//     command prints "error: " and the error on standard error and exits 1.
//   - worker-host runs workers/adapters/sandbox/host.Main and exits with
//     its code: 3 after a protocol error, 4 at a script's hard memory limit
//     (decision 0026, Execution hosts).
//
// # References
//
//   - Decision 0009: docs/research/decisions/0009-configuration-as-code.md.
//   - Decision 0017: docs/research/decisions/0017-sealed-columns-and-master-key.md.
//   - docs/operations/configuration-reference.md.
//   - Decision 0026: docs/research/decisions/0026-workers-runtime.md.
//   - Plan: docs/implementation/plan.md#p0-foundations, #p2-stores,
//     #p3-repositories-generic-artifacts-cli-aql-shape and #p17-workers.
//
// # Status
//
// Implemented P0 (serve, config validate and version), P2 (migrate and keys
// rotate), P3 (config apply), P12 (mail test, issue 1831) and P17 (the hidden
// worker-host, issue 2248). P18 adds the outbound TLS CRL and issuer file flags.
package main
