@jf @workers
Feature: Workers catalogue and definitions
  The JFrog CLI's jf worker commands read the Workers catalogue before they
  save a worker (decision 0026, #2247). jf worker list-event prints the
  action names from GET /worker/api/v1/actions, and jf worker init
  scaffolds a worker from GET /worker/api/v2/actions and
  GET /worker/api/v1/scaffold/tsconfig. The CLI sends the access token of
  the server it is configured with. init writes into the directory it runs
  in, and falls back to an embedded tsconfig.json targeting es2017 when the
  server's cannot be read, so the ES2022 target shows the server's was used.

  jf worker deploy reads the worker by key, then creates it with a v2 POST
  when the read answers 404 and updates it with a v2 PUT otherwise; jf
  worker list reads GET /worker/api/v1/workers and jf worker undeploy sends
  DELETE /worker/api/v1/workers/{key} (#2249).

  Background:
    Given the JFrog CLI is available

  Scenario: jf worker list-event lists the catalogue's actions
    Given the registry is running
    When I POST "/access/api/v1/tokens" as admin with body:
      """
      {"expires_in":3600}
      """
    Then the response status is 200
    And I keep the JSON field "access_token" of the response as "admin-token"
    When I run jf "c add workers --url {platform}/ --access-token {admin-token} --interactive=false"
    Then the command succeeds
    When I run jf "worker list-event --server-id workers"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    And the output contains "BEFORE_DOWNLOAD"
    And the output contains "GENERIC_EVENT"
    And the output contains "SCHEDULED_EVENT"
    And the output contains "AFTER_WORKLOAD_STATE_CHANGE"
    And the output does not contain "AFTER_SAVE"

  Scenario: jf worker init scaffolds a GENERIC_EVENT worker
    Given the registry is running
    When I POST "/access/api/v1/tokens" as admin with body:
      """
      {"expires_in":3600}
      """
    Then the response status is 200
    And I keep the JSON field "access_token" of the response as "admin-token"
    When I run jf "c add workers --url {platform}/ --access-token {admin-token} --interactive=false"
    Then the command succeeds
    Given an empty directory "my-worker"
    When I run jf "worker init GENERIC_EVENT my-worker --server-id workers" in "my-worker"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    And the file "my-worker/manifest.json" contains "GENERIC_EVENT"
    And the file "my-worker/tsconfig.json" contains "ES2022"
    And the file "my-worker/worker.ts" contains "GenericEventRequest"
    And the file "my-worker/types.ts" contains "export type GenericEventRequest"

  @storage
  Scenario Outline: jf worker deploys, lists and undeploys a worker on <backend>
    Given the registry is running on "<backend>"
    When I POST "/access/api/v1/tokens" as admin with body:
      """
      {"expires_in":3600}
      """
    Then the response status is 200
    And I keep the JSON field "access_token" of the response as "admin-token"
    When I run jf "c add workers --url {platform}/ --access-token {admin-token} --interactive=false"
    Then the command succeeds
    Given an empty directory "my-worker"
    When I run jf "worker init GENERIC_EVENT my-worker --server-id workers" in "my-worker"
    Then the command succeeds
    When I run jf "worker deploy --server-id workers" in "my-worker"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    And the server answered 404 to GET "/worker/api/v1/workers/my-worker" since the last command
    And the server answered 201 to POST "/worker/api/v2/workers" since the last command
    Given a file "my-worker/worker.ts" with content:
      """
      export default async (context: PlatformContext, data: unknown) => {
        return { message: "deployed-again" };
      };
      """
    When I run jf "worker deploy --server-id workers" in "my-worker"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    And the server answered 204 to PUT "/worker/api/v2/workers" since the last command
    When I GET "/worker/api/v1/workers/my-worker" as admin
    Then the response status is 200
    And the response body contains "deployed-again"
    And the JSON field "action" equals "GENERIC_EVENT"
    When I run jf "worker list --server-id workers"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    And the output contains "my-worker,GENERIC_EVENT"
    When I run jf "worker undeploy --server-id workers" in "my-worker"
    Then the command succeeds
    And the server answered 204 to DELETE "/worker/api/v1/workers/my-worker" since the last command
    When I GET "/worker/api/v1/workers/my-worker" as admin
    Then the response status is 404

    Examples:
      | backend  |
      | sqlite   |
      | postgres |

  # The native workflow end to end (#2268): init reads the catalogue and the
  # server's tsconfig; deploy creates through v2 with the --changes-*
  # version, whose versionNumber the history reports as executedVersion (a
  # read returns no version [I]); three executions count state to 3; a test
  # run of code that would set it to 100, sent without debug, leaves no
  # history entry and no state; a failing run is recorded with its code and
  # saves no state; a rerun replays the first run's recorded payload by its
  # traceId; and undeploy deletes the worker.
  @storage
  Scenario Outline: jf worker counts state, tests, fails and reruns a worker on <backend>
    Given the registry is running on "<backend>" with the workers history
    When I POST "/access/api/v1/tokens" as admin with body:
      """
      {"expires_in":3600}
      """
    Then the response status is 200
    And I keep the JSON field "access_token" of the response as "admin-token"
    When I run jf "c add workers --url {platform}/ --access-token {admin-token} --interactive=false"
    Then the command succeeds
    Given an empty directory "gate"
    When I run jf "worker init BEFORE_DOWNLOAD gate --server-id workers" in "gate"
    Then the command succeeds
    And the server answered 200 to GET "/worker/api/v2/actions" since the last command
    And the server answered 200 to GET "/worker/api/v1/scaffold/tsconfig" since the last command
    And the file "gate/manifest.json" contains "BEFORE_DOWNLOAD"
    And the file "gate/worker.ts" contains "BeforeDownloadRequest"
    Given an empty directory "counter"
    When I run jf "worker init GENERIC_EVENT counter --server-id workers" in "counter"
    Then the command succeeds
    Given a file "counter/worker.ts" with content:
      """
      export default async (context: PlatformContext, data: any) => {
        if (data.fail) {
          throw new Error("asked to fail");
        }
        const count = Number(context.state.get("count") ?? 0) + 1;
        context.state.set("count", count);
        return { count, seen: data.seen };
      };
      """
    And a file "counter/manifest.json" with content:
      """
      {"name": "counter", "description": "", "secrets": {}, "properties": {}, "sourceCodePath": "./worker.ts",
       "action": "GENERIC_EVENT", "enabled": true, "debug": true, "projectKey": "", "application": "worker"}
      """
    And a file "counter/first.json" with content:
      """
      {"seen": "first"}
      """
    And a file "counter/later.json" with content:
      """
      {"seen": "later"}
      """
    And a file "counter/fail.json" with content:
      """
      {"fail": true}
      """
    When I run jf "worker deploy --changes-version 1.2.3 --changes-description first-cut --changes-commitsha abc1234 --server-id workers" in "counter"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    And the server answered 201 to POST "/worker/api/v2/workers" since the last command
    When I run jf "worker execute counter @first.json --server-id workers" in "counter"
    Then the command succeeds
    And the JSON field "data.count" equals "1"
    And the JSON field "executionStatus" equals "STATUS_SUCCESS"
    When I run jf "worker execute counter @later.json --server-id workers" in "counter"
    Then the command succeeds
    When I run jf "worker execute counter @later.json --server-id workers" in "counter"
    Then the command succeeds
    And the JSON field "data.count" equals "3"
    # A test run of other code, sent without debug: no record, no state.
    Given a file "counter/worker.ts" with content:
      """
      export default async (context: PlatformContext, data: any) => {
        context.state.set("count", 100);
        return { count: 100 };
      };
      """
    And a file "counter/manifest.json" with content:
      """
      {"name": "counter", "description": "", "secrets": {}, "properties": {}, "sourceCodePath": "./worker.ts",
       "action": "GENERIC_EVENT", "enabled": true, "debug": false, "projectKey": "", "application": "worker"}
      """
    When I run jf "worker test-run @later.json --server-id workers" in "counter"
    Then the command succeeds
    And the server answered 200 to POST "/worker/api/v1/test/counter" since the last command
    And the output contains "100"
    When I run jf "worker execute counter @fail.json --server-id workers" in "counter"
    Then the command fails
    And the server answered 400 to POST "/worker/api/v1/execute/counter" since the last command
    And the output contains "asked to fail"
    When I run jf "worker execute counter @later.json --server-id workers" in "counter"
    Then the command succeeds
    And the JSON field "data.count" equals "4"
    When I run jf "worker execution-history counter --server-id workers" in "counter"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    And the output contains "triggeredBy"
    And the output contains "traceId"
    And the output contains "WORKER_SCRIPT_ERROR"
    # Newest first: four successes and the failure, and no test run.
    When I GET "/worker/api/v1/execution_history?workerKey=counter&showTestRun=true" as admin
    Then the response status is 200
    And the response is a JSON array of 5 entries
    And the JSON field "0.executedVersion" equals "1.2.3"
    And the JSON field "0.triggeredBy" equals "admin"
    And the JSON field "1.errorCode" equals "WORKER_SCRIPT_ERROR"
    And I keep the JSON path "4.traceId" of the response as "first-run"
    When I POST "/worker/api/v1/rerun/counter" as admin with body:
      """
      {"historyEntryId": "{first-run}"}
      """
    Then the response status is 200
    And the JSON field "data.seen" equals "first"
    And the JSON field "data.count" equals "5"
    When I run jf "worker undeploy --server-id workers" in "counter"
    Then the command succeeds
    And the server answered 204 to DELETE "/worker/api/v1/workers/counter" since the last command
    When I GET "/worker/api/v1/workers/counter" as admin
    Then the response status is 404

    Examples:
      | backend  |
      | sqlite   |
      | postgres |

  # jf worker add-secret encrypts a value into manifest.json under a
  # password, and deploy sends it once; the server seals it, and its value
  # appears in no answer, no log and no history entry: a read lists only
  # the key, and console output that prints it is recorded as ***. The
  # client reads the password and the value from its own variables when
  # they are set, instead of prompting.
  @storage
  Scenario Outline: jf worker add-secret stores a secret that never comes back on <backend>
    Given the registry is running on "<backend>" with the workers history
    When I POST "/access/api/v1/tokens" as admin with body:
      """
      {"expires_in":3600}
      """
    Then the response status is 200
    And I keep the JSON field "access_token" of the response as "admin-token"
    When I run jf "c add workers --url {platform}/ --access-token {admin-token} --interactive=false"
    Then the command succeeds
    Given an empty directory "keeper"
    When I run jf "worker init GENERIC_EVENT keeper --server-id workers" in "keeper"
    Then the command succeeds
    Given a file "keeper/worker.ts" with content:
      """
      export default async (context: PlatformContext, data: any) => {
        const token = context.secrets.get("token");
        console.log("token is " + token);
        return { length: token.length };
      };
      """
    And a file "keeper/manifest.json" with content:
      """
      {"name": "keeper", "description": "", "secrets": {}, "properties": {}, "sourceCodePath": "./worker.ts",
       "action": "GENERIC_EVENT", "enabled": true, "debug": true, "projectKey": "", "application": "worker"}
      """
    And a file "keeper/payload.json" with content:
      """
      {}
      """
    And the JFrog CLI runs with "JFROG_WORKER_CLI_DEV_SECRETS_PASSWORD" set to "Manifest-pass-1"
    And the JFrog CLI runs with "JFROG_WORKER_CLI_DEV_ADD_SECRET_VALUE" set to "kept-out-of-sight-42"
    When I run jf "worker add-secret token" in "keeper"
    Then the command succeeds
    And the file "keeper/manifest.json" contains "token"
    When I run jf "worker deploy --server-id workers" in "keeper"
    Then the command succeeds
    And the server answered 201 to POST "/worker/api/v2/workers" since the last command
    When I run jf "worker test-run @payload.json --server-id workers" in "keeper"
    Then the command succeeds
    And the output contains "token is ***"
    And the output does not contain "kept-out-of-sight-42"
    When I run jf "worker execute keeper @payload.json --server-id workers" in "keeper"
    Then the command succeeds
    And the JSON field "data.length" equals "20"
    When I GET "/worker/api/v1/workers/keeper" as admin
    Then the response status is 200
    And the response body contains "token"
    And the response body does not contain "kept-out-of-sight-42"
    When I run jf "worker list --server-id workers"
    Then the command succeeds
    And the output contains "keeper,GENERIC_EVENT"
    And the output does not contain "kept-out-of-sight-42"
    When I run jf "worker execution-history keeper --with-test-runs --server-id workers" in "keeper"
    Then the command succeeds
    And the output does not contain "kept-out-of-sight-42"
    When I GET "/worker/api/v1/execution_history?workerKey=keeper&showTestRun=true" as admin
    Then the response status is 200
    And the response is a JSON array of 2 entries
    And the response body does not contain "kept-out-of-sight-42"
    And the server log does not contain "kept-out-of-sight-42"

    Examples:
      | backend  |
      | sqlite   |
      | postgres |

  # A SCHEDULED_EVENT worker whose cron jf worker edit-schedule writes into
  # manifest.json runs at the next minute, once, triggered by the scheduler
  # (#2255). The binary has no test clock, so the scenario waits for the
  # minute: at most 90 s, the bound the ticket states.
  @storage
  Scenario Outline: jf worker edit-schedule runs a worker at the next minute on <backend>
    Given the registry is running on "<backend>" with the workers history
    When I POST "/access/api/v1/tokens" as admin with body:
      """
      {"expires_in":3600}
      """
    Then the response status is 200
    And I keep the JSON field "access_token" of the response as "admin-token"
    When I run jf "c add workers --url {platform}/ --access-token {admin-token} --interactive=false"
    Then the command succeeds
    Given an empty directory "tick"
    When I run jf "worker init SCHEDULED_EVENT tick --server-id workers" in "tick"
    Then the command succeeds
    Given a file "tick/worker.ts" with content:
      """
      export default async (context: PlatformContext, data: any) => {
        return { message: "tick " + data.triggerID };
      };
      """
    And a file "tick/manifest.json" with content:
      """
      {"name": "tick", "description": "", "secrets": {}, "properties": {}, "sourceCodePath": "./worker.ts",
       "action": "SCHEDULED_EVENT", "enabled": true, "debug": true, "projectKey": "", "application": "worker"}
      """
    When I run jf "worker edit-schedule --cron *{sp}*{sp}*{sp}*{sp}* --timezone UTC" in "tick"
    Then the command succeeds
    And the file "tick/manifest.json" contains "* * * * *"
    When I run jf "worker deploy --server-id workers" in "tick"
    Then the command succeeds
    And the server answered 201 to POST "/worker/api/v2/workers" since the last command
    And within 90 seconds the body of GET "/worker/api/v1/execution_history?workerKey=tick" as admin contains "STATUS_SUCCESS"
    And the response is a JSON array of 1 entries
    And the JSON field "0.triggeredBy" equals "scheduler"
    And the JSON field "0.workerType" equals "SCHEDULED_EVENT"

    Examples:
      | backend  |
      | sqlite   |
      | postgres |
