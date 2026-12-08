@jf @workers @access
Feature: Workers hooks on access tokens
  A BEFORE_CREATE_TOKEN worker decides whether an access token is created
  (#2263). jf worker deploy saves it; jf access-token-create then posts to
  /access/api/v1/tokens, the worker runs before the token is signed or
  stored, and CREATE_TOKEN_STOP refuses with 403 and the worker's message,
  which jf reports as a failed command. A token the worker lets through is
  created as asked.

  Background:
    Given the JFrog CLI is available

  Scenario Outline: a BEFORE_CREATE_TOKEN worker refuses a token on <backend>
    Given the registry is running on "<backend>" with the workers history
    When I POST "/access/api/v1/tokens" as admin with body:
      """
      {"expires_in":3600}
      """
    Then the response status is 200
    And I keep the JSON field "access_token" of the response as "admin-token"
    When I run jf "c add workers --url {platform}/ --access-token {admin-token} --interactive=false"
    Then the command succeeds
    Given an empty directory "tokens"
    When I run jf "worker init BEFORE_CREATE_TOKEN tokens --server-id workers" in "tokens"
    Then the command succeeds
    Given a file "tokens/worker.ts" with content:
      """
      export default async (context: PlatformContext, data: any) => {
        if (data.tokenSpec.description === "forbidden") {
          return { status: "CREATE_TOKEN_STOP", message: "no tokens described as forbidden" };
        }
        return { status: "CREATE_TOKEN_PROCEED", message: "" };
      };
      """
    And a file "tokens/manifest.json" with content:
      """
      {"name": "tokens", "description": "", "secrets": {}, "properties": {}, "sourceCodePath": "./worker.ts",
       "action": "BEFORE_CREATE_TOKEN", "enabled": true, "debug": false, "projectKey": "", "application": "access"}
      """
    When I run jf "worker deploy --server-id workers" in "tokens"
    Then the command succeeds
    And the server answered 201 to POST "/worker/api/v2/workers" since the last command
    When I run jf "access-token-create --description forbidden --expiry 3600 --server-id workers"
    Then the command fails
    And the server answered 403 to POST "/access/api/v1/tokens" since the last command
    And the output contains "no tokens described as forbidden"
    When I run jf "access-token-create --description allowed --expiry 3600 --server-id workers"
    Then the command succeeds
    And the server answered 200 to POST "/access/api/v1/tokens" since the last command
    And the output contains "access_token"

    Examples:
      | backend  |
      | sqlite   |
      | postgres |
