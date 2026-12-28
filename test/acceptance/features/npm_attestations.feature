@npm @npm_remote @npm_attestations @client_images
Feature: npm audit signatures verifies attestations from every repository class
  npm fetches an attested version's bundles from the registry it installs
  from, at the path of dist.attestations.url, and verifies each one against
  Sigstore's public roots (decision 0034, "Attestations"). Those roots sign
  nothing made for a test, so the package is a genuine one from the public
  registry (testdata/npm-attested). npm needs tuf-repo-cdn.sigstore.dev for
  the roots (docs/testing/npm.md).

  Scenario Outline: <npm> verifies the attestations a remote and a virtual relay
    Given the registry is running
    And the <npm> client can reach the registry
    And an npm upstream serves the genuine attested package
    When I PUT "/artifactory/api/repositories/npm-proxy" as admin with body:
      """
      {"rclass":"remote","packageType":"npm","url":"{upstream}"}
      """
    Then the response status is 200
    When I PUT "/artifactory/api/repositories/npm-all" as admin with body:
      """
      {"rclass":"virtual","packageType":"npm","repositories":["npm-proxy"]}
      """
    Then the response status is 200
    Given a file "package.json" with content:
      """
      {"name":"attested-consumer","version":"1.0.0","dependencies":{"abbrev":"3.0.0"}}
      """
    And a file ".npmrc" with expanded content:
      """
      registry={url}/api/npm/npm-proxy/
      //{host}/artifactory/api/npm/npm-proxy/:_auth={basicauth}
      """
    When I run npm "install --ignore-scripts"
    Then the command succeeds
    When I run npm "audit signatures"
    Then the command succeeds
    And the output contains "1 package has a verified registry signature"
    And the output contains "1 package has a verified attestation"
    And the server answered no request with 500 since the last command
    And the generic upstream received 1 GET requests for "/-/npm/v1/attestations/abbrev@3.0.0"
    Given a file ".npmrc" with expanded content:
      """
      registry={url}/api/npm/npm-all/
      //{host}/artifactory/api/npm/npm-all/:_auth={basicauth}
      """
    When I run npm "audit signatures"
    Then the command succeeds
    And the output contains "1 package has a verified registry signature"
    And the output contains "1 package has a verified attestation"
    And the server answered no request with 500 since the last command

    Examples:
      | npm    |
      | npm    |
      | npm 12 |

  Scenario Outline: <npm> verifies the provenance published to a local, and refuses a tampered bundle
    Given the registry is running
    And the <npm> client can reach the registry
    When I create the ECDSA key pair "npm-attested" with alias "npm-attested" as admin
    Then the response status is 201
    When I PUT "/artifactory/api/repositories/npm-local" as admin with body:
      """
      {"rclass":"local","packageType":"npm","primaryKeyPairRef":"npm-attested"}
      """
    Then the response status is 200
    When I PUT "/artifactory/api/repositories/npm-tampered" as admin with body:
      """
      {"rclass":"local","packageType":"npm","primaryKeyPairRef":"npm-attested"}
      """
    Then the response status is 200
    Given the genuine attested package and its provenance bundle are saved as "abbrev.tgz" and "provenance.json"
    And a file "package.json" with content:
      """
      {"name":"attested-consumer","version":"1.0.0","dependencies":{"abbrev":"3.0.0"}}
      """
    And a file ".npmrc" with expanded content:
      """
      registry={url}/api/npm/npm-local/
      //{host}/artifactory/api/npm/npm-local/:_auth={basicauth}
      """
    When I run npm "publish ./abbrev.tgz --provenance-file provenance.json --ignore-scripts"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    When I run npm "install --ignore-scripts"
    Then the command succeeds
    When I run npm "audit signatures"
    Then the command succeeds
    And the output contains "1 package has a verified registry signature"
    And the output contains "1 package has a verified attestation"
    And the server answered no request with 500 since the last command

    # The registry's own signature still verifies, so the audit fails for
    # the bundle alone.
    When I publish the genuine attested package to "npm-tampered" with a broken bundle signature as admin
    Then the response status is 201
    Given a file ".npmrc" with expanded content:
      """
      registry={url}/api/npm/npm-tampered/
      //{host}/artifactory/api/npm/npm-tampered/:_auth={basicauth}
      """
    When I run npm "audit signatures"
    Then the command fails
    And the output contains "1 package has an invalid attestation"
    And the output contains "abbrev@3.0.0"
    And the output does not contain "verified attestation"
    And the server answered no request with 500 since the last command

    Examples:
      | npm    |
      | npm    |
      | npm 12 |
