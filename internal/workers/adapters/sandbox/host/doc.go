// Package host is the helper-process side of the sandbox: it runs worker
// programs in fresh goja runtimes under JFrog's per-execution limits.
//
// # Role
//
// workers module, adapter layer. The hidden worker-host subcommand of
// cmd/artifactweave calls its Main, so a script runs in a helper process and
// never in the server (target layout, "Workers (P17), a roadmap domain end to
// end"). The parent side of the pipe, the pool, is RT-03's.
//
// # Inputs
//
//   - Frames from the server on standard input, in the protocol of
//     sandbox/protocol.go: load (a compiled program, cached by hash in a
//     64-entry LRU), run (one execution with its limits and context), reply
//     (the answer to a context call) and shutdown.
//   - Nothing else: a helper reads no configuration file and no
//     environment, because every run frame carries its limits, so it holds
//     no master key or database credentials (threat model, workers sandbox).
//
// # Outputs
//
//   - Frames to the server on standard output: ready once at start,
//     need_program for a run of a program it does not hold, call for a
//     context service, breach when a limit interrupts the script, and one
//     result per execution with the value as JSON, the console logs, the
//     error code and message, the CPU time and the peak live-heap growth.
//   - The exit code: 0 after shutdown or the end of input,
//     sandbox.ExitProtocol (3) after a frame it cannot accept, and
//     sandbox.ExitMemory (4), with one line on standard error and no
//     result, when a script's live heap reaches its baseline plus twice the
//     memory limit.
//
// # Invariants
//
//   - One execution at a time, each in a new goja runtime with goja's
//     built-ins, module, exports and console only: require, setTimeout,
//     setInterval, process and every other Node global stay undefined, and
//     nothing a script sets survives its execution. Only compiled programs
//     are kept.
//   - The default export is called with (context, data) and its promise is
//     awaited on a minimal event loop: one goroutine owns the runtime, and
//     host operations settle their promises through its job queue.
//   - The context object is JFrog's PlatformContext (RT-04): baseUrl,
//     wait, getRemainingExecutionTime, state, crypto and properties are
//     answered in the helper; platformToken (a getter), secrets.get,
//     clients.platformHttp and clients.axios send call frames the server's
//     core/runctx answers, so the helper makes no network call itself.
//     platformHttp rejects a status of 400 or more with {message, status};
//     axios rejects outside 2xx (or what validateStatus refuses) with an
//     AxiosError carrying response, and its *AndForget calls are not
//     counted as pending. state.set holds the state to
//     model.ValidateWorkerState's limits and throws past them; the whole
//     state goes back as the result's StagedState. crypto hashes and HMACs
//     with sha256 or sha512 and draws 1 to 4,096 random bytes, hex or
//     base64, with JFrog's error texts.
//   - Each contiguous run of JavaScript (the first call and each
//     continuation after an await) is interrupted past the call timeout
//     [I]; the whole execution, awaits included, past the deadline. Both
//     fail with WORKER_EXECUTION_TIMEOUT.
//   - A watchdog samples process CPU time (getrusage on Unix,
//     GetProcessTimes on Windows) and heap every 10 ms: CPU over the limit
//     fails with WORKER_CPU_LIMIT; heap over the cap triggers a collection,
//     and only live growth over it, less what was allocated while the
//     collection ran, fails with WORKER_MEMORY_LIMIT, so garbage a script
//     drops is not counted. A final check at the end of the run catches
//     what the samples missed. Stopped timers drop their functions, so
//     nothing of an execution outlives it into the next one's baseline.
//   - The JavaScript stack is bounded at maxStackFrames (1,000) frames; past
//     it a script fails with WORKER_SCRIPT_ERROR and V8's "Maximum call
//     stack size exceeded" [I]. Uncaught exceptions and rejections are
//     WORKER_SCRIPT_ERROR with the error's message, the stack logged when
//     debug is set; a promise that settles while a wait or call it started
//     is outstanding is WORKER_FLOATING_PROMISE.
//   - Console output is captured with its level, up to 100 KiB of messages;
//     one "log truncated" entry marks the cut [I].
//   - Error messages come from sandbox.ErrorFor, so each code carries
//     JFrog's own text.
//
// # References
//
//   - Decision 0026: docs/research/decisions/0026-workers-runtime.md,
//     Execution hosts and Limits.
//   - Target layout:
//     docs/research/architecture-options/5-modular-monolith.md, "Workers
//     (P17), a roadmap domain end to end".
//   - Plan: docs/implementation/plan.md#p17-workers.
//   - Context map: the workers row, restated in the module root's doc.go;
//     https://github.com/weaveplatform/artifactweave/issues/958 holds the
//     map.
//   - Decision 0044:
//     docs/research/decisions/0044-modular-monolith-migration.md,
//     "Placeholders".
//   - https://github.com/weaveplatform/artifactweave/issues/2248 (RT-02);
//     the [I] items are logged on
//     https://github.com/weaveplatform/artifactweave/issues/216.
//
// # Status
//
// Implemented P17: the helper, its event loop, console capture and the
// limits (RT-02); the context members (RT-04, #2251). The pool that starts
// helpers is RT-03's. P18 SEC-12 orders context calls and the first limit
// breach on the helper's output pipe (TestUnitHostContextCallAtBreach).
//
// # Testing
//
//   - host_test.go runs the helper in-process over pipes:
//     TestUnitHostRunsDefaultExport, TestUnitHostReady,
//     TestUnitHostFreshRuntimePerExecution, TestUnitHostConsoleCapture,
//     TestUnitHostScriptErrors, TestUnitHostFloatingPromise,
//     TestUnitHostCallDepth, TestUnitHostNoNodeGlobals,
//     TestUnitHostContextCalls (with a test-only echo service),
//     TestUnitHostBlockingCallTimesOut, TestUnitHostProtocolErrors,
//     TestUnitHostResultTooLarge,
//     TestUnitHostProgramCacheEvictsLeastRecentlyUsed and
//     TestUnitHostProcessCPUAdvances.
//   - context_test.go runs the context members in-process, with a fake
//     server answering their calls: TestUnitContextState,
//     TestUnitContextCrypto, TestUnitContextRemainingTime and
//     TestUnitContextMembers.
//   - limits_test.go runs each limit in a helper in a child process, the
//     test binary re-executed with ARTIFACTWEAVE_TEST_WORKER_HOST=1, so it
//     measures the helper alone: TestUnitHostCPULimit,
//     TestUnitHostCallTimeout, TestUnitHostDeadline,
//     TestUnitHostMemoryLimit, TestUnitHostGarbageIsNotCounted and
//     TestUnitHostHardMemoryExit. The child writes its coverage to the
//     parent's -test.gocoverdir, so cpu_unix.go and cpu_windows.go are
//     covered by the unit matrix on their own systems.
package host
