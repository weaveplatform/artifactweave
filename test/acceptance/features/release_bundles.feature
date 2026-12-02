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
