# Phase 21 qualification evidence

Qualification record for [#2637](https://github.com/weaveplatform/artifactweave/issues/2637) (QUA-03), baseline [#2616](https://github.com/weaveplatform/artifactweave/issues/2616).
The evidence tree is `main` at `be6c16870`, which holds every P21 pull request.
**P21 is qualified on merged main.** The full `quality-gate.yml` workflow, dispatched on `main` at
`06899ba6f`, passed as [run 51380579662](https://github.com/weaveplatform/artifactweave/actions/runs/51380579662) on 2026-12-23. The maintainer accepted that hosted run in
place of the literal `make gate`. See [Merged-main gate](#merged-main-gate). No release is cut in P21.

Where merged code differs from the backlog text, this record follows the code and lists the
difference under [Differences from the issue text](#differences-from-the-issue-text).

## Tasks

| Task | Issue | Merged PR | Merge commit | Executable evidence |
|---|---|---|---|---|
| ID-01 | [#2623](https://github.com/weaveplatform/artifactweave/issues/2623) | [#2639](https://github.com/weaveplatform/artifactweave/pull/2639) | [`8634dabeb`](https://github.com/weaveplatform/artifactweave/commit/8634dabeb0a0e658b32386ec87b57b24dc6d3abc) | Contract research only: `docs/research/44-external-identity-sessions-mfa.md` (decision register XR-01 to XR-24). No executable evidence. |
| QUA-01 | [#2628](https://github.com/weaveplatform/artifactweave/issues/2628) | [#2641](https://github.com/weaveplatform/artifactweave/pull/2641) | [`ecadb26e1`](https://github.com/weaveplatform/artifactweave/commit/ecadb26e1571227f42f2fdf0135caf743eda771a) | `TestUnitSAMLIdPFaults`, `TestUnitIssuerFaults`, `TestUnitCrowdModel`, `TestUnitTrustedProxy` in `internal/access/accesstest` |
| CRWD-01 | [#2626](https://github.com/weaveplatform/artifactweave/issues/2626) | [#2643](https://github.com/weaveplatform/artifactweave/pull/2643) | [`55dbce1c6`](https://github.com/weaveplatform/artifactweave/commit/55dbce1c6a856a5804256b7b151931432cd99783) | `TestAccCrowdSettingsProviderShape`, `TestAccCrowdSettingsRefusals`, `TestAccCrowdSettingsAuthority` |
| SAML-01 | [#2624](https://github.com/weaveplatform/artifactweave/issues/2624) | [#2642](https://github.com/weaveplatform/artifactweave/pull/2642) | [`f0d7eb146`](https://github.com/weaveplatform/artifactweave/commit/f0d7eb1465d998600d6530fbf6c585d9c4c1b277) | `TestAccSAMLSettingsProviderShape`, `TestAccSAMLSettingsRefusals`, `TestAccSAMLGeneralSettings`, `TestAccSAMLDescriptorPatch` |
| OAUTH-01 | [#2625](https://github.com/weaveplatform/artifactweave/issues/2625) | [#2644](https://github.com/weaveplatform/artifactweave/pull/2644) | [`54798df88`](https://github.com/weaveplatform/artifactweave/commit/54798df88b2d60db6ad8279ccbe0364080fd327d) | `TestAccOAuthSettingsProviderShape`, `TestAccOAuthSettingsRefusals`, `TestAccOAuthSecretsSealed` |
| HSSO-01 | [#2627](https://github.com/weaveplatform/artifactweave/issues/2627) | [#2640](https://github.com/weaveplatform/artifactweave/pull/2640) | [`4ad86fa2e`](https://github.com/weaveplatform/artifactweave/commit/4ad86fa2e054669fdf452ec767f471d8d71d6e06) | `TestAccHTTPSSOSettingsProviderShape`, `TestAccHTTPSSOSettingsRefusals`, `TestAccHTTPSSOSettingsAuthority` |
| ID-02 | [#2629](https://github.com/weaveplatform/artifactweave/issues/2629) | [#2645](https://github.com/weaveplatform/artifactweave/pull/2645) | [`0dbdfa130`](https://github.com/weaveplatform/artifactweave/commit/0dbdfa13017d27ebccb8cc80695428e20b57f206) | `TestUnitExternalRefusals`, `TestUnitExternalLinking`, `TestUnitMappingOwnedMemberships`, `TestUnitLoginsRefusals` |
| ID-03 | [#2630](https://github.com/weaveplatform/artifactweave/issues/2630) | [#2648](https://github.com/weaveplatform/artifactweave/pull/2648) | [`f139c049f`](https://github.com/weaveplatform/artifactweave/commit/f139c049f9adc5711a48c2e425e83a33f8749e5a) | `TestAccNativeLoginSSOSQL`, `TestUnitNativeLoginSSOSessionLifetimes`, `TestUnitNativeLoginSSORecheck` |
| HSSO-02 | [#2635](https://github.com/weaveplatform/artifactweave/issues/2635) | [#2649](https://github.com/weaveplatform/artifactweave/pull/2649) | [`6145f455c`](https://github.com/weaveplatform/artifactweave/commit/6145f455c343cffb0d6165dd4e3db8fa91c94f24) | `TestAccHTTPSSOLogin`, `TestAccHTTPSSOLoginLDAPGroups`, `TestAccHTTPSSOLoginSpoofing`, `TestUnitHTTPSSOMiddleware`, `test/acceptance/features/http-sso.feature` |
| SAML-02 | [#2632](https://github.com/weaveplatform/artifactweave/issues/2632) | [#2652](https://github.com/weaveplatform/artifactweave/pull/2652) | [`121185c0f`](https://github.com/weaveplatform/artifactweave/commit/121185c0f4e7335f19cddb159726c1065160a14b) | `TestAccSAMLLoginSignIn`, `TestAccSAMLLoginRefusals`, `TestAccSAMLLoginNativeApproval`, `TestAccSAMLLoginLegacyACS`, `TestAccSAMLLoginLDAPGroups` |
| CRWD-02 | [#2634](https://github.com/weaveplatform/artifactweave/issues/2634) | [#2650](https://github.com/weaveplatform/artifactweave/pull/2650) | [`b6cce1174`](https://github.com/weaveplatform/artifactweave/commit/b6cce1174930918179ae9456b1d4b773e8b4933e) | `TestAccCrowdLogin`, `TestAccCrowdLoginGroupsPublished`, `TestAccCrowdSSONativeSignIn`, `test/acceptance/features/crowd.feature` |
| OAUTH-02 | [#2633](https://github.com/weaveplatform/artifactweave/issues/2633) | [#2651](https://github.com/weaveplatform/artifactweave/pull/2651) | [`3dc67d4ec`](https://github.com/weaveplatform/artifactweave/commit/3dc67d4ec4f39a843473118b74f16bad793097f0) | `TestAccOAuthLoginSignIn`, `TestAccOAuthLoginRefusals`, `TestAccOAuthLoginNativeApproval`, `TestAccOAuthLoginWorkloadSeparation`, `TestAccOAuthLoginLogout` |
| ID-04 | [#2631](https://github.com/weaveplatform/artifactweave/issues/2631) | [#2653](https://github.com/weaveplatform/artifactweave/pull/2653) | [`d7a2ef73c`](https://github.com/weaveplatform/artifactweave/commit/d7a2ef73c00cfe1f776ad629afd3bdc280310967) | `TestAccMFAEnrolmentSQL`, `TestAccNativeLoginMFASQL`, `TestAccNativeLoginMFASSOExemptSQL`, `TestAccCrowdLoginMFA`, `test/acceptance/features/mfa.feature`. Also closes [#2638](https://github.com/weaveplatform/artifactweave/issues/2638). |
| QUA-02 | [#2636](https://github.com/weaveplatform/artifactweave/issues/2636) | [#2666](https://github.com/weaveplatform/artifactweave/pull/2666) | [`50933ad29`](https://github.com/weaveplatform/artifactweave/commit/50933ad29c1b6b9d50014a6d4aed1aa5b138a772) | Terraform conformance scenario `deploy/artifactweave/terraform/enterprise-authentication`; guard `TestUnitEnterpriseAuthenticationProviderScenarioIsRequired` |

## Defects

Bugs found while building and qualifying P21. Each is closed on GitHub. The maintainer closes the epics.

| Issue | Follow-up | PR | Merge commit | Kind |
|---|---|---|---|---|
| [#2638](https://github.com/weaveplatform/artifactweave/issues/2638) | `mfaStatus` values align with 7.161.26: `NONE`, `ENROLL`, `VERIFY` | [#2653](https://github.com/weaveplatform/artifactweave/pull/2653) | [`d7a2ef73c`](https://github.com/weaveplatform/artifactweave/commit/d7a2ef73c00cfe1f776ad629afd3bdc280310967) | Product |
| [#2654](https://github.com/weaveplatform/artifactweave/issues/2654) | `TestUnitPruneHistory` failed after 2026-12-22: a fixed fixture clock against `time.Now` | [#2665](https://github.com/weaveplatform/artifactweave/pull/2665) | [`e7d4143a3`](https://github.com/weaveplatform/artifactweave/commit/e7d4143a35821ce198b017bf3cd94111e2695e85) | Test |
| [#2647](https://github.com/weaveplatform/artifactweave/issues/2647) | `TestAccFederatedRestore` `receiver_member` failed intermittently: a full-sync run that diverges while catching up now fails | [#2668](https://github.com/weaveplatform/artifactweave/pull/2668) | [`b7310c170`](https://github.com/weaveplatform/artifactweave/commit/b7310c170cd803db03f6a71d34cf6947f17515b2) | Product |
| [#2667](https://github.com/weaveplatform/artifactweave/issues/2667) | The native-clients acceptance job reached its 45 minute `go test` timeout, so the job is split by client images | [#2669](https://github.com/weaveplatform/artifactweave/pull/2669) | [`28a86971f`](https://github.com/weaveplatform/artifactweave/commit/28a86971fa876544d42ed449c7f6e118c9c468e5) | CI |

Two process findings, neither a product defect:
- [#2651](https://github.com/weaveplatform/artifactweave/pull/2651) (OAUTH-02) merged at 05:24 UTC on 2026-12-23, while its Quality gate run
  [51254947684](https://github.com/weaveplatform/artifactweave/actions/runs/51254947684) was still going. That run's `Go acceptance tests (Linux packages)`
  job ended `cancelled`, and its coverage gate and Quality gate ended `failure`. The code was proven afterwards by
  the [#2653 run](https://github.com/weaveplatform/artifactweave/actions/runs/51257251261), whose branch contains the #2651 merge, and by the local run below.
- [#2644](https://github.com/weaveplatform/artifactweave/pull/2644) and [#2640](https://github.com/weaveplatform/artifactweave/pull/2640) each have a failed pull-request Quality gate run on their final
  head (runs 50911613903 and 50916253339). The #2653 run and the local run exercise their code. The cause of
  those two failures was not investigated for this record.

## Exit criteria

The plan's P21 exit criteria and the baseline's exit row ([#2616](https://github.com/weaveplatform/artifactweave/issues/2616)), one row per claim.

Reading the CI column:
- Hosted evidence is the [#2653 pull-request run](https://github.com/weaveplatform/artifactweave/actions/runs/51257251261) on head `1299bfe96`. That head contains
  every P21 pull request, because it was made after #2651 merged. It predates #2668 and #2669. It is
  a `pull_request` run, not the `workflow_dispatch` run on `main` that [#2637](https://github.com/weaveplatform/artifactweave/issues/2637) requires.
- Hosted Go logs print one `ok <package>` line per package. They do not run with `-v`, so the
  per-test `--- PASS:` line the issue asks for is **not in any hosted log**. The `--- PASS` lines
  are from the [local run](#local-test-run) below, on `be6c16870`. godog logs report totals only
  (`721 scenarios (721 passed)` in job 158333188048), not scenario names, so a feature scenario is
  proven here by its job passing, not by its own line.
- Docker was available locally, so every acceptance row ran on the in-memory store, SQLite and PostgreSQL.

| Criterion | Test | File | CI job and run |
|---|---|---|---|
| npm web login and Terraform `login.v1` with a local password yield scoped, usable tokens (#262, kept green) | `TestAccNativeLoginSQL`, `TestAccNativeLoginTerraformSQL` | `test/server/access/native_login_test.go`; `test/acceptance/features/native_login.feature` (pinned npm and Terraform scenarios) | [Go acceptance (Linux packages), job 158333187838](https://github.com/weaveplatform/artifactweave/actions/runs/51257251261/job/158333187838); features: [Go acceptance (Linux, native clients), job 158333188048](https://github.com/weaveplatform/artifactweave/actions/runs/51257251261/job/158333188048) |
| The same through a SAML session | `TestAccSAMLLoginNativeApproval`, `TestAccNativeLoginSSOSQL`; features: native_login.feature `npm web login approves through SAML sign-in`, `Terraform login.v1 approves through SAML sign-in` | `test/server/access/saml_login_test.go`, `test/server/access/native_login_sso_test.go`; `test/acceptance/features/native_login.feature` | [Go acceptance (Linux packages), job 158333187838](https://github.com/weaveplatform/artifactweave/actions/runs/51257251261/job/158333187838); features: [Go acceptance (Linux, native clients), job 158333188048](https://github.com/weaveplatform/artifactweave/actions/runs/51257251261/job/158333188048) |
| The same through an OAuth (OpenID Connect) session | `TestAccOAuthLoginNativeApproval`, `TestAccNativeLoginSSOSQL`; features: native_login.feature `npm web login approves through OpenID Connect sign-in`, `Terraform login.v1 approves through OpenID Connect sign-in` | `test/server/access/oauth_login_test.go`, `test/server/access/native_login_sso_test.go`; `test/acceptance/features/native_login.feature` | [Go acceptance (Linux packages), job 158333187838](https://github.com/weaveplatform/artifactweave/actions/runs/51257251261/job/158333187838); features: [Go acceptance (Linux, native clients), job 158333188048](https://github.com/weaveplatform/artifactweave/actions/runs/51257251261/job/158333188048) |
| Invalid, replayed or expired approvals fail | `TestAccNativeLoginSQL` (code replay, wrong verifier), `TestAccNativeLoginSSOSQL` subtests `replays/state_twice`, `completion_twice`, `pending_expired`, `completion_expired`, `other_provider`, `no_state_cookie` | `test/server/access/native_login_test.go`, `test/server/access/native_login_sso_test.go` | [Go acceptance (Linux packages), job 158333187838](https://github.com/weaveplatform/artifactweave/actions/runs/51257251261/job/158333187838) |
| SSO sign-in exists only while `native_login.enabled` is on with its origin (owner decision 16) | `TestAccNativeLoginSSOSQL` subtest `refusals/disabled`; `TestAccCrowdSSONativeSignIn` subtest `disabled` (provider absent, 404); `TestAccSAMLLoginOriginsEnforced`; `TestAccOAuthLoginOriginsEnforced` | `test/server/access/native_login_sso_test.go`, `test/server/access/crowd_sso_test.go`, `test/server/access/saml_login_test.go`, `test/server/access/oauth_login_test.go` | [Go acceptance (Linux packages), job 158333187838](https://github.com/weaveplatform/artifactweave/actions/runs/51257251261/job/158333187838) |
| Transient external users are refused native approval with a page message (owner decision 13) | `TestAccNativeLoginSSOSQL` subtest `refusals/transient`; `TestAccCrowdSSONativeSignIn` subtest `transient`; features `A transient SAML user is refused native approval with a message`, `A transient OAuth user is refused native approval with a message` | `test/server/access/native_login_sso_test.go`, `test/server/access/crowd_sso_test.go`; `test/acceptance/features/native_login.feature` | [Go acceptance (Linux packages), job 158333187838](https://github.com/weaveplatform/artifactweave/actions/runs/51257251261/job/158333187838); features: [Go acceptance (Linux, native clients), job 158333188048](https://github.com/weaveplatform/artifactweave/actions/runs/51257251261/job/158333188048) |
| SAML signs users in and maps groups (add-only, owner decision 19) | `TestAccSAMLLoginSignIn`, `TestAccSAMLLoginLDAPGroups`, `TestAccSAMLLoginAutoRedirect`, `TestAccSAMLLoginLegacyACS`, `TestAccSAMLLoginSignOut` | `test/server/access/saml_login_test.go` | [Go acceptance (Linux packages), job 158333187838](https://github.com/weaveplatform/artifactweave/actions/runs/51257251261/job/158333187838) |
| OAuth signs users in for each provider type, at the one callback path every type shares (R9; research 44, XR-15) | `TestAccOAuthLoginSignIn`, one subtest per kind: `openid-issuer`, `openid-mock`, `google`, `github`, `github-enterprise`, `cloudfoundry`, each on `sqlite` and `postgres`; `TestAccOAuthLoginCreatedAfterStart`; `TestAccOAuthLoginRefusals` subtest `shared-callback-keeps-type` | `test/server/access/oauth_login_test.go` | [Go acceptance (Linux packages), job 158333187838](https://github.com/weaveplatform/artifactweave/actions/runs/51257251261/job/158333187838) |
| OAuth access mapping is permissions granted to the signed-in user. Group mapping is not claimed for OAuth (R9) | `TestAccOAuthLoginSignIn` (the signed-in user's own permissions apply); no group-mapping test exists or is claimed | `test/server/access/oauth_login_test.go` | [Go acceptance (Linux packages), job 158333187838](https://github.com/weaveplatform/artifactweave/actions/runs/51257251261/job/158333187838) |
| Crowd signs users in and maps groups, persisted and provider-owned (owner decision 12, add-only under owner decision 19) | `TestAccCrowdLogin`, `TestAccCrowdLoginGroupsPublished`, `TestAccCrowdSSONativeSignIn`; features: crowd.feature `A Crowd user downloads with the JFrog CLI through a Crowd group`, `A Crowd user approves npm web login with the Crowd password` | `test/server/access/crowd_login_test.go`, `test/server/access/crowd_sso_test.go`; `test/acceptance/features/crowd.feature` | [Go acceptance (Linux packages), job 158333187838](https://github.com/weaveplatform/artifactweave/actions/runs/51257251261/job/158333187838); features: [Go acceptance (Linux, native clients), job 158333188048](https://github.com/weaveplatform/artifactweave/actions/runs/51257251261/job/158333188048) |
| HTTP SSO signs users in and maps LDAP groups | `TestAccHTTPSSOLogin`, `TestAccHTTPSSOLoginLDAPGroups`; feature: http-sso.feature `The JFrog CLI downloads through the trusted proxy as the proxied user` | `test/server/access/httpsso_login_test.go`; `test/acceptance/features/http-sso.feature` | [Go acceptance (Linux packages), job 158333187838](https://github.com/weaveplatform/artifactweave/actions/runs/51257251261/job/158333187838); features: [Go acceptance (Linux, native clients), job 158333188048](https://github.com/weaveplatform/artifactweave/actions/runs/51257251261/job/158333188048) |
| No assertion signs in an existing admin-privileged internal user of the same name (owner decision 11, extended to every realm by owner decision 20) | `TestAccCrowdLoginAdminNameRefused`, `TestAccHTTPSSOLoginAdminNameRefused`, `TestAccSAMLLoginSignIn` (assertion naming `admin` refused, `admin` unchanged), `TestAccOAuthLoginSignIn` (administrator-named identity refused), `TestUnitExternalRefusals`, `TestUnitExternalLinking`; feature: http-sso.feature `A proxied header naming the internal administrator is refused` | `test/server/access/crowd_login_test.go`, `test/server/access/httpsso_login_test.go`, `test/server/access/saml_login_test.go`, `test/server/access/oauth_login_test.go`, `internal/access/core/authn/external_test.go`; `test/acceptance/features/http-sso.feature` | [Go acceptance (Linux packages), job 158333187838](https://github.com/weaveplatform/artifactweave/actions/runs/51257251261/job/158333187838); [Go unit tests (ubuntu-latest), job 158333187963](https://github.com/weaveplatform/artifactweave/actions/runs/51257251261/job/158333187963); features: [Go acceptance (Linux, native clients), job 158333188048](https://github.com/weaveplatform/artifactweave/actions/runs/51257251261/job/158333188048) |
| Negative SAML signature cases fail closed (wrong signature, wrapped assertion (XSW), unsigned, SHA-1) | `TestAccSAMLLoginRefusals` subtests `wrong-signature`, `wrapped-assertion`, `unsigned`, `sha1`; `TestUnitSAMLLoginFaults` | `test/server/access/saml_login_test.go`, `internal/access/adapters/saml/` | [Go acceptance (Linux packages), job 158333187838](https://github.com/weaveplatform/artifactweave/actions/runs/51257251261/job/158333187838); [Go unit tests (ubuntu-latest), job 158333187963](https://github.com/weaveplatform/artifactweave/actions/runs/51257251261/job/158333187963) |
| Negative OAuth signature cases fail closed (`alg: none`, HS256, unknown and rotated `kid`; JWKS fetched fresh, decision 28) | `TestAccOAuthLoginRefusals` subtests `alg-none`, `hs256`, `unknown-kid`, `rotated-key`, `rotation-accepted` | `test/server/access/oauth_login_test.go` | [Go acceptance (Linux packages), job 158333187838](https://github.com/weaveplatform/artifactweave/actions/runs/51257251261/job/158333187838) |
| Negative issuer and audience cases fail closed | `TestAccSAMLLoginRefusals` subtests `wrong-issuer`, `wrong-audience`, `wrong-in-response-to`, `wrong-destination`; `TestAccOAuthLoginRefusals` subtests `wrong-issuer`, `wrong-audience`, `wrong-azp`, `wrong-nonce` | `test/server/access/saml_login_test.go`, `test/server/access/oauth_login_test.go` | [Go acceptance (Linux packages), job 158333187838](https://github.com/weaveplatform/artifactweave/actions/runs/51257251261/job/158333187838) |
| Proxy spoofing fails closed | `TestAccHTTPSSOLoginSpoofing`, `TestUnitHTTPSSOMiddleware`, `TestUnitNoRealIP`, `TestUnitNoRealIPDetects`; feature: http-sso.feature `A direct request carrying REMOTE_USER is anonymous` | `test/server/access/httpsso_login_test.go`, `internal/access/adapters/httpsso/middleware_test.go`, `internal/layout/realip_test.go`; `test/acceptance/features/http-sso.feature` | [Go acceptance (Linux packages), job 158333187838](https://github.com/weaveplatform/artifactweave/actions/runs/51257251261/job/158333187838); [Go unit tests (ubuntu-latest), job 158333187963](https://github.com/weaveplatform/artifactweave/actions/runs/51257251261/job/158333187963); features: [Go acceptance (Linux, native clients), job 158333188048](https://github.com/weaveplatform/artifactweave/actions/runs/51257251261/job/158333188048) |
| MFA cases fail closed (code needed, replay refused, Basic refused while the token works, SSO exempt) | `TestAccMFAEnrolmentSQL`, `TestAccNativeLoginMFASQL`, `TestAccNativeLoginMFASSOExemptSQL`, `TestAccCrowdLoginMFA`, `TestUnitMFAReplay`, `TestUnitMFAFailsClosed`; features: mfa.feature `npm approval needs the enrolled user's code`, `A code is accepted once`, `The password is refused on the API while an access token works`, `An administrator resets an enrolment` | `test/server/access/mfa_test.go`, `internal/access/core/federated/mfa_test.go`; `test/acceptance/features/mfa.feature` | [Go acceptance (Linux packages), job 158333187838](https://github.com/weaveplatform/artifactweave/actions/runs/51257251261/job/158333187838); [Go unit tests (ubuntu-latest), job 158333187963](https://github.com/weaveplatform/artifactweave/actions/runs/51257251261/job/158333187963); features: [Go acceptance (Linux, native clients), job 158333188048](https://github.com/weaveplatform/artifactweave/actions/runs/51257251261/job/158333188048) |
| Session expiry fails closed (idle 30 minutes, absolute 8 hours, revalidation) | `TestAccNativeLoginSSOSQL` subtest `second_approval_without_idp` (idle lifetime ends adoption), `TestUnitNativeLoginSSOSessionLifetimes` (absolute lifetime), `TestAccCrowdSSONativeSignIn` subtest `revalidate` | `test/server/access/native_login_sso_test.go`, `test/server/access/crowd_sso_test.go`, `internal/access/core/session/sso_test.go` | [Go acceptance (Linux packages), job 158333187838](https://github.com/weaveplatform/artifactweave/actions/runs/51257251261/job/158333187838); [Go unit tests (ubuntu-latest), job 158333187963](https://github.com/weaveplatform/artifactweave/actions/runs/51257251261/job/158333187963) |
| Identity-provider failure and local-admin recovery (decision 32 for Crowd) | `TestAccCrowdLoginUnavailable`, `TestAccSAMLLoginRefusals`, `TestAccOAuthLoginRefusals`, `TestAccSAMLLoginInternalPasswordDefault`, `TestAccOAuthLoginInternalPasswordDefault`; feature: crowd.feature `The administrator token works while Crowd is down` | `test/server/access/crowd_login_test.go`, `test/server/access/saml_login_test.go`, `test/server/access/oauth_login_test.go`; `test/acceptance/features/crowd.feature` | [Go acceptance (Linux packages), job 158333187838](https://github.com/weaveplatform/artifactweave/actions/runs/51257251261/job/158333187838); features: [Go acceptance (Linux, native clients), job 158333188048](https://github.com/weaveplatform/artifactweave/actions/runs/51257251261/job/158333188048) |
| Workload OIDC exchange stays distinct from human OAuth | `TestAccOAuthLoginWorkloadSeparation`, `TestAccOIDCExchange` | `test/server/access/oauth_login_test.go`, `test/server/access/oidc_test.go` | [Go acceptance (Linux packages), job 158333187838](https://github.com/weaveplatform/artifactweave/actions/runs/51257251261/job/158333187838) |
| No mode is satisfied by stored settings or a 501: the P21 keys of `implemented` in `internal/app/stub_test.go`, each beside the sign-in test whose run reaches its settings with the provider enabled | `GET /artifactory/api/oauth` → `TestAccOAuthLoginSignIn`; `GET`, `PUT /access/api/v1/crowd` → `TestAccCrowdLogin`; `GET`, `POST /access/api/v1/saml`, `GET`, `PUT /access/api/v1/saml/general_settings`, `GET`, `PUT`, `DELETE /access/api/v1/saml/{name}` → `TestAccSAMLLoginSignIn`; `GET`, `PUT /access/api/v1/httpsso` → `TestAccHTTPSSOLogin`; `DELETE /access/api/v1/auth/mfa/{username}/status` → `TestAccMFAEnrolmentSQL` subtest `admin_reset`. `TestAccStatusTableCoversImplemented` and `TestAccUnimplementedOperationsAnswer501` pass on the same tree | `internal/app/stub_test.go`, `internal/app/status_test.go`, and the sign-in files above | [Go acceptance (Linux packages), job 158333187838](https://github.com/weaveplatform/artifactweave/actions/runs/51257251261/job/158333187838) (`internal/app` package) |
| The four Terraform settings resources apply, plan empty and destroy | Conformance scenario `deploy/artifactweave/terraform/enterprise-authentication` (not a Go test); guard `TestUnitEnterpriseAuthenticationProviderScenarioIsRequired` | `test/terraform/run.sh`, `test/terraform/check-enterprise-authentication.py`, `tools/citestselection/enterprise_authentication_test.go` | [Terraform provider conformance, job 158333188064](https://github.com/weaveplatform/artifactweave/actions/runs/51257251261/job/158333188064): `enterprise-authentication --check created: PASS`, `--check updated: PASS`, `--import-plan: PASS`, `--deleted: PASS`, `--secrets: PASS (20 files)` |
| The full workflow and the literal `make gate` pass on merged main | The dispatched full workflow. The literal `make gate` is replaced by the maintainer's acceptance of the hosted run; see [Merged-main gate](#merged-main-gate) | `.github/workflows/quality-gate.yml`, `Makefile` | [Run 51380579662](https://github.com/weaveplatform/artifactweave/actions/runs/51380579662) on `main` at `06899ba6f`: 25 jobs succeeded, 2 skipped; [Quality gate](https://github.com/weaveplatform/artifactweave/actions/runs/51380579662/job/158795316361) and [Coverage gate](https://github.com/weaveplatform/artifactweave/actions/runs/51380579662/job/158794383586) succeeded |

### Local test run

On `be6c16870` (`main` on 2026-12-23), macOS arm64, Go 1.27.5, Docker Desktop, `GOWORK=off`:

```
go test -count=1 -v -timeout=40m ./test/server/access/
  ok  github.com/weaveplatform/artifactweave/test/server/access  192.589s   (216 top-level PASS lines, no FAIL)
go test -count=1 -v ./internal/access/adapters/httpsso ./internal/layout ./internal/access/core/federated \
  ./internal/access/core/authn ./internal/access/core/session ./internal/access/adapters/saml \
  ./internal/access/adapters/oidcidp ./internal/access/adapters/crowd ./internal/access/adapters/http/login
  ok on all nine packages
go test -count=1 -v -run 'TestAccUnimplementedOperationsAnswer501|TestAccStatusTableCoversImplemented' ./internal/app
  --- PASS: TestAccStatusTableCoversImplemented, --- PASS: TestAccUnimplementedOperationsAnswer501
```

Every Go test named in the matrix has its own `--- PASS: <name> ` line in that output. The Terraform scenario
and the godog scenarios did not run locally: they need the pinned Terraform, npm and client images that CI
builds on Linux.

## Criterion status

| Criterion | Status |
|---|---|
| Native npm and Terraform browser login, local password | Met |
| The same through SAML and OAuth sessions | Met. The `native_login.feature` scenarios are proven by their job passing, because the hosted log names no scenario |
| Invalid, replayed or expired approvals fail | Met |
| Owner decisions 11, 12, 13 and 16 | Met |
| SAML, each OAuth provider type, Crowd and HTTP SSO sign in and map access | Met. OAuth maps permissions only (R9). Groups are add-only for every provider (decision 19) |
| Negative signature, issuer/audience, proxy-spoofing, MFA and session-expiry cases fail closed | Met |
| The four Terraform settings resources apply, plan empty and destroy | Met by the #2653 hosted run. Not run locally |
| No mode satisfied by stored settings or a 501 | Met |
| Login does not need the future console | Met: server-rendered pages, no JavaScript |
| The full workflow and the literal `make gate` pass on merged main | Met by [run 51380579662](https://github.com/weaveplatform/artifactweave/actions/runs/51380579662), with the maintainer's acceptance of the hosted run in place of the local `make gate` |

## Epic acceptance

| Epic | Check | Evidence |
|---|---|---|
| [ID](https://github.com/weaveplatform/artifactweave/issues/2617) | External identities publish under one rule. Sessions, approval and MFA work | ID-02 to ID-04 rows in [Tasks](#tasks). `TestAccNativeLoginSSOSQL`, `TestAccMFAEnrolmentSQL` |
| [SAML](https://github.com/weaveplatform/artifactweave/issues/2618) | Settings managed. Sign-in refuses every QUA-01 SAML fault | SAML-01 and SAML-02 rows. `TestAccSAMLLoginSignIn`, `TestAccSAMLLoginRefusals` |
| [OAUTH](https://github.com/weaveplatform/artifactweave/issues/2619) | Settings managed. Sign-in per provider type. End-session and back-channel logout | OAUTH-01 and OAUTH-02 rows. `TestAccOAuthLoginSignIn`, `TestAccOAuthLoginLogout` |
| [CRWD](https://github.com/weaveplatform/artifactweave/issues/2620) | Settings managed. Password and SSO-cookie sign-in. Groups | CRWD-01 and CRWD-02 rows. `TestAccCrowdLogin`, `TestAccCrowdSSONativeSignIn` |
| [HSSO](https://github.com/weaveplatform/artifactweave/issues/2621) | Settings and trusted-proxy policy. Spoofed headers refused | HSSO-01 and HSSO-02 rows. `TestAccHTTPSSOLoginSpoofing` |
| [QUA](https://github.com/weaveplatform/artifactweave/issues/2622) | Controlled providers, Terraform resources, this record | QUA-01 and QUA-02 rows. QUA-03 is this record; the gate row is closed |

The gate row is closed. The epics and the baseline are for the maintainer to close.

## Merged-main gate

**Passed on `main`.** The maintainer's direction on 2026-12-23 was to dispatch the full workflow and, later, to
accept the hosted run in place of the literal `make gate`. [Run 51380579662](https://github.com/weaveplatform/artifactweave/actions/runs/51380579662) is a
`workflow_dispatch` run of `quality-gate.yml` on `main` at `06899ba6f` (the 0.8.0 release commit, which holds every
P21 pull request and the fixes listed under [Earlier attempts](#earlier-attempts)). 25 jobs succeeded and 2 were skipped.
Coverage on the merged profile: total 95.1% (148831 of 156523 statements), every package at or above 90%.

| Job ID | Job | Conclusion |
|---|---|---|
| [158749307713](https://github.com/weaveplatform/artifactweave/actions/runs/51380579662/job/158749307713) | Select CI tests | success |
| [158750874691](https://github.com/weaveplatform/artifactweave/actions/runs/51380579662/job/158750874691) | Go unit tests (macos-latest) | success |
| [158750875012](https://github.com/weaveplatform/artifactweave/actions/runs/51380579662/job/158750875012) | Go acceptance (Linux, multi-instance peers) | success |
| [158750875067](https://github.com/weaveplatform/artifactweave/actions/runs/51380579662/job/158750875067) | Lint (blocking) | success |
| [158750875071](https://github.com/weaveplatform/artifactweave/actions/runs/51380579662/job/158750875071) | Go acceptance (Linux, peer protocol and distribution) | success |
| [158750875086](https://github.com/weaveplatform/artifactweave/actions/runs/51380579662/job/158750875086) | Go acceptance (Windows, SQLite paths) | success |
| [158750875104](https://github.com/weaveplatform/artifactweave/actions/runs/51380579662/job/158750875104) | Go unit tests (windows-latest) | success |
| [158750875181](https://github.com/weaveplatform/artifactweave/actions/runs/51380579662/job/158750875181) | Go acceptance (Linux, peer restores) | success |
| [158750875190](https://github.com/weaveplatform/artifactweave/actions/runs/51380579662/job/158750875190) | Spec parity (JFrog oracle) | success |
| [158750875203](https://github.com/weaveplatform/artifactweave/actions/runs/51380579662/job/158750875203) | Go acceptance (Linux, NuGet native clients) | success |
| [158750875228](https://github.com/weaveplatform/artifactweave/actions/runs/51380579662/job/158750875228) | Terraform provider conformance (pinned JFrog apply, plan, destroy) | success |
| [158750875237](https://github.com/weaveplatform/artifactweave/actions/runs/51380579662/job/158750875237) | Go unit tests (ubuntu-latest) | success |
| [158750875274](https://github.com/weaveplatform/artifactweave/actions/runs/51380579662/job/158750875274) | Go acceptance tests (Linux packages) | success |
| [158750875324](https://github.com/weaveplatform/artifactweave/actions/runs/51380579662/job/158750875324) | Go acceptance (Linux, native clients without images) | success |
| [158750875340](https://github.com/weaveplatform/artifactweave/actions/runs/51380579662/job/158750875340) | Go acceptance (Linux, JVM client recipes) | success |
| [158750875358](https://github.com/weaveplatform/artifactweave/actions/runs/51380579662/job/158750875358) | govulncheck | success |
| [158750875382](https://github.com/weaveplatform/artifactweave/actions/runs/51380579662/job/158750875382) | Cross-compile | success |
| [158750875405](https://github.com/weaveplatform/artifactweave/actions/runs/51380579662/job/158750875405) | Go acceptance (Linux, Conan 1 and 2 clients) | success |
| [158750875460](https://github.com/weaveplatform/artifactweave/actions/runs/51380579662/job/158750875460) | Go acceptance (Linux, Gradle informational) | success |
| [158750875531](https://github.com/weaveplatform/artifactweave/actions/runs/51380579662/job/158750875531) | Terraform deployment checks (fmt, validate, tflint, trivy, mocked tests, docs) | success |
| [158750875641](https://github.com/weaveplatform/artifactweave/actions/runs/51380579662/job/158750875641) | Go acceptance (Linux, native clients) | success |
| [158750875681](https://github.com/weaveplatform/artifactweave/actions/runs/51380579662/job/158750875681) | OCI conformance | success |
| [158750876121](https://github.com/weaveplatform/artifactweave/actions/runs/51380579662/job/158750876121) | Release image proof / Release image (smoke list, Terraform scenarios) | success |
| [158750878444](https://github.com/weaveplatform/artifactweave/actions/runs/51380579662/job/158750878444) | Documentation checks | skipped |
| [158794383586](https://github.com/weaveplatform/artifactweave/actions/runs/51380579662/job/158794383586) | Coverage gate (≥95% total, ≥90% per package) | success |
| [158794387729](https://github.com/weaveplatform/artifactweave/actions/runs/51380579662/job/158794387729) | Affected-package coverage (≥90% changed packages) | skipped |
| [158795316361](https://github.com/weaveplatform/artifactweave/actions/runs/51380579662/job/158795316361) | Quality gate | success |

The literal `make gate` did not pass locally and is not part of this evidence. Two runs on macOS arm64 (at
`580c14ca` and `d6aea6d2`) ended in `accept-go` with no failed assertion: `internal/app`, `test/server/access` and
`test/server/artifacts` reached the target's 15-minute package timeout in both, and
`internal/artifacts/adapters/sql` in the second. The first ran beside other test suites; the second ran alone.

The table below is the [#2653 pull-request run](https://github.com/weaveplatform/artifactweave/actions/runs/51257251261) on head `1299bfe96`, kept for reference. It is a
`pull_request` run with the selected-test profile; the dispatched run above is the evidence the criterion asks for.

| Job ID | Job | Conclusion |
|---|---|---|
| [158331624068](https://github.com/weaveplatform/artifactweave/actions/runs/51257251261/job/158331624068) | Select CI tests | success |
| [158333187838](https://github.com/weaveplatform/artifactweave/actions/runs/51257251261/job/158333187838) | Go acceptance tests (Linux packages) | success |
| [158333187909](https://github.com/weaveplatform/artifactweave/actions/runs/51257251261/job/158333187909) | Go acceptance (Windows, SQLite paths) | success |
| [158333187985](https://github.com/weaveplatform/artifactweave/actions/runs/51257251261/job/158333187985) | Go acceptance (Linux, multi-instance peers) | success |
| [158333188010](https://github.com/weaveplatform/artifactweave/actions/runs/51257251261/job/158333188010) | Go acceptance (Linux, peer restores) | success |
| [158333188027](https://github.com/weaveplatform/artifactweave/actions/runs/51257251261/job/158333188027) | Go acceptance (Linux, peer protocol and distribution) | success |
| [158333188048](https://github.com/weaveplatform/artifactweave/actions/runs/51257251261/job/158333188048) | Go acceptance (Linux, native clients) | success |
| [158333188120](https://github.com/weaveplatform/artifactweave/actions/runs/51257251261/job/158333188120) | Go acceptance (Linux, JVM client recipes) | success |
| [158333188146](https://github.com/weaveplatform/artifactweave/actions/runs/51257251261/job/158333188146) | Go acceptance (Linux, Conan 1 and 2 clients) | success |
| [158333188234](https://github.com/weaveplatform/artifactweave/actions/runs/51257251261/job/158333188234) | Go acceptance (Linux, NuGet native clients) | success |
| [158333188225](https://github.com/weaveplatform/artifactweave/actions/runs/51257251261/job/158333188225) | Go acceptance (Linux, Gradle informational) | success |
| [158333187963](https://github.com/weaveplatform/artifactweave/actions/runs/51257251261/job/158333187963) | Go unit tests (ubuntu-latest) | success |
| [158333188142](https://github.com/weaveplatform/artifactweave/actions/runs/51257251261/job/158333188142) | Go unit tests (macos-latest) | success |
| [158333187841](https://github.com/weaveplatform/artifactweave/actions/runs/51257251261/job/158333187841) | Go unit tests (windows-latest) | success |
| [158333188064](https://github.com/weaveplatform/artifactweave/actions/runs/51257251261/job/158333188064) | Terraform provider conformance (pinned JFrog apply, plan, destroy) | success |
| [158333187988](https://github.com/weaveplatform/artifactweave/actions/runs/51257251261/job/158333187988) | Terraform deployment checks (fmt, validate, tflint, trivy, mocked tests, docs) | success |
| [158333188085](https://github.com/weaveplatform/artifactweave/actions/runs/51257251261/job/158333188085) | Spec parity (JFrog oracle) | success |
| [158333188086](https://github.com/weaveplatform/artifactweave/actions/runs/51257251261/job/158333188086) | Cross-compile | success |
| [158333188235](https://github.com/weaveplatform/artifactweave/actions/runs/51257251261/job/158333188235) | Lint (blocking) | success |
| [158333187829](https://github.com/weaveplatform/artifactweave/actions/runs/51257251261/job/158333187829) | govulncheck | success |
| [158333188029](https://github.com/weaveplatform/artifactweave/actions/runs/51257251261/job/158333188029) | OCI conformance | success |
| [158333188345](https://github.com/weaveplatform/artifactweave/actions/runs/51257251261/job/158333188345) | Release image proof / Release image (smoke list, Terraform scenarios) | success |
| [158333190695](https://github.com/weaveplatform/artifactweave/actions/runs/51257251261/job/158333190695) | Documentation checks | skipped |
| [158375036960](https://github.com/weaveplatform/artifactweave/actions/runs/51257251261/job/158375036960) | Coverage gate (≥95% total, ≥90% per package) | success |
| [158375038910](https://github.com/weaveplatform/artifactweave/actions/runs/51257251261/job/158375038910) | Affected-package coverage (≥90% changed packages) | skipped |
| [158375841413](https://github.com/weaveplatform/artifactweave/actions/runs/51257251261/job/158375841413) | Quality gate | success |

### Earlier attempts

- [Run 51254947684](https://github.com/weaveplatform/artifactweave/actions/runs/51254947684), the #2651 head: `Go acceptance tests (Linux packages)` was cancelled, so the
  coverage gate and the Quality gate failed. The cause is the pull request merging while the run was in progress.
  It was not rerun. The #2653 run above covers the same code.
- [Run 51289327542](https://github.com/weaveplatform/artifactweave/actions/runs/51289327542), dispatched on `main` at `361dd7c2`: failed. A fixture port
  race failed `TestAccImageFixtureCleansUpPeerContainers` ([#2677](https://github.com/weaveplatform/artifactweave/pull/2677)), and the native-clients job without
  images waited for an image it never builds ([#2674](https://github.com/weaveplatform/artifactweave/pull/2674)).
- [Run 51330664883](https://github.com/weaveplatform/artifactweave/actions/runs/51330664883), at `580c14ca`: the coverage gate found no `cover-accept` artifact, because
  both native-client jobs uploaded under one name ([#2712](https://github.com/weaveplatform/artifactweave/pull/2712)).
- [Run 51344477931](https://github.com/weaveplatform/artifactweave/actions/runs/51344477931), at `c96fb1b0`: test selection stopped on a stale client-recipe evidence
  lock, left by #2712 ([#2714](https://github.com/weaveplatform/artifactweave/pull/2714)).
- The release pull request's [run 51347094535](https://github.com/weaveplatform/artifactweave/actions/runs/51347094535): `test/terraform/imagefixture` at 89.9%, below the
  per-package floor ([#2718](https://github.com/weaveplatform/artifactweave/pull/2718)). One earlier run of that pull request failed
  `TestAccFederatedMonitoringSQLite` on a federation race ([#2710](https://github.com/weaveplatform/artifactweave/pull/2710); the part not fixed is [#2711](https://github.com/weaveplatform/artifactweave/issues/2711)).
- [Run 51365221074](https://github.com/weaveplatform/artifactweave/actions/runs/51365221074), at `b4b28bdb`: `Go acceptance tests (Linux packages)` reached its
  60-minute job limit with no failed test. The same job took 34 minutes on the release pull request and 59 minutes
  in the passing run above.
- Local `make gate`: two runs, neither passed; see above.

## Inferred answers

Every `Choice` row of [research 44](https://github.com/weaveplatform/artifactweave/blob/main/docs/research/44-external-identity-sessions-mfa.md)
that a P21 ticket implemented, with the owner decision that settled it where there is one. The owner decisions are
comments on [#2616](https://github.com/weaveplatform/artifactweave/issues/2616):
[round 4](https://github.com/weaveplatform/artifactweave/issues/2616#issuecomment-7915577361) (decisions 18 to 21),
[round 5](https://github.com/weaveplatform/artifactweave/issues/2616#issuecomment-7931935851) (22, 23),
[round 6](https://github.com/weaveplatform/artifactweave/issues/2616#issuecomment-7942425668) (24, 25),
[round 7](https://github.com/weaveplatform/artifactweave/issues/2616#issuecomment-7947386659) (26 to 28),
[round 8](https://github.com/weaveplatform/artifactweave/issues/2616#issuecomment-7958930380) (29 to 31) and
[round 9](https://github.com/weaveplatform/artifactweave/issues/2616#issuecomment-7959070151) (32 to 35).

| Answer | Research row | Comment |
|---|---|---|
| A stored administrator of any other realm, LDAP included, is never linked | XR-04 | Decisions 11 and 20 |
| Disabled, locked, invited or deleted users are refused after the provider answers | XR-07 | ID-02, [#2629](https://github.com/weaveplatform/artifactweave/issues/2629) |
| Local-admin recovery is the administrator token or the internal password switch | XR-09 | ADR 0019 Constraints |
| Provider failure answers one 401 page and counts toward no lock | XR-10 | Decisions 25, 32 and 33 |
| Browser SSO session: 30 minutes idle, 8 hours absolute, cookie `aw_sso_session` | XR-11 | Decision 16 |
| Logout ends the session, leaves an approved login redeemable and revokes no token. OIDC end-session and back-channel logout, no front-channel | XR-12 | Decision 26 |
| A provider change ends its sessions. An approved login fails at redemption | XR-13 | Decision 23 |
| Flow binding by `aw_sso_state`, SameSite=Lax, checked on the completion GET | XR-14 | Decision 22 |
| Realms allowed to approve native logins | XR-16 | Decisions 4 and 13 |
| Groups from a sign-in are add-only | XR-06 | Decision 19 |
| TOTP parameters, secret shown once, no recovery codes, a used step refused | XR-19, XR-20 | Decision 8, ID-04 [#2631](https://github.com/weaveplatform/artifactweave/issues/2631) |
| MFA reset by REST only, answering 204 (unconfirmed against 7.161.26) | XR-21 | Decisions 18 and 34 |
| The MFA switch is `mfa.enabled` | XR-18 | Decision 35 |
| MFA is instance-local under federation | XR-24 | Decision 15 |
| Trusted proxies are the setting `http_sso.trusted_proxies`. An empty list answers 400 only when `proxied` is explicitly set true | research 05 § HTTP SSO login | Decision 24 |
| A locked or disabled proxied user gets 401 | research 05 § HTTP SSO login | Decision 25 |
| HTTP SSO header handling: the TCP peer decides, and `X-Forwarded-For`, `Forwarded` and `X-Real-IP` never do | research 05 § HTTP SSO login | HSSO-02, [#2635](https://github.com/weaveplatform/artifactweave/issues/2635) |
| Crowd validation factors: only `remote_address`, the raw TCP peer | research 05 § Crowd login | CRWD-02, [#2634](https://github.com/weaveplatform/artifactweave/issues/2634) |
| Google is verified through its ID token, and the JWKS is fetched on every sign-in | XR-03 | Decisions 27 and 28 |
| SAML `ldap_group_settings` is built, the legacy ACS answers 307 and `auto_redirect` takes effect | XR-15 | Decisions 29 to 31 |

## Differences from the issue text

- **Test names.** Names that the issue left generic resolve to `TestAccSAMLLoginNativeApproval` (SAML-02),
  `TestAccOAuthLoginNativeApproval` (OAUTH-02) and `TestAccNativeLoginSSOSQL` (ID-03, provider-neutral).
  Crowd's subtests use underscores (`unknown_token`, `password_form`). ID-02's publication proof is
  `TestUnitExternalRefusals` and `TestUnitExternalLinking`, not an acceptance test.
- **One OAuth callback path.** Every provider type, Google included, uses `/artifactory/api/oauth2/loginResponse`
  and the flow record names the provider and its type (research 44, XR-15;
  [#2671](https://github.com/weaveplatform/artifactweave/issues/2671)). Google's former
  `/artifactory/api/auth/oauth2/loginResponse` is not served. `TestUnitOAuthLoginSharedCallback` and
  `TestAccOAuthLoginRefusals` subtest `shared-callback-keeps-type` prove each state is verified as its own type's.
- **Group mapping is add-only** for every provider (decision 19), so "maps groups" never includes removal.
  Removal belongs to P22.
- **SAML's SP entity ID is `native_login.origin`** ([#2652](https://github.com/weaveplatform/artifactweave/pull/2652)), as research 44 XR-15 records.
- **Flow binding** is the Lax `aw_sso_state` cookie checked on the completion page (decision 22).
- **Crowd with an unknown token** answers a 401 page (decision 33).
- **The per-test evidence in the tables above is a pull-request run**, whose Go logs carry no `--- PASS` lines. The gate evidence is the dispatched run on `main`.
- **The status line** reads "Qualified on merged main" now that the gate row is closed.
- **ADR 0019** carried four stale P21 statements. See the next section.

## ADR 0019 decision

Checked at `be6c16870`. `docs/research/decisions/0019-human-authentication-tiers.md` still said
"its implementing tickets are pending" (status line), "**Not delivered (owner: P21).**" (the P21 mode paragraph),
"OAuth sign-in and SCIM currently answer `501`" and "until ID-04 an account recorded as MFA=ENABLED was refused".
All four were stale, because OAUTH-02 and ID-04 had merged. This pull request corrects them. The two tickets that merged
without updating them were [#2651](https://github.com/weaveplatform/artifactweave/pull/2651) and [#2653](https://github.com/weaveplatform/artifactweave/pull/2653). It is the same kind of defect as the
ticket's own scope, so it is fixed here and no new issue is filed.

## Receiving phases

- **P22** builds SCIM on ID-02's external identities and on decision 19's add-only groups. Authoritative group
  reconciliation and removal are P22's.
- **P28** owns the authorization row moved out of P21 (decision 1).
- **P35** owns shared HA sessions (ruling R2). P21 sessions, approvals and SSO state live in one process, and a restart ends them.
- **P39** builds the web console on the browser foundation ID-03 leaves: server-rendered approval pages, the SSO session cookie and the provider ports.
- **Open captures.** Research 44 § Open facts lists the vendor facts that need a live Artifactory 7.x capture before P21
  claims parity, including the 204 on MFA reset. They stay with the live-comparison work.
