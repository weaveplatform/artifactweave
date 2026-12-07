# Workers

Workers are TypeScript functions that an administrator saves through the
Workers API. They run before or after a platform action, on an HTTP call or
on a schedule (decision
[0026](../research/decisions/0026-workers-runtime.md)). Workers are being
built in P17. The Workers API still answers 501, so this guide describes the
compiler that its create and update operations will call. The operator part
of this guide (configuration, limits, history and troubleshooting) arrives
with the rest of P17.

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
sent as `base64:<encoded>` is decoded before it is counted. The limit becomes
configurable as `workers.source_limit`
([planned settings](configuration-reference.md#planned-application-settings)).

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
