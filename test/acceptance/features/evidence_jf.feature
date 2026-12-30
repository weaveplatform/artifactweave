@jf @evidence
Feature: JFrog CLI reads and verifies evidence
  The pinned jf client attaches evidence to a file, lists it and verifies
  it. It reads the subject's SHA-256 with AQL, searches the evidence over
  GraphQL, downloads each document and checks its signature itself, with
  the trusted key the server returns or with a public key file.

  Background:
    Given the registry is running
    And the JFrog CLI is available
    # The scenario's directory, {dir}, exists once a file is written to it.
    And a file "predicate.json" with content:
      """
      {"decision": "approved"}
      """
    # Every evd command refuses a server configured with a password.
    When I POST "/access/api/v1/tokens" as admin with body:
      """
      {"expires_in":3600}
      """
    Then the response status is 200
    And I keep the JSON field "access_token" of the response as "admin-token"
    When I run jf "config add evd --url {platform} --artifactory-url {url} --access-token {admin-token} --interactive=false"
    Then the command succeeds
    # A failed upload of the public key is only a warning.
    When I run jf "evd generate-key-pair --key-alias evidence-signer --upload-public-key=true --key-file-path {dir}/keys --key-file-name evidence"
    Then the command succeeds
    When I GET "/artifactory/api/security/keys/trusted" as admin
    Then the response status is 200
    And the JSON field "keys" has 1 entries
    And the JSON field "keys.0.alias" equals "evidence-signer"
    When I PUT "/artifactory/api/repositories/evd-client" as admin with body:
      """
      {"rclass": "local", "packageType": "generic"}
      """
    Then the response status is 200

  Scenario: The JFrog CLI reads the evidence it created
    When I PUT "/artifactory/evd-client/app/app.txt" as admin with body:
      """
      the application
      """
    Then the response status is 201
    When I run jf "evd create --predicate {dir}/predicate.json --predicate-type https://example.test/approval/v1 --subject-repo-path evd-client/app/app.txt --key {dir}/keys/evidence.key --key-alias evidence-signer"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    When I run jf "evd get --subject-repo-path evd-client/app/app.txt --include-predicate --format json --output {dir}/evidence.json"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    And the server answered 200 to POST "/onemodel/api/v1/graphql" since the last command
    When I read the JSON file "evidence.json"
    Then the JSON field "result.subjectRepoPath" equals "evd-client/app/app.txt"
    And the JSON field "result.evidence" has 1 entries
    And the JSON field "result.evidence.0.predicateSlug" equals "approval"
    And the JSON field "result.evidence.0.predicateType" equals "https://example.test/approval/v1"
    And the JSON field "result.evidence.0.predicate.decision" equals "approved"
    And the JSON field "result.evidence.0.verified" equals "true"
    And the JSON field "result.evidence.0.signingKey.alias" equals "evidence-signer"
    And the JSON field "result.evidence.0.createdBy" equals "admin"
    And the JSON field "result.evidence.0.createdAt" is not empty
    And the JSON field "result.evidence.0.subject.sha256" equals "59b33147eed775afbd220ad5c1d10dfd17c401cb664c3c05a2e877c208d45bfb"

  Scenario Outline: The JFrog CLI verifies evidence
    The CLI searches for a file at the repository's root with an empty path.
    When I PUT "/artifactory/evd-client/<subject>" as admin with body:
      """
      the application
      """
    Then the response status is 201
    When I PUT "/artifactory/evd-client/notes/review.txt" as admin with body:
      """
      reviewed
      """
    Then the response status is 201
    When I run jf "evd create --predicate {dir}/predicate.json --predicate-type https://example.test/approval/v1 --subject-repo-path evd-client/<subject> --key {dir}/keys/evidence.key --key-alias evidence-signer <attachment>"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    When I run jf "evd verify --subject-repo-path evd-client/<subject> <keys>"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    And the output contains "Verification passed for 1 out of 1 evidence"
    And the output contains "<key source>"
    And the output contains "<checked>"

    Examples:
      | subject    | keys                                  | key source        | attachment                                            | checked                         |
      | root.txt   | --use-artifactory-keys                | Artifactory Key   |                                                       | Signatures verification status  |
      | root.txt   | --public-keys {dir}/keys/evidence.pub | User Provided Key |                                                       | Signatures verification status  |
      | app/in.txt | --use-artifactory-keys                | Artifactory Key   |                                                       | Signatures verification status  |
      | app/in.txt | --public-keys {dir}/keys/evidence.pub | User Provided Key |                                                       | Signatures verification status  |
      | app/in.txt | --use-artifactory-keys                | Artifactory Key   | --attach-artifactory-path evd-client/notes/review.txt | Attachments verification status |
      | app/in.txt | --public-keys {dir}/keys/evidence.pub | User Provided Key | --attach-artifactory-path evd-client/notes/review.txt | Attachments verification status |

  Scenario Outline: The JFrog CLI refuses evidence it cannot verify
    Nobody can change a stored document, so the changed one is posted that
    way: a good document for a second file with the same content, with
    another predicate under the first one's signature.
    When I PUT "/artifactory/evd-client/app/signed.txt" as admin with body:
      """
      the application
      """
    Then the response status is 201
    When I PUT "/artifactory/evd-client/app/changed.txt" as admin with body:
      """
      the application
      """
    Then the response status is 201
    When I PUT "/artifactory/evd-client/app/unknown.txt" as admin with body:
      """
      the application
      """
    Then the response status is 201
    When I PUT "/artifactory/evd-client/app/bare.txt" as admin with body:
      """
      the application
      """
    Then the response status is 201
    When I run jf "evd generate-key-pair --key-alias never-uploaded --upload-public-key=false --key-file-path {dir}/keys --key-file-name other"
    Then the command succeeds
    When I run jf "evd create --predicate {dir}/predicate.json --predicate-type https://example.test/approval/v1 --subject-repo-path evd-client/app/signed.txt --key {dir}/keys/evidence.key --key-alias evidence-signer"
    Then the command succeeds
    When I run jf "evd create --predicate {dir}/predicate.json --predicate-type https://example.test/approval/v1 --subject-repo-path evd-client/app/unknown.txt --key {dir}/keys/other.key --key-alias never-uploaded"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    When I run jf "evd get --subject-repo-path evd-client/app/signed.txt --format json --output {dir}/signed.json"
    Then the command succeeds
    When I read the JSON file "signed.json"
    Then I keep the JSON path "result.evidence.0.downloadPath" of the response as "document"
    When I GET "/artifactory/{document}" as admin
    Then the response status is 200
    And I keep the response body as "good-evidence"
    When I POST the evidence kept as "good-evidence" to "/evidence/api/v1/subject/evd-client/app/changed.txt" as admin with "decision" of its predicate changed to "rejected"
    Then the response status is 201
    And the JSON field "verified" equals "false"
    When I run jf "evd verify --subject-repo-path evd-client/app/<subject> <keys>"
    Then the command fails
    And the server answered no request with 500 since the last command
    And the output contains "<message>"
    And the output does not contain "<other message>"

    Examples: The key is the wrong one, or there is none
      | subject     | keys                               | message                                     | other message             |
      | signed.txt  | --public-keys {dir}/keys/other.pub | Verification passed for 0 out of 1 evidence | no public key available   |
      | bare.txt    | --use-artifactory-keys             | no evidence found for the given subject     | Verification passed       |
      | unknown.txt |                                    | no public key available                     | Verification passed for 1 |

    # With a key at hand the client checks the signature: its report then
    # does not say that a key was missing.
    Examples: The payload was changed after signing
      | subject     | keys                                  | message                                     | other message           |
      | changed.txt | --use-artifactory-keys                | Verification passed for 0 out of 1 evidence | no public key available |
      | changed.txt | --public-keys {dir}/keys/evidence.pub | Verification passed for 0 out of 1 evidence | no public key available |

  Scenario: A stored attachment cannot be changed
    When I PUT "/artifactory/evd-client/app/app.txt" as admin with body:
      """
      the application
      """
    Then the response status is 201
    When I PUT "/artifactory/evd-client/notes/review.txt" as admin with body:
      """
      reviewed
      """
    Then the response status is 201
    When I run jf "evd create --predicate {dir}/predicate.json --predicate-type https://example.test/approval/v1 --subject-repo-path evd-client/app/app.txt --key {dir}/keys/evidence.key --key-alias evidence-signer --attach-artifactory-path evd-client/notes/review.txt"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    When I run jf "evd get --subject-repo-path evd-client/app/app.txt --format json --output {dir}/evidence.json"
    Then the command succeeds
    When I read the JSON file "evidence.json"
    Then the JSON field "result.evidence.0.attachments.0.name" equals "review.txt"
    And I keep the JSON path "result.evidence.0.attachments.0.downloadPath" of the response as "attachment"
    When I PUT "/artifactory/{attachment}" as admin with body:
      """
      not reviewed
      """
    Then the response status is 403
    When I GET "/artifactory/{attachment}" as admin
    Then the response status is 200
    And the response body is "reviewed"
    When I run jf "evd verify --subject-repo-path evd-client/app/app.txt --use-artifactory-keys"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    And the output contains "Verification passed for 1 out of 1 evidence"
    And the output contains "Attachments verification status"

  Scenario: A user without read permission finds no evidence
    When I PUT "/artifactory/evd-client/app/app.txt" as admin with body:
      """
      the application
      """
    Then the response status is 201
    When I run jf "evd create --predicate {dir}/predicate.json --predicate-type https://example.test/approval/v1 --subject-repo-path evd-client/app/app.txt --key {dir}/keys/evidence.key --key-alias evidence-signer"
    Then the command succeeds
    When I PUT "/artifactory/api/security/users/evd-denied" as admin with body:
      """
      {"name":"evd-denied","email":"evd-denied@example.invalid","password":"Denied-pass-123"}
      """
    Then the response status is 201
    When I PATCH "/access/api/v2/groups/readers/members" as admin with JSON:
      """
      {"remove":["evd-denied"]}
      """
    When I POST "/access/api/v1/tokens" as admin with body:
      """
      {"username":"evd-denied","scope":"applied-permissions/user","expires_in":3600}
      """
    Then the response status is 200
    And I keep the JSON field "access_token" of the response as "denied-token"
    When I GET "/artifactory/evd-client/app/app.txt" with the kept token "denied-token"
    Then the response status is 403
    When I run jf "config add denied --url {platform} --artifactory-url {url} --access-token {denied-token} --interactive=false"
    Then the command succeeds
    When I run jf "evd get --server-id denied --subject-repo-path evd-client/app/app.txt --format json --output {dir}/denied.json"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    When I read the JSON file "denied.json"
    Then the JSON field "result.evidence" has 0 entries
    When I run jf "evd verify --server-id denied --subject-repo-path evd-client/app/app.txt --use-artifactory-keys"
    Then the command fails
    And the server answered no request with 500 since the last command
    And the output contains "no subject found for evd-client/app/app.txt"
    # The same commands with read permission find it.
    When I run jf "evd verify --server-id evd --subject-repo-path evd-client/app/app.txt --use-artifactory-keys"
    Then the command succeeds
    And the output contains "Verification passed for 1 out of 1 evidence"
