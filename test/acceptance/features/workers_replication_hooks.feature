@jf @workers @replication
Feature: Workers before push replication items
  A BEFORE_FILE_REPLICATION worker decides whether push replication sends
  a file to its target (#2267). jf worker deploy saves it on the source
  instance with the manifest's filterCriteria; the push asks it once it has
  found the target lacks the file, outside every metadata transaction.
  STOP skips that file, recorded as worker_refused, and the run goes on: the
  other file lands on the separate target instance, and the run settles
  with the warn status a skipped item gives.

  Scenario Outline: a BEFORE_FILE_REPLICATION worker keeps a file off the target on <backend>
    Given the JFrog CLI is available
    And two fixture-owned replication instances are running on "<backend>"
    And ordinary push replication to the replication peer is configured
    When I POST "/access/api/v1/tokens" as admin with body:
      """
      {"expires_in":3600}
      """
    Then the response status is 200
    And I keep the JSON field "access_token" of the response as "admin-token"
    When I run jf "c add workers --url {platform}/ --access-token {admin-token} --interactive=false"
    Then the command succeeds
    Given an empty directory "guard"
    When I run jf "worker init BEFORE_FILE_REPLICATION guard --server-id workers" in "guard"
    Then the command succeeds
    Given a file "guard/worker.ts" with content:
      """
      export default async (context: PlatformContext, data: BeforeFileReplicationRequest) => {
        if (data.metadata.repoPath.path.endsWith(".secret") && data.targetInfo.repoKey === "p11-generic-peer") {
          return { status: "STOP", message: "secrets stay here" };
        }
        return { status: "PROCEED", message: "" };
      };
      """
    And a file "guard/manifest.json" with content:
      """
      {"name": "guard", "description": "", "secrets": {}, "properties": {}, "sourceCodePath": "./worker.ts",
       "action": "BEFORE_FILE_REPLICATION", "enabled": true, "debug": false, "projectKey": "", "application": "artifactory",
       "filterCriteria": {"artifactFilterCriteria": {"repoKeys": ["p11-generic-owner"]}}}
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
    When I run jf "rt u {dir}/a.secret p11-generic-owner/selected/ --flat --server-id workers"
    Then the command succeeds
    When I run jf "rt u {dir}/b.txt p11-generic-owner/selected/ --flat --server-id workers"
    Then the command succeeds
    Then push replication of "p11-generic-owner" settles with status "warn"
    And the replication peer's "p11-generic-peer" holds "selected/b.txt" but not "selected/a.secret"

    Examples:
      | backend  |
      | sqlite   |
      | postgres |
