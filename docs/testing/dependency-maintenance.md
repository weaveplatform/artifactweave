# Dependency references

Change a dependency's canonical pin, then run `make deps-sync`. This updates
current client labels, both client inventories, secondary Dockerfile version
references, generated recipes and their evidence fingerprints in one operation.
CI runs the same drift checks for every profile, including documentation changes.

Dependabot PRs receive the companion commit automatically after their first
Quality gate finishes, including when stale references made that gate fail.
The repository App commits the generated changes to the dependency branch,
triggering a new gate. Auto-merge checks the new head's result. Acceptance client
updates still require an eligible review and manual merge. The three scheduled
jobs in `deps-refresh.yml` run the generator before opening their PRs: the Go
refresh, the JFrog provider refresh and `hex-image`. Dependabot ignores
`hexpm/elixir`, so `hex-image` is the only job that moves the Hex client image.
It raises its PR on `deps/hex-image`, which `auto-merge.yml` never merges.

`dependency-references.yml` also reconciles the current default branch after
every push, including dependency merges. It regenerates from the merged tree
and opens an App-authored `deps/references/<base-sha>` repair PR only when a
declared output is stale. Manual dispatch provides recovery. The auto-merge
workflow calls this reconciliation after its merge step too, covering workflow
dependency merges made with `GITHUB_TOKEN`, which suppresses push workflows.
The App-created repair triggers CI and follows the existing review and merge
rules; it does not push directly to protected main or bypass approval. Main
can report drift until that repair merges. There is no manual regeneration step.
The half-hour recovery run also merges generated repair PRs whose current head
has a successful Quality gate and required approval, even if approval arrived
after CI. Native-client-file changes retain their manual merge policy.

The same workflow refreshes eligible open dependency PRs against current main.
It merges Git objects without checking out or executing PR code, then regenerates
references from the combined inputs. Conflicts in fully generated guides,
inventories and the evidence lock are regenerated automatically. A catalog
recipe's `client` label is also regenerated when both branches changed that
label independently and every other field matches their single common
ancestor. Recipe conflicts involving authored changes, ambiguous or malformed
recipe data, and conflicts in Dockerfiles or native tests require review. The
App push starts CI on the refreshed branch.
The checkout retains full Git ancestry. Workflow files carried unchanged from
either branch are supported; a new combined workflow blob needs Workflows write
permission and is left for review unless the opt-in below is enabled. A blocked
PR is reported without preventing other branch refreshes or approved repair
merges. CI status inspection uses the workflow's read-only checks/status token;
publication and merges use the App token.

To automate newly combined workflow files too (including concurrent action
updates), grant the repository App **Workflows: read and write**, approve that
permission on its installation, then set the repository Actions variable
`DEPENDENCY_WORKFLOW_WRITE=true`. The workflow requests this permission only
when enabled. Existing installations keep their current boundary and report
the affected PR instead of repeatedly attempting an unauthorized push. This is
a one-time App setup change, not a per-update lock regeneration step.

## Sources and outputs

[The catalog](../../tools/depsync/catalog.json) connects each reference to a
canonical pin in a Dockerfile, client setup action, workflow, Go directive or
deployment tool script. It contains selectors and label templates, not another
copy of the version numbers. The two inventory templates live beside it.

- Docker `FROM` references supply the image tag and digest. Explicit install
  commands or download URLs supply separately installed client versions. Eclipse
  uses the complete release directory (version and build timestamp) as its
  canonical artifact identity; both architecture filenames follow its version.
- Recipe `client` fields are generated from those pins; the remaining recipe
  instructions remain authored in `docs/client-recipes/src`. The sbt launcher
  prerequisite is another generated reference; prose prerequisites refer to the
  client label instead of repeating its version.
- Build assertions, archive filenames and installation paths follow the same
  pin where the catalog declares a secondary reference. Native sbt fixture
  launcher settings and standalone Hub/Xet version assertions follow these pins too. Workflow-installed
  Hugging Face and Conan clients use one version variable per client.
- Every recipe and acceptance Dockerfile must be registered. A missing or
  ambiguous pin, unknown template variable, new unregistered client, or changed
  secondary-reference structure fails visibly.
- A bundled client's precise patch version cannot always be inferred from an
  image tag. For example, `maven:3` and `.NET SDK:10.0` do not state the complete
  Maven or SDK version. Current labels identify the immutable image and native
  CI records its runtime version; the updater never copies an old observed
  version onto a newly updated image.

Digests and release archive checksums remain authoritative dependency inputs.
The updater does not invent a checksum or claim that an updated client passed
before its tests run. Historical qualification reports and research retain
their original versions and tested commits. Changes to client behavior still
require updating the recipe instructions and native tests.

