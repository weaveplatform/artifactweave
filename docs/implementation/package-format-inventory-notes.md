# Package format inventory notes

Reviewed 2026-10-24 against the current published Artifactory 7.x guides. The
exact live target build is still an [oracle question](https://github.com/weaveplatform/artifactweave/issues/216).
The [machine-readable inventory](package-format-inventory.json) records the
classes currently accepted by `internal/artifacts/api/repo`, the client and required operations,
the route owner, metadata, lifecycle, native evidence or gap owner. The
[generated matrix](package-format-matrix.md) is the review surface.

## What the class letters mean

L, R and V are local, remote and virtual, as in JFrog's
[package-client class table](https://docs.jfrog.com/artifactory/docs/repository-support-for-package-clients).
F is federated. The table does not cover F. A configured F repository can be
accepted by the API while the format's one-node client behavior remains a gap;
cross-peer convergence belongs to P13. Native completion requires a fresh client
on each approved class, not just a successful repository create or a generic
file upload. A source document without a fixed release number is dated here and
must be rechecked against the target build before changing a class boundary.

The 45 guide-catalog types plus four accepted types without a dedicated guide
page (`generic`, `ivy`, `helmoci`, `releasebundles`) make 49 registered types.
Terraform registry and backend are separate rows even though they share a
guide. The 28 `p9c` rows are the accelerated work; each changes from `gap` to
`native` when its client evidence lands. `releasebundles` v1
signing, storage and distribution are delivered in P15; P24 owns its client
recipe, its per-class proof and the v2 workflows. The per-type virtual column now identifies the delivered P10 mechanism and separately anchored client/server evidence; it makes no P13 peer-convergence claim.

The [connection recipe index](../client-recipes/index.md) narrows each action to
its retained native-client evidence. Registered classes remain distinct from the virtual client/server scenarios now linked by the matrix and from qualified one-node/federated recipes.
The recipe's limits name those remaining checks. UX-01 adds direct Ivy, Gradle
and sbt client evidence in place of the earlier Maven-wire references; NIM's
client is explicitly the metadata REST flow plus a paired `crane` image pull,
not an untested NGC CLI invocation.

## Published source differences to resolve against a live target

| Type | Current class table | Current format guide | Registered configuration | P9c boundary |
| --- | --- | --- | --- | --- |
| Bazel Modules | R only | [L/R/V](https://docs.jfrog.com/artifactory/docs/bazel-modules-repositories) | L/R/V/F | #772 has controlled Bazel 9.3.1 build proof for L/R/V and one-node F; #216 still owns comparison with a chosen live Artifactory build. Do not infer native V from the table or F from either guide. |
| Opkg | L/R; V marked no | [L/R/V](https://docs.jfrog.com/artifactory/docs/opkg-repositories) | L/R/V/F | [Native client evidence](../../test/acceptance/features/opkg.feature) covers L/R/V and one-node F; #216 still owns the target Artifactory version observation. Do not label V unsupported solely from the table. |
| Conda | L/R/V | [L/R/V and optional CEP-16 sharding](https://docs.jfrog.com/artifactory/docs/conda-repositories) | L/R/V/F | [Native client evidence](../../test/acceptance/features/conda.feature) covers standard JSON/Zstandard channel metadata, legacy and modern packages on L/R/V and one-node F. [Opt-in CEP-16 shards](../operations/conda.md#cep-16-sharded-repodata) add L/R/V/F native proof with explicit sharding, successful shard-request assertions and no classic fallback (micromamba 2.10.0; guide checked 2026-10-28, self-managed 7.161.15+). |
| Agent Packages | L only | [format guide](https://docs.jfrog.com/artifactory/docs/agent-packages-repositories) | L/F | #216 checks whether F is accepted by the chosen target build; existing P9b evidence is local. |
| Machine Learning | Not in the package-client table | [Guide says ML is a repository structure, not a package type](https://docs.jfrog.com/artifactory/docs/machine-learning-repositories) | L/F under `machinelearning` | [Native FrogML L/F proof](../../test/acceptance/features/machinelearning.feature) uses the current staged model/manifest API. The existing `machinelearning` configuration name represents this structure; [the recipe](../operations/machinelearning.md) records the SDK wire contract. #216 retains live target-build equivalence; no new package-manager type or R/V support is inferred. |

The source table and individual guides conflict for Bazel and Opkg, so the
matrix shows the current registered class union. Opkg's native client result
is recorded in its acceptance feature. The target Artifactory version remains
an oracle question under #216. A target build that rejects an extra class
should narrow `internal/artifacts/api/repo` and update this inventory in the same PR.

Hex is L/R/V in its current guide and the class table, and F under
Artifactory's federation rule, which excludes only Terraform Backend
([research 40 section 4](../research/40-federated-repositories-7x.md#4-package-types),
#2577). The native client recipe is in [the Hex guide](hex-client.md). A
federated Hex repository is served as a local one on each instance.

The [JetBrains plugin guide](https://docs.jfrog.com/artifactory/docs/jetbrains-plugins-repositories)
and [AI editor extension guide](https://docs.jfrog.com/artifactory/docs/ai-editor-extension-repositories)
describe remote, read-only marketplace proxies whose IDE gallery calls are
anonymous. [JetBrains native support](jetbrains-plugins.md) uses an explicit
anonymous read grant and a pinned real IDE; #775 owns the corresponding AI
editor extension client matrix.

## Ownership and architecture

- [Decision 0003](../research/decisions/0003-repository-model.md) owns
  repository class and type validation; [decision 0032](../research/decisions/0032-package-format-handlers.md)
  owns admission, metadata, reindex and protocol routing.
- [Decision 0007](../research/decisions/0007-remote-repositories.md) and the
  P9 source/cache work own upstream transport, failure and refresh behavior.
- [Decision 0008](../research/decisions/0008-virtual-repositories.md) owns
  ordered member selection and denied-member handling; each P9c format owns
  its native virtual representation.
- [Decision 0010](../research/decisions/0010-retention-trash-and-gc.md) and
  [decision 0018](../research/decisions/0018-package-index.md) govern item
  lifecycle and indexed package metadata. [Decision 0015](../research/decisions/0015-testing-and-acceptance.md)
  requires real-client proof.

The CI command `go run ./tools/formatinventory -check` checks every registered
type and class against the inventory, requires an owner and per-class operation
entry for each gap, verifies route-owner and evidence files, and compares the
generated matrix. The capability inventory states delivery per pair in
[`capability-inventory/formats.json`](capability-inventory/formats.json): one
row for each registered type and class, delivered only on a scenario or
`TestAcc` test in which the native client uses a repository of that class, and
otherwise citing a gap. `go run ./tools/capabilityinventory -check` holds those
rows to this inventory and its recipes with rules F1 to F5 of the
[schema reference](capability-inventory/README.md#format-and-class-pairs).


## Chef native evidence (2026-10-28)

Chef's approved L/R/V/F inventory now has current Knife 19.0.134, Chef 19.4.46
and knife-art 1.0.2 proof. The [Chef guide](../testing/chef.md) records the JFrog
and Supermarket contracts, connection recipe, bounded cookbook admission,
source-policy restrictions and fresh install evidence, including remote refresh
and offline operation and dependencies across ordered virtual members.

## P10 virtual evidence (2026-11-18)

No registered class boundary changed in this documentation update. Of 49 types,
37 accept virtual configuration:29 merge protocol metadata,5 use item routes
(Generic and Maven-family files), and 3 use first-holder reads (Git LFS, Hub and
Nix). The other 12 do not accept V. A mechanism is independent of qualification:
`virtual_evidence.kind=client` names a retained native-client acceptance scenario,
while `server` proves only protocol behavior. A Go `TestAcc` client scenario is
valid evidence too; Conan, Bazel and Swift clients are not silently replaced by
HTTP-only Gherkin scenarios. The generator validates each named scenario/test
anchor and the mechanism/class relationship. The [virtual guide](../operations/virtual-repositories.md)
records family limits and existing #216 inference entries. The [qualification ledger](../testing/phase10-signoff.md) records P10 qualification on merged main.

Deviation reconciliation against pre-P10 main `f79170f6e`: DV-202 was added for
fixed browser/content-disposition system-property defaults; DV-057 was amended
with the policy-first virtual-member exception. No entry was removed. DV-153's
old remote/virtual listing 405 claim is corrected here because those listing
operations are now served; its registry-envelope deviation remains.
