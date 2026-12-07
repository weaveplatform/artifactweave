@jf @workers @storage
Feature: Workers execution, tests, reruns and history
  jf worker test-run, execute and execution-history run a GENERIC_EVENT
  worker against artifactweave (#2254). test-run reads the worker by key
  first and accepts a 404, so it tests the code before the first deploy;
  it sends ?debug= from the manifest, and a saved worker's test sent with
  debug=true is recorded as a test run, which execution-history lists only
  with --with-test-runs. execute posts the payload to
  /worker/api/v1/execute/{key} and prints {data, executionStatus}. Any
  signed-in user may execute a shared worker; another worker answers them
  403. jf has no rerun command, so the rerun goes over HTTP with the
  traceId the history lists. The history is recorded only while
  workers.history_enabled is on, which is off by default.

  Background:
    Given the JFrog CLI is available

  Scenario Outline: jf worker test-runs, deploys, executes and lists a worker's runs on <backend>
    Given the registry is running on "<backend>" with the workers history
    When I POST "/access/api/v1/tokens" as admin with body:
      """
      {"expires_in":3600}
      """
    Then the response status is 200
    And I keep the JSON field "access_token" of the response as "admin-token"
    When I run jf "c add workers --url {platform}/ --access-token {admin-token} --interactive=false"
    Then the command succeeds
    Given an empty directory "my-hook"
    When I run jf "worker init GENERIC_EVENT my-hook --server-id workers" in "my-hook"
    Then the command succeeds
    Given a file "my-hook/worker.ts" with content:
      """
      export default async (context: PlatformContext, data: any) => {
        console.log("ran with " + data.a);
        return { greeting: "hello-from-worker", echo: data.a };
      };
      """
    And a file "my-hook/manifest.json" with content:
      """
      {"name": "my-hook", "description": "", "secrets": {}, "properties": {}, "sourceCodePath": "./worker.ts",
       "action": "GENERIC_EVENT", "enabled": true, "debug": false, "projectKey": "", "application": "worker"}
      """
    And a file "my-hook/payload.json" with content:
      """
      {"a": 1}
      """
    # Before the first deploy: the read answers 404 and the test runs as
    # unsaved code.
    When I run jf "worker test-run @payload.json --server-id workers" in "my-hook"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    And the server answered 404 to GET "/worker/api/v1/workers/my-hook" since the last command
    And the server answered 200 to POST "/worker/api/v1/test/my-hook" since the last command
    And the output contains "genericEvent"
    And the output contains "hello-from-worker"
    When I run jf "worker deploy --server-id workers" in "my-hook"
    Then the command succeeds
    When I run jf "worker execute my-hook @payload.json --server-id workers" in "my-hook"
    Then the command succeeds
    And the server answered 200 to POST "/worker/api/v1/execute/my-hook" since the last command
    And the output contains "hello-from-worker"
    And the output contains "STATUS_SUCCESS"
    # A debug worker: its test run is recorded, and so is its execution.
    Given a file "my-hook/manifest.json" with content:
      """
      {"name": "my-hook", "description": "", "secrets": {}, "properties": {}, "sourceCodePath": "./worker.ts",
       "action": "GENERIC_EVENT", "enabled": true, "debug": true, "projectKey": "", "application": "worker"}
      """
    When I run jf "worker deploy --server-id workers" in "my-hook"
    Then the command succeeds
    When I run jf "worker test-run @payload.json --server-id workers" in "my-hook"
    Then the command succeeds
    And the output contains "ran with 1"
    When I run jf "worker execute my-hook @payload.json --server-id workers" in "my-hook"
    Then the command succeeds
    # The table's Test Run column follows Triggered By.
    When I run jf "worker execution-history my-hook --with-test-runs --format table --server-id workers" in "my-hook"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    And the output contains "my-hook,GENERIC_EVENT,,STATUS_SUCCESS"
    And the output contains ",true,"
    And the output contains ",false,"
    When I run jf "worker execution-history my-hook --format table --server-id workers" in "my-hook"
    Then the command succeeds
    And the output contains ",false,"
    And the output does not contain ",true,"
    # The rerun replays the recorded execution's payload by its traceId.
    When I GET "/worker/api/v1/execution_history?workerKey=my-hook" as admin
    Then the response status is 200
    And the JSON field "0.executionStatus" equals "STATUS_SUCCESS"
    And I keep the JSON field "traceId" of the response as "trace"
    When I POST "/worker/api/v1/rerun/my-hook" as admin with body:
      """
      {"historyEntryId": "{trace}"}
      """
    Then the response status is 200
    And the JSON field "data.echo" equals "1"
    And the JSON field "executionStatus" equals "STATUS_SUCCESS"
    When I POST "/worker/api/v1/rerun/my-hook" as admin with body:
      """
      {"historyEntryId": "no-such-trace"}
      """
    Then the response status is 404

    Examples:
      | backend  |
      | sqlite   |
      | postgres |

  Scenario: a signed-in user executes a shared worker and is refused another
    Given the registry is running on "sqlite" with the workers history
    When I PUT "/artifactory/api/security/users/runner" as admin with body:
      """
      {"name": "runner", "email": "runner@example.com", "password": "Runner-pass1"}
      """
    Then the response status is 201
    When I POST "/worker/api/v1/workers" as admin with body:
      """
      {"key": "open-hook", "action": "GENERIC_EVENT", "enabled": true, "shared": true,
       "sourceCode": "export default async (context, data) => ({ shared: data.n });"}
      """
    Then the response status is 201
    When I POST "/worker/api/v1/workers" as admin with body:
      """
      {"key": "closed-hook", "action": "GENERIC_EVENT", "enabled": true,
       "sourceCode": "export default async (context, data) => ({ shared: false });"}
      """
    Then the response status is 201
    When I POST "/worker/api/v1/execute/open-hook" as "runner" with password "Runner-pass1" with body:
      """
      {"n": 7}
      """
    Then the response status is 200
    And the JSON field "data.shared" equals "7"
    When I POST "/worker/api/v1/execute/closed-hook" as "runner" with password "Runner-pass1" with body:
      """
      {"n": 7}
      """
    Then the response status is 403
    When I POST "/worker/api/v1/execute/no-such-hook" as "runner" with password "Runner-pass1" with body:
      """
      {"n": 7}
      """
    Then the response status is 403
