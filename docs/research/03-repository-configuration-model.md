# Repository configuration model

Checked against: **Artifactory 7.161.32** (self-managed; SaaS 7.174.0) on 2026-10-17, by [#341](https://github.com/weaveplatform/artifactweave/issues/341), and audited against KB, Jira and client sources on 2026-10-18 ([#378](https://github.com/weaveplatform/artifactweave/issues/378)); [the 7.x check](#artifactory-7x-check) records both.

Research baseline: 2026-10-12. This document describes the repository configuration JSON
that `PUT`, `POST` and `GET /artifactory/api/repositories/{key}` exchange, and its YAML
descriptor twin. It is the contract behind `pkg/repo` and behind every
`artifactory_*_repository` Terraform resource, so it lists the enumerations, every field
with its default, the typing traps, and the keys that exist only in the Terraform provider
structs. The endpoint behaviour is in [02-artifactory-core-api-inventory.md](02-artifactory-core-api-inventory.md).

Configuration support is broader than implemented package behaviour. P8 completes
the target local formats and the local Terraform backend; accepting a `remote`,
`virtual` or `federated` definition does not by itself provide protocol proxying,
merged metadata or peer synchronisation. Those are P9, P10 and P13 respectively
([build status](../implementation/plan.md#build-status)). The other accepted package
types acquire native handlers in P29–P33, with release bundles in P15; current
configuration round-tripping is not a claim of package support. P28 owns remaining
protocol and setting gaps in the first eight ecosystems, together with each setting's
configuration surface (#1904). See the [capability roadmap](../implementation/capability-roadmap.md).

Sources: <https://docs.jfrog.com/integrations/docs/configuration-json-files.md>, the
schema embedded in <https://docs.jfrog.com/artifactory/reference/createrepository.md>,
<https://docs.jfrog.com/installation/docs/repositories-configurations-in-artifactory-yaml.md>,
<https://docs.jfrog.com/artifactory/docs/repository-layouts.md>, and the provider structs
under <https://github.com/jfrog/terraform-provider-artifactory/tree/master/pkg/artifactory/resource/repository>.

Claims whose source matters carry a label:

| Label | Means |
|---|---|
| **[D]** | documented at the cited JFrog page |
| **[S]** | seen in source code at the cited commit or tag |
| **[J]** | JFrog's public Jira, under the [rules for Jira claims](README.md#target-version-and-sources) |
| **[I]** | inferred; no source states it |

## Repository classes

`rclass` is one of `local`, `remote`, `virtual` or `federated`. Listing endpoints return
the same value upper-case under `type`, with the extra value `DISTRIBUTION` for release
bundle repositories. A federated repository is a local repository with members; this
project accepts the class, persists and echoes it, and treats it as local when the only
member is the instance itself.

## Package types

The full `packageType` enumeration JFrog's JSON page gives for a local repository is
`alpine`, `cargo`, `composer`, `bower`, `chef`, `cocoapods`, `conan`, `conda`, `cran`,
`debian`, `docker`, `helm`, `helmoci`, `huggingfaceml`, `gems`, `gitlfs`, `go`, `gradle`,
`ivy`, `maven`, `npm`, `nuget`, `oci`, `opkg`, `pub`, `puppet`, `pypi`, `rpm`, `sbt`,
`swift`, `terraform`, `terraformbackend`, `vagrant`, `ansible`, `bazelmodules` and
`generic`, with `generic` as the default. `bazelmodules` appears in the JSON documentation but not in
the OpenAPI enumeration.

The allowed set differs by class, and JFrog's sources disagree. The table compares each
class with the local list above:
- the JSON column is [configuration-json-files](https://docs.jfrog.com/integrations/docs/configuration-json-files.md) [D];
- the provider columns are the classes each package type lists in terraform-provider-artifactory
  12.11.14's [`default_repo_layout_map.go`](https://github.com/jfrog/terraform-provider-artifactory/blob/v12.11.14/pkg/artifactory/resource/repository/default_repo_layout_map.go) [S].

| Class | JSON page leaves out | Provider leaves out | Provider adds |
|---|---|---|---|
| local | | `bazelmodules` | `hex`, `nix`, `machinelearning`, `releasebundles` |
| remote | `terraformbackend`, `vagrant`, `bazelmodules` | `terraformbackend`, `vagrant` | `vcs`, `p2`, `hex`, `nix`, `aieditorextensions`, `jetbrainsplugins` |
| virtual | `cargo`, `cocoapods`, `opkg`, `vagrant`, `terraformbackend` | `cargo`, `vagrant`, `terraformbackend`, `huggingfaceml`, `bazelmodules` | `p2`, `hex`, `nix` |
| federated | `terraformbackend`, `pub`, `swift`, `terraform` | `terraformbackend`, `bazelmodules` | `machinelearning`, `releasebundles` |

Where the sources conflict:
- **Remote `bazelmodules`:** the JSON page leaves it out. The provider has a remote Bazel
  resource (`resource_artifactory_remote_bazel_repository.go`), and Bazel Modules remote
  repositories are in the SaaS release notes.
- **Local and virtual `bazelmodules`:** the JSON page lists them and the provider does not.
  [SaaS 7.173.4](https://docs.jfrog.com/releases/docs/artifactory-saas-releases#artifactory-71734-saas)
  added "local and virtual repositories for Bazel Modules", after the provider's 12.11.14,
  and the [Bazel Modules page](https://docs.jfrog.com/artifactory/docs/bazel-modules-repositories.md)
  (updated 2026-10-12) describes all three classes.
- **Virtual `cocoapods` and `opkg`:** the JSON page leaves them out and the provider offers
  them. The [YAML page](https://docs.jfrog.com/installation/docs/repositories-configurations-in-artifactory-yaml.md)
  lists `cocoapods` and `p2` for virtual repositories.
- **Virtual `huggingfaceml`:** the JSON page lists it and the provider does not. Virtual
  Hugging Face repositories arrived in
  [7.125.4](https://docs.jfrog.com/releases/docs/artifactory-self-managed-releases#artifactory-71254-self-managed).
- **Federated `pub`, `swift` and `terraform`:** the JSON page leaves them out and the provider
  offers them.
- **Federated `bazelmodules`:** the JSON page lists it, and nothing else does. **[I]**

Five types are newer than the JSON page's lists:
- Machine Learning, local repositories, from [7.104.5](https://docs.jfrog.com/releases/docs/artifactory-self-managed-releases#artifactory-71045-self-managed);
  the provider's map adds federated ones;
- Hex, with virtual repositories in the same release, from [7.111.4](https://docs.jfrog.com/releases/docs/artifactory-self-managed-releases#artifactory-71114-self-managed);
  the [Hex page](https://docs.jfrog.com/artifactory/docs/hex-repositories.md) describes local,
  remote and virtual repositories, and federated ones follow the federation rule below;
- Nix, local, remote, virtual and federated, from [7.146.7](https://docs.jfrog.com/releases/docs/artifactory-self-managed-releases#artifactory-71467-self-managed),
  and the [Nix page](https://docs.jfrog.com/artifactory/docs/nix-repositories.md) says
  "Artifactory supports federated Nix repositories". The provider has no federated Nix;
- AI Editor Extensions and JetBrains Plugins, "two new remote repository types" in the SaaS
  release notes, and remote only in the provider.

`pkg/repo.AllowedPackageTypes` accepts a type on a class when any of these sources offers it
there ([#396](https://github.com/weaveplatform/artifactweave/issues/396)). The sources lag
each other: the provider's map predates the local and virtual Bazel Modules repositories, and
the JSON page predates Hex and Nix. Refusing a type 7.x accepts fails a client's create, while
accepting one it refuses stores a configuration that no package handler serves. For the
original 44 types, the refused sets are:

| Class | Refused |
|---|---|
| local | `vcs`, `p2`, `aieditorextensions`, `jetbrainsplugins` |
| remote | `terraformbackend`, `vagrant`, `machinelearning`, `releasebundles` |
| virtual | `cargo`, `vagrant`, `terraformbackend`, `machinelearning`, `vcs`, `aieditorextensions`, `jetbrainsplugins`, `releasebundles` |
| federated | `terraformbackend` |

Each class accepts every original type it does not refuse, of the local list above and of
`vcs`, `p2`, `hex`, `nix`, `machinelearning`, `aieditorextensions`, `jetbrainsplugins` and
`releasebundles`.

The federated row follows Artifactory's own rule rather than the union of the sources above
([#2577](https://github.com/weaveplatform/artifactweave/issues/2577)): its
`unsupported.federation.packages.types` defaults to `terraformbackend` alone **[S]**
([research 40 section 4](40-federated-repositories-7x.md#4-package-types)), and the
[federated package-type page](https://docs.jfrog.com/artifactory/docs/federated-repository-supported-package-types.md)
(updated 2026-11-11) excludes only Terraform Backend **[D]**. It outranks a type's own page
that names local repositories only (Skills, Agent Plugins) or describes a remote-only type
(VCS, P2, AI Editor Extensions, JetBrains Plugins, NIM). Of those, only Hex has a native
protocol that serves a federated repository; the others are accepted and stored, as on 7.x,
and served by no package handler.

`buildinfo` is accepted on the federated class alone ([#2583](https://github.com/weaveplatform/artifactweave/issues/2583)):
- **federated:** accepted. The federated package-type page names `buildinfo` among the
  supported types **[D]**, and 7.x converts `artifactory-build-info` to a federated
  repository ([J] [RTFACT-29474](https://jfrog.atlassian.net/rest/api/2/issue/RTFACT-29474),
  [RTFACT-30405](https://jfrog.atlassian.net/rest/api/2/issue/RTFACT-30405)). jfrog-cli-core's
  transfer drops `*-build-info` keys from both its local and its federated repository lists
  and takes the build-info repositories from the storage summary's `BuildInfo` rows **[S]**
  (`transferfiles/transfer.go`, `getAllLocalRepos`, `f12a0f43`). A client's federated
  build-info repository is stored and echoed, and `POST /api/federation/migrate/{repoKey}`
  converts `artifactory-build-info` or `<project>-build-info`, which the build API keeps
  publishing to; that the other members serve the runs is P28's;
- **remote and virtual:** refused. 6.20 refuses "a Remote/virtual buildinfo repository"
  (`RepositoriesConfigurationChangesInterceptor.assertNoBuildInfoInRemoteVirtual`) **[S]**,
  and no 7.x source offers either;
- **local:** refused. 6.20 refuses a second local build-info repository
  (`assertNoMoreThanOneBuildInfo`) **[S]**, and 7.x creates the local ones itself:
  `artifactory-build-info` and, with each project, `<project>-build-info`. No 7.x source says
  a client may create one, so the refusal stands **[I]**
  ([#216](https://github.com/weaveplatform/artifactweave/issues/216)).

The list (`GET /api/repositories`) gives a build-info repository its class's `type`
(`LOCAL`, or `FEDERATED` once federated) and `packageType` `BuildInfo`, the spelling the
storage summary and jfrog-cli-core's `transfer_test.go` use.

P9b adds five types, bringing configuration admission to **49** types. The
[versioned P9b contract](33-package-formats.md) gives the guide evidence and the
target-version uncertainties. `luarocks` (L/R/V/F), `nimmodel` (R), `skills` (L),
`agentplugins` (L) and `agentpackages` (L/F) are accepted, and every other
combination of these five is rejected, except that #2577 adds F for `nimmodel`,
`skills` and `agentplugins` under the federation rule above. The `luarocks`, `nimmodel` and `skills`
repository JSON keys are **[I]**, derived from documented native prefixes while
JFrog's published management enum lags them. The list display names `LuaRocks`,
`NimModel`, `Skills`, `AgentPlugins` and `AgentPackages` are also **[I]** pending
[#216](https://github.com/weaveplatform/artifactweave/issues/216)'s 7.161.32
capture. This phase's registration provides management and descriptor round trips;
native routes, package indexes and client proof belong to #684–#692.

`releasebundles` is the type of the repositories that store release bundles. The provider's
map offers it for local and federated repositories only, and its
`artifactory_federated_releasebundles_repository` creates one through the repositories API,
requiring a key that ends in `release-bundles-v2`, the repository release bundles v2 keep
their versions in ([S] provider 12.11.14 [`repository.go`](https://github.com/jfrog/terraform-provider-artifactory/blob/v12.11.14/pkg/artifactory/resource/repository/repository.go),
`VerifyReleasebundlesKey`; its `TestAccFederatedReleasebundlesRepository` in
[`resource_artifactory_federated_repository_test.go`](https://github.com/jfrog/terraform-provider-artifactory/blob/v12.11.14/pkg/artifactory/resource/repository/federated/resource_artifactory_federated_repository_test.go)
creates `<project>-release-bundles-v2` in a project). 6.20 keeps release bundles v1 in a repository of the same type,
`release-bundles` (`ReleaseBundlesRepoDescriptor`). artifactweave accepts it on local and
federated repositories and stores and echoes it with no package handler, as the other types
without one, until release bundles v1 give it its storing behaviour
([decision 0003](decisions/0003-repository-model.md), [decision 0023](decisions/0023-release-bundles-and-distribution.md),
[#492](https://github.com/weaveplatform/artifactweave/issues/492)). It does not require the
provider's key suffix, which no JFrog page states **[I]**.

Release bundles v2 keep their versions in storing repositories of this type
([decision 0046](decisions/0046-release-bundles-v2-and-lifecycle.md),
[research 47](47-release-lifecycle.md), "Snapshot and storing repository"):
`release-bundles-v2`, and `<project>-release-bundles-v2` for a project. A repository is a v2
storing repository when its package type is `releasebundles` and its key is
`release-bundles-v2` or ends in `-release-bundles-v2`, compared without case; a repository of
another package type under such a key is an ordinary repository, and every other
`releasebundles` repository, `release-bundles` first, behaves as release bundles v1 left it.
The key does not name the project, since a project key may hold a hyphen: the repository's
`projectKey` does.

- **Creation.** The server creates the storing repository the first time a Lifecycle
  operation needs it, not at start: local, `releasebundles`, layout `simple-default`,
  `xrayIndex` false, and for a project its `projectKey` and the environment `DEV`
  (Captured for a project's; the global one takes the same settings **[I]**). A repository
  of that key which a client or Terraform created is used as it is when it is local or
  federated, `releasebundles` and of the project asked for; any other holder is a conflict
  **[I]**. Neither key is reserved, so a client may create one, as the provider does.
- **Client writes.** A v2 storing repository refuses a deploy, a delete, a property change
  and a copy or move with the 400s captured against `release-bundles-v2`, which differ from
  v1's answers in `release-bundles`; research 47 lists them and the register there names the
  requests answered by extension **[I]**. Only a release bundle's own writes and a federated
  member's changes land.
- **Reads and removal.** Reads are any local repository's. Neither key is protected:
  deleting the repository answers 200 and removes its content.
- **Edge.** On an edge a client's write gets these answers, not the edge's read-only 403.

This project implements `docker`, `oci`, `helm`, `helmoci`, `npm`, `maven`, `gradle`,
`ivy`, `sbt`, `go`, `pypi`, `nuget`, `terraform`, `terraformbackend` (the state backend,
[decision 0041](decisions/0041-terraform-backend.md)) and `generic`. Every other type that
`pkg/repo/packagetypes.go` allows for the class is accepted, and its configuration is
persisted and echoed with no package handler of its own until its format phase lands.

## Package type names in listings

`GET /api/repositories` does not list a repository's `packageType` as its configuration
spells it. It sends the name of the type in Artifactory's `RepoType` enumeration:
`Generic` and `Maven` in JFrog's sample ([D] [getrepositoriesbytypeandproject](https://docs.jfrog.com/artifactory/reference/getrepositoriesbytypeandproject.md)),
and `Alpine` in the Terraform provider's acceptance test of its repositories data source
([S] provider 12.11.14 [`datasource_artifactory_repositories_test.go`](https://github.com/jfrog/terraform-provider-artifactory/blob/v12.11.14/pkg/artifactory/datasource/repository/datasource_artifactory_repositories_test.go),
`repos.0.package_type = "Alpine"`). jfrog-client-go's tests read `Generic` back from the
list for local, remote and federated repositories ([S] [`tests/artifactorylocalrepository_test.go`](https://github.com/jfrog/jfrog-client-go/blob/master/tests/artifactorylocalrepository_test.go),
`getAllLocalRepoDetailsTest`). In 6.20 the list puts the enumeration constant itself in the
response ([I] `RepositoriesResource.addNonRemoteRepoDetails`, `.packageType(repoToAdd.getType())`,
where `RepoDetails.packageType` is a `RepoType`), and the constant for rpm is
`YUM("yum", "RPM", "rpm")`. The `packageType` filter goes through `RepoType.fromType`, which
reads `rpm` as `yum`, so either finds rpm repositories [I]. artifactweave matches the filter
without regard to case against the configured type and the listed name, which covers both.

Most names come from a 7.x capture of the metrics endpoint,
[`REA/metrics.txt`](https://github.com/sumanthsv-jfrog/project_works/blob/9c33a399725bbdbfb296ad875b04b7d6e0abc4ec/REA/metrics.txt),
committed on 2026-07-09 to a JFrog engineer's repository. Its `jfrt_repo_by_type_total`
series ("The number of repositories by type and package type") labels each repository with
its enumeration name. The same capture's storage-summary series, `jfrt_stg_summary_*`,
label the same rpm and npm repositories `RPM` and `npm`, which are display names. That is
how the capture shows that `YUM` and `Npm` are the enumeration names. jfrog-cli-core compares
the storage summary's `packageType` with `Maven`, `Gradle`, `Ivy`, `Docker`, `Conan`, `NuGet`
and `SBT`
([S] [`transferfiles/delayedartifactshandler.go`](https://github.com/jfrog/jfrog-cli-core/blob/master/artifactory/commands/transferfiles/delayedartifactshandler.go)).

The storage summary (`GET /api/storageinfo`) sends display names, as the metrics capture
suggests: two captures of the summary itself show npm and rpm repositories as `npm` and
`RPM`, and every other type they show as the table below spells it
([research 15, section 2.2](15-data-model.md#22-item-artifactory-artifacts-storage-api)).
`pkg/repo.PackageTypeDisplayName` holds those two and otherwise defers to
`PackageTypeName`.

`pkg/repo.PackageTypeName` holds these spellings:

| Type | Listed as | Source |
|---|---|---|
| `alpine` | `Alpine` | [S] provider data source test |
| `ansible` | `Ansible` | [I] no source names it |
| `bazelmodules` | `BazelModules` | [I] no source names it |
| `bower` | `Bower` | [I] 6.20 enumeration only |
| `buildinfo` | `BuildInfo` | capture; the jartifactory storage summary ([research 15](15-data-model.md)); jfrog-cli-core `transfer_test.go` |
| `cargo` | `Cargo` | [I] no source names it |
| `chef` | `Chef` | [I] 6.20 enumeration only |
| `cocoapods` | `CocoaPods` | [I] 6.20 enumeration only |
| `composer` | `Composer` | capture |
| `conan` | `Conan` | capture; jfrog-cli-core |
| `conda` | `Conda` | [I] 6.20 enumeration only |
| `cran` | `CRAN` | [I] 6.20 enumeration only |
| `debian` | `Debian` | capture |
| `docker` | `Docker` | capture; jfrog-cli-core |
| `gems` | `Gems` | [I] 6.20 enumeration only |
| `generic` | `Generic` | [D] list sample; [S] jfrog-client-go; capture |
| `gitlfs` | `GitLfs` | [I] 6.20 enumeration only |
| `go` | `Go` | capture |
| `gradle` | `Gradle` | capture; jfrog-cli-core |
| `helm` | `Helm` | capture |
| `helmoci` | `HelmOCI` | capture |
| `huggingfaceml` | `HuggingFaceML` | capture |
| `ivy` | `Ivy` | [S] jfrog-cli-core (storage summary); the 6.20 enumeration |
| `maven` | `Maven` | [D] list sample; capture; jfrog-cli-core |
| `npm` | `Npm` | capture |
| `nuget` | `NuGet` | capture; jfrog-cli-core |
| `oci` | `OCI` | capture |
| `opkg` | `Opkg` | [I] 6.20 enumeration only |
| `p2` | `P2` | capture |
| `pub` | `Pub` | [I] no first-party source names it |
| `puppet` | `Puppet` | [I] 6.20 enumeration only |
| `pypi` | `Pypi` | capture |
| `rpm` | `YUM` | capture; the 6.20 enumeration |
| `sbt` | `SBT` | [S] jfrog-cli-core (storage summary); the 6.20 enumeration |
| `swift` | `Swift` | [I] no source names it |
| `terraform` | `Terraform` | [I] no source names it |
| `terraformbackend` | `TerraformBackend` | capture |
| `vagrant` | `Vagrant` | [I] 6.20 enumeration only |
| `vcs` | `VCS` | capture |
| `machinelearning` | `MachineLearning` | capture |
| `hex` | `Hex` | [I] no source names it |
| `nix` | `Nix` | [I] no source names it |
| `aieditorextensions` | `AIEditorExtensions` | [I] no source names it |
| `jetbrainsplugins` | `JetBrainsPlugins` | [I] no source names it |
| `releasebundles` | `ReleaseBundles` | capture; the 6.20 enumeration |
| any other | the type with its first letter capitalised | [I] |

The [I] rows are on the P19 list ([#216](https://github.com/weaveplatform/artifactweave/issues/216)).

## Other enumerations

| Field | Values | Default |
|---|---|---|
| `checksumPolicyType` (local, federated) | `client-checksums`, `server-generated-checksums` | `client-checksums` |
| `remoteRepoChecksumPolicyType` | `generate-if-absent`, `fail`, `ignore-and-generate`, `pass-thru` | `generate-if-absent` |
| `snapshotVersionBehavior` | `unique`, `non-unique`, `deployer` | `unique` (since 7.41; in 6.20 the descriptor already defaulted to `unique` and the REST model to `non-unique`, [research 27](27-maven.md#10-corrections-to-research-03-and-04)) |
| `pomRepositoryReferencesCleanupPolicy` (virtual) | `discard_active_reference`, `discard_any_reference`, `nothing` | `discard_active_reference` |
| `dockerApiVersion` | `V2` (`V1` is legacy and still listed in the YAML form) | `V2` |
| `terraformType` | `MODULE`, `PROVIDER` in the documentation; the Terraform provider sends lower-case `module` and `provider` | none |
| `vcsType` | `GIT` | `GIT` |
| `vcsGitProvider` | `GITHUB`, `GITHUBENTERPRISE`, `BITBUCKET`, `OLDSTASH`, `STASH`, `ARTIFACTORY`, `CUSTOM` | `GITHUB` |

`terraformType` must be accepted case-insensitively and echoed upper-case. Any other value
answers 400, after the create definition's enum ([D] [createrepository](https://docs.jfrog.com/artifactory/reference/createrepository.md)),
and a set value cannot change on update; what 7.x does with either is **[I]** ([decision 0040](decisions/0040-terraform.md#terraformtype),
[research 31](31-terraform.md) section 5).

## Repository layouts

`repoLayoutRef` names a layout. The layout a create without one gets is in "Common fields"
(the web UI defaults to `simple-default`). Bundled layout identifiers, confirmed from the
provider's default layout map:

| Identifier | Default for |
|---|---|
| `maven-2-default` | `maven`, `gradle` |
| `ivy-default` | `ivy` |
| `sbt-default` | `sbt` |
| `maven-1-default`, `gradle-default`, `sbt-ivy-default` | other JVM layouts, the default of no type |
| `simple-default` | `generic`, `docker`, `oci`, `helm`, `helmoci`, `pypi`, `terraform`, `terraformbackend`, `debian`, `rpm`, `alpine`, `cargo`, `conda`, `cran`, `gems`, `gitlfs`, `vagrant` |
| `npm-default` | `npm` |
| `nuget-default` | `nuget` |
| `go-default` | `go` |
| `terraform-module-default`, `terraform-provider-default` | `terraform` by `terraformType` (the provider's `terraform_module` and `terraform_provider` resources; [D] [local-repositories](https://docs.jfrog.com/artifactory/docs/local-repositories.md), "Terraform Registry Type") |
| `bower-default`, `cargo-default`, `composer-default`, `conan-default`, `puppet-default`, `ansible-default`, `swift-default`, `nix-default`, `build-default` | other ecosystems |
| `vcs-default` | none by default; Artifactory's built-in layout for `vcs` remotes |

A layout is defined by `artifactPathPattern`, `distinctiveDescriptorPathPattern`,
`descriptorPathPattern`, `folderIntegrationRevisionRegExp` and
`fileIntegrationRevisionRegExp`. Patterns use the tokens `[org]`, `[orgPath]`,
`[module]`, `[baseRev]`, `[folderItegRev]`, `[fileItegRev]`, `[classifier]`, `[ext]`,
`[type]` and `[custom<regex>]`; parenthesised groups are optional. The Maven 2 layout is:

```text
artifact:   [orgPath]/[module]/[baseRev](-[folderItegRev])/[module]-[baseRev](-[fileItegRev])(-[classifier]).[ext]
descriptor: [orgPath]/[module]/[baseRev](-[folderItegRev])/[module]-[baseRev](-[fileItegRev])(-[classifier]).pom
folder integration revision: SNAPSHOT
file integration revision:   SNAPSHOT|(?:(?:\d{8}.\d{6})-(?:\d+))
```

Source: <https://docs.jfrog.com/artifactory/docs/repository-layouts.md> and
<https://raw.githubusercontent.com/jfrog/terraform-provider-artifactory/master/pkg/artifactory/resource/repository/default_repo_layout_map.go>.

### Bundled definitions

`pkg/layout/bundled.go` holds each bundled definition with its source (#277, #376). They are
7.x's, in the order a 7.x descriptor lists them:

- **JFrog's own 7.38.8 export** [S] is the first source. It is a test fixture of the JFrog
  CLI: [`artifactory/commands/testdata/artifactory_export/etc/artifactory.config.latest.xml`](https://github.com/jfrog/jfrog-cli-artifactory/blob/4a0f3827cfa0/artifactory/commands/testdata/artifactory_export/etc/artifactory.config.latest.xml)
  in jfrog-cli-artifactory at `4a0f3827cfa0`, schema 3.1.29, with
  `artifactory.version=7.38.8` beside it. It defines every bundled layout but
  `gradle-default`, `ansible-default`, `sbt-ivy-default` and `nix-default`, and the four
  exported descriptors below agree with it wherever they hold the same layout.
- **`npm-default`** has been `[orgPath]/-/[module]-[baseRev](-[fileItegRev]).tgz` since 7.5.0
  ([J] [RTFACT-21456](https://jfrog.atlassian.net/rest/api/2/issue/RTFACT-21456), "Change
  the default layout for NPM repositories", fixed in 7.5.0). It reads `<name>/-/<name>-<version>.tgz`
  as organisation and module `<name>`, but `[module]` stops at a slash, so it matches no
  scoped tarball, `@scope/name/-/@scope/name-<version>.tgz`. `pkg/layout` adds an optional
  `([scope<@[^/]+>]/)` group before `[module]`, which reads one as module `name` of
  organisation `@scope/name` and changes nothing else the layout reads or builds (DV-100).
  `[module]` is greedy, so `lodash-5.0.0-rc.1.tgz` reads as module `lodash-5.0.0` and base
  revision `rc.1`, in 7.x and here.
- **`go-default`** is `[orgPath]/[module]/@v/v[baseRev](-[fileItegRev]).[ext]` on a fresh
  7.x instance; one upgraded from 6.x keeps 6.20's `[orgPath]/[module]/@v/v[refs].zip`
  ([J] [RTFACT-31118](https://jfrog.atlassian.net/rest/api/2/issue/RTFACT-31118), a
  customer's report, no JFrog reply). It reads every file the Go format stores: release,
  pre-release, `+incompatible` and pseudo-versions ([research 26 section 4.2](26-go-modules.md#42-storage-and-the-go-default-layout)).
- **`nuget-default`** is `[orgPath]/[module]/[module].[baseRev](-[fileItegRev]).nupkg` with
  both integration regexes `.*`, in JFrog's 7.38.8 export ([S]) as in 6.20. `[orgPath]` is not
  optional, so it reads a package only two or more folders deep, such as
  `Org/Org.Module/Org.Module.1.0.0-beta.nupkg` (organisation `Org`, module `Org.Module`, base
  revision `1.0.0`, file revision `beta`). A NuGet push stores `<id>.<version>.nupkg` at the
  repository root, which the layout cannot read, so on 7.x layout-based searches, version
  tokens and the layout-driven `maxUniqueSnapshots` cleanup find no pushed NuGet package [I]
  ([J] [RTFACT-31210](https://jfrog.atlassian.net/rest/api/2/issue/RTFACT-31210)). The NuGet
  format reads ids and versions from the nuspec, not from the layout, and Enforce Layout, 7.x's
  normalised NuGet layout, is a choice made when a repository is created, not a
  `repoLayoutRef` ([research 29 section 10](29-nuget.md#10-storage-versions-and-enforce-layout),
  decision [0038](decisions/0038-nuget.md)).
- **`conan-default`** has no `?` after its optional package group in any 7.x source, so it
  matches recipe and package files. 6.20's descriptor wrote the `?`, which its parser reads
  as a literal, so that layout matched no Conan file; a customer's 6.10.1 configuration on
  [RTFACT-19290](https://jfrog.atlassian.net/rest/api/2/issue/RTFACT-19290) has it too.
- **The Terraform, Swift and Ansible layouts** are 7.x's, and use tokens outside the
  documented set: `[namespace]`, `[module-name]`, `[provider]`, `[provider-name]`,
  `[version]`, `[os]`, `[arch]`, `[scope]` and `[name]`. A bundled layout drops each, as
  Artifactory's parser does when it matches a path (`RepoLayoutUtils.generateRegExpFromPattern`
  in 6.20 [S]), so these four match no path, and layout-based searches and layout
  translation find nothing in their repositories [I]. `ansible-default` comes from the 3.4.x
  exports only; JFrog's 7.38.8 export predates it. What the four can and cannot do here
  ([#505](https://github.com/weaveplatform/artifactweave/issues/505)):
  - they are bundled, so a repository may name them and `GET /api/system/configuration` (P12)
    lists them;
  - they read no real path, so a layout-based search, a version token or a cleanup finds no
    module in their repositories;
  - they build no path: `pkg/layout`'s `Build` and `BuildDescriptor` refuse a pattern with a
    dropped token (`ErrUnbuildable`) rather than return the same literal path, such as
    `collections////--.tar.gz`, for any values. A layout-translating copy or move into such a
    repository keeps each file's path and reports it with a `WARNING` ("Layout translation");
  - the Terraform registry never reads them: it finds modules and providers from their paths
    and file names in the package index ([decision 0040](decisions/0040-terraform.md#package-index)).
- **`sbt-ivy-default`** is the Maven pattern with the Ivy descriptor
  `ivy-[baseRev](-[fileItegRev])(-[classifier]).xml` in the revision folder and `\d{14}`
  integration revisions, from the 3.4.5 and 3.4.8 exports only [I].
- **`gradle-default`** keeps 6.20's definition and place, third. JFrog's repository-layouts
  page still lists it as bundled (updated 2026-09-09: "Gradle (Wharf cache default layout)"),
  and the scala export, from an instance upgraded from 6.x, keeps it. JFrog's 7.38.8 export
  has none: [RTFACT-21231](https://jfrog.atlassian.net/rest/api/2/issue/RTFACT-21231),
  "Deprecate the current gradle-default layout, and switch to using maven-2-default by
  default", is done but carries no fix version [I].
- **`nix-default`** is named only by the Terraform provider's default map and is in no 7.x
  source's list, so it is reconstructed as `simple-default`'s pattern [I] (DV-055) and comes
  last.
- **The other layouts** match 6.20's descriptor
  (`base/config/src/main/resources/META-INF/default/artifactory.config.xml:112-221` in the
  `knottnhupfer/artifactory-oss` mirror at `b99e5649bcad`) as well as the 7.x sources.
  Maven 1 uses `.+` for both integration revisions and every later non-JVM layout `.*`.
- **Order.** The 7.x sources list `cargo-default` right after `simple-default`, then
  `composer-default` to `build-default` in 6.20's order, then the Terraform, Swift and
  Ansible layouts, and `sbt-ivy-default` last. `pkg/layout` keeps that order, with
  `gradle-default` third and `nix-default` after them all. It matters once
  `GET /api/system/configuration` serves the descriptor (P12).
- **`cargo-default`** is `crates/[module]/[module]-[baseRev].[ext]` with `.*` integration
  revisions (#354), in every 7.x source. It describes the one path JFrog's
  [Cargo page](https://docs.jfrog.com/artifactory/docs/cargo-repositories.md) accepts,
  `crates/<name>/<name>-<version>.crate`; a crate stored anywhere else is not indexed. The
  provider's default for a `cargo` repository is still `simple-default`.
- **"npm Test" is not bundled** [I]. The layouts page lists it among the default layouts,
  but its only trace in JFrog's documentation is the same page's screenshot of the layout
  list, which shows a layout named `npm-test-layout` beside `npm-default`. Every bundled
  layout is named `<type>-default`, no 7.x source has it, and the provider's map does not
  name it, so it reads as a custom layout on the instance the screenshot came from. On the
  P19 list.

**Module identification.** JFrog's repository-layouts page (updated 2026-09-09): "At a
minimum, there are three mandatory fields required for module identification:
Organization, Module, Base Revision" [D], as 6.20's `ModuleInfo.isValid` requires [S]. So
`pkg/layout` reads coordinates only from a path that gives all three, and a layout without
`[org]` or `[orgPath]`, such as `cargo-default`, reads none: layout-based searches find no
module in it.

**Unknown tokens.** A layout the descriptor stores may use only the documented tokens and
custom `[name<regex>]` ones; any other token is refused with 400. JFrog's layout editor
reports such a token as an error ([J] [RTFACT-4395](https://jfrog.atlassian.net/rest/api/2/issue/RTFACT-4395),
fixed in 2.4.0; [RTFACT-8199](https://jfrog.atlassian.net/rest/api/2/issue/RTFACT-8199),
fixed in 4.6.0, a 400 from the layout test), and a 2024 report says 7.x will not let a user
create a layout with the Terraform and Swift layouts' tokens
([RTFACT-30300](https://jfrog.atlassian.net/rest/api/2/issue/RTFACT-30300)). Whether 7.x
also refuses one through `PATCH /api/system/configuration` is [I], so a YAML `repoLayouts`
entry copied from an export with such tokens is refused here [I].

#### Exported 7.x descriptors

Four configuration descriptors exported from running 7.x instances are published in public
repositories. They are an instance's `artifactory.config.latest.xml`, or an import made from
one, not JFrog documentation, so what they show alone is [I]:

| Descriptor | Schema |
|---|---|
| [octopusden/octopus-dms-service](https://github.com/octopusden/octopus-dms-service/blob/9500dcb54b52/test-common/src/main/artifactory/dump/20260120.084302/etc/artifactory.config.latest.xml), dumped 2026-01-20 | 3.4.8 |
| [devarsh10/jfrog-artifactory](https://github.com/devarsh10/jfrog-artifactory/blob/1f7393f59ef0/artifactory/var/etc/artifactory/artifactory.config.latest.xml) | 3.4.5 |
| [scala/community-build](https://github.com/scala/community-build/blob/0a9bdc4e9f61/artifactory.xml) | 3.4.2 |
| [Panda-Academy-Workshops/Infrastructure](https://github.com/Panda-Academy-Workshops/Infrastructure/blob/bf56ad425899/artifactory/artifactory.config.import.xml) | 3.1.26 |

What each holds, beside JFrog's 7.38.8 export (3.1.29) and `pkg/layout`:

| Layout | JFrog's 7.38.8 export | The four exports | `pkg/layout` |
|---|---|---|---|
| `npm-default` | `[orgPath]/-/[module]-[baseRev](-[fileItegRev]).tgz` | the same, in all four | the same with `([scope<@[^/]+>]/)` before `[module]` (DV-100) |
| `go-default` | `[orgPath]/[module]/@v/v[baseRev](-[fileItegRev]).[ext]` | the same in three; the scala one keeps 6.20's `v[refs].zip` | the same |
| `conan-default` | without 6.20's `?` | the same, in all four | the same |
| `terraform-module-default` | `[namespace]/[module-name]/[provider]/[version].[ext]` | the same, in all four | the same |
| `terraform-provider-default` | `[namespace]/[provider-name]/[version]/terraform-provider-[provider-name]_[version]_[os]_[arch].[ext]` | the same, in all four | the same |
| `swift-default` | `[scope]/[name]/[name]-[version].zip` | the same in three; the oldest has `[scope]/[name]/[version].zip` | the same |
| `ansible-default` | none | `collections/[namespace]/[name]/[version]/[namespace]-[name]-[version].tar.gz`, in the three 3.4.x ones | the same |
| `sbt-ivy-default` | none | in the two newest | the same |
| `gradle-default` | none | in the scala one only | 6.20's |
| `nix-default` | none | in none | `simple-default`'s pattern (DV-055) |

Artifactory turns a pattern into an expression in `RepoLayoutUtils.generateRegExpFromPattern`
[S]: `[module]` is greedy (`[^/]+`), so where it appears only in a file name, as in
`maven-1-default` and `build-default`, `commons-lang-2.1.jar` is module `commons-lang`; a `?`
outside a token is escaped as a literal; a repeated token is a back-reference to its first
value; and a token that is neither documented nor custom adds nothing. `pkg/layout` matches
all four, the last for bundled layouts only.

What the bundled layouts do not describe, shown by real paths in
`pkg/layout/bundled_test.go` [S]:

| Layout | Path it does not match | Why |
|---|---|---|
| `ivy-default` | `org.gradle.sample/project1/1.0/jars/project1.jar` | Ivy's own default pattern has no revision in the file name |
| `gradle-default` | `org.gradle.sample/project1/1.0/ivy-1.0.xml` | Gradle's ivy-publish writes the descriptor in the revision folder; the layout expects it beside the module folders, as in Gradle's old Wharf cache |
| `sbt-default` | `org.example/lib_2.13/1.0/jars/lib_2.13.jar` | the slashes after the optional `scala_` and `sbt_` groups are mandatory, so only plugin paths match; JFrog's sbt page says the layout does not support cleanup |
| `sbt-ivy-default` | `org.example/lib_2.13/1.0/jars/lib_2.13.jar` | sbt's Ivy-style pattern is not 7.x's |
| `terraform-module-default`, `terraform-provider-default`, `swift-default`, `ansible-default` | any | their unknown tokens are dropped |

**Existing repositories.** A repository names its layout, so a changed definition applies to
it at once. Neither the npm nor the Go format reads a layout to find its files, so nothing
they store depends on the old definitions; a file a layout-translating copy wrote with one
stays where it was written.

#### Layout translation

##### Virtual item reads (P10 MVN-06)

`core/layout.TranslateRead` implements the documented virtual-to-member projection,
with checksum suffixes, descriptor-first valid module extraction and unchanged paths
when mapping is unavailable. It deliberately has no lossless read-back guard.
`itemkit` uses one request-local layout snapshot across its nested pattern filter,
Maven selection and real-member attempts. Projections always start at the addressed
virtual; they never accumulate through nested layouts. Plain files and `[RELEASE]`
retry an original spelling after an unfound translated result, including a policy or
Read refusal; snapshots and Maven metadata do not. Each attempted member path has
its own policy and Read checks, in the established virtual-member order. Only the
final attempt supplies the member's denial; infrastructure faults remain terminal. Writes,
storage lookups and native protocol walks retain their existing path rules.
[Research 27](27-maven.md#p10-mvn-06-virtual-item-read-layout-translation-2026-11-18)
records the primary 7.x sources and remaining closed-addon/header/protocol inferences.

##### Copy and move (unchanged)

A copy or move with `suppressLayouts=0` into the root of a repository of another layout
reads each file's path with the source layout and builds it with the target's,
descriptors through the descriptor patterns (`pkg/layout.Translate`). What 7.x does with a
value the target layout has no place for is not documented:
- JFrog's copy and move pages say only that the parameter suppresses "cross-layout module
  path translation" ([D] [copyitem](https://docs.jfrog.com/artifactory/reference/copyitem.md),
  [moveitem](https://docs.jfrog.com/artifactory/reference/moveitem.md), updatedAt
  2026-03-31).
- The layouts page describes translation for virtual repositories alone: a request path is
  "not translated" and passes through as it is when "the virtual module information can't be
  mapped to a nested repository (for example, fields are missing on one of the sides)" ([D]
  [repository-layouts](https://docs.jfrog.com/artifactory/docs/repository-layouts.md),
  updatedAt 2026-09-09).
- The code is in the closed Repository Layouts addon: 6.20's open
  `LayoutsCoreAddon.performCrossLayoutMoveOrCopy` only throws "Cross layout move or copy
  operations require the Repository Layouts addon" [S].
- [J] [RTFACT-3944](https://jfrog.atlassian.net/rest/api/2/issue/RTFACT-3944) (fixed in
  2.3.2) asked to "note repo conversion failures in the action warnings".

So a translation here never lands two source paths on one target path, which would write
one version over another; whether 7.x drops the value instead is [I] (#216):
- A path the source layout does not read, or the target cannot build (a Maven path into
  `ivy-default`, which needs a `[type]`, or any path into the four layouts whose tokens are
  dropped), keeps its own path. The report has a `WARNING` for each such file that is copied
  or moved, naming it, the two layouts and why, as RTFACT-3944 asked for; its wording, and
  whether 7.x warns for each file, are [I] (#216)
  ([#505](https://github.com/weaveplatform/artifactweave/issues/505)).
- Any other file must lead back to itself alone. The paths that lead back are those the
  source layout builds from what the target layout reads in the translated path. The source
  path must be one of them, and none of the others may translate to the same path. Two
  source paths that both passed would each be among the other's, so at most one passes.
- A file that fails is not written. The report has an error naming the values the target
  has no place for, and the copy goes on with the rest, or stops under `failFast`. A move
  leaves the file where it was.
- Within one copy, a translated path that meets a kept one is refused the same way.

Every ordered pair of bundled layouts was checked over the real paths in
`pkg/layout/bundled_test.go` and pre-release, snapshot, classifier and type variants
(`pkg/layout/translate_test.go`). These are the values a translation would lose:

| Lost | From | Into |
|---|---|---|
| The file revision | `go-default`'s pre-releases (`v1.2.3-rc.1.zip`) and pseudo-versions; NuGet, Bower and Composer pre-releases; Maven and Ivy snapshots | `simple-default`, `nix-default`, `cargo-default` and `puppet-default`, which have none. `maven-2-default`, `gradle-default` and `sbt-ivy-default` take only `SNAPSHOT`, a Maven timestamp or 14 digits there, and read `rc.1` as a classifier and another layout's timestamp not at all |
| The folder revision | Maven, Ivy, Gradle and sbt snapshots | every layout without one, `gradle-default`'s descriptor among them |
| The classifier | `maven-2-default`, `gradle-default`, `sbt-ivy-default`, `vcs-default` | every layout without one |
| The type folder | `ivy-default`, `maven-1-default`, `sbt-default` | every layout without `[type]`, `maven-2-default` among them |
| The organisation | every layout with one | `cargo-default`, which has none |
| A dotted organisation folder | `go-default`, `maven-2-default` and the other `[orgPath]` layouts | `gradle-default` and `ivy-default`, whose `[org]` is one folder, so `example.com/lib` and `example/com/lib` meet |
| The extension | every layout with `[ext]` | `npm-default`, `nuget-default` and `puppet-default`, which fix it |
| The base revision | every layout | `build-default`, which has none |
| A custom token | `vcs-default`'s `[refs]`; `conan-default`'s channel, package and remainder; `npm-default`'s `[scope]` (DV-100); `sbt-default`'s Scala and sbt versions | every layout without it |
| Every value | every layout | none: `terraform-module-default`, `terraform-provider-default`, `swift-default` and `ansible-default` drop their tokens, so they would build one path, such as `collections////--.tar.gz`, for every file; they build none, and each file keeps its own path with a warning |

A different reading loses a value too: `simple-default`'s base revision stops at the first
dot it can, so it reads Maven's `jetty-ajp-7.0.2.v20100331.jar` as `7.0.2` with the
extension `v20100331.jar`, which the Maven path `.../7.0.2/jetty-ajp-7.0.2.v20100331.jar`
gives as well. A layout that fixes its extension (`npm-default`, `nuget-default`,
`puppet-default`) gives no `[ext]`, so its files keep their paths in a layout that needs one.
Releases translate among `simple-default`, `nix-default`, `bower-default`,
`composer-default` and `go-default`, and Maven releases,
classifiers and `-SNAPSHOT` files into `gradle-default` and `sbt-ivy-default`; a
timestamped Maven snapshot does not.

## Common fields

| Field | Default | Notes |
|---|---|---|
| `key` | | Mandatory on create; the URL path segment wins over the body. Follows the key rules below. |
| `rclass` | | Mandatory. |
| `packageType` | `generic` | |
| `projectKey` | | JFrog marks `environments` "mandatory when assigning repo to project" ([D] configuration-json-files); artifactweave stores `["DEV"]` when it is missing ([decision 0013](decisions/0013-projects-and-environments.md)). The web UI prepends the project key to the key of a repository created inside a project ([D] [federated form reference](https://docs.jfrog.com/artifactory/docs/federated-repository-form-field-reference.md)); artifactweave does not check the prefix. |
| `environments` | | Array; `DEV` and `PROD` are built in. |
| `description`, `notes` | `""` | Every read sends both, as `""` when unset ([D] the samples of [getrepositoryconfiguration](https://docs.jfrog.com/artifactory/reference/getrepositoryconfiguration.md), [getbatchofrepositoriesbyname](https://docs.jfrog.com/artifactory/reference/getbatchofrepositoriesbyname.md) and [getrepositoryconfigurationv2](https://docs.jfrog.com/artifactory/reference/getrepositoryconfigurationv2.md)). A read by anyone but an administrator shows `notes` as `""`. |
| `includesPattern` | `**/*` | An empty string also means everything. |
| `excludesPattern` | `""` | |
| `repoLayoutRef` | `sbt-default` for `sbt`, `ivy-default` for `ivy`, `maven-2-default` for every other type | Applied when a create leaves it out ([#396](https://github.com/weaveplatform/artifactweave/issues/396)). `sbt-default` "is automatically applied when creating a repository without specifying a layout" ([D] [sbt-repositories](https://docs.jfrog.com/artifactory/docs/sbt-repositories.md), updated 2026-01-05); "Gradle repositories use the `maven-2-default` repository layout" ([D] [gradle-repositories](https://docs.jfrog.com/artifactory/docs/gradle-repositories.md), updated 2026-10-18); `maven-2-default` is the JSON page's default and the layout of the `genericLocalV2` sample. JFrog has no Ivy page; `ivy-default` is the provider map's layout for Ivy, by analogy with sbt **[I]**. The provider sends its map's layout for every type, so a repository it creates has that layout instead. |
| `blackedOut` | `false` | A virtual repository's reads leave it out, with `xrayIndex`, `xrayDataTtl`, `downloadRedirect` and `cdnRedirect`, whatever was stored, as 7.161.26's `VirtualRepositoryConfigurationImpl` has none of them; the v2 read leaves `cdnRedirect` out of a remote's too, as its annotation names local and federated repositories alone ([#1493](https://github.com/weaveplatform/artifactweave/issues/1493), [#1494](https://github.com/weaveplatform/artifactweave/issues/1494)). |
| `xrayIndex` | `false` | Persisted and echoed; no scanner behind it. |
| `propertySets` | `[]` | Names of property sets. An administrator's read of a local, remote or federated repository sends none as `[]` ([D] the `genericLocalV2` sample and the [getallrepositoryconfigurations](https://docs.jfrog.com/artifactory/reference/getallrepositoryconfigurations.md) sample). |
| `priorityResolution` | `false` | 7.161.26's `RepositoryConfigurationBase` holds it for every class, so the v1 read of a virtual repository gives it too, `false` when unset; the v2 read keeps it for a local, remote or federated repository, as its annotation names them ([#1493](https://github.com/weaveplatform/artifactweave/issues/1493), [#1494](https://github.com/weaveplatform/artifactweave/issues/1494)). |
| `downloadRedirect` | `false` | |
| `cdnRedirect` | `false` | JFrog Cloud Enterprise+ only. |
| `primaryKeyPairRef`, `secondaryKeyPairRef` | | Signing key pairs (Helm, Debian, Terraform providers, and npm's ECDSA package signing, [research 25](25-npm.md#5-storage-layout-and-properties)). The v2 read keeps them for Alpine, RPM, Debian and Opkg repositories alone, the types 7.161.26's annotation names ([#1494](https://github.com/weaveplatform/artifactweave/issues/1494)). |
| `signedUrlTtl` | `90` | Read-only in responses. An administrator's v1, v2 and batch reads and the configurations list send `90` when it was never set, the default of 7.161.26's `RepositoryConfigurationBase`, which marks it type-specific for every type; the configurations list's sample and a Maven local repository's v1 read (RTFACT-31100) show it ([D] [getallrepositoryconfigurations](https://docs.jfrog.com/artifactory/reference/getallrepositoryconfigurations.md), [#1479](https://github.com/weaveplatform/artifactweave/issues/1479)). |
| `xrayDataTtl` | `90` | Read-only in responses. The v1 read of a local, federated or remote repository gives `90` when it was never set, the `DEFAULT_DATA_TTL` of 7.161.26's `LocalRepositoryConfigurationImpl` and `HttpRepositoryConfigurationImpl`, as the Docker, npm and Maven local reads show ([J] RTFACT-29415, RTFACT-30672, RTFACT-31100); a virtual repository's model has none ([#1493](https://github.com/weaveplatform/artifactweave/issues/1493)). |
| `dockerApiVersion`, `blockPushingSchema1`, `dockerProjectId` | `V2`, `true`, `""` | 7.161.26's `RepositoryConfigurationBase` holds the three for every class, and only a Docker, OCI or Helm OCI repository's configuration sets them. The v1 read of any other repository gives `V2`, `true` and `""` whatever was sent. A Docker, OCI or Helm OCI repository's gives what it stored, `V2` and `true` when unset and `blockPushingSchema1` always `true` on a virtual repository, whose descriptor has none, and leaves `dockerProjectId` out when it has none, as the Docker local read does ([J] RTFACT-29415; the npm and Maven local reads give `""`, RTFACT-30672, RTFACT-31100). The v2 read keeps `dockerApiVersion` for a Docker, OCI or Helm OCI repository, `blockPushingSchema1` for one that is not virtual and `dockerProjectId` for a remote one ([#1493](https://github.com/weaveplatform/artifactweave/issues/1493), [#1494](https://github.com/weaveplatform/artifactweave/issues/1494)). |
| `enableNormalizedVersion`, `mlRepoLayout` | `false` | NuGet and Hugging Face ML settings, accepted and stored only. Both are on 7.161.26's `RepositoryConfigurationBase`, so the v1 read of every class gives them, `false` but for a NuGet repository's `enableNormalizedVersion` and a Hugging Face ML repository's `mlRepoLayout`. RTFACT-31100 shows `enableNormalizedVersion` as `false` on a Maven local repository; `mlRepoLayout` is newer than every dump found, so that the v1 read writes it is **[I]**. The v2 read keeps `enableNormalizedVersion` for NuGet and `mlRepoLayout` for a local or remote Hugging Face ML repository ([#1493](https://github.com/weaveplatform/artifactweave/issues/1493), [#1494](https://github.com/weaveplatform/artifactweave/issues/1494)). |
| `enableBowerSupport`, `enableChefSupport`, `enableCocoaPodsSupport`, `enableComposerSupport`, `enableConanSupport`, `enableDebianSupport`, `enableDistRepoSupport`, `enableDockerSupport`, `enableGemsSupport`, `enableGitLfsSupport`, `enableNpmSupport`, `enableNuGetSupport`, `enablePuppetSupport`, `enablePypiSupport`, `enableVagrantSupport` | from the package type | Legacy type flags, never stored: see "Legacy type flags". |

### Legacy type flags

7.161.26's `RepositoryConfigurationBase`, the configuration model every class's extends, keeps
fifteen flags from before `packageType` existed, each `false` by default. artifactweave
stores none of them; they follow the package type both ways ([#1479](https://github.com/weaveplatform/artifactweave/issues/1479)):
- **Reads.** An administrator's `GET /api/repositories/{key}` sends all fifteen for every
  class: true for the repository's own package type and false for the rest, whatever a
  create or update sent (`setPackageTypeConfig`). artifactweave's batch read, which sends
  the v1 read's fields, carries them too ("Field sets of the reads"). `enableDockerSupport` is
  true for Docker, OCI and Helm OCI. The v1 reads of Docker, npm and Maven local repositories
  ([J] RTFACT-29415, RTFACT-30672, RTFACT-31100) and the Terraform provider's sample reads of
  generic local and remote repositories and of remotes of other types
  (`samples/generic-repo-local.json`, `samples/repository_remote`) show them. No dump of a
  virtual repository's v1 read was found **[I]**. The v2 read and the configurations list
  leave every flag out, as 7.x's v2 serializer (`TypeSpecificFilter`) writes only fields
  marked `@IncludeTypeSpecific`, which none of them is ([#1440](https://github.com/weaveplatform/artifactweave/issues/1440)).
  The shared remote configuration, `GET /api/repositories/{key}/configuration`, leaves them
  out too: 7.x answers it with its remote repository descriptor, which has none of them
  (`RepoConfigurationResource.getRemoteDescriptor`).
- **Creates.** `packageType` is optional on a create ([D]
  [createrepository](https://docs.jfrog.com/artifactory/reference/createrepository.md)). A
  create without it takes the type of the first flag it sends true, in the order 7.161.26's
  `getPackageType` reads them: NuGet, Gems, npm, Bower, CocoaPods, Debian, distribution,
  PyPI, Puppet, Docker, Vagrant, Git LFS, Composer, Conan, Chef; with none of them true, the
  type is generic. `enableDistRepoSupport` names the distribution type, which the
  repositories API accepts on no class, so such a create answers the unknown package type's
  400 **[I]**. Alone of the fifteen, 7.161.26 maps `enableConanSupport` to Conda, a slip in
  a list where every other flag names its own type; artifactweave takes Conan, the type
  `setPackageTypeConfig` sets the flag for.

The Conan provider resource is the one JFrog client that sends a flag (`enableConanSupport`,
"Keys known only from the Terraform provider"); jfrog-client-go and the provider read
the v1 read only.

### Key rules

JFrog's "Repository Naming Rules and Limitations" ([D] [repository-management-overview](https://docs.jfrog.com/artifactory/docs/repository-management-overview.md),
updated 2026-09-10) and the Terraform provider's key validator ([S] terraform-provider-shared@adad42471470
[`repo_key.go`](https://github.com/jfrog/terraform-provider-shared/blob/adad42471470/validator/fw/string/repo_key.go))
set these rules. Keys are also unique without regard to case.

- **Length.** At most 64 characters for local, federated and virtual repositories, 58 for
  remote ones and 63 for Docker, OCI and Helm OCI local and federated ones ([D] the
  overview's table). The provider checks "1 - 64", and the federated form reference says
  "Must be 64 characters or fewer" ([D] [federated form reference](https://docs.jfrog.com/artifactory/docs/federated-repository-form-field-reference.md)).
  A remote's 58 leaves room for the `-cache` suffix of its cache, as 6.20's validator
  computed it, and 63 is the hard limit the Docker page gives for keys used as host names
  under the subdomain method ([D] [docker-repositories](https://docs.jfrog.com/artifactory/docs/docker-repositories.md),
  "Docker Limitations in Artifactory"). Before 6.7.0 a longer key broke the database
  ([J] [RTFACT-18090](https://jfrog.atlassian.net/rest/api/2/issue/RTFACT-18090)).
- **Characters.** The overview forbids `/ \ : | ? * " < >`, the class pages forbid
  "spaces or special characters" ([D] [local-repositories](https://docs.jfrog.com/artifactory/docs/local-repositories.md),
  with the same text on the remote and virtual pages), and the provider refuses a space and
  `! @ # $ % ^ & * ( ) + = { } [ ] : ; < > , / ? ~ | \` and the backtick. The lists do not
  conflict: the provider spells out the special characters and leaves out only the double
  quote, so a key may contain neither list's characters. artifactweave refuses the union,
  and white space of every kind as spaces.
- **Reserved names.** A key cannot be `.`, `..`, `&`, `Jfrog-usage-logs`,
  `Jfrog-billing-logs`, `Jfrog-logs`, `artifactory-build-info`, `artifactory-pipe-info`,
  `Auto-trashcan`, `jfrog-support-bundle`, `_intransit`, `Artifactory-edge-uploads` or
  `release-bundles`, cannot start with `Jfrog-system-reserved` or
  `Jfrog-artifactory-system`, and cannot end with `-cache`. The list capitalises some
  entries as list items, where the repositories Artifactory creates are lower case
  (`auto-trashcan`), and keys are unique without regard to case, so artifactweave compares
  the names and prefixes without case, as 6.20's validator compared its reserved names.
- **Docker, OCI and Helm OCI.** These keys "cannot contain uppercase letters or an
  underscore" (the overview), on every class. [7.90.5](https://docs.jfrog.com/releases/docs/artifactory-self-managed-releases#artifactory-7905-self-managed)
  fixed the web UI, which had accepted an upper-case OCI key that the REST API then refused
  (RTDEV-41390).
- **Leading digit.** Allowed. The class pages still say a key "cannot begin with a number",
  but 7.53.1 lifted that rule: "Artifactory repositories can now have a name that starts
  with a numeric character" (Artifactory 7.53.1 Cloud release notes, RTFACT-27514, no
  longer on docs.jfrog.com; [J] [RTFACT-27514](https://jfrog.atlassian.net/rest/api/2/issue/RTFACT-27514)
  "Allow repo name to start with numeric character", Done, and
  [RTFACT-25604](https://jfrog.atlassian.net/rest/api/2/issue/RTFACT-25604), "Implemented
  in Artifactory 7.53.x"). The overview's rules, the newest list, have no such rule.

`pkg/repo` applies the rules to every key a client chooses: on create, batch create and a
repository the configuration descriptor adds. An update never changes a key: a body `key`
that differs from the stored one in any way, letter case included, answers 400 "The
repository key cannot be changed" ([#472](https://github.com/weaveplatform/artifactweave/issues/472)).
An `rclass` or `packageType` that differs from the stored value only in case is the stored
value, which keeps its spelling, as 6.20 reads a package type without regard to case
(`RepoType.fromType`) **[I]** ([#492](https://github.com/weaveplatform/artifactweave/issues/492)).
An update therefore does not check the key rules again, so a
repository the server creates under a reserved name, such as `artifactory-build-info`, is not
refused for its name, and that repository keeps its package type `buildinfo`, which only
the federated class lets a client choose. No 7.x error text is documented; artifactweave answers 400 with messages
of its own, in the order of 6.20's `RepositoryNameValidator` **[I]**.

## Local fields

| Field | Default | Notes |
|---|---|---|
| `checksumPolicyType` | `client-checksums` | Maven family and npm. |
| `handleReleases`, `handleSnapshots` | `true` | Maven family. npm stores them and ignores them, as captured on JFrog 7.184.0. |
| `maxUniqueSnapshots` | `0` | 0 means unlimited. JFrog's knowledge base is reported to give an effective minimum of 2; 6.20's cleanup has no floor ([research 27](27-maven.md#7-maxuniquesnapshots)). |
| `snapshotVersionBehavior` | `unique` | |
| `suppressPomConsistencyChecks` | `false` for `maven`; `true` for `gradle`, `ivy` and `sbt` | As the Terraform provider and the UI set them; 6.20's descriptor defaults to `true` and its REST model to `false` ([research 27](27-maven.md#6-pom-consistency-checks)). |
| `maxUniqueTags` | `0` | Docker; 0 means unlimited. |
| `dockerTagRetention` | `1` | Docker; number of tags kept per image when `maxUniqueTags` applies. |
| `dockerApiVersion` | `V2` | See "Common fields". |
| `blockPushingSchema1` | `true` | Docker. The default of 7.161.26's descriptor (`RealRepoDescriptor`) and read model (`RepositoryConfigurationBase`), and what the Docker, npm and Maven local reads show ([J] RTFACT-29415, RTFACT-30672, RTFACT-31100). The provider's local Docker resource sends `true` unless told otherwise and its remote Docker resource `false`, so only a create that leaves it out takes the default. Schema 1 manifests are refused whatever it says (DV-034); its reads are under "Common fields" ([#1493](https://github.com/weaveplatform/artifactweave/issues/1493)). |
| `archiveBrowsingEnabled` | `false` | "Allow Artifact Content Browsing". A download from a local, federated or remote repository with it on sends no `Content-Disposition`, names a file outside printable ASCII `inline`, and gives a browser `Content-Security-Policy: sandbox` and a type it shows for `.pom`, `.md`, `.md5` and `.sha1`; a virtual repository's flag changes nothing, its member's decides (7.161.26's `RequestResponseHelper`; decision [0032](decisions/0032-package-format-handlers.md), [#1579](https://github.com/weaveplatform/artifactweave/issues/1579)). |
| `enableFileListsIndexing` | `false` | RPM: whether the metadata calculation also indexes the `filelists.xml` file ([D] [rpm-repositories](https://docs.jfrog.com/artifactory/docs/rpm-repositories.md)). Accepted and stored only, as artifactweave's repodata has no `filelists.xml`. The v1 read of any other type gives `false` whatever was sent, as 7.161.26's `LocalRepositoryConfigurationImpl` takes it from an RPM repository's configuration alone; the v2 read keeps it for a local or federated RPM repository ([#1353](https://github.com/weaveplatform/artifactweave/issues/1353), [#1493](https://github.com/weaveplatform/artifactweave/issues/1493)). |
| `optionalIndexCompressionFormats` | `[]` | Debian, implemented with [#1274](https://github.com/weaveplatform/artifactweave/issues/1274): the forms besides plain and gzip (`bz2`, `lzma`, `xz`) each Packages index is written in from the next index rebuild, and the Release lists ([D] [debian-repositories](https://docs.jfrog.com/artifactory/docs/debian-repositories.md), Optional Index Compression Formats). Other values add nothing **[I]**. |
| `debianTrivialLayout` | `false` | Debian, implemented in P9c ([#758](https://github.com/weaveplatform/artifactweave/issues/758)): the deprecated trivial layout takes no source packages, so a `.dsc` deploy answers 400, and no virtual repository may include the repository ([D] debian-repositories). A Debian repository's read gives `false` when it was never set, as the provider's sample reads do ([#1372](https://github.com/weaveplatform/artifactweave/issues/1372)). The v1 read of a repository of any other type gives it and `ddebSupported` as `false`, whatever was sent, as only a Debian repository's configuration sets them (`LocalRepositoryConfigurationImpl.setDebianConfigIfNeeded`, 7.161.26; [#1479](https://github.com/weaveplatform/artifactweave/issues/1479)). |
| `calculateYumMetadata`, `yumRootDepth` | `false`, `0` | RPM, implemented in P9c ([#759](https://github.com/weaveplatform/artifactweave/issues/759)). With `calculateYumMetadata` on, a deploy or delete of a package in a local or federated repository, a move or copy included, queues the repodata rebuild ("When set, RPM metadata calculation is automatically triggered", [D] rpm-repositories); with it off, the repodata is rebuilt only when a metadata calculation is requested. `yumRootDepth` is the folder depth at which `repodata/` is written, `0` at the repository's root, and a virtual repository reads its own to find the metadata root of a package it serves. The v1 read of a local or federated repository of any other type gives `false` and `0` whatever was sent; the v2 read keeps both for a local or federated RPM repository ([#1353](https://github.com/weaveplatform/artifactweave/issues/1353), [#1493](https://github.com/weaveplatform/artifactweave/issues/1493)). |
| `ddebSupported` | `false` | Debian, implemented in P9c ([#758](https://github.com/weaveplatform/artifactweave/issues/758)): `.ddeb` debug packages are indexed only when it is true ("Enable indexing with debug symbols (.ddeb)", [D] debian-repositories); a local or federated repository with it false or unset stores a `.ddeb` as any other file, left out of every index, as 7.x did before 7.24.1 added the setting ([J] RTFACT-18780). What current 7.x answers then is [I] ([#1373](https://github.com/weaveplatform/artifactweave/issues/1373)). A key the clients send ("Keys known only from the Terraform provider"). A Debian repository's read gives `false` when it was never set, as RTFACT-30304 and the provider's sample reads show ([#1372](https://github.com/weaveplatform/artifactweave/issues/1372)). |
| `yumGroupFileNames` | | An RPM key the clients send ("Keys known only from the Terraform provider"): the group files the metadata calculation lists. Accepted and stored only, as artifactweave's repodata lists no group file. The v1 read of a local or federated repository of any other type leaves it out whatever was sent; the v2 read keeps it for a local or federated RPM repository ([#1353](https://github.com/weaveplatform/artifactweave/issues/1353), [#1493](https://github.com/weaveplatform/artifactweave/issues/1493)). |
| `cargoAnonymousAccess`, `cargoInternalIndex` | `false`, `true` | Cargo keys the clients send ("Keys known only from the Terraform provider"); accepted and persisted. 7.161.26's local, remote and virtual models hold both, taken from a Cargo repository's configuration, so the v1 read of any other type gives `false` and `true` whatever was sent, and a Cargo repository's the same when unset (`isCargoInternalIndex`; the Maven local read of 7.104.10 gave `cargoInternalIndex` as `false`, RTFACT-31100, so `true` is **[I]**). The v2 read keeps both for a Cargo repository ([#1493](https://github.com/weaveplatform/artifactweave/issues/1493), [#1494](https://github.com/weaveplatform/artifactweave/issues/1494)). |
| `enableComposerV1Indexing` | `false` | Composer; accepted and stored only. The Docker, npm and Maven local reads show it as `false` ([J] RTFACT-29415, RTFACT-30672, RTFACT-31100), and 7.161.26's `LocalRepositoryConfigurationImpl` takes it from a Composer repository's configuration alone, so the v1 read of a local or federated repository of any other type gives `false`; the v2 read keeps it for a local or federated Composer repository ([#1493](https://github.com/weaveplatform/artifactweave/issues/1493)). |
| `enableConanSupport` | | A legacy type flag the Conan provider resource sends: true in the v1 read of every Conan repository, of every class, and false for every other type, whatever was sent; the v2 read and the configurations list leave it out ([J] RTFACT-16458, RTFACT-31100; "Legacy type flags", [#1440](https://github.com/weaveplatform/artifactweave/issues/1440)). |
| `terraformType` | | `MODULE` or `PROVIDER`. Local and federated repositories. No default: the provider's two resources always send it, and a repository without it serves neither Terraform registry ([decision 0040](decisions/0040-terraform.md#terraformtype)). The v1 read of a local or federated repository of any other type gives `MODULE`, whatever was sent, as 7.161.26's `LocalRepositoryConfigurationImpl` defaults it and takes it from a Terraform repository's configuration alone; the v2 read keeps it for a local or federated Terraform repository ([#1493](https://github.com/weaveplatform/artifactweave/issues/1493), [#1494](https://github.com/weaveplatform/artifactweave/issues/1494)). |
| `encryptStates` | `true` | `terraformbackend`: seals state files under the master key. Replication between instances needs it `false` (7.77, [D] terraform-opentofu-and-terraform-backend-repositories); a change applies to later writes and to the states already stored: turning it off decrypts them ([KB] 000007176) and turning it on encrypts them, both captured on JFrog 7.184.0 ([decision 0041](decisions/0041-terraform-backend.md)). 7.x's v1 read sends it as `true` for every other local or federated type, whatever was sent ([J] RTFACT-31100), and the v2 read keeps it for a Terraform backend repository alone, as its annotation names it ([#1493](https://github.com/weaveplatform/artifactweave/issues/1493), [#1494](https://github.com/weaveplatform/artifactweave/issues/1494)). |
| `forceNugetAuthentication`, `forceP2Authentication`, `forceConanAuthentication` | `false` | Each is kept only by a repository of its own type, NuGet, P2 or Conan. The v1 read of any other type gives all three as `false`, whatever was sent, as 7.161.26's `setPackageTypeConfig` sets each for its own type alone; the v2 read keeps each for its own type, as its `@IncludeTypeSpecific` marks it ([#1479](https://github.com/weaveplatform/artifactweave/issues/1479)). |
| `forceMetadataNameVersion`, `forceNonDuplicateChart` | `false` | Helm Enforce Layout, 7.104.2+ (the provider gates them at 7.104.0); local and federated `helm` repositories. Set only when the repository is created: "Enforcement is set only upon repository creation" ([D] [kubernetes-helm-chart-repositories](https://docs.jfrog.com/artifactory/docs/kubernetes-helm-chart-repositories.md)), and the provider refuses a change. The configuration XSD has a global pair under `repositoriesGeneralConfig.helm` too ([research 30 section 4](30-helm.md#4-enforce-layout)). Both are on 7.161.26's `RepositoryConfigurationBase`, so the v1 read of every other repository gives them as `false`, whatever was sent, as RTFACT-31100 shows on a Maven local repository; the v2 read keeps them for a local Helm repository alone, as their annotation names it, and leaves them out of a federated one's ([#1493](https://github.com/weaveplatform/artifactweave/issues/1493), [#1494](https://github.com/weaveplatform/artifactweave/issues/1494)). |

## Remote fields

The P9 [retrieval contract](../implementation/remote-retrieval-contract.md) maps every
common and ecosystem-specific field below to implementation/storage/security ownership,
invalidation and success/denial/failure tests (#613). The defaults and accepted forms
here remain configuration facts; persistence does not establish remote runtime behavior.
Zap expires upstream metadata only; a cache alias never triggers upstream work.


| Field | Default | Notes |
|---|---|---|
| `url` | | Mandatory for every package type: no remote gets a default URL over REST, and a create or update that leaves it empty answers 400 "No URL defined for remote repository", on the single and batch writes and, after the entry's name, the YAML configuration patch. JFrog's create repository reference makes it mandatory unless `projectScopedReadUpstream` is on ([D] [createrepository](https://docs.jfrog.com/artifactory/reference/createrepository.md)), and JFrog's Terraform provider quotes the message for the AI Editor Extensions and JetBrains Plugins remotes, with an acceptance test that expects the create to fail ([S] provider 12.11.14). 7.161.26's per-type registry URLs (`RepoConfigDefaultValues.DefaultUrl`) fill only the UI's forms and onboarding, so NIM's `https://api.ngc.nvidia.com`, which the UI auto-populates, is not a REST default. The message is not in the OSS tree, so its status, its envelope and its place among other faults are **[I]**: a remote whose only fault is the missing URL answers the message alone, and among other faults it is the `url` entry of the list ([#1584](https://github.com/weaveplatform/artifactweave/issues/1584)). A user name and password written into it (`https://user:password@host/path`) move into `username` and `password` on every create and update, through the single and batch writes and the YAML configuration patch alike, and the URL keeps only its scheme, host, port and path: 7.161.26's `RemoteRepoConfig.processUrlCredentials`, which `RepositoryConfigServiceImpl` calls from `insertRepoConfig`, `upsertRepoConfig`, `updateRepoConfig` and `bulkUpsertRepoConfigs`, rebuilds it without the user information, query and fragment, as its test `RemoteRepoConfigTest.provideUrlsForTesting` expects. (`HttpRepoDescriptor.processUrl`, which removes only `user:password@`, has no caller outside tests in 7.161.26.) The password is stored as one sent in `password` is, and the upstream gets the pair as basic credentials. Validation sees the URL as sent, as 7.x validates before it moves them. A URL with a user name and no password, or an empty one, is kept as sent, as the split on `:` gives one part. A password with a `:` in it is kept whole, where that split cuts it at the second `:`. That 7.x's REST routes reach `processUrlCredentials` is **[I]**: their resources are not in the OSS sources, and of the service's writes only `bulkInsertRepoConfigs` skips it, which the OSS sources call only for onboarding's default repositories ([#1510](https://github.com/weaveplatform/artifactweave/issues/1510)). |
| `username`, `password` | | Password is a sealed value and is left out of every read, so that a client that writes a read back keeps it. An administrator's v1 read gives `username` as `""` when unset and, for a remote with no password, `password` as `""`, as `HttpRepositoryConfigurationImpl` holds both and the provider's sample reads show ([#1493](https://github.com/weaveplatform/artifactweave/issues/1493)). What 7.x's read of a remote with a password sends is **[I]**. |
| `proxy`, `disableProxy` | `""`, `false` | Named proxy from the descriptor. |
| `remoteRepoLayoutRef` | `""` | Layout of the upstream when it differs. |
| `remoteRepoChecksumPolicyType` | `generate-if-absent` | |
| `handleReleases`, `handleSnapshots`, `maxUniqueSnapshots`, `suppressPomConsistencyChecks` | as local | |
| `hardFail` | `false` | Fail the request when the upstream fails instead of serving from cache. |
| `offline` | `false` | Serve from cache only. |
| `storeArtifactsLocally` | `true` | `false` streams through without caching. |
| `socketTimeoutMillis` | `15000` | |
| `localAddress` | `""` | Outbound bind address. An administrator's v1 read gives `""` when unset, as `HttpRepositoryConfigurationImpl` holds it ([#1493](https://github.com/weaveplatform/artifactweave/issues/1493)). |
| `retrievalCachePeriodSecs` | `7200`; `21600` for `docker`, `oci`, `helmoci` | How long non-unique metadata is served from cache. At least 30, and at least 14,400 for a NuGet remote that proxies `community.chocolatey.org` ([D] [remote-repositories](https://docs.jfrog.com/artifactory/docs/remote-repositories.md), updated 2026-10-19). Smart remote repositories are exempt from the 30 ([D] [SaaS 7.144.2](https://docs.jfrog.com/releases/docs/artifactory-saas-releases#artifactory-71442-saas) notice). SaaS enforces the 30 from [7.173.4](https://docs.jfrog.com/releases/docs/artifactory-saas-releases#artifactory-71734-saas), and the 14,400 from [SaaS 7.153.2](https://docs.jfrog.com/releases/docs/artifactory-saas-releases#artifactory-71532-saas) and [self-managed 7.161.15](https://docs.jfrog.com/releases/docs/artifactory-self-managed-releases#artifactory-716115-self-managed). `pkg/repo.Validate` refuses a smaller value with 400 on create and on every update, since the page keeps an existing shorter period only "until you edit" the repository ([#396](https://github.com/weaveplatform/artifactweave/issues/396)). A smart remote is one with `contentSynchronisation.enabled`, which the provider describes as proxying "a local or remote repository from another instance of Artifactory" ([S] provider 12.11.14 `remote.go`). **[I]** Whether self-managed 7.161.32 enforces the 30 (its notes do not list it), the 400 message, whether a host under `chocolatey.org` other than `community.chocolatey.org` counts, and whether an update that leaves an existing shorter period alone is refused. |
| `missedRetrievalCachePeriodSecs` | `1800`; `600` for `go` | Negative cache. |
| `metadataRetrievalTimeoutSecs` | `60` | |
| `assumedOfflinePeriodSecs` | `300` | After a connection failure the upstream is assumed offline for this long. |
| `unusedArtifactsCleanupPeriodHours` | `0` | 0 disables cache cleanup. |
| `fetchJarsEagerly`, `fetchSourcesEagerly`, `rejectInvalidJars` | `false` | Maven family. |
| `shareConfiguration`, `synchronizeProperties` | `false` | |
| `blockMismatchingMimeTypes` | `true` | |
| `mismatchingMimeTypesOverrideList` | `""` | |
| `allowAnyHostAuth` | `false` | |
| `enableCookieManagement` | `false` | |
| `enableTokenAuthentication` | `false` | Required for Docker Hub. The new `nimmodel` remote defaults to `true` in artifactweave so a blank-username NVIDIA Personal Key is sent as a Bearer token **[I]**. |
| `bypassHeadRequests` | `false`; `true` for `aieditorextensions`, for `terraform` on three registries and for `npm` on GitHub Packages | An AI Editor Extensions remote has it on whatever was sent: 7.161.26's `PackageRepoConfigChangeInterceptor` sets it at every create and update of the type, and refuses an update that turns it from on to off with "Changing 'bypass Head Requests' is not allowed for VS Code remote repository: <key>". artifactweave answers that update 400 with the message; the status and envelope are **[I]**, as `RestAddon.updateRepository` is not in the OSS tree. The provider's resource reads it as always `true` ([S] provider 12.11.14 `resource_artifactory_remote_aieditorextensions_repository.go`) ([#1511](https://github.com/weaveplatform/artifactweave/issues/1511)). A Terraform remote whose `terraformRegistryUrl` is exactly `https://registry.terraform.io`, `https://registry.opentofu.org` or `https://tf.app.wiz.io` has it on too, whatever was sent: the same interceptor sets it at every create and update of the type, the default remote included, as its registry is the first, and refuses nothing. The remote repositories page says Artifactory sets it when such a remote is created ([D] [remote-repositories](https://docs.jfrog.com/artifactory/docs/remote-repositories.md)), and JFrog's Terraform provider refuses a configuration that sends `false` for those registries, the Wiz one from 7.122.0, because "Artifactory automatically enforces this setting" ([S] provider 12.11.14 `terraformBypassHeadRequestsValidator`); the public registries answer HEAD 405 (RTFACT-29316). A trailing slash or another registry keeps what was sent. An npm remote whose `url` starts with `https://npm.pkg.github.com` has it on when it is created, whatever was sent: 7.161.26's `NpmGithubRegistrySettingsProviderPackage`, which `PackageRemoteRepoConfigurationInterceptor` runs for creates only, sets it while `npm.remote.enforce.default.configuration.enabled` is on, as it is by default (`ConstantValues`). It reads the URL after `processUrlCredentials`, so a URL with a user name and password matches too; an update keeps what is stored or sent. Each rule reaches the single and batch writes and the YAML configuration patch, as all of them save through `RepositoryConfigServiceImpl`'s interceptors. A remote stored before these rules keeps its value until its next save, where 7.x's `TerraformEnableBypassHeaderConverter` turns it on at upgrade: artifactweave has no data upgrades before its first release ([#1583](https://github.com/weaveplatform/artifactweave/issues/1583)). |
| `clientTlsCertificate` | `""` | Alias of a stored client certificate. |
| `listRemoteFolderItems` | `false` | Documented as a string, accepted in either spelling and written as a boolean; see "Typing traps". |
| `queryParams` | `""` | Appended to upstream requests. |
| `propagateQueryParams`, `retrieveSha256FromServer` | `false` | Keys the clients send on generic remotes, accepted and persisted. 7.161.26's `HttpRepositoryConfigurationImpl` holds both for every remote, so the v1 read of every remote gives them, `false` when unset, and the v2 read keeps them for every remote ([#1493](https://github.com/weaveplatform/artifactweave/issues/1493), [#1494](https://github.com/weaveplatform/artifactweave/issues/1494)). |
| `archiveBrowsingEnabled`, `sendContext`, `maxUniqueTags` | `false`, `false`, `0` | `sendContext` and `maxUniqueTags` are accepted and stored only on a remote; `archiveBrowsingEnabled` names a download from the remote's cache as on a local repository, as 7.161.26's cache reads the remote's flag ([#1579](https://github.com/weaveplatform/artifactweave/issues/1579)). `HttpRepositoryConfigurationImpl` holds the three for every remote, so the v1 read gives them, the defaults when unset; the v2 read keeps `archiveBrowsingEnabled` and `sendContext` and leaves `maxUniqueTags` out, as its annotation names local and federated Docker, OCI and Helm OCI repositories alone ([#1493](https://github.com/weaveplatform/artifactweave/issues/1493), [#1494](https://github.com/weaveplatform/artifactweave/issues/1494)). |
| `curated`, `passThrough` | | Curation flags the provider sends on its AI Editor Extensions, Conan, Conda, Debian, Docker, Gems, Go, Gradle, Hugging Face, Maven, npm, NuGet and PyPI remotes; accepted and persisted, with no curation behind them. The v1 read of every remote gives both, `false` when unset (`HttpRepositoryConfigurationImpl`, [#1493](https://github.com/weaveplatform/artifactweave/issues/1493)). |
| `cargoAnonymousAccess`, `cargoInternalIndex` | | Cargo remotes, as on local repositories. |
| `podsSpecsRepoUrl` | | CocoaPods remotes; `cocoaPods.cocoaPodsSpecsRepoUrl` in the YAML form. |
| `hexPublicKey` | | Hex remotes: the upstream registry's public key. |
| `ddebSupported`, `debianTrivialLayout` | `false` | Debian remotes ([#1372](https://github.com/weaveplatform/artifactweave/issues/1372)). JFrog's remote repositories page lists "Enable indexing with debug symbols (.ddeb)" among the additional settings of a Debian remote ([D] [remote-repositories](https://docs.jfrog.com/artifactory/docs/remote-repositories.md)), RTFACT-30304 shows `"ddebSupported" : false` in a Debian remote's configuration, and the provider's sample read of a Debian remote (`samples/repository_remote/debian.json`) gives both `false`. Accepted and persisted, and read as `false` when never set; the v2 read leaves `debianTrivialLayout` out. `ddebSupported` changes nothing a remote serves: it caches every `.ddeb` its upstream serves ([#1352](https://github.com/weaveplatform/artifactweave/issues/1352)) and builds no index of its own **[I]**. A virtual repository refuses a remote member whose `debianTrivialLayout` is true, as it does a local one. A remote of any other type reads both as `false`, whatever was sent ("Local fields", [#1479](https://github.com/weaveplatform/artifactweave/issues/1479)). |
| `disableUrlNormalization` | `false` | |
| `customHttpHeaders` | `[]` | `[{"name","value","sensitive"}]`; generic remotes need 7.146. An administrator's v1 read lists none as `[]` (`setCustomHttpHeadersFromRepoConfig`, [#1493](https://github.com/weaveplatform/artifactweave/issues/1493)). |
| `externalDependenciesEnabled`, `externalDependenciesPatterns` | `false`, `[]`; `true`, `["**/**vsassets.io/**"]` for `aieditorextensions` | Docker foreign layers; Go and Bower external dependencies. An npm remote does not read them: 7.x keeps them for npm virtual repositories alone, and the remote fetches each tarball from wherever its packument puts it ([RTFACT-23931](https://jfrog.atlassian.net/browse/RTFACT-23931), [#1574](https://github.com/weaveplatform/artifactweave/issues/1574)). An AI Editor Extensions remote created without them takes the second pair, the values 7.161.26's `RemoteDefaultPackageConfigSetter` puts for the type (`PackageTypeConfigFields`): the Visual Studio Marketplace serves each extension's files from its `vsassets.io` CDN, not the gallery host. A value the client sends wins; the pattern is filled whether or not they are on, and in place of `[]`, as the provider finds 7.x does ([S] provider 12.11.14). An update that leaves them out keeps them, and `null` resets them to these defaults. The type's remote fetches a file on another origin than its URL only while they are on and a pattern matches the file's whole URL, as the provider documents them; a refused file answers 502 **[I]**. Swift, which 7.x's `HttpRepoDescriptor.setPackageTypeConfig` reads alongside it, has no such default (`false`, no pattern) ([#1511](https://github.com/weaveplatform/artifactweave/issues/1511)). |
| `contentSynchronisation` | | `{"enabled","statistics":{"enabled"},"properties":{"enabled"},"source":{"originAbsenceDetection"}}` for smart remotes. The v1 read gives the descriptor's default, every switch off, when it was never set, as every remote sample read of the provider does ([#1493](https://github.com/weaveplatform/artifactweave/issues/1493)). |
| `blockPushingSchema1` | `true` | Docker, as on a local repository. |
| `forceNugetAuthentication`, `forceP2Authentication`, `forceConanAuthentication` | `false` | As on a local repository: each is kept only by a remote of its own type, and the v1 read gives the others `false` ([#1479](https://github.com/weaveplatform/artifactweave/issues/1479)). |
| `pyPIRegistryUrl` | `https://pypi.org` | Note the capitalisation. |
| `pyPIRepositorySuffix` | `simple` | |
| `feedContextPath` | `api/v2` | NuGet V2; explicit `""` addresses the configured URL root (smart remotes), while absent/null defaults. [P9 guide](../operations/nuget-remote.md). |
| `downloadContextPath` | `api/v2/package` | NuGet V2; explicit `""` is retained across configuration/storage round trips. |
| `v3FeedUrl` | `https://api.nuget.org/v3/index.json` | |
| `symbolServerUrl` | | NuGet symbols. |
| `chartsBaseUrl` | | Helm; nested under `helm:` in the YAML form. |
| `terraformRegistryUrl`, `terraformProvidersUrl` | `https://registry.terraform.io`, `https://releases.hashicorp.com` | Applied to `terraform` remotes ([S] provider 12.11.14 `resource_artifactory_remote_terraform_repository.go` defaults). |
| `vcsType`, `vcsGitProvider`, `vcsGitDownloadUrl` | `GIT`, `GITHUB`, `""` | Go VCS remotes; planned in P28 with P9/P10 transport and P33 VCS integration. The defaults apply to Go, VCS, Bower, CocoaPods, Composer and Terraform remotes, as the provider's sample reads of each give them (`samples/repository_remote`); the v2 read keeps the three for the Go, VCS, Bower, CocoaPods and Composer remotes 7.161.26's annotation names ([#1493](https://github.com/weaveplatform/artifactweave/issues/1493), [#1494](https://github.com/weaveplatform/artifactweave/issues/1494)). |
| `dockerProjectId` | | Google Artifact Registry upstreams; its reads are under "Common fields". |
| `bowerRegistryUrl`, `gitRegistryUrl`, `composerRegistryUrl` | `https://registry.bower.io`, `https://github.com/rust-lang/crates.io-index`, `https://packagist.org` | Accepted and persisted; native Bower, Cargo and Composer support is planned in P30. Defaults from [configuration-json-files](https://docs.jfrog.com/integrations/docs/configuration-json-files.md) [D], applied to `bower`, `cargo` and `composer` remotes respectively; `gitRegistryUrl` is Cargo's index (jfrog-client-go puts it on Cargo remotes only). The page lists the three among every remote's fields; that Artifactory fills them only for their own type is **[I]**. |

## Virtual fields

| Field | Default | Notes |
|---|---|---|
| `repositories` | `[]` | Ordered member keys; local, remote or virtual. Optional ([D] configuration-json-files; the provider's `virtual.go` makes it optional too), and a read lists none as `[]`. From [7.133.3](https://docs.jfrog.com/releases/docs/artifactory-self-managed-releases#artifactory-71333-self-managed) (RTDEV-62756) a member must have the virtual's package type, unless the virtual is `generic`; Maven, Gradle, Ivy, SBT and P2 count as one type, and so do OCI and Helm OCI ("Settled since the audit"). |
| `defaultDeploymentRepo` | | Receives writes. A local or federated member, checked when a save sets it ([decision 0008](decisions/0008-virtual-repositories.md#r11-package-types), R6 and R11). |
| `artifactoryRequestsCanRetrieveRemoteArtifacts` | `false` | |
| `virtualRetrievalCachePeriodSecs` | `7200` | Cache period for merged metadata; in YAML it is `virtualCacheConfig.virtualRetrievalCachePeriodSecs`. "The default is 7200 seconds" ([D] [virtual-repositories](https://docs.jfrog.com/artifactory/docs/virtual-repositories.md)). npm virtual repositories moved from 600 to 7200 in [SaaS 7.165.0](https://docs.jfrog.com/releases/docs/artifactory-saas-releases#artifactory-71650-saas); the YAML sample still shows 600. |
| `keyPair` | `""` | Signing key for merged metadata. An administrator's v1 read gives `""` when unset; the v2 read keeps it for Maven, Gradle, Ivy, SBT and P2 virtual repositories, the types 7.161.26's annotation names ([#1493](https://github.com/weaveplatform/artifactweave/issues/1493), [#1494](https://github.com/weaveplatform/artifactweave/issues/1494)). |
| `cachingLocalForeignLayersEnabled` | `false` | Docker, OCI and Helm OCI: a virtual repository that sets it serves a foreign layer its members do not hold from the layer's own URL and caches it, and a remote does not drop such a layer on a registry miss (`serveVirtual`, `internal/artifacts/ecosystem/docker/http/virtual.go`). 7.161.26's `VirtualRepositoryConfigurationImpl` takes it from a Docker, OCI or Helm OCI virtual repository's configuration, so the v1 read of any other gives `false` whatever was sent; the v2 read keeps it for those three types. A virtual repository's v1 read also gives `blockPushingSchema1` as `true` and the Cargo settings ("Local fields"), `cargoInternalIndex` always `true` ([#1493](https://github.com/weaveplatform/artifactweave/issues/1493), [#1494](https://github.com/weaveplatform/artifactweave/issues/1494)). |
| `pomRepositoryReferencesCleanupPolicy` | `discard_active_reference` | |
| `forceMavenAuthentication`, `forceNugetAuthentication`, `forceP2Authentication`, `forceConanAuthentication` | `false` | `forceMavenAuthentication` acts on a Maven virtual repository alone ([per-ecosystem summary](#per-ecosystem-summary)). The other three sit on 7.161.26's `RepositoryConfigurationBase`, which the virtual class's model extends too, and follow the local rule: each is kept only by a repository of its own type, and the v1 read gives the others `false` **[I]** (no dump of a virtual repository's read was found, [#1479](https://github.com/weaveplatform/artifactweave/issues/1479)). |
| `externalDependenciesEnabled`, `externalDependenciesPatterns`, `externalDependenciesRemoteRepo` | `false`, `[]`, `""` | npm, Go, Bower. |
| `hideUnauthorizedResources` | `false` | |
| `resolveDockerTagsByTimestamp` | `false` | |
| `useNamespaces` | `false` | Helm. |
| `dockerApiVersion` | `V2` | |
| `optionalIndexCompressionFormats` | | Debian, implemented with [#1274](https://github.com/weaveplatform/artifactweave/issues/1274): the forms besides plain and gzip (`bz2`, `lzma`, `xz`) the virtual repository composes each Packages index in, which its Release lists (RTFACT-24246, 7.15.3). Other values add nothing **[I]**. |
| `debianTrivialLayout`, `debianDefaultArchitectures` | | Debian. `debianDefaultArchitectures` names the architectures the virtual repository indexes from its remote members (`indexedArchitectures`, `internal/artifacts/ecosystem/debian/http/debian_virtual.go`). A virtual repository has no trivial layout of its own, so it stores `debianTrivialLayout` with no effect, as 7.x does, and refuses a member that uses it, as only repositories with the automatic layout may be members ([D] [debian-repositories](https://docs.jfrog.com/artifactory/docs/debian-repositories.md)). |
| `ddebSupported` | `false` | Debian; accepted and stored only. With `debianTrivialLayout`, the v1 read gives it `false` when it was never set, as 7.161.26's `RepositoryConfigurationBase`, every class's configuration model, defaults both; no dump of a virtual repository's read was found **[I]** ([#1372](https://github.com/weaveplatform/artifactweave/issues/1372)). A virtual repository of any other type reads both as `false` ([#1479](https://github.com/weaveplatform/artifactweave/issues/1479)). |
| `p2Urls` | | P2 virtual repositories: the update sites aggregated; `p2.urls` in the YAML form. Each is `local://<key>[/<suffix>]`, 7.x's form for a local member and its path suffix (RTFACT-29915), or an http or https URL. The composite lists one child per site at the serving member's key and the rest of the URL, as 7.x serves `<repository key>/<sub-path>` (RTFACT-7631, RTFACT-29198); without `p2Urls` it lists each member at its key (#1257). A create, or an update that sends `p2Urls`, through the repositories API adds the P2 remote covering each URL, creating one keyed `<host>` or `<host>-<port>` when none does (RTFACT-30256), and the local repository a `local://` entry names; it never removes a member. A YAML apply stores them as given. |

## Federated fields

Everything a local repository has, `terraformType` included, plus `members`, an array of
`{"url","mode","enabled"}` where `enabled` is a boolean (default `true`; documented as a string, see
below), `mode` is `bidirectional` (default) or `receiver` (7.x's receiving-only member, which P13 implements), and `url` may be derived from the base URL and the key, and `proxy` and `disableProxy`,
which the v1 read gives as `false` when unset, as 7.161.26's
`FederatedRepositoryConfigurationImpl` defaults it ([#1493](https://github.com/weaveplatform/artifactweave/issues/1493)).
The provider's federated Terraform resource sends `terraformType` with `rclass` federated
([S] provider 12.11.14 [`resource_artifactory_federated_terraform_repository.go`](https://github.com/jfrog/terraform-provider-artifactory/blob/v12.11.14/pkg/artifactory/resource/repository/federated/resource_artifactory_federated_terraform_repository.go)).
[Research 40](40-federated-repositories-7x.md) holds the descriptor's federated elements
(`maxNumberOfThreads`, `modificationDate`, `federatedRepoUrlBase`), the member URL rules,
the receiving-only `mode` and why `terraformbackend` cannot be federated.

## Typing traps

The JSON documentation and the OpenAPI schema type `enableFileListsIndexing`,
`downloadRedirect`, `cdnRedirect`, `priorityResolution` and `blockPushingSchema1` as
strings (`"false"`) on local and federated repositories, while `priorityResolution` is a
boolean on remote repositories, and federated `members[].enabled` is a string. The JSON
documentation also gives remote `listRemoteFolderItems` as `"false"` (default)
([configuration-json-files](https://docs.jfrog.com/integrations/docs/configuration-json-files.md) [D]).

Artifactory sends JSON booleans for all of them, whatever the documentation says. Provider
12.11.14 decodes every one into a Go `bool` (`local.RepositoryBaseParams`, which federated
reuses, the Docker and RPM models, and the federated `Member`), and its sample local
repository shows `"cdnRedirect": false` and `"blockPushingSchema1": true`. Echoing the
string spelling broke the provider's refresh after a create ("cannot unmarshal string into
Go struct field ... priorityResolution of type bool"), which the `terraform` CI job found
(#69). artifactweave writes booleans for every class and accepts both spellings on input, for
clients that followed the documentation (DV-027). The `pkg/repo` round-trip tests cover every
such field. `listRemoteFolderItems` is one of them: jfrog-client-go and the provider decode it
as a boolean too (`remoterepository.go`, `remote.go`), and `pkg/repo` reads the documented
`"false"` as well ([#396](https://github.com/weaveplatform/artifactweave/issues/396)).

## Keys known only from the Terraform provider

These keys do not appear in JFrog's JSON documentation or OpenAPI schema. They are real
REST keys because the provider reads them back after a create, so they must be supported:
`dockerTagRetention`, `pyPIRepositorySuffix`, `symbolServerUrl`, `terraformRegistryUrl`,
`terraformProvidersUrl`, `dockerProjectId`, `useNamespaces`, `hideUnauthorizedResources`,
`resolveDockerTagsByTimestamp`, `rejectInvalidJars`, `forceMetadataNameVersion`,
`forceNonDuplicateChart`. Keys present in the YAML documentation but not the JSON
documentation: `mismatchingMimeTypesOverrideList`, `queryParams`,
`virtualRetrievalCachePeriodSecs`, `chartsBaseUrl`.

The JFrog clients send more keys of this kind [S], and `pkg/repo` keeps each of them, so a
plan that sets one converges ([#396](https://github.com/weaveplatform/artifactweave/issues/396)):
- `curated` and `passThrough` on the remote repositories that embed the provider's curation
  model (provider 12.11.14, [`remote/curation.go`](https://github.com/jfrog/terraform-provider-artifactory/blob/v12.11.14/pkg/artifactory/resource/repository/remote/curation.go));
- `propagateQueryParams` and `retrieveSha256FromServer` on remote generic repositories
  (provider 12.11.14, [`resource_artifactory_remote_generic_repository.go`](https://github.com/jfrog/terraform-provider-artifactory/blob/v12.11.14/pkg/artifactory/resource/repository/remote/resource_artifactory_remote_generic_repository.go));
- `cargoAnonymousAccess`, `yumGroupFileNames`, virtual `p2Urls` and remote
  `podsSpecsRepoUrl` (jfrog-client-go, [`artifactory/services`](https://github.com/jfrog/jfrog-client-go/tree/master/artifactory/services));
- `cargoInternalIndex` on local and remote Cargo repositories, `ddebSupported` on local Debian
  repositories (7.x has it on remote ones too, [#1372](https://github.com/weaveplatform/artifactweave/issues/1372)), `enableConanSupport` on Conan repositories and `hexPublicKey` on remote Hex
  repositories (provider 12.11.14, the Cargo, Debian, Hex resources and `conan.go`). A
  comparison of every JSON key the provider's repository models and jfrog-client-go's
  services send with `pkg/repo.Config` finds no other.

## JSON and YAML name differences

The YAML descriptor used by `PATCH /api/system/configuration` keys repositories by name
under `localRepositories`, `remoteRepositories`, `virtualRepositories` and
`federatedRepositories` (the last one as a list), and renames a few fields:

| JSON | YAML |
|---|---|
| `packageType` | `type` |
| `repoLayoutRef` | `repoLayout` |
| `xrayIndex` | `xray.enabled` |
| `virtualRetrievalCachePeriodSecs` | `virtualCacheConfig.virtualRetrievalCachePeriodSecs` |
| `chartsBaseUrl` | `helm.chartsBaseUrl` |
| `contentSynchronisation` | `contentSynchronisation` (same) |
| `downloadRedirect` | `downloadRedirect.enabled` on local and remote repositories; flat `downloadRedirect` in the federated sample |
| `primaryKeyPairRef` | `primaryKeyPairDescriptor` in the local sample |
| `remoteRepoLayoutRef` | `remoteRepoLayout`, the key in JFrog support's YAML in [J] [RTFACT-29540](https://jfrog.atlassian.net/browse/RTFACT-29540) and [RTFACT-29858](https://jfrog.atlassian.net/browse/RTFACT-29858). The second reports that on 7.49.8 the key did not change the field, and was closed without a fix |
| `podsSpecsRepoUrl` | `cocoaPods.cocoaPodsSpecsRepoUrl` |
| `p2Urls` (virtual) | `p2.urls` |
| `packageType: terraformbackend` | `type: terraformbe` |

The rows from `downloadRedirect` on, except `remoteRepoLayout`, are from the
[YAML page](https://docs.jfrog.com/installation/docs/repositories-configurations-in-artifactory-yaml.md) [D].

artifactweave reads each YAML key in the table into its JSON field, so the descriptor and
the repositories API store the same value in the same place
(`internal/configuration/core/descriptor/parse.go`):

- `downloadRedirect` takes the `{enabled: <bool>}` block or the flat flag the JSON API
  uses.
- `remoteRepoLayout` is stored as `remoteRepoLayoutRef`, although RTFACT-29858 reports 7.49.8
  leaving the field unchanged. **[I]** No source shows a current 7.x setting the field; the
  report was closed without a fix or a reason.
- `primaryKeyPairDescriptor` is stored as `primaryKeyPairRef`, which the local sample's
  `secondaryKeyPairRef` beside it and the federated sample's `primaryKeyPairRef` suggest.
  **[I]** The page gives the key with no description.
- `type: terraformbe` is stored as `packageType: terraformbackend`.
- `yumGroupFileNames`, `cocoaPods.cocoaPodsSpecsRepoUrl` and `p2.urls` are stored as
  `yumGroupFileNames`, `podsSpecsRepoUrl` and `p2Urls`, where the repositories API stores them
  ([#396](https://github.com/weaveplatform/artifactweave/issues/396)).
- `cocoaPods.specRepoProvider{provider, downloadUrl}`, in the remote sample, has no JSON
  field: the repositories API reads a CocoaPods remote's Git provider from
  `vcsGitProvider` and `vcsGitDownloadUrl`, which the YAML writes under `vcs.git`
  ([S] provider 12.11.14
  [`resource_artifactory_remote_cocoapods_repository.go`](https://github.com/jfrog/terraform-provider-artifactory/blob/v12.11.14/pkg/artifactory/resource/repository/remote/resource_artifactory_remote_cocoapods_repository.go)).
  It is accepted and not stored. **[I]** The 6.20 `HttpRepositoryConfigurationImpl` has
  no JSON field for it either, and no 7.x source shows one.

A `null` value in YAML deletes the element. Inside a repository element, only string fields
other than `type` may be set to `null`
([D] [delete an element](https://docs.jfrog.com/installation/docs/delete-an-existing-element-in-artifactory-yaml.md)).
artifactweave clears a string field set to `null`, counting a field with a fixed set of
values such as `checksumPolicyType` as a string, and answers 400 for `null` on `type`, on a
block and on any field that does not hold a string ([research
06](06-system-configuration-and-descriptor.md#what-artifactweave-serves)). The repositories
API's update, by contrast, reads `null` on any field as a reset to its default
(`internal/repos/repos.go`, `Merge`). An empty YAML document
deletes every repository, which artifactweave refuses with 400 (DV-023). Example:

```yaml
localRepositories:
  docker-local:
    type: docker
    repoLayout: simple-default
    xray:
      enabled: false
remoteRepositories:
  maven-central:
    type: maven
    url: https://repo1.maven.org/maven2/
    retrievalCachePeriodSecs: 7200
virtualRepositories:
  maven:
    type: maven
    repositories:
      - maven-local
      - maven-central
```

## Per-ecosystem summary

| Ecosystem | Local | Remote | Virtual |
|---|---|---|---|
| docker, oci, helmoci | `dockerApiVersion`, `maxUniqueTags`, `dockerTagRetention`, `blockPushingSchema1` | `enableTokenAuthentication`, `externalDependenciesEnabled`, `externalDependenciesPatterns`, `blockPushingSchema1`, `retrievalCachePeriodSecs` 21600, `dockerProjectId` | `resolveDockerTagsByTimestamp`, `dockerApiVersion`, `cachingLocalForeignLayersEnabled` |
| nimmodel | — | URL `https://api.ngc.nvidia.com` **[D]**, which the UI fills and a REST create must send ("Remote fields", `url`), blank username and personal key password **[D]**, Bearer default **[I]**; remote only | — |
| npm | `checksumPolicyType`, `handleReleases`, `handleSnapshots` (local and federated; the first is acted on and the other two are not, and the v2 read leaves all three out) | `bypassHeadRequests` `true` when created on `https://npm.pkg.github.com` ("Remote fields") | `externalDependenciesEnabled`, `externalDependenciesPatterns`, `externalDependenciesRemoteRepo`, `virtualRetrievalCachePeriodSecs` |
| maven, gradle, ivy, sbt | `handleReleases`, `handleSnapshots`, `snapshotVersionBehavior`, `checksumPolicyType`, `maxUniqueSnapshots`, `suppressPomConsistencyChecks` | same plus `remoteRepoChecksumPolicyType`, `fetchJarsEagerly`, `fetchSourcesEagerly`, `rejectInvalidJars`, `listRemoteFolderItems` | `pomRepositoryReferencesCleanupPolicy`, `keyPair`, `forceMavenAuthentication` (stored only on gradle, ivy and sbt) |
| pypi | none: enforce layout, name normalisation, the JSON index and PEP 658 are global in 7.x ([research 28](28-pypi.md#12-repository-configuration-and-the-terraform-provider)) | `pyPIRegistryUrl`, `pyPIRepositorySuffix` | |
| nuget | `forceNugetAuthentication`, `maxUniqueSnapshots`, `enableNormalizedVersion` | `feedContextPath`, `downloadContextPath`, `v3FeedUrl`, `symbolServerUrl`, `forceNugetAuthentication`, `enableNormalizedVersion` | `forceNugetAuthentication`, `enableNormalizedVersion` |
| go | | `vcsType`, `vcsGitProvider`, `vcsGitDownloadUrl`, `missedRetrievalCachePeriodSecs` 600 | `externalDependenciesEnabled`, `externalDependenciesPatterns` |
| helm | `forceMetadataNameVersion`, `forceNonDuplicateChart` (the v2 read keeps them on local repositories alone) | `chartsBaseUrl`, `externalDependenciesEnabled`, `externalDependenciesPatterns` | `virtualRetrievalCachePeriodSecs`, `useNamespaces` |
| terraform | `terraformType` | `terraformRegistryUrl`, `terraformProvidersUrl`; `bypassHeadRequests` always `true` on three registries ("Remote fields") | |
| terraformbackend | `encryptStates` | | |
| huggingfaceml | `mlRepoLayout` | `mlRepoLayout` | |
| composer | `enableComposerV1Indexing` | `composerRegistryUrl`, `vcsType`, `vcsGitProvider`, `vcsGitDownloadUrl` | |
| cargo | `cargoAnonymousAccess`, `cargoInternalIndex` | `gitRegistryUrl`, `cargoAnonymousAccess`, `cargoInternalIndex` | `cargoAnonymousAccess`, `cargoInternalIndex` |
| rpm | `calculateYumMetadata`, `yumRootDepth`, `enableFileListsIndexing`, `yumGroupFileNames` | | |
| debian | `debianTrivialLayout`, `optionalIndexCompressionFormats`, `ddebSupported` | `ddebSupported` (stored only) | `debianDefaultArchitectures`, `optionalIndexCompressionFormats`, `ddebSupported` (stored only) |
| conan | `forceConanAuthentication` | `forceConanAuthentication` | `forceConanAuthentication` |
| p2 | | `forceP2Authentication`, stored only | `p2Urls`, `forceP2Authentication` |
| cocoapods | | `podsSpecsRepoUrl`, `vcsType`, `vcsGitProvider`, `vcsGitDownloadUrl` | |
| hex | | `hexPublicKey` | |
| bower | | `bowerRegistryUrl`, `vcsType`, `vcsGitProvider`, `vcsGitDownloadUrl` | `externalDependenciesEnabled`, `externalDependenciesPatterns`, `externalDependenciesRemoteRepo` |
| aieditorextensions | | `externalDependenciesEnabled` `true` and `externalDependenciesPatterns` `["**/**vsassets.io/**"]` by default, and `bypassHeadRequests` always `true` ("Remote fields"); remote only | |

`pkg/repo.Relevant` keeps each field for the package types and classes 7.161.26's annotation
names (the v2 read and the configurations list, "Field sets of the reads"; "The v2 read and
7.161.26's annotations"). `maxUniqueSnapshots` belongs to NuGet as well as the Maven family: JFrog
lists NuGet among the types it supports ([KB]
[000005403](https://jfrog.com/help/r/artifactory-how-does-the-max-unique-snapshots-parameter-work-in-artifactory/package-types-supported-for-max-unique-snapshots)),
the UI offers it on NuGet local repositories and the Terraform provider sends it
([research 29 section 13](29-nuget.md#13-maxuniquesnapshots)), and 7.161.26's
`LocalRepositoryConfigurationImpl` marks it `@IncludeTypeSpecific(packageType = {Maven, NuGet,
Gradle, Ivy, SBT}, repoType = {LOCAL, FEDERATED})`, as 6.20's did.
No source shows a JSON field for NuGet's Enforce Layout, which the UI sets only when the
repository is created ([research 29 section 14](29-nuget.md#14-repository-configuration)).
A local or federated npm repository applies the checksum policy to what is published to it
([J] [RTFACT-14280](https://jfrog.atlassian.net/rest/api/2/issue/RTFACT-14280), the checksum
policy for npm publishes, Done; [#481](https://github.com/weaveplatform/artifactweave/pull/481)
for the npm format), and not the release and snapshot handling, as captured on a local one on
JFrog 7.184.0. That settles what the repository does, not what its v2 read writes: 7.161.26
marks `checksumPolicyType`, `handleReleases` and `handleSnapshots` for the Maven family
alone, so the v2 read leaves them out of an npm repository's, as it does an npm remote or
virtual repository's ([#457](https://github.com/weaveplatform/artifactweave/issues/457),
[#1494](https://github.com/weaveplatform/artifactweave/issues/1494)).
A Debian repository's v2 read keeps `ddebSupported` whatever its class, and
`debianTrivialLayout` only for a local or federated repository, as 7.161.26's
`RepositoryConfigurationBase` marks them `@IncludeTypeSpecific(packageType = Debian)` and
`@IncludeTypeSpecific(packageType = Debian, repoType = {LOCAL, FEDERATED})`
([#1372](https://github.com/weaveplatform/artifactweave/issues/1372)).
P2's Force Authentication is a virtual repository setting. JFrog lists it among the P2
virtual repository settings and not among the P2 remote ones ([D]
[virtual-repositories](https://docs.jfrog.com/artifactory/docs/virtual-repositories#additional-settings-for-p2-virtual-repositories),
[D]
[remote-repositories](https://docs.jfrog.com/artifactory/docs/remote-repositories#additional-settings-for-p2-remote-repositories),
both updated 2026-11-11), and 7.161.26's `OssForceAuthenticationFilter` reads
`forceP2Authentication` from a virtual repository only, for the problem [J]
[RTFACT-29198](https://jfrog.atlassian.net/browse/RTFACT-29198) reports. A remote stores the
key and its reads return it, but it changes no answer
([#1280](https://github.com/weaveplatform/artifactweave/issues/1280); the
[P2 guide](../testing/p2.md#anonymous-access-and-force-authentication)).
Maven's Force Authentication is the same switch on a Maven virtual repository. With it on,
Artifactory "will request authentication parameters from the Maven client before trying to
access this repository" ([D]
[maven-repositories](https://docs.jfrog.com/artifactory/docs/maven-repositories#force-authentication-on-virtual-maven-repositories)),
and the virtual repository settings for Maven, Gradle, Ivy and sbt say it "is relevant for
Maven virtual repositories only" ([D]
[virtual-repositories](https://docs.jfrog.com/artifactory/docs/virtual-repositories#additional-settings-for-mavengradleivysbt-virtual-repositories)).
7.161.26's `OssForceAuthenticationFilter` applies both flags in one servlet filter, in the
authentication chain, to every request under `/artifactory/<key>/` (not `api`, `ui` or
`webapp`) that carries no credentials, whatever its method or query, when `<key>` names a
virtual repository of type Maven with `forceMavenAuthentication` on or of type P2 with
`forceP2Authentication` on. It answers 401 with `WWW-Authenticate: Basic realm="Artifactory
Realm"` and `{"errors":[{"status":401,"message":"Unauthorized"}]}`, whether anonymous access
is on or off; [J] [RTFACT-30189](https://jfrog.atlassian.net/browse/RTFACT-30189) shows that
answer from 7.71.8. While anonymous access is on, the filter counts the anonymous user's
Basic credentials, Basic credentials with a blank user name, and a Bearer token that does not
verify or whose subject is anonymous as no credentials (`checkIfAuthenticationShouldBeIgnored`);
any other credential, verified or not, is left to authentication. So are the values it does not
class as Basic or Bearer (`RequestUtils.getBasicAuthorization` matches `Basic ` exactly and drops
`Og==`), an empty `Authorization` header, which `isAuthHeaderPresent` counts as present, and the
API key headers and `RT_IDN_TOKEN` cookie (`getTokenKeyValue`). artifactweave applies it the
same way, ahead of authentication and routing
([#1435](https://github.com/weaveplatform/artifactweave/issues/1435);
`itemkit.ForceAuthentication`). Two points no source settles **[I]**: a Gradle, Ivy or SBT
virtual repository stores `forceMavenAuthentication` with no effect, as the filter checks the
Maven type alone and [J] [RTFACT-29829](https://jfrog.atlassian.net/browse/RTFACT-29829), a
request for it on Gradle, was closed undone; and a forced virtual repository read through
another virtual repository is not asked, as the filter reads the key from the request's path.
The commercial build replaces the filter with `MavenForceAuthenticationFilter`, which is not
public.

## Field sets of the reads

Each read of a repository's configuration sends one of these field sets:

| Read | Caller | Fields |
|---|---|---|
| `GET /api/repositories/{key}` | an administrator | every field of 7.161.26's read model of the repository's class, whatever its package type (`pkg/repo.Full`): every stored field, with the remote password left out and sensitive header values masked (`pkg/repo.Masked`); no `environments`, no `propertySets` (except on a virtual repository) and a virtual repository's no `repositories` as `[]`; the fifteen legacy type flags ("Legacy type flags"); each field the model takes from the configuration of some package types alone, with its default for every other type whatever was stored, such as `forceNugetAuthentication`, `ddebSupported`, `calculateYumMetadata` and `terraformType`; and the model's defaults for the rest when unset, such as `signedUrlTtl` `90`, `xrayDataTtl` `90` and `blockPushingSchema1` `true` ("Common fields", "Local fields", "Remote fields", "Virtual fields"). A virtual repository's leaves out `blackedOut`, `xrayIndex`, `xrayDataTtl`, `downloadRedirect` and `cdnRedirect`, which its model does not have ([#1479](https://github.com/weaveplatform/artifactweave/issues/1479), [#1493](https://github.com/weaveplatform/artifactweave/issues/1493)) |
| `GET /api/repositories/{key}` | anyone else who can read the repository | `key`, `rclass`, `packageType`, `description`, `notes` as `""`, `repoLayoutRef`, `includesPattern` and `excludesPattern` (`pkg/repo.Public`) |
| `GET /api/v2/repositories/{key}` | as above | the same set, keeping each field only for the package types and classes 7.161.26's annotation names (`pkg/repo.Relevant`, "The v2 read and 7.161.26's annotations") |
| `GET /api/v2/repositories/batch` | as above | each named repository as `GET /api/repositories/{key}` gives it to the caller, so an administrator gets every field ([#492](https://github.com/weaveplatform/artifactweave/issues/492)) |
| `GET /api/repositories/configurations` | administrators only | each repository as the v2 read gives it to an administrator, grouped by class ([#457](https://github.com/weaveplatform/artifactweave/issues/457)) |
| `GET /api/repositories` | anyone, for the repositories they can see | `key`, `type` (the class upper case), `packageType` (the listing name, "Package type names in listings"), `url`, and `description` when it is not empty. A remote repository's `url` is its upstream URL without a user name and password written into it (`RemoteRepoConfig.processUrlCredentials` moves them out on save, and the URL's query and fragment with them; see the `url` row above), and a remote that shares its configuration also has `configuration`, the URL of `GET /api/repositories/{key}/configuration`; every other repository's `url` is its root on this server and it has no `configuration` (7.161.26's `RepositoriesResource.addRemoteRepoDetails` and `RepositoriesUtils.addNonRemoteRepoConfigDetails`; [D] [getrepositoriesbytypeandproject](https://docs.jfrog.com/artifactory/reference/getrepositoriesbytypeandproject.md) gives a project-scoped remote, which has no upstream of its own, an empty `url`) ([#1493](https://github.com/weaveplatform/artifactweave/issues/1493)) |
| `GET /api/repositories/{key}/configuration` | any caller, administrator or not, and anonymous while anonymous access is on, for a remote with `shareConfiguration` | the remote repository descriptor 7.161.26 answers with (`RepoConfigurationResource.getRemoteDescriptor`), masked as its `maskData` masks it and written as its REST `JsonProvider` writes it (`pkg/repo.Descriptor`): `"@class": "org.artifactory.descriptor.repo.HttpRepoDescriptor"` and `key` first; no username, password, proxy, local address or property sets, and no user name and password in `url`; the package type as `type`, in its `RepoType` name; `remoteRepoChecksumPolicyType` as `GEN_IF_ABSENT`, `FAIL`, `IGNORE_AND_GEN` or `PASS_THRU`; the headers as `customHttpHeader`, `[]` when none, a sensitive one's value `""` (7.x's per-header `sensitive` flag, from 7.146 and required by JFrog's Terraform provider from 7.146.0, masks to `***` in `Sensitive.maskValue` and `CustomHttpHeadersSensitiveHandler.mask`, and JFrog's YAML and configuration-JSON references say the value is "masked in API responses"; 7.161.26's `maskData` leaves header values alone, which is taken to be a defect, so the value stays `""`, by owner decision, rather than `***`, which a client writing a read back would store as the secret); `xray` (`enabled`, `dataTtl`, `xrayNotAvailableMode` `null`), `downloadRedirect`, `cdnRedirect` and `contentSynchronisation` as objects; the per-type objects `HttpRepoDescriptor.setPackageTypeConfig` builds (`nuget`, `pypi`, `vcs`, `bower`, `composer`, `cocoaPods`, `helm`, `git`, `terraform`, `hex`, `go`, `huggingFace`, `ansible`, `cargoConfig`, `externalDependencies`) for their own types; and the descriptor's defaults for what is unset, with each setting a type owns at its default for every other type. An unset string, and what artifactweave does not hold (`p2OriginalUrl`, the PyPI context paths, the Ansible `authUrl`), is left out, as the mapper leaves out a null; `gridTopologyId` is written when a link is set ([#2010](https://github.com/weaveplatform/artifactweave/issues/2010)). `RepositoriesResource` admits `ROLE_ADMIN` and `ROLE_USER` alike, so no field is held back from a caller other than an administrator; and while anonymous access is on, `RestAuthenticationFilter` gives a request without credentials `ROLE_USER` as the anonymous user, so anonymous gets the same descriptor ([#1509](https://github.com/weaveplatform/artifactweave/issues/1509)). A key that names no remote, or a remote that does not share its configuration, answers 404 to every caller, administrators included, with `{"errors":[{"status":404,"message":"Not Found"}]}`: `getRemoteDescriptor` builds the 404 with no entity, and `RestResponseFilter`, which `JerseyApplication` registers for every REST resource, gives an entity-less error the envelope with the reason phrase as its message. JFrog's published definition of the operation also lists a 403, for a caller denied the configuration, which no caller gets here: the class-level `@RolesAllowed` admits every signed-in user and, while anonymous access is on, anonymous. While it is off, a request without credentials never reaches `RestAuthenticationFilter`, whose refusal would be a 403 (`AuthorizationRestException`): the servlet `AccessFilter`, mapped to every path ahead of the Jersey servlet, finds anonymous access off, no anonymous interceptor that accepts the path (only login, ping and refresh-token requests) and `api` among `RepoFilter`'s non-UI path prefixes, so its entry point, `ArtifactoryBasicAuthenticationEntryPoint`, answers 401 with `WWW-Authenticate: Basic realm="Artifactory Realm"` and `{"errors":[{"status":401,"message":"Authentication is required"}]}`. `api/parity-baseline.json` records the missing 403 ([#1493](https://github.com/weaveplatform/artifactweave/issues/1493), [#1509](https://github.com/weaveplatform/artifactweave/issues/1509)) |

The configurations list follows JFrog's sample of a generic local repository on that endpoint,
which has the v2 read's fields and no `checksumPolicyType`, `handleReleases` or other Maven field
([D] [getallrepositoryconfigurations](https://docs.jfrog.com/artifactory/reference/getallrepositoryconfigurations.md),
updated 2026-05-28). The sample also has `signedUrlTtl`, which artifactweave sends as `90` when it was never set
("Common fields"), and `xrayDataTtl` and a `projectKey`, which it sends only when they are set. The batch read's sample, two Docker local
repositories, has only `key`, `packageType`, `description`, `notes`, `includesPattern`,
`excludesPattern` and `rclass`, but the same page says the read returns a "full repository
configuration object" for each name and that an administrator receives the "complete
repository configuration", other callers "only partial configuration data"
([D] [getbatchofrepositoriesbyname](https://docs.jfrog.com/artifactory/reference/getbatchofrepositoriesbyname.md),
updated 2026-05-28). The sample is the shortened form JFrog's single read also uses: its
`localDocker` sample, labelled "full configuration", has the same seven fields
([D] [getrepositoryconfiguration](https://docs.jfrog.com/artifactory/reference/getrepositoryconfiguration.md)).
So an administrator's batch read sends every field, and no JFrog client reads it: jfrog-client-go
and the JFrog CLI use the batch path only to create and update, and the Terraform provider not
at all ([S] jfrog-client-go `artifactory/services/createandupdatemultiplerepo.go`;
jfrog-cli-artifactory `artifactory/commands/repository`) ([#492](https://github.com/weaveplatform/artifactweave/issues/492)).
Whether each entry carries the v1 read's fields or the v2 read's, which drops other package
types' fields, is **[I]**.

### The v2 read and 7.161.26's annotations

7.x's v2 read and configurations list write a field only when the class that holds it marks it
`@IncludeTypeSpecific` for the repository's package type and class (`TypeSpecificFilter`,
which a `@Provider` in 7.161.26's `web/rest` installs; the repositories handlers that call
it are closed source, so that these reads use it is **[I]**). `pkg/repo.Relevant` keeps each
field under the rules of its annotations on `RepositoryConfigurationBase`,
`LocalRepositoryConfigurationImpl`, `HttpRepositoryConfigurationImpl`,
`VirtualRepositoryConfigurationImpl` and `FederatedRepositoryConfigurationImpl`, one rule per
annotation (`pkg/repo` `v2Fields`, [#1494](https://github.com/weaveplatform/artifactweave/issues/1494)). JFrog's samples of a generic local
repository's v2 read and configurations list entry have the fields these rules keep. A field
the model marks for every type and class (`key`, `rclass`, `packageType`, `description`,
`notes`, the patterns, `repoLayoutRef`, `signedUrlTtl`, `projectKey`, `environments`) is kept
for every repository, and a remote's own fields for every remote unless an annotation names
some types. The legacy type flags, which the model does not mark, are never kept. Among the
rules:
- `checksumPolicyType`, `handleReleases` and `handleSnapshots` for the Maven family alone, so
  not for npm, though a local or federated npm repository applies the checksum policy
  ("Per-ecosystem summary").
- `maxUniqueSnapshots` for local and federated Maven family and NuGet repositories and for
  Maven and VCS remotes; `forceMavenAuthentication` for a Maven virtual repository.
- `enableTokenAuthentication` for Docker, OCI and Helm OCI remotes; `primaryKeyPairRef` and
  `secondaryKeyPairRef` for Alpine, RPM, Debian and Opkg; `keyPair` for Maven family and P2
  virtual repositories; `useNamespaces` for Helm virtual repositories.
- `externalDependenciesEnabled` and `externalDependenciesPatterns` for the remotes and
  virtual repositories of the types each annotation names, `externalDependenciesRemoteRepo`
  for Bower, Go and npm virtual repositories, and `virtualRetrievalCachePeriodSecs` for
  Chef, Conda, CRAN, Conan, Debian, Helm, npm and RPM virtual repositories.
- `propagateQueryParams` and `retrieveSha256FromServer` for every remote; the VCS fields for
  VCS, Bower, Go, CocoaPods and Composer remotes; `terraformType` for Terraform and
  `encryptStates` for Terraform backend; `forceMetadataNameVersion` and
  `forceNonDuplicateChart` for local Helm repositories, without federated.
- `blackedOut`, `xrayIndex`, `xrayDataTtl`, `propertySets`, `priorityResolution`,
  `downloadRedirect` and `proxy` for local, remote and federated repositories, and
  `cdnRedirect` for local and federated ones.

`p2ChildOrigins` has no 7.x counterpart and is kept where it acts, on a P2 repository. Some
fields artifactweave acts on are left out of the v2 read with the annotation: a virtual RPM
repository's `yumRootDepth`; `primaryKeyPairRef` on npm, Terraform, Nix and Hex
repositories, which sign with it; and `keyPair` on Alpine, Debian, RPM, Opkg and Hex virtual
repositories. That 7.x's v2 read leaves each out is **[I]** until a 7.x capture settles it
([#216](https://github.com/weaveplatform/artifactweave/issues/216)). No JFrog client reads
these two endpoints: jfrog-client-go and the Terraform provider read the v1 read only.

## Artifactory 7.x check

Checked against Artifactory 7.161.32 on 2026-10-17 ([#341](https://github.com/weaveplatform/artifactweave/issues/341)), and audited against KB, Jira and client sources on 2026-10-18 ([#378](https://github.com/weaveplatform/artifactweave/issues/378)).

**Sources.** JFrog's current documentation, read on 2026-10-17 (the pages named below), and the Artifactory release notes: self-managed 7.84.3 to 7.161.32 ([self-managed releases](https://docs.jfrog.com/releases/docs/artifactory-self-managed-releases)), SaaS 7.80.0 to 7.174.0 ([SaaS releases](https://docs.jfrog.com/releases/docs/artifactory-saas-releases)), the [known issues](https://docs.jfrog.com/releases/docs/artifactory-known-issues) and the [deprecations](https://docs.jfrog.com/releases/docs/artifactory-deprecations). JFrog no longer publishes the notes for 7.0 to 7.83 (the [end-of-life page](https://docs.jfrog.com/releases/docs/artifactory-end-of-life) keeps only their dates), so a change in that range shows only through the current documentation. The pages read again are [local-repositories](https://docs.jfrog.com/artifactory/docs/local-repositories.md), [remote-repositories](https://docs.jfrog.com/artifactory/docs/remote-repositories.md),
[virtual-repositories](https://docs.jfrog.com/artifactory/docs/virtual-repositories.md), [repository-layouts](https://docs.jfrog.com/artifactory/docs/repository-layouts.md), [createrepository](https://docs.jfrog.com/artifactory/reference/createrepository.md) and
[getrepositoryconfiguration](https://docs.jfrog.com/artifactory/reference/getrepositoryconfiguration.md).

**Sources of the audit.** JFrog's public Jira, read through its REST API; terraform-provider-artifactory 12.11.14, terraform-provider-shared and jfrog-client-go; and the documentation pages cited in the sections above. A KB search found no article on repository configuration.

**Confirmed for 7.x:**
- `includesPattern` defaults to everything when a create request leaves it out. An empty
  string was stored instead until [7.117.5](https://docs.jfrog.com/releases/docs/artifactory-self-managed-releases#artifactory-71175-self-managed) (RTDEV-55298).
- `listRemoteFolderItems` defaults to `false`: remote folder listing has been off by default
  since [7.98.7](https://docs.jfrog.com/releases/docs/artifactory-self-managed-releases#artifactory-7987-self-managed).
- The Maven settings and their defaults ([research 27 section 13](27-maven.md#13-artifactory-7x-check)).
- `primaryKeyPairRef` and `secondaryKeyPairRef` in the create and get definitions.
- `GET /api/repositories` lists `packageType` as the `RepoType` name, such as `Generic`,
  `Maven`, `Alpine` and `YUM` for rpm ("Package type names in listings").
- Reads send an empty `description` and `notes` as `""`, and an administrator's read sends
  no `propertySets` as `[]` ("Common fields").
- The v2 read of a generic local repository has no `checksumPolicyType` and no
  `forceMetadataNameVersion` ([D] [getrepositoryconfigurationv2](https://docs.jfrog.com/artifactory/reference/getrepositoryconfigurationv2.md),
  sample `genericLocalV2`; the [getallrepositoryconfigurations](https://docs.jfrog.com/artifactory/reference/getallrepositoryconfigurations.md)
  sample of a generic local repository has no `checksumPolicyType` either). `pkg/repo.Relevant`
  keeps `checksumPolicyType` for the Maven family and `forceMetadataNameVersion` for a local
  Helm repository, as 7.161.26's annotations do ([#1494](https://github.com/weaveplatform/artifactweave/issues/1494)).

**Changed or added in 7.x:**
- **A key may start with a digit** from 7.53.1 (RTFACT-27514), though the class pages still
  forbid it ("Key rules").
- **Signing key pairs** also sign npm packages (ECDSA), as the row above now says.
- **Bundled layouts.** The 7.x layout page lists Cargo and npm Test among the default
  layouts. `cargo-default` is bundled now ([#354](https://github.com/weaveplatform/artifactweave/issues/354));
  "npm Test" is not a bundled layout ("Bundled definitions").
- **npm strict layout.** "Enforce strict layout" is an npm setting on the Basic tab, but no
  repository JSON field for it is documented (DV-041,
  [research 25 section 6](25-npm.md#6-strict-layout)).
- **Global excludes.** `artifactory.repo.includeExclude.globalExcludes` ([7.90.5](https://docs.jfrog.com/releases/docs/artifactory-self-managed-releases#artifactory-7905-self-managed)) adds
  system-wide exclude patterns. artifactweave currently has no equivalent. P28 owns
  the setting and the effective package policy (#1904); lack of a known
  client setter does not exclude the setting.
- **Repository API changes** that research 02 covers: filters on Get All Repository
  Configurations ([7.125.4](https://docs.jfrog.com/releases/docs/artifactory-self-managed-releases#artifactory-71254-self-managed)) and batch updates ([7.104.5](https://docs.jfrog.com/releases/docs/artifactory-self-managed-releases#artifactory-71045-self-managed)).
- **Local and virtual Bazel Modules repositories** from [SaaS 7.173.4](https://docs.jfrog.com/releases/docs/artifactory-saas-releases#artifactory-71734-saas),
  found by #396 after the audit; no self-managed release up to 7.161.32 lists them ("Package
  types").

Settled since the audit:
- Each class accepts every package type that a 7.x source offers for it: the JSON page, the provider's default layout map, a release note or the type's own page. That adds remote `bazelmodules`, virtual `cocoapods`, `opkg` and `p2`, federated `swift`, and `hex`, `nix`, `machinelearning`, `aieditorextensions` and `jetbrainsplugins` on their classes, all stored and echoed with no package handler ("Package types"; [S] provider map, [D] release notes 7.104.5, 7.111.4, 7.146.7 and SaaS 7.173.4) ([#396](https://github.com/weaveplatform/artifactweave/issues/396)).
- A federated repository accepts `terraformType` ([S] provider 12.11.14 [`resource_artifactory_federated_terraform_repository.go`](https://github.com/jfrog/terraform-provider-artifactory/blob/v12.11.14/pkg/artifactory/resource/repository/federated/resource_artifactory_federated_terraform_repository.go)); a remote or virtual one still answers 400 ([#396](https://github.com/weaveplatform/artifactweave/issues/396)).
- Remote `listRemoteFolderItems` is read in the documented string spelling `"false"` as well as a boolean, and written as a boolean ([D] configuration-json-files; "Typing traps", DV-027) ([#396](https://github.com/weaveplatform/artifactweave/issues/396)).
- `pkg/repo` keeps `curated`, `passThrough`, `propagateQueryParams`, `retrieveSha256FromServer`, `cargoAnonymousAccess`, `cargoInternalIndex`, `yumGroupFileNames`, `ddebSupported`, `enableConanSupport`, `p2Urls`, `podsSpecsRepoUrl` and `hexPublicKey`, which the clients send and read back ([S], "Keys known only from the Terraform provider"), so a plan that sets one converges ([#396](https://github.com/weaveplatform/artifactweave/issues/396)).
- `bowerRegistryUrl`, `gitRegistryUrl`, `composerRegistryUrl`, `terraformRegistryUrl` and `terraformProvidersUrl` take the defaults in "Remote fields" on remotes of their type ([D] configuration-json-files; [S] provider remote Terraform resource) ([#396](https://github.com/weaveplatform/artifactweave/issues/396)).
- `retrievalCachePeriodSecs` is at least 30 seconds on a remote repository other than a smart remote, and at least 14,400 on a NuGet remote of chocolatey.org ([D] [remote-repositories](https://docs.jfrog.com/artifactory/docs/remote-repositories.md); [D] [SaaS 7.173.4](https://docs.jfrog.com/releases/docs/artifactory-saas-releases#artifactory-71734-saas), SaaS 7.144.2 and 7.153.2, self-managed 7.161.15) ([#396](https://github.com/weaveplatform/artifactweave/issues/396)).
- A repository created without `repoLayoutRef` gets `sbt-default` for sbt, `ivy-default` for Ivy and `maven-2-default` for every other type ("Common fields") ([#396](https://github.com/weaveplatform/artifactweave/issues/396)).
- `GET /api/repositories/configurations` lists each repository with the v2 read's fields for its package type, so a generic local repository has no `checksumPolicyType` or `handleReleases`, as JFrog's sample shows ([D] [getallrepositoryconfigurations](https://docs.jfrog.com/artifactory/reference/getallrepositoryconfigurations.md)). The v2 read of a NuGet repository keeps `maxUniqueSnapshots`, and that of a local or federated npm repository `checksumPolicyType`, `handleReleases` and `handleSnapshots` **[I]** ("Per-ecosystem summary", "Field sets of the reads") ([#457](https://github.com/weaveplatform/artifactweave/issues/457)).
- `repositories` is optional: a virtual repository may have no members, sent as an absent or an empty list, and it still takes updates after its last member is deleted. The evidence is [D] [configuration-json-files](https://docs.jfrog.com/integrations/docs/configuration-json-files.md), which marks `repositories` optional; [S] provider 12.11.14 [`virtual.go`](https://github.com/jfrog/terraform-provider-artifactory/blob/v12.11.14/pkg/artifactory/resource/repository/virtual/virtual.go), which makes it optional with a default of `[]` and leaves it out of the request when it is empty (`omitempty`), and whose `TestAccVirtualRepository_basic` creates a virtual repository with `repositories = []` against live Artifactory and checks that `repositories.#` is 0; and [J] [RTFACT-12840](https://jfrog.atlassian.net/rest/api/2/issue/RTFACT-12840) and [RTFACT-14101](https://jfrog.atlassian.net/rest/api/2/issue/RTFACT-14101), virtual repositories without members in 4.13 and 5.2. The create page's OpenAPI lists `repositories` as required, which the provider's empty list contradicts. A read lists no members as `[]`: the provider reads an absent key as null against its `[]` default **[I]**. A save that sets `defaultDeploymentRepo` must name a member, so a virtual repository without members has none. It answers as an empty repository: downloads find nothing, listings and searches are empty, and a deploy answers 405 for want of a deployment repository ([#394](https://github.com/weaveplatform/artifactweave/issues/394)).
- From [7.133.3](https://docs.jfrog.com/releases/docs/artifactory-self-managed-releases#artifactory-71333-self-managed) (SaaS 7.126.0, RTDEV-62756) the repositories API refuses a member, local, remote or virtual, whose package type does not match a non-generic virtual repository's. A generic virtual repository aggregates any type ([D] [virtual-repositories](https://docs.jfrog.com/artifactory/docs/virtual-repositories.md), "Generic Virtual Repositories"), and Helm and Helm OCI do not mix ([D] [kubernetes-helm-chart-repositories](https://docs.jfrog.com/artifactory/docs/kubernetes-helm-chart-repositories.md), "Repository Compatibility"). Maven, Gradle, Ivy, SBT and P2 count as one type, and so do OCI and Helm OCI: [S] 7.161.26's `VirtualRepoConfigChangeInterceptor` checks `RepoType.MAVEN_GROUP` and `isHelmOciGroup`, superseding the 6.20 editor this bullet first cited. A P2 virtual repository also takes a local Generic member ([D] [p2-repositories](https://docs.jfrog.com/artifactory/docs/p2-repositories.md)). artifactweave refuses a mismatch with 400 on create, update, both batch operations and the configuration descriptor, when the save changes the members or the default deployment repository, with the interceptor's message, `Virtual repository '<key>' has package type '<V>' but includes non-matching repository '<m>' with package type '<M>'`, which names the types as `RepoType` does (`Npm`, `HelmOCI`). The interceptor runs on every save, so the write paths beyond the create API follow it; its rules for missing references and the default deployment repository are in [decision 0008, R11](decisions/0008-virtual-repositories.md#r11-package-types) ([#394](https://github.com/weaveplatform/artifactweave/issues/394), [#1532](https://github.com/weaveplatform/artifactweave/issues/1532)).
- A key follows the rules in "Key rules": a length for each class (64, 58 for remote, 63 for Docker, OCI and Helm OCI local and federated), none of the documented or provider-refused characters, no reserved name or prefix in any case, no `-cache` suffix, and lower case without `_` for Docker, OCI and Helm OCI. The evidence is [D] [repository-management-overview](https://docs.jfrog.com/artifactory/docs/repository-management-overview.md) and [S] terraform-provider-shared [`repo_key.go`](https://github.com/jfrog/terraform-provider-shared/blob/adad42471470/validator/fw/string/repo_key.go). artifactweave refuses a key that breaks them with 400 on create, batch create and the configuration descriptor, and accepts a leading digit, as 7.x has since 7.53.1 ([#395](https://github.com/weaveplatform/artifactweave/issues/395)).
- An update never changes a key. A body `key` that differs from the stored key, letter case included, answers the key mismatch's 400 on the repositories API for every package type; the batch update finds a repository only by its key as stored, and the descriptor refuses an entry `key` that differs from the entry's name. The seeded `artifactory-build-info` repository takes updates on every write path and keeps its package type `buildinfo`, which no other local repository may have. 7.x documents neither: its delete pages refuse only the build-info repository's deletion ([#397](https://github.com/weaveplatform/artifactweave/issues/397)), which suggests it is otherwise managed like a local repository **[I]** ([#472](https://github.com/weaveplatform/artifactweave/issues/472)).
- The support bundle repository's key is `jfrog-support-bundle`, singular, as the reserved names list spells it ([D] [repository-management-overview](https://docs.jfrog.com/artifactory/docs/repository-management-overview.md)) and as 7.x's own log lines quoted in its Jira do ([J] [RTFACT-22258](https://jfrog.atlassian.net/rest/api/2/issue/RTFACT-22258), [RTFACT-21053](https://jfrog.atlassian.net/rest/api/2/issue/RTFACT-21053), [RTFACT-20834](https://jfrog.atlassian.net/rest/api/2/issue/RTFACT-20834)). A delete of it, in any case, answers 400. The [deleterepository](https://docs.jfrog.com/artifactory/reference/deleterepository.md) page's example names it `JFrog-Support-Bundles` instead, which is on [#216](https://github.com/weaveplatform/artifactweave/issues/216) ([#472](https://github.com/weaveplatform/artifactweave/issues/472)).
- An update whose `rclass` or `packageType` differs from the stored value only in case keeps the stored value in its own spelling, on the repositories API, the batch update and the descriptor; any other value still answers 400. 6.20 reads a package type without regard to case (`RepoType.fromType`), and no 7.x source shows a refusal **[I]** ("Key rules", [#492](https://github.com/weaveplatform/artifactweave/issues/492)).
- An administrator's `GET /api/v2/repositories/batch` sends each repository's full configuration, as the page's text says; its sample is shortened as the single read's "full configuration" sample is, and no JFrog client reads the batch ([D] [getbatchofrepositoriesbyname](https://docs.jfrog.com/artifactory/reference/getbatchofrepositoriesbyname.md), "Field sets of the reads", [#492](https://github.com/weaveplatform/artifactweave/issues/492)).
- An administrator's v1 read carries the fifteen legacy type flags, true only for the
  repository's own type, and every class's `forceNugetAuthentication`,
  `forceP2Authentication`, `forceConanAuthentication`, `ddebSupported` and
  `debianTrivialLayout`, `false` unless the repository's own type sets them, and
  `signedUrlTtl`, `90` when unset; a create without `packageType` takes its type from the
  legacy flags ("Legacy type flags", "Field sets of the reads"; [J] RTFACT-29415,
  RTFACT-30672, RTFACT-31100; [S] 7.161.26 `RepositoryConfigurationBase`) ([#1479](https://github.com/weaveplatform/artifactweave/issues/1479)).
- `releasebundles` is accepted on local and federated repositories, as the provider's map offers it, and stored and echoed with no package handler; remote and virtual repositories refuse it ([S] provider 12.11.14 `default_repo_layout_map.go`, "Package types", [#492](https://github.com/weaveplatform/artifactweave/issues/492)).

**Unconfirmed for 7.x:**
- The bundled layouts ("Bundled definitions"): JFrog's documentation publishes only their
  names. Their patterns come from JFrog's 7.38.8 export and the exported 7.x descriptors,
  and whether 7.161 ships the same, and how its parser reads the Terraform, Swift and
  Ansible layouts' tokens, is on [#216](https://github.com/weaveplatform/artifactweave/issues/216).
- 6.20's default for `snapshotVersionBehavior` and `suppressPomConsistencyChecks`, which the
  table notes.
- The listing names marked [I] in "Package type names in listings", and that the list uses
  the names the metrics capture shows: the list itself is seen only with `Generic`, `Maven`
  and `Alpine` ([#216](https://github.com/weaveplatform/artifactweave/issues/216)).
- From #472, on [#216](https://github.com/weaveplatform/artifactweave/issues/216): that 7.x
  lets the build-info repository be updated through the repositories API and the descriptor;
  what 7.x answers to an update whose body key differs from the path's only in case; and the
  support bundle key, which the delete page's example spells `JFrog-Support-Bundles`.
- From #457 and #1494, on [#216](https://github.com/weaveplatform/artifactweave/issues/216):
  that a local or federated npm repository's v2 read leaves out `checksumPolicyType`,
  `handleReleases` and `handleSnapshots`, as the annotations say, though the repository
  applies the first.
- From #492, on [#216](https://github.com/weaveplatform/artifactweave/issues/216): what 7.x
  answers to an update whose `rclass` or `packageType` differs from the stored value only in
  case; whether the batch read's entries carry the v1 or the v2 read's fields ("Field sets of
  the reads"); and whether 7.x requires a `releasebundles` key to end in `release-bundles-v2`,
  as the provider does, or refuses deploys to such a repository before release bundles store
  their content in it ("Package types").
- From #1479, on [#216](https://github.com/weaveplatform/artifactweave/issues/216): that a
  virtual repository's v1 read carries the legacy type flags and the force and Debian flags,
  as its model does; that the v2 read, the batch read and the configurations list are
  written through `TypeSpecificFilter`; what 7.x answers to a create whose only legacy flag
  is `enableDistRepoSupport`; and the fields "The v2 read and 7.161.26's annotations" lists
  as left out though artifactweave acts on them.
- From #1493, on [#216](https://github.com/weaveplatform/artifactweave/issues/216): that a
  remote, virtual or federated repository's v1 read carries every field of its model, as the
  local dumps show for a local one; that it writes `mlRepoLayout`; `cargoInternalIndex` as
  `true` when unset, where the Maven local read of 7.104.10 gave `false`; what the read of a
  remote with a password sends; the model fields artifactweave does not hold
  (`gitLabResolveSubgroups`, `podsForceModifyIndex`, `authUrl` and the other types' registry
  URLs on a remote, `vcsType` on remotes of other types,
  `federationOnGrid`); and, in the shared remote configuration, what 7.161.26's source
  leaves to serialisation details or stored state: the field order, which follows Jackson's
  property collector as read; the names `customHttpHeader` and `pattern`, the inner
  `@XmlElement` names of the wrapped lists; `xrayNotAvailableMode` written as `null`; whether
  a remote created through the REST API holds `""` or nothing for an unset `description`,
  `notes`, `excludesPattern` and the other strings, which decides whether 7.x writes them;
  whether such a remote has the `xray`, `cdnRedirect` and `contentSynchronisation` objects
  and, on the types that build it, `externalDependencies`; `cargoInternalIndex` `true` when
  unset; `hexRepositoryUrl` at its default and `hexPublicKey` left out when unset. Whether a
  sensitive header's value is masked there is settled from source: 7.161.26's `maskData`
  sends it as stored, which artifactweave takes to be a defect and answers `""` (the
  `GET /api/repositories/{key}/configuration` row). Whether the administrator read writes
  `***` or leaves the value out stays open: that read is closed code.
- The v2 read's other fields per package type. The `genericLocalV2` sample also lacks
  `priorityResolution` and `environments`, which artifactweave's v2 read still sends for
  every type: the sample may predate both fields, and the configurations sample of the same
  kind of repository sends them [I] ([#216](https://github.com/weaveplatform/artifactweave/issues/216)).
- Whether a read by anyone but an administrator shows the stored `notes`. The samples whose
  shape looks like that partial read show `"notes": ""`, as artifactweave always does for
  such a reader [I] ([#216](https://github.com/weaveplatform/artifactweave/issues/216)).
- Where the YAML keys `remoteRepoLayout`, `primaryKeyPairDescriptor` and
  `cocoaPods.specRepoProvider` land, and whether `null` is accepted on a field with a fixed
  set of values ("JSON and YAML name differences"), on #216.
- From #396, on [#216](https://github.com/weaveplatform/artifactweave/issues/216): federated
  `bazelmodules`, which only the JSON page offers; the listing names `Hex`, `Nix`,
  `AIEditorExtensions` and `JetBrainsPlugins`; `ivy-default` as Ivy's create layout; that the
  bower, cargo and composer upstream defaults apply to their own type only; and, for the
  `retrievalCachePeriodSecs` minimum, whether self-managed enforces the 30, the 400 message,
  which chocolatey.org hosts count, and whether an update that leaves a shorter stored period
  alone is refused ("Remote fields").
- Parts of the key rules, on [#216](https://github.com/weaveplatform/artifactweave/issues/216):
  the 400 messages and the order of the checks, which no 7.x page documents; whether 7.x
  compares the reserved names and prefixes without case, and refuses tabs and other white
  space as spaces; whether a Docker, OCI or Helm OCI virtual key may have 64 characters,
  which the overview's table allows and the Docker page's 63-character "hard limit" does
  not; whether the length counts characters or bytes; and whether a leading digit is
  accepted, which 7.53.1's release note allows and the class pages forbid.

The [Smart Remote implementation](../implementation/smart-remote.md) now gives
`contentSynchronisation`, `synchronizeProperties` and `shareConfiguration` observable
runtime behavior. The shared configuration view requires a valid user per the current
[deprecated API inventory](https://docs.jfrog.com/integrations/docs/deprecated-jfrog-apis),
and while anonymous access is on the anonymous user is one: 7.161.26's
`RestAuthenticationFilter` gives it `ROLE_USER`, so it reads the same masked descriptor
([#1509](https://github.com/weaveplatform/artifactweave/issues/1509)). Initial/TTL
ownership, durable statistics uncertainty, source absence and exact current-wire capture
obligations are documented there.
