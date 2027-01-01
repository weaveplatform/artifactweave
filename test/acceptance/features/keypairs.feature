Feature: Key pairs and client certificates
  Signing key pairs are stored with their private halves sealed and assigned
  to repositories by name. Deleting a pair a repository uses also removes it
  from that repository. Client certificates for remote repositories are
  stored with their keys.

  Background:
    Given the registry is running

  @keypair_signing
  Scenario: Create, assign and delete a signing key pair
    When I create the RSA key pair "signing" with alias "release" as admin
    Then the response status is 201
    When I GET "/artifactory/api/security/keypair/signing" as admin
    Then the response status is 200
    And the JSON field "alias" equals "release"
    And the JSON field "publicKey" is not empty
    When I PUT "/artifactory/api/repositories/debian-rsa-rejected" as admin with body:
      """
      {"rclass": "local", "packageType": "debian", "primaryKeyPairRef": "signing"}
      """
    Then the response status is 400
    And the response body contains "Debian metadata signing requires GPG"
    When I PUT "/artifactory/api/repositories/alpine-signed" as admin with body:
      """
      {"rclass": "local", "packageType": "alpine", "primaryKeyPairRef": "signing"}
      """
    Then the response status is 200
    When I GET "/artifactory/api/security/keypair/public/repositories/alpine-signed" as admin
    Then the response status is 200
    And the response body contains "BEGIN PUBLIC KEY"
    And the response header "Content-Disposition" contains "attachment; filename=release.rsa.pub"
    When I DELETE "/artifactory/api/security/keypair/signing" as admin
    Then the response status is 200
    And the response body is "OK"
    When I GET "/artifactory/api/repositories/alpine-signed" as admin
    Then the response status is 200
    And the response body does not contain "primaryKeyPairRef"
    When I GET "/artifactory/api/security/keypair/public/repositories/alpine-signed" as admin
    Then the response status is 404

  Scenario: A create keeps a pair of the same name, and any user reads its public half
    When I create the RSA key pair "rotating" with alias "first" as admin
    Then the response status is 201
    When I create the RSA key pair "rotating" with alias "second" as admin
    Then the response status is 409
    And the response body contains "Key Pair rotating already exists"
    When I PUT "/artifactory/api/security/users/viewer" as admin with body:
      """
      {"name": "viewer", "email": "viewer@example.com", "password": "Viewer-pass1"}
      """
    Then the response status is 201
    When I GET "/artifactory/api/security/keypair/rotating" as "viewer" with password "Viewer-pass1"
    Then the response status is 200
    And the JSON field "alias" equals "first"
    And the JSON field "publicKey" is not empty
    And the response body does not contain "PRIVATE KEY"
    When I GET "/artifactory/api/security/keypair" as "viewer" with password "Viewer-pass1"
    Then the response status is 403

  Scenario: A repository cannot reference a missing key pair
    When I PUT "/artifactory/api/repositories/debian-unsigned" as admin with body:
      """
      {"rclass": "local", "packageType": "debian", "primaryKeyPairRef": "absent"}
      """
    Then the response status is 400
    And the response body contains "Key pair 'absent' does not exist"

  Scenario: Add, list and delete a client certificate
    When I add a generated client certificate "upstream" as admin
    Then the response status is 200
    When I GET "/artifactory/api/system/security/certificates" as admin
    Then the response status is 200
    And the response body contains "upstream"
    And the response body contains "fingerPrint"
    When I DELETE "/artifactory/api/system/security/certificates/upstream" as admin
    Then the response status is 200

  @jf
  Scenario: jf evd generate-key-pair uploads its public key as a trusted key
    The CLI makes an ECDSA P-256 pair and posts the public half to the
    trusted keys. It exits 0 even when the upload fails, so the scenario
    reads the server's answer and the list, not the exit status.
    Given the JFrog CLI is available
    # The scenario's directory exists once a file is written to it.
    And a file "about.txt" with content:
      """
      The key pair is written to the keys folder beside this file.
      """
    # Every evd command refuses a server configured with a password before it
    # sends a request.
    When I POST "/access/api/v1/tokens" as admin with body:
      """
      {"expires_in":3600}
      """
    Then the response status is 200
    And I keep the JSON field "access_token" of the response as "evd-token"
    When I run jf "config add evd --url {platform} --artifactory-url {url} --access-token {evd-token} --interactive=false"
    Then the command succeeds
    When I run jf "evd generate-key-pair --key-alias evidence-signer --upload-public-key=true --key-file-path {dir}/keys --key-file-name evidence"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    And the server answered 201 to POST "/artifactory/api/security/keys/trusted"
    When I GET "/artifactory/api/security/keys/trusted" as admin
    Then the response status is 200
    And the JSON field "keys" has 1 entries
    And the JSON field "keys.0.alias" equals "evidence-signer"
    And the JSON field "keys.0.type" equals "ECDSA"
    And the JSON field "keys.0.fingerprint" is not empty
    And the response body contains "BEGIN PUBLIC KEY"
    And the response body does not contain "PRIVATE KEY"
