Feature: Repositories API
  Repository configuration through the Artifactory REST API (research 02), as
  the JFrog CLI and the Terraform provider drive it.

  Background:
    Given the registry is running

  Scenario: An admin creates, reads, updates and deletes a repository
    When I PUT "/artifactory/api/repositories/generic-local" as admin with body:
      """
      {"rclass": "local", "packageType": "generic", "description": "first"}
      """
    Then the response status is 200
    And the response body is "Successfully created repository 'generic-local'"
    When I GET "/artifactory/api/repositories/generic-local" as admin
    Then the response status is 200
    And the JSON field "includesPattern" equals "**/*"
    When I POST "/artifactory/api/repositories/generic-local" as admin with body:
      """
      {"description": "second"}
      """
    Then the response status is 200
    When I GET "/artifactory/api/repositories/?type=local" as admin
    Then the response status is 200
    And the JSON field "1.key" equals "generic-local"
    And the JSON field "1.description" equals "second"
    When I DELETE "/artifactory/api/repositories/generic-local" as admin
    Then the response status is 200
    And the JSON field "statusMsg" equals "Repository 'generic-local' and all its content have been removed successfully."
    When I GET "/artifactory/api/repositories/generic-local" as admin
    Then the response status is 404

  Scenario: Reads spell package types and empty fields as Artifactory 7.x does
    When I PUT "/artifactory/api/repositories/generic-local" as admin with body:
      """
      {"rclass": "local", "packageType": "generic"}
      """
    Then the response status is 200
    When I PUT "/artifactory/api/repositories/rpm-local" as admin with body:
      """
      {"rclass": "local", "packageType": "rpm"}
      """
    Then the response status is 200
    When I GET "/artifactory/api/repositories?packageType=generic" as admin
    Then the response status is 200
    And the JSON field "0.key" equals "generic-local"
    And the JSON field "0.packageType" equals "Generic"
    When I GET "/artifactory/api/repositories?packageType=yum" as admin
    Then the JSON field "0.key" equals "rpm-local"
    And the JSON field "0.packageType" equals "YUM"
    When I GET "/artifactory/api/v2/repositories/generic-local" as admin
    Then the response status is 200
    And the JSON field "description" equals ""
    And the JSON field "notes" equals ""
    And the JSON field "propertySets" has 0 entries
    And the response body does not contain "checksumPolicyType"
    And the response body does not contain "forceMetadataNameVersion"
    When I GET "/artifactory/api/repositories/configurations?packageType=generic" as admin
    Then the response status is 200
    And the JSON field "LOCAL.0.key" equals "generic-local"
    And the response body does not contain "checksumPolicyType"
    And the response body does not contain "handleReleases"

  Scenario: Package types, provider fields, defaults and minimums follow Artifactory 7.x
    When I PUT "/artifactory/api/repositories/hex-local" as admin with body:
      """
      {"rclass": "local", "packageType": "hex"}
      """
    Then the response status is 200
    When I PUT "/artifactory/api/repositories/bazel-remote" as admin with body:
      """
      {"rclass": "remote", "packageType": "bazelmodules", "url": "https://bcr.bazel.build"}
      """
    Then the response status is 200
    When I PUT "/artifactory/api/repositories/tf-federated" as admin with body:
      """
      {"rclass": "federated", "packageType": "terraform", "terraformType": "module"}
      """
    Then the response status is 200
    When I PUT "/artifactory/api/repositories/ml-remote" as admin with body:
      """
      {"rclass": "remote", "packageType": "machinelearning", "url": "https://example.com"}
      """
    Then the response status is 400
    When I PUT "/artifactory/api/repositories/generic-remote" as admin with body:
      """
      {"rclass": "remote", "packageType": "generic", "url": "https://example.com",
       "listRemoteFolderItems": "false", "propagateQueryParams": true,
       "retrieveSha256FromServer": true, "curated": false, "passThrough": false}
      """
    Then the response status is 200
    When I GET "/artifactory/api/repositories/generic-remote" as admin
    Then the JSON field "listRemoteFolderItems" equals "false"
    And the JSON field "propagateQueryParams" equals "true"
    And the JSON field "retrieveSha256FromServer" equals "true"
    And the JSON field "curated" equals "false"
    When I PUT "/artifactory/api/repositories/composer-remote" as admin with body:
      """
      {"rclass": "remote", "packageType": "composer", "url": "https://example.com"}
      """
    Then the response status is 200
    When I GET "/artifactory/api/repositories/composer-remote" as admin
    Then the JSON field "composerRegistryUrl" equals "https://packagist.org"
    When I PUT "/artifactory/api/repositories/sbt-local" as admin with body:
      """
      {"rclass": "local", "packageType": "sbt"}
      """
    Then the response status is 200
    When I GET "/artifactory/api/repositories/sbt-local" as admin
    Then the JSON field "repoLayoutRef" equals "sbt-default"
    When I POST "/artifactory/api/repositories/generic-remote" as admin with body:
      """
      {"retrievalCachePeriodSecs": 10}
      """
    Then the response status is 400
    And the response body contains "at least 30 seconds"

  Scenario: Repository keys follow the naming rules on every write path
    When I PUT "/artifactory/api/repositories/release-bundles" as admin with body:
      """
      {"rclass": "local", "packageType": "generic"}
      """
    Then the response status is 400
    And the response body contains "is a reserved repository key"
    When I PUT "/artifactory/api/repositories/a:b" as admin with body:
      """
      {"rclass": "local", "packageType": "generic"}
      """
    Then the response status is 400
    When I PUT "/artifactory/api/repositories/remote-key-of-fifty-nine-characters-xxxxxxxxxxxxxxxxxxxxxxx" as admin with body:
      """
      {"rclass": "remote", "packageType": "generic", "url": "https://example.com"}
      """
    Then the response status is 400
    And the response body contains "at most 58 characters"
    When I PUT "/artifactory/api/repositories/1st-generic" as admin with body:
      """
      {"rclass": "local", "packageType": "generic"}
      """
    Then the response status is 200
    When I PUT "/artifactory/api/v2/repositories/batch" as admin with body:
      """
      [{"key": "batch-ok", "rclass": "local"}, {"key": "Jfrog-system-reserved-x", "rclass": "local"}]
      """
    Then the response status is 400
    When I GET "/artifactory/api/repositories/batch-ok" as admin
    Then the response status is 404
    When I PATCH "/artifactory/api/system/configuration" as admin with YAML:
      """
      localRepositories:
        oci_local:
          type: oci
      """
    Then the response status is 400
    When I PUT "/artifactory/api/repositories/oci-local" as admin with body:
      """
      {"rclass": "local", "packageType": "oci"}
      """
    Then the response status is 200
    When I POST "/artifactory/api/repositories/oci-local" as admin with body:
      """
      {"key": "OCI-Local", "description": "respelled"}
      """
    Then the response status is 400
    And the response body contains "The repository key cannot be changed"
    When I POST "/artifactory/api/repositories/1st-generic" as admin with body:
      """
      {"key": "1ST-GENERIC", "description": "respelled"}
      """
    Then the response status is 400
    And the response body contains "The repository key cannot be changed"
    When I POST "/artifactory/api/repositories/oci-local" as admin with body:
      """
      {"key": "oci-local", "description": "kept"}
      """
    Then the response status is 200
    When I POST "/artifactory/api/repositories/artifactory-build-info" as admin with body:
      """
      {"description": "builds"}
      """
    Then the response status is 200
    When I GET "/artifactory/api/repositories/artifactory-build-info" as admin
    Then the JSON field "packageType" equals "buildinfo"
    And the JSON field "description" equals "builds"

  @jf
  Scenario: jf rt repo-create, repo-update and repo-delete from templates
    Given the JFrog CLI is available
    And a file "create.json" with content:
      """
      {"key": "jf-generic", "rclass": "local", "packageType": "generic"}
      """
    And a file "update.json" with content:
      """
      {"key": "jf-generic", "rclass": "local", "packageType": "generic", "description": "updated by jf"}
      """
    When I run jf "rt repo-create {dir}/create.json --url {url} --user admin --password {password}"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    When I run jf "rt repo-update {dir}/update.json --url {url} --user admin --password {password}"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    When I GET "/artifactory/api/repositories/jf-generic" as admin
    Then the JSON field "description" equals "updated by jf"
    When I run jf "rt repo-delete jf-generic --quiet --url {url} --user admin --password {password}"
    Then the command succeeds
    And the server answered no request with 500 since the last command

  @jf
  Scenario: jf rt repo-create and repo-update with a federated template list the instance as a member
    Given the JFrog CLI is available
    And a file "federated.json" with content:
      """
      {"key": "jf-federated", "rclass": "federated", "packageType": "generic"}
      """
    And a file "federated-update.json" with content:
      """
      {"key": "jf-federated", "rclass": "federated", "packageType": "generic", "description": "federated by jf"}
      """
    When I run jf "rt repo-create {dir}/federated.json --url {url} --user admin --password {password}"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    When I run jf "rt repo-update {dir}/federated-update.json --url {url} --user admin --password {password}"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    When I GET "/artifactory/api/repositories/jf-federated" as admin
    Then the JSON field "description" equals "federated by jf"
    And the JSON field "rclass" equals "federated"
    When I run jf "rt repo-delete jf-federated --quiet --url {url} --user admin --password {password}"
    Then the command succeeds

  Scenario: A virtual repository may have no members, and each member has its package type
    When I PUT "/artifactory/api/repositories/npm-local" as admin with body:
      """
      {"rclass": "local", "packageType": "npm"}
      """
    Then the response status is 200
    When I PUT "/artifactory/api/repositories/maven-local" as admin with body:
      """
      {"rclass": "local", "packageType": "maven"}
      """
    Then the response status is 200
    When I PUT "/artifactory/api/repositories/npm-virtual" as admin with body:
      """
      {"rclass": "virtual", "packageType": "npm"}
      """
    Then the response status is 200
    When I GET "/artifactory/api/repositories/npm-virtual" as admin
    Then the response status is 200
    And the JSON field "repositories" has 0 entries
    When I POST "/artifactory/api/repositories/npm-virtual" as admin with body:
      """
      {"repositories": ["maven-local"]}
      """
    Then the response status is 400
    And the response body contains "Virtual repository 'npm-virtual' has package type 'Npm' but includes non-matching repository 'maven-local' with package type 'Maven'"
    When I POST "/artifactory/api/repositories/npm-virtual" as admin with body:
      """
      {"repositories": ["npm-local"], "defaultDeploymentRepo": "npm-local"}
      """
    Then the response status is 200
    When I DELETE "/artifactory/api/repositories/npm-local" as admin
    Then the response status is 200
    When I POST "/artifactory/api/repositories/npm-virtual" as admin with body:
      """
      {"description": "its last member is gone"}
      """
    Then the response status is 200
    When I GET "/artifactory/api/repositories/npm-virtual" as admin
    Then the JSON field "repositories" has 0 entries
    And the JSON field "description" equals "its last member is gone"
    When I GET "/artifactory/npm-virtual/any/file.txt" as admin
    Then the response status is 404

  @jf
  Scenario: jf rt repo-create saves a virtual repository that lists itself, and an OCI virtual over Helm OCI
    Given the JFrog CLI is available
    And a file "self.json" with content:
      """
      {"key": "jf-self", "rclass": "virtual", "packageType": "generic", "repositories": "jf-self"}
      """
    And a file "oci.json" with content:
      """
      [{"key": "jf-helmoci", "rclass": "local", "packageType": "helmoci"},
       {"key": "jf-oci", "rclass": "virtual", "packageType": "oci", "repositories": ["jf-helmoci"]}]
      """
    When I run jf "rt repo-create {dir}/self.json --url {url} --user admin --password {password}"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    When I GET "/artifactory/api/repositories/jf-self" as admin
    Then the JSON field "repositories.0" equals "jf-self"
    When I GET "/artifactory/jf-self/any/file.txt" as admin
    Then the response status is 404
    When I run jf "rt repo-create {dir}/oci.json --url {url} --user admin --password {password}"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    When I GET "/artifactory/api/repositories/jf-oci" as admin
    Then the JSON field "repositories.0" equals "jf-helmoci"

  # Repository workers (#2261): a BEFORE_REPO_CREATE worker refuses what jf
  # rt repo-create asks for unless its key starts with team-, and a
  # BEFORE_REPO_DELETE worker keeps a repository jf rt repo-delete asks to
  # remove; each refusal is 403 and nothing changes.
  @jf @workers @storage
  Scenario Outline: jf rt repo-create and repo-delete refused by repository workers on <backend>
    Given the JFrog CLI is available
    And the registry is running on "<backend>"
    When I POST "/worker/api/v1/workers" as admin with body:
      """
      {"key":"reponames","action":"BEFORE_REPO_CREATE","enabled":true,"debug":false,
       "filterCriteria":{"artifactFilterCriteria":{"anyLocal":true}},
       "sourceCode":"export default async (context, data) => data.metadata.repositoryKey.startsWith('team-') ? { status: 'BEFORE_REPO_CREATE_PROCEED', message: '' } : { status: 'BEFORE_REPO_CREATE_STOP', message: 'keys start with team-' };"}
      """
    Then the response status is 201
    When I POST "/worker/api/v1/workers" as admin with body:
      """
      {"key":"repokeep","action":"BEFORE_REPO_DELETE","enabled":true,"debug":false,
       "filterCriteria":{"artifactFilterCriteria":{"repoKeys":["team-jf-kept"]}},
       "sourceCode":"export default async () => ({ status: 'BEFORE_REPO_DELETE_STOP', message: 'team-jf-kept is kept' });"}
      """
    Then the response status is 201
    Given a file "plain.json" with content:
      """
      {"key": "jf-plain", "rclass": "local", "packageType": "generic"}
      """
    And a file "team.json" with content:
      """
      {"key": "team-jf-kept", "rclass": "local", "packageType": "generic"}
      """
    When I run jf "rt repo-create {dir}/plain.json --url {url} --user admin --password {password}"
    Then the command fails
    And the server answered 403 to PUT "/artifactory/api/repositories/jf-plain" since the last command
    And the output contains "keys start with team-"
    When I GET "/artifactory/api/repositories/jf-plain" as admin
    Then the response status is 404
    When I run jf "rt repo-create {dir}/team.json --url {url} --user admin --password {password}"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    When I run jf "rt repo-delete team-jf-kept --quiet --url {url} --user admin --password {password}"
    Then the command fails
    And the server answered 403 to DELETE "/artifactory/api/repositories/team-jf-kept" since the last command
    When I GET "/artifactory/api/repositories/team-jf-kept" as admin
    Then the response status is 200

    Examples:
      | backend  |
      | sqlite   |
      | postgres |
