@jf @workers @storage
Feature: Workers hooks on downloads and creates
  A BEFORE_DOWNLOAD worker decides whether a download goes ahead (#2256),
  the first P17 exit criterion. jf worker deploy saves it with the
  manifest's filterCriteria; a download of a file its filter selects runs
  it before any content is opened, redirected or counted. DOWNLOAD_STOP
  refuses the download with 403 and the worker's message, which jf rt dl
  reports as a failed download; the same file in a repository the filter
  does not name downloads.

  An AFTER_CREATE worker runs after a file is created, once the creating
  transaction has committed (#2257), the second P17 exit criterion. The
  workers module's durable event consumer queues one run for the matching
  worker, and the worker's platformHttp call, made as its creator, sets a
  property on the file. Setting a property emits property.added, not
  artifact.deployed, so the worker does not trigger itself. jf rt s
  --props finds the file once the property is set.

  Background:
    Given the JFrog CLI is available

  Scenario Outline: a BEFORE_DOWNLOAD worker blocks a download on <backend>
    Given the registry is running on "<backend>" with the workers history
    When I PUT "/artifactory/api/repositories/hooked-local" as admin with body:
      """
      {"rclass":"local","packageType":"generic"}
      """
    Then the response status is 200
    When I PUT "/artifactory/api/repositories/open-local" as admin with body:
      """
      {"rclass":"local","packageType":"generic"}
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
    Given an empty directory "guard"
    When I run jf "worker init BEFORE_DOWNLOAD guard --server-id workers" in "guard"
    Then the command succeeds
    Given a file "guard/worker.ts" with content:
      """
      export default async (context: PlatformContext, data: BeforeDownloadRequest) => {
        if (data.metadata.repoPath.path.endsWith(".secret")) {
          return { status: "DOWNLOAD_STOP", message: "secrets never leave" };
        }
        return { status: "DOWNLOAD_PROCEED", message: "" };
      };
      """
    And a file "guard/manifest.json" with content:
      """
      {"name": "guard", "description": "", "secrets": {}, "properties": {}, "sourceCodePath": "./worker.ts",
       "action": "BEFORE_DOWNLOAD", "enabled": true, "debug": false, "projectKey": "", "application": "artifactory",
       "filterCriteria": {"artifactFilterCriteria": {"repoKeys": ["hooked-local"]}}}
      """
    When I run jf "worker deploy --server-id workers" in "guard"
    Then the command succeeds
    And the server answered 201 to POST "/worker/api/v2/workers" since the last command
    Given a file "a.secret" with content:
      """
      classified
      """
    And a file "b.txt" with content:
      """
      public
      """
    When I run jf "rt u {dir}/a.secret hooked-local/ --flat --server-id workers"
    Then the command succeeds
    When I run jf "rt u {dir}/b.txt hooked-local/ --flat --server-id workers"
    Then the command succeeds
    When I run jf "rt u {dir}/a.secret open-local/ --flat --server-id workers"
    Then the command succeeds
    When I run jf "rt dl hooked-local/a.secret {dir}/out/ --flat --server-id workers"
    Then the command fails
    And the server answered 403 to GET "/artifactory/hooked-local/a.secret" since the last command
    When I run jf "rt dl hooked-local/b.txt {dir}/out/ --flat --fail-no-op --server-id workers"
    Then the command succeeds
    And the server answered 200 to GET "/artifactory/hooked-local/b.txt" since the last command
    When I run jf "rt dl open-local/a.secret {dir}/open/ --flat --fail-no-op --server-id workers"
    Then the command succeeds
    And the server answered 200 to GET "/artifactory/open-local/a.secret" since the last command
    When I GET "/artifactory/hooked-local/a.secret" as admin
    Then the response status is 403
    And the response body contains "secrets never leave"

    Examples:
      | backend  |
      | sqlite   |
      | postgres |

  Scenario Outline: an AFTER_CREATE worker sets a property on <backend>
    Given the registry is running on "<backend>"
    When I PUT "/artifactory/api/repositories/generic-local" as admin with body:
      """
      {"rclass": "local", "packageType": "generic"}
      """
    Then the response status is 200
    When I PUT "/artifactory/api/repositories/generic-other" as admin with body:
      """
      {"rclass": "local", "packageType": "generic"}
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
    Given an empty directory "tagger"
    When I run jf "worker init AFTER_CREATE tagger --server-id workers" in "tagger"
    Then the command succeeds
    Given a file "tagger/worker.ts" with content:
      """
      export default async (context: PlatformContext, data: any) => {
        const p = data.metadata.repoPath;
        await context.clients.platformHttp.put(
          '/artifactory/api/storage/' + p.key + '/' + p.path + '?properties=worker.seen=true');
        return { message: 'tagged ' + p.id };
      };
      """
    And a file "tagger/manifest.json" with content:
      """
      {"name": "tagger", "description": "", "secrets": {}, "properties": {}, "sourceCodePath": "./worker.ts",
       "action": "AFTER_CREATE", "enabled": true, "debug": false, "projectKey": "", "application": "artifactory",
       "filterCriteria": {"artifactFilterCriteria": {"repoKeys": ["generic-local"]}}}
      """
    When I run jf "worker deploy --server-id workers" in "tagger"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    Given a file "file.txt" with content:
      """
      created
      """
    When I run jf "rt u file.txt generic-other/a/ --server-id workers"
    Then the command succeeds
    When I run jf "rt u file.txt generic-local/a/ --server-id workers"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    And within 30 seconds jf "rt s generic-local/a/ --props worker.seen=true --server-id workers" succeeds with output containing "generic-local/a/file.txt"
    # The repository outside the filter got no property: its upload was
    # committed before generic-local's, and the consumer reads in order.
    When I run jf "rt s generic-other/a/ --props worker.seen=true --server-id workers"
    Then the command succeeds
    And the output does not contain "generic-other/a/file.txt"
    When I GET "/artifactory/api/storage/generic-local/a/file.txt?properties" as admin
    Then the response status is 200
    And the response body contains "worker.seen"

    Examples:
      | backend  |
      | sqlite   |
      | postgres |
