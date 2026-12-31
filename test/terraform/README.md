# Terraform scenario driver

`run.sh` applies the app-layer references in
[deploy/artifactweave/terraform](../../deploy/artifactweave/terraform) against a running
artifactweave, with the real `jfrog/artifactory`, `jfrog/platform` and `jfrog/project` providers. The
scenarios, and how to apply one to your own instance, are described in
[Managing artifactweave with Terraform](../../deploy/artifactweave/README.md). This directory
holds the driver and runtime assertion helpers; consumer Terraform stays under `deploy/`.

The `terraform` CI job runs every scenario in the Makefile's `TERRAFORM_SCENARIOS`, and so does
`make terraform` locally:

```sh
make terraform                       # init from the mirror and validate each scenario
make terraform TERRAFORM_MODE=apply  # also apply each, require an empty plan, destroy
make terraform TERRAFORM_MODE=apply TERRAFORM_IMAGE=artifactweave:local  # Linux, image built at HEAD
./test/terraform/run.sh apply deploy/artifactweave/terraform/identity  # one scenario
```

`run.sh` installs the providers only from a filesystem mirror. It builds the mirror from the
pinned release zips, checks each against the SHA-256 in the script, and then against each
scenario's committed `.terraform.lock.hcl`. No run contacts registry.terraform.io.

