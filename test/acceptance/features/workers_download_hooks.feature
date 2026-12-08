@jf @workers @storage
Feature: Workers after downloads
  An AFTER_DOWNLOAD worker runs once a download has been initiated (#2264).
  A download commits nothing, so no event carries it: the download route
  hands the outcome to the workers module, which queues one durable
  workers.run-after item per matching worker after the response has gone
  out. The worker's platformHttp call, made as its creator, sets a property
  on the downloaded file, and jf rt s --props finds it once set. A download
  from a repository the filter does not name runs nothing.

  Background:
    Given the JFrog CLI is available

  Scenario Outline: an AFTER_DOWNLOAD worker tags a downloaded file on <backend>
    Given the registry is running on "<backend>"
    When I PUT "/artifactory/api/repositories/libs-local" as admin with body:
      """
      {"rclass": "local", "packageType": "generic"}
      """
    Then the response status is 200
    When I PUT "/artifactory/api/repositories/libs-other" as admin with body:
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
    Given an empty directory "downloaded"
    When I run jf "worker init AFTER_DOWNLOAD downloaded --server-id workers" in "downloaded"
    Then the command succeeds
    Given a file "downloaded/worker.ts" with content:
      """
      export default async (context: PlatformContext, data: AfterDownloadRequest) => {
        const p = data.metadata.repoPath;
        await context.clients.platformHttp.put(
          '/artifactory/api/storage/' + p.key + '/' + p.path + '?properties=worker.downloaded=true');
        return { message: 'tagged ' + p.id };
      };
      """
    And a file "downloaded/manifest.json" with content:
      """
      {"name": "downloaded", "description": "", "secrets": {}, "properties": {}, "sourceCodePath": "./worker.ts",
       "action": "AFTER_DOWNLOAD", "enabled": true, "debug": false, "projectKey": "", "application": "artifactory",
       "filterCriteria": {"artifactFilterCriteria": {"repoKeys": ["libs-local"]}}}
      """
    When I run jf "worker deploy --server-id workers" in "downloaded"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    Given a file "a.jar" with content:
      """
      jar
      """
    When I run jf "rt u {dir}/a.jar libs-local/ --flat --server-id workers"
    Then the command succeeds
    When I run jf "rt u {dir}/a.jar libs-other/ --flat --server-id workers"
    Then the command succeeds
    When I run jf "rt dl libs-other/a.jar {dir}/other/ --flat --fail-no-op --server-id workers"
    Then the command succeeds
    When I run jf "rt dl libs-local/a.jar {dir}/out/ --flat --fail-no-op --server-id workers"
    Then the command succeeds
    And the server answered 200 to GET "/artifactory/libs-local/a.jar" since the last command
    And within 30 seconds jf "rt s libs-local/ --props worker.downloaded=true --server-id workers" succeeds with output containing "libs-local/a.jar"
    # The filter does not name the other repository: its download queued nothing.
    When I run jf "rt s libs-other/ --props worker.downloaded=true --server-id workers"
    Then the command succeeds
    And the output does not contain "libs-other/a.jar"

    Examples:
      | backend  |
      | sqlite   |
      | postgres |
