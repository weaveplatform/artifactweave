# OpenAPI 3.1 trial across the eight service specs

Run on 2026-12-19 for [OAS-01](https://github.com/weaveplatform/artifactweave/issues/2536).
Every figure below is quoted from the trial's results file, `evidence/openapi-3.1-trial.json`,
as `make openapi31-trial` wrote it on that date (the file was removed after the migration;
git history keeps it), on the tree of OAS-01's change over
`main` at `1b9d2445`. That change touches no spec, so the fragments converted are
`api/src` of `1b9d2445`. Statements that come from somewhere other than that file say
where they come from.

This report states what the trial found. It gives no verdict of its own. The verdict is
OAS-02's ([#2541](https://github.com/weaveplatform/artifactweave/issues/2541)).

## 1. The question and its history

Decision [0002](decisions/0002-spec-first-flat-crud-handwritten-item-paths.md) keeps the
specs on OpenAPI 3.0.3 under one constraint: "oapi-codegen's OpenAPI 3.1 support is
partial, so the specs stay on 3.0.3." JFrog's own published blocks declare 3.1.0, so the
parity scaffold converts them down when it reads them.

[Research 12](12-open-questions.md), row "OpenAPI 3.1 for our specs", records a spike of
2026-10-13: the bundled Artifactory spec was converted by hand (44 edits: `nullable` to
type arrays, `allOf` wrappers unwrapped to `$ref` with sibling descriptions) and
generated and compiled with oapi-codegen v2.8.0. Its limits:

- It covered one bundled spec of what are now eight services.
- It was done by hand and left no committed artefact, so it cannot be rerun.
- It checked that the code compiles and compared models in samples. It ran no test and
  no client.
- It named three readers that would have to accept `$ref` siblings
  (`TestAccOpenAPIFieldDescriptions`, the parity loader and the embedded-spec loader)
  without trying them.

The question this trial answers is the one the spike left open: what happens to every
reader of the specs, for every service, when the fragments are converted to 3.1.0 by a
repeatable conversion.

## 2. Method

One command, `make openapi31-trial`, runs `tools/openapi31trial run`. For each generator
and each variant it takes a git worktree of `HEAD` outside the repository, converts
`api/src` there, and records seven criteria. The specs, the generated code and the
generator pin in the repository do not change.

**Generators.** The Makefile's pin, `oapi-codegen` v2.8.0, and the newest tagged release
that `go list -m -versions github.com/oapi-codegen/oapi-codegen/v2` listed on
2026-12-19, v2.9.0. The newest kin-openapi tag listed that day is v0.154.0, which is
also the version `go.mod` requires. The file records all three, and
`make openapi31-trial-check` reruns exactly those versions without asking for a newest
one.

**Variants.** `minimal` applies rules N1 to N4. `unwrapped` applies W1 as well.

**Rules** (`internal/devtools/openapi31`, `Convert`):

| Rule | Matches | Becomes |
|---|---|---|
| N1 | the top-level `openapi: 3.0.3` | `openapi: 3.1.0` |
| N2 | a schema with `type: T` and `nullable: true` | `type: [T, "null"]`, the `nullable` line removed |
| N3 | a schema with `nullable: true` and no `type`, beside a `$ref`, `allOf`, `oneOf` or `anyOf` | `anyOf` of the whole original schema and `{type: "null"}` |
| N4 | `nullable: false` | removed |
| W1 | an `allOf` with one member that is a bare `$ref`, whose only siblings are `description` and extension keys | that `$ref` with the siblings kept |

`Convert` refuses, by line and key, a boolean `exclusiveMinimum` or `exclusiveMaximum`,
a `nullable` whose value is not `true` or `false`, `nullable: true` beside a `type` that
is already a list or beside an `enum`, and `nullable: true` that neither N2 nor N3
matches. Schema `example` and media-type `example` are left as they are: 3.1 accepts
both. Lines that no rule edits keep their bytes.

W1 exists because of a convention in
[`api-description-conventions.md`](../implementation/api-description-conventions.md):
"OpenAPI 3.0 ignores siblings of a bare `$ref`. Use an `allOf` reference wrapper to
attach a field-specific description without changing the referenced schema." OpenAPI 3.1
reads those siblings, so the unwrapped variant shows what retiring the wrappers would
cost.

**Criteria**, fixed in [EPIC-OAS](https://github.com/weaveplatform/artifactweave/issues/2531)
before the run:

| ID | Passes when |
|---|---|
| H1 | every fragment under `api/src` converts with no refusal |
| H2 | kin-openapi loads and validates each bundled document, as the server's `loadEmbeddedSpec` does at start-up |
| H3 | `make generate OAPI_CODEGEN=<generator>` exits 0: the bundler, 16 oapi-codegen configurations, `tools/stubgen` and `tools/optable` |
| H4 | `go build ./...` and `go vet ./...` succeed |
| H5 | `go test -count=1` passes on `./api/...`, `./internal/devtools/...`, `./tools/...`, `./internal/federation/adapters/peer/...` and on the 13 named spec and generated-client tests of `./internal/app/` |
| H6 | `specoracle.LoadOurs` gives deeply equal operations for the converted bundles and the repository's, and `operations.gen.go` is byte-identical |
| H7 | each service's `unimplemented.gen.go` declares the same methods in both trees |

API-01's generated-client test ([#2394](https://github.com/weaveplatform/artifactweave/issues/2394))
was not on `main` when the trial ran, so H5 holds the client tests that exist: the peer
adapter's package and the two `internal/app` logger tests.

## 3. Results

Services covered by every run: access, artifactory, distribution, event, grid, peer,
pfed, worker. `generated_with`: Go `go1.27.5`, kin-openapi `v0.154.0`.

| Generator | Variant | H1 | H2 | H3 | H4 | H5 | H6 | H7 | `verdict` |
|---|---|---|---|---|---|---|---|---|---|
| v2.8.0 | minimal | pass | pass | pass | pass | pass | pass | pass | `pass` |
| v2.8.0 | unwrapped | pass | pass | pass | pass | **fail** | pass | pass | `fail` |
| v2.9.0 | minimal | pass | pass | pass | pass | pass | pass | pass | `pass` |
| v2.9.0 | unwrapped | pass | pass | pass | pass | **fail** | pass | pass | `fail` |

The `first_failure` of H5 in both unwrapped runs is
`internal/app TestAccAccessPermissionPayloadMatchesBundledSchema`. H2 passed in every
run, so no run has an `h2_with_newest_kin_openapi` entry.

**Edits.** The same in both generators. All 44 `nullable: true` lines of `api/src` fall
under N2 (43) or N3 (1); there is no `nullable: false`, and nothing was refused.

| Service | N1 | N2 | N3 | N4 | W1 (unwrapped only) |
|---|---|---|---|---|---|
| access | 1 | 3 | 0 | 0 | 28 |
| artifactory | 1 | 30 | 1 | 0 | 76 |
| components-shared | 0 | 0 | 0 | 0 | 0 |
| distribution | 1 | 4 | 0 | 0 | 17 |
| event | 1 | 0 | 0 | 0 | 4 |
| grid | 1 | 0 | 0 | 0 | 4 |
| peer | 1 | 0 | 0 | 0 | 11 |
| pfed | 1 | 0 | 0 | 0 | 1 |
| worker | 1 | 6 | 0 | 0 | 10 |
| **Total** | **8** | **43** | **1** | **0** | **151** |

`components-shared` is `api/src/components-shared.yaml`, which the bundler merges into
every service. `api/src` has 158 `allOf:` lines (`git grep -c`), so W1 left seven
wrappers as they are: they have more than one member, a member that is not a bare
`$ref`, or a sibling other than `description` and extension keys.

**Generated code** (`generated_diff`, from `git diff --numstat -- internal/platform/gen pkg/client`):

| Generator | Variant | Files changed | Lines added | Lines removed |
|---|---|---|---|---|
| v2.8.0 | minimal | 9 | 3019 | 3149 |
| v2.8.0 | unwrapped | 9 | 4232 | 4420 |
| v2.9.0 | minimal | 16 | 44014 | 18591 |
| v2.9.0 | unwrapped | 16 | 44550 | 19131 |

With v2.8.0 the nine files are the eight `server.gen.go` and
`pkg/client/artifactory/client.gen.go` (5 added, 70 removed, in both variants). With
v2.9.0 all eight servers and all eight clients change.

## 4. The generated-code differences, by type name

The results file holds line counts. The names below were read from the same conversion
and generation in a scratch worktree
(`go run ./tools/openapi31trial convert -src api/src [-unwrap] -w`, then
`make generate OAPI_CODEGEN=<generator>`, then `git diff`); the line counts there equal
the file's.

**v2.8.0, minimal.**

- Every `server.gen.go`: the embedded spec, a compressed and encoded copy of the
  bundled document, changes because the document changed. That accounts for all the
  changed lines of seven of the eight servers.
- `UpdatePropertiesRequest.Props` (Artifactory server and client), the one N3 site. On
  3.0.3 its values have the named union type
  `UpdatePropertiesRequest_Props_AdditionalProperties`, with the methods
  `AsUpdatePropertiesRequestProps0`, `FromUpdatePropertiesRequestProps0`,
  `MergeUpdatePropertiesRequestProps0`, the same three for `Props1`, `MarshalJSON` and
  `UnmarshalJSON`. After N3, v2.8.0 generates the field as
  `*map[string]*struct{ union json.RawMessage }` and drops the named type and all eight
  methods. A struct whose only field is unexported has no JSON form of its own, so a
  value of this type cannot carry the string, the list or the null the schema allows.
  No criterion fails on it: the module builds because no code outside the generated
  packages refers to the type (`grep -rn UpdatePropertiesRequest internal pkg test cmd`
  finds only `*.gen.go`), and no H5 test sends this body through the generated type.
- The comments of the fields `BinariesTasksInfo` and `FederatedArtifactStatus` of
  `FederatedRepositoryStatus` (Artifactory server and client). Their properties in
  `api/src/artifactory/paths-federation-monitor.yaml` are written today as a `$ref` with
  a sibling `description`, which 3.0 ignores. On 3.1 the generated comment is the
  property's description; on 3.0.3 it is the referenced schema's.
- Every other type, including the 43 N2 fields, is generated identically: a
  `type: [T, "null"]` field has the same Go type as `type: T` with `nullable: true`.

**v2.8.0, unwrapped.** The Go declarations and comments are the same as in the minimal
variant. The extra changed lines are the embedded spec only: the 151 unwrapped
properties generate the same field types and the same comments as their wrappers did.

**v2.9.0, both variants.** The difference from the committed code is mostly v2.9.0's own
output style on any input; the trial did not generate the 3.0.3 specs with v2.9.0, so it
does not separate the two causes (section 6). Read from the scratch diff:

- `UpdatePropertiesRequest_Props_AdditionalProperties` and its eight methods are kept:
  v2.9.0 generates the N3 site as the same named union as on 3.0.3.
- Removed: `MarshalJSON` and `UnmarshalJSON` of
  `GetRepositoryConfiguration200JSONResponse`,
  `GetRepositoryConfigurationV2200JSONResponse` and the two
  `…ApplicationVndOrgJfrogArtifactoryRepositoriesRemoteRepositoryConfigurationPlusJSONResponse`
  forms of the same operations (Artifactory server).
- Added: `MarshalJSON` and `UnmarshalJSON` of `InstallHALicensesJSONRequestBody`
  (Artifactory server and client), `ExecuteHttpTriggeredWorker200JSONResponse` and
  `RerunWorker200JSONResponse` (worker server).
- In every server `StrictHandlerFunc` and `StrictMiddlewareFunc` become type aliases,
  and `interface{}` is written `any` throughout.
- The module still builds and vets, and the same tests pass and fail as with v2.8.0
  (section 3).

## 5. Changes required

`changes_required` lists the repository paths outside `api/src` that a failed H4 or H5
named. The minimal runs list none.

| Path | Criterion | Reason recorded | Runs |
|---|---|---|---|
| `internal/app/permission_schema_test.go` | H5 | `internal/app TestAccAccessPermissionPayloadMatchesBundledSchema` | v2.8.0 unwrapped, v2.9.0 unwrapped |

The test's helper `checkAccessPermissionFields` requires `resources.destination` and
`resources.pipeline_source` of the permission schemas to hold an `allOf` member whose
reference is `#/components/schemas/PermissionResource`. W1 turns exactly that wrapper
into a `$ref` with a sibling description, so the assertion that names the wrapper fails.
The test would have to look at the property's own reference instead.

The three readers the spike named did not fail in any run:
`TestAccOpenAPIFieldDescriptions` passed (H5), the parity loader gave equal operations
(H6), and kin-openapi v0.154.0 loaded and validated every bundled document (H2), in the
unwrapped variant as in the minimal one.

One change no criterion names is the generated type of `UpdatePropertiesRequest.Props`
under v2.8.0 (section 4). It needs no hand edit to build today. Code that later uses the
generated type would get a value it cannot read.

## 6. What the trial does not show

- **No live client other than the generated Go clients.** No `jf`, Terraform provider or
  package client ran against a server built from the converted tree. Those acceptance
  suites are not part of H5.
- **Little of the generated client surface.** H5 drives the peer client and the
  Artifactory client's logger operations. Driving every flat operation through its
  generated client is API-01's ([#2394](https://github.com/weaveplatform/artifactweave/issues/2394)),
  which was not on `main`.
- **No behaviour of a generated type that nothing uses.** H4 and H5 see only types that
  handwritten code or a test touches; `UpdatePropertiesRequest.Props` is the case found
  by reading the diff.
- **No separation of the generator's version from the spec's version.** The v2.9.0 runs
  compare 3.1 output of v2.9.0 with the committed 3.0.3 output of v2.8.0.
- **No performance figure**: neither generation time nor server start-up with a 3.1
  document was measured.
- **Nothing about 3.1 features the specs do not use yet.** The conversion adds type
  arrays and `$ref` siblings only. `const`, `examples`, numeric exclusive bounds and
  `$defs` were not tried in any generator.
- **OpenAPI 3.1.0 only.** JFrog's blocks declare 3.1.0; whether 3.1.1 behaves the same
  was not tried.
- **Whether an H5 test needs Docker.** The run was made on a machine with Docker
  running, and the `ubuntu-latest` runner has it too; the trial did not run H5 without
  it.
- **hostweave's specs**, which stay 3.0.3 and belong to that repository.

## 7. The facts OAS-02 needs

- **Runs that pass all seven criteria:** v2.8.0 minimal and v2.9.0 minimal.
- **Runs that fail:** v2.8.0 unwrapped and v2.9.0 unwrapped, on H5 only.
- **The component that failed, and its version:** a test of this repository,
  `TestAccAccessPermissionPayloadMatchesBundledSchema`
  (`internal/app/permission_schema_test.go`, helper `checkAccessPermissionFields`), which
  asserts the `allOf` wrapper that W1 removes. No external component failed: with
  oapi-codegen v2.8.0 and v2.9.0, kin-openapi v0.154.0 and Go 1.27.5, generation, load
  and validation, build and vet passed in all four runs.
- **A passing run with a changed type:** under v2.8.0 the N3 site generates an
  anonymous struct with no JSON form; under v2.9.0 it generates the same named union as
  today (section 4). It is one schema, `UpdatePropertiesRequest.props`, in the
  Artifactory spec.
- **Parity and routing are unchanged in all four runs:** the oracle's operations are
  deeply equal, `operations.gen.go` is byte-identical (so every `x-idempotency`,
  `x-cost` and `x-pagination` declaration survives), and each service has the same
  unimplemented methods.
- **Size of the spec change:** 52 edits in the minimal variant (8 N1, 43 N2, 1 N3) and
  203 in the unwrapped one (151 W1 more), with no refusal. In a scratch conversion
  `git diff --stat -- api/src` counts 19 fragment files changed in the minimal variant
  and 33 in the unwrapped one.
- **Currency:** the generators and the kin-openapi version are those listed on
  2026-12-19. `make openapi31-trial` resolves them again and rewrites the file; CI job
  `OpenAPI 3.1 trial reproduces` reruns the recorded versions on every pull request that
  touches the specs, the generator pin, `go.mod` or the tools the trial drives.

The verdict is OAS-02's.

The trial tool, its library, its make targets and its workflow were removed with the
OpenAPI 3.1.0 migration ([OAS-03](https://github.com/weaveplatform/artifactweave/issues/2543));
this report and the results file stay as the record.
