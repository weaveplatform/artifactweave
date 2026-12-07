@jf @workers @storage
Feature: Workers run on repository events
  An AFTER_CREATE worker runs after a file is created, once the creating
  transaction has committed (#2257). jf worker deploy saves it with its
  repository filter; jf rt u deploys a file; the workers module's durable
  event consumer queues one run for the matching worker, and the worker's
  platformHttp call, made as its creator, sets a property on the file.
  Setting a property emits property.added, not artifact.deployed, so the
  worker does not trigger itself. jf rt s --props finds the file once the
  property is set.

  Background:
    Given the JFrog CLI is available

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
