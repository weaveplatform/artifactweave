# Capability inventory

This directory is the canonical, machine-readable record of what artifactweave does about
every capability in scope ([decision 0042](../../research/decisions/0042-capability-scope-and-supersession.md)).
A gap is stated once, here, with its ID, current behaviour, contract source, owning phase,
dependencies and acceptance test. The generated review surface is
[capability-gaps.md](../capability-gaps.md); the prose [capability roadmap](../capability-roadmap.md)
remains the narrative.

`go run ./tools/capabilityinventory -check` verifies everything on this page. It runs in the
`Select CI tests` job of the quality gate on every pull request, whatever profile the job
selects. The rules live in `internal/devtools/capabilityinventory`; this page and the tables in
its `schema.go` are edited together. The same command runs the guards that compare the
inventory with the repository; the [CI guide](../../testing/ci.md#capability-inventory-guards)
describes them.

Two things are recorded separately on every row, because a schema is not a capability
([definition of done](../definition-of-done.md#every-phase), item 5):

- `schema`: does a committed machine contract declare the item;
- `runtime`: does the server do it, with a test that proves it.

A generated stub or a spec alone never makes a row `delivered`. Only evidence that names an
existing test of runtime behaviour does.

## Files

The file table says what the directory may hold. Any other file fails the check until the
ticket that adds it registers it by name in the file table (`Files` in `schema.go`).

| File | Content | Checked as |
| --- | --- | --- |
| `README.md` | This schema reference | Not read |
| `gaps.json` | The gap register | Decoded strictly; every gap rule below |
| The eleven kind files below | One file of rows per kind. A kind file may be absent; absent means zero rows | Decoded strictly; every row rule below |
| `unmapped-*.json` | The guards' [unmapped lists](#unmapped-lists): `unmapped-gaps.json` and `unmapped-clients.json` | Decoded strictly by the guards; only a registered list name is accepted |
| `changes.json` | The change guard's [change records](#changing-a-row-or-a-gap-when-a-change-record-is-required) | Decoded strictly by the change guard; canonical form; append-only against the merge base |
| `deviations.json` | The classification of every row of the [deviations register](../deviations.md) | Decoded strictly; every rule of [Deviations](#deviations) |
| `roadmap.json`, `supersessions.json` | The rows of the [capability roadmap](../capability-roadmap.md)'s four capability tables and of its supersession register | Decoded strictly; canonical form; every rule of [Roadmap rows](#roadmap-rows) |
| `sources/` | Name lists that a guard or a test compares the inventory with. The generated lists are each checked for drift by the job that has its tool: `sources/provider-schema.json`, the resource and data source names of the pinned JFrog Terraform providers, by the `terraform` job, `sources/jfrog-providers.json`, the providers of the Terraform Registry's jfrog namespace (see [Provider resources](#provider-resources)), and `sources/jf-commands.json`, every command path of the pinned JFrog CLI with its aliases, by the `acceptance` job (see [JFrog CLI commands](#jfrog-cli-commands)). `sources/distribution-operations.json` and `sources/decision-handoffs.json` are written by hand from research and held by the tests of [Research rows](#research-rows). `sources/descriptor-schema.json` holds the names of JFrog's configuration descriptor, read from its XSD and YAML pages (see [Inert fields](#inert-fields)); `TestUnitEveryDescriptorSectionAndFieldIsInventoried` reads it | Every file under it is valid JSON; the guard or test that reads a file decodes it strictly |

Only derived facts are committed: names, paths, counts and the project's own wording. A
contract is cited by URL or path and never copied.

## Kinds

One file per kind. Unknown keys are rejected everywhere.

| Kind | File | Row subject | `binding` allowed | `unit_evidence` | Attributes |
| --- | --- | --- | --- | --- | --- |
| `operation` | `operations.json` | `<METHOD> <path>`. For a route the API ledger lists: its `route` string, verbatim. For an operation only JFrog's catalogue lists: its `key` in `api/oracle-inventory.json`, verbatim (parameters written `{}`). For a research row: the method and path, parameters written `{}` | yes | off | `spec`, `operation_id`, `ledger_state`, `oracle_key`, `origin` (`oracle` or `research`), `handler`, and the research attributes `source_class`, `handoff`, `applicability`, `applicability_evidence`, `replacement`, `question`; see [Operations](#operations), [Bindings](#bindings) and [Research rows](#research-rows) |
| `refusal` | `refusals.json` | `<repository path of a .go file>#<enclosing top-level function>`, the function written `Func` or `(Recv).Method`, or `package` for a package-level declaration | yes | off | `status`; see [Stubs and refusals](#stubs-and-refusals) |
| `parity-exception` | `parity.json` | `<oracle key> :: <finding>`, both copied from `divergent` in `api/parity-baseline.json` | no | off | `operation`, `deviation`; see [Parity baseline](#parity-baseline) |
| `format-class` | `formats.json` | `<package type>/<L, R, V or F>` | no | off | `client`, `recipe` |
| `client-workflow` | `client-workflows.json` | `<package type>/<L, R, V or F>/<publish or install>` for a format cell, which the client guard checks, `<package type>/limitation/<slug>` for a recorded client limitation that is a gap, the slug in lower case with hyphens, or `jf/<segment>(/<segment>)*` for a command of the pinned JFrog CLI. See [Client workflows](#client-workflows) | no | off | `recipe`, `client`, `limitation`, `jf_version` |
| `provider-resource` | `provider-resources.json` | `jfrog/<provider>/resource/<name>` or `jfrog/<provider>/data/<name>`, the name as the provider spells it, or `jfrog/<provider>` for a provider that is not pinned. See [Provider resources](#provider-resources) | no | off | `checker`, `deprecated`, `resource` |
| `inert-field` | `inert-fields.json` | `repository/<field>`, a JSON name of `repo.Config` with nested names dotted (`contentSynchronisation.source.originAbsenceDetection`), optionally `@<class>` or `@<class>/<package type>` for a scoped row; `build-info/<field>`; `worker/<field>`; `request/<METHOD> <path>` for a request body; `descriptor/<section>` and `descriptor/<section>.<field path>` for the configuration descriptor. `refused` only on a `descriptor/` row | no | on | `disposition` (`derived`, a `delivered` row only), `reader` (a `delivered` row only), `evidence_class`, `source` (`xsd`, `yaml` or `both`); see [Inert fields](#inert-fields) |
| `worker-action` | `worker-actions.json` | `<ACTION NAME>` as the Workers catalogue spells it, aliases included: upper case with underscores | no | on | `ticket`, `scenario`, `phase` (an `absent` row only) |
| `webhook-event` | `webhook-events.json` | `<domain>/<event_type>`, or `<domain>` for a domain that accepts any event type (`curation`) | no | off | `topic` (a `delivered` or `partial` row only) |
| `consumer` | `consumers.json` | `graphql-field/<group>/<name>`, `mcp-tool/<group>/<name>`, `plugin-point/<group>/<name>` or `plugin-variable/<group>/<name>`, the `id` of an entry of `api/nonrest-contracts.json` verbatim; or `ui/<METHOD> <path>`, a UI route; see [Consumers](#consumers) | no | off | `caller`, `calls`, `package`, `proof_phase` (`P41`), `replacement` |
| `deviation` | `deviation-limits.json` | `DV-NNN`, the register ID of a capability-limiting deviation whose disposition is a gap | no | off | none |

A ticket that sets a kind's subject form, allows an attribute or turns `unit_evidence` on edits
the kind table `Kinds` in `schema.go` and this table together. An attribute the table limits to
some runtime values is rejected on a row with another.

### Worker actions and webhook events

`worker-actions.json` has one row per action name the Workers catalogue accepts. A name with a
producer is `delivered`; its evidence is the producer test of the action matrix,
`internal/workers/action_producers.json`, `ticket` is the matrix's hook ticket and `scenario` the
title of that ticket's `jf` scenario where the matrix has one. A name with no producer is `absent`,
`phase` is the matrix's receiving phase and its gap is owned by that phase.
`TestUnitEveryActionHasAProducer` (`internal/workers`) keeps the rows and the matrix equal; two
of the matrix's producer tests are `TestUnit` functions, so `unit_evidence` is on for the kind.

`webhook-events.json` has one row per domain and event type the webhook model accepts, and one row
`curation` for the domain that accepts any name. A pair the delivery engine has a topic for names
that topic in `topic`, the module topic string, such as `artifact.deployed`. It is `delivered`
when a delivery test subscribes to it and asserts the received payload, and `partial`, citing a
gap, when no delivery test does. A pair with no topic is `absent`.
`TestUnitEveryWebhookEventHasAProducerOrAGap` (`internal/notifications/core/delivery`) keeps the
rows, the model and the topics equal.

Neither kind has a machine contract: the specifications declare the worker and subscription
operations, not the events that fire, so `schema` is `not-applicable` on every row. No gap of
either kind is owned by a phase that the plan's Build status reports as done or qualified
(`TestUnitNoEventGapIsOwnedByAClosedPhase`).

### Inert fields

`inert-fields.json` has one base row `repository/<field>` per field of `repo.Config`, nested
fields included. A field something reads is `delivered`: `reader` is `<file>.go#<symbol>`, a
function outside `internal/artifacts/api/repo` that selects the field, and the evidence is a test
of the behaviour it drives. A field computed on every read and never stored is `delivered` with
`disposition` `derived`, and its reader may be in the model package. A field stored without effect
is `inert`, citing the gap of the phase that makes it effective, and `evidence_class` is the
research mark for what 7.x does with it. A field that is effective on some classes or package
types and inert on another has a scoped row `repository/<field>@<class>[/<type>]` for each inert
scope beside its base row. `request/<METHOD> <path>` rows are request bodies the server accepts
and discards; they cite the gap of the operation's row.

`TestUnitEveryConfigFieldIsInventoried` (`internal/artifacts/api/repo`) fails when a field has no
base row, a row names no field, a reader does not select its field or a scoped row names an
unknown class or type. Its evidence is `TestUnit` functions as well as `TestAcc`, so
`unit_evidence` is on for the kind.

`descriptor/<section>` rows are one per section of JFrog's configuration descriptor, the XSD's
top-level elements and the sections only its YAML pages document, as
`sources/descriptor-schema.json` lists them; `descriptor/<section>.<field path>` rows are one
per field of an applied section, with the entry level of a keyed section left out
(`descriptor/proxies.host`). `source` says which of the XSD and the YAML pages define the name.
A section the parser applies is `delivered`, with a `reader` in
`internal/configuration/core/descriptor` and a test there; any other is `refused`, as the parser
answers 400 for it, citing the gap of the phase that applies it. A field is `delivered`,
`refused` or `inert`. A repository section's field spelled as the JSON API spells it has no
descriptor row: its row is the `repository/<field>` row. The schema file holds names only, never
the XSD's definitions or documentation. `TestUnitEveryDescriptorSectionAndFieldIsInventoried`
(`internal/configuration/core/descriptor`) fails when the parser's applied list, the schema file
and the rows disagree.

`reviewed_notes` lists the notes of fields without effect in `docs/**/*.md` and `repo.go` that no row accounts
for, each `{path, phrase, identifier, reason}`: a Java class or metadata file the note cites, or a
note with no field to name. `TestUnitStoredOnlyNotesAreMapped` (`internal/devtools/capabilityinventory`)
fails when a note's backticked identifier has neither a row nor a reviewed note, and when a
reviewed note matches no line.

### Consumers

`consumers.json` has one row per GraphQL field, MCP tool, plugin execution point and plugin
variable that [`api/nonrest-contracts.json`](../../../api/nonrest-contracts.json) lists, the
contracts REST parity cannot see ([research 42](../../research/42-non-rest-contracts.md)). The
row's gap is owned by one of the entry's `phases`. `package` names the placeholder package that
will serve it, and each placeholder package's Status line lists exactly the owners of the gaps
its rows cite (`TestUnitNonRESTPlaceholdersAgree`). A plugin point that a Workers action can
stand in for names it in `replacement`, `worker-action <NAME>`, and its note says what the
plugin can do that the Worker cannot; the replacement does not close the point's gap
([decision 0042](../../research/decisions/0042-capability-scope-and-supersession.md)).

An MCP tool lists the calls it makes in `calls`, entries joined by `; `: `operation <subject>`
(an operation row), `consumer <subject>` (a `graphql-field` row) or `undocumented <description>`
for an endpoint JFrog does not publish. A tool that calls no platform endpoint is written
`undocumented none (<what it answers from>)`. The calls set its runtime: `delivered` only when
every call is a `delivered` operation and a test runs the tool; `partial` when every call is
delivered and nothing runs the tool, owned by P41 with `proof_phase` `P41`; `absent` otherwise,
including every tool with an `undocumented` call, owned by its toolset's P40 gap, which depends on
the gaps of the calls that are not delivered (`TestUnitMCPCallsResolve`).

`ui/<METHOD> <path>` rows are UI routes. Every route the API ledger lists under a `/ui/`
segment has one, `schema` `present`. A route the ledger lacks is `absent`, `schema` `absent`,
and `caller` names who calls it: `browser` for the console's entry `ui/GET /ui/`, or the client
and source file that opens or prints it (`TestUnitUIRoutesHaveRows`). The console's own calls
behind its pages are not rows: plan § P39 builds the console on "the same public APIs" as
automation, so the operation rows already cover them.

### Deviations

`deviations.json` classifies every row of [deviations.md](../deviations.md). It holds `next_id`,
the number the next register row takes; `retired`, each number whose row was removed, with the
issue or pull request that retired it (`by`); `skipped`, the `[first, last]` ranges below
`next_id` that never had a row; and `rows`, one per register row:

| Field | Content |
| --- | --- |
| `id` | The register ID |
| `section` | The register section the row is in |
| `limits_capability` | `true` when the row removes or refuses something a 7.x user, script or client can do; `false` otherwise. Required |
| `reason` | One sentence that justifies the value |
| `disposition` | On a `true` row only: `gap` or `replacement` |
| `gap` | With `gap`: an open gap, the one the `deviation` row of the same ID cites |
| `replacement` | With `replacement`: `name`, the newer interface; `evidence`, each `{url, mark, checked, states}` with a research mark (`[S]`, `[D]`, `[KB]`, `[J]` or `[I]`) and a `YYYY-MM-DD` date; and `migration`, the path a user takes |

`-check` fails when a register row has other than six cells or a malformed ID, an ID occurs
twice, the register's rows or its Retired numbers differ from `rows` or `retired`, a number below
`next_id` is not exactly one of live, retired or skipped, a `true` row has no valid disposition,
the `deviation` rows differ from the `gap` dispositions, any file of the repository cites a
`DV-NNN` that is neither live nor retired, or the register's generated table of deviation limits
differs from `deviations.json`. `make capability-inventory` rewrites `deviations.json` in
canonical form (rows and `retired` by ID, `skipped` ascending) and regenerates the table.

## Kind file

```json
{
  "schema": 1,
  "kind": "operation",
  "rows": [
    {
      "subject": "GET /access/api/v1/scim/v2/Users",
      "schema": "present",
      "runtime": "stub",
      "gap": "GAP-ACC-0001"
    }
  ]
}
```

The file's `schema` is 1 and its `kind` is the kind its file name belongs to. A row has exactly
one `gap`; an item with several scopes is written as one row per scope.

| Field | Required | Meaning |
| --- | --- | --- |
| `subject` | yes | Unique within the file; matches the kind's subject form |
| `schema` | yes | `present` (a committed machine contract declares the item), `absent` (none does), `divergent` (one does and it differs from JFrog's published definition), `not-applicable` (the kind has no machine contract) |
| `runtime` | yes | One of the seven values below |
| `gap` | see the rules below | The ID of an open gap in `gaps.json` |
| `evidence` | see the rules below | List of `{"path": …, "anchor": …}`; each must resolve |
| `covered_by` | `binding` only | List of `<kind> <subject>` references to other rows; a trailing `*` matches every subject with that prefix and must match at least one |
| `attrs` | no | String-to-string map. The kind table lists the attribute names each kind allows; any other name is rejected |
| `note` | no | One line in the project's own words |

A kind file has two kind-level fields beside its rows, which only the `client-workflow` file
may carry: `reviewed_limitations` (see [Client workflows](#client-workflows)) and `local_only`
(see [JFrog CLI commands](#jfrog-cli-commands)).

### Runtime values

| Value | Meaning | Rule |
| --- | --- | --- |
| `delivered` | The server does it and a test proves it | No `gap`. At least one `evidence` entry |
| `partial` | Some of the contract works | `gap` required; `evidence` optional |
| `stub` | Routed, answers the generated or hand-written 501 | `gap` required |
| `refused` | Hand-written code refuses it (501 or a 4xx naming the unsupported feature) | `gap` required |
| `absent` | Not routed, not registered, or no code | `gap` required |
| `inert` | Stored and returned, changes no behaviour | `gap` required |
| `binding` | Not a capability of its own; the rows it names own its behaviour. For an `operation`: a wildcard or all-method mount, or a second pattern for an inventoried operation. For a `refusal`: a 501 that guards a missing dependency inside an operation whose own row states what the server does | Kinds `operation` and `refusal` only. `covered_by` required. No `gap`, no `evidence` |

A row may cite only a gap that exists and is open.

### Evidence

`path` is a repository path that exists. The anchor is resolved by the path's form:

- `*.feature`: the exact title of a `Scenario:` or `Scenario Outline:`;
- `*_test.go`: a top-level function in that file whose name starts `TestAcc`. For a kind whose
  `unit_evidence` flag is on, a function whose name starts `TestUnit` also resolves. The flag
  is on for `worker-action` only.
- `*.tf`: `resource "<type>"` or `data "<type>"`, a block of that type the file declares. A
  `delivered` `provider-resource` row is proved this way only, by a file under
  `deploy/artifactweave/terraform/`, with its own type; the `terraform` job applies, plans and
  destroys every scenario there, which is what the block stands for.

The API ledger (`operations.json` under `docs/research/api-reliability/`) is never evidence,
for a row of any kind: it records what the router mounts, not what it answers. A served
operation's row cites the test that holds its status rows (`internal/app/status_test.go`
`TestAccStatusTable`, or the format suite under `test/server/artifacts/` that owns the
route), and `TestAccInventoryOperationsHaveProof` joins each spec row to that proof (API-01,
[#2394](https://github.com/weaveplatform/artifactweave/issues/2394)).

A ticket that needs another form of proof adds a resolver to the table in `validate.go`.

### Mapped and unmapped rows

A row is *mapped* when it cites an open gap, or is `delivered` or `binding`. A row that merely
exists is not mapped. The library exports that one definition as `Row.Mapped(gaps)`, with
`Inventory.Row(kind, subject)` to find a row.

A row whose `runtime` requires a gap and has none is *unmapped*. "`gap` required" has one
exception: the guard that carries the row on its unmapped list says so. `Validate` takes a
predicate `listed(kind, subject string) bool`; an unmapped row the predicate accepts is not a
problem. A guard's unmapped list is the only way to be unmapped: no flag, environment variable
or comment relaxes a rule.

## Unmapped lists

An unmapped list belongs to a guard, not to this schema. It names the items the guard found
with no mapped row when the guard was introduced, so that the guard can be strict about
everything else from its first day. The rules live in `internal/devtools/capabilityguard`.

| List | File | Guard | Items |
| --- | --- | --- | --- |
| `gaps` | `unmapped-gaps.json` | Gap guard (GRD-01, [#2544](https://github.com/weaveplatform/artifactweave/issues/2544)) | Stubs, product refusals and absences, missing routes, parity exceptions and refusal sites |
| `clients` | `unmapped-clients.json` | Client guard (GRD-03, [#2546](https://github.com/weaveplatform/artifactweave/issues/2546)) | Provider resources and data sources, and the publish and install cells of each registered format and class pair |

`gaps` and `clients` are the registered list names (`ListNames`). An `unmapped-*.json` file under
any other name fails the check: a new list is accepted only when the same pull request registers its
name, which is a reviewed code change.

```json
{
  "schema": 1,
  "keys": [
    "operation GET /worker/api/v1/workers",
    "refusal internal/app/router.go#NewRouter"
  ]
}
```

The file is decoded strictly. `schema` is 1; `keys` are sorted and unique; each key is
`<kind> <subject>` with a registered kind. A key may name an item that has no row yet and
whose kind file does not exist yet. Keys hold spaces, braces and colons and are compared as
exact strings.

- **What a key does.** A listed item may have no row, or a row that is not mapped. For a row
  whose `runtime` requires a gap and has none, the key is the predicate `Validate` takes.
- **Stale keys.** A key whose row is mapped, and a key whose item is no longer a gap and has
  no row, fail the check until the key is removed.
- **A list only shrinks.** In CI the check compares each list with the merge base
  (`-check -base <commit>`); a key the head adds fails. A list that is absent at the base is
  not growth, which is what lets the pull request that registers a list introduce it. A
  ticket that maps items removes their keys in the same pull request and adds none.
- **The generator.** `go run ./tools/capabilityinventory -write-unmapped gaps` (or `clients`)
  rewrites the list as the items that have no mapped row. It is for the pull request that introduces or
  shrinks a list; CI never passes it.

## Changing a row or a gap: when a change record is required

In CI the check compares the inventory with the merge base (`-check -base <commit>`). A change
that could make a capability disappear needs a record in `changes.json`, added in the same
pull request (GRD-02, [#2545](https://github.com/weaveplatform/artifactweave/issues/2545)).

```json
{
  "schema": 1,
  "changes": [
    {
      "subject": "GAP-ACC-0001",
      "change": "moved",
      "from": "P22",
      "to": "P24",
      "reason": "SCIM waits for the identity provider work of P24.",
      "evidence": "docs/implementation/plan.md"
    }
  ]
}
```

| `change` | When | `subject` | `from` | `to` |
| --- | --- | --- | --- | --- |
| `"moved"` | A gap's `phase` differs | Gap ID | The gap's `phase` at the base | Its `phase` at the head |
| `"reaccepted"` | A gap's `acceptance.path` or `anchor` differs | Gap ID | `<path>#<anchor>` of `acceptance` at the base | `<path>#<anchor>` at the head |
| `"reopened"` | A gap goes from `closed` to `open` | Gap ID | omitted | omitted |
| `"removed"` | A row at the base is absent at the head | `<kind> <subject>` of the row at the base | omitted | omitted |
| `"renamed"` | A row at the base is absent at the head because its subject changed | `<kind> <subject>` of the row at the base | omitted | `<kind> <subject>` of a row at the head that was not at the base |
| `"rehomed"` | A row's `gap` changes from one ID to another | `<kind> <subject>` | The gap ID at the base | The gap ID at the head |
| `"regressed"` | A row's `runtime` goes from `delivered` to any other value | `<kind> <subject>` | `delivered` | The `runtime` at the head |

- **Fields.** `reason` says why, in the project's own words. `evidence` is a repository path,
  optionally followed by `#fragment`. A field the table marks omitted must be absent. No pull
  request number goes into a record: it is not known when the commit is written.
- **Form.** The file is decoded strictly and kept in canonical form: two-space indent, the
  keys in the order above, records in file order and never sorted, one trailing newline.
- **Append-only.** A record at the merge base may not be removed, edited or reordered.
- **Checked once.** A record is held to the change it describes, and its evidence path must
  exist, only in the pull request that adds it. A new record that explains no change fails. A
  record already at the base is checked for form only.
- **A gap is never deleted.** A gap at the base that is absent at the head fails whatever
  records exist: a gap is closed, never removed. A reused number shows as a gap whose phase
  and acceptance test changed, which is why those two fields need a record.
- **No record needed.** Adding a row or a gap; editing a gap's `title`, `current`, `contract`
  or `depends_on`, the `proves` sentence of its acceptance test, or a row's `note`; moving a
  row to `delivered` with evidence; closing a gap with `closed_by`.

A refusal row's subject holds a function name, so renaming the function removes one row and
adds another: that is a `renamed` record whose `to` is the new `<kind> <subject>`.

## Gap register

`gaps.json`:

```json
{
  "schema": 1,
  "areas": {"ACC": "Access: identity, authentication, tokens, SCIM, projects"},
  "gaps": [
    {
      "id": "GAP-ACC-0001",
      "title": "SCIM user and group provisioning",
      "current": "The 16 /access/api/v1/scim operations answer the generated 501.",
      "contract": ["https://docs.jfrog.com/…", "docs/research/05-platform-identity-and-security-apis.md"],
      "phase": "P22",
      "depends_on": ["P21"],
      "acceptance": {
        "path": "test/acceptance/features/scim.feature",
        "anchor": "An identity provider provisions and deactivates a user",
        "proves": "A SCIM client creates, updates and deactivates a user and the user's tokens stop working."
      },
      "status": "open"
    }
  ]
}
```

(The example is compact; the canonical form below writes one list item per line.)

| Field | Rule |
| --- | --- |
| `id` | `GAP-<AREA>-<NNNN>`; `<AREA>` is a key of `areas`; `<NNNN>` is four digits. Within an area the numbers are exactly 0001 to N with no hole, so a row is never deleted. A closed gap keeps its row for ever |
| `title` | One line, the project's own words |
| `current` | What artifactweave does today, one or two sentences |
| `contract` | At least one entry. Each is an `https://` URL, or a repository path that exists, optionally followed by `#fragment` |
| `phase` | Exactly one phase. `docs/implementation/plan.md` has a heading `## <phase>: ` |
| `roadmap_row` | Required while the directory holds `roadmap.json`: the `CAP-NNNN` ID of the [roadmap row](#roadmap-rows) the gap belongs to. The row exists, and `phase` is one of the row's `phases` |
| `depends_on` | Always present, may be `[]`. Each entry is the `id` of another gap or a phase that resolves as `phase` does. No gap depends on itself, directly or through other gaps |
| `acceptance` | `path` ends `.feature` or `_test.go` and lies under `test/`, `internal/`, `pkg/` or `api/`, or is a `.tf` file under `deploy/artifactweave/terraform/`; `anchor` is the scenario title or `TestAcc…` function that will prove the gap closed; `proves` is one sentence. Neither `anchor` nor `proves` may be empty, whatever the gap's status: a gap names the test that would close it. While the gap is open the file and anchor need not exist. Once it is closed they must resolve as evidence does |
| `status` | `open` or `closed` |
| `closed_by` | Required when `closed`, forbidden when `open`: the number of the pull request that delivered it |

A gap may be cited by rows of several kinds; a gap's kinds are derived from the rows that cite
it and are not stored. One gap normally covers many rows (all SCIM operations, not one gap per
operation). An open gap that no row cites, and a closed gap that a row still cites, both fail.
"Later" without an owner is not a disposition: every gap has one owning phase that the plan has
a heading for.

### Areas

An area is a namespace for IDs. Each key matches `[A-Z]{2,8}`; adding one is a reviewed edit to
`areas` in `gaps.json`.

| Area | Covers |
| --- | --- |
| `ACC` | Access: identity, authentication, tokens, SCIM, projects |
| `API` | REST operations of Artifactory core and the platform not covered by another area: items, search, builds, system and configuration, import and export |
| `FMT` | Package formats and repository classes |
| `REP` | Remote, virtual, replication and federation behaviour |
| `DIST` | Distribution, release bundles and Release Lifecycle Management |
| `GOV` | Evidence, AppTrust and Unified Policy |
| `SEC` | Xray, Advanced Security, Curation and Catalog |
| `WRK` | Workers runtime and API |
| `EVENT` | Workers actions without a producer and webhook event types without a topic |
| `OPS` | Operations: database, high availability, backup, observability, external integrations |
| `EST` | Estate and hosted services: Mission Control, MyJFrog, JFConnect, bridges, Pipelines |
| `UI` | Web console and UI-only routes |
| `NONREST` | Consumers REST parity cannot see: GraphQL, MCP tools, user plugins |
| `CLIENT` | Native-client and JFrog CLI workflows |
| `PROVIDER` | Terraform provider resources and data sources |
| `FIELD` | Stored-but-inert fields |
| `DEV` | Recorded deviations that are capability limits |

**Choosing an area.** Choose by the kind of gap, not by who will close it: an area implies no
owner, which is the `phase`. Take the most specific area that describes what is missing; `API`
is for REST operations that no other area covers. A gap keeps its ID, and so its area, for
ever, even when its phase moves.

### Gap IDs are never reused

- The contiguity rule is what makes "never reused" checkable without history: within the file
  an ID cannot be freed. Deleting the highest-numbered gap and reusing its number is invisible
  to this checker; the change guard catches it against the merge base.
- Two open pull requests can both take the same next ID. The one that rebases second renumbers
  its new gaps and the rows that cite them. Those IDs were never on main, so this is not reuse.

## Roadmap rows

The four capability tables and the supersession register of the
[capability roadmap](../capability-roadmap.md) are renderings of two files here. Each table
lies between `<!-- capability-inventory:begin <table> -->` and
`<!-- capability-inventory:end <table> -->`, where `<table>` is `delivered`, `ownership`,
`type-class`, `new-type` or `supersession`. `make capability-inventory` rewrites the
tables; `-check` fails on a difference and names the table and the row.

```json
{
  "schema": 1,
  "next_id": 85,
  "retired": [],
  "rows": [
    {
      "id": "CAP-0015",
      "table": "ownership",
      "cells": ["SCIM user/group provisioning, …", "Generated endpoints remain unimplemented; …", "P22"],
      "phases": ["P22"]
    }
  ]
}
```

**IDs.** A capability row's ID is `CAP-NNNN`, four digits; a supersession row's is `SUP-NN`,
two digits. An ID is assigned once, from `next_id`, and never reused: a withdrawn row's ID
goes to `retired`, and no row takes a retired ID. An ID holds no phase, so a row keeps its ID
when its owner changes.

| Field | `roadmap.json` | `supersessions.json` |
| --- | --- | --- |
| `schema` | 1 | 1 |
| `next_id` | Above every assigned and retired number | The same |
| `retired` | Withdrawn `CAP` IDs, sorted | Withdrawn `SUP` IDs, sorted |
| `rows[].id` | `CAP-NNNN` | `SUP-NN` |
| `rows[].table` | `delivered`, `ownership`, `type-class` or `new-type` | Absent: every row is the register's |
| `rows[].cells` | The row's cells after the ID, as the roadmap shows them: 2 for `delivered`, 3 for the others | The register's 3 cells |
| `rows[].phases` | Every phase the row's owner cell names, at least one, each a phase of the plan's [Build status](../plan.md#build-status) table | Absent |
| `rows[].types` | On a `type-class` or `new-type` row only, and required there: its package types as `package-format-inventory.json` spells them | Absent |

The files are kept in canonical form: two-space indent, the keys in the order above, the rows
in file order, which is the order of the rendered table and is never sorted, and one trailing
newline. A new row is appended to its table's rows.

**Rules.** The check applies four groups of rules:

- **Render.** Each table between its markers equals its rendering: an `ID` column first, the
  row's cells, and on the four capability tables a last column `Gaps`, the number of gaps whose
  `roadmap_row` is the row. A cell's `|` is written `\|`.
- **IDs.** The ID rules above, in both files.
- **Join.** Every gap in `gaps.json` has a `roadmap_row`; it names a row of `roadmap.json`; the
  gap's `phase` is one of that row's `phases`. Choose the row by the gap's capability, not by its
  phase alone.
- **Classes.** On a `type-class` or `new-type` row, the classes of the second cell up to its
  first `;` (`L/R/F` is `LRF`) equal the `classes` of each of its `types` in
  [`package-format-inventory.json`](../package-format-inventory.json).

## Operations

`operations.json` holds one row for each operation of the eight bundled specs, one for each
operation that `api/oracle-inventory.json` lists and no spec declares, and one for each route
the router serves that no spec declares ([Bindings](#bindings)), so the inventory and the API
ledger hold the same routes.
`TestAccCapabilityInventoryOperations` (`internal/app`) holds the rows to the committed API
ledger, the catalogue and the parity baseline; it reads the ledger and never recomputes it.

| Row | `subject` | `schema` | Attributes |
| --- | --- | --- | --- |
| Spec operation | The ledger's `route`, verbatim | `divergent` when the parity baseline has findings for the operation's catalogue key, otherwise `present` | `spec`, `operation_id` and `ledger_state` copy the ledger row; `oracle_key` is the method and the path with every parameter written `{}`, present only when the catalogue has that key |
| Oracle-only operation | The catalogue `key`, verbatim; a key two families list is one row | `absent` | `origin` = `oracle` and nothing else |
| Research row | The method and path, parameters written `{}` | `absent` | `origin` = `research` and the attributes of [Research rows](#research-rows) |

The join to the ledger is by `route` and never by a normalised form, so two spec operations
that differ only in a parameter name stay two rows.

| Ledger `state` | `runtime` the test allows | Evidence |
| --- | --- | --- |
| `implemented` | `delivered`, `partial` | The test that holds its status rows |
| `partial: handwritten override of generated operation` | `delivered`, `partial` | The test that holds its status rows |
| `partial: native dispatch; supported modes follow the contract` | `delivered`, `partial` | `delivered` needs a scenario or `TestAcc` anchor |
| `partial: handler enforces the contract's limitations` | `partial` | not applicable |
| `stub: 501` | `stub` | not applicable |
| none (an oracle-only row) | `absent`, or `delivered` or `partial` with a scenario or `TestAcc` anchor | A scenario or `TestAcc` anchor |

A `partial` row always cites a gap; it may not rest on an unmapped list, whose keys do not
carry a row's `runtime`. A row for an operation that no longer exists fails the test: remove
it with a `removed` change record.

`make capability-inventory-sync` runs `-sync operations` beside the formats sync. It creates
a missing row with the default `runtime`: `delivered` with no evidence for `implemented` and
the hand-written override, which the check rejects until the row cites the test that holds
its status rows, `stub` for `stub: 501`, `absent` for an
oracle-only row, and `partial` with no gap for the other two states, which the check rejects
until a reviewer decides the row. On an existing row it rewrites `schema` and the attributes,
dropping one that no longer applies, and keeps `runtime`, `gap`, `evidence`, `covered_by` and
`note`. It never deletes a row, and a second run changes no file.

## Research rows

A research row is an operation, or a contract on a route, that JFrog's documentation,
release notes or client source show and that neither a spec nor the catalogue holds. Its
`attrs.origin` is `research`, its `schema` is `absent`, and it cites a gap. The operations
sync never creates, changes or deletes one; `TestAccCapabilityInventoryOperations` accepts it
in J6. When the owning phase adds the path to `api/src/`, `-sync operations` creates the
ledger-form row, and that phase's pull request moves the gap to it.

| Attribute | Content |
| --- | --- |
| `source_class` | The class of the source that shows the operation exists: `S`, `D`, `KB`, `J` or `I` ([research README](../../research/README.md)) |
| `handoff` | The decision, four digits, that handed the contract to P20 |
| `applicability` | `served`: the latest 7.x serves it; `superseded`: 7.x replaced it; `not-established`: only observation can tell |
| `applicability_evidence` | The class of that answer; required with `applicability` |
| `replacement` | Required with `superseded`: the replacement's name. MAP-02 ([#2560](https://github.com/weaveplatform/artifactweave/issues/2560)) validates it; until then the row keeps its gap |
| `question` | Required with `not-established`: the URL of the comment on [#216](https://github.com/weaveplatform/artifactweave/issues/216) that asks it |

A contract that is not a route of its own, such as a system property or a query grammar,
takes its answer on the route whose answer it changes. When the ledger has that route, its
row carries `handoff` and the answer without `origin`, is `partial` and cites the gap; the
sync keeps those attributes as it keeps `runtime`. A `research` row on a spec row fails.

Two source files list what the rows must cover:

- `sources/distribution-operations.json`: decision 0023's whole operation set, the specified
  operations of `distribution.openapi.yaml` and the Artifactory-side bundle, retention and
  trusted-key operations, and those found outside the specification, each with its `subject`,
  `source`, `source_class` and `in_spec`, and the jfrog-client-go version read.
  `TestUnitDistributionOperationSetIsMapped` holds every specified row to an entry and every
  entry outside the specification to a research row that cites an open gap.
- `sources/decision-handoffs.json`: one entry per contract that decisions 0034, 0037, 0038,
  0040 and 0041 handed to P20, with its decision, path, rows, gap and owning phase.
  `TestUnitDecisionHandoffsAreMapped` holds each row to the gap, the `handoff` and an answer,
  and the gap to the phase. `TestUnitNoDecisionHandsWorkToP20` keeps the six records from
  handing work to P20 again.

## Bindings

A ledger row without a `spec` is a route the production router serves that no spec declares.
Its row's `subject` is the ledger's `route`; `attrs.ledger_state` and `attrs.handler` copy the
ledger's `state` and `handler`. The unit of review is the pattern: every method bound under
one pattern takes the same decision, and a method the handler rejects is still the same
binding.

A `binding` is not a claim that anything works. It moves the question to the rows it names,
in one of two forms of `covered_by`, never mixed on one row:

- `operation <route>`: the route is a second chi pattern of that spec operation. The router
  registers a trailing path parameter twice, as one segment and as a wildcard, so one spec
  operation is served under two patterns.
- `format-class <type>/*`: the route is a native protocol mount, whose handler is in a package
  under `internal/artifacts/ecosystem/` or is a `pkgroute` mount. One reference for each
  package type that package serves, found through `route_file` in
  `docs/implementation/package-format-inventory.json`. The format and class rows own what the
  mount does.

`TestAccCapabilityInventoryOperations` holds these rows as well:

| Rule | Requirement |
| --- | --- |
| K1 | Every ledger row without a `spec` has a row with the two attributes |
| K2 | A route served by `notSupported` is `refused`, and one served by `notFound` is `absent`. A route in ledger state `stub: 501` that is the second pattern of no spec operation is `stub` |
| K3 | Any other such row is `binding`, `delivered` or `partial` |
| K4 | An `operation` reference names a spec operation with the same method for which the row's pattern is one of `httpkit.ChiPatterns` of the spec path. A route for which such an operation exists must be a `binding` to it, whatever its handler and ledger state: the spec operation's own row states the answer, and a 501 there is held to a gap by that row |
| K5 | A `delivered` row has a scenario or `TestAcc` anchor; the ledger does not resolve these states |
| K6 | A `partial` row cites a gap |

A route that is neither a second pattern nor a native mount is an operation in its own right:
`schema: absent` when JFrog documents it and no spec declares it, `schema: not-applicable`
for an artifactweave-only route; then `delivered` with an anchor, or `partial` with a gap. A
compatibility sink, which answers so that a client does not fail and does no work, is
`partial` and cites the gap of the capability it stands in for.

On a row without a `spec` the operations sync sets `schema`, `runtime`, `covered_by` and
`evidence` only when it creates the row. The defaults are tried in this order: `binding` to
the spec operations K4 finds; K2's value; `stub` for another route in state `stub: 501`;
otherwise `partial` with no gap. On an existing row it rewrites `attrs.ledger_state` and
`attrs.handler` only, and keeps `schema`, `runtime`, `gap`, `evidence`, `covered_by` and
`note`: this is the one row type whose `schema` a person sets. When a refactor renames a
handler symbol, `make api-ledger` then `make capability-inventory-sync` update the attribute
and no decision is lost.

The gap guard accepts `binding` beside `stub` for a ledger row in a stub state that has no
`spec` and that K4 binds to a spec operation in the same state; every other stub item
requires `stub`.

## Stubs and refusals

Every place where artifactweave answers "not implemented" names the gap that owns it.
`TestAccCapabilityInventoryOperations` holds the operations to it:

| Rule | Requirement |
| --- | --- |
| S1 | Each route of `distributionRetained` (`internal/app/distribution_test.go`) cites a gap whose `phase` is the phase that list gives. The phase a retained operation moved to is stated there, in its spec description and in its gap, and the three agree |
| S2 | Every `operation` row with `runtime: stub` cites a gap |
| S3 | Every row K2 fixes as `refused` or `absent` cites a gap, and the methods of one pattern cite the same gap |

A gap groups the stubs a later phase delivers as a unit: the sixteen SCIM operations are one
gap. Its `current` names the status and the message a client receives today.

`refusals.json` holds one row for each function the gap guard's detector reports: a top-level
function or method of hand-written production code that refers to `apierror.ErrNotImplemented`,
`apierror.NotSupported` or `http.StatusNotImplemented`. `schema` is `not-applicable`. The
attribute `status` is the HTTP status the client receives, three digits, read from the function
by a person; no guard compares it, and the row stores no count of sites. Read the condition,
not the return, and choose:

| Runtime | When |
| --- | --- |
| `refused` with a `gap` | The function declines a capability: a mode, a class, a parameter, a repository type. Reuse the gap of the operation it sits in when the cause is the same |
| `delivered` with a scenario or `TestAcc` anchor | The refusal is the target's own documented behaviour and the anchored test asserts it. `note` names the source |
| `binding` with `covered_by` | The 501 is reached only when a dependency is not wired, or the function is a call site of `notSupported` or `handwrittenStub`. `covered_by` names the operation rows the function serves, or `format-class <type>/*` for a native handler; those rows state what the server does |

A function that only declares or forwards the answer, or that reads a status an upstream sent,
is not a refusal: it gets no row and an entry with its reason in `notRefusals`
(`internal/devtools/capabilityguard/gaps.go`).

## Parity baseline

`api/parity-baseline.json` lists what the comparison with JFrog's published definitions
accepts: operations no spec declares (`missing`) and findings on operations a spec declares
(`divergent`). Each entry is explained here, and the gap guard holds it to a row.

A `missing` key is the subject of an `origin: oracle` operation row. Assertion P1 of
`TestAccCapabilityInventoryOperations` requires that row to cite a gap. One gap covers the
operations of a product that one phase delivers as a unit, and `current` states what the
server answers for those paths today.

A finding is a `parity-exception` row in `parity.json`. `make capability-inventory-sync`
writes one row for each finding, its subject the baseline key, ` :: ` and the finding, byte
for byte, with `schema: divergent` and the attribute `operation`: the subject of the one
spec operation row whose `oracle_key` is the baseline key. None or several such rows is a
sync error that names the key. A row whose finding has left the baseline is deleted. The
sync keeps `runtime`, `gap`, `evidence`, `note` and `deviation` of an existing row; a new
row is `partial` with no gap. The direction of every finding is the same: JFrog's definition
has the parameter, response or property, and the artifactweave spec does not.

| Decision | Row |
| --- | --- |
| The difference is owed, or is not yet settled | `partial` with a `gap` whose `current` names the missing parameter, response or property. Findings of one cause share one gap |
| The difference is deliberate and the maintainer has approved that classification | `delivered`, with `deviation` naming the DV row of `docs/implementation/deviations.md` and an anchor to the test that asserts artifactweave's answer |

`deviation` stands on a `delivered` row only, and a `delivered` row must have it. A DV row
that already describes a finding does not classify it: until the maintainer approves, the
row stays `partial` with its gap.

## Format and class pairs

`formats.json` holds one `format-class` row for each pair of a package type and one letter of
its `classes` in `docs/implementation/package-format-inventory.json`, keyed `<type>/<L|R|V|F>`.
That file is held to `repo.AllowedPackageTypes` by `tools/formatinventory`, so its classes are
the registered pairs. A registered class is not native support: a pair is `delivered` only on
an acceptance scenario or `TestAcc` test in which the format's native client publishes to or
resolves from a repository of that class. A repository create or a generic item upload is not
evidence. F means one-node behaviour; cross-peer convergence belongs to P13.

The attribute `client` is the format inventory's `client`. `recipe` is `publish`, `install` or
`publish,install`: which of `publish.classes` and `install.classes` of
`docs/client-recipes/src/<type>.json` name the pair's class. It is absent when neither does or
the type has no recipe.

The rules apply whenever the format inventory exists under the root:

| Rule | Requirement |
| --- | --- |
| F1 | Every registered pair has a row with `schema: present` |
| F2 | A row whose pair is not registered has `schema: absent`, `runtime: absent` and a gap. Such a row records a class JFrog documents and the repository API rejects. A pair JFrog and artifactweave both refuse has no row: that is a compatibility rule, not a gap |
| F3 | A `delivered` row for class V has at least one evidence entry equal to a `virtual_evidence` entry of kind `client` of its type. A V pair proved only by a `server` anchor is `partial` |
| F4 | Every registered pair of a type whose format-inventory `status` is `gap` or `planned` is `partial` and cites a gap; none is `delivered` |
| F5 | A `delivered` row's evidence paths are each the type's `evidence` file, a `virtual_evidence` path of the type, or an `evidence[].path` of its recipe. A scenario in another file is added to the recipe's `evidence` (and `make client-recipes` run), not excused here |

F4 says the type has no retained native-client proof per class: no recipe, or no client
evidence. It does not say nothing runs. Such a row may carry `evidence` for what already runs,
and its gap's `current` states that apart from what is missing. `releasebundles` is the case
today: its status stays `planned` because `tools/clientrecipes` requires a recipe for every
`native` or `core` type and it has none. `releasebundles/L` and `releasebundles/F` are
`partial`, carry evidence in `test/acceptance/features/release_bundles.feature` (the v1
signing, storage and distribution P15 delivers) and cite one gap owned by P24 for the missing
client recipe and per-class proof.

`make capability-inventory-sync` runs `-sync formats` and then the rewrite. For each registered
pair the sync creates a missing row with `schema: present`, the two attributes and a default
`runtime`: `delivered` with the type's `client` virtual anchors for a V pair of a type whose
status is `native` or `core`, otherwise `partial` with no gap, which the check rejects until a
reviewer decides the pair. On an existing row of a registered pair it rewrites `schema` (to
`present`), `attrs.client` and `attrs.recipe`, and keeps `runtime`, `gap`, `evidence` and
`note`. It leaves a row whose pair is not registered untouched, attributes included, and never
deletes a row; F2 judges such a row in `-check`. A second run changes no file.

## Client workflows

`client-workflows.json` holds one `client-workflow` row for each publish and install cell the
client guard computes: each class letter of each format-inventory row, with `publish` and
`install`, except `publish` to a remote repository. It also holds a row
`<type>/limitation/<slug>` for each recorded client limitation that is a gap and explains no
cell. `schema` is `not-applicable` on every row: a client workflow has no machine contract.

A cell is `delivered` only when its recipe claims the class for the operation and the
evidence is a scenario or `TestAcc` test in which the native client performs the operation
against a repository of that class; a recipe claim alone is not a passed run. A claimed cell
with no such test is `partial` with a gap, and an unclaimed cell is `partial`, `refused` or
`absent` with a gap, as the server behaves today. Where the pair's `format-class` row cites a
gap for the same missing proof, the cell cites that gap.

A limitation sentence is one element of a recipe's `limitations` array. Its reference is
`<type>#` and the first 12 hex characters of the SHA-256 of the element's bytes as decoded
from JSON, so an edited sentence is reviewed again. Each sentence is either a gap, named in
`attrs.limitation` of the cell row it explains or of a limitation row, or no gap, listed in
`reviewed_limitations` as `{"ref": "<type>#<hash>", "reason": "<one line>"}`.
`TestUnitEveryRecipeLimitationIsReviewed` fails while a sentence is neither.

| Attribute | Meaning |
| --- | --- |
| `recipe` | The type's recipe source, `docs/client-recipes/src/<type>.json`; on every row of a type that has one and on no row of a type that has none (`releasebundles`) |
| `client` | The format inventory's `client` of the type; on every cell row |
| `limitation` | A limitation reference; optional |

The rules apply whenever the format inventory exists under the root:

| Rule | Requirement |
| --- | --- |
| C1 | The subject has one of the kind's forms |
| C2 | `attrs.recipe` is an existing file under `docs/client-recipes/src/` and is the type's own recipe |
| C3 | A `delivered` row's evidence paths are each the type's `evidence` file, a `virtual_evidence` path of the type, or an `evidence[].path` of its recipe: rule F5 of [Format and class pairs](#format-and-class-pairs) |
| C4 | The row's type is in the format inventory; `attrs.recipe` is present exactly when the type has a recipe source |
| C5 | A cell row's `attrs.client` is the format inventory's `client` of the type |
| C6 | `attrs.limitation` is the reference of a limitation sentence of the type's recipe |
| C7 | Each `reviewed_limitations` entry has a non-empty `reason` and a `ref` that is the reference of a limitation sentence of a recipe |

Rules C2 to C6 do not apply to a `jf/` row, which is no package type's.

### JFrog CLI commands

`sources/jf-commands.json` lists every command path of the pinned `jf`
(`.github/actions/jfrog-cli/action.yml`) as `{"client": "jf", "version": "…", "commands":
[{"path": "rt upload", "aliases": ["u"]}, …]}`, sorted by path. It is generated from the binary
and never edited by hand: `go run ./tools/capabilityinventory -jf-commands <jf>` walks
`jf --help` and `jf <path> --help` for every name the help lists, recording each leaf and each
namespace whose own options hold more than `--help` (`jf api`). The `acceptance` job's step
`JFrog CLI command inventory` runs the same walk with `-check` against the binary the action
installs, and fails, naming each path, when the list is stale; a `jf` bump therefore cannot
merge until the list is regenerated and every new command is mapped.

Each command path has exactly one row `jf/<path with slashes>` (`jf/rt/upload`) or one
`local_only` entry, and nothing names a path the list lacks:

- a command a scenario runs is `delivered`, its evidence the feature file and the scenario's
  exact title; the scenario has a step `I run jf "…"`, `I run jf Python "…"`,
  `I run jf dotnet client "…"`, `within <n> seconds jf "…"` or `I run jf setup apt "…"` (which
  runs `jf setup`) whose command line starts with the path, its last name given by name or alias;
- a command no scenario runs whose calls are served is `partial` with a gap whose `current`
  says "served; no `jf` run proves this command";
- a command whose calls are not served is `absent`, `refused` or `partial` with the gap that
  the call's `operation` row cites, or a `CLIENT` gap where no row does;
- a completion, configuration-only, plugin-management or help command that makes no call to
  the platform is a `local_only` entry `{"path": "<command path>", "reason": "<one line>"}`
  and has no row.

Every `jf/` row carries `attrs.jf_version`, the list's `version`; no other row does.
`TestUnitEveryJFCommandHasARow` holds the rows to the list on every OS; `-check` rejects a `jf/`
row without `jf_version` and a `local_only` entry without a path or reason.

## Provider resources

`provider-resources.json` holds one row for every resource and data source name of the pinned
JFrog providers in `sources/provider-schema.json`, and one row `jfrog/<provider>` for each
provider of the Terraform Registry's jfrog namespace that is not pinned.
`sources/jfrog-providers.json` lists that namespace's providers, as `{"source": …,
"retrieved": "<date>", "providers": [ … ]}`, names only, sorted.

- A name a scenario under `deploy/artifactweave/terraform/` declares is `delivered`, its
  evidence a declaring `.tf` file and the block anchor. A configure step is not a resource:
  only an apply proves one.
- Any other resource is `partial` (its calls are served; no scenario applies it), `stub`,
  `refused` or `absent`, with a `PROVIDER` gap; where the `operation` rows behind it cite a gap,
  the provider gap names that gap in `depends_on`.
- A data source of a repository resource names it in `attrs.resource`; it cites the resource's
  gap when the resource has one, and otherwise the gap of the data sources no scenario reads.
- A provider-level row is `absent`, never `delivered`, with a gap of the owning phase.
- A name the provider deprecates keeps its row with `attrs.deprecated` = `true`.

A gap's acceptance may be a scenario file, a `.tf` file under `deploy/artifactweave/terraform/`
whose anchor is the block that will prove the gap closed.

| Attribute | Meaning |
| --- | --- |
| `checker` | The `test/terraform/check-*.py` that pins the resource, an existing file |
| `deprecated` | `true` when the provider's schema deprecates the name |
| `resource` | On a data source row only: the subject of its resource's row |

GRD-03's client guard requires a row for every name, so a provider bump that adds a resource
type fails `-check` until the bump's pull request adds the type's row with a gap and a phase.
`TestUnitProviderRowsFollowTheScenarios` holds the rows to the scenarios,
`TestUnitEveryJFrogProviderIsOwned` the provider-level rows to the registry list and their
phases, and `TestUnitProviderNamesLeaveTheUnmappedList` keeps the provider names off
`unmapped-clients.json`.

## Canonical form

Two-space indent; rows sorted by `subject` and gaps by `id`; the keys of a row and of a gap in
the order of the field tables above (a row: `subject`, `schema`, `runtime`, `gap`, `evidence`,
`covered_by`, `attrs`, `note`); `attrs` keys sorted by name; `reviewed_limitations` after
`rows`, sorted by `ref`, then `local_only`, sorted by `path`; empty optional fields omitted; one trailing newline. `-check` fails
when a file is not byte-identical to its canonical form. `make capability-inventory` rewrites
every file in it.

## How to add a row

1. For a new gap, run `go run ./tools/capabilityinventory -next <AREA>` to get the next free ID,
   such as `GAP-ACC-0001`, and add the gap to `gaps.json` with every field of the table above.
2. Edit the kind's file: add the row, citing the gap, or as `delivered` with evidence that
   names an existing test.
3. Run `make capability-inventory`. It rewrites the JSON files in canonical form, regenerates
   [capability-gaps.md](../capability-gaps.md) and prints every problem of the inventory's own
   rules, as `-check` would: a row an unmapped list names is not one.
4. Commit the JSON and the Markdown together. `go run ./tools/capabilityinventory -check` is
   what CI runs.

When a gap is delivered, close it in place: set `status` to `closed` and `closed_by` to the pull
request's number, and move its rows to `delivered` with evidence. The gap's row stays.
