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

  Scenario: jf release-bundle-create makes a version from a build
    # The build's artifact is found as a promotion finds it, by the build
    # properties it was deployed with and its checksum.
    Given I PUT "/artifactory/rb2-local/bin/tool.bin;build.name=rb2-build;build.number=1" as admin with body:
      """
      hello world
      """
    And I PUT "/artifactory/api/build" as admin with body:
      """
      {"name": "rb2-build", "number": "1", "started": "2026-12-30T10:00:00.000+0000",
       "modules": [{"id": "m", "artifacts": [{"name": "tool.bin", "sha1": "2aae6c35c94fcfb415dbe95f408b9ce91ee846ed"}]}]}
      """
    When I run jf "release-bundle-create built 1.0.0 --build-name rb2-build --build-number 1 --signing-key rb2-signer --sync=true --url {platform} --user admin --password {password}"
    Then the command succeeds
    And the server answered 201 to POST "/lifecycle/api/v2/release_bundle" since the last command
    And the server answered no request with 500 since the last command
    When I GET "/lifecycle/api/v2/release_bundle/statuses/built/1.0.0" as admin
    Then the response status is 200
    And the JSON field "status" equals "COMPLETED"
    And the signed statement of release bundle "built" version "1.0.0" verifies against the key pair "rb2-signer"
    And the statement lists 1 files
    And the statement lists the file "artifacts/generic/bin/tool.bin" from "rb2-local"
    And the statement has a source of type "BUILDS"
    # The version keeps the build's document beside its files.
    When I GET "/artifactory/release-bundles-v2/built/1.0.0/builds/artifactory-build-info/rb2-build/1-1798624800000.json" as admin
    Then the response status is 200
    And the response body contains "rb2-build"
    When I GET "/artifactory/release-bundles-v2/built/1.0.0/artifacts/generic/bin/tool.bin" as admin
    Then the response status is 200
    And the response body is "hello world"

  Scenario: jf release-bundle-create makes a version from another version
    When I POST "/lifecycle/api/v2/release_bundle?async=false" as admin with body:
      """
      {"release_bundle_name": "base", "release_bundle_version": "1.0.0", "source_type": "artifacts",
       "source": {"artifacts": [{"path": "rb2-local/app/a.txt"}, {"path": "rb2-local/app/b.txt"}]}}
      """
    Then the response status is 201
    When I run jf "release-bundle-create next 1.0.0 --source-type-release-bundles name=base,version=1.0.0 --signing-key rb2-signer --sync=true --url {platform} --user admin --password {password}"
    Then the command succeeds
    And the server answered 201 to POST "/lifecycle/api/v2/release_bundle" since the last command
    And the server answered no request with 500 since the last command
    When I GET "/lifecycle/api/v2/release_bundle/statuses/next/1.0.0" as admin
    Then the response status is 200
    And the JSON field "status" equals "COMPLETED"
    And the signed statement of release bundle "next" version "1.0.0" verifies against the key pair "rb2-signer"
    And the statement lists 2 files
    # Each file keeps the repository its first version took it from.
    And the statement lists the file "artifacts/generic/app/a.txt" from "rb2-local"
    And the statement lists the file "artifacts/generic/app/b.txt" from "rb2-local"
    And the statement has a source of type "RELEASE_BUNDLES"
    When I GET "/artifactory/release-bundles-v2/next/1.0.0/artifacts/generic/app/b.txt" as admin
    Then the response status is 200
    And the response body is "b"

  Scenario: One request names several sources, and a source that is missing fails it
    When I POST "/lifecycle/api/v2/release_bundle?async=false" as admin with body:
      """
      {"release_bundle_name": "several", "release_bundle_version": "1.0.0", "sources": [
        {"source_type": "artifacts", "artifacts": [{"path": "rb2-local/app/a.txt"}]},
        {"source_type": "aql", "aql": "items.find({\"repo\":\"rb2-local\",\"path\":\"app\"})"}]}
      """
    Then the response status is 201
    When I GET "/artifactory/release-bundles-v2/several/1.0.0/artifacts/generic/app/b.txt" as admin
    Then the response status is 200
    And the response body is "b"
    When I POST "/lifecycle/api/v2/release_bundle?async=false" as admin with body:
      """
      {"release_bundle_name": "unbuilt", "release_bundle_version": "1.0.0", "source_type": "builds",
       "source": {"builds": [{"build_name": "rb2-absent", "build_number": "1"}]}}
      """
    Then the response status is 404
    And the JSON field "errors.0.message" equals "Build not found, name: rb2-absent, number: 1, repository: artifactory-build-info, started: null"
    When I POST "/lifecycle/api/v2/release_bundle?async=false" as admin with body:
      """
      {"release_bundle_name": "unpacked", "release_bundle_version": "1.0.0", "source_type": "packages",
       "source": {"packages": [{"package_name": "lib", "package_version": "1.0.0", "package_type": "npm", "repository_key": "rb2-local"}]}}
      """
    Then the response status is 404
    And the JSON field "errors.0.message" equals "Release Bundle source package not found: rb2-local:lib/1.0.0"

  Scenario: jf release-bundle-search and jf release-bundle-annotate read, tag and annotate a version
    Given a file "artifacts-spec.json" with content:
      """
      {"files": [{"pattern": "rb2-local/app/*.txt"}]}
      """
    When I run jf "release-bundle-create read 1.0.0 --spec {dir}/artifacts-spec.json --signing-key rb2-signer --sync=true --url {platform} --user admin --password {password}"
    Then the command succeeds
    # The search takes no server options and reads the configured server.
    When I run jf "config add aw --url {platform} --artifactory-url {url} --user admin --password {password} --interactive=false"
    Then the command succeeds
    When I run jf "release-bundle-search versions read"
    Then the command succeeds
    And the server answered 200 to GET "/lifecycle/api/v2/release_bundle/records/read" since the last command
    And the server answered no request with 500 since the last command
    When I run jf "release-bundle-search names"
    Then the command succeeds
    And the server answered 200 to GET "/lifecycle/api/v2/release_bundle/groups" since the last command
    And the server answered no request with 500 since the last command
    # The tag is a column of the version; the CLI sends it with a member
    # "exist" that the server ignores.
    When I run jf "release-bundle-annotate read 1.0.0 --tag=approved --url {platform} --user admin --password {password}"
    Then the command succeeds
    And the server answered 200 to PUT "/lifecycle/api/v2/release_bundle/records/read/1.0.0/tag" since the last command
    When I GET "/lifecycle/api/v2/release_bundle/records/read?tag=approved" as admin
    Then the response status is 200
    And the JSON field "total" is the number 1
    And the JSON field "release_bundles.0.release_bundle_version" equals "1.0.0"
    And the JSON field "release_bundles.0.tag" equals "approved"
    And the JSON field "release_bundles.0.status" equals "COMPLETED"
    # Properties are set on the signed statement through the storage API,
    # the one path of the storing repository open to a client's change.
    When I run jf "release-bundle-annotate read 1.0.0 --properties team=core;env=prod --url {platform} --user admin --password {password}"
    Then the command succeeds
    And the server answered 204 to PUT "/artifactory/api/storage/release-bundles-v2/read/1.0.0/release-bundle.json.evd" since the last command
    When I GET "/artifactory/api/storage/release-bundles-v2/read/1.0.0/release-bundle.json.evd?properties" as admin
    Then the response status is 200
    And the JSON field "properties.team.0" equals "core"
    And the JSON field "properties.env.0" equals "prod"
    When I run jf "release-bundle-annotate read 1.0.0 --del-prop env --url {platform} --user admin --password {password}"
    Then the command succeeds
    And the server answered 204 to DELETE "/artifactory/api/storage/release-bundles-v2/read/1.0.0/release-bundle.json.evd" since the last command
    When I GET "/artifactory/api/storage/release-bundles-v2/read/1.0.0/release-bundle.json.evd?properties" as admin
    Then the response status is 200
    And the JSON field "properties.team.0" equals "core"
    And the JSON field "properties.env" does not exist
    # A file of the version stays closed to the same change.
    When I PUT "/artifactory/api/storage/release-bundles-v2/read/1.0.0/artifacts/generic/app/a.txt?properties=team=core" as admin
    Then the response status is 400
    And the JSON field "errors.0.message" equals "Forbidden to create properties in Release Bundles repository"
    # The record, the latest version, the existence check and the search by
    # a file the version holds.
    When I GET "/lifecycle/api/v2/release_bundle/records/read/1.0.0" as admin
    Then the response status is 200
    And the JSON field "total_artifacts_count" is the number 2
    And the JSON field "artifacts" has 2 entries
    And the response body contains "app/a.txt"
    And the response body contains "app/b.txt"
    And the response body contains "rb2-local"
    When I GET "/lifecycle/api/v2/release_bundle/records/read/latest" as admin
    Then the response status is 200
    And the JSON field "total_artifacts_count" is the number 2
    When I GET "/lifecycle/api/v2/release_bundle/existence/read/1.0.0" as admin
    Then the response status is 200
    And the JSON field "exists" is true
    When I GET "/lifecycle/api/v2/release_bundle/existence/read/9.9.9" as admin
    Then the response status is 200
    And the JSON field "exists" equals "false"
    When I GET "/lifecycle/api/v2/release_bundle/names" as admin
    Then the response status is 200
    And the JSON field "release_bundles" has 1 entries
    And the JSON field "release_bundles.0.release_bundle_name" equals "read"
    And the JSON field "release_bundles.0.project_key" equals "default"
    When I GET "/lifecycle/api/v2/release_bundle/search-by-artifact?artifact_path=app/a.txt" as admin
    Then the response status is 200
    And the JSON field "release_bundles.0.release_bundle_name" equals "read"
    And the JSON field "release_bundles.0.release_bundle_version" equals "1.0.0"
    When I run jf "release-bundle-annotate read 9.9.9 --tag=approved --url {platform} --user admin --password {password}"
    Then the command fails
    And the server answered 404 to PUT "/lifecycle/api/v2/release_bundle/records/read/9.9.9/tag" since the last command

  Scenario: jf release-bundle-create --draft, release-bundle-update and release-bundle-finalize assemble a version
    # The CLI runs the draft commands only against Artifactory 7.136.0 or
    # later, which the version this server reports passes.
    Given a file "draft-spec.json" with content:
      """
      {"files": [{"pattern": "rb2-local/app/a.txt"}]}
      """
    And a file "more-spec.json" with content:
      """
      {"files": [{"pattern": "rb2-local/app/b.txt"}]}
      """
    When I run jf "release-bundle-create drafted 1.0.0 --draft --spec {dir}/draft-spec.json --sync=true --url {platform} --user admin --password {password}"
    Then the command succeeds
    And the server answered 201 to POST "/lifecycle/api/v2/release_bundle" since the last command
    And the server answered no request with 500 since the last command
    When I GET "/lifecycle/api/v2/release_bundle/statuses/drafted/1.0.0" as admin
    Then the response status is 200
    And the JSON field "status" equals "DRAFT"
    # A draft is not signed: it holds an unsigned document where a version
    # holds its signed statement.
    When I GET "/artifactory/release-bundles-v2/drafted/1.0.0/release-bundle.json.draft" as admin
    Then the response status is 200
    And the JSON field "draft" is true
    And the JSON field "artifacts" has 1 entries
    When I GET "/lifecycle/api/v2/release_bundle/signatures/drafted/1.0.0" as admin
    Then the response status is 404
    And the JSON field "errors.0.message" equals "Path not found: release-bundles-v2/drafted/1.0.0/release-bundle.json.evd"
    When I run jf "release-bundle-update drafted 1.0.0 --add --spec {dir}/more-spec.json --sync=true --url {platform} --user admin --password {password}"
    Then the command succeeds
    And the server answered 200 to PATCH "/lifecycle/api/v2/release_bundle" since the last command
    And the server answered no request with 500 since the last command
    When I GET "/lifecycle/api/v2/release_bundle/statuses/drafted/1.0.0" as admin
    Then the response status is 200
    And the JSON field "status" equals "DRAFT"
    When I GET "/lifecycle/api/v2/release_bundle/records/drafted/1.0.0" as admin
    Then the response status is 200
    And the JSON field "total_artifacts_count" is the number 2
    When I GET "/artifactory/release-bundles-v2/drafted/1.0.0/artifacts/generic/app/b.txt" as admin
    Then the response status is 200
    When I run jf "release-bundle-finalize drafted 1.0.0 --signing-key rb2-signer --sync=true --url {platform} --user admin --password {password}"
    Then the command succeeds
    And the server answered 200 to POST "/lifecycle/api/v2/release_bundle/drafted/1.0.0/finalize" since the last command
    And the server answered no request with 500 since the last command
    When I GET "/lifecycle/api/v2/release_bundle/statuses/drafted/1.0.0" as admin until the response body contains "COMPLETED"
    Then the response status is 200
    And the JSON field "status" equals "COMPLETED"
    And the signed statement of release bundle "drafted" version "1.0.0" verifies against the key pair "rb2-signer"
    When I GET "/artifactory/release-bundles-v2/drafted/1.0.0/release-bundle.json.draft" as admin
    Then the response status is 404
    # A finalized version is as closed as any other.
    When I run jf "release-bundle-update drafted 1.0.0 --add --spec {dir}/more-spec.json --sync=true --url {platform} --user admin --password {password}"
    Then the command fails
    And the server answered 403 to PATCH "/lifecycle/api/v2/release_bundle" since the last command
    When I POST "/lifecycle/api/v2/release_bundle/drafted/1.0.0/finalize" as admin with body:
      """
      {}
      """
    Then the response status is 403
    And the JSON field "errors.0.message" equals "Only draft Release Bundles can be finalized"

  Scenario: jf release-bundle-delete-local deletes a version, which the deleted list shows and a restore brings back
    Given a file "gone-spec.json" with content:
      """
      {"files": [{"pattern": "rb2-local/app/a.txt"}]}
      """
    When I run jf "release-bundle-create gone 1.0.0 --spec {dir}/gone-spec.json --signing-key rb2-signer --sync=true --url {platform} --user admin --password {password}"
    Then the command succeeds
    # With --sync the CLI sends async=false and accepts only 204.
    When I run jf "release-bundle-delete-local gone 1.0.0 --quiet --sync=true --url {platform} --user admin --password {password}"
    Then the command succeeds
    And the server answered 204 to DELETE "/lifecycle/api/v2/release_bundle/records/gone/1.0.0" since the last command
    And the server answered no request with 500 since the last command
    When I GET "/lifecycle/api/v2/release_bundle/statuses/gone/1.0.0" as admin
    Then the response status is 404
    And the JSON field "errors.0.message" equals "Record not found, repository: release-bundles-v2, name: gone, version: 1.0.0"
    When I GET "/artifactory/release-bundles-v2/gone/1.0.0/artifacts/generic/app/a.txt" as admin
    Then the response status is 404
    When I GET "/lifecycle/api/v2/release_bundle/records/deleted" as admin
    Then the response status is 200
    And the JSON field "release_bundles" has 1 entries
    And the JSON field "release_bundles.0.release_bundle_name" equals "gone"
    And the JSON field "release_bundles.0.release_bundle_version" equals "1.0.0"
    And the JSON field "release_bundles.0.deleted_by" equals "admin"
    # A second delete finds nothing, and the CLI reports it.
    When I run jf "release-bundle-delete-local gone 1.0.0 --quiet --sync=true --url {platform} --user admin --password {password}"
    Then the command fails
    And the server answered 404 to DELETE "/lifecycle/api/v2/release_bundle/records/gone/1.0.0" since the last command
    # The CLI has no restore: the operation is asked for directly.
    When I POST "/lifecycle/api/v2/release_bundle/records/gone/1.0.0/restore" as admin with body:
      """
      {}
      """
    Then the response status is 201
    And the JSON field "release_bundle_name" equals "gone"
    When I GET "/lifecycle/api/v2/release_bundle/statuses/gone/1.0.0" as admin
    Then the response status is 200
    And the JSON field "status" equals "COMPLETED"
    And the signed statement of release bundle "gone" version "1.0.0" verifies against the key pair "rb2-signer"
    When I GET "/artifactory/release-bundles-v2/gone/1.0.0/artifacts/generic/app/a.txt" as admin
    Then the response status is 200
    And the response body is "a"
    When I GET "/lifecycle/api/v2/release_bundle/records/deleted" as admin
    Then the response status is 200
    And the JSON field "release_bundles" has 0 entries
    # Without --sync=true the CLI accepts the 200 of a delete that is not waited for.
    When I run jf "release-bundle-delete-local gone 1.0.0 --quiet --sync=false --url {platform} --user admin --password {password}"
    Then the command succeeds
    And the server answered 200 to DELETE "/lifecycle/api/v2/release_bundle/records/gone/1.0.0" since the last command
    When I GET "/lifecycle/api/v2/release_bundle/statuses/gone/1.0.0" as admin until the response status is 404
    Then the response status is 404

  Scenario: jf release-bundle-promote places a version's files in the repositories of a stage
    Given I PUT "/artifactory/api/repositories/rb2-dev" as admin with body:
      """
      {"rclass": "local", "packageType": "generic", "environments": ["DEV"]}
      """
    And I PUT "/artifactory/api/repositories/rb2-prod" as admin with body:
      """
      {"rclass": "local", "packageType": "generic", "environments": ["PROD"]}
      """
    And a file "promote-spec.json" with content:
      """
      {"files": [{"pattern": "rb2-local/app/*.txt"}]}
      """
    When I run jf "release-bundle-create app 1.0.0 --spec {dir}/promote-spec.json --signing-key rb2-signer --sync=true --url {platform} --user admin --password {password}"
    Then the command succeeds
    # With --sync the CLI sends async=false and accepts only 201.
    When I run jf "release-bundle-promote app 1.0.0 DEV --signing-key rb2-signer --sync=true --url {platform} --user admin --password {password}"
    Then the command succeeds
    And the server answered 201 to POST "/lifecycle/api/v2/promotion/records/app/1.0.0" since the last command
    And the server answered no request with 500 since the last command
    When I GET "/artifactory/rb2-dev/app/a.txt" as admin
    Then the response status is 200
    And the response body is "a"
    When I GET "/artifactory/rb2-dev/app/b.txt" as admin
    Then the response status is 200
    And the response body is "b"
    When I GET "/lifecycle/api/v2/promotion/records/app/1.0.0" as admin
    Then the response status is 200
    And the JSON field "promotions" has 1 entries
    And the JSON field "promotions.0.status" equals "COMPLETED"
    And the JSON field "promotions.0.stage" equals "DEV"
    And the JSON field "promotions.0.created_by" equals "admin"
    When I GET "/lifecycle/api/v2/release_bundle/records/app" as admin
    Then the response status is 200
    And the JSON field "release_bundles.0.current_stage" equals "DEV"
    And the JSON field "release_bundles.0.release_status" equals "PRE_RELEASE"
    # Without --sync=true the CLI accepts the 200 of a promotion that is not
    # waited for; the version is released once its files are at the release
    # stage.
    When I run jf "release-bundle-promote app 1.0.0 PROD --signing-key rb2-signer --sync=false --url {platform} --user admin --password {password}"
    Then the command succeeds
    And the server answered 200 to POST "/lifecycle/api/v2/promotion/records/app/1.0.0" since the last command
    When I GET "/lifecycle/api/v2/promotion/release-bundles-by-environment/PROD" as admin until the JSON field "promotions" has 1 entries
    Then the response status is 200
    And the JSON field "promotions.0.release_bundle_name" equals "app"
    When I GET "/artifactory/rb2-prod/app/a.txt" as admin
    Then the response status is 200
    And the response body is "a"
    When I GET "/lifecycle/api/v2/release_bundle/records/app" as admin
    Then the response status is 200
    And the JSON field "release_bundles.0.release_status" equals "RELEASED"
    # A stage outside the lifecycle is refused, and the CLI reports it.
    When I run jf "release-bundle-promote app 1.0.0 NOPE --signing-key rb2-signer --sync=true --url {platform} --user admin --password {password}"
    Then the command fails
    And the server answered 400 to POST "/lifecycle/api/v2/promotion/records/app/1.0.0" since the last command
    When I GET "/lifecycle/api/v2/promotion/records/app/1.0.0" as admin
    Then the response status is 200
    And the JSON field "promotions" has 2 entries

  Scenario: The release bundle query answers a promoted version with its artifacts and its evidence
    Given I PUT "/artifactory/api/repositories/rb2-dev" as admin with body:
      """
      {"rclass": "local", "packageType": "generic", "environments": ["DEV"]}
      """
    And a file "graph-spec.json" with content:
      """
      {"files": [{"pattern": "rb2-local/app/*.txt"}]}
      """
    When I run jf "release-bundle-create app 1.0.0 --spec {dir}/graph-spec.json --signing-key rb2-signer --sync=true --url {platform} --user admin --password {password}"
    Then the command succeeds
    When I run jf "release-bundle-promote app 1.0.0 DEV --signing-key rb2-signer --sync=true --url {platform} --user admin --password {password}"
    Then the command succeeds
    When I POST "/onemodel/api/v1/graphql" as admin with body:
      """
      {"query": "{ releaseBundleVersion { getVersion(name: \"app\", version: \"1.0.0\") { createdBy evidenceConnection { totalCount edges { node { predicateType } } } artifactsConnection(first: 100) { totalCount edges { node { name sourceRepositoryPath packageType } } } fromBuilds { name } } } }"}
      """
    Then the response status is 200
    And the JSON field "data.releaseBundleVersion.getVersion.createdBy" equals "admin"
    And the JSON field "data.releaseBundleVersion.getVersion.evidenceConnection.edges" has 1 entries
    And the JSON field "data.releaseBundleVersion.getVersion.evidenceConnection.edges.0.node.predicateType" equals "https://jfrog.com/evidence/promotion/v1"
    And the JSON field "data.releaseBundleVersion.getVersion.artifactsConnection.edges" has 2 entries
    And the JSON field "data.releaseBundleVersion.getVersion.artifactsConnection.edges.0.node.sourceRepositoryPath" equals "rb2-local/app/a.txt"
    And the JSON field "data.releaseBundleVersion.getVersion.artifactsConnection.edges.1.node.name" equals "b.txt"

  Scenario: A promoted file is protected until its promotion is rolled back or deleted
    Given I PUT "/artifactory/api/repositories/rb2-dev" as admin with body:
      """
      {"rclass": "local", "packageType": "generic", "environments": ["DEV"]}
      """
    And I PUT "/artifactory/api/repositories/rb2-prod" as admin with body:
      """
      {"rclass": "local", "packageType": "generic", "environments": ["PROD"]}
      """
    When I POST "/lifecycle/api/v2/release_bundle?async=false" as admin with body:
      """
      {"release_bundle_name": "held", "release_bundle_version": "1.0.0", "source_type": "artifacts",
       "source": {"artifacts": [{"path": "rb2-local/app/a.txt"}]}}
      """
    Then the response status is 201
    When I POST "/lifecycle/api/v2/promotion/records/held/1.0.0?async=false" as admin with body:
      """
      {"stage": "DEV"}
      """
    Then the response status is 201
    When I DELETE "/artifactory/rb2-dev/app/a.txt" as admin
    Then the response status is 409
    And the JSON field "errors.0.message" equals "The artifact rb2-dev/app/a.txt is protected by Release Bundle v2 held:1.0.0 and cannot be deleted directly. Delete that promotion."
    When I PUT "/artifactory/rb2-dev/app/a.txt" as admin with body:
      """
      other
      """
    Then the response status is 409
    When I GET "/artifactory/rb2-dev/app/a.txt" as admin
    Then the response status is 200
    And the response body is "a"
    # A move takes the file to the next stage, and its rollback puts it back.
    When I POST "/lifecycle/api/v2/promotion/records/held/1.0.0?async=false&operation=move" as admin with body:
      """
      {"stage": "PROD"}
      """
    Then the response status is 201
    When I GET "/artifactory/rb2-dev/app/a.txt" as admin
    Then the response status is 404
    When I POST "/lifecycle/api/v2/promotion/rollback/held/1.0.0?from_stage=PROD&async=false" as admin with body:
      """
      {}
      """
    Then the response status is 201
    And the JSON field "rollback_from_stage" equals "PROD"
    And the JSON field "rollback_to_stage" equals "DEV"
    When I GET "/artifactory/rb2-prod/app/a.txt" as admin
    Then the response status is 404
    When I GET "/artifactory/rb2-dev/app/a.txt" as admin
    Then the response status is 200
    And the response body is "a"
    When I DELETE "/artifactory/rb2-dev/app/a.txt" as admin
    Then the response status is 409
    When I GET "/lifecycle/api/v2/promotion/records/held/1.0.0" as admin
    Then the response status is 200
    And the JSON field "promotions" has 1 entries
    # With a stage the CLI deletes the version's promotions to it, one
    # request each, and the version stays.
    When I run jf "release-bundle-delete-local held 1.0.0 DEV --quiet --sync=true --url {platform} --user admin --password {password}"
    Then the command succeeds
    When I GET "/artifactory/rb2-dev/app/a.txt" as admin
    Then the response status is 404
    When I GET "/lifecycle/api/v2/promotion/records/held/1.0.0" as admin
    Then the response status is 200
    And the JSON field "promotions" has 0 entries
