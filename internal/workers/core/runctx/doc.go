// Package runctx answers the context calls of worker executions: the
// server side of context.platformToken, clients.platformHttp,
// clients.axios and secrets.get. It is named so it does not shadow the
// standard context package.
//
// # Role
//
// workers module, core layer. Its Services implements port.ContextServices
// for one execution; the pool (RT-03, #2250) calls it for every Call frame
// a helper sends, and the engine (EXE-01, #2253) builds one per execution
// and closes it when the execution ends. Every network call a worker makes
// is made here, by the server: the helper has no network capability, so
// the allow-list, DNS pinning and credentials stay out of it. This departs
// from the target layout's sketch of allow-listed outbound HTTP inside
// adapters/sandbox/host (decision 0026, Outbound network).
//
// # Inputs
//
//   - Deps, shared by every execution: access/api.Tokens and Identity, the
//     workers store for secrets, base_url, workers.http_allow_list and a
//     logger; the router's http.Handler, bound late by SetPlatformHandler.
//   - Execution, per execution: the worker (key, action, creator), the
//     caller of a test of unsaved code, the test flag, the deadline, the
//     chain of workers that led to it and a test request's staged secrets.
//   - Calls: a service, a method and the script's arguments as a JSON
//     array.
//
// # Outputs
//
//   - token.get: the platformToken, issued on first use for the worker's
//     creator (applied-permissions/user, force-revocable, the execution's
//     deadline plus a minute, description worker:<key>:<action>) and
//     revoked by Services.Close.
//   - platform.request(method, endpoint, headers, data): the router's
//     answer as {status, statusText, headers, data}, served in-process with
//     the token as bearer credential and the execution's chain on the
//     request context (workers/api.WithChain).
//   - axios.request(config) and axios.forget(config): an outbound request
//     through platform/outbound, answered with the response or, for forget,
//     null once it is scheduled.
//   - secrets.get(key): the saved or staged value, or nothing.
//   - Errors whose text is the script's (the Msg* constants): none carries
//     a secret, a token or an address.
//
// # Invariants
//
//   - platformHttp reaches only this instance: a path, or an absolute URL
//     on base_url's origin. It passes through every authentication,
//     authorization, limit and idempotency middleware, as the creator, so a
//     worker can do nothing its creator cannot (baseline rule 12). A test
//     run refuses every method but GET, HEAD and OPTIONS before the handler
//     runs (baseline rule 13).
//   - No token is issued for a creator who is unknown, disabled or
//     API-restricted, and none for an execution that never asks.
//   - axios reaches only allow-listed hosts: host, host:port, *.domain
//     (subdomains only) and exact origins, which alone grant private
//     addresses. Loopback, link-local and metadata addresses, and
//     base_url's origin, are refused whatever the list says, every DNS
//     answer is checked when the request is sent (a name that rebinds to
//     loopback is refused) and only http and https are sent. A refusal
//     sends nothing.
//   - A response body over MaxResponse (8 MiB, the helper frame cap) is
//     refused with "response too large" (DV-214).
//   - Fire-and-forget requests run on a server-wide pool of 32, each for at
//     most 20 s; their outcome is logged at debug only.
//   - Secret values are read only when a script asks, never logged and
//     never put in an error (baseline rule 6).
//
// # References
//
//   - Decision 0026, Execution, Outbound network and Secrets:
//     docs/research/decisions/0026-workers-runtime.md.
//   - Decisions 0005 and 0006: access tokens and permissions.
//   - DV-006 and DV-214: docs/implementation/deviations.md.
//   - JFrog's worker types: the jfrog-workers npm package 0.20.0
//     (PlatformContext, PlatformHttpClient, PlatformSecrets,
//     PlatformProperties), which the pinned client's templates depend on;
//     https://docs.jfrog.com/administration/docs/typescript-code-for-workers.md.
//   - https://github.com/weaveplatform/artifactweave/issues/2251 (RT-04);
//     the [I] items are logged on
//     https://github.com/weaveplatform/artifactweave/issues/216.
//
// # Status
//
// Implemented in P18 (SEC-06). Worker axios connections enforce the configured CRL policy.
//
// Implemented P17 (RT-04). The engine that builds and closes Services per
// execution arrives with EXE-01; the pool that calls them with RT-03.
// The platformToken's issue and revocation ask no token worker (HOOK-08,
// #2263). SEC-13 (#2410) registers issued tokens and resolved secrets with
// the execution for output redaction, including values rotated during a run.
//
// # Testing
//
// runctx_test.go, against fakes for Tokens, Identity and the store, a
// handler standing in for the router, httptest servers for outbound hosts
// and an injected resolver: TestUnitPlatformTokenLazyAndRevoked,
// TestUnitPlatformHTTPInProcess, TestUnitPlatformHTTPTestRunRefusesWrites,
// TestUnitPlatformHTTPRefusesForeignOrigin, TestUnitAxiosAllowList,
// TestUnitAxiosRefusesLoopbackMetadataAndSelf, TestUnitAxiosStatusRejects,
// TestUnitAxiosForget, TestUnitSecretsStagedAndNeverLogged and
// TestUnitChainCarriedOnPlatformCalls. internal/app's
// TestAccWorkerContextPlatformHTTP runs workers through a helper against the
// real router on SQLite and PostgreSQL.
package runctx
