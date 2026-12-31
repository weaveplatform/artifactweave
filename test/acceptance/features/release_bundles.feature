@jf @release_bundles
Feature: Release bundle v1 versions
  The JFrog CLI's jf ds commands manage release bundle v1 versions through
  the Distribution API (decision 0023). jf ds rbc posts a version and
  accepts only 201, jf ds rbu puts its new content and expects 200, and
  jf ds rbdel --delete-from-dist without distribution rules deletes the
  version from this instance, expecting 204 (jfrog-client-go distribution
  services). A pattern with a placeholder target reaches the server as a
  path mapping, and --target-props as added properties. The version
  freezes what its queries selected; deleting it leaves the files where
  they were.

  Background:
    Given the registry is running
    And the JFrog CLI is available
    And I PUT "/artifactory/api/repositories/rb-local" as admin with body:
      """
      {"rclass": "local", "packageType": "generic"}
      """
    And I PUT "/artifactory/rb-local/app/a.jar" as admin with body:
      """
      a
      """
    And I PUT "/artifactory/rb-local/app/b.jar" as admin with body:
      """
      b
      """

  Scenario: jf ds rbc creates a version, jf ds rbu changes it and jf ds rbdel deletes it
    When I run jf "ds rbc app 1.0 rb-local/app/(*).jar --target prod/{1}.jar --target-props release=1.0 --desc first --url {platform}/distribution/ --user admin --password {password}"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    When I GET "/distribution/api/v1/release_bundle/app/1.0" as admin
    Then the response status is 200
    And the JSON field "state" equals "OPEN"
    And the JSON field "status" equals "OPEN"
    And the JSON field "description" equals "first"
    And the JSON field "created_by" equals "admin"
    And the JSON field "artifacts" has 2 entries
    And the JSON field "artifacts.0.source_repo_path" equals "rb-local/app/a.jar"
    And the JSON field "artifacts.0.target_repo_path" equals "prod/a.jar"
    And the JSON field "artifacts.1.target_repo_path" equals "prod/b.jar"
    And the JSON field "artifacts.0.props.0.key" equals "release"
    And the JSON field "artifacts.0.props.0.values.0" equals "1.0"
    # A second create of the same version is refused.
    When I run jf "ds rbc app 1.0 rb-local/app/*.jar --url {platform}/distribution/ --user admin --password {password}"
    Then the command fails
    When I run jf "ds rbu app 1.0 rb-local/app/a.jar --desc second --url {platform}/distribution/ --user admin --password {password}"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    When I GET "/distribution/api/v1/release_bundle/app/LATEST" as admin
    Then the response status is 200
    And the JSON field "description" equals "second"
    And the JSON field "artifacts" has 1 entries
    And the JSON field "artifacts.0.target_repo_path" equals "rb-local/app/a.jar"
    When I GET "/distribution/api/v1/release_bundle/app" as admin
    Then the response status is 200
    And the JSON field "0.version" equals "1.0"
    When I run jf "ds rbdel app 1.0 --delete-from-dist --quiet --url {platform}/distribution/ --user admin --password {password}"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    When I GET "/distribution/api/v1/release_bundle/app/1.0" as admin
    Then the response status is 404
    When I GET "/artifactory/rb-local/app/a.jar" as admin
    Then the response status is 200

  # jf ds rbs posts .../sign and needs 200 with X-Checksum-Sha256, which
  # --detailed-summary prints; the version is SIGNED at once and STORED
  # once its work item has copied it into release-bundles (decision 0023).
  # The stored manifest's SHA-256 is the digest the client printed. jf ds
  # rbdel then removes the stored copy with the version.
  Scenario: jf ds rbs signs a version and the server stores it
    Given I upload a generated GPG signing key "rb-key" locked with passphrase "rb-acc-pass" as admin
    When I run jf "ds rbc app 1.0 rb-local/app/(*).jar --target prod/{1}.jar --url {platform}/distribution/ --user admin --password {password}"
    Then the command succeeds
    When I run jf "ds rbs app 1.0 --passphrase rb-acc-pass --repo release-bundles --detailed-summary --url {platform}/distribution/ --user admin --password {password}"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    And I keep the JSON field "sha256" of the output as "digest"
    When I HEAD "/distribution/api/v1/release_bundle/app/1.0" as admin
    Then the response status is 200
    And the response header "X-Checksum-Sha256" is the kept value "digest"
    And within 30 seconds the body of GET "/distribution/api/v1/release_bundle/app/1.0" as admin contains "STORED"
    When I GET "/artifactory/api/storage/release-bundles/app/1.0/release-bundle.json" as admin
    Then the response status is 200
    And the JSON field "checksums.sha256" is the kept value "digest"
    When I GET "/artifactory/release-bundles/app/1.0/prod/a.jar" as admin
    Then the response status is 200
    # A signed version is immutable: a second sign and an update fail.
    When I run jf "ds rbs app 1.0 --passphrase rb-acc-pass --url {platform}/distribution/ --user admin --password {password}"
    Then the command fails
    When I run jf "ds rbu app 1.0 rb-local/app/a.jar --url {platform}/distribution/ --user admin --password {password}"
    Then the command fails
    # Deleting the stored version from Distribution removes its folder in
    # release-bundles with it, and leaves its sources.
    When I run jf "ds rbdel app 1.0 --delete-from-dist --quiet --url {platform}/distribution/ --user admin --password {password}"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    When I GET "/artifactory/api/storage/release-bundles/app/1.0" as admin
    Then the response status is 404
    When I GET "/artifactory/rb-local/app/a.jar" as admin
    Then the response status is 200

  # AQL's releases and release_artifacts domains answer an administrator
  # over the versions this instance holds (#2090): a stored source version
  # with its status and type, and its artifacts at their stored copies, with
  # the items they are.
  Scenario: AQL finds a version jf ds rbc --sign created
    Given I upload a generated GPG signing key "rb-key" locked with passphrase "rb-acc-pass" as admin
    When I run jf "ds rbc app 3.0 rb-local/app/(*).jar --target prod/{1}.jar --sign --passphrase rb-acc-pass --url {platform}/distribution/ --user admin --password {password}"
    Then the command succeeds
    And within 30 seconds the body of GET "/distribution/api/v1/release_bundle/app/3.0" as admin contains "STORED"
    When I POST "/artifactory/api/search/aql" as admin with body:
      """
      releases.find({"name":"app","version":"3.0"}).include("version","status","type")
      """
    Then the response status is 200
    And the JSON field "results" has 1 entries
    And the response body contains "COMPLETE"
    And the response body contains "SOURCE"
    When I POST "/artifactory/api/search/aql" as admin with body:
      """
      release_artifacts.find({"release.name":"app"}).include("path","item.name")
      """
    Then the response status is 200
    And the JSON field "results" has 2 entries
    And the response body contains "release-bundles/app/3.0/prod/a.jar"
    And the response body contains "release-bundles/app/3.0/prod/b.jar"
    # An items query reaches the release artifacts at its items' paths.
    When I POST "/artifactory/api/search/aql" as admin with body:
      """
      items.find({"release_artifact.release.name":"app","release_artifact.release.version":"3.0"})
      """
    Then the response status is 200
    And the JSON field "results" has 2 entries
    And the JSON field "results.0.repo" equals "release-bundles"
    And the JSON field "results.0.path" equals "app/3.0/prod"
    # A run that produced a.jar reaches its stored copy through the SHA-1
    # they share, and the release artifact at its path (#2142).
    When I PUT "/artifactory/api/build" as admin with body:
      """
      {"name": "ci", "number": "7", "started": "2026-12-01T00:00:00.000+0000",
       "modules": [{"id": "m", "artifacts": [{"name": "a.jar", "sha1": "86f7e437faa5a7fce15d1ddcb9eaeaea377667b8"}]}]}
      """
    Then the response status is 204
    When I POST "/artifactory/api/search/aql" as admin with body:
      """
      builds.find({"module.artifact.item.release_artifact.release.name":"app"}).include("name","number")
      """
    Then the response status is 200
    And the JSON field "results" has 1 entries
    And the response body contains "build.name"
    And the response body contains "ci"
    When I POST "/artifactory/api/search/aql" as admin with body:
      """
      items.find({"repo":"rb-local","artifact.item.release_artifact.release.version":"3.0"})
      """
    Then the response status is 200
    And the JSON field "results" has 1 entries
    And the JSON field "results.0.name" equals "a.jar"
    And the server answered no request with 500 since the last command

  # jf ds rbc --sign sets sign_immediately and reads the same header.
  Scenario: jf ds rbc --sign creates a signed version
    Given I upload a generated GPG signing key "rb-key" locked with passphrase "rb-acc-pass" as admin
    When I run jf "ds rbc app 2.0 rb-local/app/*.jar --sign --passphrase rb-acc-pass --detailed-summary --url {platform}/distribution/ --user admin --password {password}"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    And I keep the JSON field "sha256" of the output as "digest"
    When I HEAD "/distribution/api/v1/release_bundle/app/2.0" as admin
    Then the response status is 200
    And the response header "X-Checksum-Sha256" is the kept value "digest"
    And within 30 seconds the body of GET "/distribution/api/v1/release_bundle/app/2.0" as admin contains "STORED"

  # jf ds rbd posts .../distribution/{name}/{version} (DIST-05). An
  # instance without a paired edge selects none: the dry run and the real
  # run are refused with 400 and the reason, and no tracker is written, so
  # the version's tracker list is empty and a tracker read answers 404.
  # The edges, from this instance alone, read 200.
  Scenario: jf ds rbd without a paired edge is refused
    Given I upload a generated GPG signing key "rb-key" locked with passphrase "rb-acc-pass" as admin
    When I run jf "ds rbc app 3.0 rb-local/app/*.jar --sign --passphrase rb-acc-pass --url {platform}/distribution/ --user admin --password {password}"
    Then the command succeeds
    When I run jf "ds rbd app 3.0 --site * --dry-run --url {platform}/distribution/ --user admin --password {password}"
    Then the command fails
    And the output contains "The distribution rules select no edge"
    And the server answered no request with 500 since the last command
    When I run jf "ds rbd app 3.0 --site * --sync --max-wait-minutes 1 --url {platform}/distribution/ --user admin --password {password}"
    Then the command fails
    And the output contains "The distribution rules select no edge"
    And the server answered no request with 500 since the last command
    When I GET "/distribution/api/v1/release_bundle/app/3.0/distribution" as admin
    Then the response status is 200
    And the response body contains "[]"
    When I GET "/distribution/api/v1/release_bundle/app/3.0/distribution/1" as admin
    Then the response status is 404
    And the response body contains "Distribution tracker 1 of release bundle app/3.0 does not exist"
    When I GET "/distribution/api/v1/distribution/edge_nodes?include_source_artifactory=true" as admin
    Then the response status is 200
    And the JSON field "edge_nodes" has 1 entries
    And the JSON field "edge_nodes.0.type" equals "artifactory"

  # jf ds rbdel with rules posts .../distribution/{name}/{version}/delete
  # (DIST-06). With no paired edge the rules select none: the dry run and
  # the real run are refused with 400 and the reason, and the version stays,
  # so its distribution read still answers 200.
  Scenario: jf ds rbdel from edges without a paired edge is refused
    Given I upload a generated GPG signing key "rb-key" locked with passphrase "rb-acc-pass" as admin
    When I run jf "ds rbc app 4.0 rb-local/app/*.jar --sign --passphrase rb-acc-pass --url {platform}/distribution/ --user admin --password {password}"
    Then the command succeeds
    When I run jf "ds rbdel app 4.0 --site * --dry-run --quiet --url {platform}/distribution/ --user admin --password {password}"
    Then the command fails
    And the output contains "The distribution rules select no edge"
    And the server answered no request with 500 since the last command
    When I run jf "ds rbdel app 4.0 --site * --delete-from-dist --sync --max-wait-minutes 1 --quiet --url {platform}/distribution/ --user admin --password {password}"
    Then the command fails
    And the output contains "The distribution rules select no edge"
    And the server answered no request with 500 since the last command
    When I GET "/distribution/api/v1/release_bundle/app/4.0/distribution" as admin
    Then the response status is 200
    And the response body contains "[]"

  # A release bundle v2 storing repository is a releasebundles repository
  # whose key is release-bundles-v2 or ends in -release-bundles-v2 (decision
  # 0046). It refuses a client with the 400s captured from 7.x against
  # release-bundles-v2, not with v1's answers. The copy out is the captured
  # direction and needs a file only a bundle write can place, so the copy
  # here is the copy in, which answers the same by this server's choice [I].
  Scenario: A release bundle v2 storing repository refuses a deploy, a property set and a copy in [I]
    When I PUT "/artifactory/api/repositories/acc-release-bundles-v2" as admin with body:
      """
      {"rclass": "local", "packageType": "releasebundles"}
      """
    Then the response status is 200
    When I PUT "/artifactory/acc-release-bundles-v2/app/1.0/a.jar" as admin with body:
      """
      a
      """
    Then the response status is 400
    And the response body contains "org.artifactory.exception.CancelException: Forbidden to deploy artifacts to Release Bundles repository"
    When I PUT "/artifactory/api/storage/acc-release-bundles-v2?properties=k=v" as admin
    Then the response status is 400
    And the response body contains "Forbidden to create properties in Release Bundles repository"
    When I POST "/artifactory/api/copy/rb-local/app/a.jar?to=/acc-release-bundles-v2/app/1.0/a.jar" as admin
    Then the response status is 400
    And the response body contains "Forbidden to copy/move artifacts from/to Release Bundles repository"
    When I GET "/artifactory/api/storage/acc-release-bundles-v2/app" as admin
    Then the response status is 404
    When I GET "/artifactory/rb-local/app/a.jar" as admin
    Then the response status is 200
