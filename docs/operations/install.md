# Install, verify and upgrade

Status: current through P18 for the artifacts a release publishes.

Replace `<version>` in the examples with the version you want to install. Its
GitHub release tag is `v<version>`.

## What a release contains

| Artifact | Published name and contents |
|---|---|
| Linux and macOS archives | `artifactweave_<version>_<os>_<arch>.tar.gz`, where `<os>` is `linux` or `darwin` and `<arch>` is `amd64` or `arm64`. Each contains the binary, `README.md` and `LICENSE`. |
| Windows archives | `artifactweave_<version>_windows_<arch>.zip` for `amd64` and `arm64`. Each contains the binary, `README.md` and `LICENSE`. |
| Checksum file | `artifactweave_<version>_checksums.txt` with SHA-256 checksums for the archives and SBOMs. |
| SPDX software bill of materials (SBOM) | `<archive>.sbom.spdx.json` for each archive, including the archive's extension in `<archive>`. |
| Signature bundle | `artifactweave_<version>_checksums.txt.sigstore.json`, the Sigstore bundle for the checksum file. |
| Container image | `ghcr.io/weaveplatform/artifactweave:<version>` for `linux/amd64` and `linux/arm64`, with an attached SBOM and provenance attestation. Releases other than prereleases also publish the `<major>.<minor>` and `latest` tags. |

## Verify the download

From the [GitHub release](https://github.com/weaveplatform/artifactweave/releases),
download the archive for your platform, the checksum file and its signature bundle
into the same directory. If you want to verify the archive's SBOM, download it there too.
With Cosign installed, verify the checksum file's signature.

```console
cosign verify-blob \
  --bundle artifactweave_<version>_checksums.txt.sigstore.json \
  --certificate-identity 'https://github.com/weaveplatform/artifactweave/.github/workflows/release.yml@refs/tags/v<version>' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  artifactweave_<version>_checksums.txt
```

The signature proves the checksum file came from this repository's release workflow
at that tag. To check the files you downloaded, run the release footer's command or
the Linux `sha256sum` equivalent.

```console
shasum -a 256 -c artifactweave_<version>_checksums.txt --ignore-missing
```

```console
sha256sum -c artifactweave_<version>_checksums.txt --ignore-missing
```

An `OK` for your archive proves it matches the checksum file. If you downloaded
the SBOM, check that it also reports `OK`.

## Verify the image

```console
cosign verify ghcr.io/weaveplatform/artifactweave:<version> \
  --certificate-identity 'https://github.com/weaveplatform/artifactweave/.github/workflows/release.yml@refs/tags/v<version>' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
```

The signature is on the image digest. Verifying a tag verifies the digest that
the tag points to at the time of verification.

## Install the binary

Unpack the verified archive and put `artifactweave` (`artifactweave.exe` on Windows)
in a directory on your `PATH`. Run `artifactweave version` and check that it
reports `<version>`.

Set `ARTIFACTWEAVE_MASTER_KEY` in the server's environment to a key of 32 bytes or
more. For example, `openssl rand -base64 32` generates a base64-encoded 32-byte key.
See the `master_key` row for accepted forms and the other rows for additional
settings. [Configuration reference](configuration-reference.md#application-configuration-keys)

Start the server with `artifactweave serve`.

## Run the container image

- Runs as `nonroot`.
- Uses `/data` as its working directory.
- Listens on port 8081 by default.
- Reads `/etc/artifactweave/artifactweave.yaml` on startup.
- Has no shell.

Create `artifactweave.yaml` in the current directory and make it readable by the
container user. For defaults, put `{}` in the file to supply a YAML mapping with
no keys. A zero-byte file returns `EOF`. Export `ARTIFACTWEAVE_MASTER_KEY` and, to
choose the first administrator password, `ARTIFACTWEAVE_BOOTSTRAP_ADMIN_PASSWORD`
in the calling environment. The two `-e` options pass those values into the
container without writing the secrets in the command or configuration file.

```sh
docker run -d --name artifactweave -p 8081:8081 \
  -v artifactweave-data:/data \
  -v "$PWD/artifactweave.yaml:/etc/artifactweave/artifactweave.yaml:ro" \
  -e ARTIFACTWEAVE_MASTER_KEY \
  -e ARTIFACTWEAVE_BOOTSTRAP_ADMIN_PASSWORD \
  ghcr.io/weaveplatform/artifactweave:<version>
```

With the defaults shown here, the database, blobs and other persisted application
state are under `/data/data` on the named volume. Keep the volume and
the master key. Losing the volume loses the stored data. Losing the master key
makes the encrypted data unreadable. [Rotating the master key](configuration-reference.md#rotating-the-master-key) ·
[Backup and restore](backup-restore.md)

The server reads `bootstrap.admin_password` only on first start. When it is
unset, the server writes a generated password to `<data_dir>/initial-admin-password`.
With the default settings, read it from the volume at
`/data/data/initial-admin-password`.

## First start

Check readiness.

```sh
curl -fsS http://127.0.0.1:8081/artifactory/api/v1/system/readiness
```

The server returns `{"code":"OK"}` when ready. Then mint the first administrator
token. [First start and authentication](configuration-reference.md#first-start-and-authentication)
· [Monitoring and health](monitoring.md#health-probes)

For TLS setup, see the [reverse proxy guide](reverse-proxy.md).

## Stop and restart

`docker stop artifactweave` sends SIGTERM. The server finishes requests in flight
within its shutdown window and exits with code 0 on a clean stop. Run
`docker start artifactweave` to serve the same data again. A new container serves
the same data when you mount the same volume and provide its master key.

## Upgrade

Until the first stable release, a new version applies its pending schema migrations when it starts.
Startup also seals legacy sensitive repository headers, when present, with the
configured keyring before serving requests. [Schema migrations](configuration-reference.md#schema-migrations) ·
[Repository header sealing](../implementation/repository-header-sealing.md#upgrade-behavior)

Outside those steps, a new version does not convert stored data, does not re-seed,
and does not read formats an older version wrote differently. When a release
cannot use an older database, it refuses to start and says so. Recreate the
data in that case. A database created by v0.1.x or v0.2.x must be recreated.
A database whose history predates the per-module migration streams is refused
with `database history predates per-module migrations; not upgraded`.
[README status](../../README.md#status)

Go back to an older version by restoring the recovery point taken before the upgrade,
then start the older version on the restored data.

The release notes are generated from commit titles. If a release requires data
to be recreated, its README says so in the Status section.

1. Read the release notes and the README's Status section for the target version.
2. Stop Artifactweave. If you use PostgreSQL, leave PostgreSQL running for `pg_dump`.
3. Take a recovery point as described in [Backup and restore](backup-restore.md)
   while Artifactweave stays stopped.
4. Start the new version on the same data directory or volume with the same master key.
5. Check the running release with `artifactweave version` (or
   `docker exec artifactweave /usr/local/bin/artifactweave version` for the image).
   Run the readiness check above and confirm one representative read, such as
   downloading an artifact that was available before the upgrade.
