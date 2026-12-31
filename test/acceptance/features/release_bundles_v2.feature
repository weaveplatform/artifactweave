@jf @release_bundles_v2
Feature: Release bundle v2 versions
  The JFrog CLI's jf release-bundle-create makes a release bundle v2 version
  through the Lifecycle API (decision 0046). With --sync, its default, it
  posts with async=false and accepts only 201; a file spec with a pattern
  is sent as the artifacts the CLI found, each with its SHA-256, and one
  with a query as an AQL source. The version is a signed statement and a
  copy of each file in the storing repository release-bundles-v2, which
  nothing the source repository does afterwards changes.

  Background:
    Given the registry is running
    And the JFrog CLI is available
    And I PUT "/artifactory/api/repositories/rb2-local" as admin with body:
      """
      {"rclass": "local", "packageType": "generic"}
      """
    And I PUT "/artifactory/rb2-local/app/a.txt" as admin with body:
      """
      a
      """
    And I PUT "/artifactory/rb2-local/app/b.txt" as admin with body:
      """
      b
      """
    And I create the release bundle signing key pair "rb2-signer" as admin

  Scenario: jf release-bundle-create makes a version from the artifacts a pattern finds
    Given a file "artifacts-spec.json" with content:
      """
      {"files": [{"pattern": "rb2-local/app/*.txt"}]}
      """
    When I run jf "release-bundle-create app 1.0.0 --spec {dir}/artifacts-spec.json --signing-key rb2-signer --sync=true --url {platform} --user admin --password {password}"
    Then the command succeeds
    And the server answered 201 to POST "/lifecycle/api/v2/release_bundle" since the last command
    And the server answered no request with 500 since the last command
    When I GET "/lifecycle/api/v2/release_bundle/statuses/app/1.0.0" as admin
    Then the response status is 200
    And the JSON field "status" equals "COMPLETED"
    And the JSON field "messages" does not exist
    And the signed statement of release bundle "app" version "1.0.0" verifies against the key pair "rb2-signer"
    And the statement lists 2 files
    And the statement lists the file "artifacts/generic/app/a.txt" from "rb2-local"
    And the statement lists the file "artifacts/generic/app/b.txt" from "rb2-local"
    And the statement has a source of type "ARTIFACTS"
    When I GET "/artifactory/release-bundles-v2/app/1.0.0/artifacts/generic/app/a.txt" as admin
    Then the response status is 200
    And the response body is "a"
    # The version does not depend on its sources: deleting them changes
    # neither its status nor its copy.
    When I DELETE "/artifactory/rb2-local/app/a.txt" as admin
    Then the response status is 204
    When I GET "/artifactory/release-bundles-v2/app/1.0.0/artifacts/generic/app/a.txt" as admin
    Then the response status is 200
    And the response body is "a"
    When I GET "/lifecycle/api/v2/release_bundle/statuses/app/1.0.0" as admin
    Then the response status is 200
    And the JSON field "status" equals "COMPLETED"
    # A second create of the same version is refused.
    When I run jf "release-bundle-create app 1.0.0 --spec {dir}/artifacts-spec.json --signing-key rb2-signer --sync=true --url {platform} --user admin --password {password}"
    Then the command fails
    And the server answered 409 to POST "/lifecycle/api/v2/release_bundle" since the last command

  Scenario: jf release-bundle-create makes a version from an AQL spec
    Given a file "aql-spec.json" with content:
      """
      {"files": [{"aql": {"items.find": {"repo": "rb2-local", "path": "app"}}}]}
      """
    When I run jf "release-bundle-create web 2.0.0 --spec {dir}/aql-spec.json --signing-key rb2-signer --sync=true --url {platform} --user admin --password {password}"
    Then the command succeeds
    And the server answered 201 to POST "/lifecycle/api/v2/release_bundle" since the last command
    And the server answered no request with 500 since the last command
    When I GET "/lifecycle/api/v2/release_bundle/statuses/web/2.0.0" as admin
    Then the response status is 200
    And the JSON field "status" equals "COMPLETED"
    And the signed statement of release bundle "web" version "2.0.0" verifies against the key pair "rb2-signer"
    And the statement lists 2 files
    And the statement lists the file "artifacts/generic/app/a.txt" from "rb2-local"
    And the statement lists the file "artifacts/generic/app/b.txt" from "rb2-local"
    And the statement has a source of type "AQL"
    When I GET "/artifactory/release-bundles-v2/web/2.0.0/artifacts/generic/app/b.txt" as admin
    Then the response status is 200
    And the response body is "b"

  Scenario: The status read follows a version from its request to its end
    # Without async=false the request is answered once the version is
    # recorded, and the copy follows.
    When I POST "/lifecycle/api/v2/release_bundle" as admin with body:
      """
      {"release_bundle_name": "queued", "release_bundle_version": "1.0.0", "source_type": "artifacts",
       "source": {"artifacts": [{"path": "rb2-local/app/a.txt"}]}}
      """
    Then the response status is 200
    And the JSON field "repository_key" equals "release-bundles-v2"
    And the JSON field "release_bundle_name" equals "queued"
    And the JSON field "release_bundle_version" equals "1.0.0"
    And the JSON field "created" is not empty
    When I GET "/lifecycle/api/v2/release_bundle/statuses/queued/1.0.0" as admin until the response body contains "COMPLETED"
    Then the response status is 200
    And the JSON field "status" equals "COMPLETED"
    # A create whose source is missing leaves a FAILED version with the
    # refusal as its message, which blocks the name and version.
    When I POST "/lifecycle/api/v2/release_bundle?async=false" as admin with body:
      """
      {"release_bundle_name": "broken", "release_bundle_version": "1.0.0", "source_type": "artifacts",
       "source": {"artifacts": [{"path": "rb2-local/app/none.txt"}]}}
      """
    Then the response status is 404
    And the JSON field "errors.0.message" equals "Release Bundle source artifact not found: rb2-local:app/none.txt"
    When I GET "/lifecycle/api/v2/release_bundle/statuses/broken/1.0.0" as admin
    Then the response status is 200
    And the JSON field "status" equals "FAILED"
    And the JSON field "messages.0.text" equals "Release Bundle source artifact not found: rb2-local:app/none.txt"
    When I POST "/lifecycle/api/v2/release_bundle?async=false" as admin with body:
      """
      {"release_bundle_name": "broken", "release_bundle_version": "1.0.0", "source_type": "artifacts",
       "source": {"artifacts": [{"path": "rb2-local/app/a.txt"}]}}
      """
    Then the response status is 409
    And the JSON field "errors.0.message" equals "Release Bundle version already exists: release-bundles-v2/broken/1.0.0"
    When I GET "/lifecycle/api/v2/release_bundle/statuses/absent/1.0.0" as admin
    Then the response status is 404
    And the JSON field "errors.0.message" equals "Record not found, repository: release-bundles-v2, name: absent, version: 1.0.0"
