@jf @workers
Feature: Workers action catalogue
  The JFrog CLI's jf worker commands read the Workers catalogue before they
  save a worker (decision 0026, #2247). jf worker list-event prints the
  action names from GET /worker/api/v1/actions, and jf worker init
  scaffolds a worker from GET /worker/api/v2/actions and
  GET /worker/api/v1/scaffold/tsconfig. The CLI sends the access token of
  the server it is configured with. init writes into the directory it runs
  in, and falls back to an embedded tsconfig.json targeting es2017 when the
  server's cannot be read, so the ES2022 target shows the server's was used.

  Background:
    Given the registry is running
    And the JFrog CLI is available
    When I POST "/access/api/v1/tokens" as admin with body:
      """
      {"expires_in":3600}
      """
    Then the response status is 200
    And I keep the JSON field "access_token" of the response as "admin-token"
    When I run jf "c add workers --url {platform}/ --access-token {admin-token} --interactive=false"
    Then the command succeeds

  Scenario: jf worker list-event lists the catalogue's actions
    When I run jf "worker list-event --server-id workers"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    And the output contains "BEFORE_DOWNLOAD"
    And the output contains "GENERIC_EVENT"
    And the output contains "SCHEDULED_EVENT"
    And the output contains "AFTER_WORKLOAD_STATE_CHANGE"
    And the output does not contain "AFTER_SAVE"

  Scenario: jf worker init scaffolds a GENERIC_EVENT worker
    Given an empty directory "my-worker"
    When I run jf "worker init GENERIC_EVENT my-worker --server-id workers" in "my-worker"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    And the file "my-worker/manifest.json" contains "GENERIC_EVENT"
    And the file "my-worker/tsconfig.json" contains "ES2022"
    And the file "my-worker/worker.ts" contains "GenericEventRequest"
    And the file "my-worker/types.ts" contains "export type GenericEventRequest"
