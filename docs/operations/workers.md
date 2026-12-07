# Workers

Workers are TypeScript functions that an administrator saves through the
Workers API. They run before or after a platform action, on an HTTP call or
on a schedule (decision
[0026](../research/decisions/0026-workers-runtime.md)). Workers are being
built in P17. The Workers API serves its probes, the action catalogue, the
tooling documents, and saving, reading, listing and deleting workers, all
below; running workers (test, execute and rerun) and the execution history
still answer 501. The `workers.*` limits are in the
[configuration reference](configuration-reference.md#application-configuration-keys);
the rest of the operator part (history and troubleshooting) arrives with the
rest of P17.

## Catalogue and tooling

These operations answer now ([#2247](https://github.com/weaveplatform/artifactweave/issues/2247)):

| Operation | Who may call it | Answer |
|---|---|---|
| `GET /worker/api/v1/system/liveness` | anyone, no credentials read | `OK` while the process serves requests |
| `GET /worker/api/v1/system/readiness` | anyone, no credentials read | `OK` while the workers store answers; 503 otherwise |
| `GET /worker/api/v1/actions` | platform administrators | the 43 action names, sorted |
| `GET /worker/api/v2/actions` | platform administrators; with `projectKey`, that project's administrators | one entry per action: its application, filter, whether it runs asynchronously, and a sample payload, sample code and TypeScript type definitions for it. A project administrator sees only the actions a project worker may use |
| `GET /worker/api/v1/scaffold/tsconfig` | as `v2/actions` | the TypeScript settings `jf worker init` writes: ES2022, strict, no output |
| `GET /worker/api/v1/options` | as `v2/actions` | the settings `jf worker deploy` reads; `edition.maxCodeChars` is `workers.source_limit` |

`jf worker init <ACTION> <name>` scaffolds a worker from these, and
`jf worker list-event` prints the action names. The sample payloads, sample
code and type definitions are artifactweave's own. Four older action names,
`AFTER_SAVE`, `BEFORE_UPLOAD_REQUEST`, `BEFORE_REMOTE_INFO_REQUEST` and
`AFTER_WORKLOAD_STATE_CHANGE_REQUEST`, are not listed. A worker may still be
saved with one: it keeps the name it was saved with, is listed under either
name, and is bound to `AFTER_CREATE`, `BEFORE_UPLOAD`, `BEFORE_REMOTE_INFO`
or `AFTER_WORKLOAD_STATE_CHANGE`. Nothing raises `AFTER_WORKLOAD_STATE_CHANGE`
until P27 or `BEFORE_STATISTICS_REPLICATION` until P37.

## Saving, listing and deleting workers

These operations answer now ([#2249](https://github.com/weaveplatform/artifactweave/issues/2249)).
Platform administrators may call each of them. A project administrator may
call them for their own project's workers by naming the project, as shown
in the table. Anyone else is refused with 403, or 401 without credentials,
before anything is read.

| Operation | How a project administrator names the project | Answer |
|---|---|---|
| `POST /worker/api/v1/workers` | `projectKey` in the body | 201, no body |
| `POST /worker/api/v2/workers` | `projectKey` in the body | 201, no body |
| `PUT /worker/api/v1/workers` | `projectKey` in the body | 200, no body |
| `PUT /worker/api/v2/workers` | `projectKey` in the body | 204, no body |
| `GET /worker/api/v1/workers` | `projectKey` query | `{"workers": [...]}`, ordered by key |
| `GET /worker/api/v1/workers/{key}` | `projectKey` query | the worker |
| `DELETE /worker/api/v1/workers/{key}` | `projectKey` query | 204 |

A create may also send `projectKey` as a query. It must then equal the
body's, or the save is refused with 400.

The list returns one scope at a time. Without `projectKey` it returns the
workers that belong to no project, and with it, that project's workers.
`action` keeps only the workers bound to one action. An alias and the name
it stands for select the same workers. A worker outside the project named
answers 404, so a project administrator cannot learn about other projects'
workers.

`jf worker deploy` creates the worker in its directory's `manifest.json`,
or updates it when it exists. `jf worker list` prints the workers, and
`jf worker undeploy` deletes the worker. `jf worker undeploy` sends no
`projectKey`, so only a platform administrator can undeploy with it. A
project administrator deletes with `DELETE` and the `projectKey` query.

### What a save checks

A save that fails any of these checks answers 400 with a message that names
the field, and nothing is stored:

- **`key`**: 1 to 255 characters, without `/`. A key that exists is refused
  on create. An unknown key answers 404 on update.
- **`action`**: an action from the catalogue, or one of the four aliases.
  On v2, `action.application` must be the catalogue's application for the
  action.
- **`filterCriteria`**, by the action's filter in
  `GET /worker/api/v2/actions`:
  - an action without a filter takes no `filterCriteria` members;
  - a repository action takes `artifactFilterCriteria` and no `schedule`;
    `SCHEDULED_EVENT` takes `schedule` and no `artifactFilterCriteria`;
  - when the filter is mandatory and the worker is enabled, the member must
    be sent. A repository filter must then name a repository in `repoKeys`
    or set `anyLocal`, `anyRemote` or `anyFederated` to true. A disabled
    worker may be saved without one;
  - `includePatterns` and `excludePatterns` must not hold an empty pattern;
  - `schedule.cron` has five fields (minute, hour, day of month, month, day
    of week), each `*`, `?`, a value, a range `a-b` or a step `/n`, with
    month and day names allowed. `schedule.timezone` is an IANA name such as
    `Europe/London`, and is `UTC` when none is sent.
- **`sourceCode`**: compiled on every save that sends it (see
  [Size and compile errors](#size-and-compile-errors)). A source sent as
  `base64:<encoded>` is decoded first, and must be valid base64. The source
  is stored as sent, so a read returns it exactly as it was saved.
- **`version`** (v2): `versionNumber`, `commitSha` and `description` at most
  64, 128 and 256 characters. The version is stored but not returned by a
  read.
- **`projectKey`**: the project must exist, and the action must be one a
  project worker may use (`supportProjects` in `GET /worker/api/v2/actions`).

An update changes only the fields it sends. Every other field keeps its
value.

### Secrets and properties

`secrets` and `properties` are lists of `{key, value}`. Each entry is
applied in the order sent:

- an entry with a value sets that key;
- an entry with `"markedForRemoval": true` removes the key, which must
  exist;
- on update, an entry without a value keeps the stored one. On create, or
  for a key that does not exist, it is refused.

Lists that are not sent leave the stored secrets and properties as they
are. A read returns each secret's key and never its value. Secret values are
sealed with the master key before they are stored (decision
[0017](../research/decisions/0017-sealed-columns-and-master-key.md)), and no
answer, log line or error contains one. Properties are stored and returned
in clear.

Deleting a worker deletes its state, secrets, properties and execution
records. Workers belong to no chain, so a delete never answers 409.

## Authoring workers

### The worker function

A worker is one TypeScript source whose default export is the worker
function. The runtime calls it with two arguments:

- `context`, the platform services available to the worker;
- `data`, the event payload of the action the worker is bound to.

The function may be `async`. The runtime awaits the promise it returns, and
the resolved value is the worker's result.

```ts
interface Greeting {
  name?: string;
}

export default async function (context: PlatformContext, data: Greeting) {
  return { message: `Hello, ${data.name ?? "world"}` };
}
```

`PlatformContext` comes from JFrog's `jfrog-workers` type definitions.
Use them in your editor, but do not import them in the saved source (see the
next section). `jf worker deploy` removes the leading `import` lines before
it sends the source.

### What a worker cannot use

- **Imports.** The whole worker is one source. A save is refused with
  `imports are not allowed in worker code` when the source contains any of
  the following:
  - an `import` declaration, including `import type`;
  - an `export … from` re-export, including `export type … from`;
  - a dynamic `import()`;
  - a `require(…)` call;
  - an `import x = require(…)` declaration.

  The word `import` inside a string, a comment or a regular expression is
  allowed.
- **Node modules and the filesystem.** There is no `require`, no `fs`, no
  `process` and no `Buffer`.
- **Timers.** There is no `setTimeout` or `setInterval`. To wait, call
  `context.wait(ms)`.

### Size and compile errors

A source can be up to 100,000 characters long. The limit counts characters,
not bytes, so a character such as `é` counts once although it takes two bytes. A `sourceCode`
sent as `base64:<encoded>` is decoded before it is counted. The limit is
configurable as `workers.source_limit`
([configuration reference](configuration-reference.md#application-configuration-keys)), and
`GET /worker/api/v1/options` reports it as `edition.maxCodeChars`.

The source is compiled when the worker is saved, never at its first
execution. A source that does not compile is refused, and the worker is not
saved. Each error has a line and a column in your source, both counted from
1, with the column counted in characters. These are the errors:

| Error | Cause |
|---|---|
| `source must be 1 to 100000 characters` | The source is empty or over the limit. This error has no position. |
| `imports are not allowed in worker code` | The source imports a module (see the previous section). |
| `worker code must export a default function` | The source has no default export. This error has no position. |
| The compiler's own message, for example `Expected ";" but found "}"` | A syntax error, or a language feature that is refused (see the next section). |

The save does not check that the default export is a function. A default
export that is not a function fails at its first execution.

### Language features

esbuild compiles the TypeScript to ES2022, the level that goja, the
JavaScript engine that runs workers, executes. Types are removed without
type checking, so a type error does not refuse a save; check types in your
editor. Features newer than ES2022 are rewritten by esbuild into ES2022 where
it can do so. A feature that neither esbuild nor goja supports is refused at
save with the compiler's message. Each row below is a test fixture in
`internal/workers/adapters/sandbox/testdata/features`, which a test compiles
and then runs on goja. A test also checks that this table matches the
fixtures.

| Feature | Status | Fixture |
|---|---|---|
| Async functions and `await` | Supported | `async-await.ts` |
| Async generators and `for await…of` | Supported, rewritten by esbuild into generators | `async-generators.ts` |
| `BigInt` | Supported | `bigint.ts` |
| Class static blocks | Supported | `class-static-blocks.ts` |
| Classes, inheritance, `super` and static members | Supported | `classes.ts` |
| Decorators | Supported, rewritten by esbuild | `decorators.ts` |
| Destructuring with defaults and rest | Supported | `destructuring.ts` |
| `for…of` over arrays, strings and iterables | Supported | `for-of.ts` |
| Generators | Supported | `generators.ts` |
| `Map` | Supported | `map.ts` |
| Nullish coalescing and logical assignment | Supported | `nullish-coalescing.ts` |
| Optional chaining | Supported | `optional-chaining.ts` |
| Private fields, private methods and `#field in object` | Supported | `private-fields.ts` |
| `Promise.all`, `Promise.allSettled` and `Promise.race` | Supported | `promise-all.ts` |
| Regular-expression match indices (the `d` flag) | Refused at save | `regexp-match-indices.ts` |
| Regular-expression named groups | Supported | `regexp-named-groups.ts` |
| Regular-expression set notation (the `v` flag) | Refused at save | `regexp-set-notation.ts` |
| `Set` | Supported | `set.ts` |
| Array, argument and object spread | Supported | `spread.ts` |
| `Symbol` and custom iterators | Supported | `symbol.ts` |
| Template literals and tagged templates | Supported | `template-literals.ts` |
| Top-level `await` | Refused at save | `top-level-await.ts` |
| TypeScript annotations, interfaces, enums, namespaces and generics | Supported | `typescript.ts` |
| `using` and `await using` declarations | Supported, rewritten by esbuild | `using.ts` |

The refused features fail with these messages:

- the `d` and `v` flags: `The regular expression flag "d" is not available in
  the configured target environment ("es2022" + 2 overrides)`, with `"v"` for
  the `v` flag;
- top-level `await`: `Top-level await is currently not supported with the
  "cjs" output format`. Put the `await` inside the worker function.
