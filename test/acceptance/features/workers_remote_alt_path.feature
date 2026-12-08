@jf @workers @generic_remote
Feature: Workers alternative remote paths
  An ALT_REMOTE_PATH worker runs before a remote repository's first upstream
  request and may send it to another path of the same repository (#2266).
  jf worker deploy saves it with the manifest's filterCriteria; a cache miss
  the filter selects asks the upstream for the worker's modifiedRepoPath,
  and the copy is cached and served under the path the client asked for. A
  read the cache answers runs no worker and asks the upstream nothing.

  Background:
    Given the JFrog CLI is available

  Scenario Outline: an ALT_REMOTE_PATH worker fetches another path on <backend>
    Given the registry is running on "<backend>"
    And a generic upstream serves "/old/a.jar" with content "old bytes"
    And a generic upstream serves "/new/a.jar" with content "new bytes"
    When I PUT "/artifactory/api/repositories/moved-remote" as admin with body:
      """
      {"rclass":"remote","packageType":"generic","url":"{upstream}"}
      """
    Then the response status is 200
    When I POST "/access/api/v1/tokens" as admin with body:
      """
      {"expires_in":3600}
      """
    Then the response status is 200
    And I keep the JSON field "access_token" of the response as "admin-token"
    When I run jf "c add workers --url {platform}/ --access-token {admin-token} --interactive=false"
    Then the command succeeds
    Given an empty directory "mover"
    When I run jf "worker init ALT_REMOTE_PATH mover --server-id workers" in "mover"
    Then the command succeeds
    Given a file "mover/worker.ts" with content:
      """
      export default async (context: PlatformContext, data: any) => {
        if (data.repoPath.path === "old/a.jar") {
          return { status: "PROCEED", message: "", modifiedRepoPath: { key: data.repoPath.key, path: "new/a.jar" } };
        }
        return { status: "PROCEED", message: "", modifiedRepoPath: data.repoPath };
      };
      """
    And a file "mover/manifest.json" with content:
      """
      {"name": "mover", "description": "", "secrets": {}, "properties": {}, "sourceCodePath": "./worker.ts",
       "action": "ALT_REMOTE_PATH", "enabled": true, "debug": false, "projectKey": "", "application": "artifactory",
       "filterCriteria": {"artifactFilterCriteria": {"repoKeys": ["moved-remote"]}}}
      """
    When I run jf "worker deploy --server-id workers" in "mover"
    Then the command succeeds
    And the server answered 201 to POST "/worker/api/v2/workers" since the last command
    When I run jf "rt direct-download moved-remote/old/a.jar out/ --flat --fail-no-op --server-id workers"
    Then the command succeeds
    And the server answered 200 to GET "/artifactory/moved-remote/old/a.jar" since the last command
    And the file "out/a.jar" contains "new bytes"
    And the generic upstream received 1 GET requests for "/new/a.jar"
    And the generic upstream received 0 GET requests for "/old/a.jar"
    When I GET "/artifactory/moved-remote/old/a.jar" as admin
    Then the response status is 200
    And the response body is "new bytes"
    And the generic upstream received 1 GET requests for "/new/a.jar"

    Examples:
      | backend  |
      | sqlite   |
      | postgres |

  Scenario Outline: an ALT_REMOTE_CONTENT worker refuses fetched content on <backend>
    Given the registry is running on "<backend>"
    And a generic upstream serves "/blocked.tgz" with content "blocked bytes"
    When I PUT "/artifactory/api/repositories/content-remote" as admin with body:
      """
      {"rclass":"remote","packageType":"generic","url":"{upstream}"}
      """
    Then the response status is 200
    When I POST "/access/api/v1/tokens" as admin with body:
      """
      {"expires_in":3600}
      """
    Then the response status is 200
    And I keep the JSON field "access_token" of the response as "admin-token"
    When I run jf "c add workers --url {platform}/ --access-token {admin-token} --interactive=false"
    Then the command succeeds
    Given an empty directory "content"
    When I run jf "worker init ALT_REMOTE_CONTENT content --server-id workers" in "content"
    Then the command succeeds
    Given a file "content/worker.ts" with content:
      """
      export default async (context: PlatformContext, data: any) => {
        if (data.repoPath.path === "blocked.tgz") {
          return { status: "STOP", message: "content refused" };
        }
        return { status: "PROCEED", message: "" };
      };
      """
    And a file "content/manifest.json" with content:
      """
      {"name": "content", "description": "", "secrets": {}, "properties": {}, "sourceCodePath": "./worker.ts",
       "action": "ALT_REMOTE_CONTENT", "enabled": true, "debug": false, "projectKey": "", "application": "artifactory",
       "filterCriteria": {"artifactFilterCriteria": {"repoKeys": ["content-remote"]}}}
      """
    When I run jf "worker deploy --server-id workers" in "content"
    Then the command succeeds
    When I GET "/artifactory/content-remote/blocked.tgz" as admin
    Then the response status is 403
    And the response body contains "content refused"
    And the generic upstream received 1 GET requests for "/blocked.tgz"
    # Nothing was cached: the next read asks the upstream again.
    When I GET "/artifactory/content-remote/blocked.tgz" as admin
    Then the response status is 403
    And the generic upstream received 2 GET requests for "/blocked.tgz"

    Examples:
      | backend  |
      | sqlite   |
      | postgres |
