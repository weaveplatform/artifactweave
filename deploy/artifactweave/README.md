# Managing artifactweave with Terraform

artifactweave serves the APIs the JFrog Terraform providers call, so the same HCL that
manages Artifactory manages artifactweave. Each directory under `terraform/` is a reference
configuration for the application layer: what lives inside a running artifactweave. The
infrastructure it runs on has its own references in `deploy/platform`
([decision 0030](../../docs/research/decisions/0030-reference-deployments.md)). The
`terraform` CI job applies every reference here against a running artifactweave, requires an
empty plan and destroys it, so a reference that stops working fails the build (see
[docs/testing/ci.md](../../docs/testing/ci.md#terraform-scenarios)).

| Scenario | What it configures | Inputs without a default |
|---|---|---|
| [repositories](terraform/repositories/README.md) | A local generic repository (`artifactory_local_generic_repository`) and properties on the repository itself and on a file deployed into it (`artifactory_item_properties`), local npm, Go, Maven, Gradle, PyPI, NuGet, Helm, Helm OCI and Terraform module, provider and backend repositories (`artifactory_local_<format>_repository`), a GPG key pair for the Terraform provider repository (`artifactory_keypair`), and virtual npm and Maven repositories | `url`, `access_token`, `gpg_private_key`, `gpg_public_key` |
| [identity](terraform/identity/README.md) | Users (`artifactory_user`, `artifactory_managed_user`), groups (`platform_group`, `artifactory_group`), a permission over one repository (`platform_permission`, read back with the `artifactory_permission_target` data source), a repository-scoped token (`artifactory_scoped_token`) and a signing key pair (`artifactory_keypair`) | `url`, `access_token`, `user_password`, `keypair_private_key`, `keypair_public_key` |
| [oidc](terraform/oidc/README.md) | OIDC token exchange for CI: a GitHub Actions provider and a generic one (`platform_oidc_configuration`), each with an identity mapping (`platform_oidc_identity_mapping`), one for a named user and one for a group through a synthetic subject | `url`, `access_token`, `github_organization`, `ci_project_path` |
| [cdn-repositories](terraform/cdn-repositories/README.md) | Repositories whose downloads redirect: one with `cdnRedirect` and one with `downloadRedirect` (`artifactory_local_generic_repository`), for a store with a CDN such as the `cdn` reference deployments render | `url`, `access_token` |
| [remote-repositories](terraform/remote-repositories/README.md) | Fourteen remote repository types, a proxy, cache/fetch/auth/header settings and format-specific endpoints; configuration proof separate from native downloads | `url`, `access_token`, `upstream_urls`, proxy and test/production credentials |
| [virtual-repositories](terraform/virtual-repositories/README.md) | A virtual repository of each of the 33 types with an `artifactory_virtual_<type>_repository` resource, each over a local and a remote member and deploying to the local one, with every virtual field set away from its default, and the GPG and RSA key pairs they sign with (`artifactory_keypair`); configuration proof separate from virtual resolution | `url`, `access_token`, `upstream_url`, two GPG key pairs and an RSA key pair |
| [webhooks](terraform/webhooks/README.md) | Standard and custom webhook subscriptions for artifact, build, release bundle, distribution, destination and user events | `url`, `access_token`, `receiver_url`, `handler_secret` |
| [single-replication](terraform/single-replication/README.md) | Push replication from a local generic repository through an existing descriptor-managed proxy and pull replication into a remote generic cache from its canonical upstream URL | `url`, `access_token`, `target_url`, `upstream_url`, `proxy_key`, `target_password`, `upstream_password` |
| [projects](terraform/projects/README.md) | Projects, members, roles, an environment, synchronous repository attachment, standard shares and hard/soft quotas, verified through real content effects and revocation | `url`, `access_token`, `user_password` |
| [package-cleanup](terraform/package-cleanup/README.md) | A local Maven repository using `maven-2-default` and a package cleanup policy scoped to it in the default project | `url`, `access_token` |
| [archive-policy](terraform/archive-policy/README.md) | An enabled smart archive policy for one Maven repository in the default project, selecting packages older than 37 days with `archive.fixture=eligible` and excluding a named package | `url`, `access_token` |
| [configuration](terraform/configuration/README.md) | An authenticated outbound proxy (`artifactory_proxy`), a property set with selection flags and predefined defaults (`artifactory_property_set`), a backup definition (`artifactory_backup`), the mail server settings (`artifactory_mail_server`) and a repository layout (`artifactory_repository_layout`) | `url`, `access_token`, `proxy_host`, `mail_host`, `mail_artifactory_url` |
| [reverse-proxy](terraform/reverse-proxy/README.md) | The reverse proxy settings (`platform_reverse_proxy`): the web server type, public host name, ports, TLS file paths and Docker access method, from which the nginx snippet is rendered | `url`, `access_token`, `public_server_name` |
| [general-security](terraform/general-security/README.md) | Anonymous access and the password encryption policy (`artifactory_general_security`), enforced on requests without credentials and on HTTP Basic logins | `url`, `access_token` |
| [ldap-groups](terraform/ldap-groups/README.md) | Two LDAP group settings through the Access API (`artifactory_ldap_group_setting_v2`), over a disabled connection with an optional user search and manager password (`artifactory_ldap_setting_v2`) | `url`, `access_token` |
| [trashcan](terraform/trashcan/README.md) | The trash can policy (`artifactory_trashcan_config`): whether deletes go to the trash can and how many days a collection pass keeps them | `url`, `access_token` |
| [federated-repositories](terraform/federated-repositories/README.md) | All 36 implemented federated provider resource types, each with three paired members, two configuration revisions and remote cleanup | `url`, `access_token`, `member_urls` |
| [distribution-keys](terraform/distribution-keys/README.md) | Public keys trusted for verifying release bundle signatures (`artifactory_distribution_public_key`), one with tab-indented armour | `url`, `access_token`, `public_key`, `indented_public_key` |
| [workers](terraform/workers/README.md) | Three worker definitions (`platform_workers_service`): a before-download gate with an artifact filter and sealed secrets, a disabled scheduled job and an after-build-save hook without a filter | `url`, `access_token`, `secret_value` |
| [enterprise-authentication](terraform/enterprise-authentication/README.md) | The four enterprise sign-in settings, all disabled: a SAML identity provider (`platform_saml_settings`), the OAuth integration with one provider (`artifactory_oauth_settings`), the Crowd connection (`platform_crowd_settings`) and HTTP SSO (`platform_http_sso_settings`) | `url`, `access_token`, `saml_certificate`, `oauth_client_secret`, `crowd_password` |
| [scim](terraform/scim/README.md) | Two users (`platform_scim_user`), one deactivated by the second revision, and a group with its members (`platform_scim_group`), through the SCIM API | `url`, `access_token` |
| [lifecycle](terraform/lifecycle/README.md) | Two global stages and one project stage (`platform_lifecycle_stage`) and the order in which the project's releases pass them (`platform_lifecycle`) | `url`, `access_token` |

Every name a reference creates (repository keys, users, groups, permissions, OIDC providers)
is an input with a default you can keep or change. Each README follows
[TEMPLATE.md](TEMPLATE.md): what it configures, prerequisites, inputs, applying, security,
teardown and how it is tested ([decision 0030](../../docs/research/decisions/0030-reference-deployments.md),
rules A1 to A4).

## Providers

| Provider | Manages | Pinned version |
|---|---|---|
| `jfrog/artifactory` | Repositories, items, users, groups, scoped tokens, key pairs | 12.11.14 |
| `jfrog/platform` | Access groups and permissions, OIDC configurations and identity mappings | 2.2.11 |
| `jfrog/project` | Projects, members, roles, environments, repository attachment and standard sharing | 1.9.9 |

All three take the base URL without `/artifactory` and an access token, which they send as a
Bearer token:

```hcl
provider "artifactory" {
  url          = "https://artifactweave.example.com"
  access_token = var.access_token
}

provider "platform" {
  url          = "https://artifactweave.example.com"
  access_token = var.access_token
}

provider "project" {
  url          = "https://artifactweave.example.com"
  access_token = var.access_token
}
```

`artifactory_permission_target` is a stub in provider 12.x: every operation fails with
"deprecated. Use platform_permission instead". Use `platform_permission`; artifactweave
serves the same permission through the Access v2, v2 and v1 permission APIs.

## Authentication

The providers do not accept a password. Give them an access token, either:
- **minted by an administrator**, with `POST /access/api/v1/tokens` or `jf atc`, scoped to
  `applied-permissions/admin` for configuration that manages users and permissions. That
  call takes an administrator's token as Bearer, and the password only once
  `token.allow_basic_auth` is on
  ([configuration reference](../../docs/operations/configuration-reference.md)). The legacy
  `POST /artifactory/api/security/token` takes the password and returns the first token; or
- **exchanged in CI** through OIDC token exchange
  ([decision 0005](../../docs/research/decisions/0005-authentication-and-tokens.md),
  [research 21](../../docs/research/21-oidc-token-exchange.md)). A pipeline presents its
  identity provider's ID token to `POST /access/api/v1/oidc/token`, for example with
  `jf eot` or `jfrog/setup-jfrog-cli` with `oidc-provider-name`, and receives a short-lived
  token with no stored secret. The [oidc](terraform/oidc) reference sets up the provider and
  identity mapping that the exchange needs.

Pass the token in a sensitive variable, for example `TF_VAR_access_token`; never commit it.

## Version policy

Each reference requires Terraform 1.17 or later and pins its providers exactly
(`version = "12.11.14"`, not a range), and
`test/terraform/run.sh` pins the same versions with the SHA-256 of every release zip it
installs. The `version` attributes, the checksums in `run.sh` and each scenario's
`.terraform.lock.hcl` move together through the signed-release refresher described in
[docs/testing/ci.md](../../docs/testing/ci.md#terraform-scenarios). Dependabot leaves these
roots alone, because it would change a version without the checksums `run.sh` checks it
against.

## Applying a reference to your own instance

The references run outside the CI harness, against any artifactweave or Artifactory:

```sh
cd deploy/artifactweave/terraform/oidc
export TF_VAR_url=https://artifactweave.example.com
export TF_VAR_access_token=...   # an admin token
terraform init                   # installs the pinned providers, checked against the lock file
terraform plan
```

Each scenario's README lists its inputs. The repositories reference needs two applies,
because the provider cannot deploy a file or associate a key pair with a Terraform provider
repository (see its [README](terraform/repositories/README.md)), and takes a GPG key pair as
inputs. The identity reference takes a user password and a PKCS#1 key pair as inputs.
