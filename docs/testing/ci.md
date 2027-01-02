# CI

This page describes the workflows in `.github/workflows/` through the current implementation and distinguishes
the jobs later phases of the [implementation plan](../implementation/plan.md) will add.

The [P9 qualification ledger](phase9-signoff.md) records the integration order,
native/security evidence and full combined-tree sign-off. Its phase-exit gate is
distinct from passing individual feature PRs. [#673](https://github.com/weaveplatform/artifactweave/issues/673)
tracks CI selection. Documentation, one mapped format, and deployment-only
changes use scoped profiles; release candidates and uncertain changes run full.
The [P9b qualification ledger](phase9b-signoff.md) records the five new
format/class/client rows and the final combined-tree gate separately from P9.
The [P9c CI qualification ledger](phase9c-ci-signoff.md) retains representative
PR lane selection, exact test inventories and the completed full-run sign-off
required by #810.

## Go test kinds

Every top-level Go test declares its kind in its name. `TestUnit...` checks
isolated, in-process logic with controlled fakes; `TestAcc...` checks HTTP/API
behavior, protocol or storage contracts, application startup, real dependencies
and native clients. A package or `_test.go` file may contain both kinds.
Subtests inherit the kind of their top-level test; their display names need no
prefix. Classifying a test changes its name only, not its assertions or
fixtures. `make test-names` uses Go's parser to check all tracked application
test files under `api/`, `internal/`, `pkg/`, `test/` and `tools/`, including
platform-specific and build-tagged sources; `go run ./tools/testnames -json`
prints the complete inventory. `make test`, `make accept-go` and `make accept`
run the guard. The `Select CI tests` job runs it before planning any profile.

Go reserves `TestMain` for a package hook. Its reviewed owners are
`internal/access/core/authn`, `internal/app/workers_context_test.go`,
`internal/workers/adapters/sandbox/host` and
`internal/workers/adapters/sandbox` (three-OS Go matrix; the worker context and sandbox tests re-execute the test
binary as a `worker-host` helper, for the workers limit tests and the helper pool tests),
`test/acceptance` (Linux native acceptance), and `test/platform`
(real-cloud platform scenarios). The reviewed fuzz targets listed in
[the campaign record](../security/fuzz-campaigns.md) and in `fuzzOwners`
retain Go's required names and run their seed corpora in the three-OS Go test
matrix. The guard fails when an unclassified test or an unowned hook or fuzz
target appears. The unit lane executes `^TestUnit` on three operating systems
and runs the reviewed `Fuzz` seed corpora separately. The Linux package acceptance
lane executes `^TestAcc`; native feature partitions execute the exact
`TestAccFeatures` entry point and use godog tags to select format scenarios.
The full core native job runs the other acceptance-harness `TestAcc` entry
points once. Two Terraform controls run in a second Go process with its own
deadline. The package selector uses reviewed ownership and the reverse
import graph. In a shared directory of the [ownership inventory](server-test-ownership.md),
one that is a `shared_files` key, a narrow PR selects only the entry points in
the files that `format_dependencies` lists for the changed format. Today those
files lie in `internal/app`, beside the router, and in the module suites
`test/server/access` and `test/server/artifacts`. The impact job retains the exact
selected test names as a `test-selection` artifact and reports selected and
skipped lane reasons in its summary.

The existing required core native lane owns the Go `@proxy_services` scenario
under `@goproxy`/`@go`. It performs a cold build through a descriptor-created
string-form proxy and checks the proxy/origin credential boundary. The Go client
is required in this scenario; a missing executable fails it. The shared
`test/server/configuration` package owns `TestAccProxyServicesDescriptorSQL` on
SQLite and an owned PostgreSQL fixture, including HTTP, HTTPS/CONNECT, sealed
secrets, historical-document preservation and source/client rotation. Shared
proxy decoder changes retain the full profile and its 95%/90% coverage floors.

Full qualification also requires `Go acceptance (Windows, SQLite paths)`.
It runs the embedded driver's `TestAccOpenDB` contracts on `windows-latest`,
including actual opened-file identity for literal URI characters, private memory
pools, pragmas and transaction locking. These remain acceptance tests; the
three-OS `TestUnit` lane does not run them. The Windows job verifies that the
literal-path test is present and cannot pass the required gate if it fails or
is skipped. Its diagnostic coverage profile is separate from the merged
coverage artifacts; Linux package acceptance retains the normal SQLite coverage
contribution. Scoped format, documentation and deployment runs skip this job.

The CI test selector reports the selected profile, changed paths and reasons in
the job summary. The format profile combines reviewed test ownership with the
current Go reverse import graph. It includes the format's server test packages,
the shared tests that `format_dependencies` lists for it, production importers, matching
native acceptance tags and only their client inputs. Edits to registrations,
package templates, test data, API generation, workflows, stores, auth or
multiple owners run full. Deployment templates and guides select the deployment checks.
Deletions, renames, new or unmapped server tests, an unknown path, a test-kind
inventory failure and an unavailable import graph select full or fail visibly.

## Operation proofs

`TestAccGeneratedClientsDriveEveryFlatOperation` in `internal/app` calls every flat operation
through its generated client over HTTP and requires a status the spec declares, an answer
parsed into the client's typed field and 501 exactly when the operation is not in
`implemented` (API-01, [#2394](https://github.com/weaveplatform/artifactweave/issues/2394)).
A new operation therefore lands with its status rows (or its stub) and the spec's statuses in
one pull request.

## Quality-gate profiles

The required `Quality gate` status runs on every PR and manual dispatch. Its
`Select CI tests` job resolves the PR base/head merge-base from full git history
and inspects the changed paths, including both sides of renames and deletions.
The root README, changelog, contributor, conduct and security guides,
`README.md` files outside `testdata/` and `deploy/`, Markdown under `docs/`, and retained
JSON evidence under `docs/testing/evidence/` qualify for the `docs` profile.
That profile checks changed-file whitespace and evidence JSON syntax. A single
mapped format's Go code or tests select `format`. Every path under `deploy/`
and `test/terraform/` except `test/terraform/README.md` selects the Terraform
deployment checks, because `deploy/check.sh` reads them all (#1858): it
validates, lints and drift-checks every root, including the JFrog provider
fixtures under `deploy/artifactweave/terraform/` through
`test/terraform/run.sh validate`, lints every Markdown file under `deploy/`
against the reference-deployment contract, and runs the harness's driver test
and `deploy/ci`'s script tests. Those provider fixtures, their
`test/terraform/` harness and the other deploy tooling also select provider
conformance. Deployment roots under `deploy/platform/` and
`deploy/ci/terraform/`, and the READMEs under `deploy/`, do not, because no
provider apply reads them.

Neither Terraform lane runs Go tests, but the `TestUnit` guards in
`tools/citestselection` read these same inputs as files: they require
`test/terraform/run.sh` to keep each scenario's apply handler and its
`check-*.py --check`/`--deleted` calls, run `check-webhooks.py --inventory`
against `webhook-cases.json`, check the provider roots' resources and lock
files and the `deploy/platform` scenario Makefiles' pinned test commands, and
walk every committed file's lane. A dropped handler would still apply cleanly,
so every `deployment` run also selects that package's unit tests on the three
OS unit jobs, vets it, and runs the blocking lint job (#1861). The whole
package runs, so a guard added for a new provider root needs no selector rule.
Its `TestAcc` entry points are not selected. A changed Go package under
`deploy/` or `test/terraform/` outside `testdata/` joins the scoped vet, lint
and test set. The provider harness's fixture server,
`test/terraform/testdata/server`, lies under `testdata/`, which `./...` skips,
and uses Unix-only `syscall.Kill`, so the Linux lint job vets and lints it by
name on every run that selects lint: full, format and deployment.

Shared Go code, fixtures, generated API, workflow, unknown status/path
or failed diff resolution select `full`.
The same-repository `release-please--branches--main` PR always selects `full`
even if it changes only release metadata; an arbitrary title does not affect
selection. Manual dispatch also selects `full`. Add the `ci:full` label to an
ordinary PR to require full qualification on its current head; adding or
removing the label starts a new check run. The label can also be set when the
PR is opened, as `gh pr create --label ci:full` does. That starts two runs at
once, and the workflow's concurrency group cancels the older one; the newer
run's checks replace its cancelled checks because every job has a fixed name
(see the unit jobs below). Reverting the activation PR returns
the workflow to docs/full selection if the scoped policy needs rollback.

The stable required gate demands success from exactly the selected jobs and
demands that unselected jobs were skipped. It rejects missing, failed or
cancelled selected jobs. Format runs retain race/shuffle unit tests on three
operating systems, vet and blocking lint, selected Linux package `TestAcc`
tests when present, matching real-client acceptance and
a same-run merged coverage check. Every changed production package must reach
90% statement coverage; a test-only change still produces valid coverage but
has no changed production package floor. This partial figure is never labelled
whole-project coverage. Full runs retain the existing 95% merged total and
90% per-package floors using same-run artifacts. Docs and deployment runs make
no Go coverage claim. The quality gate no longer repeats a complete
run on every push to `main`; a manual full dispatch remains available for
phase sign-off and diagnosis. PR head updates and rebases create a new check
run, so an older result cannot qualify a changed release candidate.

The four visible lanes are `Go unit tests (<OS>)`, `Go acceptance tests
(Linux packages)` plus its named native-client partitions, `Terraform provider
conformance (pinned JFrog apply, plan, destroy)`, and `Terraform deployment
checks (fmt, validate, tflint, trivy, mocked tests, docs)`. A format PR with
no selected `TestUnit` entry point or fuzz seed skips the three unit jobs.
A format PR with no selected package `TestAcc` entry point skips the package
acceptance job while still running its native feature partition. A deployment
PR runs the three unit jobs for the Terraform harness guard tests and the lint
job, and skips package acceptance. Narrow native feature partitions run only
`TestAccFeatures`. Formats that select the Terraform clients also run the
snapshot and clone controls in their dedicated step. Each selected Go job verifies that its anchored prefix finds runnable tests on that runner.
The provider and deployment checks are selected by owning paths rather than
Go test prefixes. The release-please candidate and manual dispatch run all
four lanes and all required native, OCI, security and generation checks.

The unit lane is three jobs, `unit-linux`, `unit-macos` and `unit-windows`,
whose checks are `Go unit tests (ubuntu-latest)`, `Go unit tests
(macos-latest)` and `Go unit tests (windows-latest)`. The macOS and Windows
jobs reuse the Linux job's condition and step list through YAML aliases, so
the three run the same steps. They are not an OS matrix because of how a
cancelled run reports its jobs. When the concurrency group cancels a run while
`Select CI tests` is still running, each job still waiting on it reports a
cancelled check under its literal name. A matrix job's literal name keeps the
unexpanded `${{ matrix.os }}`, so no check of the replacing run shares it, and
the cancelled check stays on the PR's head commit as a failure after every
lane has passed. `TestUnitWorkflowCheckNamesSurviveACancelledRun` in
`tools/citestselection` therefore fails on any quality-gate job with a matrix
or a name built from an expression, and on unit jobs whose steps differ.

The [docs-only #708 run](https://github.com/weaveplatform/artifactweave/actions/runs/39809324912)
is the before baseline: 22m48s from run start to required gate and 95.87
summed runner-minutes, including three OS unit jobs and all native clients.
The [#710 full run](https://github.com/weaveplatform/artifactweave/actions/runs/39831474727)
took 22m55s and 96.08 summed runner-minutes; Linux and Windows race/shuffle/
coverage unit tests formed the critical path. These are observed job durations,
not billed-minute estimates. The initial target was a docs-only PR below two
minutes and five summed runner-minutes. The [stacked documentation probe run](https://github.com/weaveplatform/artifactweave/actions/runs/39837167920)
passed in **58 seconds and 0.65 summed runner-minutes**: the impact and docs
jobs passed, every code/native job was deliberately skipped, and the stable
Quality gate passed. The measured format budget is under 15 minutes from run
creation and 40 summed runner-minutes; the first green format probe missed its
initial 12-minute/30-runner-minute target while still reducing both costs
materially. Deployment-only targets under 8 minutes and 15 summed
runner-minutes. Broad/shared and release candidates retain the full gate with
a target below 30 minutes and 120 summed runner-minutes.

The [#710 full baseline](https://github.com/weaveplatform/artifactweave/actions/runs/39831474727)
had about three seconds before its first runner started. Its Linux unit job
took 21.78 minutes: 1.85 minutes in vet and 19.27 minutes in race/shuffle/
coverage tests. Native acceptance took 11.02 minutes, with 10.05 minutes in
`make accept`; the Go test reported 520.578 seconds (8.68 minutes), leaving
about 82 seconds for the instrumented binary build and test-driver overhead.
Client images built in the background and have no separate job-step duration.
The unit job was the critical path, so client download savings
alone could not shorten the full gate materially.

The current [release-please #575 run](https://github.com/weaveplatform/artifactweave/actions/runs/39977337828)
qualified head `cb0ead1` under the **full** profile even though its branch is
the same-repository release branch. The required gate passed after 27.63
minutes and 111.72 summed runner-minutes; Windows unit tests took 25.97
minutes and defined the critical path. Any update to that PR creates new
checks for its new head rather than reusing this result.

The [#802 implementation run](https://github.com/weaveplatform/artifactweave/actions/runs/40001611035)
selected **full** because it changed CI and shared test infrastructure. All
required native, deployment, security, build, OS unit, and merged-coverage
jobs passed in 24.97 minutes and 106.07 summed runner-minutes. The npm-only
probe below took about 48% less elapsed time and 68% fewer runner-minutes
than this same implementation-cycle full run.

The first actual [deployment-only probe](https://github.com/weaveplatform/artifactweave/actions/runs/39987181069)
passed in 4.18 minutes from run creation and 6.40 summed runner-minutes.
Only impact selection (0.48 minutes), the provider fixture (2.37 minutes),
Terraform static/mocked checks (3.50 minutes) and the required gate ran;
unit, native package clients, OCI, parity and full coverage were deliberately
skipped. This is a temporary unmerged PR used to verify #673's selected path.
Its later [green run](https://github.com/weaveplatform/artifactweave/actions/runs/39988264132)
passed in 6.48 minutes and 7.43 summed runner-minutes, within the same budget.

The first green [npm-only probe](https://github.com/weaveplatform/artifactweave/actions/runs/40001626180)
selected npm, its root/server dependencies, npm native acceptance, and exact
changed-package coverage on the same run. All three OS unit jobs, acceptance,
lint, affected coverage, and the required Quality gate passed; unrelated
native, deployment, OCI, parity, and security jobs were skipped. It finished
in 12.97 minutes from run creation and 34.15 summed runner-minutes, reductions
of about 43% and 64% from the #710 full baseline respectively. Windows units
(11.60 minutes) set the critical path. The explicit full override on the same
head is tracked in the probe PR before #673 closes.

## Implemented workflows

| Workflow | Checks |
|---|---|
| `quality-gate.yml` | Selects docs, format, deployment or full. Format runs affected race/shuffled unit tests on three OSes, matching native acceptance and same-run changed-package coverage. Deployment runs the selected Terraform checks, the Terraform harness guard tests on three OSes, vet and lint. Full retains vet, lint, generated-code verification, vulnerability checks, cross-compile, every native acceptance partition and merged coverage (95% total, 90% per package) |
| `pr-title-validation.yml` | Conventional PR title |
| `dependency-review.yml` | GitHub Dependency Review |
| `deps-refresh.yml`, `auto-merge.yml`, `dependency-references.yml`, `release-please.yml` | Dependency currency, automatic PR and merged-main reference repair, Terraform README refresh, auto-merge once the current head passes the gate, releases |
| `release.yml` (on a `v*` tag, and on pull requests that change it, `.goreleaser.yaml` or `Dockerfile.release`) | Builds, checksums, SBOMs and signs the release binaries and appends them to the release, and publishes the signed multi-arch image to GHCR; see [Releases](#releases) |
| `release-image.yml` | Builds and checks the snapshot on full runs or checks a supplied published image on dispatch. See [Release smoke list](#release-smoke-list) |
| `upstream-conformance.yml` (03:17 UTC daily and manual) | Bounded public read-only registry probes with native Helm/crane/Terraform and explicit HTTP-only evidence for other families; the corrected merged-main run passed all 15 families, see [Public upstream conformance](#public-upstream-conformance-p9) |
| `cloud-conformance.yml` (manual) | The blob contract and probes against real GCS, Azure and S3; see [Real-cloud conformance](#real-cloud-conformance-manual) |
| `platform-auth-check.yml` (manual, and on pull requests that change a bootstrap) | Proves GitHub's trust in the deployer identities; see [Cloud trust and environments](#cloud-trust-and-environments) |
| `platform-scenarios.yml` (manual, and on pull requests that change it, its driver, `test/platform`, a scenario or a module; the `prove-all` label proves everything) | Applies, tests, destroys and reaps reference deployments on real clouds as the deployer; see [Platform scenarios](#platform-scenarios-manual) |

`GOWORK=off` isolates builds from parent workspaces. Actions are pinned by commit SHA.

Dependency PRs automatically synchronize current client labels, image/native
inventories, secondary version assertions and recipe fingerprints. Run
`make deps-sync` locally; see [dependency maintenance](dependency-maintenance.md)
for canonical pins, regeneration and the trusted automation boundary.

After a Terraform Dependabot PR's quality gate completes (success or failure),
`auto-merge.yml` regenerates the affected roots' README tables with the same
pinned terraform-docs and configuration as `make deploy-check`. This repairs
documentation drift even when it caused the gate to fail. A changed README is
committed to that dependency branch through the repository App, which triggers
a fresh PR gate. Auto-merge waits for the docs job and still requires a passing
gate on exactly the commit being merged. Other failures remain blocking.

The updater runs scripts and configuration from `main`, reads Terraform inputs
through git objects without executing PR code or installing providers, and
accepts only current, same-repository Dependabot PRs containing Terraform inputs
and READMEs under the configured infrastructure roots. Stale or closed PRs are
skipped; concurrent branch updates cannot be overwritten. The offline regression
tests run as part of `make deploy-check`.

## Jobs added by this project

| Job | Runner | Added in | What |
|---|---|---|---|
| `acceptance` (`Go acceptance (Linux, native clients)`) | `ubuntu-26.04` | P0 | Builds the client images and `artifactweave` with `-cover`, and runs the core deterministic godog scenarios with pinned clients; full runs run only the `@client_images` half of the core, plus the harness's other `TestAcc` entry points, and delegate NuGet and JVM recipes to separate required partitions. Uploads `cover-accept` |
| `acceptance-no-client-images` (`Go acceptance (Linux, native clients without images)`) | `ubuntu-latest` | #2667 | Full runs only. Runs `acceptance`'s steps for the other half of the core scenarios, those that run no built client image, so it builds no image and starts once the binary compiles. Uploads `cover-accept-no-client-images` |
| `acceptance-nuget` | `ubuntu-latest` | P9 | Runs all `@nuget` scenarios with the pinned .NET 10 LTS and newest .NET SDK images and JFrog CLI, then prints each image's SDK version. Uploads `cover-accept-nuget` |
| `acceptance-jvm` | `ubuntu-latest` | P9c | Full runs execute the 13 Ivy, direct Gradle and sbt recipe scenarios in parallel with the core suite. Uploads required `cover-accept-jvm`; narrow Maven runs retain these scenarios in `acceptance` |
| `acceptance-gradle` | `ubuntu-latest` | P9 | Runs the `@gradle` scenario independently as informational evidence, records its outcome and uploads `cover-gradle` when available. Its outcome does not gate merge |
| `parity` | `ubuntu-latest` | P0 | Restores or fetches the gitignored `.specoracle` cache of JFrog's published OpenAPI blocks and runs `TestAccSpecParity` against `api/parity-baseline.json`. Required since P1 (in the gate's `needs`): the baseline records unimplemented product contracts and explicitly assigned gaps, including the project-scoped remote fields and admin endpoints in [#487](https://github.com/weaveplatform/artifactweave/issues/487). Passing parity means no unrecorded drift, not that every operation is implemented. docs.jfrog.com is contacted only on a cache miss. The cache key carries the ISO week as well as the hash of the discovery code and committed inventory, so the first run of each week crawls afresh and a page JFrog changed reaches the check within a week ([#419](https://github.com/weaveplatform/artifactweave/issues/419)); a new family in the index list is crawled at once. A local `.specoracle` is never refreshed by itself: run `make oracle-fetch` again after the index list changes. When a family's own `llms.txt` fails, the fetch takes the family's pages from the section of its parent index that lists the pages `api/oracle-inventory.json` records for it. Groups, Artifactory System, AWS IAM and Access Federation instead follow evidenced current pages to their endorsed full definitions when old indexes fail; only verified current operation membership establishes their canonical ownership (#1988). The last three of those indexes are retired, so the fetch reports their 404s as notes, not a failure; the definition file each page names is pinned, and a renamed file leaves the family missing until the fetch follows it ([#2270](https://github.com/weaveplatform/artifactweave/issues/2270)). The title of the page and the title of the definition are pinned separately, because JFrog gave the Groups definition the title of the REST APIs family while its pages kept theirs ([#2788](https://github.com/weaveplatform/artifactweave/issues/2788)). Manifest-backed loads ignore orphan files from older publications and reject unsafe, absent, corrupt or checksum-mismatched declared blocks. A family that still has no page in the cache fails `TestAccSpecParity`, which names the family and its index URL, and `make parity-baseline` and `make oracle-inventory` refuse that cache; `actions/cache` saves only after a passing job, so such a crawl is not kept for the week ([#1308](https://github.com/weaveplatform/artifactweave/issues/1308)). `api/oracle-sources.json` and `TestUnitSourceCatalogue` (a unit test of `tools/specoracle`, so it runs in the unit jobs) hold the index list, the inventory and the catalogue together. The fetch also records the family indexes the site index `https://docs.jfrog.com/llms.txt` lists, and `TestAccSpecParity` calls `CheckListed`: it fails, naming each index, while JFrog lists a family the catalogue has no row for or calls `withdrawn`, and fails when the site index could not be read (rerun the job). The remedy for an uncatalogued family is one row in `api/oracle-sources.json`, `prose-only` or `duplicate` when no page of it adds a definition, otherwise `fetched` with the index added to `Indexes` and the three committed files regenerated. A family whose index and pages JFrog took down, with no other family giving its operations, is a `withdrawn` row with its reason, the operations it held and the day that was verified; it is not fetched, and its operations leave the inventory and the baseline while our routes stay ([#2788](https://github.com/weaveplatform/artifactweave/issues/2788)). Never use that status for a family a crawl merely failed to read. `TestAccSpecParity` also calls `CheckWithdrawn` and fails while any crawled family holds an operation of a `withdrawn` row; take the operation, or the whole row, out of the catalogue, then run `make oracle-inventory` and `make parity-baseline` |
| `oci-conformance` (`OCI conformance`) | `ubuntu-latest` | P6 | Builds `opencontainers/distribution-spec`'s conformance suite at the commit of tag `v1.1.1`, starts one `-cover` binary on SQLite and the fs blob store with two local `docker` repositories and a user with Read, Deploy and Delete on both, and runs the categories switched on in the Makefile; see [OCI conformance](#oci-conformance). Uploads the JUnit and HTML reports as `oci-conformance-report` and the coverage as `cover-oci` |
| `terraform` | `ubuntu-latest` | P3 | Installs the pinned `jfrog/artifactory`, `jfrog/platform` and `jfrog/project` providers from a filesystem mirror of their release zips (checked against the release SHA-256s and the committed lock files) and validates all 22 scenarios in `deploy/artifactweave/terraform`: `repositories`, `identity`, `oidc`, `cdn-repositories`, `remote-repositories`, `virtual-repositories`, `webhooks`, `single-replication`, `projects`, `package-cleanup`, `archive-policy`, `configuration`, `reverse-proxy`, `general-security`, `ldap-groups`, `trashcan`, `federated-repositories`, `distribution-keys`, `workers`, `enterprise-authentication`, `scim` and `lifecycle`. Then it starts one `-cover` binary, mints an admin access token, and for each scenario applies, requires an empty `terraform plan` and destroys (`make terraform TERRAFORM_MODE=apply`, from P4, #69, #85 and #83); uploads `cover-terraform`. |
| `acceptance-peers` (`Go acceptance (Linux, multi-instance peers)`) | `ubuntu-latest` | P13 | Runs all [multi-instance scenarios](#multi-instance-scenarios-acceptance-peers) outside the restore and distribution groups: federation, Access Federation, platform federation, topology and the harness's own scenarios. Uploads `cover-accept-peers` and, on failure, `peer-logs` |
| `acceptance-peers-distribution` (`Go acceptance (Linux, peer protocol and distribution)`) | `ubuntu-latest` | P20 | Runs the peer protocol, stream, event time, liveness and native client scenarios, the distribution, release bundle and release webhook scenarios and the federated evidence scenario of the JFrog CLI, with the pinned Maven tools, JFrog CLI, crane and Node and Maven client images they need. Uploads `cover-accept-peers-distribution` and, on failure, `peer-distribution-logs` |
| `acceptance-peers-restore` (`Go acceptance (Linux, peer restores)`) | `ubuntu-latest` | P18 | Runs repository, clone and Access Federation restore scenarios on SQLite and PostgreSQL. Uploads `cover-accept-peers-restore` and, on failure, `peer-restore-logs` |
| `deploy-terraform` | `ubuntu-latest` | P4b | `make deploy-check`: the `prove-matrix` table test and the reference-deployment contract lint, then over every Terraform root in `deploy/` and `test/terraform`: `terraform fmt -check`, `terraform validate`, tflint with the aws, google and azurerm rulesets, `trivy config`, `terraform test` against mocked providers, and the terraform-docs drift check (#124, decision 0030). Needs no cloud credentials |
| `release-image` | `ubuntu-latest` | P18 | Runs the [release smoke list](#release-smoke-list) and all 22 Terraform scenarios against the GoReleaser snapshot and supplies its result to the full-profile gate |

The required native acceptance partitions, `oci-conformance`, `terraform` and
the three peer jobs are listed in the coverage job's `needs` and in the `gate` job's
`needs`. The coverage job waits
for informational Gradle too, then checks each required source succeeded and merges
any Gradle coverage artifact alongside the required same-run artifacts. A failure
in a required partition blocks merge; a Gradle failure cannot suppress the
required coverage gate.
`deploy-terraform` is in the `gate` job's `needs` only: it runs no Go code, so it adds no
coverage.

The core native job builds selected client images while installing its pinned
tools, then waits for a successful build result before starting acceptance.
`acceptance-no-client-images` shares those steps (a YAML alias) but builds no
image and skips the disk preparation, so its wait ends at once. This
prevents early scenarios such as VS Code from consuming their ten-minute image
readiness limit while their images are still queued. Image readiness has its own
45-minute deadline; compilation and acceptance then share a 55-minute wrapper
deadline, and the Go suite has a 45-minute timeout. Build failures abort before acceptance starts, and test
failures remain blocking. The result file stays on tmpfs so disk exhaustion cannot
hide an image-build failure.

The core job also runs `TestAccTerraformModuleInit` from the Terraform server
package with the checksum-verified Terraform binary installed by
`registry-clients`. Full qualification and narrow Terraform selections require
this exact test to exist and the binary to be executable. Its native module
install and signed-download authentication, HEAD, Range and disabled-user checks
contribute atomic coverage to `cover-accept`. The package acceptance lane keeps
the same test in its inventory, but does not install native clients; the provider
conformance and godog registry scenarios supply separate evidence.

The `@agentplugins_clients` scenarios in the required native acceptance
partition run the [pinned JFrog CLI](ci-native-client-inventory.md) against the local server. They isolate the
CLI's home directory and cover Cursor v1 install/v2 update, byte-identical
ZIP downloads, path-over-manifest identity, Claude marketplace and ZIP reads,
denied credentials and token expiry, and installs without `--version`, which
wait until the storage API shows the stored marketplace files. They publish
signed plugins, whose evidence the CLI verifies when it installs or updates, and
prove that it refuses an unsigned one. The `@skills` scenarios do the same for
Agent Skills.

`evidence_jf.feature` (`@jf @evidence`) runs the same pinned CLI's evidence
commands against the local server: the commands of the
[evidence operator guide](../operations/evidence.md). `jf evd get` reads what `jf evd create`
attached. `jf evd verify` passes with the server's trusted key and with a local
public key, for a file at the repository's root, one in a folder and evidence
with an attachment. It fails for another key, a file without evidence, an alias
the server does not know and a payload changed after signing, and a user without
Read finds no evidence.

Its other outlines carry evidence from end to end
([#2785](https://github.com/weaveplatform/artifactweave/issues/2785)). The CLI
creates, reads and verifies evidence about an npm package, a Maven package, an
image of two platforms, a published build and a `gitCommit` entity. The packages
are deployed over REST and the image is pushed over the registry protocol, so
the scenarios need no client image. The server refuses a statement about
another file and a user without Annotate, and stores a changed payload as not
verified; the CLI finds no evidence once it is revoked and reports evidence
signed under an unknown alias as not verified. Evidence follows a file through
`jf rt cp`, `jf rt mv`, `jf rt bpr` and a restore from the trash can, and is gone
after `jf rt del` and under other content. The rows on SQLite use the registry
the Background starts. Each outline has one `@storage` row on PostgreSQL, where
the step `the evidence setup is on "postgres"` starts a second registry and
repeats the Background's token, trusted key and repository on it.

`evidence_sigstore.feature` (`@jf @evidence`) starts its registry with a trust
root file and one signer rule, on SQLite and, tagged `@storage`, on PostgreSQL.
A certificate authority and transparency log of the scenario's own
(`internal/evidence/core/attest/attesttest`) make the root and sign two bundles,
which `jf evd create --sigstore-bundle` uploads: the one from the rule's signer
reads `verified: true` and the other `false`. No scenario verifies a Sigstore
bundle with the CLI, which would fetch the public trust root over the network.

`TestAccFederatedEvidenceJFrogCLI` in `test/peers` creates evidence with the CLI
on one member of a federated repository and reads and verifies it on the other,
on both databases.

The required native acceptance job installs checksum-verified Microsoft APM
0.35.0 from its release and sets `ARTIFACTWEAVE_APM_BIN`. The `@apm` scenario
uses an isolated client home, publishes and lists two Agent Package versions,
and proves exact and ranged installs from an empty consumer. It sends its
token through a TLS reverse proxy and trusts only that scenario's certificate,
as current APM rejects credentials over HTTP. Locally it skips
when that binary is unset; set `ARTIFACTWEAVE_APM_BIN` to the pinned release
binary to run it. The local and federated protocol, permission, fault and
lifecycle cases also run in the `test/server/artifacts/agentpackages` suite.

### Planned jobs

No new job is planned. `acceptance-peers`, planned here until P13, is now a
current job: P13 adds its federated repository scenarios to it, P14 Access
Federation and topology, and P15 release bundle distribution to an edge. The
[capability roadmap](../implementation/capability-roadmap.md) assigns the
missing behaviors to phases through P41.

## Multi-instance scenarios (acceptance-peers)

`test/peers` (QUA-01, [#1924](https://github.com/weaveplatform/artifactweave/issues/1924))
holds the scenarios that need more than one artifactweave instance, and the
harness they share. Full runs and code changes under `test/peers/`,
`internal/federation/`, `test/server/federation/`, `internal/access/` or
`internal/releases/` select the three peer jobs. Each runs `go test -race -shuffle=on`
once on `./test/peers/...` with whole-module atomic coverage. Each keeps the
30-minute Go limit and the 45-minute job limit including preparation and uploads
([#2172](https://github.com/weaveplatform/artifactweave/issues/2172)).

The jobs divide the package by top-level test name with two patterns in their
shared `env`, so every subtest stays with its parent:

| Job | Selection | Pattern |
|---|---|---|
| `acceptance-peers-restore` | `-run "$PEER_RESTORE_TESTS"` | `^TestAcc(FederatedRestore\|FederatedClone\|AccessFederationRestore)(SQLite\|Postgres)$` |
| `acceptance-peers-distribution` | `-run "$PEER_DISTRIBUTION_TESTS"` | `^TestAcc(Peer[A-Z]\|Distribution\|ReleaseBundle\|BundleItems\|WebhookRelease\|FederatedEvidenceJFrogCLI)` |
| `acceptance-peers` | `-skip "$PEER_RESTORE_TESTS\|$PEER_DISTRIBUTION_TESTS"` | everything else |

`TestAccFederatedEvidenceJFrogCLI` runs in the distribution job because that
job installs the JFrog CLI; the other federated evidence scenarios stay in
`acceptance-peers`. `Peer[A-Z]` keeps the `TestAccPeers*` harness and diagnostics scenarios in
`acceptance-peers`, and a new peer test that neither pattern names runs there
automatically. `TestUnitPeerJobsRunEachTestOnce` in `tools/citestselection`
expands each job's patterns from the workflow and fails when a top-level test
runs in no job or in two, or when one of the slowest scenarios leaves the job
the split assigns it. The full coverage gate requires metadata and counters from
each job before `make cover` merges them ([#2358](https://github.com/weaveplatform/artifactweave/issues/2358)).

The distribution group became its own job when the single job reached its
30-minute `-timeout` with every test passed: 1814.809s on run 50544906421
([#2574](https://github.com/weaveplatform/artifactweave/issues/2574)). Its 111
top-level tests' own times add to 6323.86s, about 3.5 running at once, and the
same commits ran in 1100s to 1815s depending on the runner. The two patterns
divide that time about evenly, which leaves each job near half of its limit on
the slowest runners measured; keep each job's package time at most 75% of its
`-timeout` (1350s) when adding scenarios.

`peers.Start(t, peers.Options{Instances: n, Driver: d})`
starts a cluster and these conventions hold for every scenario, and for the
Terraform federated scenario that reuses them (QUA-02):

- **Processes.** Each instance is the test binary itself, re-executed into
  `TestAccPeerInstance` as P11's two-process push suites do. It loads a strict
  YAML configuration with `config.Load`, without the host's environment, and
  runs `app.Run`, so it has serve's runtime, router, API limits and production
  hash and key costs. Closing its standard input stops it as a signal stops
  serve. It inherits the binary's `-test.gocoverdir`, so under `-cover` its
  counters join the job's coverage.
  The ordered test-stream fixture registers existing `streamtest.Kind` in a
  production-cost runtime, then uses `app.RunRuntime`, the same serving/drain/close
  path used by `app.Run`. Its separate loopback control API is fixture-only;
  application routes, request limits and logging are composed only once.
  Restart retains the instance's configuration, identity and database and collects
  each process's exit and coverage before starting the next.
- **Ports and base URLs.** Each instance listens on its own loopback port,
  `127.0.0.1:<port>`. A port another process takes before the instance binds
  it is retried with a new one. In front of it the cluster runs its
  **ingress**, a TCP forwarder on a loopback port of its own, and the
  instance's `base_url` is the ingress's address, `in.URL`. It is the one
  address every other instance and the scenario reach the instance at, as a
  real deployment gives each instance one address its peers use. Pairing
  therefore records each instance at the address the others reach it at: a
  pairing token carries the issuer's base URL and a redeem the redeemer's
  ([#1946](https://github.com/weaveplatform/artifactweave/issues/1946)).
- **Data and databases.** Each instance has its own data directory. With
  SQLite the database lies there; with PostgreSQL the cluster starts a
  container of its own (`containertest.RunPostgres`, pinned by digest with
  mirror.gcr.io as its second source) and gives each instance a database of its
  own on it. Each instance keeps 25 connections open, 75 for a
  cluster of three, so that server allows 256 connections and the one that
  other tests share (`sqltest.PostgresDSN`) 512.
- **SQLite admission.** The fixtures run with the production admission
  defaults. They once set `api.budget_timeout` to five seconds
  ([#1974](https://github.com/weaveplatform/artifactweave/issues/1974)),
  because each request's budget charge waited for SQLite's one writer; SQLite
  now counts budgets in process memory
  ([#2045](https://github.com/weaveplatform/artifactweave/issues/2045)), and
  `TestAccPeerFixtureAdmissionWithMetadataWriter` shows a read answered beside
  a held writer and a write admitted behind one held for six seconds.
  On PostgreSQL an instance keeps its connections ready
  ([#2902](https://github.com/weaveplatform/artifactweave/issues/2902)), but a
  loaded host can still make a charge miss the deadline, which
  answers 503 with `Retry-After: 1`. The harness sends its own setup request
  again then, at most three times in all, and logs each retry
  ([#2744](https://github.com/weaveplatform/artifactweave/issues/2744)); a
  scenario's requests are never retried.
- **Identity.** Each instance creates its own instance identity on its first
  start, so `GET /api/system/service_id` differs between them; each seeds
  `admin` with a password of its own.
- **Egress and partitions.** Each instance also has an **egress**, an HTTP
  forward proxy on a loopback port of its own that the harness makes the
  instance's platform default proxy (`proxies.peers-egress`,
  `platformDefault: true`), so its remote, push and peer clients all go
  through it. It serves CONNECT, which the peer client sends for every
  destination, and absolute-form requests, which the remote client sends for
  a plain HTTP destination named by IP address, one request per connection.
  It carries connections only to the instances' ingresses. Each instance's
  `remote.allowed_private_origins` lists the other instances' base URLs and
  its own egress. A partition is by source: `c.Cut(from, to)` makes `from`'s
  egress reset the connections it carries to `to` and refuse new ones until
  `c.Restore(from, to)`; `c.Partition(a, b)` cuts both ways and `c.Heal(a, b)`
  restores both. Every other pair, and the scenario's own requests, still
  pass. A reset rather than dropped traffic makes a call fail at once.
  `c.DoFrom(from, to, …)` sends a request the way `from`'s server reaches
  `to`. A scenario must not add another platform default proxy, nor set a
  remote's `disableProxy`: that traffic would bypass the egress and cross
  every partition.
- **Logs and teardown.** Each instance's output goes to a log file, under
  `ARTIFACTWEAVE_TEST_PROCESS_LOG_DIR` when it is set. When a scenario fails,
  its output carries the tail of each instance's log. `c.Close()` stops the
  instances, closes the ingresses and egresses and removes the container, and
  `c.Leftovers` names any process, ingress or egress or container that
  survived it, asking each owner rather than dialling ports another
  scenario may already have reused. `in.Identity(t)` reads a running instance's identity, its
  private key included, from its database, so a scenario can require that no
  answer disclosed it. `in.Peer(t, id)` reads its record of a peer, status,
  last-seen time and clock skew included, and `in.SetPeerKey(t, id, key)`
  replaces the key that record holds. `c.Stop(i)` stops one instance and
  leaves the rest running; `Options.PeerProbeInterval` sets every instance's
  `federation.peer_probe_interval`.

The first scenario, `TestAccPeersHarnessSQLite` and `TestAccPeersHarnessPostgres`,
uses no peer feature. Three instances report distinct service ids, answer
every other instance's egress with their own identity and their base URL, and
fetch each other's files through a generic remote repository whose upstream is
the other's base URL. Partitioning the first two makes those fetches fail (502)
while both still reach the third and are reached by it, and healing restores
them; a cut stops one direction only. The closed cluster leaves no process,
port or container behind.
`TestAccPairingSQLite` and `TestAccPairingPostgres` pair two instances through
the `service_trust` endpoints (PEER-02, [#1926](https://github.com/weaveplatform/artifactweave/issues/1926)):
refused tokens, one of two concurrent redemptions, receiving-only trust through
Access, unpairing on both sides, and no answer carrying a private key. A redeem
across a partition answers the network failure and pairs nothing, and the same
token pairs once healed; an unpair across a partition fails unless forced.
`TestAccFederatedMembersSQLite` and `TestAccFederatedMembersPostgres` pair three
instances and federate one repository across them (FED-01, [#1930](https://github.com/weaveplatform/artifactweave/issues/1930)):
an unpaired member is refused, a create on one instance reaches the
other two as their own copies listing every member, an update reaches a member
cut off from the sender once the cut is restored, a member's own change reaches
the others, and configSync answers as 7.x does.
`TestAccFederatedReceiverSQLite` and `TestAccFederatedReceiverPostgres` qualify
FED-03 ([#1933](https://github.com/weaveplatform/artifactweave/issues/1933)) with
two bidirectional members and one receiving-only member: initial full sync,
deploys, properties and deletes; local receiver writes and properties stay
local and a sender full sync restores its authoritative content and properties;
receiver membership/full-sync changes and a signed `/r` redeemer push are refused;
repository mode persists and connection mode remains separate from health.
`TestAccFederatedReceiverPullSQLite` and `TestAccFederatedReceiverPullPostgres`
then qualify `/r` delivery with sender-to-receiver traffic cut after the initial
baseline. Content created after the cut, its property update and its deletion
reach the receiver through pull; the reverse connection remains available for
signed reads and blob fetches. These scenarios use the production delivery
defaults except for the two explicitly configured peer delivery records.
`TestAccPeerLivenessSQLite` and `TestAccPeerLivenessPostgres` pair two instances
that read each other's signed `GET /artifactweave/peer/v1/status` every second
([#1949](https://github.com/weaveplatform/artifactweave/issues/1949)): each
records the other ONLINE from a read after pairing, with a clock skew under a
second; a partition turns both OFFLINE and healing it both ONLINE; a record
holding a key the peer does not sign with shows it UNAUTHORIZED on both sides
until the key is restored; and a stopped instance turns OFFLINE on the other.
`TestAccFederatedFullSyncSQLite` and `TestAccFederatedFullSyncPostgres` run
FED-04's operations across three instances ([#1932](https://github.com/weaveplatform/artifactweave/issues/1932))
with `Options.Retention` at one minute, the least the configuration accepts, so
the members partitioned from the sender outlast its retention window. A normal
full sync gives the member `?mirror` names what it missed and keeps what the
sender no longer holds; a forced one discards that, on the named member and
then on every member; the repaired members then follow the stream both ways.
Recovery delivers at once what a cut left undelivered, reconnect answers
`true`, full sync keeps creation times only with `propagateCreatedTime`, and a
removed member neither receives from nor sends to the others. In
`test/server/federation`, `TestAccRepositoryFullSyncSQLite` and
`TestAccRepositoryFullSyncPostgres` check the same full sync between two
runtimes item by item: stamps, folders and the `isDry` and `compareResult`
deviations.
`TestAccPeersFailurePrintsEachServerLog` runs a deliberately failing scenario in
a process of its own and requires its output to carry each instance's log.

Shared file assertions accept HTTP 200 as presence and HTTP 404 as absence.
Other HTTP statuses and transport errors fail the scenario immediately; they
cannot prove a delete converged or a partitioned/receiver member received
nothing. Existing 404 polling for an expected file remains unchanged.
`TestAccPeerFileAssertionsSQLite`
([#1976](https://github.com/weaveplatform/artifactweave/issues/1976)) deploys
generic and Maven files to a real instance, then invokes `file`, `awaitFile`
and `absent` through controlled 401/403/500/503 responses and a closed
transport. It checks the reported failures, 200 content/presence and true 404
controls, and restores the instance address to verify both files remain.
`TestAccPeerFixtureAdmissionWithMetadataWriter` owns the SQLite fixture's
admission regression. It holds a real metadata writer and requires 200 for a read
before the release. It then sends a write, releases the writer one second and, in a
second case, six seconds after the client's request-write signal, and requires that
the write answers 200 and not before the release. The client signal bounds the controlled hold without claiming server-side
admission-start synchronization. Production limit/envelope tests retain their
500ms policy and `Retry-After` controls outside this fixture.

The package acceptance lane leaves `test/peers` out (`tools/citestselection`
scans it as it does `test/acceptance` and `test/platform`), so each cluster
starts once per run. The harness itself is excluded from the per-package
coverage floor like the server harness; the instances' production coverage is
gated.

`TestAccFederatedRestoreSQLite` and `TestAccFederatedRestorePostgres` restore one
federation member from a stopped backup and exercise ordered delivery, retained
checkpoints, and operator full sync. In `pull_member_unreachable` and
`pull_member_unreachable_forced`, the sender cannot contact the puller.
Before restoring that route, the tests check the puller's run mode and
whether it kept or discarded its later files. In `clone`, a second process restores
the backup on a separate HTTPS listener and uses the original's saved egress.
The peer refuses the conflicting copy and accepts the original's next entry
while retaining its divergence mark. The test stops both writers and restores
the refused copy at the paired address before the two operator full syncs.
`TestAccFederatedCloneSQLite` and `TestAccFederatedClonePostgres` (CLONE-01,
[#2395](https://github.com/weaveplatform/artifactweave/issues/2395)) restore a
stopped backup of a federated member as an independent clone while the original
runs on. `Cluster.RestoreClone` gives the copy its own HTTPS listener, ingress and
egress, and `Instance.Clone` runs `instance clone` in a process of its own
(`peers.CloneTest`). A wrong `--from`, a missing `--base-url` for the stored
`urlBase` and a held lease each exit 1 and leave the database unchanged, byte for
byte on SQLite; a dry run changes nothing; the run succeeds and a second run
reports the copy as already prepared. Started, the clone answers a new
`service_id` and namespace, serves the original's files, restores the archive it
copied and lists no pairing, while the original and its peer stay `SYNC` and
`HEALTHY` with no divergence. `Cluster.Reach` lets the peer reach the clone's
address, and the clone then pairs with it as a second peer and federates a new
repository in both directions.
`TestAccAccessFederationRestoreSQLite` and
`TestAccAccessFederationRestorePostgres` exercise an access target's automatic
snapshot request and the operator's full broadcast. Each repository subtest
starts a fresh cluster.

## Restore drill

The `@restore @storage` feature runs the real binary against filesystem hot and
cold stores. Docker supplies a dedicated PostgreSQL 17 container with its own
`pg_dump` and `pg_restore`. Run the drill from the repository root.

```sh
GOWORK=off ARTIFACTWEAVE_ACCEPT_TAGS=@restore go test -count=1 -v -run '^TestAccFeatures$' ./test/acceptance/
```

On macOS, also set `ARTIFACTWEAVE_ACCEPT_LOCAL=1`.

- **A stopped instance restores into a fresh instance** runs on SQLite and
  PostgreSQL. Artifactweave stays stopped while the drill copies the database
  and both stores. After destroying the source, the drill verifies downloaded
  bytes and checksums, live and revoked tokens, a remote password, a worker
  secret, encrypted Terraform state, a cold archive and both registry identities.
- **A stopped instance's backup restores as an independent clone** runs on SQLite.
  The drill restores the backup and runs `artifactweave instance clone` on it
  before its first start, first with `--dry-run`, which must leave the database
  file unchanged, then for real (CLONE-01,
  [#2395](https://github.com/weaveplatform/artifactweave/issues/2395)). The
  started clone answers a new service ID and namespace and serves the original's
  bytes and checksum.
- **A fresh instance with another master key does not serve** verifies a restored
  SQLite instance refuses its sealed identity before serving requests.
- **An unreferenced young hot blob survives manual collection** pairs an earlier
  stopped PostgreSQL dump with later stopped filesystem stores. It checks that the
  collector preserves the young bytes and that the restored registry serves the
  original file.
- **An old hot blob can be collected immediately after overwrite** uses the same
  deliberately mixed recovery point with a blob already outside its grace period.
  The collector removes its bytes. Restored metadata returns 200 and the
  unconditional download returns 500.

The mixed copies characterize the effect of creation age on hot collection.
The first scenario follows the supported single-instance backup procedure.
REC-04 tracks the separate federation recovery scenarios in `test/peers`.
[Recovery-point rules](../research/recovery-point-rules.md#prescribed-procedure) ·
[REC-04 federation scenarios](https://github.com/weaveplatform/artifactweave/issues/2358)

## Public upstream conformance (P9)

[`upstream-conformance.yml`](../../.github/workflows/upstream-conformance.yml)
runs at **03:17 UTC daily** and via `workflow_dispatch`, with a family selector
(default `all`). It runs `make e2e`: `go test -tags=e2e -run '^TestAccRealUpstreams$'`
on Linux/amd64 against a freshly built real server for each family. It has no
pull-request or push trigger, contributes no merged coverage, and is absent from
the required quality gate. A public outage therefore cannot fail an unrelated PR.
The normal fake-backed and controlled native acceptance suites remain required.

**Qualification status:** the [first complete dispatch](https://github.com/weaveplatform/artifactweave/actions/runs/39786506252)
on merged `main` passed 14 of 15 families; native Terraform provider installation
failed on a 502 during version discovery. [#701](https://github.com/weaveplatform/artifactweave/issues/701)
fixed the strict parser, and its targeted native public provider run passed cold
and warm `init`. The [complete rerun 39807833314](https://github.com/weaveplatform/artifactweave/actions/runs/39807833314)
on merged main `57068d07` then passed **all 15 families**, including the Terraform
provider. Its [sanitized report](evidence/phase9-public-39807833314.json) retains
the exact revision, client/protocol outcomes and bounded request counts; the
[sign-off ledger](phase9-signoff.md) retains the first-run failure as well. Scheduled
runs use the default branch ([GitHub event rules](https://docs.github.com/en/actions/reference/workflows-and-actions/events-that-trigger-workflows#workflow_dispatch)).
The workflow remains isolated from PR gates. A failed public endpoint is recorded
until a later explicit run; it is never converted into a pass by an assertion retry.

| Family | Read-only fixture and protocol | Native client in this nightly job |
|---|---|---|
| Generic | Terraform v1.16.4 README, pinned SHA-256 | HTTP only |
| Maven | SLF4J API 2.0.17 metadata/JAR, pinned SHA-256 | HTTP only; Maven native controlled acceptance remains separate |
| Ivy, Gradle, SBT (three cases) | Same small Maven Central artifact through each repository type with explicit Maven-compatible layout | HTTP only; does not qualify every native layout/client version |
| npm | is-number 7.0.0 full/abbreviated/version packuments and tarball | HTTP only; npm native controlled acceptance remains separate |
| PyPI | six 1.17.0 HTML/JSON simple pages, wheel/sdist and advertised core-metadata hash | HTTP only; pip/uv native controlled acceptance remains separate |
| NuGet v3 | Newtonsoft.Json 13.0.3 service/flat-version metadata and signed nupkg | HTTP only; .NET signature verification remains controlled acceptance |
| NuGet v2 | Same pinned nupkg through Atom discovery/download | HTTP only; implemented by #629, symbols stay in its controlled fixture |
| Classic Helm | podinfo 6.7.1 index/chart, pinned SHA-256 | Pinned Helm `pull`; public fixture has no provenance, signed pull remains controlled acceptance |
| Docker, OCI (two cases) | busybox 1.37.0 linux/amd64 immutable manifest, config and one layer | Pinned crane `pull` through each repository type |
| Helm OCI | podinfo 6.7.1 immutable manifest/config/chart digests | Pinned Helm OCI `pull`; tag resolution must still produce the pinned chart hash |
| Terraform module | cloudposse/label/null 0.25.0, immutable upstream archive SHA-256 and complete signed archive comparison | Pinned Terraform `init`, no apply/cloud resources |
| Terraform provider | hashicorp/null 3.3.2 linux/amd64 original ZIP/SHA256SUMS/signature and signer | Pinned Terraform `init`, original GPG verification and lockfile hash |

All cases run **cold** and **warm**. Native commands run before HTTP probes in
each phase, with a fresh client home/cache; warm native success cannot come from
the previous client's installation. Public cache directives are honored: `no-store`
or an unmodelled `Vary` can require a warmed read to refetch, so these phases do
not claim every source is durably cacheable. Offline reuse remains proven by the
controlled fixtures; the public suite does not override cache policy to require it. HTTP checks verify original artifact bytes against
[`pins.json`](../../test/acceptance/testdata/upstreams/pins.json). Mutable discovery
metadata is checked for the pinned identity; its actual representation hash is
recorded, not confused with an immutable metadata pin. Native binary installs reuse
[the existing digest-pinned client action](../../.github/actions/registry-clients/action.yml)
and record executed client versions. HTTP-only cases explicitly emit
`protocol_only`; an absent required native binary fails instead of skipping.

The Terraform module case fetches the pinned Git commit archive directly once,
with a 30-second deadline inside the family budget, and verifies its original
SHA-256. Alongside native `init`, each phase checks version discovery and the
signed download, then compares every TAR entry's path, type, mode and contents
with the verified original. The only allowed file edits route eight sources in
`examples/complete/compatibility.tf` and one in `exports/context.tf` through the
local gateway and repository namespace. The report records the original digest,
both signed download digests, and the archive comparison in each phase.
The offline controls run with `go test ./test/acceptance -run '^TestAccUpstreamConformanceTerraformArchive'`.

The suite permits at most **160 local gateway requests per family**, including
native requests and rewritten links, **16 MiB per HTTP response**, **two minutes
per family**, **60 seconds per native command**, **35 minutes for the test process**
and **45 minutes for the job including setup**. Terraform discovery retries are
zero; there are no assertion retries. A failed retrieval can make one independent
15-second upstream HEAD with at most five redirects to distinguish reachable,
rate-limited (429), unavailable (network/5xx) and other upstream contract responses.
That diagnostic does not overwrite the original local protocol assertion or claim
to locate every redirect hop.
The client installation action retains its existing checksum-pinned setup; setup
failure is reported separately from scenarios that never started.

Only `outcomes.json` is uploaded (maximum 1 MiB/1024 events, seven-day retention).
It contains the revision/run URL, selected/not-selected/pending/final family
outcomes, request category/status/size/digest, client version and assertion.
Native failures retain at most 4 KiB of diagnostics with local credentials,
credential-bearing lines, URLs and tokens removed. Server logs, commands,
credential files and raw upstream bodies are not uploaded. The summary fails on
missing, pending or failed outcomes, including failure before the probes start.

No optional secret is required or read; all upstream access is public and read-only.
Only the ephemeral local server receives configuration and token writes. Private
credentials, mTLS, symbols and destructive operations retain controlled fixtures;
Go native virtual resolution belongs to **P10**, real Artifactory response capture
to **P19/#216**, and the wider client/upstream matrix to **P37**. Passing these
probes demonstrates observed public-registry compatibility, not vendor parity.

For a Linux/amd64 developer run, install the pinned clients, export their
`ARTIFACTWEAVE_*_BIN` paths as the client action does, and run `make e2e`.
`ARTIFACTWEAVE_E2E_FAMILY=npm make e2e` selects one case and records the others as
`not_selected`; only an `all` run supplies the complete matrix evidence. Reports
are written to gitignored `upstream-report/` unless
`ARTIFACTWEAVE_E2E_REPORT_DIR` names another directory. The pin update procedure
and observed public sources are in the [fixture guide](../../test/acceptance/testdata/upstreams/README.md).

## Unit coverage

`make test` runs selected `TestUnit` entry points with `-run '^TestUnit'`, then
the reviewed fuzz seed corpora with `-run '^Fuzz'`, using
`-coverpkg=<module>/...`. The CI planner passes the selected package and test
name lists; local use defaults to all non-native Go packages.
Through `-exec`, `tools/coverexec` gives each test binary a coverage directory of its own
under `cover/unit/parts`. When the binaries are done, `go tool covdata merge` combines the
parts into `cover/unit`, the flat directory that each `Go unit tests` job uploads as
`cover-unit-linux`, `cover-unit-macos` or `cover-unit-windows` and that `make cover` reads.

`make accept-go` runs selected package `TestAcc` entry points on Linux with
the same coverage mechanism and writes `cover/accept-go`. The native feature
binary writes `cover/accept`. The full gate requires its metadata and counters
before any other step adds coverage. The native Terraform step writes atomic
coverage from the in-process registry and both database fixtures to
`cover/native-terraform`. The merge requires `cover-accept`,
`cover-accept-no-client-images` and `cover-native-terraform` from the current run. The separate NuGet partition writes `cover/accept-nuget`, and the full-run JVM recipe partition
writes `cover/accept-jvm`. Full coverage merges all of
these same-run artifacts with the three OS unit, Terraform provider and OCI
coverage. A narrowed format run merges its native acceptance artifact, three
unit artifacts when selected, the package acceptance artifact when selected, and
the native Terraform artifact when its clients are selected.

Each unit-test binary has an explicit 30-minute timeout. It was 15 minutes until
2027-01-01, when `internal/artifacts/ecosystem/maven` reached it with its tests still
passing: that package takes about 500 s on a normal hosted runner, and every package
of that job took about twice as long. The growing server route
and permission matrices exhausted Go's default 10-minute package deadline on
Windows with race detection and full-module coverage enabled, while individual
tests continued making progress
([Windows failure](https://github.com/weaveplatform/artifactweave/actions/runs/39565019432/job/119105112653)).
The timeout applies to each package independently. Acceptance retains its
separate budget below.

**Why not one shared directory:** binaries that link the same instrumented packages write
the same `covmeta.<hash>` file. Each writes a temporary file and renames it onto that name.
Linux and macOS let two binaries finishing together both rename, but Windows refuses the
second rename with "Access is denied", and that test binary fails
([#368](https://github.com/weaveplatform/artifactweave/issues/368)).

## Acceptance budget

The Go package acceptance job, "Go acceptance tests (Linux packages)", has a
**120-minute** job deadline. Each Go test package keeps its own 50-minute
watchdog (the `accept-go` target in the Makefile), so a hung package still fails fast.
The job deadline was raised from 90 minutes on 2027-01-01, when runs on a newer
hosted runner image took between 46 and 84 minutes, against about 43 on the image
before it. The job deadline and the watchdog had both been raised on 2026-12-24, from
60 and 15 minutes: on slow hosted runners
every package took about twice as long, the job reached 60 minutes with all
146 packages passing, and `test/server/access` ran for 871 s in one run and
reached its 15-minute watchdog in another. The watchdog was raised again, from 25
minutes, on 2026-12-27: that package had grown to 1,319 s on a normal runner
([#2750](https://github.com/weaveplatform/artifactweave/issues/2750)). The former 40-minute deadline sat
inside normal runner variance: run
[46488431125](https://github.com/weaveplatform/artifactweave/actions/runs/46488431125)
was cancelled at 40 minutes with all 137 packages passing, at about 1.36 times
main's package time, and a Dependabot base-image run passed at exactly 40
minutes ([#2030](https://github.com/weaveplatform/artifactweave/issues/2030)).

Some scenarios of this job start a second server process, whose output goes to a file
of its own. When the job fails, it uploads those files as `accept-go-process-logs`.
The scenarios of `test/server/federation` give that process a minute to stop, for the
same slow runners.

Each of the two full Linux native-client acceptance jobs has a **110-minute** deadline,
including setup, client images, native scenarios and coverage upload. Client
image readiness has its own **45-minute** watchdog. The Go acceptance test then
has a **45-minute** timeout within a **55-minute** wrapper that also covers
compilation, which leaves 10 minutes for the remaining checks and uploads. The November 3 manual and release qualification runs reached the
former 30-minute watchdog while still progressing through late scenarios. The
P13 merged-main run [46344224411](https://github.com/weaveplatform/artifactweave/actions/runs/46344224411)
passed all 611 scenarios in 32m21s, then reached the former 35-minute timeout in
a later test. Recent green runs had already used 1764–2034s of its 2100s, so the
budget rose by ten minutes. PR #2431 then passed 676 scenarios and 16,650 steps
in 43m34s before the shared timer expired two seconds into a PostgreSQL snapshot
subtest. [#1995](https://github.com/weaveplatform/artifactweave/issues/1995) · [#2431 native job](https://github.com/weaveplatform/artifactweave/actions/runs/48645612860/job/149508258455)

By December the single job's suite had grown to 709 scenarios and twice reached
the 45-minute Go timeout at 2762 s with no scenario failing; whole jobs took 49
to 70 minutes. In those runs the scenarios took 2673 s in total, and the
sequential client image builds about 17 minutes before any scenario could
start ([#2667](https://github.com/weaveplatform/artifactweave/issues/2667),
[run 51190028470](https://github.com/weaveplatform/artifactweave/actions/runs/51190028470)).
Full runs therefore split the core scenarios by the feature tag
`@client_images`. A feature carries it when a scenario runs a client image the
job builds: a `the <client> client can reach the registry` step, the JetBrains
IDE install, the native Maven replication consumer, a Dart or Puppet client
step, or `the JVM recipe client image is available`. The last one also serves
the VCS features, whose pinned curl client is the Maven image run with
`--entrypoint curl`. Those features took 1283 s
in `acceptance`; the 1389 s of the rest run in `acceptance-no-client-images`,
which needs no image. Both figures predate
[#2673](https://github.com/weaveplatform/artifactweave/issues/2673), which moved
the 25 VCS scenarios into `acceptance`: untagged, each waited ten minutes for a
Maven image the other leg never builds. Scoped format runs keep their single
`acceptance` job.

The full feature command runs `^TestAcc` and skips exactly
`TestAccTerraformGitHubSnapshots` and `TestAccTerraformGitCloneDepthControl`.
The same job runs both once under the existing **10-minute** Go timeout. The
snapshot step requires a pass from each pinned Terraform and OpenTofu client
on SQLite and PostgreSQL through both remote and virtual repositories, and a
pass from each client's clone control. The full feature step records the godog
scenario and step counts and requires `TestAccFeatures` to pass. Selected format
runs keep their tagged `TestAccFeatures` selection and default 15-minute timeout.
In full runs `acceptance-no-client-images` runs `TestAccFeatures` only, so the
other entry points still run once, in `acceptance`.
The separate required NuGet job has a 15-minute job
deadline. The full-run core filters are
`@client_images&&~@nuget&&~@gradle&&~@bowerlive&&~@jvmrecipes` in `acceptance`
and `~@client_images&&~@nuget&&~@gradle&&~@bowerlive&&~@jvmrecipes` in
`acceptance-no-client-images`; NuGet uses
`@nuget&&~@gradle`, and the required JVM recipe partition uses `@jvmrecipes`.
The filters are disjoint and exhaustive for deterministic
non-Gradle scenarios, including untagged features. The `@bowerlive` public
Bower/GitHub source probe is an explicit opt-in and does not dependably fit
the required CI deadline. `TestUnitWorkflowAcceptancePartitions` in
`tools/acceptancepartition` checks the workflow filters and NuGet/JVM feature
tags. It evaluates every full-run filter, with godog's grammar, against each
compiled scenario, and fails when a scenario runs in no partition or in two,
or when a
feature carries `@client_images` but none of its scenarios runs an image. For
each scenario it also derives the image variables its steps need and fails
when the job of the partition that runs it does not build one of them: it
reads each job's `docker build` tags, the `$CLIENTS` guard around them and the
image variables of its acceptance step from the workflow, so the leg that
builds nothing, and a NuGet, JVM, Gradle or provider job missing an image, are
all covered. It fails as well when a harness file reads a client image
variable, or waits for one through `clientReachable`, and its reviewed list
names no step for that file. With `-v` it logs each partition's count;
after #2673: 331 scenarios with client images, 390 without, 28 NuGet, 16 JVM,
2 Gradle and 2 provider. `TestAccFeatures` fails when a filter
selects no scenarios. New native scenarios must remain in exactly one required
partition; a new feature whose clients run in a built image carries
`@client_images`. NuGet features carry `@nuget`; Ivy, direct Gradle and sbt recipe
features carry `@jvmrecipes` and `@maven`. The JVM partition has a 20-minute
job deadline and a 15-minute Go watchdog. On a narrow Maven change, those
scenarios remain in the selected core job and its coverage artifact; the
full-only JVM partition is explicitly skipped. NuGet uses
`go test -timeout=15m` under its job deadline. Core client
images build in the background during setup. Before building,
the hosted runner removes unused .NET, Android, Haskell and CodeQL SDKs to leave
room for the pinned image catalog. The build status is published atomically in
`/dev/shm`, independently of the disk holding image layers and build logs, so
disk exhaustion cannot hide a failed build behind an image-readiness timeout. The acceptance
step monitors the image-build exit status, fails promptly and prints the build
log on failure, and starts tests only after every selected image builds
successfully. Local `make accept` runs the deterministic scenarios
with the default 15-minute test watchdog;
set `ARTIFACTWEAVE_ACCEPT_TAGS=@bowerlive` for the live public probe.

On macOS with Docker Desktop and cached Go dependencies, the four restore
scenarios (five executions) passed in 15.27s. The tagged command took 26.05s
wall time including compilation on 2026-12-10.

Gradle runs in its own informational job with a 10-minute step deadline. It
cannot consume the required jobs' budgets or prevent their coverage upload.
Its available same-revision coverage joins the merge, but the >=95% total and
>=90% per-package thresholds and every required native scenario remain gating
without it. [#705](https://github.com/weaveplatform/artifactweave/issues/705)
tracks this bounded partition; the broader affected-code and release-only CI
design remains in [#673](https://github.com/weaveplatform/artifactweave/issues/673).

Previously the job budget was documented but not configured, and `make accept`
inherited Go's 10-minute test watchdog. [PR #643's acceptance run](https://github.com/weaveplatform/artifactweave/actions/runs/39626830399/job/119314120059)
reached that watchdog while the suite was progressing, despite a successful run
on the same commit. Making both limits explicit removes that mismatch without
changing scenarios, required jobs, coverage artifacts or thresholds. Historical
measurements below retain the limits that applied when they were recorded.

New adapters must fit within their assigned job budget. If they cannot, a
reviewed partition must retain every required scenario, merge all coverage
artifacts and join the required quality gate.

## Controlled upstream tests

P9's [`internal/artifacts/adapters/upstream/fakeupstream`](../../internal/artifacts/adapters/upstream/fakeupstream/README.md)
supplies chi HTTP/HTTPS fixtures for transport, cache and adapter tests. Its self-checks are
`TestAcc` tests, so they run in the Go acceptance job (`make accept-go`, without the
race detector or shuffle); the package remains in the normal merged coverage gate,
with no new exclusion. They cover mutable artifacts
and metadata, validators/ranges, auth, cookies, TLS/mTLS, restricted forward/CONNECT
proxies, cancellation and network/content faults using barriers and an injected
clock. They make no requests to public registries.

The local Go 1.27.3 darwin/arm64 race/shuffle run took 1.4 seconds for three
repetitions and reported 95.7% statement coverage. This is local unit evidence, not a
Linux acceptance timing estimate. The harness adds no acceptance scenario or timeout
increase. Native remote adapter tickets must configure clients only with the
application endpoint, use fresh client caches, and assert upstream counts and byte
hashes so cache hits or direct internet fallback cannot conceal a missing adapter.
Their additional elapsed time must be measured within the 900-second Linux job
budget described above. If partitioning becomes necessary, add the new
job's coverage artifact to aggregation and its result to the required gate; preserve
the coverage thresholds. A successful complete real-registry run remains #638.

## Why acceptance runs on Linux only

GitHub's macOS runners have no Docker daemon and the Windows runners only run Windows
containers. testcontainers-go, MinIO, PostgreSQL and the client containers therefore run
only on Linux runners. The real-client acceptance job uses `ubuntu-26.04` to prove the
current Docker engine while `ubuntu-latest` is moving from 24.04 to 26.04; other Linux
jobs use `ubuntu-latest`. Unit suites that need Docker call `t.Skip` when the daemon is
unreachable, so the macOS and Windows unit jobs stay green and cover the same packages
through fakes. See decision
[0015](../research/decisions/0015-testing-and-acceptance.md).

Every test that starts a container asks `pkg/containertest` first: `RequireLinux` in a unit
test, `CheckLinux` in an acceptance step. The check gives the engine 5 seconds to answer,
and a test skips with "the Docker engine did not answer within 5s" when it does not. Docker
Desktop on macOS can accept connections on its socket and never answer, and
testcontainers' own health check then waits with no deadline, so before the bound every
Docker-backed test blocked until the package's `-timeout` killed the test binary and hid
the result of every other test in it
([#458](https://github.com/weaveplatform/artifactweave/issues/458)). The first answer
holds for the rest of the test binary, so later tests do not wait again. On the Linux
runners the engine answers at once and the tests run.

The `@docker` and client scenarios drive the `docker` command itself, so their step "the
Docker daemon can reach the registry" runs `docker info` instead, under the same 5-second
deadline. A `docker info` that does not answer in time is killed, and those scenarios skip
with "docker info did not answer within 5s" in the log rather than hanging until the job's
timeout ([#497](https://github.com/weaveplatform/artifactweave/issues/497)). As with
`CheckLinux`, the first answer holds for the whole acceptance run. `TestAccDockerInfo` checks the
probe against stand-ins that hang, fail and answer.

The two single-image Docker scenarios use `buildx build --load` with one platform and
provenance and SBOM attestations disabled. This keeps their tag as an image manifest
across runner Docker versions, which is the layout their storage and JFrog CLI
build-info assertions exercise. The separate multi-architecture buildx scenario
continues to exercise an image index. An `ubuntu-latest` runner update from Ubuntu
24.04 to 26.04 exposed the implicit build's different manifest layout in both
scenarios; the explicit flags keep the client proof stable on either runner.

The cross-cloud blob mirror scenario (`TestAccCrossCloud` in
`internal/platform/blob/mirror`) is one of those unit suites. It runs MinIO,
fake-gcs-server and Azurite side by side in the Linux unit job and skips on macOS and
Windows; the emulator images are pinned in `pkg/containertest`.

The emulator helpers in `pkg/containertest` (`MinIO`, `FakeGCS`, `Azurite` and their `Run`
forms) pull their image before the testcontainers module starts it, and then check that the
engine has it by its digest. One caller in a test process pulls a given image at a time;
the others wait and then find it. testcontainers-go v0.45.0 pulls a missing image itself,
but reads the engine's answer without decoding it. The engine answers a pull with 200 and
reports a failure part-way, such as a registry error on a layer, inside that answer, so
testcontainers lost the error and the container create failed with "No such image"
([#1448](https://github.com/weaveplatform/artifactweave/issues/1448); upstream
[testcontainers-go#3945](https://github.com/testcontainers/testcontainers-go/issues/3945)).
A failed pull now moves on to the image's second source, a registry that serves the same
digest, as #1321 asks of every CI download:

| Emulator | First source | Second source |
|---|---|---|
| MinIO | `cgr.dev/chainguard/minio` | `docker.io/chainguard/minio`, Chainguard's copy |
| fake-gcs-server | `fsouza/fake-gcs-server` (Docker Hub) | `mirror.gcr.io/fsouza/fake-gcs-server`, Google's cache of Docker Hub |
| Azurite | `mcr.microsoft.com/azure-storage/azurite` | `ghcr.io/weaveplatform/artifactweave-emulators/azurite`, the project's own copy |
| mock-oauth2-server | `ghcr.io/navikt/mock-oauth2-server` | `ghcr.io/weaveplatform/artifactweave-emulators/mock-oauth2-server`, the project's own copy |

A pull by digest is checked against that digest, so both sources give the same bytes. When
every source fails, the start fails with each registry's error, and the next start tries
again. On a digest bump, check that MinIO's and fake-gcs-server's second sources serve the
new digest, for example with `docker buildx imagetools inspect`: mirror.gcr.io holds only
the images it has cached.

### Azurite's copy

Microsoft publishes Azurite only on MCR, and no public registry held a copy (checked
2026-11-13), so the project keeps its own
([#1463](https://github.com/weaveplatform/artifactweave/issues/1463)).
`.github/workflows/emulator-copy.yml` reads the image, `azuriteDigest`, `azuriteCopy` and
`azuriteCopyTag` from `pkg/containertest/emulators.go` and runs on every pull request and
push to main that changes that file, and by hand (`workflow_dispatch`).

- It copies the image with `crane copy` by digest, which writes each manifest's bytes as
  fetched, so the copy keeps the index digest. A `docker pull`, `tag` and `push` would push
  one platform's manifest under a new digest.
- It skips the copy when the tag already serves the digest, and fails when the tag serves
  another digest: on a bump, move `azuriteCopyTag` with `azuriteDigest`.
- It pushes with the job's `GITHUB_TOKEN` and `packages: write`, never a personal
  credential. A fork's pull request has a read-only token, so its run is skipped and the
  push to main after the merge makes the copy.
- It then checks that the copy can be pulled anonymously, as CI pulls it, and reports a
  refusal as a warning and in the run's summary.

The first run, on PR #1501 (2026-11-14), created the package public and linked to this
repository, so CI pulls it without credentials. GitHub's Actions guide says a package a
workflow publishes with `GITHUB_TOKEN` inherits the visibility of the workflow's repository
([Publishing and installing a package with GitHub Actions](https://docs.github.com/en/packages/managing-github-packages-using-github-actions-workflows/publishing-and-installing-a-package-with-github-actions)),
while the Container registry guide says "When you first publish a package, the default
visibility is private"
([Configuring a package's access control and visibility](https://docs.github.com/en/packages/learn-github-packages/configuring-a-packages-access-control-and-visibility)),
and an organisation can forbid public packages under Settings, Packages, "Package
creation". So a copy under a new package name, or after that setting changes, may come up
private. If a run's summary reports a refusal, an organisation owner or the package's admin
makes the package public once:

1. Open <https://github.com/orgs/weaveplatform/packages/container/package/artifactweave-emulators%2Fazurite>.
2. Choose **Package settings**.
3. Under **Danger Zone**, choose **Change visibility**, then **Public**, type the package
   name `artifactweave-emulators/azurite` and confirm. A public package cannot be made
   private again.
4. Rerun the workflow (`workflow_dispatch`); its last step then reports that an anonymous
   pull resolves the digest.

Until the copy can be pulled anonymously, `TestAccAzuriteStartsFromItsCopy` in
`pkg/containertest` skips and says so. Once it can, the test starts Azurite with its first
source replaced by an unresolvable `mcr.invalid` host, so the copy is the only source.

The workflow's `mock-oauth2-server` job copies navikt's mock-oauth2-server the same way. It
reads `oauth2MockDigest`, `OAuth2MockImage`, `oauth2MockCopy` and `oauth2MockCopyTag` from
`pkg/containertest/oauth2mock.go`, and runs whenever that file changes. navikt publishes
only on `ghcr.io/navikt`, so the copy is its second source. Its package,
`artifactweave-emulators/mock-oauth2-server`, is new, so after the first push to main makes
it, an organisation owner makes it public with the steps above, at
<https://github.com/orgs/weaveplatform/packages/container/package/artifactweave-emulators%2Fmock-oauth2-server>
and with the package name `artifactweave-emulators/mock-oauth2-server`. Until then
`TestAccOAuth2MockStartsFromItsCopy` skips and says so.

## Identity-provider fixtures

P21's sign-in tests run against fixtures that speak each protocol and misbehave on demand,
not against a vendor's identity provider (revised ruling R1; Keycloak was rejected as heavy
and needing its login form scraped). Each is labelled a model of the protocol in its doc
comment. All but navikt run in process on every OS, so the sign-in tickets' unit proofs stay
cross-platform:

| Fixture | Where | What |
|---|---|---|
| SAML IdP | `internal/access/accesstest/samlidp.go` | Two providers, `Primary` and `Other`, on x/samlidp; nine faults covering ruling R8 |
| OIDC issuer | `internal/access/accesstest/oidc.go` | Two issuers with discovery, JWKS, code flow with PKCE and userinfo; ten faults |
| GitHub, Google, UAA | `internal/access/accesstest/oauthproviders.go` | Each type's authorize, token and user endpoints at JFrog's default paths |
| Crowd | `internal/access/accesstest/crowd.go` | A model of Crowd's usermanagement REST API |
| Trusted proxy | `internal/access/accesstest/proxy.go` | A reverse proxy that asserts a remote-user header, over plain HTTP |
| navikt | `pkg/containertest/oauth2mock.go` | `ghcr.io/navikt/mock-oauth2-server:8.1.0` by digest (needs Docker); an independent OpenID Provider |

Every in-process fixture but the proxy serves TLS under a CA of its own, returned as
`CAPEM()` and `CertPool()`, so a client that trusts one is refused by the others. The
self-tests prove each fault is refused by a correct client; the SAML client is crewjam/saml's
`ParseResponse` plus a replay set and a signature-algorithm check of the test's own, and the
OIDC client is go-oidc's verifier plus the nonce, subject and `auth_time` checks go-oidc
leaves to its caller. `identity-fixtures.feature`, tagged `@idp_fixtures`, is a smoke check
of the fixtures alone; the sign-in tickets' features prove the server against them.

## Package clients in acceptance

P7's clients (#270) run in the `acceptance` job, and P7's exit checks (#284, #294, #295)
run each with a second version beside the first. P8's clients (#534) join them.
The [CI-installed client inventory](ci-native-client-inventory.md) records the
current binary versions, official release and checksum sources, architecture,
and consuming scenarios for clients installed directly on the runner.
The [client image inventory](ci-client-images.md) records every current
Dockerfile, pinned digest, binary version, release source and compatibility lane.

- **npm, Maven, Python and .NET** run from images pinned by digest in
  `test/acceptance/clients`. Dependabot proposes minor, patch and major updates
  for primary acceptance images. Their PRs need an eligible review and manual
  merge after the real-client Quality gate passes. Across native-client fixtures, prefer
  the latest released supported client and base image that real-client acceptance
  can qualify, including a manual update when the existing rule does not propose
  it. Pin images by immutable digest and tools installed in them to exact versions;
  review a new release against unchanged package bytes and protocol assertions
  before merging its update. Keep an older client line only as a documented,
  separately tested compatibility fixture. The generated image inventory above
  records the current client and base image for each lane, including Debian,
  Opkg, P2, JetBrains and VS Code. Every base update needs the required native CI
  and eligible review before merge. The core job builds its images during setup,
  then compiles the `-cover` binary and runs scenarios after the images are ready. Each
  runs with `--network host` and the runner's user, so it reaches the binary on 127.0.0.1
  and its files can be removed afterwards. `HOME` is the scenario's directory, so each
  client reads the configuration the scenario writes there (`.npmrc`, `pip.conf`,
  `.pypirc`, `NuGet.Config`) and never a developer's.

  | Image | Client | Scenarios |
  |---|---|---|
  | `node.Dockerfile` | Primary Node image with its bundled npm | every npm scenario |
  | `node-npm12/Dockerfile` | npm 12 on Node 24 LTS, the prior Node line (decision 0034, #294), with npm pinned in the file; in a directory of its own so that its Dependabot entry can hold it below Node 25 | every npm client scenario again: each is a Scenario Outline over `npm` and `npm 12` |
  | `maven.Dockerfile` | Primary Maven 3 image on Eclipse Temurin | every Maven scenario |
  | `maven-3.9/Dockerfile` | Maven 3.9 on Eclipse Temurin, in a directory of its own so that its Dependabot entry can hold the 3.9 line | the release and snapshot round trip again, as a Scenario Outline over `Maven` and `Maven 3.9` |
  | `python.Dockerfile` | The newest Python 3 (`slim`) with `pip`, `twine`, `uv`, `poetry` and `pypi-attestations` installed at versions pinned in `python.requirements.in` and `poetry.requirements.in` and moved by hand, from the hashed files `pip-lock.sh` writes, with PyPI then TUNA's mirror of PyPI as sources (#1439); poetry has a virtual environment of its own | every `@pypi` scenario (`Python`) |
  | `dotnet.Dockerfile` | The .NET SDK's newest line, whose `dotnet` carries NuGet's client; Dependabot moves it to each new major, so its file, image and label (`.NET`) name no version (#1241) | every `@nuget` scenario (`.NET`) |
  | `dotnet-10/Dockerfile` | The SDK's LTS line, .NET 10, in a directory of its own so that its Dependabot entry can hold it below .NET 11 | every `dotnet` scenario again: each is a Scenario Outline over `.NET` and `.NET 10` |
  | `r.Dockerfile` | Digest-pinned R with `Rscript` and `install.packages()` | `@cran` source install, cache and virtual scenarios |
  | `puppet/Dockerfile` | Puppet 8.10.0 on Ruby 3.3, in a directory of its own so that its Dependabot entry can hold it below Ruby 3.4, where Puppet cannot extract a module archive (#1126); every Facter 4 release excludes Ruby 4 as well | every `@puppet` scenario |
  | `frogml/Dockerfile` | FrogML 3.0.0 on Python 3.13, in a directory of its own so that its Dependabot entry can hold it below Python 3.14, which the SDK excludes | every `@machinelearning` scenario |

Dependabot moves every image in `test/acceptance/clients` except the Hex
client's, `hex.Dockerfile`. Docker Hub answers 504 when Dependabot lists the
tags of its base, `hexpm/elixir`, which number about a million (#1240). So
`.github/dependabot.yml` ignores that image, and the `hex-image` job in
`deps-refresh.yml` moves it every day with `tools/depsync/hex_image.py`. The job
raises the move on `deps/hex-image`, which `auto-merge.yml` never merges, so it
gets the same review as Dependabot's client image PRs. The
[client image inventory](ci-client-images.md) records how the script chooses the
tag.

The .NET and Maven images pin a line tag such as `sdk:10.0` or `maven:3` by
digest, so the tag does not name the release the scenarios ran, and their
client recipes point to the CI logs for it. After the scenarios, the
`acceptance-nuget` job's "NuGet client versions" step prints `dotnet --version`
for both .NET images, and the `acceptance` job's "Maven client versions" step
prints `mvn --version` (Maven and JDK) for both Maven images whenever it runs
Maven scenarios (#1241).

The `@cran` selector builds this R image when CRAN code changes and runs its
native client scenarios in the Linux acceptance lane. The image is also built
during a full acceptance run. See [CRAN qualification](cran.md) for the client
paths and source fixture.

The existing `@nuget_publish` scenarios also fetch the SDK-generated Portable PDBs by
symbol-server key and compare their bytes, then verify 404 after native package deletion
(#571). The original focused symbol-proof run passed both SDK scenarios together in 5.65
seconds locally on Linux (60 steps), before the expanded publishing lifecycle was combined
with it. It reused the existing images and startup; no debugger tool or additional client
matrix is needed.

- **helm and terraform** are pinned binaries, like `crane`, `oras` and `cosign`, from
  `.github/actions/registry-clients`: helm 4 (`ARTIFACTWEAVE_HELM_BIN`), and the terraform
  that `deploy/check.sh` pins (`ARTIFACTWEAVE_TERRAFORM_BIN`), which the action reads from
  there. They run on the runner, so their scenarios need no Docker; each skips without its
  binary. `HOME`, and helm's configuration, cache and data directories, are the scenario's,
  so `repositories.yaml`, `.terraformrc` and `.terraform.d/credentials.tfrc.json` come from
  there; the runner's `HELM_*` and `TF_*` variables are dropped.
  The `@terraform_providers` scenarios additionally use the official null provider
  archive pinned in the generated native client inventory (`ARTIFACTWEAVE_NULL_PROVIDER_ZIP`), downloaded and SHA-256 checked by the same
  action. They install and apply through the signed registry and a TLS network mirror
  without a signing key. Local runs skip without the archive; the mirror also skips on
  macOS/Windows because its `SSL_CERT_FILE` trust arrangement is qualified on Linux.
  CI always supplies both binaries and the archive and executes both paths. The
  mirror proxy overrides the public base URL so its signed archive URLs remain HTTPS.
  Registry scenarios fetch the binary's public discovery document over HTTP and copy
  its `modules.v1` and `providers.v1` URLs into a `host` block in the scenario's
  `.terraformrc`. Terraform requires HTTPS for its own discovery request, but accepts
  HTTP service URLs from this override. The isolated `HOME` default config is deliberate:
  setting `TF_CLI_CONFIG_FILE` disables Terraform's lookup of
  `.terraform.d/credentials.tfrc.json`. The combined `@terraform_registry` scenario
  passes `TF_TOKEN_<host>` directly in the child process environment, including the
  port, and proves it overrides an invalid saved credential. The runner's credentials
  remain excluded. The mirror uses a credentials block for its TLS host instead.
- **The P8 smoke scenarios** were introduced before the P8 formats and still run against generic repositories
  laid out by hand (`package_clients.feature`): `pip download` through `pip.conf` and the
  folder listing, read as a simple index, and `uv pip install` of the wheel's item path;
  `dotnet restore` from a service index that names only a flat container, since
  `dotnet nuget push` needs a publish service that a generic repository lacks; `helm pull`
  through an index made by `helm repo index` and by the chart's URL; and `terraform init`
  of a module whose source is a zip's item URL. The wheel and the nupkg are built by the
  steps, so no scenario reaches a build backend on the network.

- **Maven's build tools** come from the SHA-512 manifest
  [`maven-tools.lock.json`](../../test/acceptance/clients/maven-tools.lock.json)
  (#1852). It pins every plugin and transitive POM and JAR the fixture builds and
  feature command lines need, plus the JF Maven extractor. The native and JVM
  recipe jobs run the `maven-tools` action before any assertion, also on a cache
  hit: it verifies each cached object and repairs missing or corrupt ones through
  `fetch-pinned.sh`, from Google's official Central mirror first and Central
  second. Preparation has a ten-minute budget and a 90-second bound per file; a
  failure stops the job in setup, before acceptance starts. Objects are stored
  by digest, so the cache key is the manifest alone.
  The manifest must name every plugin version the fixture POMs and the
  `org.apache.maven.plugins:...` coordinates in the features and steps use, and
  must record the pinned `jf` release, whose extractor it holds. Product
  namespaces cannot be pinned. A Maven image update needs no manifest change
  while those pins hold.
  Each scenario receives a private repository holding exactly the manifest's
  tools, checked before every Maven command, so a product file or a new fixture
  group there fails the step. Container clients mount it read-only and every
  client, `jf mvn` included, uses it as a Resolver tail. Publishers and consumers
  write to separate heads, because Maven deploy writes remote metadata even
  without install, and fresh consumer heads still resolve products from
  ArtifactWeave. Maven's global settings block `external:*` during every
  assertion, Central included, and leave loopback repositories available
  ([mirror selection](https://maven.apache.org/guides/mini/guide-mirror-settings.html));
  offline mode would also stop the product's HTTP resolution. A tool missing
  from the manifest therefore fails at the command that needed it. The
  release/snapshot and remote features also delete their intended repository
  and require another empty consumer head to fail, even with warm tools.
  For a local native run, execute `python3 test/acceptance/clients/maven-tools.py
  prepare --cache "$AW_MAVEN_TOOLS"` and export
  `ARTIFACTWEAVE_MAVEN_TOOLS="$AW_MAVEN_TOOLS"`, with a disposable path.
- **The JFrog CLI's package commands** use the runner's tools for `jf npm`, `jf mvn` and
  `jf gradle` (Maven 3.10 and Gradle on the default Java 17). The Python and .NET scenarios
  instead mount the pinned CLI into the existing Python and SDK containers, so delegated
  commands use those exact client versions and isolated configuration.
  `jf mvn` runs the JFrog Maven extractor seeded from the same pinned supply: 2.131.0 takes
  `build-info-extractor-maven3` 2.44.1, the first release that starts on Maven 3.10, whose
  Maven Resolver 2.x dropped the constructors 2.43.9 called
  ([#523](https://github.com/weaveplatform/artifactweave/issues/523)). Its builds set
  `maven.compiler.release` to 17 for the runner's Java, and install into the scenario's own
  local repository with the private tool repository as its Resolver tail. Each
  isolated JF home receives `dependencies/maven/2.44.1/` with the checksum-pinned
  uber JAR, matching the pinned
  [CLI Maven bootstrap](https://github.com/jfrog/jfrog-cli-artifactory/blob/30c80a7deec4/artifactory/commands/mvn/utils.go)
  and [extractor version/filename](https://github.com/jfrog/build-info-go/blob/f0cd26bfc2de/build/maven.go).
  The install plugin is explicitly pinned to
  [3.2.0](https://maven.apache.org/plugins/maven-install-plugin/plugin-info.html)
  alongside the existing lifecycle plugins, matching the primary pinned Maven
  3.10 image's effective install binding. The "Maven client versions" step prints the runner's `mvn --version`
  beside the images'.
- **Gradle** runs informationally for M2 (decisions 0015 and 0036). `make accept` runs with
  `ARTIFACTWEAVE_ACCEPT_TAGS=~@gradle`, and a later step with `continue-on-error` runs the
  `@gradle` scenarios against a binary built with the same flags, so its build is a cache
  hit and its coverage joins `cover/accept`. A failure there shows on the step and leaves
  the job green.
- **Go** is the runner's toolchain, with `GOTOOLCHAIN=local`, no checksum database
  (`go_sumdb.feature` runs one of its own) and every cache under the scenario's directory. The go command sends credentials only over
  HTTPS, and the binary serves plain HTTP, so the `@go` scenarios put a TLS-terminating
  reverse proxy in front of the binary. go trusts it through `SSL_CERT_FILE`, which macOS
  and Windows honour from Go 1.27, so these scenarios also run locally on macOS.

**Added time for the clients (#270): about a minute.**

| Run | Job | `make accept` |
|---|---|---|
| Cold Maven cache (run 38943154688) | 274 s | 235 s |
| Warm Maven cache (run 38944697563) | 271 s | 229 s |
| The last four runs on `main`, before these clients | 192 to 245 s | 157 to 201 s |

At that checkpoint, image builds overlapped setup and the binary's compile, so
the measured cost was the three scenarios themselves. The cache saved little,
because the plugins were about 16 MB.

**Added time for the P7 exit checks: about two minutes.** The acceptance job took 445 s on
#519 against 331 s on `main` before it, within the job's 15-minute budget. Measured
locally, scenario by scenario: the second npm run adds about a minute,
most of it the login scenario's paced prompts; the Maven scenarios, the second Maven run and
`jf mvn` add about a minute and a half, mostly plugin downloads into fresh local
repositories; the wiring scenario takes about a second. The Gradle step adds under a
minute.

**Added time for the P8 clients (#534): about ten seconds, inside the spread between runs.**
The acceptance job took 505 s on #563 (`make accept` 439 s), against 404 to 605 s
(`make accept` 356 to 528 s) in the last four runs on `main` before it. Measured locally,
the five P8 smoke scenarios take about 8 s together: a `dotnet restore` about 2 s for each
SDK, the Python tools under 2 s, and helm and terraform a second or less each. The three
images build in the background with the other four, and the helm and terraform downloads
add about a second to the clients step.

**Terraform registry exit checks (#556): one additional native scenario.** A local
Linux run of all six `@terraform` scenarios took 12.83 s, excluding compilation and
the Docker availability probe. The new combined module/provider scenario took 4.27 s
(4.36 s in isolation), including anonymous rejection, environment credentials,
newest-compatible module selection, plan/apply and delete/reindex/restore recovery.
The existing JFrog publishing scenario now also asserts the selected module version
and runs `terraform plan`; all its commands together took 1.72 s. These measurements
used the Linux runner on an ARM64 host, with the pinned AMD64 Terraform 1.16.4 and
null-provider fixture and native ARM64 JFrog CLI 2.126.0. They describe scenario cost,
not a measured change in the full CI job. CI continues to run the pinned AMD64 clients
under its 900 s job budget. No new image, provider download or service is added; the
full acceptance job remains the budget check. Without the Terraform binary, all six
scenarios skip cleanly.

**Classic Helm remote checks (#630).** `@helm_remote` reuses the [pinned Helm client](ci-native-client-inventory.md) and
throwaway signing keys. Three scenarios prove cold signed pulls, fresh-client
offline reuse in both URL modes, and native rejection of tampered signatures.
The combined local classic/remote run passed 7 scenarios and 240 steps in 14.96 s
on the local Linux runner (18.39 s including the binary build). No client image or
background service was added. CI's full acceptance job remains the merged budget
check; OCI remote proof has its own #624 scenarios.

**Helm exit checks (#551): seconds of additional client work.** The existing classic
and OCI scenarios now verify signed provenance, search and rendering, OCI login and
show, and replacement with and without Delete permission. Two additional scenarios
cover layout enforcement and index changes after deploy, copy, move, delete and partial
reindex. They reuse the [pinned Helm and JFrog binaries](ci-native-client-inventory.md), with no extra
client image or service.

Local `@helm` measurements on macOS, excluding the binary build and Docker probe:

| Scope | Scenarios | Time |
|---|---|---|
| `main` at `a3aa194b` | 5 | 11.18 s |
| Expanded exit checks | 7 | 6.73 to 13.45 s |
| New enforcement and lifecycle scenarios, within the final run | 2 | 1.24 s |

Concurrent checks on the developer host make the end-to-end difference smaller than
the variation between runs; these measurements do not establish a precise Linux
increment. The last successful
[main acceptance job](https://github.com/weaveplatform/artifactweave/actions/runs/39443555721)
took 618 s (`make accept` 542 s), against the 900 s budget. The full Linux job remains
the budget check for each PR. With neither client binary configured, all seven Helm
scenarios skip cleanly.

**PyPI exit checks (#541): native installs and build records.** The `@pypi`
scenarios now exercise pip, uv and Poetry in HTML and JSON mode, offline sdist builds,
required hashes, yanking and exact pins, layout and overwrite permissions, Warehouse
JSON, and delete/reindex recovery. JFrog pip/twine and uv verify dependency and
artifact build records; JFrog Poetry verifies publishing and an artifact build record.
The existing single pinned Python image supplies every tool.

The final local Linux-container run completed **13 scenarios and 326 steps in
24.64 s**, including the original generic-repository smoke scenario; the complete Go
package run took 28.39 s including its binary build and Docker probe. The same local
setup ran the five pre-change scenarios at `7e8eebe0` in 5.79 s, an observed local
increase of 18.85 s. These are local measurements, not a Linux CI increment. Without configured client images, all 13
scenarios skip their client-dependent steps cleanly.

The pre-change [main acceptance job](https://github.com/weaveplatform/artifactweave/actions/runs/39578651300/job/119150454360)
took **674 s** overall, with **495.884 s** inside the Go acceptance suite and 596 s
for the `make accept` step. At this P8 checkpoint the 900 s job budget and 600 s
test watchdog were unchanged; the full PR acceptance run and the P8 integration
run supplied the budget checks. The current limits are documented above.

Two pinned-client limits are documented in [decision 0037](../research/decisions/0037-pypi.md):
Twine 7 refuses `--skip-existing` for private URLs before uploading (ordinary identical
retries succeed), and JFrog 2.126.0 rewrites Poetry's install source without `/simple`.
Native Poetry installation and JFrog pip/uv dependency records are verified; the
JFrog Poetry build proof uses publishing.

**NuGet exit checks (#547): about 48 seconds of added local client work.** Existing publish/v2 scenarios now run clean-cache
restores of native packages on both pinned SDK images, verify SHA-512 lock hashes,
duplicate/refusal and delete/re-push behavior, standalone symbols and forced
authentication. Four added scenarios cover snapshot cleanup and JFrog native
push/restore build records. The v2 JFrog restore uses an explicit `NuGet.Config`:
JFrog 2.126.0 native mode was observed to ignore `--nuget-v2` and use v3.
The pinned SDK images have neither `nuget.exe` nor Mono, so this matrix does not
claim legacy `nuget.exe list` or `jf nuget restore` coverage. It exercises v2
NuGet.Protocol through `dotnet package search`/`restore` and `jf dotnet`.

The NativeAOT `dotnet` host, the default since .NET 11, prints a NuGet command's
result and then never exits when it is the container's PID 1 and `HOME` has no
`~/.dotnet` first-use files, which is the case in every new scenario. On the
.NET 11 RC2 image, #547 saw push hang this way, and the scenarios gave search,
push, sign and verify Microsoft's documented
[`DOTNET_CLI_ENABLEAOT=false` fallback](https://github.com/dotnet/core/blob/main/release-notes/11.0/preview/preview7/sdk.md),
which swaps in the managed host. #1241 found the same hang on the released SDK
11.0.100 (linux/arm64), and its cause: each of those commands, and even
`dotnet nuget --version`, exits at once under Docker's init, with a `HOME` that
already holds the image's `~/.dotnet` files, or with the fallback. So
`runDotnet` and `runVerifiedDotnet` start the container with `docker run --init`,
and every command, restore, pack and delete included, runs on the SDK's default
host. `jf dotnet` needs neither: jf is the container's PID 1 and starts dotnet as
its child. Every successful client command must still exit zero.

Local Linux ARM64 Docker measurements, with warm images and excluding the binary
build and Docker probe:

| Scope | Scenarios | Time |
|---|---:|---:|
| Original publish outline, with the same managed push fallback | 2 | 8.98 s |
| Expanded publish outline | 2 | 30.77 s |
| New JFrog build-info outlines | 2 | 17.91 s |
| New snapshot retention outlines | 2 | 4.50 s |
| Added v2 search/restore example on the second .NET image (then a .NET 11 release candidate) | 1 | 3.85 s |
| Complete final `@nuget` matrix (518 steps) | 16 | 71.31 s |

The approximately 48 s increment is the expanded outline's difference plus the
five new examples. A concurrent earlier run was slower; the full Linux CI job
remains the check against the 900 s budget. No image or timeout was added.

**P8 final wiring and phase sign-off (#560).** The final cycle reuses the pinned Python
and .NET SDK images in the [image inventory](ci-client-images.md), plus Helm,
Terraform, the null provider and JFrog CLI in the [native inventory](ci-native-client-inventory.md). It adds no client
image or background service. The [implementation plan](../implementation/plan.md#p8-pypi-nuget-helm-terraform-locals)
maps each native exit criterion to its permanent feature and prerequisite PR.

The `@p8_wiring` outline uses the existing wheel, nupkg, Helm chart and Terraform archive
fixtures. It checks both source and target indexes and actual download bytes after REST
deploy, copy, delete, trash restore and reindex. Terraform module and provider-mirror
downloads follow the signed URLs returned by their protocols. A read-only SQLite query
waits for each accepted reindex to complete, with a 20-second deadline and diagnostics for
failed or parked work. This observer changes no stored content or index. Only the Helm
case needs an external binary; none needs a client container.

| Measurement | Acceptance job | Go acceptance package | Interpretation |
|---|---|---|---|
| Main `7e8eebe0`, [run 39578651300](https://github.com/weaveplatform/artifactweave/actions/runs/39578651300) | 674 s | 495.884 s | Baseline before the final P8 cycle; the `make accept` step took 596 s |
| All eight final-cycle PRs, integration `25e3b8f7`, [run 39587717027](https://github.com/weaveplatform/artifactweave/actions/runs/39587717027) | 748 s | 583.244 s | Complete native acceptance passed; the `make accept` step took 673 s |
| Local shared wiring, macOS | Not a CI measurement | 7.973 s | Six scenarios / 207 steps: 3.187 s of scenarios, including the existing P7 case; the five P8 cases took 2.03 s together |

The complete final-cycle run took 74 seconds more for the Linux acceptance job and
87.360 seconds more for its Go acceptance package than the main baseline. These are
observed differences between CI runs, not isolated per-feature costs: compilation, cache
state and host load vary. Local increments from individual tracks must not be summed and
presented as a CI measurement. The complete job passed within 900 seconds and its tests
within the existing 600-second watchdog. The reported Go package elapsed time also includes
the binary build in `TestMain`, before `m.Run` starts that watchdog. Informational Gradle
acceptance took a further 24.368 seconds, included in the job total. The integration branch
combines PRs #603 through #610; its merge resolutions preserve all native assertions and
status/principal rows.
All prerequisite PRs and PR #609 are merged. PR #609 recorded the final phase sign-off
and reran the quality gate on the merged base, including the dependency refresh in #602;
the table above retains the earlier combined integration measurement.

Pinned-client boundaries are part of the evidence, not skipped success assertions. Twine
7 rejects private-registry `--skip-existing` before HTTP; ordinary retries are tested.
JFrog Poetry's pinned install source rewriting omits `/simple`, so native Poetry proves
installation and JFrog Poetry proves publishing/build-info. The .NET SDK images have no
nuget.exe/Mono, and JFrog's observed native-mode `--nuget-v2` behavior is bypassed with an
explicit v2 source whose Download requests are asserted. The .NET client containers
run under Docker's init, so the SDK's default NativeAOT host exits after each command
(#1241, described under the NuGet exit checks above); every command still must exit zero.
The Terraform backend exercises pasted-token login and saved-token reuse; `login.v1`
browser approval remains deferred to #262.

### Server 500s behind a passing command

Some clients move on after a request fails: they try another file name, skip a
file they treat as optional, or only warn when a checksum cannot be uploaded or
fetched. Such a client exits 0 when the server answers one of its requests 500,
so "the command succeeds" alone hides the server's fault (#1270, #1388). After
each command of those clients, a scenario runs
`the server answered no request with 500 since the last command`. It reads the
server's access and `panic` lines written since the command started, and fails
naming each request answered 500, followed by the server's error and warning
lines.

Every command runner (`runClient`, `runCurl`, `runJFIn`, `runAPMIn`, the
Hugging Face CLI and the Terraform backend's login) notes how far the log has
run when its command starts. A step that runs several commands as one, such as
the Hugging Face transfers and the Terraform backend's lock contention, puts the
mark back at its own start, so the check covers all its commands. Before
reading, the step sends a ping with a request ID of its own and waits for its
line, because the client's last access line can reach the log after the client
exits.

Research in client source and docs (#1388) found these clients move on after a
500, so their scenarios run the step after every command:

| Client | Request it moves past |
|---|---|
| LuaRocks | each manifest name it tries in turn (`manifest-5.5.zip`, then the others) |
| Maven 3.9 and 3.10 | a snapshot's `maven-metadata.xml`, answered by the plain `-SNAPSHOT` name; Maven 3.9 also only warns when a checksum upload fails |
| Gradle and Ivy (system recipes) | `.sha256` and `.sha512` uploads, `ivy.xml` and checksum fetches |
| sbt (Coursier) | a checksum fetch, which falls back to no checksum |
| RubyGems and Bundler | `/versions`, which falls back to the full index |
| Mix (Hex) | an optional dependency's package record |
| npm 11 and 12 | the packument check in `publish`, and the web login request |
| Poetry and uv | a lazy wheel range read; uv's upload checks the file after a 500 |
| NuGet (.NET 11 and 10) | the v2 feed root |
| Terraform | the `tfe` ping, the organisations lookup on login, the unlock after a state push or workspace delete, and a HEAD on a module archive, answered by a GET |
| Helm 4 | the registry token request at login |
| Hugging Face CLI (Xet) | the deduplication query |
| JFrog CLI (`jf`) | side requests: the skills version check, evidence verification on install, build-info and property updates, and `jf mvn` checksum uploads |
| APT | a `by-hash` index URL, then the compressed index, each answered by the next form; `apt-get update` only warns when an index fails |
| Eclipse P2 | `p2.index`, and a composite child that fails to load or serve an artifact |
| R | `PACKAGES.rds` and `PACKAGES.gz`, answered by the next index form |
| micromamba | the `repodata.json.zst` and shard index checks, and a platform subdirectory's repodata |
| Git LFS | the lock verification before a push, when `locksverify` is unset |
| crane | a manifest HEAD in `digest`, answered by a GET, and a cross-repository mount in `copy` |

A command of these clients that the scenario expects to fail runs the step too,
so a 500 cannot pass for the refusal the scenario expects.

Dart pub, Composer, Cargo, pip, Twine, Go, CocoaPods, Bower, Chef, Puppet,
Ansible Galaxy, FrogML, the JetBrains and VS Code clients, APM, Bazel, DNF, apk,
opkg, Nix, Vagrant, oras, cosign and the Docker daemon on the CI runner exit
non-zero when the server answers 500, so "the command succeeds" already covers
them.

## Anonymous registry clients

The `@clients @registry_anonymous` scenarios in
[`registry_anonymous.feature`](../../test/acceptance/features/registry_anonymous.feature)
qualify #303 with pinned crane and the Linux Docker daemon. Both start with a fresh
empty client configuration after an administrator publishes the image through crane;
the daemon never receives that administrator login. The layer includes the fixture's
host identity so an earlier run's daemon cache cannot replace the native blob read.

Pulls fail with anonymous access disabled, and with the descriptor switch enabled
without a grant. An explicit repository-specific anonymous Read grant permits the
pull through a registry token. Access logs must identify the manifest and blob reader
as `anonymous`. The image digest stays intact, anonymous pushes and reads of a
populated private repository fail, and revoking Read prevents another pull.
Expected failures also reject server errors. The existing anonymous `/v2/` Bearer
challenge is retained. These cases run in the required native-client partition;
the Docker scenario needs Linux, while crane can also run on an opted-in local host.

## Transient infrastructure failures

These failures came from the runners or a download host rather than the code, and each
needed a manual rerun (#148, #2063). CI now absorbs them.

| Failure | Response |
|---|---|
| `create container: reaper: … wait for reaper …: context deadline exceeded` | `quality-gate.yml` sets `TESTCONTAINERS_RYUK_DISABLED=true`, so testcontainers-go never starts its reaper (Ryuk). Hosted runners are discarded after each job, so nothing is left behind. The emulators terminate at the end of each test through `testcontainers.CleanupContainer`. The PostgreSQL container that `internal/platform/sql/sqltest` shares across a test binary stays up until the runner goes. Local runs keep the reaper, which removes that container when the binary exits |
| `read "https://proxy.golang.org/…": stream error: … INTERNAL_ERROR` | Every Go job runs `.github/actions/go-mod-download` straight after `actions/setup-go`. It runs `go mod download`, retrying twice with 15 s and 30 s pauses, so lint, tests, `go tool` and golangci-lint then read the module cache and never fetch. Only the download is retried: a failing test or lint step still fails |
| `curl: (22) The requested URL returned error: 618` | GitHub answers a passing release-download fault with 618, which curl's `--retry` (timeouts, 408, 429 and 5xx) passes over. Every pinned download runs curl with `--retry 4 --retry-all-errors --retry-delay 3`, most through `test/acceptance/clients/fetch-pinned.sh`, so any failure is retried on the same source before a second source is tried or the job fails. A download with one source (JFrog's Terraform providers, the tools `deploy/check.sh` fetches, and the sbt and IntelliJ IDEA tarballs of the client images) sets `FETCH_PINNED_ROUNDS=3`, which goes through those tries three times with 20 and 40 second pauses, about a minute and a half in all, because GitHub has answered 500 to all five tries of one round. The SHA-256 is still checked on whichever answer is kept, and `tools/depsync/fetch_pinned_test.py` serves 618s to the real script |
| `[launcher] could not retrieve sbt 2.0.12` after `Server returned HTTP response code: 429` | Maven Central rate-limited the sbt image's bootstrap, including requests redirected from the sbt release repository ([#2210](https://github.com/weaveplatform/artifactweave/issues/2210)). [The bootstrap script](../../test/acceptance/clients/sbt-bootstrap.sh) tries Central, Google's Central mirror after 20 seconds, and Central again after another 40 seconds. A successful mirror attempt seeds the canonical Maven Central paths in the Coursier cache for the recipe runs. Exhausting the three attempts fails the image build |
| The sbt image's build stops after `[launcher] getting org.scala-sbt sbt 2.0.12`, and the JVM job is cancelled | A Maven Central download stalled and held the bootstrap without limit ([#2139](https://github.com/weaveplatform/artifactweave/issues/2139)). Each bootstrap attempt now ends after 180 seconds (`timeout`), and the JVM's URL connections give up on a connect after 15 seconds and on a silent read after 30, so a stalled attempt fails and the next spaced round runs. The JVM job's 30-minute budget holds all three attempts and their pauses |

## Real-cloud conformance (manual)

`cloud-conformance.yml` runs the blob contract (`blobtest.Run`) and the research 18
probes against a real Google Cloud Storage bucket, a real Azure Blob Storage container
and a real Amazon S3 bucket. fake-gcs-server, Azurite and MinIO do not enforce compose
preconditions, copy-source authorisation, signed URLs, S3's copy limits or service
limits, so this is the only check of them. The workflow is not part of the gate: it needs
cloud credentials and is started from the Actions tab (**Run workflow**, target `all`,
`gcs`, `azure` or `s3`). Each run
writes under `conformance/<random>/` and deletes that prefix when it ends. The step
summary lists the `PROBE` lines that answer the open questions in
[research 18 §4](../research/18-cloud-blob-storage.md#4-open-questions-for-a-real-cloud-check).
A run whose variables or secrets are missing fails rather than skipping. All three jobs run
in the `cloud-conformance` environment, because the clouds trust that environment's
subject and nothing else (see [Cloud trust and environments](#cloud-trust-and-environments)).

| Name | Kind | Value |
|---|---|---|
| `CONFORMANCE_GCS_BUCKET` | variable | The bucket (`terraform output bucket` in `deploy/platform/terraform/gcp/single-bucket`) |
| `CONFORMANCE_GCP_SERVICE_ACCOUNT` | variable | The data-plane service account the job acts as (`terraform output conformance_service_account` in `deploy/ci/terraform/gcp`). `gcp/single-bucket` grants it `roles/storage.objectAdmin` on the bucket, and it signs URLs through IAM `signBlob` as itself |
| `CONFORMANCE_GCP_WIF_PROVIDER` | variable | The Workload Identity Federation provider (`terraform output workload_identity_provider` in `deploy/ci/terraform/gcp`). The job exchanges its GitHub OIDC token for the service account, so no key is stored; organisations enforcing `iam.disableServiceAccountKeyCreation` allow no keys anyway |
| `CONFORMANCE_AZURE_ACCOUNT` | variable | The storage account (`terraform output account` in `deploy/platform/terraform/azure/single-bucket`). It allows no Shared Key |
| `CONFORMANCE_AZURE_CONTAINER` | variable | The container in that account |
| `CONFORMANCE_AZURE_CLIENT_ID`, `CONFORMANCE_AZURE_TENANT_ID`, `CONFORMANCE_AZURE_SUBSCRIPTION_ID` | variables | The data-plane managed identity the job logs in as with `azure/login` (OpenID Connect), from `deploy/ci/terraform/azure`. `azure/single-bucket` grants it Storage Blob Data Contributor on the account |
| `CONFORMANCE_S3_BUCKET` | variable | The bucket (`terraform output bucket` in `deploy/platform/terraform/aws/single-bucket`) |
| `CONFORMANCE_AWS_ROLE_ARN` | secret | The data-plane role the job assumes with `aws-actions/configure-aws-credentials` (OpenID Connect), from `deploy/ci/terraform/aws`. A secret rather than a variable because the ARN carries the account ID, which the public workflow logs must not show; the action also masks the account ID. The role has no policy of its own: `aws/single-bucket`'s bucket policy grants it that bucket's objects |
| `CONFORMANCE_AWS_REGION` | variable | The role's region |

`make ci-github-vars CLOUD=gcp` (and `CLOUD=azure`, `CLOUD=aws`) sets the identity
variables; `make gcp-github-vars`, `make azure-github-vars` and `make aws-github-vars` set
the bucket and account.

Give every store a lifecycle rule that deletes `conformance/` objects after a day, in
case a cancelled run skips its cleanup; on S3, also abort incomplete multipart uploads,
which are billed until aborted. On GCS, a bucket with soft delete enabled bills
the deleted temporary parts for the retention period.

The same tests run from a workstation. They skip unless their variables are set:

```bash
make gcp-conformance     # or, by hand, after make gcp-credentials (writes .local/gcp-credentials.json):
ARTIFACTWEAVE_TEST_GCS_BUCKET=$(terraform -chdir=deploy/platform/terraform/gcp/single-bucket output -raw bucket) \
ARTIFACTWEAVE_TEST_GCS_ACCESS_ID=$(terraform -chdir=deploy/platform/terraform/gcp/single-bucket output -raw service_account) \
GOOGLE_APPLICATION_CREDENTIALS=deploy/platform/terraform/gcp/single-bucket/.local/gcp-credentials.json \
  go test -count=1 -v -run 'TestAccContractOnRealGCS|TestAccRealGCSProbes' ./internal/platform/blob/gcs/

make aws-conformance     # or, by hand, after aws login:
ARTIFACTWEAVE_TEST_S3_BUCKET=$(terraform -chdir=deploy/platform/terraform/aws/single-bucket output -raw bucket) \
ARTIFACTWEAVE_TEST_S3_REGION=eu-west-2 \
  go test -count=1 -v -run 'TestAccContractOnRealS3|TestAccRealS3Probes' ./internal/platform/blob/s3/

make azure-conformance   # or, by hand, after az login:
ARTIFACTWEAVE_TEST_AZURE_ACCOUNT=$(terraform -chdir=deploy/platform/terraform/azure/single-bucket output -raw account) \
ARTIFACTWEAVE_TEST_AZURE_CONTAINER=artifactweave \
  go test -count=1 -v -run 'TestAccContractOnRealAzure|TestAccRealAzureProbes' ./internal/platform/blob/azure/
```

The GCS run acts as the conformance service account through the impersonated credentials
`make gcp-credentials` writes from your own Application Default Credentials
(`gcloud auth application-default login`). `deploy/ci/terraform/gcp`
creates the account, lets your login act as it, and holds the federation for the workflow;
`gcp/single-bucket` creates the bucket and grants the account.

The S3 run uses the AWS default credential chain: your `aws login` session locally, the
role `configure-aws-credentials` assumes in the workflow. Locally it acts as your own login
rather than the conformance role, which only GitHub's OIDC token can assume. The contract
lowers the copy limits, so committing its large blob takes the `UploadPartCopy` path that
objects over 5 GiB take on S3.

The Azure run authenticates with `DefaultAzureCredential`: your `az login` locally, the
`azure/login` OIDC session in the workflow. Both hold Storage Blob Data Contributor on the
account, and the probes sign copy sources with a user delegation SAS from it. An
`ARTIFACTWEAVE_TEST_AZURE_ACCOUNT_KEY`, for an account that still allows Shared Key, switches
the contract and probes to that key instead. `make azure-conformance` refuses to run unless
the Azure CLI's active subscription is the acceptance one
(`deploy/ci/check-subscription.sh`, shared by the azure roots, with the subscription in
`deploy/ci/lab.mk`).

## Cloud trust and environments

Each cloud's bootstrap (`deploy/ci/terraform/<cloud>`, decision 0030)
holds GitHub's trust, in two GitHub environments:

| Environment | Identity on each cloud | Rights | Used by |
|---|---|---|---|
| `cloud-conformance` | data plane: `artifactweave-conformance` | objects in the `single-bucket` bucket or account only | `cloud-conformance.yml` |
| `cloud-platform` | deployer: `artifactweave-deployer` | create and destroy scenario resources: the GCP lab project's storage, load balancing, Certificate Manager and the scenarios' DNS zone; Azure's `artifactweave-scenarios-rg` and DNS zone; AWS buckets named `artifactweave-*`, CloudFront, ACM, the scenarios' hosted zone and roles under `/artifactweave-scenarios/`, inside a permissions boundary every role it creates must carry; each cloud's state store | `platform-auth-check.yml`, `platform-scenarios.yml` |

Every trust matches this repository's immutable OIDC subject,
`repo:weaveplatform@336817058/artifactweave@1415179278:environment:<env>`, exactly: GCP's
provider admits only the two environment subjects and each service account trusts one;
each Azure identity has one federated credential for one subject; each AWS role's trust
policy matches one subject with `StringEquals`. `cloud-platform` asks
the maintainer to approve every run, from any branch, so a pull request can prove its own
scenario; self-approval is allowed. `make ci-github-vars CLOUD=<cloud>` creates both
environments (`deploy/ci/github-environments.sh`) and sets these variables:

| Name | Value |
|---|---|
| `PLATFORM_GCP_WIF_PROVIDER`, `PLATFORM_GCP_SERVICE_ACCOUNT` | The provider and the deployer service account |
| `PLATFORM_GCP_PROJECT`, `PLATFORM_GCP_STATE_BUCKET` | The lab project and the remote state bucket |
| `PLATFORM_AZURE_CLIENT_ID`, `PLATFORM_AZURE_TENANT_ID`, `PLATFORM_AZURE_SUBSCRIPTION_ID` | The deployer identity, for `azure/login` |
| `PLATFORM_AZURE_RESOURCE_GROUP`, `PLATFORM_AZURE_STATE_ACCOUNT` | The scenarios resource group and the remote state account |
| `PLATFORM_AWS_ROLE_ARN` (secret), `PLATFORM_AWS_REGION` | The deployer role, for `configure-aws-credentials`, stored as a secret because the ARN carries the account ID; and the region |
| `PLATFORM_AWS_STATE_BUCKET`, `PLATFORM_AWS_DNS_ZONE_ID` | The remote state bucket and the scenarios' hosted zone |

`platform-auth-check.yml` (`cloud-platform`; dispatched by hand, and run on pull requests
that change a bootstrap, after the maintainer approves) logs in to all three clouds as the
deployer and makes read-only calls that need its rights: the GCS state bucket and the DNS
zone's records, the scenarios resource group and the Azure state container, and the S3
state bucket and the hosted zone's records. It creates nothing.

## Platform scenarios (manual)

`platform-scenarios.yml` runs the reference deployments in `deploy/platform/terraform` on
real clouds, from the `cloud-platform` environment, so the maintainer approves every run.
Its inputs are `cloud`, `scenario`, `action` (`test`, `apply`, `destroy` or `reap`),
`instance` and `ttl_minutes`; [`deploy/platform/README.md`](../../deploy/platform/README.md#running-a-scenario-in-ci)
shows how to dispatch each. Every action goes through `deploy/ci/scenario-ci.sh`:

- Terraform, pinned by version and SHA-256 in `deploy/check.sh` as in the `terraform` job, works on a fresh copy of
  the scenario with a backend generated for the instance's state, at
  `scenarios/<cloud>/<scenario>/<instance>` in the bootstrap's state store. On Azure the
  provider and backend exchange the job's OIDC token themselves (`ARM_USE_OIDC`). On AWS,
  `configure-aws-credentials` assumes the deployer from the `PLATFORM_AWS_ROLE_ARN` secret,
  with the account ID masked, and the S3 backend locks with `use_lockfile`.
- `test` builds artifactweave, starts it with the scenario's `artifactweave_config` output,
  and runs `test/platform` through `deploy/ci/platform-tests.sh`, the same step
  `make verify` runs against a scenario applied from a workstation: a 40 MiB deploy and round trip, a ranged GET, the storage
  API's checksums, a `HEAD` answered by the registry, a `downloadRedirect` 302 to the
  scenario's `storage_host` whose signed URL serves the file and a range of it, and the
  same URL refused without its signature. Scenarios add their own checks in
  `test/platform`: the `multi-region` mirrors and `multicloud/mirror` show a copy on each member, the redirect
  preferring the member in the instance's zone, uploads and reads with that member drained
  (artifactweave restarted with its `write_enabled` off), and repair copying back to it once
  re-enabled. Every output reaches the checks through `ARTIFACTWEAVE_SCENARIO_OUTPUTS`. The
  instance is destroyed in a step that always runs.
- `destroy` reads the instance's state from the store first. An instance whose state is
  empty or absent, because its apply failed early, needs no configuration: `destroy`
  removes the empty state and succeeds, so a failed run's clean-up never fails on it.
- Each run works on a copy of the scenario beside a copy of `modules/`, so module sources
  (`../../modules/<cloud>/<capability>`) resolve as they do in the repository.
- `reap` destroys expired instances and deletes resources that outlived their state. AWS
  buckets are found by listing the deployer's `artifactweave-` buckets with their regions and
  reading each one's tags there, because a scenario can span regions and the tagging API
  answers for one region only. A versioned bucket is emptied of its versions first. For
  `aws/cdn`, an AWS `reap` also lists CloudFront distributions and `us-east-1` certificates
  by their tags, disabling a distribution and waiting for every edge before deleting it, and
  finds the untagged origin access control, cache policy, key group, public keys and the
  instance's records by name; `check-clean` looks for all of them. A multicloud `reap` leaves
  these to AWS's. For `gcp/cdn`, a GCP `reap` deletes the load balancer's pieces by name, the
  SSL policy among them, then the Certificate Manager map entries, maps, certificates and DNS
  authorisations by their labels, then the instance's records in `PLATFORM_GCP_DNS_ZONE`;
  `check-clean` looks for all of them too. For `azure/cdn`, an Azure `reap` deletes Front Door
  profiles before anything else in the scenarios resource group and leaves a profile's
  children, its endpoint among them, to it; with a custom domain, it also deletes the tagged
  TXT and CNAME records in the zones the deployer sees. A destroy that fails deletes the
  instance's Front Door profiles directly before it reports the failure, and `check-clean`
  names any profile left as billed by the hour.
- `cloud` may be `multicloud`, for `multicloud/mirror`: the job logs in to GCP, Azure and AWS
  as their deployers, the state lives in GCP's state bucket under `scenarios/multicloud/`, and
  names take AWS's `artifactweave-awscn-` prefix. Its `reap` and `check-clean` look on all
  three clouds; its `reap` deletes only resources labelled with a multicloud scenario, which
  a single cloud's `reap` skips.
- `aws/cdn` and `gcp/cdn` run with a host of their own, `cdn-<instance>` in the bootstrap's zone,
  and a key `scenario-ci.sh` generates for each instance, outside Terraform: a CloudFront key
  pair through `deploy/ci/cloudfront-key.sh` for `aws/cdn`, and a Cloud CDN signed URL key
  through `deploy/ci/cloud-cdn-key.sh` for `gcp/cdn`, which `apply` adds to the backend bucket
  with `gcloud` before applying again to grant Cloud CDN's fill account. Their generic checks'
  redirects go through the real edge; `cdn_test.go` adds `cdnRedirect` alone, the `S3`
  redirect header, filenames kept through the edge cache, an expired signature refused, and
  `jf rt dl` across the edge, with the pinned `jf` the job installs
  (`.github/actions/jfrog-cli`, the acceptance job's pin too). For `gcp/cdn` it first waits,
  up to 45 minutes, until the edge serves a blob of its own from the URL artifactweave
  redirects to, which takes the managed certificate, the load balancer and the grant, and then
  checks that Cloud CDN passes both response overrides to the bucket on a cache fill, which
  Google does not document. The AWS session lasts an hour, so the job renews it before a
  proof's second half and before a clean-up after a failure.
- `azure/cdn` puts a storage account behind a Front Door Premium profile, which bills each
  started hour it exists (about $0.45), so its proof runs `test` alone, its destroy and
  `check-clean`: `prove-matrix.sh` marks it `test` and the workflow skips the later apply,
  destroy and reap. The endpoint's own `*.azurefd.net` host serves, and the account answers
  the runner's address alone. Before artifactweave starts, `frontdoor_test.go` approves Front
  Door's private endpoint connection, which the azurerm provider cannot, and waits for the
  storage firewall and for the edge to reach the account, up to 40 minutes. It runs
  `cdn_test.go`'s checks with a SAS signer, then shows that an edge copy stops being served
  once its SAS and the route's cache cap have passed, and that with the account's public
  endpoint off, a SAS on the account is refused while the edge still serves over Private
  Link. For the same cost, a change to `cdn_test.go` proves `aws/cdn` and `gcp/cdn` but not
  `azure/cdn`, which is proven again only when its own files change or under `prove-all`.
- The `geo-replicated` scenarios add checks that look past artifactweave at the cloud's own
  copy: S3's replication status and the replica object, the GCS bucket's real dual-region
  placement, and the Azure secondary endpoint serving the blob through artifactweave's SAS.
  A copy still in flight after 12 minutes is reported rather than failed, because the
  clouds bound replication only by their recovery point objectives.
- State and plans are never uploaded, and nothing uploads coverage: scenario runs are
  evidence, not coverage, so `make test` leaves `test/platform` out.

On a pull request that changes the workflow, the driver, `test/platform`, a scenario or a
module, the same job runs a proof for each scenario `deploy/ci/prove-matrix.sh`
chooses from the changed paths:

| Changed path | Proves |
|---|---|
| The workflow, `scenario-ci.sh`, `platform-tests.sh` or `prove-matrix.sh` | Every cloud's `single-bucket` |
| `cloudfront-key.sh` | Every scenario whose `ci-vars.sh` takes its key pair (`CLOUDFRONT_*`): `aws/cdn` |
| `cloud-cdn-key.sh` | Every scenario whose `ci-vars.sh` takes its key (`CLOUD_CDN_*`): `gcp/cdn` |
| A `test/platform` Go file | The scenarios it names as quoted `"<cloud>/<scenario>"` literals: `mirror_test.go` the `multi-region` scenarios and `multicloud/mirror`, `replica_test.go` the `geo-replicated` ones, `cdn_test.go` `aws/cdn` and `gcp/cdn`, `frontdoor_test.go` `azure/cdn` |
| A `test/platform` Go file that names none (`harness_test.go`, `generic_test.go`), any other `test/platform` file, or a deleted one | Every cloud's `single-bucket` |
| A module's top-level `.tf` (`modules/<cloud>/<capability>/*.tf`) | Every scenario, in any cloud directory, whose Terraform sources exactly that module |
| A scenario's top-level `.tf`, `.terraform.lock.hcl` or `ci-vars.sh` | That scenario |
| Anything else: READMEs, Makefiles, `tests/`, the local runner (`local.sh`), the bootstraps and the rest of `deploy/ci`, docs | Nothing |

The `prove-all` label proves every scenario that runs in CI (`prove-matrix.sh --all`), on
the push that adds it and on every later push while it stays. Adding any other label proves
nothing. The paths filter still decides whether the workflow runs, so the label proves only
pull requests the workflow covers. `deploy/ci/prove-matrix_test.sh` checks
these rules against a generated tree, and that every scenario a `test/platform` file names
runs in CI; `make deploy-check` runs it first.

Each proof runs `test`; an `apply`, then a `destroy` that has only the remote state; an
instance applied already expired, then a `reap` that removes it; then `check-clean`, which
fails if any state, bucket or resource of the run remains. A scenario `prove-matrix.sh`
marks `test` (`azure/cdn`) skips the middle two, so it creates one instance, not three. A
failed step triggers a clean-up step that destroys the run's instances. Each proof has its own run tag (the pull
request, the run and the scenario's initials) and its own concurrency group, so proofs run in
parallel; its `reap` takes `REAP_PREFIX` and its `check-clean` the run tag, so neither touches
another proof's instances. Both match the tag up to the hyphen before the step, because one
scenario's initials can begin another's (`mirror`'s `m`, `multi-region`'s `mr`).

## OCI conformance

The `OCI conformance` job runs the OCI distribution-spec conformance suite against the
registry (decision 0015, research 23 section 9). `test/oci/run.sh`, which
`make oci-conformance` calls, fetches `opencontainers/distribution-spec` by the commit tag
`v1.1.1` points to and builds `conformance/` with its own `go.mod`; this module never imports
it. The build is cached in `.tools/` per commit. The script then starts one `-cover` binary,
creates the `oci-conformance` and `oci-mount` local `docker` repositories and a `conformance`
user with Read, Deploy and Delete on both, and runs the suite with:

- `OCI_NAMESPACE=oci-conformance/conformance` and
  `OCI_CROSSMOUNT_NAMESPACE=oci-mount/conformance`, so mounts cross repositories;
- `OCI_USERNAME` and `OCI_PASSWORD`, so the suite authenticates as that user;
- `OCI_AUTOMATIC_CROSSMOUNT=0`, as a mount without `from` opens an upload session;
- `OCI_DELETE_MANIFEST_BEFORE_BLOBS=1`, as blob deletes answer 405 (decision 0031);
- `OCI_HIDE_SKIPPED_WORKFLOWS=0`, so the report shows every workflow.

A failed specification fails the job; a skipped one never does. The suite skips some
specifications by design, for example the 201-without-`from` mount when automatic cross-mount
is off, and the 202 follow-up when a mount succeeds with 201.

Each category is one variable at the top of the `Makefile`, switched on by the ticket whose
operations it tests, so turning one on is a one-line change:

| Category | Variable | Switched on by |
|---|---|---|
| Pull | `OCI_TEST_PULL` | #224, with blobs (#222) and manifests (#223) |
| Push | `OCI_TEST_PUSH` | #224, with blobs (#222) and manifests (#223) |
| Content Discovery | `OCI_TEST_CONTENT_DISCOVERY` | #227, once #225 (referrers) and #226 (tags list) had both landed |
| Content Management | `OCI_TEST_CONTENT_MANAGEMENT` | #227, once #226 (deletes) had landed; the suite needs Push and Content Discovery for it |

All four are on: 73 specifications pass and 6 are skipped by design. Setting a variable to 0,
for example `make oci-conformance OCI_TEST_CONTENT_MANAGEMENT=0`, runs without that category.

## Terraform scenarios

All deployment roots require Terraform **1.17 or later**; CI pins **1.17.1**.

`make terraform` runs `test/terraform/run.sh` over `TERRAFORM_SCENARIOS`: the 22 references
in `deploy/artifactweave/terraform/` named `repositories`, `identity`, `oidc`,
`cdn-repositories`, `remote-repositories`, `virtual-repositories`, `webhooks`,
`single-replication`, `projects`, `package-cleanup`, `archive-policy`, `configuration`,
`reverse-proxy`, `general-security`, `ldap-groups`, `trashcan`,
`federated-repositories`, `distribution-keys`, `workers`, `enterprise-authentication`, `scim` and `lifecycle`.
`configuration`,
`reverse-proxy` and `ldap-groups` qualify the seven P12 resources (#1837):
`artifactory_proxy`, `artifactory_property_set`, `artifactory_backup`,
`artifactory_mail_server`, `artifactory_repository_layout`, `platform_reverse_proxy` and
`artifactory_ldap_setting_v2`, each in two revisions read back through the XML descriptor,
the `webServer` API or the Access API, and destroyed. `test/terraform/check-p12.py` records
every step in a ledger and fails the run when a resource of a P12 scenario that ran lacks
one, scans the run's database, logs and retained evidence for the fixture secrets, and
writes sanitized provenance to `cover/terraform/p12-provider-evidence.json`, which the job
uploads with the coverage. `trashcan` qualifies
`artifactory_trashcan_config` against the descriptor's `trashcanConfig` (#1829). XML
descriptor GET is required for these pinned provider controls, so a missing implementation
fails the required conformance lane. `general-security` reads back through
`GET /artifactory/api/securityconfig`, so a server without it fails the lane the same way.
`ldap-groups` qualifies two `artifactory_ldap_group_setting_v2` settings over a disabled
`artifactory_ldap_setting_v2` connection (#1834), reading both back through the Access API
and requiring the XML descriptor to carry no `ldapGroupSettings`, as 7.161.26's
`SecurityType` does not (#1905); the deprecated `artifactory_ldap_group_setting`, which
reads them from the XML, cannot read back there, as on 7.x from 7.57.1.
`enterprise-authentication` qualifies the lifecycle of `platform_saml_settings`,
`artifactory_oauth_settings`, `platform_crowd_settings` and `platform_http_sso_settings`, all
disabled (#2636): apply, update, empty plan, import by each resource's documented ID and
destroy, with the write-only secrets kept out of every response, log and data file. Sign-in
through each provider has its own proof.
`scim` qualifies the lifecycle of `platform_scim_user` and `platform_scim_group` (#2696):
two users and one group are applied, then changed by a second revision (the first user's
e-mail address, the second user deactivated, the group reduced to the first user), planned
empty, imported into a separate state by `username` and by the group's `id`, and destroyed.
Each read goes through the SCIM API and the Access API, and neither user has an internal
password. After the destroy both users and the group must answer 404 and the state must be
empty. Sign-in of a provisioned user, and revocation on deactivation, have their own proofs.
`lifecycle` qualifies `platform_lifecycle_stage` and `platform_lifecycle` (#2838): two global
stages, one project stage and the project's lifecycle in three revisions. Its checker,
`tools/lifecycleproof`, is Go: after each revision it compares the stages and the order of
the lifecycle on the server with the scenario's `fixture` output. The global lifecycle is not
managed here; `TestAccLifecycle` proves it through the API.
- It downloads `terraform-provider-artifactory_<version>_<os>_<arch>.zip` and
  `terraform-provider-platform_<version>_<os>_<arch>.zip` and
  `terraform-provider-project_<version>_<os>_<arch>.zip` once into a filesystem mirror,
  checking each against the SHA-256 pinned in the script. The zips come from JFrog's GitHub
  releases only: the Terraform and OpenTofu registries point at the same assets, so there
  is no second source, and the job fails when GitHub is down
  ([#1341](https://github.com/weaveplatform/artifactweave/issues/1341)).
- It points `TF_CLI_CONFIG_FILE` at a CLI configuration that installs all three providers only
  from that mirror.
- For each scenario it runs `terraform init -lockfile=readonly` and `terraform validate`.

Each scenario's committed `.terraform.lock.hcl` holds its providers' hashes for linux and
darwin on amd64 and arm64.

In apply mode the driver starts an owned atomic-coverage server with explicit private
SQLite/filesystem configuration. It removes inherited `ARTIFACTWEAVE_*` settings only
for that child, leaving caller and client options intact. The fresh JSON log names
the child's private ephemeral backend. An owned TCP forwarder binds the requested
frontend and checks Linux `/proc` or macOS `/usr/sbin/lsof` evidence that each connected
peer socket belongs to the child before forwarding client bytes. Verified connections
stay pinned without reconnecting; replacement listeners during shutdown drain cannot
receive authentication or provider traffic. Missing socket evidence fails closed.
On failure the frontend stays bound in quarantine, refusing further connections,
until active client commands finish and parent cleanup reaps it; a private failure
marker also rejects subsequent commands. Provider retries cannot reach a replacement
frontend during that interval.
Failure or the ten-second startup deadline prevents authentication
and provider effects; direct fixture HTTP bypasses ambient proxies. `TERRAFORM_PORT`
retains its default 18081. `TERRAFORM_WORK` retains a parent directory containing a new
private `run.*` per invocation; the printed path locates its configuration, state and
startup evidence. Automatic workspaces are removed on success and retained on failure.
`python3 -I test/terraform/driver_test.py`, also run by `make deploy-check`, checks
failed/occupied/missing-listener/racing-exit/timeout startup with only owned ephemeral
listeners, a Go/chi HTTP model built once and stub clients. Draining-child/replacement
and native-provider reconnect cases exercise connection ownership after startup.
Real provider effects remain the existing provider lane's
responsibility (#1845).

On Linux, `make terraform TERRAFORM_MODE=apply TERRAFORM_IMAGE=<local-image>`
checks that the image's embedded commit matches the checkout, then starts each
server from that image. Each container uses host networking and the caller's
UID and GID. It receives only its private config file (read-only) and fresh data
directory as mounts. Before forwarding traffic, the driver resolves the server's
host PID through Docker and verifies its socket. The release image writes no Go
coverage. The `terraform` job supplies `cover-terraform` from its source build.
The release smoke list checks the shipped container user and command.

The two-instance `@replication_provider` step also selects the acceptance harness's
`TestUnitReplicationProvider*` workspace contracts in its existing Linux provider job,
with race detection and shuffled execution. Its caller validates the driver's single
effective-workspace output, uses that fresh child's scenario and CLI configuration paths,
and keeps `provider.log` plus sanitized evidence in the requested parent. Missing,
duplicate, stale or escaping workspace output fails before provider continuation. This
native-harness ownership does not add a pipeline or change the three-OS package-unit lane.

The providers move automatically. Dependabot cannot move them, because `run.sh` pins their
release zips by SHA-256, so `deps-refresh.yml`'s `jfrog-providers` job runs
`deploy/ci/jfrog-providers.sh update` every day. It:
1. Finds each provider's latest GitHub release.
2. Downloads its `SHA256SUMS` and checks the detached signature against
   `deploy/ci/jfrog-terraform-providers.asc`, the key the Terraform registry publishes for
   the `jfrog` namespace. Its fingerprint, `7F2AD74397A7E25E2D0B082E2FA4D2A520237FA7`, is
   pinned in the script, so a rotated key fails the run for a person to review.
3. Moves the version in every reference's `versions.tf`, and the version and the four zip
   checksums in `run.sh`.
4. Writes each lock afresh with `terraform providers lock -fs-mirror` from a mirror of the
   four zips per provider, each checked against the signed sums. Unchanged providers remain
   in the mirror when another pin moves, and requested downgrades retain the current release.
5. Moves the versions the READMEs name and regenerates their terraform-docs sections.
6. Runs `run.sh validate` over every reference, so the pins, checksums and locks agree
   before anything is committed.

A patch or minor update goes up as one PR from the org App on `deps/jfrog-providers`, titled
`chore(deps): refresh the JFrog Terraform providers to <versions>`. `auto-merge.yml` merges
it once the gate passes, including the `terraform` apply job and `deploy-check`. A major goes
up on `deps/jfrog-providers-major`, which `auto-merge.yml` never merges, so a person reviews
it. The script never moves a pin backwards.

`make jfrog-providers` (`MODE=check|update|dry-run`, default `dry-run`) runs the same
script locally. `dry-run` updates a copy of the tree and prints the diff;
`ARTIFACTORY_TARGET`, `PLATFORM_TARGET` and `PROJECT_TARGET` name a version instead of the latest release.
`deploy/ci/jfrog-providers_test.sh`, which `make deploy-check` runs, checks the rewrites and
the signature check offline. Its signature cases use the real 12.11.14 `SHA256SUMS` and
signature committed in `deploy/ci/testdata/jfrog-providers`.

`make terraform TERRAFORM_MODE=apply` adds the full run, which the `terraform` CI job runs:
1. Build and start one `-cover` binary, writing its coverage to `cover/terraform`, with
   `ARTIFACTWEAVE_API_BUDGET_TIMEOUT=5s`, the maximum. Terraform deletes up to ten resources
   at once, and on SQLite the default 500ms admission deadline can refuse one of those
   requests with a 503 that the provider does not retry (#1147). The provider's usage
   reports (`POST /artifactory/api/system/usage`, one for every resource operation) are
   ordinary requests, so the other budgets keep their defaults (#1597). If a later step fails,
   `run.sh` prints the last 300 lines of the server log and retains its private work directory.
2. Mint an admin access token with the bootstrap admin's password
   (`POST /access/api/v1/tokens`), which the server takes because step 1 starts it with
   `ARTIFACTWEAVE_TOKEN_ALLOW_BASIC_AUTH=true`. The providers authenticate only with a Bearer
   token. Set `TERRAFORM_ACCESS_TOKEN` to supply one instead.
3. Apply each scenario with its own steps:
   - **repositories:** apply the repositories and the GPG key pair, with properties on the
     generic repository itself, deploy `fixture.txt`, set the Terraform provider
     repository's `primaryKeyPairRef` to the pair through the repositories API, then apply
     the file's properties, and check that the repositories data source lists the generic
     repository's package type as `Generic` and that the provider repository still names
     the pair;
   - **identity:** generate an RSA key pair for `artifactory_keypair`, apply, then check
     that the permission written through Access v2 reads back through the legacy v2
     permission target API;
   - **oidc:** apply the OIDC providers and their identity mappings;
   - **cdn-repositories:** apply repositories with CDN and direct-storage redirect flags,
     whose read-back is checked by the empty plan;
   - **remote-repositories:** seed a proxy through the strict YAML descriptor and apply
     fourteen provider-supported remote formats,
     require an empty refreshed plan, check common and format-specific API fields/defaults,
     rotate test credentials and update every repository, then repeat the API and empty-plan
     checks. Sensitive repository values are redacted and persistent bytes contain no
     plaintext fixture credentials. A remote `terraformbackend` request must fail validation.
     Upstream URLs use the fixture server; this proves management only, with native content
     evidence owned by #624 to #633. Provider `artifactory_proxy` CRUD is qualified in the
     `configuration` scenario (#1837); this fixture removes its proxy through PATCH after destroy;
   - **virtual-repositories:** make two GPG key pairs with `tools/gpgkey` and an RSA pair
     with `openssl`, apply all 33 provider virtual resources, each over a local and a remote
     member pointing at the fixture server and deploying to the local one, with every
     virtual field set away from its default, require an empty refreshed plan, and read
     each virtual through `GET /artifactory/api/repositories/{key}` to check its members'
     order and deployment repository; then apply revision 2, which reverses every member
     list and changes one field of each virtual, and repeat both checks (#1531);
   - **webhooks:** apply the 24 resources in `test/terraform/webhook-cases.json`,
     require an empty plan, and check every subscription's GET/list representation,
     domain/event type, criteria, handler fields and secret redaction. Rotate the
     handler secrets and update every resource, then repeat both checks. Separately
     prove project isolation, immutable ownership and rejected malformed URL/template
     updates. After destroy, require GET 404 and collection absence for every key
     (#1754). This qualifies administration only; no delivery is asserted;
   - **single-replication:** seed a descriptor-managed proxy, apply a local push and a
     remote pull configuration, require an empty refreshed plan, and check their JSON
     fields and redacted credentials. Apply revision 2 with credential rotation and
     changed control fields, require another empty plan, and verify stable target keys,
     sealed persistent credentials and no target/upstream requests. Destroy both
     configurations and repositories, observe GET404 for the configurations, then remove
     the fixture proxy. This proves configuration lifecycle; transfer and scheduling
     workers have separate P11 tickets (#1760);
   - **projects:** apply all nine planned project resource types, including the legacy and
     replacement project aliases, and require an empty refreshed plan. Read repository
     assignment directly, then perform native allowed/denied requests as project users.
     Apply a second revision changing group roles, an environment, standard sharing and
     hard/soft quota, and require another empty plan. The quota proof streams one file
     of 1 GiB minus 1 MiB and reuses its checksum for a second logical reference: hard
     quota refuses it, soft quota admits it. Destroy all 24 resources and verify public
     absence. Sanitized version/digest/effect evidence joins the coverage artifact;
     Terraform state stays private. Missing resources or runner steps fail the required
     native inventory (#1748);
   - **package-cleanup:** create a disabled Maven policy, run it dry and parse its CSV
     against the retained artifact bytes. Require an empty refreshed plan, update and
     separately enable the policy, then run actual cleanup. Check the deleted older
     version, retained latest version and rebuilt Maven metadata, and compare the
     summary with the CSV. Require another empty plan, destroy the policy and repository,
     and require both delete responses to be 200. The earlier dry-run and actual CSVs
     must remain readable after deletion. The required inventory refuses an omitted
     resource, provider pin, scenario or execution hook (#1759);
   - **trashcan:** apply `artifactory_trashcan_config` off with 3 days, then on with 0 days.
     After each, require an empty refreshed plan, check the values in the XML descriptor
     and what a delete does with `test/terraform/check-trashcan.py`: final when off, and
     when on kept in the trash can until `POST /api/system/storage/gc` purges it at 0 days.
     Remove the resource from state, import it and require an empty plan. Destroy it and
     require the documented reset to on with 14 days (#1829).
   - **federated-repositories:** create all 35 implemented federated provider resources
     over three owned, mutually paired instances. Apply a second description revision,
     refresh and require empty plans after each revision, and read every resource on all
     three members. Require every provider `configSync` to return 200. The unpaired-member
     control must plan but fail apply with the native 400, without repository state or a
     `configSync` call. Destroy with remote cleanup and verify absence on all members.
     `check-p13.py` requires every step and writes sanitized provenance and the three
     exclusions to `cover/terraform/p13-provider-evidence.json`. Each instance's runtime
     coverage is collected after it exits; collection and child errors fail the lane.
   - **distribution-keys:** apply two `artifactory_distribution_public_key` resources from
     fresh `tools/gpgkey` keys, one configured with tab-indented armour, and require an
     empty plan. `test/terraform/check-p15.py --check` reads
     `GET /artifactory/api/security/keys/trusted` and compares each alias's fingerprint
     with one computed from its input, and its key with the text the provider sent.
     Remove the plain key from state, import it by alias and require an empty plan.
     After the destroy, `--deleted` requires both aliases gone, and `--complete` requires
     every step and writes sanitized provenance to
     `cover/terraform/p15-provider-evidence.json` (#2080).
   - **workers:** apply three `platform_workers_service` resources: a `BEFORE_DOWNLOAD`
     gate with an artifact filter holding an explicit `false` and an empty set and two
     secrets, a disabled `SCHEDULED_EVENT` job on the provider's `UTC` default, and an
     `AFTER_BUILD_INFO_SAVE` hook without a filter. Require an empty plan, read every
     worker back through `GET /worker/api/v1/workers/{key}` and compare it field by field
     with Terraform state in `test/terraform/check-workers.py`, then prove both secrets
     sealed in the store with `tools/configurationproof`. Revision 2 changes the gate's
     description, source and filter, rotates one secret and removes the other, and sets
     the job's timezone; it is planned empty, read back and proved the same way. After
     the destroy, each key must answer 404 and the state be empty. No secret or token may
     appear in the logs, data or evidence. Sanitized evidence goes to
     `cover/terraform/workers-provider-evidence.json` (#2252).
   - **enterprise-authentication:** apply `platform_saml_settings`,
     `artifactory_oauth_settings` (one `github` provider), `platform_crowd_settings` and
     `platform_http_sso_settings`, all disabled, and read each back from its own endpoint
     in `test/terraform/check-enterprise-authentication.py`. A second apply changes one
     non-secret field of each and is read back the same way. Import all four into a
     separate state by `Default`, `oauth`, the Crowd `server_url` and the HTTP SSO
     `remote_user_request_variable`: the plan over it must be empty, or differ only in the
     Crowd password and the OAuth client secret, which the server never returns and the
     providers keep from state; the checker reads the plan's JSON and fails on any other
     difference. After the destroy, SAML must answer 404, OAuth read disabled with no
     provider, and Crowd and HTTP SSO, whose providers send nothing on delete, keep their
     values; the Crowd password and the OAuth client secret must appear in no response,
     driver log, server log or data file (#2636).
   - **scim:** apply `platform_scim_user` twice (`tf-scim-alice` and `tf-scim-bob`) and
     `platform_scim_group` (`tf-scim-developers`, holding both), and read each back through
     `/access/api/v1/scim/v2` and the Access API in `test/terraform/check-scim.py`, which also
     requires `internal_password_disabled` on both users. A second apply changes the first
     user's e-mail address (the provider replaces the user), deactivates the second and
     reduces the group to the first user, and is read back the same way. The plan must be
     empty. Import both users by `username` and the group by `id` into a separate state: that
     plan must be empty too. After the destroy, every SCIM and Access read of both users and
     the group must answer 404 and the state must be empty (#2696).
   - **lifecycle:** apply three revisions, each followed by an empty plan and by
     `tools/lifecycleproof`, which reads the stages, the project's lifecycle and the
     project's environments from the Access API. Revision 1 lists `DEV`, `TFQA` and
     `tflc-UAT`, with the stage `TFSPARE` in category `none`. Revision 2 changes `TFSPARE`
     to `promote`, in place (the same `created`, a later `modified`), and lists it instead
     of `TFQA`. The five resources are then imported into a separate state by `tflc`,
     `TFQA`, `TFSPARE`, `tflc-UAT:tflc` and `tflc`. `jfrog/project` 1.9.9 does not import
     its four `use_project_*_resource` switches and puts the project's build-info repository
     in `repos`, so `lifecycleproof import-plan` requires the plan on that state to change
     exactly those five attributes of the project, and nothing of the stages or the
     lifecycle. That plan is applied and the next one must be empty. Revision 3 leaves `DEV` alone, because
     the provider's delete of a lifecycle sends nothing and a stage in a lifecycle cannot be
     deleted. After the destroy, the three stages must answer 404 and the global lifecycle
     must still be `DEV` then `PROD`. The inventory at the top of `run.sh` fails when the
     scenario loses a resource type, its `TERRAFORM_SCENARIOS` entry or its `case` line
     (#2838).
4. Require `terraform plan -detailed-exitcode` to exit 0.
5. Destroy.

Terraform runs on a copy of each scenario in the work directory, so its state never lands
in the source tree. The empty plan is the check that matters: the providers read back
every attribute they wrote. The repositories fixture found two gaps in the repository API,
both fixed in #69. The server echoed the boolean flags JFrog documents as strings in that
string form, which the provider cannot decode. It also left out `environments` when a
repository has none, which the provider reads as null against its default of an empty
set. The identity scenario found that the provider creates key pairs with
`POST /artifactory/api/security/keypair/`, with a trailing slash, which #85 routes.

`artifactory_permission_target` is a stub in provider 12.11.14: every operation returns
"deprecated. Use platform_permission instead". The identity scenario uses
`platform_permission` and reads the result back with the `artifactory_permission_target`
data source, which still calls `/artifactory/api/v2/security/permissions/{name}`.

The repositories scenario also holds a local repository of each P8 type (#535): PyPI,
NuGet, Helm, Helm OCI, Terraform module, Terraform provider and Terraform backend, with the
NuGet, Helm and Helm OCI fields set away from the provider's defaults, and an
`artifactory_keypair` of `pair_type = "GPG"`. They round-tripped without a server change:
the provider's lower-case `terraformType` was already accepted (it never reads the field
back), and its booleans are JSON booleans. `artifactory_local_terraform_provider_repository`
has no `primary_keypair_ref` in provider 12.11.14, so `run.sh` associates the pair through
`POST /artifactory/api/repositories/{key}`, and the empty plan shows the provider leaves
`primaryKeyPairRef` alone. `run.sh` makes a fresh passphrase-less GPG pair for each run
with `tools/gpgkey`, which uses `github.com/ProtonMail/go-crypto`, rather than `gpg`: `gpg` is
not on every host, macOS ships without it, and its agent fails when the socket path under
its home directory is too long. The provider warns "Usage of GPG can't be validated" at every plan,
because it checks only RSA private keys; the server checks that the two halves match.

The P9 remote-provider fixture (#637) adds fourteen remote resources and a second
update/empty-plan cycle with credential rotation. A local Go 1.27.3 darwin/arm64
run of all five provider scenarios, including coverage build and destroy, completed
in **23.92 seconds**. This is local timing; the required Linux Terraform job remains
the CI measurement. Configuration round-trips do not prove native remote retrieval,
which has separate format-specific acceptance scenarios.

The P10 virtual-repositories fixture (#1531) adds 102 resources: a virtual of each of the
33 types provider 12.11.14 has a virtual resource for, its local and remote members, and
three key pairs. Every virtual field round-tripped without a server change, in the order
written, including the fields the v2 read keeps for fewer types than the v1 read the
provider uses: `forceMavenAuthentication` on Gradle, Ivy and SBT and the retrieval cache
period on Alpine and Ansible, which 7.161.26's `VirtualRepositoryConfigurationImpl` also
reads from every virtual's configuration. What it did find is the expensive budget above.
A local Go 1.27.3 darwin/arm64 run of all six provider scenarios, including the coverage
build and destroy, completed in 37 seconds. Configuration round-trips do not prove
resolution through a virtual, which the P10 family scenarios cover.

The P11 webhook fixture (#1754) covers twelve domains with both standard and custom
handlers using Artifactory provider 12.11.14. Terraform 1.16.4 and Go 1.27.4 on
darwin/arm64 completed a local 24-create / 24-update / 24-delete run with empty
plans after both revisions. Direct HTTP checks passed for all 24 resources after
each revision and after deletion, including secret redaction and sealed database
bytes. This local run used the existing locked provider mirror and instrumented
only `internal/notifications/...`; required CI retains whole-module coverage.

The native fixture found two webhook compatibility defects, fixed with it:
lifecycle resources omit the criteria object, so their create/update must accept
that omission; artifact, property and Docker resources require an empty `repoKeys`
array on refresh rather than an omitted field. The required inventory check fails
before provider installation if a case is missing, duplicated or removed from the
default scenario list. Provider init remains mandatory and cannot silently skip.
The pinned promotion resource transmits only selected environments; its exposed
pattern attributes are omitted by its request conversion, so the fixture uses
the supported selector. The fixture README links those primary source conversions.

## Deployment Terraform checks

`deploy/check.sh` (`make deploy-check`, and the `deploy-terraform` job) checks every
directory under `deploy/` and `test/terraform` that holds `*.tf` files. Roots are found,
not listed, so moving one needs no change to the script.

| Step | What |
|---|---|
| `prove-matrix` | `deploy/ci/prove-matrix_test.sh`, the table test of the rules that choose which scenarios a pull request proves. It needs no tools, so it runs before any is fetched |
| `contract` | `deploy/ci/lint-contract.sh`, then its `--self-test`: every root against decision 0030's rules for its kind; see [The reference-deployment contract](#the-reference-deployment-contract). It needs no tools either |
| `terraform fmt -check -recursive` | Formatting, including the `tests/*.tftest.hcl` files |
| `terraform validate` | Each root, with `init -backend=false` against its committed lock file; state and plugins stay in a temporary directory. Roots on the jfrog providers validate through `test/terraform/run.sh`, whose filesystem mirror pins their zips |
| tflint | Each root, with the rulesets pinned in `.tflint.hcl`. `azurerm_resources_missing_prevent_destroy` is off: every root is created and destroyed on purpose |
| `trivy config` | Each root, with the checks embedded in the pinned binary (`--skip-check-update`). An accepted finding is a `#trivy:ignore:<id>` comment beside the resource with its reason, so it moves with the root |
| `terraform test` | Each root with `tests/*.tftest.hcl`. The tests use `mock_provider` and `command = plan`: no credentials and no cloud calls |
| terraform-docs | Each README with `BEGIN_TF_DOCS` markers is regenerated in a copy, using `.terraform-docs.yml`, and must match the committed file. `make deploy-docs` rewrites them in place |

The script fetches terraform (unless the one on `PATH` is the pinned version), tflint,
trivy and terraform-docs into the gitignored `.tools/` directory and checks each archive
against the SHA-256 from its release, so a laptop and CI run the same versions. To move a
tool, change its version and its four checksums (linux and darwin, amd64 and arm64) in
`deploy/check.sh`. The rulesets' versions live in `.tflint.hcl`. Each archive has one
source, because none of these projects publishes it anywhere else: Terraform's zip is only
on `releases.hashicorp.com`, and tflint, Trivy, terraform-docs and the tflint rulesets only
on their GitHub releases. Third-party mirrors of `releases.hashicorp.com` are not used,
since no HashiCorp page names them. A source that is down fails the job
([#1341](https://github.com/weaveplatform/artifactweave/issues/1341)).

Each root's `.terraform.lock.hcl` holds `h1:` hashes for linux and darwin on amd64 and
arm64. The script shares a provider plugin cache across roots, and Terraform refuses a
cached provider whose `h1:` hash the lock file lacks, so a lock written on one platform
fails in CI. After changing a root's providers, run `terraform providers lock
-platform=linux_amd64 -platform=linux_arm64 -platform=darwin_amd64 -platform=darwin_arm64`
in it.

Dependabot's `terraform` ecosystem updates the infrastructure roots' providers and lock
files, minor and patch versions only: a provider major merged on mocked tests alone could
break a real apply. `deploy/artifactweave` is left out: `run.sh` pins its provider zips by
SHA-256, so `deps-refresh.yml` updates those pins, signed checksums and lock files through
the separate process under
[Terraform scenarios](#terraform-scenarios).

## The reference-deployment contract

`deploy/ci/lint-contract.sh` checks each Terraform root under `deploy/` against the rules
decision [0030](../research/decisions/0030-reference-deployments.md) sets for its kind, and
the root's path decides its kind:

| Root | Kind | Rules |
|---|---|---|
| `deploy/platform/terraform/{aws,gcp,azure,multicloud}/<name>` | scenario | S1 to S11 |
| `deploy/platform/terraform/modules/<cloud>/<capability>` | module | M1 to M6, and S6 |
| `deploy/artifactweave/terraform/<name>` | app layer | A1 to A4 |
| `deploy/ci/terraform/<cloud>` | bootstrap | B1 |
| all of `deploy/` | global | G1 and G2 |

A directory holding `*.tf` that fits none of these fails as `layout`. Each finding names its
rule with the decision's ID:

```text
FAIL [S5] deploy/platform/terraform/aws/single-bucket: harness.tf lacks output "expires_at"
```

The lab values that S6 and S8 forbid are every value in `deploy/ci/lab.mk` plus the lab's
fixed names: the conformance and deployer identities, the Azure resource groups, the AWS
permission boundary and role path, and `weaveplatform.run`. S6 also covers comments and
defaults, so an example region in a scenario or module cannot be the lab's `eu-west-2`.

The lint reads the sources with grep and awk and relies on `terraform fmt`'s layout, so it
needs no tools. `--self-test` builds a repository in a temporary directory, with a passing
root of each kind that follows the real README templates, then breaks one rule per case and
expects the lint to fail it.

Every finding fails `make deploy-check`, so a new root meets the contract from its first
commit; there is no list of exempt roots, since epic #189 ported the last of them. A new
scenario starts from a copy of one that passes, and its README from
`deploy/platform/SCENARIO-TEMPLATE.md`.

## AQL fixtures from the JFrog CLI

`internal/artifacts/core/aql/aqltest/testdata` holds the AQL the pinned `jf` sends, one
file per command shape. With `ARTIFACTWEAVE_JF_BIN` pointing at the pinned binary,
`make capture-aql`:
1. runs the acceptance scenario "the query shapes the fixtures capture", with the server
   logging every query it is sent at debug level (`ARTIFACTWEAVE_AQL_CAPTURE` names the
   directory the harness writes them to);
2. copies each query over its fixture.

Run it whenever the pinned `jf` changes, then check that the expected rows in
`internal/artifacts/core/aql/aqltest` still hold.

## Releases

release-please (`release-please.yml`) keeps a release pull request open on `main`, built from
the Conventional Commits since the last release. Merging it tags `vX.Y.Z` and creates the
GitHub release with the changelog. It pushes the tag with the org's release-please App
token: a tag pushed with the default `GITHUB_TOKEN` triggers no workflow, which would leave
the release tagged and unbuilt.

The tag triggers `release.yml`, which runs [GoReleaser](../../.goreleaser.yaml) in `append`
mode on the existing release (#507):

- `artifactweave` for linux, darwin and windows on amd64 and arm64, built as `make build`
  builds it: `CGO_ENABLED=0`, `GOWORK=off`, `-trimpath`, the `disable_grpc_modules` tag, and
  `internal/platform/buildinfo`'s version, commit and date stamped with `-X`;
- a `tar.gz` archive per platform (`zip` for Windows), a SHA-256 checksum file, and an SPDX
  SBOM per archive (syft);
- a keyless cosign signature over the checksum file, in a Sigstore bundle. The
  certificate names `release.yml` at the tag, so `cosign verify-blob
  --certificate-identity` checks which workflow built the release, and the checksums then
  check every archive and SBOM. The README shows the two commands.

The same run publishes the container image (#510). GoReleaser's `dockers_v2` builds one
multi-arch image for linux/amd64 and linux/arm64 from the binaries it has just built, with
[`Dockerfile.release`](../../Dockerfile.release), which only copies the binary into the
pinned distroless base, so the image holds exactly what the archives hold. It pushes the
image to `ghcr.io/weaveplatform/artifactweave` as `<version>`, plus `<major>.<minor>` and
`latest` for releases that are not pre-releases. buildx attaches an SBOM and a provenance
attestation, and cosign signs the image by digest with the same keyless workflow identity as
the checksum file. The job has `packages: write` for the push. The root `Dockerfile` still
builds from source for `make docker` and acceptance.

Dependabot's `docker` entry for `/` (`.github/dependabot.yml`) keeps both files' bases
current: the root `Dockerfile`'s golang build stage and distroless runtime, and
`Dockerfile.release`'s distroless base. One PR moves the distroless digest in both files, and
since it changes `Dockerfile.release`, the `check` job below builds the release images on the
new base. `auto-merge.yml` merges these PRs once the gate passes. The build stage's tag names
the full Go release, such as `golang:1.27.4-bookworm`, pinned by the digest of its multi-arch
index, because Dependabot proposes no tag more precise than the current one: from
`golang:1.27-bookworm` it could only move the digest. `TestUnitDockerfileGoNotBehindToolchain`
(`internal/platform/buildinfo`) fails when that release is older than the Go the unit tests
run on, which in CI is the release `setup-go` resolves from `go.mod`, so the image cannot
fall behind the standard library CI tests and scans (#1208). When it fails, merge
Dependabot's open PR for `/`, or move the stage by hand to the newer release's tag and the
index digest that `docker buildx imagetools inspect golang:<version>-bookworm` prints. A
`deps-refresh.yml` PR that raises the `go` directive to a new minor fails the same test until
the stage reaches that minor, which it must first: the golang image sets
`GOTOOLCHAIN=local`, so it could not build the module.

Release-please owns the version, the changelog and the release; GoReleaser only appends
artifacts, so a failed build leaves the release intact and can be re-run from the Actions
tab without re-tagging.

On a pull request that changes `release.yml`, `.goreleaser.yaml` or `Dockerfile.release`, the
`check` job builds a snapshot of every archive, the checksums and one image per platform
(`goreleaser release --snapshot --skip=sign,sbom`), without pushing, so a broken config fails
before a tag rather than after it. Locally:
`goreleaser check` and `goreleaser release --snapshot --clean --skip=sign,sbom`, which writes
to the gitignored `dist/`.

## Release smoke list

P18 requires the release smoke list to pass against the container image. A full-profile pull request builds a GoReleaser snapshot and runs SMK-01 through SMK-11. For [QUA-02](https://github.com/weaveplatform/artifactweave/issues/2379), the maintainer dispatches the same workflow against the published image and reads the result. The script checks every pass condition. Only a published image has a registry index and a release signature.

| ID | Item | Client | Passes when | Runs |
|---|---|---|---|---|
| SMK-01 | Image identity | Docker | The image declares the release user, working directory, port, entry point and command. The binary reports a release version, 40-digit commit and build date. A supplied expected version matches. | Full PR and QUA-02 |
| SMK-02 | First start as shipped | curl | Main and upstream start with fresh volumes and the shipped defaults. Both reach readiness within 60 seconds, answer ping with `OK`, report liveness and serve router health. | Full PR and QUA-02 |
| SMK-03 | Admin token | curl | The bootstrap password mints an admin-scoped token. Version returns 200 with the token and 401 anonymously. Later requests authenticate with tokens. | Full PR and QUA-02 |
| SMK-04 | Generic repository and build-info (M1) | jf | Ping, upload, search, byte-identical download, copy, move, set and search properties, publish and read build-info, and delete all succeed. A file remains for the restart check. | Full PR and QUA-02 |
| SMK-05 | Docker push and pull (M2) | Docker | An authenticated push of a one-file scratch image succeeds. After removing the local tag, pulling it produces the original image ID. | Full PR and QUA-02 |
| SMK-06 | npm through local, remote and virtual (M2, M3) | pinned npm | Two native publishes and fresh installs through each repository reproduce both packages' payload hashes. | Full PR and QUA-02 |
| SMK-07 | Maven through local, remote and virtual (M2, M3) | pinned Maven | Two native deploys and fresh dependency resolutions reproduce the published JAR hashes using only the pinned build tools. | Full PR and QUA-02 |
| SMK-08 | Go through local, remote and virtual (M2, M3) | jf, Go | Two native publishes and fresh authenticated HTTPS module downloads reproduce their payload hashes. A virtual repository with one remote member proves remote resolution. | Full PR and QUA-02 |
| SMK-09 | PyPI through local, remote and virtual (M3) | pinned Python and uv | Two native wheel publishes and fresh installs reproduce the payload hashes. | Full PR and QUA-02 |
| SMK-10 | Terraform apply of one scenario (M1) | pinned Terraform | The identity scenario applies against main, plans with exit code 0, and destroys with an empty state using the pinned provider mirror. | Full PR and QUA-02 |
| SMK-11 | Graceful stop and restart with data intact | Docker, curl, npm | Main exits 0 on SIGTERM and restarts within 60 seconds. Its original token, file bytes, Docker image and npm package survive. | Full PR and QUA-02 |
| SMK-12 | Signature and platforms (published image only) | cosign, Docker Buildx | Keyless verification checks the release workflow's tag identity and GitHub OIDC issuer. The image index includes linux/amd64 and linux/arm64. | Published image at QUA-02 only |

For each package format, package A is published on main and package B on the upstream. The three installs fetch A from local, B from remote, and both from virtual. Each starts with an empty client directory and package cache. The Go remote is read through its single-member virtual because direct Go remote reads return 501. Maven receives a private copy of the checksum-verified build tools for each run.

Run `test/smoke/run.sh --list` to print the item IDs and titles without installing clients. On Linux, `test/smoke/run.sh [--expect-version V] [--published V] <image>` runs the list. A published version also sets the expected version. Snapshots report SMK-12 as `N/A unsigned snapshot`. Set `SMOKE_WORK` to retain the result and logs in a chosen directory. Otherwise a temporary directory is removed on success and its path is reported on failure. Exit codes are 0 for success, 1 for an item failure and 2 for invalid arguments or missing clients.

The run needs Docker, Go, curl, OpenSSL, Python 3, jq, Perl and zip. Set `ARTIFACTWEAVE_JF_BIN`, `ARTIFACTWEAVE_TERRAFORM_BIN`, `ARTIFACTWEAVE_NODE_IMAGE`, `ARTIFACTWEAVE_MAVEN_IMAGE`, `ARTIFACTWEAVE_PYTHON_IMAGE` and `ARTIFACTWEAVE_MAVEN_TOOLS` to the pinned tools, images and verified tool cache used by acceptance. Published runs also require `ARTIFACTWEAVE_COSIGN_BIN`.

The same dispatch runs all 22 Terraform scenarios. Use a release tag that includes the workflow as `--ref` so the checkout matches the commit embedded in the image. Replace `<V>` with the numeric version (for example, `1.2.3`).

```sh
gh workflow run release-image.yml --ref 'v<V>' -f 'image=ghcr.io/weaveplatform/artifactweave:<V>' -f 'version=<V>'
```

The workflow uploads the P12, P13, P15 and Workers provider evidence as
`release-image-terraform-evidence` and records the image step's elapsed seconds
in the job summary. The 19 scenarios applied, planned empty and destroyed in
94 seconds on the [hosted image run](https://github.com/weaveplatform/artifactweave/actions/runs/48544283713/job/149145948604).
The 55-minute job budget allows 10 minutes for Terraform.
The same 19 scenarios took 4 minutes 45 seconds against the source build in
[the main gate](https://github.com/weaveplatform/artifactweave/actions/runs/48281292907).

The `release-image-smoke` artifact retains the item results and both service logs for seven days. M4 federation, Access Federation, release-bundle distribution, cold storage and Workers are exercised by `acceptance-peers` and by the release-image Terraform scenarios tracked in [REL-02](https://github.com/weaveplatform/artifactweave/issues/2360). The acceptance features cover projects, events, cleanup and replication.

## Local equivalents

| Command | What |
|---|---|
| `make gate` | Local vet, formatting/lint, Go unit and package acceptance tests, coverage, vulnerability scan and cross-compilation. Generation/parity, native acceptance, OCI conformance and Terraform checks are separate targets; this is not the complete CI gate |
| `make test` | Run anchored `TestUnit` tests and the reviewed fuzz seed corpora; CI supplies the affected package list and exact name expression |
| `make accept-go` | Run anchored `TestAcc` package tests on Linux and write `cover/accept-go`; CI supplies the affected package list and exact name expression |
| `make accept` | The acceptance job (needs Docker). `ARTIFACTWEAVE_JF_BIN`, `ARTIFACTWEAVE_CRANE_BIN`, `ARTIFACTWEAVE_ORAS_BIN`, `ARTIFACTWEAVE_COSIGN_BIN`, `ARTIFACTWEAVE_HELM_BIN` and `ARTIFACTWEAVE_TERRAFORM_BIN` name the pinned `jf` (`.github/actions/jfrog-cli`) and `crane`, `oras`, `cosign`, `helm` and `terraform` (`.github/actions/registry-clients`); their scenarios skip without them, and the `docker` scenarios run on Linux only, where the daemon shares the binary's 127.0.0.1. `ARTIFACTWEAVE_NODE_IMAGE`, `ARTIFACTWEAVE_NPM12_IMAGE`, `ARTIFACTWEAVE_MAVEN_IMAGE`, `ARTIFACTWEAVE_MAVEN39_IMAGE`, `ARTIFACTWEAVE_PYTHON_IMAGE`, `ARTIFACTWEAVE_DOTNET_IMAGE` and `ARTIFACTWEAVE_DOTNET10_IMAGE` name the npm 11, npm 12, Maven 3.10, Maven 3.9, Python, newest .NET and .NET 10 images built from `test/acceptance/clients`, and their scenarios skip without them or off Linux. `jf npm`, `jf mvn` and `jf gradle` run the `npm`, `mvn` and `gradle` on `PATH` and skip without them. `ARTIFACTWEAVE_ACCEPT_TAGS` takes a godog tag expression, such as `~@gradle`. `ARTIFACTWEAVE_MAVEN_TOOLS` names the verified build-tool object cache; run `clients/maven-tools.py prepare` before Maven scenarios. The `@go` scenarios need only `go` on `PATH` |
| `GOWORK=off ARTIFACTWEAVE_ACCEPT_TAGS=@idp_fixtures go test -count=1 -v -run '^TestAccFeatures$' ./test/acceptance/` | The identity-provider fixtures' smoke scenarios (`identity-fixtures.feature`). The navikt scenario needs Docker; on macOS also set `ARTIFACTWEAVE_ACCEPT_LOCAL=1`. See [Identity-provider fixtures](#identity-provider-fixtures) |
| `GOWORK=off ARTIFACTWEAVE_ACCEPT_TAGS=@scim go test -count=1 -v -run '^TestAccFeatures$' ./test/acceptance/` | The SCIM scenarios (`scim.feature`): discovery, the provisioning token's own requests and the scripted Okta and Entra clients' sequences against the running binary with native login off. The clients replay the requests each provider documents; neither service is involved |
| `make oci-conformance` | The OCI conformance job (needs network the first time, to fetch and build the suite into `.tools/`); reports in `oci-report/` |
| `make generate` | Regenerate servers and clients; CI fails on drift |
| `make terraform TERRAFORM_MODE=apply` | The terraform job (needs `terraform`; without the mode it only validates) |
| `make deploy-check` | The deploy-terraform job (fetches pinned tools into `.tools/`; set `GITHUB_TOKEN` if tflint hits GitHub's rate limit) |
| `test/smoke/run.sh <image>` | The release image job on Linux with Docker and the pinned clients |
| `make deploy-docs` | Rewrite the terraform-docs sections of the READMEs |
| `make platform-<target> SCENARIO=<cloud>/<scenario>` | A target of a `deploy/platform` scenario on a real cloud, for example `platform-plan SCENARIO=gcp/single-bucket`; `gcp-<target>`, `azure-<target>` and `aws-<target>` are short forms for the three `single-bucket` scenarios. CI never runs these |
| `make platform-verify SCENARIO=<cloud>/<scenario>` | `test/platform` against a scenario you applied, through the same `deploy/ci/platform-tests.sh` step CI runs; `platform-up`, `platform-smoke` and `platform-down` run artifactweave natively against it (`deploy/ci/local.sh`) |
| `make ci-<target> CLOUD=<cloud>` | A target of a cloud's bootstrap in `deploy/ci/terraform`, for example `ci-plan CLOUD=azure` or `ci-github-vars CLOUD=aws`. CI never runs these |
| `make capture-aql` | Refresh the AQL fixtures from the pinned `jf` (needs `ARTIFACTWEAVE_JF_BIN`) |

The `@pub` acceptance scenarios use `ARTIFACTWEAVE_DART_IMAGE`, built from
`test/acceptance/clients/dart.Dockerfile`. They run a digest-pinned Dart SDK
against the test server's TLS front. On macOS with Docker Desktop, set
`ARTIFACTWEAVE_ACCEPT_LOCAL=1` and `ARTIFACTWEAVE_DART_DESKTOP=1` to run them
locally; the Linux CI runner needs neither override.

## Generic remote native evidence

`proxy_redirects.feature` uses the existing required core native partition with
`@jf @generic_remote @proxy_redirects`. Pinned JFrog CLI direct downloads prove a
permitted challenged proxy-credential redirect, same-origin bytes, refused and removed
hosts, secret rotation and malformed configuration. Independent sanitized proxy/origin
records distinguish target Authorization from CONNECT/forward Proxy-Authorization and
assert no false cached result. The generic client recipe retains this scenario's
evidence fingerprint. HTTP/HTTPS host/port, DNS-rebinding, cookie and mTLS boundaries
run in upstream's ordinary acceptance suite; the generic server suite runs the actual
application publication race on SQLite and PostgreSQL. Shared transport changes still
select the full gate and unchanged 95% total/90% package coverage floors.

`@remote_listing` runs real curl against controlled HTML indexes. It proves the
default-off flag, uncached child discovery without binary fetch, escaped local links,
repository pattern filtering, cache-only Storage API/aliases and warm offline browsing.
`TestListing*`, `TestSmartListing*` and `TestRemoteBrowsing*` add pagination/cycle/budget,
malformed-document, authenticated Smart discovery and final permission/source fences.
These are implementation proofs; RC-8/#216 retains vendor comparison. #213/#672
also cover upstream version searches and permission-safe differing-layout discovery.

`@generic_remote` runs real curl and the [pinned JFrog CLI](ci-native-client-inventory.md) against the actual
application and controlled upstream. It proves cold `jf rt direct-download` and curl
GETs, warm reuse during an upstream outage, cache-alias `jf rt dl`/AQL search, a reader
with Read and Deploy/Cache filling the cache (#1587), exact downloaded bytes, upstream
request counts and repository deletion. `@ntlm_proxy` shares the required core
native lane and requires the pinned JFrog CLI even locally: two cold files pass
through one independently verified NTLMv2 proxy handshake. Proxy/origin request
records assert domain/workstation, connection reuse and credential separation.
Client configuration and output directories are isolated per scenario.
`@replication_ntlm_proxy` (#1848) runs in the same core lane without a native client:
two owned application processes on SQLite and PostgreSQL push through the same
verifier, selected by platform default and by explicit reference. The peer's own
storage proves bytes, properties, updates and deletes; the verifier proves every
tunnel's NTLMv2 identity and that target credentials stayed inside it.
The local macOS run passed 1 scenario/44 steps in 2.12 seconds (7.10 seconds reported
by Go including startup); this is not a Linux full-suite timing estimate. No timeout
or matrix change is needed. Runtime race tests additionally cover HEAD/ranges/304,
transient reads, checksum syntax, signed delivery, restart identity and revocation
before publication. Implemented native-format adapters retain combined-tree P9
qualification obligations.

## Maven remote native evidence

`@p9_maven_remote` in `maven_remote.feature` runs the current **Maven 3.10** container
against the real application and a controlled upstream. An empty client repository
resolves a release, parent/transitive dependency and both unique/non-unique snapshots.
After upstream shutdown, a second empty client repository resolves the same dependency
set from the server cache. The private pinned tool tail contains plugins, not this fixture's
artifact namespace. The feature also verifies authoritative snapshot XML through the
cache alias.

The isolated Linux runner passed **1 scenario / 21 steps** in **17.37 seconds**
(**24.995 seconds** including Go startup and Docker checks). This is a focused fixture
measurement, not a full-suite estimate or a live Artifactory parity claim. It joins the
normal `@maven` gate; no client downgrade, timeout expansion or exclusion is added.
UX-01 adds required pinned Ivy, direct Gradle and sbt
[connection recipe checks](../client-recipes/index.md), including fresh-cache
resolution through local, remote, virtual and one-node federated repositories.
The Gradle/sbt scenarios also publish natively to writable classes. Full runs
place these 13 scenarios in the required `acceptance-jvm` partition so they do
not consume the core suite's 45-minute test budget. These smoke
recipes do not complete P28's broader client/workflow qualification; the JFrog
Gradle wrapper keeps its informational lane. See the
[operations guide](../operations/maven-remote-repositories.md) for the implemented
policies and remaining per-workflow proof owners.

## NuGet v3 remote native evidence

`@nuget_remote` runs the pinned .NET 10 LTS and newest .NET SDKs against a private controlled
v3 upstream. The fixture creates an author certificate and real signed packages with
a dependency; only that certificate is added to the container's code-signing trust
bundle, and `NuGet.Config` requires its trusted author signature. Restore begins with
an empty package cache and no client HTTP cache. Exact signed-archive comparisons and
`dotnet nuget verify --all` prove preservation and native verification. A second restore
uses a different empty package directory after the upstream stops and repeats the
verification. A tampered archive retains its real signature and valid ZIP CRCs;
`dotnet nuget verify` rejects the changed content with NU3008. Sign, verify and
restore run on the SDK's default NativeAOT host under Docker's init, as every NuGet
fixture does; without the init the host hangs on exit (#1241, described under the
NuGet exit checks above). Lock hashes compare unsigned content
because NuGet excludes signatures from that identity. Existing local v2/v3, push, search, symbol and JFrog scenarios remain
under `@nuget`. The controlled upstream proves artifactweave behavior; N9-1..N9-4 retain
live Artifactory comparisons in P19/#216.

### Remote Terraform modules (#631)

`@terraform_remote` uses the [repository-pinned Terraform executable](ci-native-client-inventory.md) and the same
isolated HOME/discovery arrangement as local Terraform acceptance. A controlled upstream
serves authoritative versions, a ZIP and a redirected tar archive with a wildcard nested
directory and relative sibling module. Native init/apply runs cold, then repeats after
removing only the scenario's module cache and stopping the upstream with server offline
mode enabled. Unit/race tests cover malformed metadata/archive retry, bounded complete
archive integrity, source grammar, authorization and signed-credential revocation. The
fixture does not claim observed Artifactory parity; #216 and P28/#668 retain their work.

### Remote Terraform providers (#632)

`@terraform_provider_remote` uses the pinned Terraform and null-provider archive with a
controlled upstream publisher's throwaway GPG key. It first rejects a bad detached
signature, then installs/applies through registry and mirror routes and checks the lock
file's `h1` verification data. Registry output confirms native GPG verification; mirror
clients use hash verification and do not have a signer field in their protocol. Fresh
provider installation caches are used after the upstream stops with repository offline
mode enabled. These content scenarios remain distinct from JFrog provider CRUD acceptance.

## Upstream search native evidence

`@remote_search` runs native curl against the real application and a controlled
deterministic upstream. The Maven scenario starts with an empty artifact cache,
compares `remote=0` and `remote=1`, discovers the upstream-only latest version with
browsing disabled, then repeats the search after upstream shutdown. The Ivy
scenario proves the browsing flag boundary and specific GAVC proxy URLs. Both
scenarios assert that discovery makes no package binary request. Maven also checks
that no artifact cache row appears and explicit cache aliases remain cache-only.

The host runner with `ARTIFACTWEAVE_ACCEPT_LOCAL=1` passed **5 scenarios / 116
steps**, with zero skips, in **11.817 seconds** including Go startup and Docker
checks. The expanded feature qualifies a realistic mixed Maven JAR/POM directory
projected into Gradle canonical paths, descriptor byte preservation/alias denial,
custom/Ivy type/classifier mappings, and alternative permitted virtual routes.
Mapped searches repeat during upstream outage and assert no package fetch during
discovery. Non-Maven specific GAVC also runs with the browsing flag disabled;
version search retains the documented flag requirement. This fixture measurement
does not estimate the complete acceptance job or establish vendor parity.
Unit/race tests use the real retrieval policy for malformed metadata admission,
fault classification, hard-fail and offline behavior, bounded traversal, private
upstream authentication, current disclosure permissions, and virtual membership/
blackout/pattern/class/deletion mutations during durable and no-store reads. The [operations
guide](../operations/upstream-search.md) names the remaining #216/P19 comparisons.

## NuGet v2 and upstream symbol evidence

`@nuget_v2_remote` and `@nuget_remote_symbols` are separate P9 exit workflows under the
normal `@nuget` gate. The pinned .NET matrix (10.0 LTS and newest) runs four scenarios: v2 search and
cold restore through a private upstream with custom feed/download contexts, relative
continuation links after redirects, exact package bytes, and a new empty-cache restore
after upstream shutdown; then SDK-generated Portable PDB GET/HEAD/range/offline reads
through the configured private SSQP endpoint. The new matrix passed 4 scenarios / 98
steps with no skips. The complete `@nuget` matrix with JFrog CLI passed 22 scenarios /
670 steps with zero skips, retaining local and signed-v3 qualification. Symbol HTTP requests use curl against real SDK-produced PDB bytes;
this does not claim Visual Studio debugger or Chocolatey qualification, owned by P28/P41.
N9-5..N9-7 remain live Artifactory comparisons under P19/#216. Unit tests additionally
cover empty contexts/204 feeds, XML faults, source/credential/permission revocation,
archive/checksum admission, no-store and durable remote snapshot cleanup.


## NuGet remote/cache reindex API evidence

`TestAccNuGetRemoteReindexAPI` (#700) is a production-router/SQLite API scenario in the normal
Go test gate. Both remote and cache-alias POSTs produce HTTP 200 and one pending worker.
Explicit worker execution repairs one cached package's index/properties and property-search
result while retaining two upstream v2/v3 versions. It checks the completed queue state,
exact original archive/SHA-512, unchanged raw upstream cache entries and zero upstream
requests during scheduling, reindex and subsequent offline reads. This is API evidence,
not another native .NET restore claim or a live Artifactory comparison.

`TestUnitRemoteReindexStores` runs on in-memory, SQLite and PostgreSQL stores. An abandoned
worker lease is taken over, an injected publication fault rolls back all derived changes,
and a replacement worker retries from durable state before an empty-cache rebuild. Other
regressions cover malformed archives and non-nuspec ZIP CRC corruption, stored hash/size
mismatches, source edits/delete-recreate, concurrent admission/overwrite/deletion, retained
user annotations, and current Manage/credential revocation before execution and publication.
PostgreSQL runs on Linux CI; a local Docker-unavailable skip is not PostgreSQL evidence.

The Conda `@conda` partition includes the opt-in `@conda_shards` scenarios. They use the same [digest-pinned micromamba client](ci-client-images.md), explicitly enable `MAMBA_USE_SHARDED_REPODATA`, and assert successful shard-index and content-shard GETs with no classic repodata requests. `XDG_CACHE_HOME` is isolated under the removable client root so the virtual/offline proof cannot pass using a prior client shard cache. Conda's application-level source/cache/revision tests are in `test/server/artifacts/conda/conda_remote_test.go`, which the selector inventory gives to Conda with the rest of that package.

The P13 native peer scenarios share `test/clienttest` with the existing
acceptance clients: pinned npm/Maven containers, private product caches, verified
Maven tool tails, and pinned JF. The Linux peer lane prepares these prerequisites
and fails if they are absent. Other operating systems explicitly skip these
Linux-host-networking scenarios; that local skip is not native-client proof.
See the [P13 qualification record](../implementation/plan.md#p13-qualification-record)
for the complete requirement map and pending merged-main acceptance.
