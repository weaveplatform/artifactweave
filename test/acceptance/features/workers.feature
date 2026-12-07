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
