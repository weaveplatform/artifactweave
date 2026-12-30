@jf @evidence
Feature: JFrog CLI reads and verifies evidence
  The pinned jf client attaches evidence to a file, lists it and verifies
  it. It reads the subject's SHA-256 with AQL, searches the evidence over
  GraphQL, downloads each document and checks its signature itself, with
  the trusted key the server returns or with a public key file.
  The later outlines do the same for a package, a build and an entity, show
  what the server refuses, and follow evidence through its subject's copy,
  move, promotion, delete, restore and overwrite.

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

  Scenario Outline: The JFrog CLI attaches evidence to a package, a build and an entity
    The CLI asks the server for a package's lead file and signs a statement
    about that file. It has no "get" for a package or a build, so those are
    read by the path of the lead file or of the build's document. It verifies
    a package at <name>/<version>/<lead file name>, where only a Docker
    image's lead file is, so npm and Maven are verified by the path too.
    Given the evidence setup is on "<backend>"
    When I PUT "/artifactory/api/repositories/evd-npm" as admin with body:
      """
      {"rclass": "local", "packageType": "npm"}
      """
    Then the response status is 200
    Given an npm package "evd-pkg" at "1.0.0" with its tarball at "/artifactory/api/npm/evd-npm/evd-pkg/-/evd-pkg-1.0.0.tgz", under "npm"
    When I deploy the file "npm/evd-pkg-1.0.0.tgz" to "/artifactory/evd-npm/evd-pkg/-/evd-pkg-1.0.0.tgz" as admin
    Then the response status is 201
    # The package index follows the upload, so the lead file is asked for
    # until it is known.
    And within 30 seconds POST "/artifactory/api/packagesSearch/leadFile" as admin answers 200 with body:
      """
      {"package_type":"NPM","package_repo_name":"evd-npm","package_name":"evd-pkg","package_version":"1.0.0"}
      """
    And the response body is "evd-npm:evd-pkg/-/evd-pkg-1.0.0.tgz"
    When I PUT "/artifactory/api/repositories/evd-mvn" as admin with body:
      """
      {"rclass": "local", "packageType": "maven"}
      """
    Then the response status is 200
    When I PUT "/artifactory/evd-mvn/com/evd/evd-lib/1.0.0/evd-lib-1.0.0.jar" as admin with body:
      """
      jar
      """
    Then the response status is 201
    When I PUT "/artifactory/evd-mvn/com/evd/evd-lib/1.0.0/evd-lib-1.0.0.pom" as admin with body:
      """
      <project><modelVersion>4.0.0</modelVersion><groupId>com.evd</groupId><artifactId>evd-lib</artifactId><version>1.0.0</version></project>
      """
    Then the response status is 201
    And within 30 seconds POST "/artifactory/api/packagesSearch/leadFile" as admin answers 200 with body:
      """
      {"package_type":"MAVEN","package_repo_name":"evd-mvn","package_name":"com.evd:evd-lib","package_version":"1.0.0"}
      """
    And the response body is "evd-mvn:com/evd/evd-lib/1.0.0/evd-lib-1.0.0.pom"
    # An image of two platforms, pushed as a registry client pushes it: its
    # lead file is the index, list.manifest.json.
    When I PUT "/artifactory/api/repositories/evd-docker" as admin with body:
      """
      {"rclass": "local", "packageType": "docker"}
      """
    Then the response status is 200
    When I POST "/v2/evd-docker/team/app/blobs/uploads/?digest=sha256:9d99a75171aea000c711b34c0e5e3f28d3d537dd99d110eafbfbc2bd8e52c2bf" as admin with body:
      """
      {"architecture":"amd64","os":"linux"}
      """
    Then the response status is 201
    When I POST "/v2/evd-docker/team/app/blobs/uploads/?digest=sha256:d6f56bc20064075ce319ac2e6fcef5de9ea21773b0a8a4398c4405222971f9c0" as admin with body:
      """
      {"architecture":"arm64","os":"linux"}
      """
    Then the response status is 201
    When I POST "/v2/evd-docker/team/app/blobs/uploads/?digest=sha256:e997afd18e5f6be004fc193aed2c90291e68ab2c7599a62538c935b7fca6ab0f" as admin with body:
      """
      hello blob
      """
    Then the response status is 201
    When the next request has header "Content-Type" "application/vnd.oci.image.manifest.v1+json"
    And I PUT "/v2/evd-docker/team/app/manifests/sha256:8e7837cda2b036061ed8cfc8ef4570f200421b21f3048253cb843e28d0bec1aa" as admin with body:
      """
      {"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json","config":{"mediaType":"application/vnd.oci.image.config.v1+json","digest":"sha256:9d99a75171aea000c711b34c0e5e3f28d3d537dd99d110eafbfbc2bd8e52c2bf","size":37},"layers":[{"mediaType":"application/vnd.oci.image.layer.v1.tar+gzip","digest":"sha256:e997afd18e5f6be004fc193aed2c90291e68ab2c7599a62538c935b7fca6ab0f","size":10}]}
      """
    Then the response status is 201
    When the next request has header "Content-Type" "application/vnd.oci.image.manifest.v1+json"
    And I PUT "/v2/evd-docker/team/app/manifests/sha256:871a7b7e86fbe5b01f905fb4c5f1b6d8a9aaece5265f56e243d3c68c9fd6019d" as admin with body:
      """
      {"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json","config":{"mediaType":"application/vnd.oci.image.config.v1+json","digest":"sha256:d6f56bc20064075ce319ac2e6fcef5de9ea21773b0a8a4398c4405222971f9c0","size":37},"layers":[{"mediaType":"application/vnd.oci.image.layer.v1.tar+gzip","digest":"sha256:e997afd18e5f6be004fc193aed2c90291e68ab2c7599a62538c935b7fca6ab0f","size":10}]}
      """
    Then the response status is 201
    When the next request has header "Content-Type" "application/vnd.oci.image.index.v1+json"
    And I PUT "/v2/evd-docker/team/app/manifests/multi" as admin with body:
      """
      {"schemaVersion":2,"mediaType":"application/vnd.oci.image.index.v1+json","manifests":[{"mediaType":"application/vnd.oci.image.manifest.v1+json","digest":"sha256:8e7837cda2b036061ed8cfc8ef4570f200421b21f3048253cb843e28d0bec1aa","size":399,"platform":{"architecture":"amd64","os":"linux"}},{"mediaType":"application/vnd.oci.image.manifest.v1+json","digest":"sha256:871a7b7e86fbe5b01f905fb4c5f1b6d8a9aaece5265f56e243d3c68c9fd6019d","size":399,"platform":{"architecture":"arm64","os":"linux"}}]}
      """
    Then the response status is 201
    And the response header "Docker-Content-Digest" contains "sha256:427a3bef00a8931a70940e64a44a067eb3cda51a7cc2083d680aba8d9182a154"
    And within 30 seconds POST "/artifactory/api/packagesSearch/leadFile" as admin answers 200 with body:
      """
      {"package_type":"DOCKER","package_repo_name":"evd-docker","package_name":"team/app","package_version":"multi"}
      """
    And the response body is "evd-docker:team/app/multi/list.manifest.json"
    # A published build. Its document's name ends in the time the build
    # started, which the storage API tells.
    Given a file "build/app.txt" with content:
      """
      the application
      """
    When I run jf "rt u {dir}/build/app.txt evd-client/build/app.txt --flat --build-name=evd-build --build-number=1"
    Then the command succeeds
    When I run jf "rt bp evd-build 1"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    When I GET "/artifactory/api/storage/artifactory-build-info/evd-build" as admin
    Then the response status is 200
    And the JSON field "children" has 1 entries
    And I keep the JSON path "children.0.uri" of the response as "build-file"
    # The repository that holds the placeholders of entities of a type
    # without a scope.
    When I PUT "/artifactory/api/repositories/gitCommit-entity" as admin with body:
      """
      {"rclass": "local", "packageType": "generic"}
      """
    Then the response status is 200
    When I run jf "evd create --predicate {dir}/predicate.json --predicate-type https://example.test/approval/v1 <create> --key {dir}/keys/evidence.key --key-alias evidence-signer"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    When I run jf "evd get <get> --format json --output {dir}/evidence.json"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    And the server answered 200 to POST "/onemodel/api/v1/graphql" since the last command
    When I read the JSON file "evidence.json"
    Then the JSON field "result.evidence" has 1 entries
    And the JSON field "result.evidence.0.predicateType" equals "https://example.test/approval/v1"
    And the JSON field "result.evidence.0.verified" equals "true"
    And the JSON field "result.evidence.0.signingKey.alias" equals "evidence-signer"
    When I run jf "evd verify <verify> --use-artifactory-keys"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    And the output contains "Verification passed for 1 out of 1 evidence"
    And the output contains "Artifactory Key"

    Examples: A package of each kind, a build and an entity
      | backend | create                                                                               | get                                                                    | verify                                                                               |
      | sqlite  | --package-name evd-pkg --package-version 1.0.0 --package-repo-name evd-npm           | --subject-repo-path evd-npm/evd-pkg/-/evd-pkg-1.0.0.tgz                | --subject-repo-path evd-npm/evd-pkg/-/evd-pkg-1.0.0.tgz                              |
      | sqlite  | --package-name com.evd:evd-lib --package-version 1.0.0 --package-repo-name evd-mvn   | --subject-repo-path evd-mvn/com/evd/evd-lib/1.0.0/evd-lib-1.0.0.pom    | --subject-repo-path evd-mvn/com/evd/evd-lib/1.0.0/evd-lib-1.0.0.pom                  |
      | sqlite  | --package-name team/app --package-version multi --package-repo-name evd-docker       | --subject-repo-path evd-docker/team/app/multi/list.manifest.json       | --package-name team/app --package-version multi --package-repo-name evd-docker       |
      | sqlite  | --build-name evd-build --build-number 1                                              | --subject-repo-path artifactory-build-info/evd-build{build-file}       | --build-name evd-build --build-number 1                                              |
      | sqlite  | --entity-type gitCommit --entity-id 0f1e2d3c4b5a69788796a5b4c3d2e1f00f1e2d3c         | --entity-type gitCommit --entity-id 0f1e2d3c4b5a69788796a5b4c3d2e1f00f1e2d3c | --entity-type gitCommit --entity-id 0f1e2d3c4b5a69788796a5b4c3d2e1f00f1e2d3c   |

    @storage
    Examples: On PostgreSQL
      | backend  | create                                  | get                                                              | verify                                  |
      | postgres | --build-name evd-build --build-number 1 | --subject-repo-path artifactory-build-info/evd-build{build-file} | --build-name evd-build --build-number 1 |

  Scenario Outline: Bad evidence is refused or reported
    The CLI builds only statements the server takes, so the refusals are
    asked for over REST with a document the CLI signed: its payload changed,
    posted about a file of other content, and posted by a user who may read
    the file and not annotate it. The CLI then reports what the server kept.
    Given the evidence setup is on "<backend>"
    When I PUT "/artifactory/evd-client/bad/signed.txt" as admin with body:
      """
      the application
      """
    Then the response status is 201
    When I PUT "/artifactory/evd-client/bad/changed.txt" as admin with body:
      """
      the application
      """
    Then the response status is 201
    When I PUT "/artifactory/evd-client/bad/other.txt" as admin with body:
      """
      another application
      """
    Then the response status is 201
    When I PUT "/artifactory/evd-client/bad/revoked.txt" as admin with body:
      """
      the application
      """
    Then the response status is 201
    When I PUT "/artifactory/evd-client/bad/unknown.txt" as admin with body:
      """
      the application
      """
    Then the response status is 201
    When I run jf "evd generate-key-pair --key-alias never-uploaded --upload-public-key=false --key-file-path {dir}/keys --key-file-name other"
    Then the command succeeds
    When I run jf "evd create --predicate {dir}/predicate.json --predicate-type https://example.test/approval/v1 --subject-repo-path evd-client/bad/signed.txt --key {dir}/keys/evidence.key --key-alias evidence-signer"
    Then the command succeeds
    When I run jf "evd create --predicate {dir}/predicate.json --predicate-type https://example.test/approval/v1 --subject-repo-path evd-client/bad/revoked.txt --key {dir}/keys/evidence.key --key-alias evidence-signer"
    Then the command succeeds
    When I run jf "evd create --predicate {dir}/predicate.json --predicate-type https://example.test/approval/v1 --subject-repo-path evd-client/bad/unknown.txt --key {dir}/keys/other.key --key-alias never-uploaded"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    When I run jf "evd get --subject-repo-path evd-client/bad/signed.txt --format json --output {dir}/signed.json"
    Then the command succeeds
    When I read the JSON file "signed.json"
    Then I keep the JSON path "result.evidence.0.downloadPath" of the response as "document"
    When I GET "/artifactory/{document}" as admin
    Then the response status is 200
    And I keep the response body as "good-evidence"
    # A changed payload is stored, and is not verified.
    When I POST the evidence kept as "good-evidence" to "/evidence/api/v1/subject/evd-client/bad/changed.txt" as admin with "decision" of its predicate changed to "rejected"
    Then the response status is 201
    And the JSON field "verified" equals "false"
    # The good document names the SHA-256 of signed.txt, which other.txt
    # does not have.
    When I POST "/evidence/api/v1/subject/evd-client/bad/other.txt" as admin with body:
      """
      {good-evidence}
      """
    Then the response status is 400
    And the JSON field "errors.0.message" equals "the statement's subject sha256 digest is not the file's sha256"
    When I GET "/evidence/api/v1/subject/evd-client/bad/other.txt" as admin
    Then the response status is 200
    And the JSON field "evidence" has 0 entries
    # A new user is a reader: Read without Annotate.
    When I PUT "/artifactory/api/security/users/evd-reader" as admin with body:
      """
      {"name":"evd-reader","email":"evd-reader@example.invalid","password":"Reader-pass-123"}
      """
    Then the response status is 201
    When I POST "/access/api/v1/tokens" as admin with body:
      """
      {"username":"evd-reader","scope":"applied-permissions/user","expires_in":3600}
      """
    Then the response status is 200
    And I keep the JSON field "access_token" of the response as "reader-token"
    When I GET "/artifactory/evd-client/bad/signed.txt" with the kept token "reader-token"
    Then the response status is 200
    When I POST the evidence kept as "good-evidence" to "/evidence/api/v1/subject/evd-client/bad/signed.txt" with the kept token "reader-token"
    Then the response status is 403
    And the JSON field "errors.0.message" equals "Forbidden"
    When I GET "/evidence/api/v1/subject/evd-client/bad/signed.txt" as admin
    Then the response status is 200
    And the JSON field "evidence" has 1 entries
    When I GET "/evidence/api/v1/subject/evd-client/bad/revoked.txt" as admin
    Then the response status is 200
    And the JSON field "evidence" has 1 entries
    And I keep the JSON path "evidence.0.name" of the response as "revoked-name"
    When I DELETE "/evidence/api/v1/evidence/evd-client/bad/revoked.txt/{revoked-name}" as admin
    Then the response status is 204
    When I run jf "evd get --subject-repo-path evd-client/bad/<subject> --format json --output {dir}/reported.json"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    When I read the JSON file "reported.json"
    Then the JSON field "result.evidence" has <listed> entries
    And every entry of the JSON field "result.evidence" has "verified" equal to "<verified>"
    When I run jf "evd verify --subject-repo-path evd-client/bad/<subject> <keys>"
    Then the command fails
    And the server answered no request with 500 since the last command
    And the output contains "<message>"

    # Nothing is listed for revoked.txt, so its "verified" is not read. The
    # trusted key did not sign the evidence about unknown.txt.
    Examples: Revoked over REST, and signed under an alias the server does not know
      | backend | subject     | listed | verified | keys                                  | message                                     |
      | sqlite  | revoked.txt | 0      | none     | --use-artifactory-keys                | no evidence found for the given subject     |
      | sqlite  | unknown.txt | 1      | false    | --public-keys {dir}/keys/evidence.pub | Verification passed for 0 out of 1 evidence |

    @storage
    Examples: On PostgreSQL
      | backend  | subject     | listed | verified | keys                   | message                                 |
      | postgres | revoked.txt | 0      | none     | --use-artifactory-keys | no evidence found for the given subject |

  Scenario Outline: Evidence follows its subject
    The record of evidence follows its file in work the server queues, so
    each read of the subject is asked until it shows the state the CLI is
    then asked to verify.
    Given the evidence setup is on "<backend>"
    When I PUT "/artifactory/api/repositories/evd-copy" as admin with body:
      """
      {"rclass": "local", "packageType": "generic"}
      """
    Then the response status is 200
    Given a file "life/app.txt" with content:
      """
      the application
      """
    And a file "life/other.txt" with content:
      """
      another application
      """
    # The build is what jf rt bpr promotes.
    When I run jf "rt u {dir}/life/app.txt evd-client/life/app.txt --flat --build-name=evd-life --build-number=1"
    Then the command succeeds
    When I run jf "rt bp evd-life 1"
    Then the command succeeds
    # Other content than app.txt, so that the build names only app.txt.
    When I PUT "/artifactory/evd-client/life/kept.txt" as admin with body:
      """
      the kept application
      """
    Then the response status is 201
    When I run jf "evd create --predicate {dir}/predicate.json --predicate-type https://example.test/approval/v1 --subject-repo-path evd-client/life/app.txt --key {dir}/keys/evidence.key --key-alias evidence-signer"
    Then the command succeeds
    When I run jf "evd create --predicate {dir}/predicate.json --predicate-type https://example.test/approval/v1 --subject-repo-path evd-client/life/kept.txt --key {dir}/keys/evidence.key --key-alias evidence-signer"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    When I run jf "<command>"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    When I GET "/evidence/api/v1/subject/<subject>" as admin until the JSON field "evidence" has <listed> entries
    Then the response status is 200
    When I run jf "evd verify --subject-repo-path <subject> --use-artifactory-keys"
    Then the command <outcome>
    And the server answered no request with 500 since the last command
    And the output contains "<message>"
    # To the trash can and back. The CLI has no command that restores.
    When I run jf "rt del evd-client/life/kept.txt --quiet"
    Then the command succeeds
    When I GET "/evidence/api/v1/subject/evd-client/life/kept.txt" as admin until the JSON field "evidence" has 0 entries
    Then the response status is 200
    When I run jf "evd verify --subject-repo-path evd-client/life/kept.txt --use-artifactory-keys"
    Then the command fails
    And the output contains "no subject found for evd-client/life/kept.txt"
    When I POST "/artifactory/api/trash/restore/evd-client/life/kept.txt?to=evd-client" as admin with body:
      """
      {}
      """
    Then the response status is 202
    When I GET "/evidence/api/v1/subject/evd-client/life/kept.txt" as admin until the JSON field "evidence" has 1 entries
    Then the response status is 200
    When I run jf "evd verify --subject-repo-path evd-client/life/kept.txt --use-artifactory-keys"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    And the output contains "Verification passed for 1 out of 1 evidence"

    Examples: A copy, a move and a promotion carry the evidence
      | backend | command                                                 | subject                 | listed | outcome  | message                                     |
      | sqlite  | rt cp evd-client/life/app.txt evd-copy/life/ --flat     | evd-copy/life/app.txt   | 1      | succeeds | Verification passed for 1 out of 1 evidence |
      | sqlite  | rt cp evd-client/life/app.txt evd-copy/life/ --flat     | evd-client/life/app.txt | 1      | succeeds | Verification passed for 1 out of 1 evidence |
      | sqlite  | rt mv evd-client/life/app.txt evd-copy/life/ --flat     | evd-copy/life/app.txt   | 1      | succeeds | Verification passed for 1 out of 1 evidence |
      | sqlite  | rt bpr evd-life 1 evd-copy                              | evd-copy/life/app.txt   | 1      | succeeds | Verification passed for 1 out of 1 evidence |

    Examples: Where the file was, and under other content, there is none
      | backend | command                                                    | subject                 | listed | outcome | message                                         |
      | sqlite  | rt mv evd-client/life/app.txt evd-copy/life/ --flat        | evd-client/life/app.txt | 0      | fails   | no subject found for evd-client/life/app.txt    |
      | sqlite  | rt del evd-client/life/app.txt --quiet                     | evd-client/life/app.txt | 0      | fails   | no subject found for evd-client/life/app.txt    |
      | sqlite  | rt u {dir}/life/other.txt evd-client/life/app.txt --flat   | evd-client/life/app.txt | 0      | fails   | no evidence found for the given subject         |

    @storage
    Examples: On PostgreSQL
      | backend  | command                                             | subject               | listed | outcome  | message                                     |
      | postgres | rt mv evd-client/life/app.txt evd-copy/life/ --flat | evd-copy/life/app.txt | 1      | succeeds | Verification passed for 1 out of 1 evidence |