The providers authenticate only with a Bearer access token (`access_token`). The apply run
starts one `-cover` artifactweave and mints an admin token from its token API with the
bootstrap admin's password, starting the server with `token.allow_basic_auth` on so that the
Access token API takes it. `TERRAFORM_ACCESS_TOKEN` supplies a token instead. Terraform runs
on a copy of each scenario in the work directory, so no state file is left in the source
tree. Each scenario has a case in `run.sh` with its apply steps (the repositories file deploy
and key pair association, the identity key pair); a scenario without one fails rather than
being skipped. The repositories scenario's GPG key pair is made afresh on each run by
`tools/gpgkey`, with Go's OpenPGP library, so no host needs `gpg`. See
[docs/testing/ci.md](../../docs/testing/ci.md#terraform-scenarios) for the steps and for
moving to a new provider version.

The apply run starts the server with `api.budget_timeout` at its 5s maximum. Terraform deletes
up to ten resources at once, and on SQLite the default 500ms admission deadline can refuse one
of those requests with a 503 that the provider does not retry (#1147). A failed run prints the
end of the server log and retains its private work directory, including Terraform state.

The server receives an explicit private configuration for SQLite and filesystem storage;
inherited `ARTIFACTWEAVE_*` variables are removed only from that child. The caller's
environment and `HOME` remain intact. The child binds a private ephemeral loopback backend
and reports its address in its fresh JSON startup log. An owned TCP forwarder binds
`TERRAFORM_PORT` (default 18081). Before forwarding any client bytes on each connection,
it proves the connected backend peer socket belongs to the child: Linux uses the child's
`/proc` socket inode/endpoint records; macOS uses `/usr/sbin/lsof` established endpoints.
Missing ownership evidence fails closed. Each verified connection stays pinned to that
peer; it never reconnects or retries against a replacement listener. A connect or
ownership-proof failure quarantines its still-bound frontend, refuses new connections and records a private failure
marker until the parent's active client command finishes and cleanup reaps it. Provider
retries cannot race a released frontend.
Normal EOF/reset/broken pipe after peer verification closes only that fixed connection;
any subsequent connection still requires independent ownership proof. This also protects
native provider and Python checker reconnects while the child drains after shutdown.
Startup failure, an occupied frontend, missing listener/socket evidence or the ten-second
readiness deadline stops the run before token creation or provider effects. Fixture HTTP
bypasses host proxy settings. Cleanup reaps the owned forwarder before the child.

`TERRAFORM_WORK` names a retained parent directory. Each invocation creates a private
`run.*` child, prints its path, and keeps it on success or failure. This preserves earlier
evidence and prevents a later instance from inheriting an earlier run's state, configuration
or listening event. Without that option, successful temporary workspaces are removed and
failed ones retained. Cleanup signals and reaps only the forwarder and child it started.

On Linux, `TERRAFORM_IMAGE` selects a locally available release image built
from the checkout's commit. Each server, including both federation peers, runs
on the host network under the caller's UID and GID with its read-only private
configuration and fresh data directory mounted at their host paths. The
forwarder verifies the backend socket against the container server's host PID.
Cleanup stops the foreground Docker client and removes any remaining named
container. Evidence is written to the run's `cover/` directory. Only the
source-built mode collects Go coverage.

Callers continuing after validation consume the single `Terraform provider workspace: `
output line and use that fresh child for both `scenarios/<scenario>` and `terraformrc`.
The two-instance replication acceptance caller verifies it is a new private direct `run.*`
child with contained configuration/scenario paths. Its `provider.log` and sanitized evidence
remain in the caller-selected parent; earlier child state is preserved rather than resumed.
The existing Linux provider CI step runs its isolated workspace contracts alongside the
required `@replication_provider` two-backend scenarios. The native harness keeps its
existing platform ownership rather than joining the three-OS package-unit matrix.

`python3 -I test/terraform/driver_test.py` exercises the shell entry point with owned
ephemeral listeners, a Go/chi HTTP fixture built once, and stub Go/Terraform clients. The
draining-child cases hold an active request, signal shutdown and bind an owned replacement
spy; neither authentication nor provider reconnects may send it request bytes. Its
`P12LedgerTest` cases require `check-p12.py` to fail a run missing a step, a run that left a
fixture secret in its data, and a reference that stopped declaring one of the seven resources.
`make deploy-check` runs the same
regressions; the pinned provider lane supplies real apply/plan/destroy evidence.

The remote-repositories scenario covers all fourteen P9 provider resource types. It applies
two revisions, requires an empty refreshed plan after each, checks API configuration and
secret redaction, checks that persistent data contains no plaintext fixture credentials,
and destroys the resources. It seeds/removes its proxy through the YAML descriptor;
the `configuration` reference qualifies `artifactory_proxy` itself. Its endpoints belong to the controlled fixture server. It
proves management only; native content adapters have separate client acceptance scenarios.

The three P12 references qualify the seven P12 resources (#1837), and `check-p12.py` holds
them to it. Its `--inventory`, run first by every invocation, fails when a reference stops
declaring one of `platform_reverse_proxy`, `artifactory_backup`, `artifactory_mail_server`,
`artifactory_property_set`, `artifactory_proxy`, `artifactory_repository_layout` and
`artifactory_ldap_setting_v2`, leaves the Makefile's list, loses its `run.sh` case or pins a
provider `run.sh` does not mirror. During an apply run `run.sh` records each apply, empty
plan and destroy of a P12 scenario in a private ledger, and each `--check` and `--deleted`
records the verification it passed. At the end `--complete` requires, for every resource of
each P12 scenario that ran, both revisions applied, planned empty and verified, the destroy
and the check after it, and for the secret-bearing scenarios a verified omitted and cleared
password. It then scans the server's data directory (database and WAL included), the
server and forwarder logs, the secret proofs' evidence and the coverage directory for the
`private-fixture` marker every P12 fixture secret carries; `--check` refuses a fixture
secret without it and any answer that carries one. Only then does it write
`p12-provider-evidence.json` beside the coverage: the application commit, Terraform
version, SHA-256 of each mirrored provider zip, of each scenario's `.tf` files and lock
file and of the driver, the steps of each resource and the number of files scanned. It
holds no secret or Terraform state. Validate-only runs and runs of other scenarios write
none.

The required `configuration` reference in `deploy/artifactweave/terraform` manages pinned
`artifactory_proxy`, `artifactory_property_set`, `artifactory_backup`,
`artifactory_mail_server` and `artifactory_repository_layout` resources. It creates, updates,
refreshes and requires empty plans, and after each revision `check-p12.py` reads every field
of all five back from the XML descriptor. The layout's effect is read too: a generic
repository on it holds two files, and the version search must read only the one the
revision's artifact pattern describes. The driver then keeps an omitted password, clears the
optional proxy and mail passwords, changes both ports so the providers send the empty
passwords again (#1800), and destroys all five resources on the driver's own temporary
server and state, which the checker requires gone from the descriptor. The driver creates
the repositories the backup excludes, and checks that no backup directory appears beside
the server's data: a backup definition is configuration, and P36 runs backups. Actual server
passwords and sealed-row presence/absence are checked with `tools/configurationproof` for
both the proxy and the mail server; Terraform state alone cannot prove password
preservation or clearing. XML descriptor GET is a required dependency; missing XML fails
conformance. Mail delivery through these settings, and proxy and LDAP connections, are
qualified by the native CFG, PRX and LDAP acceptance tests, not here.

The required `reverse-proxy` reference applies pinned `platform_reverse_proxy` in two
revisions: an HTTP-only NGINX server on the repository path method, then an HTTPS APACHE
server on the subdomain method. After each it refreshes, requires an empty plan and runs
`check-p12.py`, which reads the settings back through `GET
/artifactory/api/system/configuration/webServer` and the XML descriptor's `reverseProxies`,
and requires the nginx snippet to follow them: rendered from revision 1's port and internal
host, refused for APACHE. The provider's delete sends nothing ("Reverse proxy cannot be
deleted"), so after `terraform destroy` the checker requires an empty state and revision 2
still served unchanged.

The required `general-security` reference manages the one pinned
`artifactory_general_security` resource. The driver creates it at the defaults, then
changes anonymous access and the encryption policy one at a time (anonymous on, REQUIRED,
anonymous off, UNSUPPORTED, back to SUPPORTED), applying, refreshing and requiring an empty
plan at each step. `check-general-security.py` reads `/artifactory/api/securityconfig` and
asks the server for the effect: a request without credentials is refused or served as the
anonymous user, and the bootstrap administrator's clear-text and encrypted passwords log in
over HTTP Basic or are refused as the policy says. The provider's delete sends no request,
so the last step restores the defaults, and after `terraform destroy` the checker requires
them to remain in force and the state to be empty.

The required `ldap-groups` reference manages a disabled `artifactory_ldap_setting_v2`
connection and two `artifactory_ldap_group_setting_v2` settings over it through the Access
API: `teams` and a `HIERARCHICAL` `units`. The deprecated `artifactory_ldap_group_setting`
is not qualified: it reads `security.ldapGroupSettings` back from the XML descriptor, which
7.161.26's `SecurityType` does not carry (#1905), so it cannot read a setting back, as on
7.x, where JFrog's own tests of it skip from 7.57.1. The driver applies two revisions
(`teams` `STATIC` then `DYNAMIC`, with `sub_tree` flipped), and after each
`check-ldap-groups.py` reads both settings back through `/access/api/v1/ldap/groups`,
requires the XML descriptor to carry no `ldapGroupSettings`, and refreshes each through the
group sync, which answers 400 because the connection is disabled; the provider reports its
own refresh after each write as a warning. The connection's URL (unused loopback ports, never contacted), user DN
pattern, search, manager DN and password, email attribute and login options change with the
revisions, and `check-p12.py` reads it back through `/access/api/v1/ldap/settings/{key}`;
the connection is not read from the XML descriptor, which 7.161.26 does not export it in
(#1893). Two more applies leave the manager password out, which keeps it, and drop the
search, which clears it with the manager DN; `tools/configurationproof` checks the sealed
`manager_password` row after every apply. Each apply is refreshed and must plan empty. After
`terraform destroy` the checkers require both settings, the connection and its sealed
password to be gone.

The required `enterprise-authentication` reference manages `platform_saml_settings`,
`artifactory_oauth_settings` with one `github` provider, `platform_crowd_settings` and
`platform_http_sso_settings`, all disabled: it proves each settings lifecycle, not sign-in.
The driver applies, then applies again with `update` set, and after each
`check-enterprise-authentication.py --check` reads every setting back from its own endpoint
(`/access/api/v1/saml/Default`, `/artifactory/api/oauth`, `/access/api/v1/crowd` and
`/access/api/v1/httpsso`) and requires that no answer carries the Crowd password or the
OAuth client secret. After an empty plan it imports all four resources into a separate
state (`-state`, so the default state stays for the shared plan and destroy) by `Default`,
`oauth`, the Crowd `server_url` and the HTTP SSO `remote_user_request_variable`. That plan
exits 0, or exits 2 when its only changes are the Crowd `password` and the OAuth
`client_secret`, which the server never returns and the providers keep from state;
`--import-plan` reads `terraform show -json` of it and fails on any other difference. After
the destroy, `--deleted` requires SAML to answer 404, OAuth to read disabled with no
provider, and Crowd and HTTP SSO, whose deletes send nothing, to read back as updated, and
`--secrets` scans the driver's log, the server log and the data directory for either secret.

The required `scim` reference manages two `platform_scim_user` resources and one
`platform_scim_group`: it proves their lifecycle, not sign-in. The driver applies, then
applies again with `update` set (the first user's e-mail address changes, which the provider
answers by replacing the user; the second user is deactivated; the group keeps the first
user alone), and after each `check-scim.py --check created|updated` reads both users and the
group through `/access/api/v1/scim/v2` and the Access API, requiring `internal_password_disabled`
on both users. After an empty plan it imports the users by `username` and the group by `id`
into a separate state (`-state`, so the default state stays for the shared plan and destroy);
that plan must exit 0, since neither resource has a write-only attribute. After the destroy,
`--deleted` requires all six reads to answer 404 and `terraform state list` to print nothing.
The driver's log `scim.log` holds the checker's output.

The required `lifecycle` reference manages three `platform_lifecycle_stage` resources and the
`platform_lifecycle` of one project, in three revisions. Its checker is Go,
`tools/lifecycleproof` over `internal/devtools/lifecycleproof`, built once at the top of
`run.sh`, where its `inventory` step runs on every invocation. After each apply the step
`revision-<n>` compares the server with the scenario's `fixture` output, so the checker holds
no expected stage of its own; `revision-1` keeps the spare stage's times in
`lifecycleproof.json`, and `revision-2` requires the same `created` and a later `modified`.
Between revisions 2 and 3 the driver imports all five resources into a separate state. After
the destroy, `destroyed` requires the three stages to answer 404 and the global lifecycle to
keep its default.

The required `trashcan` reference applies pinned `artifactory_trashcan_config` in two
revisions (off with 3 days, on with 0 days), and after each requires an empty refreshed plan
and runs `check-trashcan.py`. That script reads the XML descriptor back and checks what a
delete then does: final with the trash can off, and with it on kept until a collection pass
purges it at 0 days. The scenario then imports the singleton into empty state and requires
an empty plan. Destroy must leave the provider's documented reset, on with 14 days.

The virtual-repositories scenario applies all 33 provider virtual resources, each over a local
and a remote member, with every virtual field set away from its default. It applies two
revisions, the second reversing every member list, and after each requires an empty plan and
reads each virtual's member order back through the repositories API. The provider posts a
usage report (`POST /artifactory/api/system/usage`) for each of its 102 resources' operations;
those are ordinary requests ([decision 0043](../../docs/research/decisions/0043-api-reliability.md#classes-moved-since)),
so the run keeps the default request rates.

The required `distribution-keys` reference applies two `artifactory_distribution_public_key`
resources from fresh `tools/gpgkey` keys, one with tab-indented armour, which the provider
strips before it sends a key. `check-p15.py --check` reads the trusted key list and compares
each alias's fingerprint with one it computes from the input and the stored key with the
text sent. The plain key is then removed from state, imported by alias and must plan empty;
the indented key is not imported, because the provider's import reads the stored key
without the tabs and the plan would replace it. After the destroy, `--deleted` requires both
aliases gone, and `--complete` fails a run that skipped a step and writes
`p15-provider-evidence.json` beside the coverage. `P15LedgerTest` covers the checker.

The `federated-repositories` reference qualifies 36 pinned provider resources on three
owned instances. `federated-driver.sh` starts two additional children with the same connection
ownership forwarders, pairs all members, and keeps each child's coverage separate until it
has exited. Cleanup merges those counters and propagates child or collection failures.
The Go fixture gives each member an HTTPS ingress. It proves ownership of the connected
backend socket before forwarding each request and quarantines the listener on a failed proof.
Only fixture processes receive the temporary loopback server certificate. The members' base
URLs and private origins are fixed at launch, so `imagefixture ports` selects every published
port first, from outside the kernel's ephemeral range: a port taken from a closed port-0
listener can be assigned to any other socket before its frontend binds it. The member checks
and `check-p13.py` ledger require both revisions' apply, empty refreshed plan and three-member readback,
all provider `configSync` responses to be 200, remote deletion and the native unpaired-member
400 control. Its complete ledger writes sanitized `p13-provider-evidence.json` beside the
coverage; credentials and state remain in the private workspace. `P13LedgerTest` rejects
missing or duplicate steps, failed or omitted `configSync` calls, runtime credential leaks,
and a missing resource declaration.

The required `workers` reference applies three pinned `platform_workers_service` resources,
one per filter shape: a `BEFORE_DOWNLOAD` gate whose artifact filter sets `any_local = false`
and `exclude_patterns = []` and which holds two secrets, a disabled `SCHEDULED_EVENT` job on
the provider's `UTC` default, and an `AFTER_BUILD_INFO_SAVE` hook without a filter. After
each revision's apply and empty plan, `check-workers.py --fetch` reads every worker back with
`GET /worker/api/v1/workers/{key}` and `--readback` compares each field with `tf show -json`:
the source byte for byte, the filter's sets as sets, and the secrets as keys without a value.
The provider never reads a secret back, so `tools/configurationproof` proves each one through
the workers module's sealed column (`worker_secret/<worker>/<name>`): both sealed with their
values in revision 1; in revision 2 the rotated one holds its new value and the removed one,
which the provider sends with `markedForRemoval`, has no row. After the destroy, `--complete`
requires each key to answer 404 and the four proofs in order. It also scans the logs, the
data directory and the evidence for the fixture secrets, and the logs and evidence for the
token. It then writes `workers-provider-evidence.json` beside the coverage.
`WorkersEvidenceTest` covers the checker's refusals.
