// Package sandbox compiles worker TypeScript into programs goja runs,
// defines the pipe protocol of the worker-host helpers that run them, and
// runs executions on a pool of those helpers, one execution per helper.
//
// # Role
//
// workers module, adapter layer. Transpiler implements the Compiler port that
// workers/core/port declares, with esbuild's Go API. Pool implements the
// Sandbox port with worker-host processes. Core never imports esbuild or
// os/exec (decision 0044).
//
// # Inputs
//
//   - For Transpiler.Compile, a worker's plain TypeScript source (a base64:
//     sourceCode is decoded by the caller) and, through NewTranspiler, the
//     source limit in characters.
//   - For Pool.Run, an execution: its compiled program, its
//     model.RunInput and the port.ContextServices that answer its context
//     calls. NewPool takes the workers.* limits as PoolOptions, which
//     internal/app maps from the configuration.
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
//   - pool.go: Pool, NewPool and PoolOptions. Run returns a
//     model.RunOutput, a failed execution as an error code with JFrog's
//     message; SetActive starts or drains the helpers; Ready reports a
//     closing pool or failing starts; Close drains, kills and reaps.
//
// Each execution's result comes back over the pipe. A looping or
// over-allocating worker is stopped by its limits in the helper (package
// host) while the server's heap is unaffected (decision 0026; plan P17, exit
// criteria); the pool kills a helper that does not stop.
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
//   - The pool runs at most PoolOptions.Hosts helpers (min(4, GOMAXPROCS)
//     by default), each started with an empty environment (SYSTEMROOT kept
//     on Windows), an empty temporary working directory and its standard
//     error copied to the log at debug, up to 64 KiB. A helper is usable
//     after its ready frame; one that sends none within 10 s is killed, and
//     three failed starts in a row fail the queued executions with
//     WORKER_KILLED and stop starts until the next Run or SetActive(true).
//   - Admission is first in, first out. Data over PayloadLimit (100 KiB)
//     fails with WORKER_PAYLOAD_TOO_LARGE before any helper is used, a
//     result value over it the same way; a wait over QueueTimeout (30 s)
//     fails with WORKER_QUEUE_TIMEOUT. The Timeout (20 s) starts on the
//     helper: queue time is not counted [I].
//   - A program is loaded once per helper; NeedProgram is answered with one
//     Load and the Run again. Up to eight context calls per execution run
//     with its context. Each additional call receives a capacity error. A
//     reply past the deadline or over MaxFrame carries an error.
//   - The pool kills a helper that sends no result within 100 ms of a
//     breach (the breach's code) or of the deadline
//     (WORKER_EXECUTION_TIMEOUT); exit code 4 fails the execution with
//     WORKER_MEMORY_LIMIT and any other end with WORKER_KILLED. Each kill or
//     exit starts a replacement, and a helper is replaced after
//     RecycleAfter (1000) executions once it is idle.
//   - After Close, Run fails with WORKER_KILLED and "Worker pool rejected
//     the task as it is in closing state" [I]; no helper outlives Close.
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
//   - https://github.com/weaveplatform/artifactweave/issues/2246 (RT-01),
//     https://github.com/weaveplatform/artifactweave/issues/2248 (RT-02)
//     and https://github.com/weaveplatform/artifactweave/issues/2250
//     (RT-03); the [I] items are logged on
//     https://github.com/weaveplatform/artifactweave/issues/216.
//   - Research 17: docs/research/17-undocumented-shapes.md, line 327 (the
//     closing-state message).
//
// # Status
//
// Implemented P17: the transpiler (RT-01), the pipe protocol and error
// codes (RT-02), whose helper side is package host, and the helper pool
// (RT-03). The context services the pool calls arrive with RT-04. EXE-01
// (#2253) moved the error codes to core/model, which these names alias, and
// bounds a run's wait for a helper by RunInput.QueueDeadline. P18 SEC-12
// checks each helper message's execution and order before dispatch.
// SEC-15 (#2412) bounds outstanding server-side context calls per execution.
// SEC-11 (#2408) applies file and network confinement before a helper can
// receive a program.
// TestUnitHelperProcessConfinement and TestUnitHelperConfinesBeforeStart
// exercise normal execution, file access, direct networking and failed setup.
// SEC-02 distinguishes a truncated frame body from an orderly end of the pipe.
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
//     TestUnitHelperMessageLifecycle,
//     TestUnitProtocolWriteErrors and TestUnitErrorForGivesJFrogMessages.
//   - pool_test.go runs real helpers, the test binary re-executed by a
//     TestMain branch on ARTIFACTWEAVE_TEST_WORKER_HOST (host.Main, or a
//     scripted helper for what a real one never does):
//     TestUnitPoolConcurrencyAndQueueTimeout, TestUnitPoolPayloadLimits,
//     TestUnitPoolServerHeapUnaffected, TestUnitPoolKillsAfterBreach,
//     TestUnitPoolReplacesExitedHelper, TestUnitPoolRecycle,
//     TestUnitPoolLoadsProgramOnce, TestUnitPoolCloseDrainsAndReaps,
//     TestUnitPoolEmptiesEnvironment, TestUnitPoolAnswersContextCalls,
//     TestUnitWorkerContextCallBound, TestUnitWorkerContextCallCapacityRecovery,
//     TestUnitPoolStartFailures, TestUnitPoolContextCancelled,
//     TestUnitPoolHelperFaults, TestUnitPoolMessageFaultRecovery,
//     TestUnitPoolConcurrentContextCalls, TestUnitPoolResultCarriesLogs and
//     TestUnitPoolSetActive. The unit matrix runs them on Linux, macOS and
//     Windows, so starting, killing and reaping are proven on each.
package sandbox
