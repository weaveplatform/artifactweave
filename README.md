# artifactweave

[![Quality gate](https://img.shields.io/github/actions/workflow/status/weaveplatform/artifactweave/quality-gate.yml?branch=main&label=quality%20gate&logo=github)](https://github.com/weaveplatform/artifactweave/actions/workflows/quality-gate.yml?query=branch%3Amain)
[![Public registries](https://img.shields.io/github/actions/workflow/status/weaveplatform/artifactweave/upstream-conformance.yml?branch=main&label=public%20registries&logo=github)](https://github.com/weaveplatform/artifactweave/actions/workflows/upstream-conformance.yml?query=branch%3Amain)
[![Release](https://img.shields.io/github/v/release/weaveplatform/artifactweave?include_prereleases&sort=semver)](https://github.com/weaveplatform/artifactweave/releases)
[![Go Version](https://img.shields.io/github/go-mod/go-version/weaveplatform/artifactweave?logo=go)](go.mod)
[![Go Reference](https://pkg.go.dev/badge/github.com/weaveplatform/artifactweave/pkg/client.svg)](https://pkg.go.dev/github.com/weaveplatform/artifactweave/pkg/client)
[![License](https://img.shields.io/github/license/weaveplatform/artifactweave)](LICENSE)
[![OpenAPI](https://img.shields.io/badge/OpenAPI-3.1.0-6BA539?logo=openapiinitiative&logoColor=white)](api)
[![Container image](https://img.shields.io/badge/ghcr.io-artifactweave-2496ED?logo=docker&logoColor=white)](https://github.com/weaveplatform/artifactweave/pkgs/container/artifactweave)

artifactweave is an open source, self-hosted artifact repository. It stores,
proxies and distributes packages and container images for your teams, and it
speaks Artifactory's APIs, so the JFrog CLI, JFrog's Terraform providers and
the native package clients work with it.

- **Local repositories** hold what you build.
- **Remote repositories** proxy and cache public and private registries.
- **Virtual repositories** put several repositories behind one address.
- **Federated repositories** keep the same content on several instances.

It is one static binary written in Go. It needs no other service to start,
and uses PostgreSQL and cloud storage when you outgrow one machine's disk.

> [!NOTE]
> artifactweave has not reached 1.0. A minor release can change behaviour,
> and the [release notes](https://github.com/weaveplatform/artifactweave/releases)
> say what changed. The [build status](docs/implementation/plan.md#build-status)
> shows what each phase delivers.

## Why artifactweave

- **One home for every format.** Docker images, npm packages, Helm charts,
  Terraform modules, Hugging Face models and some 40 more formats share the
  same users, permissions, search and storage.
- **The clients you already use.** Point `docker`, `npm`, `mvn`, `pip`, `jf` or
  `terraform` at it. The [client recipes](docs/client-recipes/index.md) give the
  exact settings for each client and the version they were tested with.
- **Compatible by evidence.** Behaviour is compared with Artifactory 7.x. Where
  artifactweave differs on purpose, for example because its answer is safer, the
  [deviations](docs/implementation/deviations.md) say so and why.
- **Builds that survive an upstream outage.** A remote repository serves what it
  has cached when the registry behind it is down.
- **Access you can delegate.** Projects, roles, permission targets and scoped
  tokens decide who may read, deploy and promote. People sign in through your
  identity provider, and pipelines exchange an OIDC token instead of keeping a
  password.
- **Know what you ship.** Build-info, signed evidence and signed release bundles
  record where a file came from and which stages it passed.
- **Your data, your cloud.** Keep metadata in SQLite or PostgreSQL, and files on
  disk, in S3-compatible storage, Google Cloud Storage or Azure Blob Storage, or
  mirrored across several of them.

## How it works

```mermaid
flowchart LR
  clients["Clients and pipelines<br/>docker · npm · mvn · pip · jf · terraform"]
  subgraph server["artifactweave"]
    virtual["Virtual repositories"]
    local["Local repositories"]
    remote["Remote repositories<br/>with a cache"]
  end
  upstream["Other registries<br/>Docker Hub · npmjs · Maven Central · PyPI"]
  peers["Other artifactweave instances"]
  db[("Metadata<br/>SQLite or PostgreSQL")]
  blobs[("Files<br/>disk · S3 · Cloud Storage · Blob Storage")]

  clients --> virtual
  clients --> local
  virtual --> local
  virtual --> remote
  remote -- fetch once, verify, keep --> upstream
  local <-- federation and distribution --> peers
  server --- db
  server --- blobs
```

- **Files are stored once.** They are kept by checksum, so the same file in ten
  repositories takes the space of one.
- **Downloads can skip the server.** With cloud storage, clients can be sent to a
  signed storage or CDN address.
- **Operations:** health probes, Prometheus metrics and structured logs are
  [built in](docs/operations/monitoring.md).

## Capabilities

| Area | What you get | Status |
|---|---|---|
| Repositories | Local, remote, virtual and federated repositories, with layouts, include and exclude patterns, and trash | Available |
| [Package formats](docs/implementation/package-format-matrix.md) | Native clients for the formats listed below | Available |
| [Remote repositories](docs/operations/remote-repositories.md) | Verified caching, offline use, cache clean-up and Smart Remote | Available |
| Search | AQL, property and checksum search, and build-info | Available |
| Identity | Users, groups and access tokens; LDAP, SAML, OIDC, OAuth and Crowd sign-in; MFA; [SCIM](docs/operations/scim.md) | Available |
| Projects | Roles, environments, sharing between projects and storage quotas | Available |
| Events and automation | Webhooks, and [Workers](docs/operations/workers.md) that run your own code on events | Available |
| Several instances | Replication, federated repositories, and shared users and permissions | Available |
| [Cold storage](docs/operations/cold-storage.md) and clean-up | Policies that archive or delete what is no longer used | Available |
| [Evidence](docs/operations/evidence.md) | Signed statements about files, packages and builds, and provenance for npm and PyPI | Available |
| Release bundles v1 | Signed bundles and distribution to edge instances | Available |
| Release bundles v2 | Signed bundles promoted through stages | In progress |
| Application and security policies | Approvals, vulnerability and licence scanning, package curation | Planned |
| High availability and MySQL | Several servers on one database, and rolling upgrades | Planned |
| Web console | A browser interface | Planned |

The [capability roadmap](docs/implementation/capability-roadmap.md) lists every
capability with the phase that delivers it.

### Package formats

| Area | Formats |
|---|---|
| Containers and Kubernetes | Docker, OCI, Helm, Helm OCI |
| Languages | npm, PyPI, Maven, Gradle, Ivy, sbt, NuGet, Go, Cargo, Composer, RubyGems, Pub, Swift, Hex, Bower, LuaRocks, CRAN, Conda |
| Linux | Alpine, Debian, RPM, Opkg, Nix |
| Native builds and IDEs | Conan, CocoaPods, Bazel modules, Eclipse P2, JetBrains plugins, VS Code extensions |
| Infrastructure | Terraform modules, providers and state; Ansible, Chef, Puppet, Vagrant |
| Machine learning and agents | Hugging Face, FrogML models, NVIDIA NIM, Agent Skills, Agent Plugins, Agent Packages |
| Files and source | Generic, Git LFS, VCS archives |

Not every format supports every repository type. The
[client recipes](docs/client-recipes/index.md) show where each one can publish
and install.

## Getting started

You need [Docker](https://docs.docker.com/get-docker/). To run the binary
instead, follow the [install guide](docs/operations/install.md).

1. Choose the first administrator's password and create the key that encrypts
   stored secrets. Keep the key: without it, the encrypted data is lost.

   ```sh
   export ARTIFACTWEAVE_BOOTSTRAP_ADMIN_PASSWORD='choose-a-password'
   export ARTIFACTWEAVE_MASTER_KEY="$(openssl rand -base64 32)"
   echo '{}' > artifactweave.yaml
   ```

2. Start the server and check that it is ready:

   ```sh
   docker run -d --name artifactweave -p 8081:8081 \
     -v artifactweave-data:/data \
     -v "$PWD/artifactweave.yaml:/etc/artifactweave/artifactweave.yaml:ro" \
     -e ARTIFACTWEAVE_MASTER_KEY \
     -e ARTIFACTWEAVE_BOOTSTRAP_ADMIN_PASSWORD \
     ghcr.io/weaveplatform/artifactweave:latest

   curl -fsS http://localhost:8081/artifactory/api/v1/system/readiness
   ```

3. Create a repository, upload a file and read it back:

   ```sh
   auth="admin:$ARTIFACTWEAVE_BOOTSTRAP_ADMIN_PASSWORD"
   url=http://localhost:8081/artifactory

   curl -u "$auth" -X PUT "$url/api/repositories/files-local" \
     -H 'Content-Type: application/json' \
     -d '{"rclass":"local","packageType":"generic"}'

   echo hello > hello.txt
   curl -u "$auth" -T hello.txt "$url/files-local/demo/hello.txt"
   curl -u "$auth" "$url/files-local/demo/hello.txt"
   ```

Next:

- **Connect a client:** the [client recipes](docs/client-recipes/index.md).
- **Change a setting:** the [configuration reference](docs/operations/configuration-reference.md).
- **Put it behind TLS:** the [reverse proxy guide](docs/operations/reverse-proxy.md).
- **Run it in AWS, Google Cloud or Azure:** the [Terraform references](deploy/platform/README.md).
- **Back it up:** [backup and restore](docs/operations/backup-restore.md).

## Built to be trusted

Every change must pass the quality gate before it merges:

- **Real clients, not imitations.** Acceptance tests install and publish with the
  package clients themselves, the JFrog CLI and JFrog's Terraform providers.
- **Real dependencies.** Tests run against SQLite, PostgreSQL and storage
  emulators in containers, and against several connected instances.
- **Coverage is enforced:** at least 95% in total and 90% in every package, merged
  across Linux, macOS, Windows and the acceptance runs.
- **Public registries are tried every night,** so a change on their side is noticed.

Releases are signed. Each has checksums, software bills of materials and, for the
container image, a provenance attestation. The
[install guide](docs/operations/install.md#verify-the-download) shows how to
verify them. Report a vulnerability as [SECURITY.md](SECURITY.md) describes.

## Documentation

| Topic | Where |
|---|---|
| Where to start in the docs | [`docs/README.md`](docs/README.md) |
| Vocabulary | [`GLOSSARY.md`](GLOSSARY.md) |
| Installing and operating | [`docs/operations/`](docs/operations/install.md) |
| Why it is built the way it is | [Decision records](docs/research/decisions/README.md) |
| What is built, and what is next | [The implementation plan](docs/implementation/plan.md) |
| Where it differs from Artifactory | [Deviations](docs/implementation/deviations.md) |
| The APIs | The OpenAPI documents in [`api/`](api), and Go clients in [`pkg/client`](pkg/client). They also describe operations that are planned and answer 501 today |
| Security design | [Threat model](docs/security/threat-model.md) |
| How it is tested | [The CI guide](docs/testing/ci.md) |

## Development

`make help` lists every target. The ones used most:

| Target | What |
|---|---|
| `make gate` | Local aggregate: vet, lint, test, cover, vuln, build; CI also runs the acceptance and integration jobs below |
| `make test` | Unit tests with `-race -shuffle=on`, coverage to `cover/unit` |
| `make accept` | Acceptance features against the real binary (needs Docker) |
| `make terraform TERRAFORM_MODE=apply` | Applies, plans clean and destroys the JFrog provider fixtures |
| `make oci-conformance` | OCI distribution-spec conformance checks |
| `make cover` | Merges every `cover/*` directory and enforces `.testcoverage.yml` |
| `make generate` | Regenerates the API servers and clients from `api/*.openapi.yaml` |
| `make verify-generate` | Fails if regeneration changes committed generated code |
| `make build` | Cross-compiles `artifactweave` for six platforms, CGO disabled |

[CONTRIBUTING.md](CONTRIBUTING.md) explains commits, pull requests and releases.

## Licence

artifactweave is released under the [MIT License](LICENSE).

It is an independent project and is not affiliated with JFrog. JFrog's API
definitions are proprietary: they are cited here, not copied, and artifactweave
implements the documented behaviour on its own. Artifactory and JFrog are
trademarks of JFrog Ltd.
