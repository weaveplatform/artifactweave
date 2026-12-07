// Package sandbox compiles worker TypeScript into programs goja runs and
// defines the pipe protocol of the worker-host helpers that run them; the
// pool, one execution per helper, will be the protocol's parent side.
//
// # Role
//
// workers module, adapter layer. Transpiler implements the Compiler port that
// workers/core/port declares, with esbuild's Go API. The planned pool will
// implement the Sandbox port. Core never imports esbuild (decision 0044).
//
// # Inputs
//
//   - For Transpiler.Compile, a worker's plain TypeScript source (a base64:
//     sourceCode is decoded by the caller) and, through NewTranspiler, the
//     source limit in characters.
//   - Planned: executions from workers/core, each with its compiled program,
//     payload and limits (target layout, lines 688-693).
//
// # Outputs
//
//   - transpile.go: Transpiler, NewTranspiler and Compile, which returns a
//     model.Program whose JS evaluates to the module's exports, or
//     model.CompileErrors.
//   - protocol.go: the frames the server and a worker-host helper exchange
//     over the helper's standard input and output, which both sides import
//     (the helper is subpackage host). WriteFrame and ReadFrame frame each
//     message as a 4-byte big-endian length and a JSON object with a type,
//     at most MaxFrame (8 MiB); the server sends Load, Run, Reply and
//     Shutdown, the helper Ready, NeedProgram, Call, Breach and Result.
//     ExitProtocol (3) and ExitMemory (4) are the exit codes of a helper
//     that ends without a Result.
//   - codes.go: the WORKER_* error codes and ErrorFor, which gives each
//     JFrog's fixed message (api/src/worker/paths-workers.yaml).
//   - Planned (target layout, lines 689-691): pool.go, the helper process
//     pool, one execution per helper (RT-03).
//
// Each execution's result comes back over the pipe. A looping or
// over-allocating worker is stopped by its limits in the helper (package
// host) while the server's heap is unaffected (decision 0026; plan P17, exit
// criteria).
//
// # Invariants
//
//   - A source compiles on save or not at all: a source that would fail to
//     parse on goja is refused with a compile error, never stored. The feature
//     matrix in testdata/features proves each supported feature runs and each
//     refused one fails at compile time.
//   - The program targets ES2022 with two features goja lacks marked
//     unsupported: async generators, which esbuild lowers, and the regular
//     expression d flag, which esbuild reports. The program runs in strict
//     mode, as the author's module would, and supplies the Symbol.dispose
//     and Symbol.asyncDispose that esbuild's lowering of `using` needs.
//   - Any import is refused, including import type, export … from, import()
//     and require(); the word import in a string or comment is not.
//   - A Program's Hash is the lowercase hex SHA-256 of the source as passed.
//     Programs are cached by it in a 256-entry LRU, so the same source is
//     transpiled once per process and always yields the same bytes.
//   - Compile error positions are in the author's source: 1-based lines and
//     1-based columns in characters.
//
// # References
//
//   - Decision 0026: docs/research/decisions/0026-workers-runtime.md,
//     Compilation, Execution hosts, Limits and Constraints.
//   - Authoring guide and feature table: docs/operations/workers.md,
//     "Authoring workers".
//   - Target layout:
//     docs/research/architecture-options/5-modular-monolith.md, "Workers
//     (P17), a roadmap domain end to end", lines 688-693.
//   - Plan: docs/implementation/plan.md#p17-workers.
//   - Context map: the workers row, restated in the module root's doc.go;
//     https://github.com/weaveplatform/artifactweave/issues/958 holds the
//     map.
//   - Decision 0044:
//     docs/research/decisions/0044-modular-monolith-migration.md,
//     "Placeholders".
//   - https://github.com/weaveplatform/artifactweave/issues/2246 (RT-01)
//     and https://github.com/weaveplatform/artifactweave/issues/2248
//     (RT-02).
//
// # Status
//
// Partly implemented P17: the transpiler (RT-01), and the pipe protocol and
// error codes (RT-02), whose helper side is package host. The helper pool
// arrives with RT-03.
//
// # Testing
//
//   - transpile_test.go: TestUnitTranspileCompilesTypeScript,
//     TestUnitTranspileRefusesImports, TestUnitTranspileSourceLimit,
//     TestUnitTranspileCompileErrorPosition,
//     TestUnitTranspileRequiresDefaultExport, TestUnitTranspileCacheByHash
//     and TestUnitTranspileCacheEvictsLeastRecentlyUsed.
//   - TestUnitTranspileFeatureMatrix compiles every testdata/features/*.ts
//     fixture and runs it on goja (goja.New and RunProgram) against its
//     expected value or compile error;
//     TestUnitAuthoringGuideMatchesFeatureMatrix checks the authoring
//     guide's table against the fixtures.
//   - protocol_test.go: TestUnitProtocolFramesRoundTrip (every frame type
//     over io.Pipe), TestUnitProtocolFrameLayout,
//     TestUnitProtocolRefusesOversizedFrame,
//     TestUnitProtocolRefusesMalformedFrames,
//     TestUnitProtocolWriteErrors and TestUnitErrorForGivesJFrogMessages.
package sandbox
