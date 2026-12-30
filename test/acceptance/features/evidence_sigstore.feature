@jf @evidence
Feature: JFrog CLI uploads Sigstore bundles
  The pinned jf client uploads a Sigstore bundle as evidence about a file,
  and the server says whether it is verified: only when its certificate
  checks out against the server's trust root file and a signer rule names
  who signed it. The scenario's own certificate authority and transparency
  log make the root and sign the bundles. The scenario never runs
  jf evd verify, which fetches the public trust root over the network and
  does not ask who signed.

  Scenario Outline: A Sigstore bundle is verified only for a trusted signer
    Given the JFrog CLI is available
    # The server reads the trust root file once, when it starts.
    And the registry is running on "<backend>" and trusts the Sigstore signer "https://ci.evidence.test/release"
    # Every evd command refuses a server configured with a password.
    When I POST "/access/api/v1/tokens" as admin with body:
      """
      {"expires_in":3600}
      """
    Then the response status is 200
    And I keep the JSON field "access_token" of the response as "admin-token"
    When I run jf "config add evd --url {platform} --artifactory-url {url} --access-token {admin-token} --interactive=false"
    Then the command succeeds
    When I PUT "/artifactory/api/repositories/evd-sigstore" as admin with body:
      """
      {"rclass": "local", "packageType": "generic"}
      """
    Then the response status is 200
    When I PUT "/artifactory/evd-sigstore/app/first.txt" as admin with body:
      """
      the application
      """
    Then the response status is 201
    When I PUT "/artifactory/evd-sigstore/app/second.txt" as admin with body:
      """
      the application
      """
    Then the response status is 201
    # The same authority issued both certificates; only the first names the
    # signer of the server's rule.
    Given a Sigstore bundle "trusted.sigstore.json" about a file of content "the application", signed by "https://ci.evidence.test/release"
    And a Sigstore bundle "other.sigstore.json" about a file of content "the application", signed by "https://ci.evidence.test/other"
    When I run jf "evd create --sigstore-bundle {dir}/trusted.sigstore.json --subject-repo-path evd-sigstore/app/first.txt"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    When I run jf "evd create --sigstore-bundle {dir}/other.sigstore.json --subject-repo-path evd-sigstore/app/second.txt"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    When I run jf "evd get --subject-repo-path evd-sigstore/app/first.txt --format json --output {dir}/first.json"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    When I read the JSON file "first.json"
    Then the JSON field "result.evidence" has 1 entries
    And the JSON field "result.evidence.0.predicateType" equals "https://example.test/approval/v1"
    And the JSON field "result.evidence.0.verified" equals "true"
    When I run jf "evd get --subject-repo-path evd-sigstore/app/second.txt --format json --output {dir}/second.json"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    When I read the JSON file "second.json"
    Then the JSON field "result.evidence" has 1 entries
    And the JSON field "result.evidence.0.verified" equals "false"

    Examples:
      | backend |
      | sqlite  |

    @storage
    Examples: On PostgreSQL
      | backend  |
      | postgres |