To add a new client, add its canonical selectors and recipe/image templates to
the catalog, then run `make deps-sync`. A new current reference belongs in the
catalog or should link to the generated inventory instead of copying a version.

## Automation boundary

The privileged `workflow_run` job checks out only the default branch. It builds
the trusted recipe renderer before obtaining the App write token, reads PR git
blobs as data into a temporary directory, and runs no PR scripts, hooks, Go
dependencies or template code. Only open, same-repository dependency PRs from
the expected bot and branch are eligible. Automation/catalog changes are not
accepted as dependency inputs. Symlink inputs and path traversal are rejected.

Before publishing, it checks the PR's state and exact head again. The generated
PR-only reference commit has that head as its sole parent, and the ref update forbids force; a
concurrent update cannot be overwritten. Terraform README generation runs
first, avoiding competing writers. If that job advances the branch, the next
gate run synchronizes the remaining references.

Post-merge repairs use an immutable main SHA as their parent. A concurrent main
update defers publication to the next run. Retries reuse the same repair and
never force-push; an interrupted branch creation is recovered only if its tree
and parent match the expected repair. Superseded generated-only bot repairs are
closed after a replacement is published, or when main already needs no repair.
Repairs touching files with authored content remain open for review. Open
dependency branch refreshes retain both the old PR head and merged main as
parents, recheck both before publication and use a normal fast-forward push.
An unchanged merged tree produces no commit, preventing regeneration loops.

A JFrog CLI bump changes the command tree that
`docs/implementation/capability-inventory/sources/jf-commands.json` records, and the
`acceptance` job's step `JFrog CLI command inventory` fails until the bump's pull request
regenerates the list with `go run ./tools/capabilityinventory -jf-commands <jf>` and gives
every new command a row or a `local_only` entry in `client-workflows.json`. The red run is
intended: the bump cannot merge with an unmapped command.

These boundaries follow GitHub's guidance for
[privileged workflow events](https://docs.github.com/en/actions/reference/workflows-and-actions/events-that-trigger-workflows#workflow_run)
and [untrusted code](https://docs.github.com/en/actions/reference/security/secure-use#mitigating-the-risks-of-untrusted-code-checkout).

Run the offline regression tests with:

```sh
PYTHONDONTWRITEBYTECODE=1 python3 -m unittest discover -s tools/depsync -p '*_test.py'
python3 tools/depsync/sync.py --check
GOWORK=off go run ./tools/clientrecipes -check
```

## Maven native tool closure

The existing native-client and JVM recipe jobs prepare Maven tools before
acceptance. `test/acceptance/clients/maven-tools.lock.json` pins every required
plugin/transitive POM and JAR and JF's extractor with SHA-512; CI verifies each
cache hit and repairs incomplete objects through the existing `fetch-pinned.sh`.
Google's [official Central mirror](https://maven.apache.org/repository/) is tried
first, then Central, with the same digest required from either source. Maven never
writes product files into that shared object cache. Tool repositories are read-only
Resolver tails; each publisher and consumer has a separate writable product head,
including the remote metadata Maven deploy writes without install.

The Python unit tests fail when a fixture POM or a feature command names a plugin
version the manifest lacks, or when `.github/actions/jfrog-cli` pins a `jf`
release other than the one the manifest's extractor was qualified with. A Maven
image update alone needs no change: if it ever needs a tool the manifest lacks,
the blocked external repositories fail the Maven acceptance at that command. In
any of these cases, regenerate the closure in a fresh disposable Maven local
repository. Copy the
`lib` fixture to a preparation project, change its group to
`org.artifactweave.tooling`, and use the pinned clients to run `install`,
`org.apache.maven.plugins:maven-deploy-plugin:3.1.3:deploy` with a private `file:`
deployment target, and
`org.apache.maven.plugins:maven-dependency-plugin:3.8.1:copy-dependencies`.
Use a preparation-only settings file that mirrors Central to Google's mirror;
acceptance uses the separate committed settings that block external repositories.
Retain the downloaded upstream `.sha1` sidecars. Download the extractor uber
JAR the pinned `jf` bootstraps, with its `.sha1`, from Central under
`org/jfrog/buildinfo/build-info-extractor-maven3/`, keeping its file name, then
run:

```sh
python3 test/acceptance/clients/maven-tools.py lock \
  --repository "$AW_MAVEN_LOCK_REPOSITORY" --extractor "$AW_MAVEN_EXTRACTOR_JAR"
python3 -m unittest discover -s tools/depsync -p '*_test.py'
```

The lock command verifies those publisher sidecars before pinning SHA-512,
excludes the synthetic preparation project and rejects product fixture namespaces
and missing pinned plugins. Requalify both pinned Maven images and `jf mvn` with
external repositories blocked, empty consumer heads and the deleted-target
failure controls. An existing warm home or a passing rerun alone is insufficient.
